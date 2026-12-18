package usage

import "testing"

func TestDetectScreenActivity(t *testing.T) {
	cases := []struct {
		name            string
		provider        string
		screen          string
		wantBusy        bool
		wantInterrupted bool
	}{
		{
			name:     "agy running with braille spinner",
			provider: "agy",
			screen: `
● Used EnterPlanMode (Plan mode is on.)
⢿  Working...
────────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────────
Orchestrator (Neon) │ ctx ████░░░░ 50% (519k/1M) │ 5h ███████░ 90%
`,
			wantBusy:        true,
			wantInterrupted: false,
		},
		{
			name:     "agy idle with background daemon lines saying running",
			provider: "agy",
			screen: `
  上次登录态已经过期，请确认后再继续。
────────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────────
  ● [02:41:19] python3 -m http.server 5179 running
  ● [02:34:17] cd /home/finger/app && pnpm dev running
────────────────────────────────────────────────────────────
Orchestrator (Neon) │ ctx ███░░░░░ 34% (353k/1M) │ 5h ████████ 99%
`,
			wantBusy:        false,
			wantInterrupted: false,
		},
		{
			name:     "claude idle prompt",
			provider: "claude",
			screen: `
  All tests passed cleanly.
────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────
  ~/code/app | main | Opus 5.5/high | ctx 42%
`,
			wantBusy:        false,
			wantInterrupted: false,
		},
		{
			name:     "claude running with esc to interrupt",
			provider: "claude",
			screen: `
✽ Thinking… (12s · esc to interrupt)
────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────
  ~/code/app | main | Opus 5.5/high | ctx 42%
`,
			wantBusy:        true,
			wantInterrupted: false,
		},
		{
			name:     "codex idle Worked for 15s",
			provider: "codex",
			screen: `
  Worked for 15s • Dec 13 at 5:24 AM

› Ask Codex to do anything

  GPT-6.3-Astra high · Context 82% left · main
`,
			wantBusy:        false,
			wantInterrupted: false,
		},
		{
			name:     "codex running",
			provider: "codex",
			screen: `
• Working (12s • esc to interrupt)
› 
  GPT-6.3-Astra high · Context 82% left · main
`,
			wantBusy:        true,
			wantInterrupted: false,
		},
		{
			name:     "pi running with braille spinner",
			provider: "pi",
			screen: `
⠋ Thinking...
────────────────────────────────────────────────────────────
────────────────────────────────────────────────────────────
`,
			wantBusy:        true,
			wantInterrupted: false,
		},
		{
			name:     "explicit interrupt cue above prompt",
			provider: "claude",
			screen: `
  Running build...
  [Request interrupted by user]
────────────────────────────────────────────────────────────
❯ 
────────────────────────────────────────────────────────────
  ~/code/app | main | ctx 42%
`,
			wantBusy:        false,
			wantInterrupted: true,
		},
		{
			name:     "agy request cancelled above prompt",
			provider: "agy",
			screen: `
  ✕ Request cancelled
────────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────────
Orchestrator (Neon) │ ctx 50%
`,
			wantBusy:        false,
			wantInterrupted: true,
		},
	}

	for _, tc := range cases {
		busy, interrupted := DetectScreenActivity(tc.screen, tc.provider)
		if busy != tc.wantBusy || interrupted != tc.wantInterrupted {
			t.Errorf("%s: got (busy=%v, interrupted=%v), want (busy=%v, interrupted=%v)",
				tc.name, busy, interrupted, tc.wantBusy, tc.wantInterrupted)
		}
	}
}
