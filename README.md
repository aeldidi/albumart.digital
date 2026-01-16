# Albumart.Digital Server

The [Albumart.digital](https://albumart.digital) server is an HTTP server
serving the website and API for [Albumart.Digital](https://albumart.digital).
The frontend assets live in `frontend/` and the page is rendered server-side
from `frontend/index.html`.

The code was originally written in March of 2022, then uploaded here once I
realized I didn't have it up already.

## Building

The server has no dependencies, and can be built by running

```
go build
```

in this directory.

## Configuration

This server is configured using environment variables, or optionally a `.env`
file containing definitions for environment variables. See `.env.example` for
a sample of what can be configured in this way.

Key settings:

- `PORT`: HTTP listen port.
- `ALLOWED_ORIGINS`: Comma-separated list of allowed origins for `/api`.
- `CACHE_TTL_SECONDS`: Search cache TTL in seconds (default: 300).
- `CACHE_MAX_ENTRIES`: Maximum cached queries (0 disables caching).
- `MAX_QUERY_LEN`: Max query length in characters (default: 200).
- `APPLE_TEAM_ID`, `APPLE_MUSIC_KEY_ID`, `APPLE_PRIVATE_KEY_PATH`: Apple Music auth.
- `APPLE_STOREFRONT`: Apple Music storefront (default: `us`).

Rate limiting is not handled by the app; configure it in your reverse proxy (Caddy/NGINX/Cloudflare, etc.).

## License

The code is licensed as 0BSD, meaning everything in this repo can be used for
any purpose without needing to give credit. See `LICENSE` for more information.
