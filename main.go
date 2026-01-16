package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"albumart.digital/applemusic"
	"albumart.digital/dotenv"
)

const (
	apiPath = "/api"

	allowedOriginsEnvVar  = "ALLOWED_ORIGINS"
	cacheTTLSecondsEnvVar = "CACHE_TTL_SECONDS"
	cacheMaxEntriesEnvVar = "CACHE_MAX_ENTRIES"
	maxQueryLenEnvVar     = "MAX_QUERY_LEN"

	defaultCacheTTLSeconds = 300
	defaultCacheMaxEntries = 1000
	defaultMaxQueryLen     = 200

	serverReadHeaderTimeout = 5 * time.Second
	serverReadTimeout       = 10 * time.Second
	serverWriteTimeout      = 10 * time.Second
	serverIdleTimeout       = 60 * time.Second
	serverShutdownTimeout   = 5 * time.Second
	serverMaxHeaderBytes    = 1 << 20

	searchResultsTemplateText = `
{{- range . }}
<div class="album-list-item">
	<h3>{{ .Name }}</h3>
	<p>{{ .ArtistName }}</p>
	<a href="{{ .Artwork }}">
		<img loading="lazy" src="{{ .SmallArtwork }}">
	</a>
</div>
{{- end }}
`
	searchErrorTemplateText = `
<div class="album-error">
	<h2>There was a problem processing your request.</h2>
	<p>Error Message: {{ .Message }}</p>
	<p>Send this error message to the website's administrator, then reload the page and try again later.</p>
</div>
`
)

type cacheEntry struct {
	albums     []applemusic.Album
	expiresAt  time.Time
	lastAccess time.Time
}

var (
	Port            string
	SupportEmail    string
	cacheTTL        time.Duration
	cacheMaxEntries int
	maxQueryLen     int
	allowedOrigins  map[string]struct{}

	searchCacheMu         sync.Mutex
	searchCache           = map[string]cacheEntry{}
	searchResultsTemplate = template.Must(template.New("search-results").Parse(searchResultsTemplateText))
	searchErrorTemplate   = template.Must(template.New("search-error").Parse(searchErrorTemplateText))
)

func init() {
	dotenv.EnsureSet(
		"PORT",
		allowedOriginsEnvVar,
	)

	Port = os.Getenv("PORT")
	SupportEmail = os.Getenv("SUPPORT_EMAIL")

	log.SetFlags(log.LstdFlags)
	log.SetOutput(os.Stdout)

	cacheTTL = cacheTTLFromEnv()
	cacheMaxEntries = envInt(cacheMaxEntriesEnvVar, defaultCacheMaxEntries)
	if cacheMaxEntries < 0 {
		log.Printf("INFO invalid %s=%d, using default %d", cacheMaxEntriesEnvVar, cacheMaxEntries, defaultCacheMaxEntries)
		cacheMaxEntries = defaultCacheMaxEntries
	}
	maxQueryLen = envInt(maxQueryLenEnvVar, defaultMaxQueryLen)
	if maxQueryLen <= 0 {
		log.Printf("INFO invalid %s=%d, using default %d", maxQueryLenEnvVar, maxQueryLen, defaultMaxQueryLen)
		maxQueryLen = defaultMaxQueryLen
	}
	allowedOrigins = loadAllowedOrigins()
}

func main() {
	mux := http.NewServeMux()
	fileServer := withSecurityHeaders(http.FileServer(http.Dir("frontend")))
	mux.Handle("/", fileServer)
	mux.Handle(apiPath, withSecurityHeaders(http.HandlerFunc(handleSearch)))

	l, err := net.Listen("tcp", fmt.Sprintf(":%s", Port))
	if err != nil {
		log.Fatalf("ERROR couldn't listen on port %s: %v", Port, err)
	}
	defer l.Close()

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
		MaxHeaderBytes:    serverMaxHeaderBytes,
	}

	// Start the server
	go func() {
		log.Printf("INFO listening on :%s", Port)
		if err := server.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("ERROR http.Serve returned with: %v", err)
		}
	}()

	// Handle common process-killing signals so we can gracefully shut down
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigc
	log.Printf("INFO caught signal %s: shutting down.", sig)
	ctx, cancel := context.WithTimeout(context.Background(), serverShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Printf("ERROR shutdown failed: %v", err)
	}
}

