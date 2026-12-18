package hub

import (
	"context"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/config"
	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/protocol"
)

type questionAnswerTimings struct {
	keyDelay        time.Duration
	questionDelay   time.Duration
	otherInputDelay time.Duration
	verifyDelay     time.Duration
	escapeDelay     time.Duration
	escapeSettle    time.Duration
}

func defaultQuestionAnswerTimings() questionAnswerTimings {
	return questionAnswerTimings{
		keyDelay:        70 * time.Millisecond,
		questionDelay:   200 * time.Millisecond,
		otherInputDelay: 150 * time.Millisecond,
		verifyDelay:     350 * time.Millisecond,
		escapeDelay:     120 * time.Millisecond,
		escapeSettle:    250 * time.Millisecond,
	}
}

// SetQuestionAnswerMode configures how SubmitAnswer delivers answers to interactive agent TUIs ("native" or "escape").
func (h *Hub) SetQuestionAnswerMode(mode string) {
	norm := strings.ToLower(strings.TrimSpace(mode))
	if norm != config.QuestionAnswerModeEscape {
		norm = config.QuestionAnswerModeNative
	}
	h.mu.Lock()
	h.questionAnswerMode = norm
	h.mu.Unlock()
}

// QuestionAnswerMode returns the active question answer submission mode ("native" or "escape").
func (h *Hub) QuestionAnswerMode() string {
	h.mu.RLock()
	mode := h.questionAnswerMode
	h.mu.RUnlock()
	if mode == "" {
		return config.QuestionAnswerModeNative
	}
	return mode
}

func (h *Hub) questionTimingsForExec() questionAnswerTimings {
	h.mu.RLock()
	t := h.questionTimings
	h.mu.RUnlock()
	if t == (questionAnswerTimings{}) {
		return defaultQuestionAnswerTimings()
	}
	return t
}

type nativeQuestionStep struct {
	keys            []string
	customText      string
	usedCustomOther bool
}

func flattenSingleLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"))
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "；")
}

func buildNativeQuestionPlan(prov protocol.ProviderID, q protocol.PendingQuestion, answers map[string]protocol.QuestionAnswer) ([]nativeQuestionStep, string) {
	switch prov {
	case protocol.ProviderAgy, protocol.ProviderClaude, protocol.ProviderCodex, protocol.ProviderPi:
	default:
		return nil, "unsupported provider"
	}
	if len(q.Questions) == 0 {
		return nil, "no questions"
	}

	steps := make([]nativeQuestionStep, 0, len(q.Questions))
	for _, pq := range q.Questions {
		ans, ok := answers[pq.ID]
		if !ok {
			return nil, "incomplete answers"
		}
		customText := flattenSingleLine(ans.CustomText)
		if len(ans.SelectedIDs) == 0 && customText == "" {
			return nil, "incomplete answers"
		}

		// Map selected option IDs to unique 0-based indices in pq.Options.
		optIndex := make(map[string]int, len(pq.Options))
		for i, o := range pq.Options {
			optIndex[o.ID] = i
		}
		seen := make(map[int]bool, len(ans.SelectedIDs))
		indices := make([]int, 0, len(ans.SelectedIDs))
		for _, id := range ans.SelectedIDs {
			idx, found := optIndex[id]
			if !found {
				return nil, "unknown option id"
			}
			if !seen[idx] {
				seen[idx] = true
				indices = append(indices, idx)
			}
		}

		switch {
		case len(indices) > 0 && customText != "":
			// Avoid silently dropping the user's extra custom note in native TUI.
			return nil, "preset with custom note"

		case len(indices) == 0 && customText != "":
			if prov == protocol.ProviderPi {
				return nil, "pi custom text"
			}
			keys := make([]string, 0, len(pq.Options)+1)
			for i := 0; i < len(pq.Options); i++ {
				keys = append(keys, "Down")
			}
			keys = append(keys, "Enter")
			steps = append(steps, nativeQuestionStep{
				keys:            keys,
				customText:      customText,
				usedCustomOther: true,
			})

		case pq.MultiSelect || len(indices) > 1:
			if !pq.MultiSelect && len(indices) > 1 {
				return nil, "multiple selections on single-select"
			}
			slices.Sort(indices)
			keys := make([]string, 0, len(indices)*2+1)
			cur := 0
			for _, idx := range indices {
				for stepDown := 0; stepDown < idx-cur; stepDown++ {
					keys = append(keys, "Down")
				}
				keys = append(keys, "Space")
				cur = idx
			}
			keys = append(keys, "Enter")
			steps = append(steps, nativeQuestionStep{keys: keys})

		default:
			// Single-select preset option.
			idx := indices[0]
			keys := make([]string, 0, idx+1)
			for i := 0; i < idx; i++ {
				keys = append(keys, "Down")
			}
			keys = append(keys, "Enter")
			steps = append(steps, nativeQuestionStep{keys: keys})
		}
	}

	return steps, ""
}

