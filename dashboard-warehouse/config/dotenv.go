package config

import (
	"bufio"
	"os"
	"strings"
)

// loadDotEnv membaca file .env (KEY=VALUE per baris) dan mengisi variabel lingkungan
// yang BELUM diset. Variabel yang sudah ada (mis. dari hosting) tidak ditimpa.
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return // .env opsional
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimPrefix(sc.Text(), "\ufeff")
		line = strings.TrimSpace(line) // juga membuang \r (CRLF Windows)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
}