func ErrorResponse(
	w http.ResponseWriter,
	r *http.Request,
	code int,
	message string,
	log_level string,
	log_msg string) {
	writeErrorHTML(w, code, message)
	log.Printf("%s %s status=%d", log_level, log_msg, code)
}

func writeErrorHTML(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = searchErrorTemplate.Execute(w, struct {
		Message string
	}{message})
}

func cacheTTLFromEnv() time.Duration {
	value := strings.TrimSpace(os.Getenv(cacheTTLSecondsEnvVar))
	if value == "" {
		return time.Duration(defaultCacheTTLSeconds) * time.Second
	}

	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 {
		log.Printf("INFO invalid %s=%q, using default %ds", cacheTTLSecondsEnvVar, value, defaultCacheTTLSeconds)
		return time.Duration(defaultCacheTTLSeconds) * time.Second
	}

	if parsed == 0 {
		return 0
	}

	return time.Duration(parsed) * time.Second
}

func getCachedAlbums(query string) ([]applemusic.Album, bool) {
	if cacheTTL <= 0 || cacheMaxEntries == 0 {
		return nil, false
	}

	now := time.Now()
	searchCacheMu.Lock()
	defer searchCacheMu.Unlock()

	entry, ok := searchCache[query]
	if !ok {
		return nil, false
	}

	if now.After(entry.expiresAt) {
		delete(searchCache, query)
		return nil, false
	}

	entry.lastAccess = now
	searchCache[query] = entry
	return entry.albums, true
}

func setCachedAlbums(query string, albums []applemusic.Album) {
	if cacheTTL <= 0 || cacheMaxEntries == 0 {
		return
	}

	now := time.Now()
	searchCacheMu.Lock()
	defer searchCacheMu.Unlock()

	pruneCacheLocked(now)
	searchCache[query] = cacheEntry{
		albums:     albums,
		expiresAt:  now.Add(cacheTTL),
		lastAccess: now,
	}
	pruneCacheLocked(now)
}

func pruneCacheLocked(now time.Time) {
	for key, entry := range searchCache {
		if now.After(entry.expiresAt) {
			delete(searchCache, key)
		}
	}

	if cacheMaxEntries <= 0 {
		return
	}

	for len(searchCache) > cacheMaxEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for key, entry := range searchCache {
			if first || entry.lastAccess.Before(oldestTime) {
				oldestKey = key
				oldestTime = entry.lastAccess
				first = false
			}
		}
		if first {
			break
		}
		delete(searchCache, oldestKey)
	}
}

func handleSearch(w http.ResponseWriter, r *http.Request) {
	startTime := time.Now()
	if !enforceOrigin(w, r) {
		return
	}

	if r.Method != http.MethodGet {
		writeErrorHTML(w, http.StatusMethodNotAllowed, "Only the GET method is supported on this endpoint")

		log.Printf("INFO invalid method status=%d method=%s", http.StatusMethodNotAllowed, r.Method)
		return
	}

	log.Printf("DEBUG started processing request query=%s", url.QueryEscape(r.URL.Query().Get("q")))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		ErrorResponse(
			w,
			r,
			http.StatusBadRequest,
			"The request was missing or empty for the query parameter 'q'",
			"INFO",
			"request missing or empty 'q' parameter",
		)
		return
	}

	if len(query) > maxQueryLen {
		ErrorResponse(
			w,
			r,
			http.StatusRequestURITooLong,
			"The request query was too long",
			"INFO",
			"request query too long",
		)
		return
	}

	albums, ok := getCachedAlbums(query)
	if !ok {
		var err error
		albums, err = applemusic.SearchAlbum(query)
		if err != nil {
			ErrorResponse(
				w,
				r,
				http.StatusInternalServerError,
				"The server couldn't complete the request",
				"ERROR",
				fmt.Sprintf("GET request to API failed: %v", err),
			)
			return
		}
		setCachedAlbums(query, albums)

		log.Printf("DEBUG parsed API response results=%d", len(albums))
	}

	err := searchResultsTemplate.Execute(w, albums)
	if err != nil {
		log.Printf("INFO couldn't write response to client: %v", err)
		return
	}

	log.Printf(
		"INFO request complete query=%s status=%d response-time-ms=%d",
		url.QueryEscape(r.URL.Query().Get("q")),
		http.StatusOK,
		time.Since(startTime).Milliseconds(),
	)
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w)
		next.ServeHTTP(w, r)
	})
}

