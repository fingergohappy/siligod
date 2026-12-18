package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

var (
	nonAlnumRe        = regexp.MustCompile(`[^a-zA-Z0-9]`)
	sessionUUIDRe     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	claudeTasksFDRe   = regexp.MustCompile(`(?i)(?:^|/)claude-\d+/([^/]+)/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/tasks(?:/|$)`)
	syntheticUserRe   = regexp.MustCompile(`(?i)^<(command-name|command-message|command-args|local-command-stdout|local-command-stderr|local-command-caveat|system-reminder|task-notification|bash-stdout|bash-stderr|user-prompt-submit-hook)\b`)
	interruptMarkRe   = regexp.MustCompile(`(?i)^\[Request interrupted by user[^\]]*\]$`)
	sysReminderTagRe  = regexp.MustCompile(`(?is)<system-reminder>.*?</system-reminder>`)
	pastedTagRe       = regexp.MustCompile(`(?i)</?pasted_content\b[^>]*>`)
	bashInputTagRe    = regexp.MustCompile(`(?is)^<bash-input>(.*?)</bash-input>$`)
	taskNotifTagRe    = regexp.MustCompile(`(?i)^\s*<task-notification\b`)
	taskNotifBlockRe  = regexp.MustCompile(`(?is)<task-notification\b[^>]*>(.*?)</task-notification>`)
	summaryTagRe      = regexp.MustCompile(`(?is)<summary>(.*?)</summary>`)
	taskIDTagRe       = regexp.MustCompile(`(?i)<task-id>([^<]+)</task-id>`)
	toolUseIDTagRe    = regexp.MustCompile(`(?i)<tool-use-id>([^<]+)</tool-use-id>`)
	outputFileTagRe   = regexp.MustCompile(`(?i)<output-file>([^<]+)</output-file>`)
	taskStatusTagRe   = regexp.MustCompile(`(?i)<status>([^<]+)</status>`)
	claudeBgBashIDRe  = regexp.MustCompile(`(?i)Command running in background with ID:\s*([A-Za-z0-9_-]+)`)
	claudeBgBashOutRe = regexp.MustCompile(`(?i)Output is being written to:\s*([^\s\r\n]+)`)
	claudeAsyncAgtRe  = regexp.MustCompile(`(?i)Async agent launched`)
	claudeAgentIDRe   = regexp.MustCompile(`(?i)agentId:\s*([A-Za-z0-9_-]+)`)
	claudeAgentOutRe  = regexp.MustCompile(`(?i)(?:output[_\s-]*file|transcript):\s*([^\s\r\n]+)`)
	claudeOutputPthRe = regexp.MustCompile(`(/[^\s"'<>]+\.(?:output|jsonl))`)
	toolUseErrTagRe   = regexp.MustCompile(`(?i)</?tool_use_error>`)
	permHintRe        = regexp.MustCompile(`(?i)permission|approve|allow|授权|权限`)
	claudeToolArgKeys = map[string]string{
		"Bash":         "command",
		"Read":         "file_path",
		"Write":        "file_path",
		"Edit":         "file_path",
		"NotebookEdit": "notebook_path",
		"Glob":         "pattern",
		"Grep":         "pattern",
		"WebSearch":    "query",
		"WebFetch":     "url",
		"Skill":        "skill",
		"Task":         "description",
		"Agent":        "description",
		"ToolSearch":   "query",
	}
)

// EncodeCwd encodes a working directory path into Claude's projects slug.
func EncodeCwd(cwd string) string {
	return nonAlnumRe.ReplaceAllString(cwd, "-")
}

func transcriptIn(configDir, slug, sessionID string) string {
	root := filepath.Join(configDir, "projects")
	if slug != "" {
		p := filepath.Join(root, slug, sessionID+".jsonl")
		if fileExists(p) {
			return p
		}
	}
	return findBySessionID(root, sessionID)
}

func findBySessionID(projectsRoot, sessionID string) string {
	entries, err := os.ReadDir(projectsRoot)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(projectsRoot, e.Name(), sessionID+".jsonl")
		if fileExists(p) {
			return p
		}
	}
	return ""
}

