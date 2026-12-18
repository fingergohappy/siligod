package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fingergohappy/siligod/internal/protocol"
)

func TestLoadLaunchPresets(t *testing.T) {
	t.Run("missing file returns 4 built-in defaults", func(t *testing.T) {
		got := LoadLaunchPresets(filepath.Join(t.TempDir(), "does-not-exist.json"))
		if len(got) != 4 {
			t.Fatalf("expected 4 default presets, got %d: %+v", len(got), got)
		}
		if got[0].ID != "agy" || got[1].ID != "claude" || got[2].ID != "codex" || got[3].ID != "pi" {
			t.Fatalf("unexpected default order: %+v", got)
		}
	})

	t.Run("array JSON parses, sanitizes, and skips invalid entries", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "launchers.json")
		raw := `[
			{"id":"cl","label":"Claude Main","provider":"claude","command":"cl","description":"Main account"},
			{"id":"cl-work","label":"Claude Work","provider":"CLAUDE","command":"cl-work"},
			{"id":"bad","label":"Invalid","provider":"unknown","command":"foo"},
			{"id":"empty-cmd","provider":"codex","command":"   "},
			{"provider":"codex","command":"co"}
		]`
		if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
			t.Fatalf("write launchers.json: %v", err)
		}
		got := LoadLaunchPresets(p)
		if len(got) != 3 {
			t.Fatalf("expected 3 valid presets, got %d: %+v", len(got), got)
		}
		if got[0].ID != "cl" || got[0].Command != "cl" || got[0].Provider != protocol.ProviderClaude {
			t.Fatalf("unexpected preset[0]: %+v", got[0])
		}
		if got[1].ID != "cl-work" || got[1].Provider != protocol.ProviderClaude {
			t.Fatalf("unexpected preset[1]: %+v", got[1])
		}
		if got[2].Label != "co" || got[2].Command != "co" || got[2].Provider != protocol.ProviderCodex || got[2].ID == "" {
			t.Fatalf("unexpected preset[2]: %+v", got[2])
		}
	})

	t.Run("wrapped object JSON and hot-reload", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "launchers.json")
		if err := os.WriteFile(p, []byte(`{"presets":[{"id":"co","label":"Codex","provider":"codex","command":"co"}]}`), 0o600); err != nil {
			t.Fatalf("write wrapped: %v", err)
		}
		got := LoadLaunchPresets(p)
		if len(got) != 1 || got[0].ID != "co" || got[0].Command != "co" {
			t.Fatalf("unexpected wrapped presets: %+v", got)
		}

		// Hot-reload after editing file.
		if err := os.WriteFile(p, []byte(`[{"id":"pi-lite","label":"Pi Lite","provider":"pi","command":"pi-lite","machineId":"fedora"}]`), 0o600); err != nil {
			t.Fatalf("rewrite: %v", err)
		}
		got2 := LoadLaunchPresets(p)
		if len(got2) != 1 || got2[0].ID != "pi-lite" || got2[0].MachineID != "fedora" {
			t.Fatalf("expected hot-reloaded preset, got %+v", got2)
		}
	})
}
