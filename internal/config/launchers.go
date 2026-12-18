package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// DefaultLaunchersPath resolves the user-configurable agent launch presets file path.
// Precedence: SILIGOD_LAUNCHERS_FILE > $XDG_CONFIG_HOME/siligod/launchers.json > ~/.config/siligod/launchers.json.
func DefaultLaunchersPath() string {
	if custom := strings.TrimSpace(os.Getenv("SILIGOD_LAUNCHERS_FILE")); custom != "" {
		return custom
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "siligod", "launchers.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "siligod", "launchers.json")
	}
	return filepath.Join(home, ".config", "siligod", "launchers.json")
}

// DefaultLaunchPresets returns the four built-in standard agent launch presets.
func DefaultLaunchPresets() []protocol.LaunchPreset {
	return []protocol.LaunchPreset{
		{ID: "agy", Label: "Antigravity", Provider: protocol.ProviderAgy, Command: "agy", Description: "Antigravity CLI"},
		{ID: "claude", Label: "Claude Code", Provider: protocol.ProviderClaude, Command: "claude", Description: "Anthropic CLI"},
		{ID: "codex", Label: "Codex", Provider: protocol.ProviderCodex, Command: "codex", Description: "OpenAI CLI"},
		{ID: "pi", Label: "Pi", Provider: protocol.ProviderPi, Command: "pi", Description: "Pi Coding Agent"},
	}
}

// LoadLaunchPresets reads and validates launch presets from path, supporting either
// a top-level JSON array `[...]` or a wrapper object `{"presets":[...]}`.
// Falls back to DefaultLaunchPresets when the file is absent, invalid, or yields no valid entries.
func LoadLaunchPresets(path string) []protocol.LaunchPreset {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return DefaultLaunchPresets()
	}
	raw, err := os.ReadFile(cleanPath)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return DefaultLaunchPresets()
	}

	var parsed []protocol.LaunchPreset
	if err := json.Unmarshal(raw, &parsed); err != nil {
		var wrapped struct {
			Presets []protocol.LaunchPreset `json:"presets"`
		}
		if err2 := json.Unmarshal(raw, &wrapped); err2 != nil {
			return DefaultLaunchPresets()
		}
		parsed = wrapped.Presets
	}

	seen := make(map[string]struct{}, len(parsed))
	out := make([]protocol.LaunchPreset, 0, len(parsed))
	for i, item := range parsed {
		prov := protocol.ProviderID(strings.ToLower(strings.TrimSpace(string(item.Provider))))
		cmd := strings.TrimSpace(item.Command)
		if !protocol.ValidProvider(prov) || cmd == "" {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("%s-%d", prov, i+1)
		}
		if _, dup := seen[id]; dup {
			id = fmt.Sprintf("%s-%d", id, i+1)
		}
		seen[id] = struct{}{}

		label := strings.TrimSpace(item.Label)
		if label == "" {
			label = cmd
		}
		out = append(out, protocol.LaunchPreset{
			ID:          id,
			Label:       label,
			Provider:    prov,
			Command:     cmd,
			Description: strings.TrimSpace(item.Description),
			MachineID:   strings.TrimSpace(item.MachineID),
		})
	}
	if len(out) == 0 {
		return DefaultLaunchPresets()
	}
	return out
}