// ResolveSessionByPID resolves a Claude Code session from sessions/<pid>.json (validating procStart) or open FDs.
func ResolveSessionByPID(ctx context.Context, agentPID int, env provider.EnvMap, procRoot string) *provider.NativeSession {
	if agentPID <= 1 {
		return nil
	}
	procEnv, err := proc.ReadEnviron(agentPID, procRoot)
	var candidateDirs []string
	if err == nil && len(procEnv) > 0 {
		merged := provider.EnvMap{
			"HOME":              procEnv["HOME"],
			"CLAUDE_CONFIG_DIR": procEnv["CLAUDE_CONFIG_DIR"],
		}
		if merged["HOME"] == "" {
			merged["HOME"] = provider.UserHome(env)
		}
		candidateDirs = []string{ConfigDirFromEnv(merged)}
	} else {
		candidateDirs = ResolveConfigDirs(env)
	}

	liveStart := proc.ReadStartTime(agentPID, procRoot)

	// 1. Primary: <configDir>/sessions/<pid>.json with procStart anti-PID-reuse check.
	for _, dir := range candidateDirs {
		p := filepath.Join(dir, "sessions", fmt.Sprintf("%d.json", agentPID))
		rawBytes, readErr := os.ReadFile(p)
		if readErr != nil {
			continue
		}
		var meta struct {
			PID       *int   `json:"pid"`
			SessionID string `json:"sessionId"`
			Cwd       string `json:"cwd"`
			ProcStart any    `json:"procStart"`
		}
		if json.Unmarshal(rawBytes, &meta) != nil {
			continue
		}
		if meta.PID != nil && *meta.PID != agentPID {
			continue
		}
		if !sessionUUIDRe.MatchString(strings.TrimSpace(meta.SessionID)) {
			continue
		}
		if meta.ProcStart != nil && liveStart != "" {
			ps := strings.TrimSpace(fmt.Sprintf("%v", meta.ProcStart))
			if ps != "" && ps != liveStart {
				continue
			}
		}
		slug := ""
		if meta.Cwd != "" {
			slug = EncodeCwd(meta.Cwd)
		}
		tp := transcriptIn(dir, slug, strings.TrimSpace(meta.SessionID))
		return &provider.NativeSession{SessionID: strings.TrimSpace(meta.SessionID), TranscriptPath: tp}
	}

	// 2. Fallback: open /proc/<pid>/fd or lsof paths matching claude-<uid>/<slug>/<uuid>/tasks.
	paths, err := proc.ReadOpenFiles(ctx, agentPID, procRoot)
	if err == nil {
		for _, target := range paths {
			if m := claudeTasksFDRe.FindStringSubmatch(target); len(m) == 3 {
				slug, sid := m[1], m[2]
				for _, dir := range candidateDirs {
					if tp := transcriptIn(dir, slug, sid); tp != "" {
						return &provider.NativeSession{SessionID: sid, TranscriptPath: tp}
					}
				}
			}
		}
	}
	return nil
}

// ResolveTranscript finds the Claude JSONL file across all discovered config dirs.
func ResolveTranscript(ref provider.TranscriptRef, env provider.EnvMap, strict bool) string {
	if ref.TranscriptPath != "" && fileExists(ref.TranscriptPath) {
		return ref.TranscriptPath
	}
	dirs := ResolveConfigDirs(env)
	if ref.Cwd != "" && ref.SessionID != "" {
		slug := EncodeCwd(ref.Cwd)
		for _, d := range dirs {
			p := filepath.Join(d, "projects", slug, ref.SessionID+".jsonl")
			if fileExists(p) {
				return p
			}
		}
	}
	if ref.SessionID != "" {
		for _, d := range dirs {
			if p := findBySessionID(filepath.Join(d, "projects"), ref.SessionID); p != "" {
				return p
			}
		}
	}
	if ref.Cwd != "" && !strict && ref.SessionID == "" {
		slug := EncodeCwd(ref.Cwd)
		var newestPath string
		var newestMod int64
		for _, d := range dirs {
			dir := filepath.Join(d, "projects", slug)
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
					continue
				}
				full := filepath.Join(dir, e.Name())
				if info, err := os.Stat(full); err == nil && info.ModTime().UnixNano() > newestMod {
					newestMod = info.ModTime().UnixNano()
					newestPath = full
				}
			}
		}
		return newestPath
	}
	return ""
}