func (h *Hub) captureLiveScreen(ctx context.Context, sess protocol.AgentSession, lines int) (string, bool) {
	if sess.PaneID == "" {
		return "", false
	}
	if lines <= 0 {
		lines = 30
	}
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(sess.MachineID) {
		if capper, ok := m.(mux.Capturer); ok {
			txt, err := capper.CapturePane(ctx, sess.PaneID, lines, false)
			return txt, err == nil
		}
		return "", false
	}

	if cl == nil || !cl.IsOnline(sess.MachineID) {
		return "", false
	}
	var res cluster.CaptureScreenResult
	if err := cl.CallRPC(ctx, sess.MachineID, "captureScreen", cluster.CaptureScreenParams{
		PaneID:   sess.PaneID,
		Lines:    lines,
		KeepANSI: false,
	}, &res); err != nil {
		return "", false
	}
	return res.Text, true
}

var (
	questionANSIOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	questionANSICSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

func normalizeScreenLines(screen string) []string {
	if strings.TrimSpace(screen) == "" {
		return nil
	}
	clean := questionANSIOSCRe.ReplaceAllString(screen, "")
	clean = questionANSICSIRe.ReplaceAllString(clean, "")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	raw := strings.Split(clean, "\n")
	out := make([]string, 0, len(raw))
	for _, l := range raw {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return out
}

var unconditionalQuestionHints = []string{
	"esc to skip",
	"space to toggle",
	"select all that apply",
	"enter to select",
	"enter to submit",
	"enter to confirm",
	"type your own",
	"type something",
	"submit answers",
}

// isQuestionPromptStillOpen checks whether the interactive question TUI appears to remain open
// on screen after native keystrokes. It intentionally does NOT rely on usage.DetectScreenActivity,
// whose "esc to cancel" busy pattern would false-positive on question dialogs that show "Esc to cancel".
func isQuestionPromptStillOpen(afterScreen, beforeScreen string, q protocol.PendingQuestion) bool {
	afterLines := normalizeScreenLines(afterScreen)
	if len(afterLines) == 0 {
		return false
	}
	beforeLines := normalizeScreenLines(beforeScreen)
	if len(beforeLines) > 0 && strings.Join(afterLines, "\n") == strings.Join(beforeLines, "\n") {
		return true
	}

	tail := afterLines
	if len(tail) > 18 {
		tail = tail[len(tail)-18:]
	}
	tailLower := strings.ToLower(strings.Join(tail, "\n"))

	footer := afterLines
	if len(footer) > 6 {
		footer = footer[len(footer)-6:]
	}
	footerLower := strings.ToLower(strings.Join(footer, "\n"))

	// 1. If >= 2 distinct lines in the visible tail display distinct option labels of a question,
	// the option menu has not collapsed (a collapsed multi-select summary like "> A, C" is only 1 line).
	anyOptionOrQuestionVisible := false
	tailLinesLower := make([]string, len(tail))
	for i, l := range tail {
		tailLinesLower[i] = strings.ToLower(l)
	}
	for _, pq := range q.Questions {
		if qt := strings.ToLower(strings.TrimSpace(pq.Question)); qt != "" && strings.Contains(tailLower, qt) {
			anyOptionOrQuestionVisible = true
		}
		matchedLines := make(map[int]bool)
		matchedLabels := make(map[string]bool)
		for _, opt := range pq.Options {
			lbl := strings.ToLower(strings.TrimSpace(opt.Label))
			if lbl == "" {
				continue
			}
			for lineIdx, line := range tailLinesLower {
				if strings.Contains(line, lbl) {
					anyOptionOrQuestionVisible = true
					if !matchedLines[lineIdx] {
						matchedLines[lineIdx] = true
						matchedLabels[lbl] = true
						break
					}
				}
			}
		}
		if len(matchedLabels) >= 2 && len(matchedLines) >= 2 {
			return true
		}
	}

	// 2. Check interactive question-picker footer hints.
	for _, hint := range unconditionalQuestionHints {
		if strings.Contains(footerLower, hint) {
			return true
		}
	}
	if strings.Contains(footerLower, "esc to cancel") && anyOptionOrQuestionVisible {
		return true
	}
	if (strings.Contains(footerLower, "↑/↓") || strings.Contains(footerLower, "up/down")) &&
		(strings.Contains(footerLower, "select") || strings.Contains(footerLower, "navigate") || strings.Contains(footerLower, "choose")) {
		return true
	}

	return false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (h *Hub) deliverEscapeAnswer(ctx context.Context, sess protocol.AgentSession, q protocol.PendingQuestion, answers map[string]protocol.QuestionAnswer, extraEsc bool) {
	answerText := formatQuestionAnswerText(q, answers)
	if answerText == "" {
		return
	}
	t := h.questionTimingsForExec()
	escCount := 1
	if prov := h.getProvider(sess.Provider); prov != nil {
		escCount = prov.DismissQuestionEscCount(len(q.Questions))
	}
	if extraEsc && escCount < 2 {
		escCount = 2
	}
	for i := 0; i < escCount; i++ {
		_ = h.injectLiveKeys(ctx, sess, []string{"Escape"}, "")
		if i+1 < escCount && !sleepCtx(ctx, t.escapeDelay) {
			return
		}
	}
	if !sleepCtx(ctx, t.escapeSettle) {
		return
	}
	if extraEsc {
		if screen, ok := h.captureLiveScreen(ctx, sess, 30); ok && isQuestionPromptStillOpen(screen, "", q) {
			_ = h.injectLiveKeys(ctx, sess, []string{"Escape"}, "")
			if !sleepCtx(ctx, t.escapeSettle) {
				return
			}
		}
	}
	_ = h.injectLivePrompt(ctx, sess, answerText, protocol.DeliveryAuto)
	h.recordInjectedEcho(sess.ID, answerText)
}

func (h *Hub) deliverQuestionAnswer(ctx context.Context, sess protocol.AgentSession, q protocol.PendingQuestion, answers map[string]protocol.QuestionAnswer) {
	mode := h.QuestionAnswerMode()
	if mode == config.QuestionAnswerModeEscape {
		log.Printf("hub: question %s (%s) answered via escape+text (mode=escape)", q.AskID, sess.Provider)
		h.deliverEscapeAnswer(ctx, sess, q, answers, false)
		return
	}

	steps, fallbackReason := buildNativeQuestionPlan(sess.Provider, q, answers)
	if fallbackReason != "" {
		log.Printf("hub: question %s (%s) falling back to escape+text (reason=%s)", q.AskID, sess.Provider, fallbackReason)
		h.deliverEscapeAnswer(ctx, sess, q, answers, false)
		return
	}

	t := h.questionTimingsForExec()
	beforeScreen, beforeOK := h.captureLiveScreen(ctx, sess, 30)

	usedCustomOther := false
	for i, step := range steps {
		if step.usedCustomOther {
			usedCustomOther = true
		}
		for kIdx, k := range step.keys {
			if err := h.injectLiveKeys(ctx, sess, []string{k}, ""); err != nil {
				log.Printf("hub: question %s (%s) native key %q failed: %v; falling back to escape+text", q.AskID, sess.Provider, k, err)
				h.deliverEscapeAnswer(ctx, sess, q, answers, usedCustomOther || len(q.Questions) > 1)
				return
			}
			if kIdx+1 < len(step.keys) && !sleepCtx(ctx, t.keyDelay) {
				return
			}
		}
		if step.customText != "" {
			if !sleepCtx(ctx, t.otherInputDelay) {
				return
			}
			if err := h.injectLiveKeys(ctx, sess, nil, step.customText); err != nil {
				log.Printf("hub: question %s (%s) native custom text failed: %v; falling back to escape+text", q.AskID, sess.Provider, err)
				h.deliverEscapeAnswer(ctx, sess, q, answers, true)
				return
			}
		}
		if i+1 < len(steps) && !sleepCtx(ctx, t.questionDelay) {
			return
		}
	}

	// Claude multi-question AskUserQuestion presents a final review/Submit tab.
	if sess.Provider == protocol.ProviderClaude && len(q.Questions) > 1 {
		if !sleepCtx(ctx, t.questionDelay) {
			return
		}
		if midScreen, midOK := h.captureLiveScreen(ctx, sess, 30); midOK && isQuestionPromptStillOpen(midScreen, "", q) {
			_ = h.injectLiveKeys(ctx, sess, []string{"Enter"}, "")
		}
	}

	if !sleepCtx(ctx, t.verifyDelay) {
		return
	}
	afterScreen, afterOK := h.captureLiveScreen(ctx, sess, 30)
	beforeArg := ""
	if beforeOK {
		beforeArg = beforeScreen
	}
	if afterOK && isQuestionPromptStillOpen(afterScreen, beforeArg, q) {
		log.Printf("hub: question %s (%s) native verification failed (prompt still open); falling back to escape+text", q.AskID, sess.Provider)
		h.deliverEscapeAnswer(ctx, sess, q, answers, usedCustomOther || len(q.Questions) > 1)
		return
	}

	log.Printf("hub: question %s (%s) answered via native keys", q.AskID, sess.Provider)
}
