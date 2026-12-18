package codex

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/fingergohappy/siligod/internal/provider"
)

func TestCodexRolloutParsingAndConfigToml(t *testing.T) {
	lines := []string{
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"input_text","text":"run bench"}]}}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"请确认选项"}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"request_user_input","arguments":"{\"questions\":[{\"question\":\"batch?\",\"options\":[\"32\",\"64\"]}]}"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"benchmark complete"}]}}`,
	}
	entries := ParseCodexLines(lines)
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries (user + absorbed question + final answer), got %d: %+v", len(entries), entries)
	}
	if entries[1].Role != "question" || entries[1].Text != "请确认选项" {
		t.Fatalf("expected commentary absorbed into question, got %+v", entries[1])
	}
	if entries[2].Role != "assistant" || entries[2].IsFinal == nil || !*entries[2].IsFinal {
		t.Fatalf("expected final assistant, got %+v", entries[2])
	}

	codexHome := t.TempDir()
	_ = os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"gpt-6.3-astra\" # default\nmodel_reasoning_effort = 'xhigh'\n\n[mcp]\nmodel = \"ignored\"\n"), 0o600)
	mod, eff := ReadConfigDefaults(codexHome)
	if mod != "gpt-6.3-astra" || eff != "xhigh" {
		t.Fatalf("ReadConfigDefaults = (%q, %q)", mod, eff)
	}

	// Skill discovery ($skill) + prompts (/prompts:<name>).
	cwd := t.TempDir()
	skillDir := filepath.Join(cwd, ".codex", "skills", "ship-pr")
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\ndescription: Create PR\n---\n"), 0o600)
	promptsDir := filepath.Join(codexHome, "prompts")
	_ = os.MkdirAll(promptsDir, 0o755)
	_ = os.WriteFile(filepath.Join(promptsDir, "audit.md"), []byte("---\ndescription: Security audit\n---\n"), 0o600)

	p := New()
	cmds := p.DiscoverCommands(cwd, "", provider.EnvMap{"HOME": t.TempDir(), "CODEX_HOME": codexHome})
	if len(cmds) != 2 || cmds[0].Cmd != "$ship-pr" || cmds[1].Cmd != "/prompts:audit" {
		t.Fatalf("unexpected codex discovered commands: %+v", cmds)
	}
}

func TestCodexFetchHistoryIncludesCommentaryAndSkipsSubagentFD(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions", "2026", "12", "17")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir sessions dir: %v", err)
	}
	mainFile := filepath.Join(dir, "rollout-2026-12-17T02-56-41-01a283a5-a8e7-7cb2-9c22-2d4eef4ee35f.jsonl")
	subFile := filepath.Join(dir, "rollout-2026-12-17T07-10-07-01a2848d-aef0-7393-b7f4-3785c2826b11.jsonl")

	mainContent := `{"timestamp":"2026-12-17T15:00:00Z","type":"session_meta","payload":{"id":"01a283a5-a8e7-7cb2-9c22-2d4eef4ee35f","cwd":"/tmp/app","source":"cli"}}` + "\n" +
		`{"timestamp":"2026-12-17T15:01:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"你在等什么?"}]}}}` + "\n" +
		`{"timestamp":"2026-12-17T15:01:05Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"在等真库锁释放"}]}}` + "\n" +
		`{"timestamp":"2026-12-17T15:05:00Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"全部通过"}]}}` + "\n"
	subContent := `{"timestamp":"2026-12-17T15:10:00Z","type":"session_meta","payload":{"id":"01a2848d-aef0-7393-b7f4-3785c2826b11","parent_thread_id":"01a283a5-a8e7-7cb2-9c22-2d4eef4ee35f","cwd":"/tmp/app","source":{"subagent":{"thread_spawn":{"depth":1}}}}}` + "\n"

	if err := os.WriteFile(mainFile, []byte(mainContent), 0o600); err != nil {
		t.Fatalf("write main rollout: %v", err)
	}
	if err := os.WriteFile(subFile, []byte(subContent), 0o600); err != nil {
		t.Fatalf("write sub rollout: %v", err)
	}

	p := New()
	entries, _, err := p.FetchHistory(context.Background(), provider.TranscriptRef{TranscriptPath: mainFile}, 50, nil)
	if err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries (user + commentary + final_answer), got %d: %+v", len(entries), entries)
	}
	if entries[0].Text != "你在等什么?" || entries[1].Text != "在等真库锁释放" || entries[2].Text != "全部通过" {
		t.Fatalf("unexpected history entries: %+v", entries)
	}

	// Verify ResolveSessionByPID skips subagent FD even when subagent FD sorts earlier ("10" < "46").
	if runtime.GOOS == "linux" {
		procRoot := t.TempDir()
		fdDir := filepath.Join(procRoot, "12345", "fd")
		if err := os.MkdirAll(fdDir, 0o755); err != nil {
			t.Fatalf("mkdir fdDir: %v", err)
		}
		_ = os.Symlink(subFile, filepath.Join(fdDir, "10"))
		_ = os.Symlink(mainFile, filepath.Join(fdDir, "46"))

		ns := ResolveSessionByPID(context.Background(), 12345, nil, procRoot)
		if ns == nil || ns.TranscriptPath != mainFile {
			t.Fatalf("expected main rollout %q, got %+v", mainFile, ns)
		}
	}
}