func (p *Provider) ResolveNativeSession(ctx context.Context, paneID string, agentPID int, cwd string, allowCwdFallback bool, env provider.EnvMap) *provider.NativeSession {
	if ns := ResolveSessionByPID(ctx, agentPID, env, ""); ns != nil {
		return ns
	}
	if !allowCwdFallback {
		return nil
	}
	if tp := ResolveTranscript(provider.TranscriptRef{PaneID: paneID, Cwd: cwd}, env, false); tp != "" {
		return &provider.NativeSession{TranscriptPath: tp}
	}
	return nil
}

// NormalizeHook converts snake_case Claude Code hook JSON into a unified NormalizedHookEvent.
func (p *Provider) NormalizeHook(raw map[string]any) *provider.NormalizedHookEvent {
	if raw == nil {
		return nil
	}
	name := strField(raw, "hook_event_name")
	if name == "" {
		return nil
	}
	ev := &provider.NormalizedHookEvent{
		ProviderID:     protocol.ProviderClaude,
		PaneID:         strField(raw, "paneId"),
		SessionID:      strField(raw, "session_id"),
		TranscriptPath: strField(raw, "transcript_path"),
		Cwd:            strField(raw, "cwd"),
		TS:             time.Now().UTC().Format(time.RFC3339),
	}

	switch name {
	case "SessionStart":
		ev.Type = provider.HookSessionStart
	case "UserPromptSubmit":
		ev.Type = provider.HookUserPrompt
	case "PreToolUse", "PermissionRequest":
		if strField(raw, "tool_name") == "AskUserQuestion" {
			qs := provider.ParseAskQuestions(raw["tool_input"])
			if len(qs) > 0 {
				ev.Type = provider.HookQuestion
				ev.Summary = "AskUserQuestion"
				ev.Questions = qs
				return ev
			}
		}
		return nil
	case "PostToolUse", "PostToolUseFailure":
		ev.Type = provider.HookToolUse
		ev.Summary = strField(raw, "tool_name")
	case "Stop":
		ev.Type = provider.HookTurnDone
	case "StopFailure":
		ev.Type = provider.HookError
		kind := strField(raw, "error")
		detail := firstLine(strField(raw, "error_details"), 120)
		if detail == "" {
			detail = firstLine(strField(raw, "last_assistant_message"), 120)
		}
		head := "API 失败"
		if kind != "" {
			head = "API 失败（" + kind + "）"
		}
		if detail != "" {
			ev.Summary = head + "：" + detail
		} else {
			ev.Summary = head
		}
	case "Notification":
		kind := strField(raw, "notification_type")
		msg := firstLine(strField(raw, "message"), 120)
		if kind != "" {
			switch kind {
			case "permission_prompt", "worker_permission_prompt", "computer_use_approval":
				ev.Type = provider.HookPermission
				ev.Summary = orDefault(msg, "等待授权")
			case "idle_prompt", "elicitation_dialog", "agent_needs_input":
				ev.Type = provider.HookWaiting
				ev.Summary = orDefault(msg, "等待输入")
			default:
				return nil
			}
		} else if msg != "" && permHintRe.MatchString(msg) {
			ev.Type = provider.HookPermission
			ev.Summary = msg
		} else {
			ev.Type = provider.HookWaiting
			ev.Summary = orDefault(msg, "等待输入")
		}
	case "SessionEnd":
		reason := strField(raw, "reason")
		if reason == "clear" || reason == "resume" {
			return nil
		}
		ev.Type = provider.HookSessionEnd
		ev.Summary = firstLine(reason, 120)
	default:
		return nil
	}
	return ev
}

