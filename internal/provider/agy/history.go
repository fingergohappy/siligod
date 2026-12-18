package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

var (
	agyFdUUIDRe     = regexp.MustCompile(`(?i)antigravity-cli/(?:presence|conversations)/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.(?:lock|db)$`)
	userRequestRe   = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	systemMsgRe     = regexp.MustCompile(`(?i)^\s*<SYSTEM_MESSAGE>`)
	metaLineSkipRe  = regexp.MustCompile(`(?i)^(Created At|Completed At|Log output):`)
	exitCodeRe      = regexp.MustCompile(`(?i)Command exited with code (\d+)`)
	cmdOutputLineRe = regexp.MustCompile(`(?i)^Command output:`)
	errorHintRe     = regexp.MustCompile(`(?i)(Encountered error|Error:|TypeError:|SyntaxError:|FAIL\b)`)

	agyToolArgKeys = map[string]string{
		"run_command": "CommandLine",
		"read_file":   "Path",
		"write_file":  "Path",
		"edit_file":   "Path",
		"search_web":  "query",
	}
)

// ResolveAgyTranscript locates transcript.jsonl (or transcript_full.jsonl) for an agy conversation.
func ResolveAgyTranscript(ref provider.TranscriptRef, env provider.EnvMap) string {
	if ref.TranscriptPath != "" {
		if _, err := os.Stat(ref.TranscriptPath); err == nil {
			return ref.TranscriptPath
		}
	}
	if ref.SessionID != "" {
		base := filepath.Join(provider.UserHome(env), ".gemini", "antigravity-cli", "brain", ref.SessionID, ".system_generated", "logs")
		if p := filepath.Join(base, "transcript.jsonl"); fileExists(p) {
			return p
		}
		if p := filepath.Join(base, "transcript_full.jsonl"); fileExists(p) {
			return p
		}
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ResolveNativeSession inspects open file descriptors of agentPID for an agy conversation UUID.
func (p *Provider) ResolveNativeSession(ctx context.Context, _ string, agentPID int, _ string, _ bool, env provider.EnvMap) *provider.NativeSession {
	return ResolveAgySessionByPID(ctx, agentPID, env, "")
}

// ResolveAgySessionByPID resolves an agy session ID from open lock/db files (procRoot injectable for tests).
func ResolveAgySessionByPID(ctx context.Context, agentPID int, env provider.EnvMap, procRoot string) *provider.NativeSession {
	if agentPID <= 1 {
		return nil
	}
	paths, err := proc.ReadOpenFiles(ctx, agentPID, procRoot)
	if err != nil {
		return nil
	}
	for _, target := range paths {
		if m := agyFdUUIDRe.FindStringSubmatch(target); len(m) == 2 {
			sid := m[1]
			tp := ResolveAgyTranscript(provider.TranscriptRef{SessionID: sid}, env)
			return &provider.NativeSession{SessionID: sid, TranscriptPath: tp}
		}
	}
	return nil
}

// NormalizeHook converts raw agy camelCase hook JSON into a unified NormalizedHookEvent.
func (p *Provider) NormalizeHook(raw map[string]any) *provider.NormalizedHookEvent {
	if raw == nil {
		return nil
	}
	name, _ := raw["hookEventName"].(string)
	if strings.TrimSpace(name) == "" {
		return nil
	}
	ev := &provider.NormalizedHookEvent{
		ProviderID:     protocol.ProviderAgy,
		PaneID:         asStr(raw["paneId"]),
		SessionID:      asStr(raw["conversationId"]),
		TranscriptPath: asStr(raw["transcriptPath"]),
		Cwd:            asStr(raw["cwd"]),
		TS:             time.Now().UTC().Format(time.RFC3339),
	}
	switch name {
	case "SessionStart":
		ev.Type = provider.HookSessionStart
	case "PreInvocation":
		ev.Type = provider.HookUserPrompt
	case "PostToolUse":
		ev.Type = provider.HookToolUse
		if tc, ok := raw["toolCall"].(map[string]any); ok {
			ev.Summary = asStr(tc["name"])
		}
	case "Stop":
		termReason := asStr(raw["terminationReason"])
		errStr := asStr(raw["error"])
		if termReason == "ERROR" || errStr != "" {
			ev.Type = provider.HookError
			if errStr != "" {
				ev.Summary = errStr
			} else {
				ev.Summary = termReason
			}
		} else {
			ev.Type = provider.HookTurnDone
			ev.Summary = termReason
		}
	default:
		return nil
	}
	return ev
}

type agyRecord struct {
	StepIndex       *int          `json:"step_index"`
	Source          string        `json:"source"`
	Type            string        `json:"type"`
	Status          string        `json:"status"`
	CreatedAt       string        `json:"created_at"`
	Thinking        string        `json:"thinking"`
	Content         string        `json:"content"`
	ToolCalls       []agyToolCall `json:"tool_calls"`
	TruncatedFields []string      `json:"truncated_fields"`
}

type agyToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

// ParseAgyLines parses compact agy transcript JSONL lines, back-looking up truncated_fields in sibling transcript_full.jsonl.
func ParseAgyLines(lines []string, transcriptFile string) []provider.ChatEntry {
	records := make([]agyRecord, 0, len(lines))
	needFull := make(map[int]struct{})

	for _, line := range lines {
		var rec agyRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		records = append(records, rec)
		if rec.StepIndex != nil {
			if slices.Contains(rec.TruncatedFields, "content") &&
				(rec.Type == "PLANNER_RESPONSE" || rec.Type == "USER_INPUT") {
				needFull[*rec.StepIndex] = struct{}{}
			} else if slices.Contains(rec.TruncatedFields, "tool_calls") && rec.Type == "PLANNER_RESPONSE" {
				for _, tc := range rec.ToolCalls {
					if tc.Name == "edit_file" || tc.Name == "write_file" || tc.Name == "ask_question" {
						needFull[*rec.StepIndex] = struct{}{}
						break
					}
				}
			}
		}
	}

	var fullMap map[int]map[string]any
	if len(needFull) > 0 && transcriptFile != "" {
		fullFile := filepath.Join(filepath.Dir(transcriptFile), "transcript_full.jsonl")
		fullMap = provider.FindRecordsByStepIndex(fullFile, needFull)
	}

	var out []provider.ChatEntry
	for _, rec := range records {
		content := rec.Content
		toolCalls := rec.ToolCalls
		if rec.StepIndex != nil && fullMap != nil {
			if fullRec, ok := fullMap[*rec.StepIndex]; ok {
				if fc, ok := fullRec["content"].(string); ok {
					content = fc
				}
				if rawTCs, ok := fullRec["tool_calls"]; ok {
					if b, err := json.Marshal(rawTCs); err == nil {
						var fullTCs []agyToolCall
						if json.Unmarshal(b, &fullTCs) == nil && len(fullTCs) > 0 {
							toolCalls = fullTCs
						}
					}
				}
			}
		}
		ts := rec.CreatedAt

		switch {
		case rec.Type == "USER_INPUT" && rec.Source == "USER_EXPLICIT":
			for _, req := range extractAgyUserRequests(content) {
				out = append(out, provider.ChatEntry{Role: "user", Text: req, TS: ts})
			}

		case rec.Type == "PLANNER_RESPONSE" && rec.Source == "MODEL":
			if strings.TrimSpace(rec.Thinking) != "" {
				out = append(out, provider.ChatEntry{Role: "thinking", Text: provider.ClipLine(rec.Thinking, 140), TS: ts})
			}
			hasTools := len(toolCalls) > 0
			trimmed := strings.TrimSpace(content)

			var askQs []protocol.PromptQuestion
			for _, tc := range toolCalls {
				if tc.Name == "ask_question" {
					askQs = provider.ParseAskQuestions(tc.Args)
					break
				}
			}
			if trimmed != "" && len(askQs) == 0 {
				isFinal := !hasTools
				out = append(out, provider.ChatEntry{Role: "assistant", Text: trimmed, IsFinal: &isFinal, TS: ts})
			}
			for _, tc := range toolCalls {
				if tc.Name == "ask_question" && len(askQs) > 0 {
					out = append(out, provider.ChatEntry{Role: "question", Text: trimmed, Questions: askQs, TS: ts})
					continue
				}
				lbl := summarizeAgyTool(tc)
				out = append(out, provider.ChatEntry{
					Role:      "tool",
					Text:      lbl,
					ToolLabel: lbl,
					ToolDiffs: extractAgyToolDiffs(tc),
					TS:        ts,
				})
			}

		case rec.Type == "GENERIC" && rec.Source == "MODEL" && strings.TrimSpace(content) != "":
			if text, isErr, ok := summarizeAgyToolResult(content); ok {
				out = append(out, provider.ChatEntry{Role: "tool_result", Text: text, IsError: isErr, TS: ts})
			}
		}
	}
	return out
}

func extractAgyUserRequests(content string) []string {
	matches := userRequestRe.FindAllStringSubmatch(content, -1)
	if len(matches) > 0 {
		out := make([]string, 0, len(matches))
		for _, m := range matches {
			if t := strings.TrimSpace(m[1]); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	if systemMsgRe.MatchString(content) {
		return nil
	}
	if t := strings.TrimSpace(content); t != "" {
		return []string{t}
	}
	return nil
}

func summarizeAgyTool(tc agyToolCall) string {
	name := strings.TrimSpace(tc.Name)
	if name == "" {
		name = "tool"
	}
	var arg string
	if prefKey, ok := agyToolArgKeys[name]; ok {
		if v, ok := tc.Args[prefKey].(string); ok && strings.TrimSpace(v) != "" {
			arg = v
		}
	}
	if arg == "" && len(tc.Args) > 0 {
		keys := make([]string, 0, len(tc.Args))
		for k := range tc.Args {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if v, ok := tc.Args[k].(string); ok && strings.TrimSpace(v) != "" {
				arg = v
				break
			}
		}
	}
	if arg == "" {
		return name
	}
	return fmt.Sprintf("%s(%s)", name, provider.ClipLine(arg, 80))
}

func summarizeAgyToolResult(content string) (string, bool, bool) {
	rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		t := strings.TrimSpace(l)
		if t == "" || metaLineSkipRe.MatchString(t) {
			continue
		}
		lines = append(lines, t)
	}
	if len(lines) == 0 {
		return "", false, false
	}

	joined := strings.Join(lines, "\n")
	exitMatch := exitCodeRe.FindStringSubmatch(joined)
	hasExit := len(exitMatch) == 2
	exitCode := 0
	if hasExit {
		exitCode, _ = strconv.Atoi(exitMatch[1])
	}
	isErr := (hasExit && exitCode != 0) || errorHintRe.MatchString(lines[0])

	if hasExit {
		detail := ""
		for i, l := range lines {
			if cmdOutputLineRe.MatchString(l) {
				for j := i + 1; j < len(lines); j++ {
					if lines[j] != "" && !strings.HasPrefix(lines[j], ">") {
						detail = lines[j]
						break
					}
				}
				break
			}
		}
		if detail != "" {
			return provider.ClipLine(fmt.Sprintf("exit %d · %s", exitCode, detail), 100), isErr, true
		}
		return fmt.Sprintf("exit %d", exitCode), isErr, true
	}
	return provider.ClipLine(lines[0], 100), isErr, true
}

type agyLineMeta struct {
	StepIndex       *int            `json:"step_index"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	Content         string          `json:"content"`
	ToolCalls       json.RawMessage `json:"tool_calls"`
	TruncatedFields []string        `json:"truncated_fields"`
}

func parseAgyLineMeta(line string) (agyLineMeta, bool) {
	var meta agyLineMeta
	if err := json.Unmarshal([]byte(line), &meta); err != nil {
		return agyLineMeta{}, false
	}
	return meta, true
}

func hasNonEmptyToolCalls(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null" && trimmed != "[]"
}

func isTerminalAgyStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "", "DONE", "ERROR", "CANCELED", "CANCELLED", "INVALID":
		return true
	default:
		return false
	}
}

// isAgyLinePending reports whether an agy transcript line represents an in-flight / mutable step
// that has not yet reached its final content (e.g. a RUNNING PLANNER_RESPONSE or foreground tool)
// and therefore must NOT advance LastStepIndex or Offset past it.
func isAgyLinePending(meta agyLineMeta, hasLaterStep bool) bool {
	switch meta.Type {
	case "PLANNER_RESPONSE":
		if !isTerminalAgyStatus(meta.Status) {
			return true
		}
		upper := strings.ToUpper(strings.TrimSpace(meta.Status))
		if (upper == "" || upper == "DONE") &&
			strings.TrimSpace(meta.Content) == "" &&
			!hasNonEmptyToolCalls(meta.ToolCalls) &&
			len(meta.TruncatedFields) == 0 &&
			!hasLaterStep {
			return true
		}
		return false

	case "GENERIC":
		if !isTerminalAgyStatus(meta.Status) {
			if hasLaterStep {
				return false
			}
			if strings.Contains(strings.ToLower(meta.Content), "running as a background task") {
				return false
			}
			return true
		}
		return false

	default:
		return !isTerminalAgyStatus(meta.Status) && !hasLaterStep
	}
}

// scanAgyTailForAnchor finds the byte offset and max step_index of the last completed step in the
// tail of file, stopping right before any trailing in-flight step so it will be delivered once DONE.
func scanAgyTailForAnchor(file string) (offset int64, lastStep *int, modTimeNs int64) {
	lines, endOffsets, baseOffset, mtimeNs := provider.ReadCompleteTailLinesWithOffsets(file, 64)
	if len(lines) == 0 {
		return 0, nil, mtimeNs
	}
	offset = baseOffset
	hasMax := false
	maxStep := 0
	for i, line := range lines {
		meta, valid := parseAgyLineMeta(line)
		if !valid {
			continue
		}
		if isAgyLinePending(meta, i+1 < len(lines)) {
			break
		}
		offset = endOffsets[i]
		if meta.StepIndex != nil && (!hasMax || *meta.StepIndex > maxStep) {
			maxStep = *meta.StepIndex
			hasMax = true
		}
	}
	if hasMax {
		ms := maxStep
		lastStep = &ms
	}
	return offset, lastStep, mtimeNs
}

func recoverAgyTailAfterRewrite(file string, prevStep int) (newLines []string, nextOffset int64, nextMaxStep int, modTimeNs int64) {
	lines, endOffsets, baseOffset, mtimeNs := provider.ReadCompleteTailLinesWithOffsets(file, 500)
	nextOffset = baseOffset
	nextMaxStep = prevStep
	newLines = make([]string, 0)
	for i, line := range lines {
		meta, valid := parseAgyLineMeta(line)
		if !valid || meta.StepIndex == nil {
			continue
		}
		step := *meta.StepIndex
		if step <= prevStep {
			nextOffset = endOffsets[i]
			continue
		}
		if isAgyLinePending(meta, i+1 < len(lines)) {
			break
		}
		newLines = append(newLines, line)
		nextOffset = endOffsets[i]
		if step > nextMaxStep {
			nextMaxStep = step
		}
	}
	return newLines, nextOffset, nextMaxStep, mtimeNs
}

func (p *Provider) PollTranscript(_ context.Context, ref provider.TranscriptRef, cursor *provider.StreamCursor, env provider.EnvMap) (*provider.TranscriptPollResult, error) {
	if ref.SessionID == "" && ref.TranscriptPath == "" {
		return nil, nil
	}
	file := ResolveAgyTranscript(ref, env)
	if file == "" {
		return nil, nil
	}
	res := provider.ReadIncremental(file, cursor, 0)
	if res == nil {
		return nil, nil
	}
	c := res.Cursor.Clone()

	// Case 1: True fresh anchor (new file or nil cursor). Record tail max completed step_index
	// and stop before any trailing RUNNING step without replaying history.
	if res.Fresh && !res.Truncated {
		off, lastStep, mtimeNs := scanAgyTailForAnchor(file)
		if off > 0 || lastStep != nil {
			c.Offset = off
		}
		c.LastStepIndex = lastStep
		if mtimeNs != 0 {
			c.ModTimeUnixNano = mtimeNs
		}
		return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
	}

	// Case 2: In-place shrink/rewrite (cursor.Offset > size && size > 0) OR same-size in-place rewrite (mtime changed).
	if res.Truncated || res.ModifiedInPlace {
		if cursor != nil && cursor.LastStepIndex != nil {
			newLines, nextOffset, maxStep, mtimeNs := recoverAgyTailAfterRewrite(file, *cursor.LastStepIndex)
			c.Offset = nextOffset
			ms := maxStep
			c.LastStepIndex = &ms
			if mtimeNs != 0 {
				c.ModTimeUnixNano = mtimeNs
			}
			if len(newLines) == 0 {
				return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
			}
			return &provider.TranscriptPollResult{
				NextCursor: &c,
				Entries:    ParseAgyLines(newLines, file),
				Source:     file,
			}, nil
		}
		off, lastStep, mtimeNs := scanAgyTailForAnchor(file)
		if off > 0 || lastStep != nil {
			c.Offset = off
		}
		c.LastStepIndex = lastStep
		if mtimeNs != 0 {
			c.ModTimeUnixNano = mtimeNs
		}
		return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
	}

	// Case 3: No new complete lines yet; upgrade legacy cursors missing LastStepIndex.
	if len(res.Lines) == 0 {
		if c.LastStepIndex == nil && c.Offset > 0 {
			_, lastStep, mtimeNs := scanAgyTailForAnchor(file)
			c.LastStepIndex = lastStep
			if mtimeNs != 0 {
				c.ModTimeUnixNano = mtimeNs
			}
		}
		return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
	}

	// Case 4: Normal incremental lines. If the first line is malformed JSON (mid-line byte shift)
	// or jumps past prevStep+1 (exact-line-boundary skip over an intervening rewritten/inserted step),
	// recover cleanly via tail scan.
	if cursor != nil && cursor.LastStepIndex != nil {
		firstMeta, firstValid := parseAgyLineMeta(res.Lines[0])
		if !firstValid || (firstMeta.StepIndex != nil && *firstMeta.StepIndex > *cursor.LastStepIndex+1) {
			newLines, nextOffset, maxStep, mtimeNs := recoverAgyTailAfterRewrite(file, *cursor.LastStepIndex)
			c.Offset = nextOffset
			ms := maxStep
			c.LastStepIndex = &ms
			if mtimeNs != 0 {
				c.ModTimeUnixNano = mtimeNs
			}
			if len(newLines) == 0 {
				return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
			}
			return &provider.TranscriptPollResult{
				NextCursor: &c,
				Entries:    ParseAgyLines(newLines, file),
				Source:     file,
			}, nil
		}
	}

	nextOffset := int64(0)
	if cursor != nil {
		nextOffset = cursor.Offset
	}
	hasMax := c.LastStepIndex != nil
	maxStep := 0
	if hasMax {
		maxStep = *c.LastStepIndex
	}
	filtered := make([]string, 0, len(res.Lines))
	for i, line := range res.Lines {
		meta, valid := parseAgyLineMeta(line)
		if !valid {
			if i < len(res.LineEndOffsets) {
				nextOffset = res.LineEndOffsets[i]
			}
			continue
		}
		if cursor != nil && cursor.LastStepIndex != nil && meta.StepIndex != nil && *meta.StepIndex <= *cursor.LastStepIndex {
			if i < len(res.LineEndOffsets) {
				nextOffset = res.LineEndOffsets[i]
			}
			continue
		}
		if isAgyLinePending(meta, i+1 < len(res.Lines)) {
			break
		}
		filtered = append(filtered, line)
		if i < len(res.LineEndOffsets) {
			nextOffset = res.LineEndOffsets[i]
		}
		if meta.StepIndex != nil && (!hasMax || *meta.StepIndex > maxStep) {
			maxStep = *meta.StepIndex
			hasMax = true
		}
	}
	c.Offset = nextOffset
	if hasMax {
		ms := maxStep
		c.LastStepIndex = &ms
	}
	if len(filtered) == 0 {
		return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
	}
	return &provider.TranscriptPollResult{
		NextCursor: &c,
		Entries:    ParseAgyLines(filtered, file),
		Source:     file,
	}, nil
}

func (p *Provider) FetchHistory(_ context.Context, ref provider.TranscriptRef, limit int, env provider.EnvMap) ([]provider.ChatEntry, string, error) {
	file := ResolveAgyTranscript(ref, env)
	if file == "" {
		return nil, "", nil
	}
	if limit <= 0 {
		limit = 20
	}
	tailLimit := limit * 16
	if tailLimit < 400 {
		tailLimit = 400
	}
	all := ParseAgyLines(provider.ReadTailLines(file, tailLimit), file)
	col := provider.NewHistoryTurnCollector(ref.Cwd, false)
	for _, e := range all {
		col.Push(e)
	}
	return col.Results(limit), file, nil
}

func unquoteAgyArg(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var inner string
		if json.Unmarshal([]byte(trimmed), &inner) == nil {
			return inner
		}
	}
	return s
}

func boolAgyArg(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true")
	default:
		return false
	}
}

func extractAgyToolDiffs(tc agyToolCall) []protocol.DiffFile {
	if len(tc.Args) == 0 {
		return nil
	}
	switch tc.Name {
	case "edit_file":
		path := strings.TrimSpace(unquoteAgyArg(tc.Args["Path"]))
		if path == "" {
			return nil
		}
		var edits []provider.EditReplacement
		if rawEdits, ok := tc.Args["Edits"]; ok && rawEdits != nil {
			if arr, ok := provider.ParseMaybeJSON(rawEdits).([]any); ok {
				for _, item := range arr {
					if m, ok := item.(map[string]any); ok {
						edits = append(edits, provider.EditReplacement{
							OldText: unquoteAgyArg(m["Target"]),
							NewText: unquoteAgyArg(m["Replacement"]),
						})
					}
				}
			}
		}
		if len(edits) == 0 {
			if _, hasT := tc.Args["Target"]; hasT {
				edits = append(edits, provider.EditReplacement{
					OldText: unquoteAgyArg(tc.Args["Target"]),
					NewText: unquoteAgyArg(tc.Args["Replacement"]),
				})
			}
		}
		if df, ok := provider.BuildEditDiffFile(path, edits); ok {
			return []protocol.DiffFile{df}
		}
	case "write_file":
		path := strings.TrimSpace(unquoteAgyArg(tc.Args["Path"]))
		if path == "" {
			return nil
		}
		content := unquoteAgyArg(tc.Args["Content"])
		isAppend := boolAgyArg(tc.Args["Append"])
		if df, ok := provider.BuildWriteDiffFile(path, content, isAppend); ok {
			return []protocol.DiffFile{df}
		}
	}
	return nil
}

func asStr(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}
