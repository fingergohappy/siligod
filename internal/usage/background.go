package usage

import (
	"regexp"
	"strconv"
	"strings"
)

// ScreenBackgroundShell represents one explicitly rendered running shell line in a TUI footer
// (e.g. agy's "● [02:41:19] python3 -m http.server 5179 running").
type ScreenBackgroundShell struct {
	Clock   string `json:"clock,omitempty"`
	Command string `json:"command"`
}

// ScreenBackgroundSnapshot summarizes background shell & subagent indicators detected
// from the bottom status/footer zone of a coding agent's tmux pane capture.
type ScreenBackgroundSnapshot struct {
	HasScreen       bool                    `json:"hasScreen"`
	HasPromptChrome bool                    `json:"hasPromptChrome,omitempty"`
	ExplicitZero    bool                    `json:"explicitZero,omitempty"`
	ShellCount      int                     `json:"shellCount,omitempty"`
	SubagentCount   int                     `json:"subagentCount,omitempty"`
	TotalCount      int                     `json:"totalCount,omitempty"`
	ShellLines      []ScreenBackgroundShell `json:"shellLines,omitempty"`
}

var (
	bgAgyShellLineRe      = regexp.MustCompile(`^[●•◉]\s*\[(\d{2}:\d{2}:\d{2})\]\s+(.+?)\s+running\s*$`)
	bgShellCountRe        = regexp.MustCompile(`(?i)\b(\d+)\s+(?:(?:background|running|active|local)\s+)?(?:shells?|bashes?)\b`)
	bgSubagentCountRe     = regexp.MustCompile(`(?i)\b(\d+)\s+(?:(?:background|running|active|local)\s+)?sub-?agents?\b`)
	bgQualAgentCountRe    = regexp.MustCompile(`(?i)\b(\d+)\s+(?:local|background|running|active)\s+agents?\b`)
	bgBareAgentCountRe    = regexp.MustCompile(`(?i)\b(\d+)\s+agents?\b`)
	bgGenericTaskCountRe  = regexp.MustCompile(`(?i)\b(\d+)\s+(?:background|running)\s+tasks?\b`)
	bgPromptChromeHintRe  = regexp.MustCompile(`(?i)(?:\bctx\s+\d|│|\||↓|shift\+tab|orchestrator|opus|fable|sonnet|haiku|gemini|claude|codex|\bbackground\b|\bsub-?agents?\b|\blocal\s+agents?\b)`)
)

func isPromptMarkerLine(line string) bool {
	return line == ">" || line == "❯" || line == "›" ||
		strings.HasPrefix(line, "> ") ||
		strings.HasPrefix(line, "❯ ") ||
		strings.HasPrefix(line, "› ")
}