// ParseClaudeLines parses Claude Code session JSONL lines with stop_reason finality & AskUserQuestion lead-in merging.
func ParseClaudeLines(lines []string) []provider.ChatEntry {
	var out []provider.ChatEntry
	type lastTextRef struct {
		msgID string
		index int
	}
	var lastText *lastTextRef

	for _, line := range lines {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if boolField(rec, "isCompactSummary") || boolField(rec, "isVisibleInTranscriptOnly") || boolField(rec, "isSidechain") {
			continue
		}
		recType := strField(rec, "type")
		if recType != "user" && recType != "assistant" {
			continue
		}
		msg, ok := rec["message"].(map[string]any)
		if !ok {
			continue
		}
		ts := strField(rec, "timestamp")

		if recType == "user" {
			lastText = nil
			handleClaudeUser(rec, msg, ts, &out)
			continue
		}

		// Assistant record.
		if boolField(rec, "isMeta") {
			continue
		}
		stopReason := strField(msg, "stop_reason")
		msgID := strField(msg, "id")

		if boolField(rec, "isApiErrorMessage") {
			t := extractBlockOrStringText(msg["content"])
			if t == "" {
				if e := strField(rec, "error"); e != "" {
					t = "API Error: " + e
				} else {
					t = "API Error"
				}
			}
			isFinal := true
			out = append(out, provider.ChatEntry{Role: "assistant", Text: "⚠️ " + t, IsFinal: &isFinal, TS: ts})
			lastText = nil
			continue
		}

		if s, ok := msg["content"].(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				isFinal := stopReason == "" || stopReason != "tool_use"
				out = append(out, provider.ChatEntry{Role: "assistant", Text: t, IsFinal: &isFinal, TS: ts})
			}
			lastText = nil
			continue
		}

		blocks, ok := msg["content"].([]any)
		if !ok {
			continue
		}
		type claudeToolEntry struct {
			label string
			diffs []protocol.DiffFile
			bgEvs []provider.BackgroundTaskEvent
		}
		var thinkings, texts []string
		var tools []claudeToolEntry
		var askQs []protocol.PromptQuestion
		for _, rb := range blocks {
			b, ok := rb.(map[string]any)
			if !ok {
				continue
			}
			switch strField(b, "type") {
			case "thinking":
				if th := strField(b, "thinking"); th != "" {
					thinkings = append(thinkings, provider.ClipLine(th, 140))
				}
			case "text":
				if t := strField(b, "text"); t != "" {
					texts = append(texts, t)
				}
			case "tool_use":
				tname := strField(b, "name")
				if tname == "" {
					continue
				}
				if tname == "AskUserQuestion" {
					if qs := provider.ParseAskQuestions(b["input"]); len(qs) > 0 {
						askQs = qs
						continue
					}
				}
				tools = append(tools, claudeToolEntry{
					label: summarizeClaudeTool(tname, b["input"]),
					diffs: extractClaudeToolDiffs(tname, b["input"]),
					bgEvs: extractClaudeToolUseBgEvents(strField(b, "id"), tname, b["input"], ts),
				})
			}
		}

		for _, th := range thinkings {
			out = append(out, provider.ChatEntry{Role: "thinking", Text: th, TS: ts})
		}
		joined := strings.Join(texts, "\n")
		hasTools := len(tools) > 0 || len(askQs) > 0
		isFinal := !hasTools && (stopReason == "" || stopReason != "tool_use")

		if joined != "" && len(askQs) == 0 {
			out = append(out, provider.ChatEntry{Role: "assistant", Text: joined, IsFinal: &isFinal, TS: ts})
		}
		if len(askQs) > 0 {
			if joined == "" && lastText != nil && lastText.msgID == msgID && lastText.index == len(out)-1 {
				prev := out[lastText.index]
				if prev.Role == "assistant" && prev.IsFinal != nil && !*prev.IsFinal {
					out = out[:lastText.index]
					joined = prev.Text
				}
			}
			out = append(out, provider.ChatEntry{Role: "question", Text: joined, Questions: askQs, TS: ts})
		}
		for _, tl := range tools {
			out = append(out, provider.ChatEntry{
				Role:             "tool",
				Text:             tl.label,
				ToolLabel:        tl.label,
				ToolDiffs:        tl.diffs,
				BackgroundEvents: tl.bgEvs,
				TS:               ts,
			})
		}

		if msgID != "" && len(out) > 0 && out[len(out)-1].Role == "assistant" &&
			out[len(out)-1].IsFinal != nil && !*out[len(out)-1].IsFinal && !hasTools {
			lastText = &lastTextRef{msgID: msgID, index: len(out) - 1}
		} else {
			lastText = nil
		}
	}
	return out
}

