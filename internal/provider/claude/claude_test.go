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