// DetectScreenBackgroundTasks parses the bottom footer zone of a terminal capture (ANSI allowed)
// to extract live background shell / subagent counts and explicit running shell rows.
func DetectScreenBackgroundTasks(screen string, _ string) ScreenBackgroundSnapshot {
	if strings.TrimSpace(screen) == "" {
		return ScreenBackgroundSnapshot{}
	}
	clean := activityOSCRe.ReplaceAllString(screen, "")
	clean = activityCSIRe.ReplaceAllString(clean, "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")

	rawLines := strings.Split(clean, "\n")
	lines := make([]string, 0, 24)
	for _, l := range rawLines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		lines = append(lines, t)
	}
	if len(lines) == 0 {
		return ScreenBackgroundSnapshot{}
	}
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}

	snap := ScreenBackgroundSnapshot{HasScreen: true}

	// Locate footer zone strictly below the prompt line (or below the highest recent divider)
	// so conversation prose above the prompt never triggers false counts.
	var footer []string
	inStrictFooter := false

	promptIdx := -1
	startPromptScan := len(lines) - 16
	if startPromptScan < 0 {
		startPromptScan = 0
	}
	for i := len(lines) - 1; i >= startPromptScan; i-- {
		if isPromptMarkerLine(lines[i]) {
			promptIdx = i
			break
		}
	}

	if promptIdx >= 0 {
		snap.HasPromptChrome = true
		inStrictFooter = true
		if promptIdx+1 < len(lines) {
			footer = lines[promptIdx+1:]
		}
	} else {
		divIdx := -1
		startDivScan := len(lines) - 10
		if startDivScan < 0 {
			startDivScan = 0
		}
		for i := startDivScan; i < len(lines); i++ {
			if activityDividerRe.MatchString(lines[i]) {
				divIdx = i
				break
			}
		}
		if divIdx >= 0 {
			snap.HasPromptChrome = true
			inStrictFooter = true
			if divIdx+1 < len(lines) {
				footer = lines[divIdx+1:]
			}
		} else {
			start := len(lines) - 4
			if start < 0 {
				start = 0
			}
			footer = lines[start:]
		}
	}

	for _, line := range footer {
		if activityDividerRe.MatchString(line) {
			snap.HasPromptChrome = true
			continue
		}
		if bgPromptChromeHintRe.MatchString(line) {
			snap.HasPromptChrome = true
		}

		// 1. agy explicit running daemon/shell row: "● [02:41:19] <cmd> running"
		if m := bgAgyShellLineRe.FindStringSubmatch(line); len(m) == 3 {
			cmd := strings.TrimSpace(m[2])
			if cmd != "" {
				snap.ShellLines = append(snap.ShellLines, ScreenBackgroundShell{
					Clock:   m[1],
					Command: cmd,
				})
				snap.HasPromptChrome = true
			}
			continue
		}

		// 2. Explicit shell/bash counts.
		for _, m := range bgShellCountRe.FindAllStringSubmatch(line, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				continue
			}
			if n == 0 {
				snap.ExplicitZero = true
			} else if n > snap.ShellCount {
				snap.ShellCount = n
			}
			snap.HasPromptChrome = true
		}

		// 3. Explicit subagent / qualified agent counts.
		for _, re := range []*regexp.Regexp{bgSubagentCountRe, bgQualAgentCountRe} {
			for _, m := range re.FindAllStringSubmatch(line, -1) {
				n, err := strconv.Atoi(m[1])
				if err != nil {
					continue
				}
				if n == 0 {
					snap.ExplicitZero = true
				} else if n > snap.SubagentCount {
					snap.SubagentCount = n
				}
				snap.HasPromptChrome = true
			}
		}
		if inStrictFooter {
			for _, idx := range bgBareAgentCountRe.FindAllStringSubmatchIndex(line, -1) {
				if isNonRunningBareAgentMatch(line, idx[0], idx[1]) {
					continue
				}
				n, err := strconv.Atoi(line[idx[2]:idx[3]])
				if err != nil {
					continue
				}
				if n == 0 {
					snap.ExplicitZero = true
				} else if n > snap.SubagentCount {
					snap.SubagentCount = n
				}
				snap.HasPromptChrome = true
			}
		}

		// 4. Generic "N background tasks" / "N running tasks".
		for _, m := range bgGenericTaskCountRe.FindAllStringSubmatch(line, -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				continue
			}
			if n == 0 {
				snap.ExplicitZero = true
			} else if n > snap.TotalCount {
				snap.TotalCount = n
			}
			snap.HasPromptChrome = true
		}
	}

	if len(snap.ShellLines) > snap.ShellCount {
		snap.ShellCount = len(snap.ShellLines)
	}
	return snap
}

func isNonRunningBareAgentMatch(line string, start, end int) bool {
	before := strings.TrimSpace(line[:start])
	after := strings.TrimSpace(line[end:])

	// Exclude navigation/switcher arrows such as Claude Code v2.1.353's "· ← 3 agents".
	for _, arrow := range []string{"←", "→", "↔", "<-", "->", "⟵", "⟶"} {
		if strings.HasSuffix(before, arrow) {
			return true
		}
	}

	// Exclude inline code / quoted examples inside multi-line prompt content.
	if strings.Contains(before, "`") || strings.Contains(after, "`") {
		return true
	}

	// Exclude non-running or historical qualifiers immediately before/after "N agent(s)".
	beforeFields := strings.Fields(strings.ToLower(before))
	if len(beforeFields) > 0 {
		prev := strings.Trim(beforeFields[len(beforeFields)-1], "·|(),:;\"'")
		switch prev {
		case "past", "recent", "previous", "total", "of", "stopped", "completed",
			"finished", "exited", "killed", "idle", "view", "switch", "manage",
			"show", "open", "from", "no", "all":
			return true
		}
	}
	afterFields := strings.Fields(strings.ToLower(after))
	if len(afterFields) > 0 {
		next := strings.Trim(afterFields[0], "·|(),:;\"'.!?")
		switch next {
		case "finished", "completed", "exited", "stopped", "done", "idle",
			"earlier", "ago", "ended", "terminated", "failed":
			return true
		}
	}
	return false
}