func handleClaudeUser(rec, msg map[string]any, ts string, out *[]provider.ChatEntry) {
	if s, ok := msg["content"].(string); ok {
		if strField(rec, "turnOrigin") == "scheduled" {
			*out = append(*out, provider.ChatEntry{Role: "background", Text: summarizeScheduledPrompt(s), TS: ts})
			return
		}
		if boolField(rec, "isMeta") {
			return
		}
		if isTaskNotification(rec, s) {
			*out = append(*out, provider.ChatEntry{
				Role:             "background",
				Text:             extractTaskNotifSummary(s),
				BackgroundEvents: extractClaudeTaskNotifBgEvents(s, ts),
				TS:               ts,
			})
			return
		}
		if isNonHumanUser(rec) {
			return
		}
		if clean := cleanClaudeUserText(s); clean != "" {
			*out = append(*out, provider.ChatEntry{Role: "user", Text: clean, TS: ts})
		}
		return
	}

	blocks, ok := msg["content"].([]any)
	if !ok {
		return
	}
	var rawTexts, cleanTexts []string
	images := 0
	for _, rb := range blocks {
		b, ok := rb.(map[string]any)
		if !ok {
			continue
		}
		switch strField(b, "type") {
		case "text":
			if t, ok := b["text"].(string); ok {
				rawTexts = append(rawTexts, t)
				if c := cleanClaudeUserText(t); c != "" {
					cleanTexts = append(cleanTexts, c)
				}
			}
		case "image":
			images++
		case "tool_result":
			toolUseID := strField(b, "tool_use_id")
			rawRes := extractBlockOrStringText(b["content"])
			isErr := boolField(b, "is_error")
			bgEvs := extractClaudeToolResultBgEvents(toolUseID, rawRes, isErr, ts)
			if txt, isErr2, ok := summarizeClaudeToolResult(b["content"], isErr); ok {
				*out = append(*out, provider.ChatEntry{
					Role:             "tool_result",
					Text:             txt,
					IsError:          isErr2,
					BackgroundEvents: bgEvs,
					TS:               ts,
				})
			} else if len(bgEvs) > 0 {
				*out = append(*out, provider.ChatEntry{Role: "bg_event", BackgroundEvents: bgEvs, TS: ts})
			}
		}
	}

	rawJoined := strings.Join(rawTexts, "\n")
	if strField(rec, "turnOrigin") == "scheduled" {
		*out = append(*out, provider.ChatEntry{Role: "background", Text: summarizeScheduledPrompt(rawJoined), TS: ts})
		return
	}
	if boolField(rec, "isMeta") {
		return
	}
	if isTaskNotification(rec, rawJoined) {
		*out = append(*out, provider.ChatEntry{
			Role:             "background",
			Text:             extractTaskNotifSummary(rawJoined),
			BackgroundEvents: extractClaudeTaskNotifBgEvents(rawJoined, ts),
			TS:               ts,
		})
		return
	}
	if isNonHumanUser(rec) {
		return
	}
	if images == 1 {
		cleanTexts = append(cleanTexts, "[图片]")
	} else if images > 1 {
		cleanTexts = append(cleanTexts, fmt.Sprintf("[图片 ×%d]", images))
	}
	if len(cleanTexts) > 0 {
		*out = append(*out, provider.ChatEntry{Role: "user", Text: strings.Join(cleanTexts, "\n"), TS: ts})
	}
}

func isSyntheticUserText(s string) bool {
	t := strings.TrimSpace(s)
	return syntheticUserRe.MatchString(t) || interruptMarkRe.MatchString(t)
}

func cleanClaudeUserText(raw string) string {
	s := sysReminderTagRe.ReplaceAllString(raw, "")
	s = pastedTagRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	if m := bashInputTagRe.FindStringSubmatch(s); len(m) == 2 {
		return "! " + strings.TrimSpace(m[1])
	}
	if isSyntheticUserText(s) {
		return ""
	}
	return s
}

func isTaskNotification(rec map[string]any, rawText string) bool {
	if origin, ok := rec["origin"].(map[string]any); ok && strField(origin, "kind") == "task-notification" {
		return true
	}
	if strField(rec, "turnOrigin") == "task_notification" {
		return true
	}
	return taskNotifTagRe.MatchString(rawText)
}

func isNonHumanUser(rec map[string]any) bool {
	if boolField(rec, "isMeta") || strField(rec, "promptSource") == "system" {
		return true
	}
	if to := strField(rec, "turnOrigin"); to != "" && to != "human" && to != "user" {
		return true
	}
	if origin, ok := rec["origin"].(map[string]any); ok {
		if k := strField(origin, "kind"); k != "" && k != "human" {
			return true
		}
	}
	return false
}

