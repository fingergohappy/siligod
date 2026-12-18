package config

import (
	"net/url"
	"path/filepath"
	"testing"
)

func TestHubConfigDefaultsAndEnv(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "test.db")
	t.Setenv("SILIGOD_LISTEN", "100.64.0.10:7392")
	t.Setenv("SILIGOD_TOKEN", "secret-token")
	t.Setenv("SILIGOD_DB", dbPath)
	t.Setenv("SILIGOD_DEMO", "true")
	t.Setenv("SILIGOD_PUBLIC_URL", "https://fedora.example.ts.net:7392/")
	t.Setenv("SILIGOD_MACHINE_ID", "fedora")
	t.Setenv("SILIGOD_EVENT_RETENTION", "5000")

	cfg := LoadHubFromEnv()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if cfg.ListenAddr != "100.64.0.10:7392" || !cfg.DemoMode || cfg.EventRetention != 5000 {
		t.Fatalf("unexpected hub config: %+v", cfg)
	}

	pair := cfg.PairingURI()
	u, err := url.Parse(pair)
	if err != nil {
		t.Fatalf("parse pairing URI: %v", err)
	}
	if u.Scheme != "siligo" || u.Host != "pair" {
		t.Fatalf("unexpected pairing scheme/host: %s", pair)
	}
	if u.Query().Get("url") != "https://fedora.example.ts.net:7392" ||
		u.Query().Get("token") != "secret-token" ||
		u.Query().Get("name") != "fedora" {
		t.Fatalf("unexpected pairing query: %s", pair)
	}
}

func TestHubConfigTLSValidation(t *testing.T) {
	cfg := HubConfig{
		ListenAddr:     "127.0.0.1:7392",
		DBPath:         filepath.Join(t.TempDir(), "s.db"),
		TLSCertFile:    "/tmp/only-cert.pem",
		EventRetention: 100,
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when only tls-cert is set")
	}
}

func TestNodeConfigValidation(t *testing.T) {
	valid := NodeConfig{
		HubURL:        "wss://fedora.example.ts.net:7392/ws/node",
		NodeID:        "mbp",
		ClusterSecret: "cluster-sec",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid node config, got %v", err)
	}

	bad := valid
	bad.HubURL = "https://example.com"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for non-ws hub url")
	}
}
