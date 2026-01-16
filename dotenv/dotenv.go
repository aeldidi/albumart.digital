package dotenv

import (
	"bufio"
	"log"
	"os"
	"strings"
)

func EnsureSet(vals ...string) {
	for _, v := range vals {
		if _, found := os.LookupEnv(v); !found {
			log.Fatalf("'%v' not set in .env or environment", v)
		}
	}
}

// NOT SUPPORTED: Overriding Env variables, Multiline strings
func init() {
	f, err := os.Open(".env")
	if err != nil {
		return
	}
	defer f.Close()

	s := bufio.NewScanner(f)

	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		fields := strings.SplitN(line, "=", 2)
		if len(fields) != 2 {
			continue
		}

		key := strings.TrimSpace(fields[0])
		val := strings.TrimSpace(fields[1])
		if key == "" {
			continue
		}
		if val == "" {
			if _, set := os.LookupEnv(key); set {
				continue
			}
			os.Setenv(key, val)
			continue
		}
		if val[0] == '"' || val[0] == '\'' {
			quote := val[0]
			if len(val) < 2 || val[len(val)-1] != quote {
				continue
			}
		}

		if _, set := os.LookupEnv(key); set {
			continue
		}
		os.Setenv(key, val)
	}

}