func extractTaskNotifSummary(raw string) string {
	matches := summaryTagRe.FindAllStringSubmatch(raw, -1)
	if len(matches) > 0 {
		seen := make(map[string]struct{})
		var parts []string
		for _, m := range matches {
			s := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'").Replace(m[1])
			s = provider.ClipLine(s, 180)
			if s == "" {
				continue
			}
			if _, dup := seen[s]; !dup {
				seen[s] = struct{}{}
				parts = append(parts, s)
			}
		}
		if len(parts) > 0 {
			return provider.ClipLine(strings.Join(parts, "；"), 180)
		}
	}
	var id, st string
	if m := taskIDTagRe.FindStringSubmatch(raw); len(m) == 2 {
		id = strings.TrimSpace(m[1])
	}
	if m := taskStatusTagRe.FindStringSubmatch(raw); len(m) == 2 {
		st = strings.TrimSpace(m[1])
	}
	switch {
	case id != "" && st != "":
		return fmt.Sprintf("后台任务 %s (%s)", id, st)
	case st != "":
		return fmt.Sprintf("后台任务 (%s)", st)
	case id != "":
		return fmt.Sprintf("后台任务 %s", id)
	default:
		return "后台任务通知"
	}
}

func summarizeScheduledPrompt(raw string) string {
	clean := sysReminderTagRe.ReplaceAllString(raw, "")
	for _, l := range strings.Split(clean, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			return "定时任务：" + provider.ClipLine(t, 140)
		}
	}
	return "定时任务"
}

