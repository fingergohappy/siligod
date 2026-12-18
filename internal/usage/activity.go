package usage

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	activityCSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	activityOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

	activityInterruptHintRe = regexp.MustCompile(`(?i)\b(?:esc\s+to\s+(?:interrupt|cancel|abort)|ctrl\+c\s+to\s+(?:interrupt|cancel|stop))\b`)
	activitySpinnerStatusRe = regexp.MustCompile(`(?i)^[✻✳✽✢✶✹•]\s+(?:working|thinking|planning|generating|executing|running|searching|reading|writing|evaluating|compacting|brewing|hatching|pondering)\b.*(?:…|\.\.\.|\(\s*\d+[smh])`)
	activityDividerRe       = regexp.MustCompile(`^[─━═\-]{10,}$`)
	activityInterruptedRe   = regexp.MustCompile(`(?i)^(?:\[\s*)?(?:[✕✗✖×!•●⚠]\s*)?(?:request\s+interrupted(?:\s+by\s+user)?|interrupted(?:\s+by\s+user)?|request\s+cancel(?:l)?ed|operation\s+cancel(?:l)?ed|cancel(?:l)?ed(?:\s+by\s+user)?|generation\s+cancel(?:l)?ed|execution\s+interrupted|turn\s+interrupted|aborted(?:\s+by\s+user)?)(?:\s*\])?[.!。]*$`)
)

func isBrailleSpinnerRune(r rune) bool {
	return r >= '\u2801' && r <= '\u28ff'
}

// DetectScreenActivity inspects a terminal pane tail (ANSI allowed) to determine whether
// a coding agent (agy, claude, codex, pi) is actively working or shows an explicit
// user-interrupted cue right above its input prompt.
func DetectScreenActivity(screen string, _ string) (busy bool, interrupted bool) {
	if strings.TrimSpace(screen) == "" {
		return false, false
	}
	clean := activityOSCRe.ReplaceAllString(screen, "")
	clean = activityCSIRe.ReplaceAllString(clean, "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")

	rawLines := strings.Split(clean, "\n")
	lines := make([]string, 0, 20)
	for _, l := range rawLines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		lines = append(lines, t)
	}
	if len(lines) == 0 {
		return false, false
	}
	if len(lines) > 18 {
		lines = lines[len(lines)-18:]
	}

	// 1. Check bottom 12 non-empty lines for active spinner / interrupt-hint signals.
	busyStart := len(lines) - 12
	if busyStart < 0 {
		busyStart = 0
	}
	for _, line := range lines[busyStart:] {
		if r, _ := utf8.DecodeRuneInString(line); isBrailleSpinnerRune(r) {
			return true, false
		}
		if activityInterruptHintRe.MatchString(line) {
			return true, false
		}
		if activitySpinnerStatusRe.MatchString(line) {
			return true, false
		}
	}

	// 2. When not busy, inspect up to 4 non-empty lines strictly above the prompt box
	// for an explicit user interrupt / cancel marker.
	promptTop := len(lines)
	// Walk from bottom to find the prompt divider (───) or prompt marker (>, ❯, ›).
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if activityDividerRe.MatchString(l) {
			// If there is another divider 1-2 lines above (wrapping the prompt input line),
			// step above that upper divider too.
			promptTop = i
			for j := i - 1; j >= 0 && i-j <= 3; j-- {
				if activityDividerRe.MatchString(lines[j]) {
					promptTop = j
				}
			}
			break
		}
		if l == ">" || l == "❯" || l == "›" || strings.HasPrefix(l, "❯ ") || strings.HasPrefix(l, "› ") {
			promptTop = i
			if i > 0 && activityDividerRe.MatchString(lines[i-1]) {
				promptTop = i - 1
			}
			break
		}
	}

	checkStart := promptTop - 4
	if checkStart < 0 {
		checkStart = 0
	}
	for i := checkStart; i < promptTop; i++ {
		l := lines[i]
		if len(l) <= 120 && activityInterruptedRe.MatchString(l) {
			return false, true
		}
	}
	return false, false
}
