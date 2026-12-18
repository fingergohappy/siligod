package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// DefaultEnvPath resolves the per-user siligod environment file path.
// Honors SILIGOD_ENV_FILE, then $XDG_CONFIG_HOME/siligod/env, then ~/.config/siligod/env.
func DefaultEnvPath() string {
	if p := strings.TrimSpace(os.Getenv("SILIGOD_ENV_FILE")); p != "" {
		return p
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "siligod", "env")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "siligod", "env")
}

// LoadDefaultEnvFile loads KEY=VALUE pairs from DefaultEnvPath if the file exists.
// Variables already present in the process environment are never overwritten.
func LoadDefaultEnvFile() error {
	p := DefaultEnvPath()
	if p == "" {
		return nil
	}
	err := LoadEnvFile(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// LoadEnvFile parses a systemd/dotenv KEY=VALUE file and sets unset environment variables.
func LoadEnvFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimSuffix(sc.Text(), "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if key == "" {
			continue
		}
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return sc.Err()
}