func extractBlockOrStringText(content any) string {
	if s, ok := content.(string); ok {
		return strings.TrimSpace(s)
	}
	if arr, ok := content.([]any); ok {
		var parts []string
		for _, item := range arr {
			if obj, ok := item.(map[string]any); ok {
				if t := strField(obj, "text"); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func summarizeClaudeToolResult(content any, isErr bool) (string, bool, bool) {
	raw := toolUseErrTagRe.ReplaceAllString(extractBlockOrStringText(content), "")
	for _, l := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(l)
		if t != "" && !isSyntheticUserText(t) {
			return provider.ClipLine(t, 100), isErr, true
		}
	}
	if isErr {
		return "执行失败", true, true
	}
	return "", false, false
}

func summarizeClaudeTool(name string, rawInput any) string {
	obj, ok := rawInput.(map[string]any)
	if !ok {
		return name
	}
	var arg string
	if prefKey, ok := claudeToolArgKeys[name]; ok {
		if v, ok := obj[prefKey].(string); ok && strings.TrimSpace(v) != "" {
			arg = v
		}
	}
	if arg == "" {
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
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

func (p *Provider) PollTranscript(_ context.Context, ref provider.TranscriptRef, cursor *provider.StreamCursor, env provider.EnvMap) (*provider.TranscriptPollResult, error) {
	if ref.SessionID == "" && ref.TranscriptPath == "" {
		return nil, nil
	}
	file := ResolveTranscript(ref, env, true)
	if file == "" {
		return nil, nil
	}
	res := provider.ReadIncremental(file, cursor, 0)
	if res == nil {
		return nil, nil
	}
	c := res.Cursor
	if res.Fresh || len(res.Lines) == 0 {
		return &provider.TranscriptPollResult{NextCursor: &c, Source: file}, nil
	}
	return &provider.TranscriptPollResult{
		NextCursor: &c,
		Entries:    ParseClaudeLines(res.Lines),
		Source:     file,
	}, nil
}

func (p *Provider) FetchHistory(_ context.Context, ref provider.TranscriptRef, limit int, env provider.EnvMap) ([]provider.ChatEntry, string, error) {
	file := ResolveTranscript(ref, env, false)
	if file == "" {
		return nil, "", nil
	}
	if limit <= 0 {
		limit = 20
	}
	col := provider.NewHistoryTurnCollector(ref.Cwd, false)
	provider.StreamTailLines(file, provider.MaxHistoryTailBytes, func(line string) {
		for _, e := range ParseClaudeLines([]string{line}) {
			col.Push(e)
		}
	})
	return col.Results(limit), file, nil
}

// FetchBackgroundTasks hydrates running and recently finished background shells & subagents
// from the tail of a Claude Code session transcript.
func (p *Provider) FetchBackgroundTasks(_ context.Context, ref provider.TranscriptRef, env provider.EnvMap) ([]protocol.BackgroundTaskItem, error) {
	file := ResolveTranscript(ref, env, false)
	if file == "" {
		return nil, nil
	}
	tracker := provider.NewBackgroundTaskTracker()
	now := time.Now()
	provider.StreamTailLines(file, provider.MaxHistoryTailBytes, func(line string) {
		for _, e := range ParseClaudeLines([]string{line}) {
			for _, ev := range e.BackgroundEvents {
				tracker.Apply(ev, now)
			}
		}
	})
	return tracker.Items(), nil
}

func extractClaudeToolUseBgEvents(toolUseID, name string, rawInput any, ts string) []provider.BackgroundTaskEvent {
	if toolUseID == "" {
		return nil
	}
	obj, _ := provider.ParseMaybeJSON(rawInput).(map[string]any)
	switch name {
	case "Bash":
		isBg := boolField(obj, "run_in_background")
		desc := firstLine(strField(obj, "description"), 80)
		cmd := firstLine(strField(obj, "command"), 120)
		title := desc
		if title == "" {
			title = firstLine(cmd, 80)
		}
		if title == "" {
			title = "后台 Shell"
		}
		sub := cmd
		if sub == title {
			sub = ""
		}
		return []provider.BackgroundTaskEvent{{
			Action:    provider.BgActionPendingCall,
			AliasID:   toolUseID,
			Kind:      protocol.BackgroundTaskShell,
			Title:     title,
			Subtitle:  sub,
			TS:        ts,
			Immediate: isBg,
		}}

	case "Agent", "Task":
		desc := firstLine(strField(obj, "description"), 80)
		prompt := firstLine(strField(obj, "prompt"), 80)
		subType := strField(obj, "subagent_type")
		title := orDefault(desc, orDefault(prompt, "子代理"))
		return []provider.BackgroundTaskEvent{{
			Action:    provider.BgActionPendingCall,
			AliasID:   toolUseID,
			Kind:      protocol.BackgroundTaskSubagent,
			Title:     title,
			Subtitle:  subType,
			TS:        ts,
			Immediate: true,
		}}
	}
	return nil
}

func extractClaudeToolResultBgEvents(toolUseID, raw string, isErr bool, ts string) []provider.BackgroundTaskEvent {
	// 1. Background Bash launch result.
	if m := claudeBgBashIDRe.FindStringSubmatch(raw); len(m) == 2 {
		id := strings.TrimSpace(m[1])
		logPath := ""
		if lm := claudeBgBashOutRe.FindStringSubmatch(raw); len(lm) == 2 {
			logPath = strings.TrimRight(strings.TrimSpace(lm[1]), ".,;)")
		}
		return []provider.BackgroundTaskEvent{{
			Action:  provider.BgActionStart,
			ID:      id,
			AliasID: toolUseID,
			Kind:    protocol.BackgroundTaskShell,
			Status:  protocol.BackgroundTaskRunning,
			TS:      ts,
			LogPath: logPath,
		}}
	}

	// 2. Async Agent/Task launch result.
	if claudeAsyncAgtRe.MatchString(raw) {
		if m := claudeAgentIDRe.FindStringSubmatch(raw); len(m) == 2 {
			agentID := strings.TrimSpace(m[1])
			logPath := ""
			if lm := claudeAgentOutRe.FindStringSubmatch(raw); len(lm) == 2 {
				logPath = strings.TrimRight(strings.TrimSpace(lm[1]), ".,;)")
			} else if pm := claudeOutputPthRe.FindStringSubmatch(raw); len(pm) == 2 {
				logPath = strings.TrimRight(strings.TrimSpace(pm[1]), ".,;)")
			}
			return []provider.BackgroundTaskEvent{{
				Action:  provider.BgActionStart,
				ID:      agentID,
				AliasID: toolUseID,
				Kind:    protocol.BackgroundTaskSubagent,
				Status:  protocol.BackgroundTaskRunning,
				TS:      ts,
				LogPath: logPath,
			}}
		}
	}

	// 3. Non-async tool_result: closes any immediately-tracked sync Agent/Task or failed Bash(bg).
	if toolUseID != "" {
		st := protocol.BackgroundTaskDone
		if isErr {
			st = protocol.BackgroundTaskError
		}
		detail := firstLine(toolUseErrTagRe.ReplaceAllString(raw, ""), 100)
		return []provider.BackgroundTaskEvent{{
			Action:  provider.BgActionToolResult,
			AliasID: toolUseID,
			Status:  st,
			TS:      ts,
			Detail:  detail,
		}}
	}
	return nil
}

func extractClaudeTaskNotifBgEvents(raw, ts string) []provider.BackgroundTaskEvent {
	var blocks []string
	if matches := taskNotifBlockRe.FindAllStringSubmatch(raw, -1); len(matches) > 0 {
		for _, m := range matches {
			blocks = append(blocks, m[1])
		}
	} else {
		blocks = []string{raw}
	}

	unescape := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'")
	var out []provider.BackgroundTaskEvent
	for _, block := range blocks {
		var taskID, toolUseID, outFile, rawStatus, summary string
		if m := taskIDTagRe.FindStringSubmatch(block); len(m) == 2 {
			taskID = strings.TrimSpace(m[1])
		}
		if m := toolUseIDTagRe.FindStringSubmatch(block); len(m) == 2 {
			toolUseID = strings.TrimSpace(m[1])
		}
		if m := outputFileTagRe.FindStringSubmatch(block); len(m) == 2 {
			outFile = strings.TrimSpace(m[1])
		}
		if m := taskStatusTagRe.FindStringSubmatch(block); len(m) == 2 {
			rawStatus = strings.ToLower(strings.TrimSpace(m[1]))
		}
		if m := summaryTagRe.FindStringSubmatch(block); len(m) == 2 {
			summary = provider.ClipLine(unescape.Replace(m[1]), 120)
		}
		if taskID == "" && toolUseID == "" {
			continue
		}
		st := protocol.BackgroundTaskDone
		switch rawStatus {
		case "failed", "error":
			st = protocol.BackgroundTaskError
		}
		kind := protocol.BackgroundTaskShell
		lowerSum := strings.ToLower(summary)
		if strings.HasPrefix(lowerSum, "agent ") || strings.HasPrefix(lowerSum, "subagent ") {
			kind = protocol.BackgroundTaskSubagent
		}
		detail := summary
		if detail == "" {
			switch rawStatus {
			case "killed", "stopped", "cancelled", "canceled":
				detail = "已停止"
			default:
				detail = rawStatus
			}
		}
		out = append(out, provider.BackgroundTaskEvent{
			Action:  provider.BgActionFinish,
			ID:      taskID,
			AliasID: toolUseID,
			Kind:    kind,
			Title:   summary,
			Status:  st,
			TS:      ts,
			LogPath: outFile,
			Detail:  detail,
		})
	}
	return out
}

func extractClaudeToolDiffs(name string, rawInput any) []protocol.DiffFile {
	obj, ok := provider.ParseMaybeJSON(rawInput).(map[string]any)
	if !ok {
		return nil
	}
	rawStr := func(k string) string {
		if s, ok := obj[k].(string); ok {
			return s
		}
		return ""
	}
	path := strings.TrimSpace(rawStr("file_path"))
	if path == "" {
		path = strings.TrimSpace(rawStr("path"))
	}
	if path == "" {
		return nil
	}
	switch name {
	case "Edit", "MultiEdit":
		var edits []provider.EditReplacement
		if rawEdits, ok := obj["edits"].([]any); ok {
			for _, item := range rawEdits {
				if m, ok := item.(map[string]any); ok {
					osStr, _ := m["old_string"].(string)
					nsStr, _ := m["new_string"].(string)
					edits = append(edits, provider.EditReplacement{OldText: osStr, NewText: nsStr})
				}
			}
		}
		if len(edits) == 0 {
			if _, hasOld := obj["old_string"]; hasOld {
				edits = append(edits, provider.EditReplacement{
					OldText: rawStr("old_string"),
					NewText: rawStr("new_string"),
				})
			}
		}
		if df, ok := provider.BuildEditDiffFile(path, edits); ok {
			return []protocol.DiffFile{df}
		}
	case "Write":
		if df, ok := provider.BuildWriteDiffFile(path, rawStr("content"), false); ok {
			return []protocol.DiffFile{df}
		}
	}
	return nil
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func boolField(m map[string]any, key string) bool {
	v, ok := m[key].(bool)
	return ok && v
}

func firstLine(s string, maxRunes int) string {
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			return provider.ClipLine(t, maxRunes)
		}
	}
	return ""
}

func orDefault(v, def string) string {
	if v != "" {
		return v
	}
	return def
}
