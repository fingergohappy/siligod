package claude

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fingergohappy/siligod/internal/provider"
)

func TestClaudeMultiConfigDirsAndProcStartGuard(t *testing.T) {
	home := t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, ".claude-team"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".claude-team", "settings.json"), []byte(`{}`), 0o600)
	// Directory without settings.json/.claude.json should be skipped.
	_ = os.MkdirAll(filepath.Join(home, ".claude-empty"), 0o755)

	env := provider.EnvMap{"HOME": home}
	dirs := ResolveConfigDirs(env)
	if len(dirs) != 2 {
		t.Fatalf("expected 2 claude config dirs, got %v", dirs)
	}

	if runtime.GOOS == "linux" {
		procRoot := t.TempDir()
		pidDir := filepath.Join(procRoot, "5555")
		_ = os.MkdirAll(pidDir, 0o755)
		_ = os.WriteFile(filepath.Join(pidDir, "environ"), []byte("HOME="+home+"\x00"), 0o600)
		// starttime = 111222 (field 22 in /proc/<pid>/stat, index 19 after ') ')
		statLine := "5555 (claude) S 1 5555 1 0 5555 0 0 0 0 0 0 0 0 0 20 0 1 0 111222 0 0\n"
		_ = os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o600)

		sessDir := filepath.Join(home, ".claude", "sessions")
		_ = os.MkdirAll(sessDir, 0o755)
		// Stale procStart should be rejected (PID reuse guard).
		_ = os.WriteFile(filepath.Join(sessDir, "5555.json"), []byte(`{"pid":5555,"sessionId":"11111111-1111-1111-1111-111111111111","procStart":"999999"}`), 0o600)
		if got := ResolveSessionByPID(context.Background(), 5555, env, procRoot); got != nil {
			t.Fatalf("expected nil on mismatched procStart, got %+v", got)
		}

		// Matching procStart succeeds.
		_ = os.WriteFile(filepath.Join(sessDir, "5555.json"), []byte(`{"pid":5555,"sessionId":"11111111-1111-1111-1111-111111111111","procStart":"111222"}`), 0o600)
		got := ResolveSessionByPID(context.Background(), 5555, env, procRoot)
		if got == nil || got.SessionID != "11111111-1111-1111-1111-111111111111" {
			t.Fatalf("expected matching session, got %+v", got)
		}
	}
}

func TestClaudeStopReasonAndAskUserQuestionHook(t *testing.T) {
	lines := []string{
		`{"type":"assistant","message":{"id":"m1","stop_reason":"tool_use","content":[{"type":"text","text":"让我确认一下"}]}}`,
		`{"type":"assistant","message":{"id":"m1","stop_reason":"tool_use","content":[{"type":"tool_use","name":"AskUserQuestion","input":{"questions":[{"question":"选哪个？","options":[{"label":"A"},{"label":"B"}]}]}}]}}`,
		`{"type":"assistant","message":{"id":"m2","stop_reason":"end_turn","content":[{"type":"text","text":"最终答复"}]}}`,
	}
	entries := ParseClaudeLines(lines)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries (merged question + final assistant), got %d: %+v", len(entries), entries)
	}
	if entries[0].Role != "question" || entries[0].Text != "让我确认一下" || len(entries[0].Questions) != 1 {
		t.Fatalf("expected split-line lead-in merged into question, got %+v", entries[0])
	}
	if entries[1].Role != "assistant" || entries[1].IsFinal == nil || !*entries[1].IsFinal {
		t.Fatalf("expected final assistant reply, got %+v", entries[1])
	}

	p := New()
	ev := p.NormalizeHook(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "AskUserQuestion",
		"tool_input": map[string]any{
			"questions": []any{
				map[string]any{
					"question":    "选择方案",
					"multiSelect": true,
					"options":     []any{map[string]any{"label": "方案1"}, map[string]any{"label": "方案2"}},
				},
			},
		},
	})
	if ev == nil || ev.Type != provider.HookQuestion || len(ev.Questions) != 1 || !ev.Questions[0].MultiSelect {
		t.Fatalf("unexpected AskUserQuestion hook: %+v", ev)
	}
}

