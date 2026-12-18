package provider

import (
	"os"
	"path/filepath"
	"strings"
)

// EnvMap provides injectable environment lookup for isolated unit tests.
type EnvMap map[string]string

// GetEnv returns env[key] if env is non-nil and contains key, else os.Getenv(key).
func GetEnv(env EnvMap, key string) string {
	if env != nil {
		if v, ok := env[key]; ok {
			return v
		}
		// When tests inject HOME in EnvMap, avoid leaking real host env for HOME-derived keys.
		if _, hasHome := env["HOME"]; hasHome {
			return ""
		}
	}
	return os.Getenv(key)
}

// UserHome resolves HOME from env or os.UserHomeDir.
func UserHome(env EnvMap) string {
	if h := strings.TrimSpace(GetEnv(env, "HOME")); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

// ExpandTilde expands a leading "~" or "~/" against home.
func ExpandTilde(p, home string) string {
	p = strings.TrimSpace(p)
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// SiligodHome resolves the isolated siligod config directory (never ~/.config/silico).
func SiligodHome(env EnvMap) string {
	if custom := strings.TrimSpace(GetEnv(env, "SILIGOD_HOME")); custom != "" {
		return ExpandTilde(custom, UserHome(env))
	}
	if xdg := strings.TrimSpace(GetEnv(env, "XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(ExpandTilde(xdg, UserHome(env)), "siligod")
	}
	return filepath.Join(UserHome(env), ".config", "siligod")
}
