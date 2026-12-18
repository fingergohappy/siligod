package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadEnvFile(t *testing.T) {
	// Missing file returns nil via LoadDefaultEnvFile.
	t.Setenv("SILIGOD_ENV_FILE", filepath.Join(t.TempDir(), "does-not-exist"))
	if err := LoadDefaultEnvFile(); err != nil {
		t.Fatalf("missing default env file should return nil, got %v", err)
	}

	dir := t.TempDir()
	envPath := filepath.Join(dir, "env")
	content := `
# comment line
SILIGOD_TEST_PLAIN=hello-world
export SILIGOD_TEST_DOUBLE="quoted value"
SILIGOD_TEST_SINGLE='single value'
SILIGOD_TEST_PRESET=from-file
MALFORMED_LINE
`
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	t.Setenv("SILIGOD_TEST_PRESET", "already-set")
	// Clear keys we expect to be populated (and auto-restore via t.Setenv + Unsetenv).
	for _, k := range []string{"SILIGOD_TEST_PLAIN", "SILIGOD_TEST_DOUBLE", "SILIGOD_TEST_SINGLE"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}

	t.Setenv("SILIGOD_ENV_FILE", envPath)
	if err := LoadDefaultEnvFile(); err != nil {
		t.Fatalf("LoadDefaultEnvFile: %v", err)
	}

	if got := os.Getenv("SILIGOD_TEST_PLAIN"); got != "hello-world" {
		t.Errorf("SILIGOD_TEST_PLAIN = %q, want hello-world", got)
	}
	if got := os.Getenv("SILIGOD_TEST_DOUBLE"); got != "quoted value" {
		t.Errorf("SILIGOD_TEST_DOUBLE = %q, want quoted value", got)
	}
	if got := os.Getenv("SILIGOD_TEST_SINGLE"); got != "single value" {
		t.Errorf("SILIGOD_TEST_SINGLE = %q, want single value", got)
	}
	if got := os.Getenv("SILIGOD_TEST_PRESET"); got != "already-set" {
		t.Errorf("existing env var was overwritten: got %q, want already-set", got)
	}
}