func TestInspectModelStateDynamicCatalog(t *testing.T) {
	cfgDir := t.TempDir()
	catDir := filepath.Join(cfgDir, "cache", "model-catalog")
	if err := os.MkdirAll(catDir, 0o755); err != nil {
		t.Fatalf("mkdir catalog: %v", err)
	}

	// Older cache file (must lose to newer fetchedAt).
	older := `{"fetchedAt":1000,"catalog":{"config":{"models":[{"id":"claude-opus-5-5","name":"Opus 5.5","short_name":"Opus","section":"main","runtime":{"family":"opus","effort_levels":["low","high"],"default_effort":"high"}}]}}}`
	if err := os.WriteFile(filepath.Join(catDir, "old-cc.json"), []byte(older), 0o600); err != nil {
		t.Fatalf("write old catalog: %v", err)
	}

	// Badges file must be skipped even with huge fetchedAt.
	badges := `{"fetchedAt":999999,"catalog":{"config":{"models":[{"id":"claude-bad-1","name":"Bad 1","section":"main"}]}}}`
	if err := os.WriteFile(filepath.Join(catDir, "new-cc.badges.json"), []byte(badges), 0o600); err != nil {
		t.Fatalf("write badges: %v", err)
	}

	// Live newest catalog matching Claude Code 2.1.354 structure.
	live := `{
		"fetchedAt": 2000,
		"catalog": {
			"config": {
				"models": [
					{"id":"claude-opus-5-6","name":"Opus 5.6","short_name":"Opus","section":"main","description":"For complex work","runtime":{"family":"opus","effort_levels":["low","medium","high","xhigh","max"],"default_effort":"medium"}},
					{"id":"claude-fable-5-2","name":"Fable 5.2","short_name":"Fable","section":"main","description":"For toughest challenges","runtime":{"family":"fable","effort_levels":["low","medium","high","xhigh","max"],"default_effort":"medium"}},
					{"id":"claude-sonnet-5-6","name":"Sonnet 5.6","short_name":"Sonnet","section":"main","description":"Most efficient","runtime":{"family":"sonnet","effort_levels":["low","medium","high","xhigh","max"],"default_effort":"medium"}},
					{"id":"claude-haiku-5-5","name":"Haiku 5.5","short_name":"Haiku","section":"main","description":"Fastest","runtime":{"family":"haiku","effort_levels":["low","medium","high","xhigh","max"],"default_effort":"medium"}},
					{"id":"claude-opus-5-5","name":"Opus 5.5","short_name":"Opus","section":"overflow","runtime":{"family":"opus"}},
					{"id":"claude-sonnet-4-6","name":"Sonnet 4.6","short_name":"Sonnet","section":"deprecated","disabled":true,"runtime":{"family":"sonnet"}}
				]
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(catDir, "live-cc.json"), []byte(live), 0o600); err != nil {
		t.Fatalf("write live catalog: %v", err)
	}

	p := New()
	env := provider.EnvMap{"CLAUDE_CONFIG_DIR": cfgDir}

	cases := []struct {
		name       string
		screen     string
		wantFamily string
		wantEffort string
	}{
		{"fable status bar", "~/app | main | Fable 5.2/high | ctx 27% | 7d 94%/5d23h", "fable", "high"},
		{"opus status bar", "~/app | main | Opus 5.6/high | ctx 40%", "opus", "high"},
		{"sonnet status bar", "~/app | main | Sonnet 5.6/xhigh | ctx 12%", "sonnet", "xhigh"},
		{"haiku status bar", "~/app | main | Haiku 5.5/medium | ctx 5%", "haiku", "medium"},
		{"fable banner", "Fable 5.2 with high effort · Claude Team", "fable", "high"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := p.InspectModelState(t.Context(), "%1", tc.screen, "", env)
			if err != nil {
				t.Fatalf("InspectModelState: %v", err)
			}
			if len(snap.Models) != 5 {
				t.Fatalf("expected 4 main models + default (5), got %d: %+v", len(snap.Models), snap.Models)
			}
			wantIDs := []string{"opus", "fable", "sonnet", "haiku", "default"}
			wantLabels := []string{"Claude Opus 5.6", "Claude Fable 5.2", "Claude Sonnet 5.6", "Claude Haiku 5.5", "Default（账号默认）"}
			for i := range wantIDs {
				if snap.Models[i].ID != wantIDs[i] || snap.Models[i].Label != wantLabels[i] {
					t.Fatalf("model[%d] = (%q, %q), want (%q, %q)", i, snap.Models[i].ID, snap.Models[i].Label, wantIDs[i], wantLabels[i])
				}
			}
			if snap.CurrentFamilyID != tc.wantFamily || snap.CurrentEffort != tc.wantEffort {
				t.Fatalf("got family=%q effort=%q, want family=%q effort=%q", snap.CurrentFamilyID, snap.CurrentEffort, tc.wantFamily, tc.wantEffort)
			}
		})
	}

	// Transcript fallback for Fable 5.2.
	tp := filepath.Join(cfgDir, "projects", "p1", "sess.jsonl")
	_ = os.MkdirAll(filepath.Dir(tp), 0o755)
	_ = os.WriteFile(tp, []byte(`{"model":"claude-fable-5-2"}`+"\n"), 0o600)
	snap, err := p.InspectModelState(t.Context(), "%1", "plain output", tp, env)
	if err != nil {
		t.Fatalf("InspectModelState transcript: %v", err)
	}
	if snap.CurrentFamilyID != "fable" || snap.CurrentModelLabel != "Claude Fable 5.2" {
		t.Fatalf("expected fable from transcript, got family=%q label=%q", snap.CurrentFamilyID, snap.CurrentModelLabel)
	}
}

func TestInspectModelStateSettingsFallbackDeterministic(t *testing.T) {
	cfgDir := t.TempDir()
	settings := `{
		"modelSettings": {
			"claude-opus-5-5": {},
			"claude-opus-5-6": {},
			"claude-fable-5-1": {},
			"claude-fable-5-2": {},
			"claude-sonnet-5-5": {},
			"claude-sonnet-5-6": {},
			"claude-haiku-5-5": {}
		}
	}`
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}

	p := New()
	env := provider.EnvMap{"CLAUDE_CONFIG_DIR": cfgDir}
	for i := 0; i < 20; i++ {
		snap, err := p.InspectModelState(t.Context(), "%1", "", "", env)
		if err != nil {
			t.Fatalf("InspectModelState: %v", err)
		}
		got := map[string]string{}
		for _, m := range snap.Models {
			got[m.ID] = m.Label
		}
		if got["opus"] != "Claude Opus 5.6" || got["fable"] != "Claude Fable 5.2" || got["sonnet"] != "Claude Sonnet 5.6" || got["haiku"] != "Claude Haiku 5.5" {
			t.Fatalf("iter %d: non-deterministic or stale labels: %+v", i, got)
		}
	}
}
