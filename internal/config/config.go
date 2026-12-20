package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Question answer submission modes for interactive agent prompts.
const (
	QuestionAnswerModeNative = "native"
	QuestionAnswerModeEscape = "escape"
)

// HubConfig holds runtime configuration for `siligod hub`.
type HubConfig struct {
	ListenAddr         string
	HookListenAddr     string
	AuthToken          string
	HookSecret         string
	ClusterSecret      string
	DBPath             string
	TLSCertFile        string
	TLSKeyFile         string
	EventRetention     int
	DemoMode           bool
	MachineID          string
	PublicURL          string
	APNsKeyPath        string
	APNsKeyID          string
	APNsTeamID         string
	APNsBundleID       string
	PushRelayURL       string
	PushRelayToken     string
	LaunchersFile      string
	QuestionAnswerMode string
	MuxBin             string
}

// NodeConfig holds runtime configuration for `siligod node`.
type NodeConfig struct {
	HubURL         string
	NodeID         string
	ClusterSecret  string
	HookListenAddr string
	MuxBin         string
}

// DefaultDBPath resolves an isolated per-user data path for siligod without touching legacy silico paths.
func DefaultDBPath() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "siligod", "siligod.db")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "siligod", "siligod.db")
	}
	return filepath.Join(home, ".local", "share", "siligod", "siligod.db")
}

// DefaultMachineID returns the local hostname or a fallback identifier.
func DefaultMachineID() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "hub"
	}
	// Strip domain suffix if present (e.g., host.local -> host).
	if idx := strings.IndexByte(host, '.'); idx > 0 {
		host = host[:idx]
	}
	return host
}

// LoadHubFromEnv constructs a HubConfig populated from SILIGOD_* environment variables and defaults.
func LoadHubFromEnv() HubConfig {
	retention := 10000
	if raw := strings.TrimSpace(os.Getenv("SILIGOD_EVENT_RETENTION")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			retention = n
		}
	}
	demo := parseEnvBool(os.Getenv("SILIGOD_DEMO"))

	return HubConfig{
		ListenAddr:     envOr("SILIGOD_LISTEN", "127.0.0.1:7392"),
		HookListenAddr: envOr("SILIGOD_HOOK_LISTEN", "127.0.0.1:7393"),
		AuthToken:      strings.TrimSpace(os.Getenv("SILIGOD_TOKEN")),
		HookSecret:     strings.TrimSpace(os.Getenv("SILIGOD_HOOK_SECRET")),
		ClusterSecret:  strings.TrimSpace(os.Getenv("SILIGOD_CLUSTER_SECRET")),
		DBPath:         envOr("SILIGOD_DB", DefaultDBPath()),
		TLSCertFile:    strings.TrimSpace(os.Getenv("SILIGOD_TLS_CERT")),
		TLSKeyFile:     strings.TrimSpace(os.Getenv("SILIGOD_TLS_KEY")),
		EventRetention: retention,
		DemoMode:       demo,
		MachineID:      envOr("SILIGOD_MACHINE_ID", DefaultMachineID()),
		PublicURL:      strings.TrimRight(strings.TrimSpace(os.Getenv("SILIGOD_PUBLIC_URL")), "/"),
		APNsKeyPath:    strings.TrimSpace(os.Getenv("SILIGOD_APNS_KEY_PATH")),
		APNsKeyID:      strings.TrimSpace(os.Getenv("SILIGOD_APNS_KEY_ID")),
		APNsTeamID:     strings.TrimSpace(os.Getenv("SILIGOD_APNS_TEAM_ID")),
		APNsBundleID:   strings.TrimSpace(os.Getenv("SILIGOD_APNS_BUNDLE_ID")),
		PushRelayURL:       strings.TrimRight(strings.TrimSpace(os.Getenv("SILIGOD_PUSH_RELAY_URL")), "/"),
		PushRelayToken:     strings.TrimSpace(os.Getenv("SILIGOD_PUSH_RELAY_TOKEN")),
		LaunchersFile:      DefaultLaunchersPath(),
		QuestionAnswerMode: strings.ToLower(envOr("SILIGOD_QUESTION_ANSWER_MODE", QuestionAnswerModeNative)),
		MuxBin:             envOr("SILIGOD_MUX_BIN", envOr("SILIGOD_MUX", "auto")),
	}
}