func setSecurityHeaders(w http.ResponseWriter) {
	headers := w.Header()
	headers.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https://*.mzstatic.com; script-src 'self' 'unsafe-inline'; style-src 'self'; font-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	headers.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
	headers.Set("Referrer-Policy", "no-referrer")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("X-Frame-Options", "DENY")
}

func enforceOrigin(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		if isSameOriginRequest(r) {
			return true
		}
		ErrorResponse(
			w,
			r,
			http.StatusForbidden,
			"Forbidden",
			"INFO",
			"request missing Origin header",
		)
		return false
	}

	if !isOriginAllowed(origin) {
		ErrorResponse(
			w,
			r,
			http.StatusForbidden,
			"Forbidden",
			"INFO",
			fmt.Sprintf("origin rejected origin=%q", origin),
		)
		return false
	}

	if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" && site != "same-origin" {
		ErrorResponse(
			w,
			r,
			http.StatusForbidden,
			"Forbidden",
			"INFO",
			fmt.Sprintf("sec-fetch-site rejected value=%q", site),
		)
		return false
	}

	return true
}

func isSameOriginRequest(r *http.Request) bool {
	if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site == "same-origin" {
		return true
	}
	reqOrigin, err := requestOrigin(r)
	if err != nil {
		return false
	}
	return isOriginAllowed(reqOrigin)
}

func isOriginAllowed(origin string) bool {
	canon, err := canonicalOrigin(origin)
	if err != nil {
		return false
	}
	_, ok := allowedOrigins[canon]
	return ok
}

func requestOrigin(r *http.Request) (string, error) {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); forwarded != "" {
		parts := strings.Split(forwarded, ",")
		if len(parts) > 0 {
			scheme = strings.ToLower(strings.TrimSpace(parts[0]))
		}
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	}
	if host == "" {
		return "", fmt.Errorf("request missing host")
	}
	return canonicalOrigin(fmt.Sprintf("%s://%s", scheme, host))
}

func canonicalOrigin(origin string) (string, error) {
	parsed, err := url.Parse(origin)
	if err != nil {
		return "", err
	}

	if parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("origin missing scheme or host")
	}

	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("origin must not include userinfo, query, or fragment")
	}

	if parsed.Path != "" && parsed.Path != "/" {
		return "", fmt.Errorf("origin must not include a path")
	}

	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("unsupported origin scheme %q", parsed.Scheme)
	}

	host := strings.ToLower(parsed.Host)
	return scheme + "://" + host, nil
}

func loadAllowedOrigins() map[string]struct{} {
	raw := os.Getenv(allowedOriginsEnvVar)
	if strings.TrimSpace(raw) == "" {
		log.Fatalf("%s must be set to at least one origin", allowedOriginsEnvVar)
	}

	parts := strings.Split(raw, ",")
	allowed := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		canon, err := canonicalOrigin(item)
		if err != nil {
			log.Fatalf("invalid %s entry %q: %v", allowedOriginsEnvVar, item, err)
		}
		allowed[canon] = struct{}{}
	}

	if len(allowed) == 0 {
		log.Fatalf("%s must include at least one valid origin", allowedOriginsEnvVar)
	}

	return allowed
}

func envInt(name string, defaultValue int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return defaultValue
	}

	parsed, err := strconv.Atoi(raw)
	if err != nil {
		log.Printf("INFO invalid %s=%q, using default %d", name, raw, defaultValue)
		return defaultValue
	}

	return parsed
}
