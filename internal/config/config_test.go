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
	if cfg.QuestionAnswerMode != QuestionAnswerModeNative {
		t.Fatalf("expected default QuestionAnswerMode=%q, got %q", QuestionAnswerModeNative, cfg.QuestionAnswerMode)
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

func TestHubConfigQuestionAnswerMode(t *testing.T) {
	// Default (unset) -> native
	t.Setenv("SILIGOD_QUESTION_ANSWER_MODE", "")
	cfg := LoadHubFromEnv()
	if cfg.QuestionAnswerMode != QuestionAnswerModeNative {
		t.Fatalf("expected default %q, got %q", QuestionAnswerModeNative, cfg.QuestionAnswerMode)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid default config, got %v", err)
	}
	if cfg.EffectiveQuestionAnswerMode() != QuestionAnswerModeNative {
		t.Fatalf("expected effective %q, got %q", QuestionAnswerModeNative, cfg.EffectiveQuestionAnswerMode())
	}

	// Explicit escape
	t.Setenv("SILIGOD_QUESTION_ANSWER_MODE", "escape")
	cfg = LoadHubFromEnv()
	if cfg.QuestionAnswerMode != QuestionAnswerModeEscape || cfg.EffectiveQuestionAnswerMode() != QuestionAnswerModeEscape {
		t.Fatalf("expected escape mode, got raw=%q eff=%q", cfg.QuestionAnswerMode, cfg.EffectiveQuestionAnswerMode())
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid escape config, got %v", err)
	}

	// Uppercase / padded ESCAPE normalization
	t.Setenv("SILIGOD_QUESTION_ANSWER_MODE", "  ESCAPE  ")
	cfg = LoadHubFromEnv()
	if cfg.QuestionAnswerMode != QuestionAnswerModeEscape {
		t.Fatalf("expected normalized escape, got %q", cfg.QuestionAnswerMode)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected valid normalized escape config, got %v", err)
	}

	// Invalid mode rejected
	t.Setenv("SILIGOD_QUESTION_ANSWER_MODE", "invalid")
	cfg = LoadHubFromEnv()
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error for invalid SILIGOD_QUESTION_ANSWER_MODE")
	}

	// Empty struct literal allowed and defaults to native
	empty := HubConfig{
		ListenAddr:     "127.0.0.1:7392",
		DBPath:         filepath.Join(t.TempDir(), "empty.db"),
		EventRetention: 100,
	}
	if err := empty.Validate(); err != nil {
		t.Fatalf("expected empty QuestionAnswerMode to validate, got %v", err)
	}
	if empty.EffectiveQuestionAnswerMode() != QuestionAnswerModeNative {
		t.Fatalf("expected empty mode to default to native, got %q", empty.EffectiveQuestionAnswerMode())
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
