package pi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/provider"
)

func TestPiLazyFlushFirstTurnOffsetZeroAnchoring(t *testing.T) {
	dir := t.TempDir()
	env := provider.EnvMap{"HOME": dir, "PI_CODING_AGENT_DIR": filepath.Join(dir, ".pi", "agent")}
	transcript := filepath.Join(dir, "sessions", "turn1.jsonl")
	ref := provider.TranscriptRef{PaneID: "%5", SessionID: "s1", TranscriptPath: transcript}

	p := New()
	// 1. Before file exists on disk, PollTranscript anchors at offset=0 with empty Source.
	res1, err := p.PollTranscript(context.Background(), ref, nil, env)
	if err != nil || res1 == nil || res1.NextCursor == nil || res1.NextCursor.Offset != 0 || res1.Source != "" {
		t.Fatalf("expected offset=0 lazy anchor with empty Source, got %+v err=%v", res1, err)
	}

	// 2. Pi flushes turn #1 to disk. Next poll using res1.NextCursor reads turn #1 without swallowing it!
	_ = os.MkdirAll(filepath.Dir(transcript), 0o755)
	firstTurn := `{"type":"message","message":{"role":"user","content":"hello pi"}}` + "\n" +
		`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"hi from pi"}]}}` + "\n"
	_ = os.WriteFile(transcript, []byte(firstTurn), 0o600)

	res2, err := p.PollTranscript(context.Background(), ref, res1.NextCursor, env)
	if err != nil || res2 == nil || len(res2.Entries) != 2 || res2.Source != transcript {
		t.Fatalf("expected 2 entries from turn #1 after flush, got %+v err=%v", res2, err)
	}
	if res2.Entries[0].Text != "hello pi" || res2.Entries[1].Text != "hi from pi" {
		t.Fatalf("unexpected turn #1 entries: %+v", res2.Entries)
	}
}

func TestPiThinkingLevelMapAndNonInteractiveDetect(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	levels := ComputeSupportedThinkingLevels(true, map[string]*string{
		"minimal": nil, // Explicit JSON null -> excluded
		"xhigh":   strPtr("high"),
	})
	if slices.Contains(levels, "minimal") || !slices.Contains(levels, "xhigh") || slices.Contains(levels, "max") {
		t.Fatalf("unexpected thinking levels: %v", levels)
	}

	p := New()
	// Non-interactive `pi --list-models` must be ignored.
	hit := p.Detect(provider.DetectContext{
		PaneID:  "%1",
		PanePID: 100,
		PaneTTY: "/dev/pts/1",
		ProcessTree: []proc.ProcNode{
			{PID: 100, PPID: 1, Stat: "Ss", TTY: "pts/1", Comm: "zsh", Args: "-zsh"},
			{PID: 101, PPID: 100, Stat: "S+", TTY: "pts/1", Comm: "pi", Args: "pi --list-models"},
		},
	})
	if hit != nil {
		t.Fatalf("expected nil for non-interactive pi --list-models, got %+v", hit)
	}

	// Interactive pi matches cleanly.
	hit2 := p.Detect(provider.DetectContext{
		PaneID:  "%1",
		PanePID: 100,
		PaneTTY: "/dev/pts/1",
		ProcessTree: []proc.ProcNode{
			{PID: 100, PPID: 1, Stat: "Ss", TTY: "pts/1", Comm: "zsh", Args: "-zsh"},
			{PID: 102, PPID: 100, Stat: "S+", TTY: "pts/1", Comm: "pi", Args: "pi"},
		},
	})
	if hit2 == nil || hit2.PID != 102 {
		t.Fatalf("expected interactive pi PID 102, got %+v", hit2)
	}

	if got := EncodeCwd("/home/user/projects/siligod"); got != "--home-user-projects-siligod--" {
		t.Fatalf("EncodeCwd = %q", got)
	}
	if cmd := p.BuildSwitchModelCommand(provider.ModelFamilyOption{ID: "google/gemini-4-neon"}, "high"); cmd != "/model google/gemini-4-neon" {
		t.Fatalf("BuildSwitchModelCommand must not append :thinking, got %q", cmd)
	}
}

func TestPiExtensionInstallAndCommandsDiscovery(t *testing.T) {
	home := t.TempDir()
	agentDir := filepath.Join(home, ".pi", "agent")
	env := provider.EnvMap{"HOME": home, "PI_CODING_AGENT_DIR": agentDir}
	p := New()

	r1 := p.InstallHook(provider.HookInstallContext{Env: env})
	if len(r1) != 1 || r1[0].Action != "created" {
		t.Fatalf("expected created extension, got %+v", r1)
	}
	r2 := p.InstallHook(provider.HookInstallContext{Env: env})
	if len(r2) != 1 || r2[0].Action != "unchanged" {
		t.Fatalf("expected unchanged on second install, got %+v", r2)
	}
	r3 := p.UninstallHook(provider.HookInstallContext{Env: env})
	if len(r3) != 1 || r3[0].Action != "removed" {
		t.Fatalf("expected removed extension, got %+v", r3)
	}

	cwd := t.TempDir()
	_ = os.MkdirAll(filepath.Join(cwd, ".pi", "prompts"), 0o755)
	_ = os.WriteFile(filepath.Join(cwd, ".pi", "prompts", "review.md"), []byte("---\ndescription: Review code\n---\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(cwd, ".pi", "skills", "deploy"), 0o755)
	_ = os.WriteFile(filepath.Join(cwd, ".pi", "skills", "deploy", "SKILL.md"), []byte("---\nname: ship-it\ndescription: Deploy app\n---\n"), 0o600)

	cmds := p.DiscoverCommands(cwd, "", env)
	if len(cmds) != 2 || cmds[0].Cmd != "/review" || cmds[1].Cmd != "/skill:ship-it" {
		t.Fatalf("unexpected pi commands: %+v", cmds)
	}
}
