package usage

import "testing"

func TestDetectScreenBackgroundTasks(t *testing.T) {
	t.Run("agy explicit running shell rows", func(t *testing.T) {
		screen := `
  上次登录态已经过期，请确认后再继续。
────────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────────
  ● [02:41:19] python3 -m http.server 5179 running
  ● [02:34:17] cd /home/finger/app && pnpm dev running
────────────────────────────────────────────────────────────
Orchestrator (Neon) │ ctx ███░░░░░ 34% (353k/1M) │ 5h ████████ 99%
`
		got := DetectScreenBackgroundTasks(screen, "agy")
		if !got.HasScreen || !got.HasPromptChrome {
			t.Fatalf("expected HasScreen & HasPromptChrome true, got %+v", got)
		}
		if got.ShellCount != 2 || len(got.ShellLines) != 2 {
			t.Fatalf("expected 2 shells, got %+v", got)
		}
		if got.ShellLines[0].Clock != "02:41:19" || got.ShellLines[0].Command != "python3 -m http.server 5179" {
			t.Fatalf("unexpected shell line 0: %+v", got.ShellLines[0])
		}
		if got.ShellLines[1].Clock != "02:34:17" || got.ShellLines[1].Command != "cd /home/finger/app && pnpm dev" {
			t.Fatalf("unexpected shell line 1: %+v", got.ShellLines[1])
		}
		if got.SubagentCount != 0 || got.TotalCount != 0 {
			t.Fatalf("unexpected extra counts: %+v", got)
		}
	})

	t.Run("claude footer background tasks and local agent", func(t *testing.T) {
		screen := `
  Running verification...
────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────
  2 background tasks (↓ to manage) · 1 local agent
  ~/code/app | main | Opus 5.5/high | ctx 42%
`
		got := DetectScreenBackgroundTasks(screen, "claude")
		if !got.HasScreen || !got.HasPromptChrome {
			t.Fatalf("expected HasScreen & HasPromptChrome true, got %+v", got)
		}
		if got.TotalCount != 2 || got.SubagentCount != 1 {
			t.Fatalf("expected total=2 subagents=1, got %+v", got)
		}
	})

	t.Run("explicit shells and subagents in footer", func(t *testing.T) {
		screen := "\x1b[32m❯ \x1b[0m\n────────────────────────────────────────────────────────────\n3 shells · 2 subagents · ctx 20%\n"
		got := DetectScreenBackgroundTasks(screen, "agy")
		if got.ShellCount != 3 || got.SubagentCount != 2 {
			t.Fatalf("expected 3 shells and 2 subagents, got %+v", got)
		}
	})

	t.Run("explicit zero indicator", func(t *testing.T) {
		screen := "❯ \n────────────────────────────────────────\n0 background tasks · ctx 12%\n"
		got := DetectScreenBackgroundTasks(screen, "claude")
		if !got.ExplicitZero || got.TotalCount != 0 || got.ShellCount != 0 || got.SubagentCount != 0 {
			t.Fatalf("expected ExplicitZero with 0 counts, got %+v", got)
		}
	})

	t.Run("clean idle prompt with prose above does not false-positive", func(t *testing.T) {
		screen := `
  We launched 3 agents and 2 shells earlier and 4 background tasks finished.
  All tests passed cleanly.
────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────
  ~/code/app | main | Opus 5.5/high | ctx 42%
`
		got := DetectScreenBackgroundTasks(screen, "claude")
		if !got.HasScreen || !got.HasPromptChrome {
			t.Fatalf("expected HasScreen & HasPromptChrome true, got %+v", got)
		}
		if got.ShellCount != 0 || got.SubagentCount != 0 || got.TotalCount != 0 || len(got.ShellLines) != 0 {
			t.Fatalf("expected zero counts from prose above prompt, got %+v", got)
		}
	})

	t.Run("claude nav arrow agents footer does not false-positive", func(t *testing.T) {
		screen := `
────────────────────────────────────────────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────────────────────────────────────────────
  ~/code/mycode/ibnk/ibnk-api | testing ?1 | Opus 5.5/high | ctx 47% | 5h 95%/3h2m
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← 3 agents
`
		got := DetectScreenBackgroundTasks(screen, "claude")
		if !got.HasScreen || !got.HasPromptChrome {
			t.Fatalf("expected HasScreen & HasPromptChrome true, got %+v", got)
		}
		if got.SubagentCount != 0 || got.ShellCount != 0 || got.TotalCount != 0 {
			t.Fatalf("expected 0 counts for '← 3 agents' navigation hint, got %+v", got)
		}
	})

	t.Run("quoted and historical agent counts do not false-positive", func(t *testing.T) {
		screen := stringsJoinLines(
			"❯ ",
			"────────────────────────────────────────────────",
			"  `⏵⏵ bypass permissions on · ← 3 agents`",
			"  past 2 agents finished earlier · ctx 20%",
		)
		got := DetectScreenBackgroundTasks(screen, "agy")
		if got.SubagentCount != 0 || got.ShellCount != 0 || got.TotalCount != 0 {
			t.Fatalf("expected 0 counts for quoted/historical agent mentions, got %+v", got)
		}
	})

	t.Run("empty screen", func(t *testing.T) {
		got := DetectScreenBackgroundTasks("   \n\t ", "agy")
		if got.HasScreen {
			t.Fatalf("expected HasScreen=false for blank screen, got %+v", got)
		}
	})
}

func stringsJoinLines(lines ...string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "\n"
		}
		out += l
	}
	return out
}