// Validate checks HubConfig consistency.
func (c HubConfig) Validate() error {
	if strings.TrimSpace(c.ListenAddr) == "" {
		return errors.New("listen address must not be empty")
	}
	if strings.TrimSpace(c.DBPath) == "" {
		return errors.New("db path must not be empty")
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return errors.New("tls-cert and tls-key must both be set when enabling TLS")
	}
	if c.EventRetention <= 0 {
		return errors.New("event retention must be positive")
	}
	switch strings.ToLower(strings.TrimSpace(c.QuestionAnswerMode)) {
	case "", QuestionAnswerModeNative, QuestionAnswerModeEscape:
	default:
		return fmt.Errorf("question-answer-mode must be %q or %q, got %q",
			QuestionAnswerModeNative, QuestionAnswerModeEscape, c.QuestionAnswerMode)
	}
	return nil
}

// EffectiveQuestionAnswerMode returns the normalized question answer mode, defaulting to native.
func (c HubConfig) EffectiveQuestionAnswerMode() string {
	if strings.ToLower(strings.TrimSpace(c.QuestionAnswerMode)) == QuestionAnswerModeEscape {
		return QuestionAnswerModeEscape
	}
	return QuestionAnswerModeNative
}

// TLSEnabled reports whether native TLS termination is configured.
func (c HubConfig) TLSEnabled() bool {
	return c.TLSCertFile != "" && c.TLSKeyFile != ""
}

// PairingURI builds the siligo://pair QR code URI when AuthToken is configured.
func (c HubConfig) PairingURI() string {
	if c.AuthToken == "" {
		return ""
	}
	baseURL := c.PublicURL
	if baseURL == "" {
		scheme := "http"
		if c.TLSEnabled() {
			scheme = "https"
		}
		baseURL = fmt.Sprintf("%s://%s", scheme, c.ListenAddr)
	}
	q := url.Values{}
	q.Set("url", baseURL)
	q.Set("token", c.AuthToken)
	if c.MachineID != "" {
		q.Set("name", c.MachineID)
	}
	return "siligo://pair?" + q.Encode()
}

// LoadNodeFromEnv constructs a NodeConfig populated from SILIGOD_* environment variables.
func LoadNodeFromEnv() NodeConfig {
	return NodeConfig{
		HubURL:         strings.TrimSpace(os.Getenv("SILIGOD_HUB_URL")),
		NodeID:         envOr("SILIGOD_NODE_ID", DefaultMachineID()),
		ClusterSecret:  strings.TrimSpace(os.Getenv("SILIGOD_CLUSTER_SECRET")),
		HookListenAddr: envOr("SILIGOD_HOOK_LISTEN", "127.0.0.1:7393"),
		MuxBin:         envOr("SILIGOD_MUX_BIN", envOr("SILIGOD_MUX", "auto")),
	}
}

// ResolveMuxBin resolves "auto", "tmux", "rmux", or an explicit binary path to a runnable multiplexer command.
// On Windows, "auto" prefers rmux then tmux; on Unix, "auto" prefers tmux then rmux.
func ResolveMuxBin(pref string) string {
	p := strings.TrimSpace(pref)
	if p == "" || strings.EqualFold(p, "auto") {
		candidates := []string{"tmux", "rmux"}
		if runtime.GOOS == "windows" {
			candidates = []string{"rmux", "tmux"}
		}
		for _, c := range candidates {
			if path, err := exec.LookPath(c); err == nil && path != "" {
				return c
			}
		}
		return candidates[0]
	}
	return p
}

// Validate checks NodeConfig consistency.
func (c NodeConfig) Validate() error {
	if c.HubURL == "" {
		return errors.New("hub url must not be empty")
	}
	u, err := url.Parse(c.HubURL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		return errors.New("hub url must be a valid ws:// or wss:// URL")
	}
	if strings.TrimSpace(c.NodeID) == "" {
		return errors.New("node id must not be empty")
	}
	if strings.TrimSpace(c.ClusterSecret) == "" {
		return errors.New("cluster secret must not be empty")
	}
	return nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseEnvBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
