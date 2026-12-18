package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

var (
	codexRolloutFDRe = regexp.MustCompile(`(?i)sessions/\d{4}/\d{2}/\d{2}/rollout-.*-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)
	codexLockFDRe    = regexp.MustCompile(`(?i)thread-writer-locks/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.lock$`)
	codexAcceptRe    = regexp.MustCompile(`^\{\s*"accepted"\s*:\s*true\s*\}$`)
	codexNoiseLineRe = regexp.MustCompile(`(?i)^(?:Script completed|Wall time\b|Chunk ID:|Original token count:|Output:)$`)
	codexExitCodeRe  = regexp.MustCompile(`(?i)(?:Process exited with code|Exit code:?)\s*(-?\d+)`)
	codexErrHintRe   = regexp.MustCompile(`(?i)\b(?:Script failed|Traceback \(most recent call last\)|FAIL\b|Error:|TypeError:|SyntaxError:)`)
	codexApplyFileRe = regexp.MustCompile(`(?i)\*\*\*\s+(?:Update|Add|Delete)\s+File:\s*([^\r\n]+)`)
	codexPermHintRe  = regexp.MustCompile(`(?i)permission|approve|allow|授权|权限`)

	codexQuestionTools = map[string]bool{
		"request_user_input":       true,
		"request_user_input_async": true,
	}
	codexToolArgKeys = map[string][]string{
		"exec_command":  {"cmd", "command"},
		"shell_command": {"command", "cmd"},
		"shell":         {"command", "cmd"},
		"read_file":     {"path", "file_path"},
		"write_file":    {"path", "file_path"},
		"view_image":    {"path", "file_path"},
		"web_search":    {"query", "q"},
		"spawn_agent":   {"message", "prompt", "target"},
		"send_message":  {"target", "message"},
	}
)

func findRolloutBySessionID(root, sessionID string) string {
	suffix := "-" + strings.ToLower(sessionID) + ".jsonl"
	var walk func(dir string, depth int) string
	walk = func(dir string, depth int) string {
		if depth > 4 {
			return ""
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return ""
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
		for _, e := range entries {
			full := filepath.Join(dir, e.Name())
			if e.IsDir() {
				if hit := walk(full, depth+1); hit != "" {
					return hit
				}
				continue
			}
			if strings.HasPrefix(e.Name(), "rollout-") && strings.HasSuffix(strings.ToLower(e.Name()), suffix) {
				return full
			}
		}
		return ""
	}
	return walk(root, 0)
}

func readSessionMeta(filePath string) (cwd, sid string, isSubagent bool) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", "", false
	}
	defer f.Close()
	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	for _, line := range strings.Split(string(buf[:n]), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "session_meta" || rec.Payload == nil {
			continue
		}
		cwd = strField(rec.Payload, "cwd")
		sid = strField(rec.Payload, "id")
		if sid == "" {
			sid = strField(rec.Payload, "session_id")
		}
		if strField(rec.Payload, "parent_thread_id") != "" {
			isSubagent = true
		}
		if src, ok := rec.Payload["source"].(map[string]any); ok {
			if _, hasSub := src["subagent"]; hasSub {
				isSubagent = true
			}
		}
		return cwd, sid, isSubagent
	}
	return "", "", false
}

// ResolveSessionByPID inspects open rollout/lock FDs of agentPID.
func ResolveSessionByPID(ctx context.Context, agentPID int, env provider.EnvMap, procRoot string) *provider.NativeSession {
	if agentPID <= 1 {
		return nil
	}
	codexEnv := env
	if procEnv, err := proc.ReadEnviron(agentPID, procRoot); err == nil && len(procEnv) > 0 {
		codexEnv = provider.EnvMap{
			"HOME":       orDefault(procEnv["HOME"], provider.UserHome(env)),
			"CODEX_HOME": orDefault(procEnv["CODEX_HOME"], provider.GetEnv(env, "CODEX_HOME")),
		}
	}
	paths, err := proc.ReadOpenFiles(ctx, agentPID, procRoot)
	if err != nil {
		return nil
	}
	var lockSID string
	var subFallback *provider.NativeSession
	for _, target := range paths {
		if m := codexRolloutFDRe.FindStringSubmatch(target); len(m) == 2 {
			_, _, isSub := readSessionMeta(target)
			ns := &provider.NativeSession{SessionID: m[1], TranscriptPath: target}
			if !isSub {
				return ns
			}
			if subFallback == nil {
				subFallback = ns
			}
			continue
		}
		if lockSID == "" {
			if m := codexLockFDRe.FindStringSubmatch(target); len(m) == 2 {
				lockSID = m[1]
			}
		}
	}
	if subFallback != nil {
		return subFallback
	}
	if lockSID != "" {
		tp := findRolloutBySessionID(filepath.Join(HomeDirFromEnv(codexEnv), "sessions"), lockSID)
		return &provider.NativeSession{SessionID: lockSID, TranscriptPath: tp}
	}
	return nil
}

func ResolveTranscript(ref provider.TranscriptRef, env provider.EnvMap, strict bool) string {
	if ref.TranscriptPath != "" && fileExists(ref.TranscriptPath) {
		return ref.TranscriptPath
	}
	root := filepath.Join(HomeDirFromEnv(env), "sessions")
	if ref.SessionID != "" {
		return findRolloutBySessionID(root, ref.SessionID)
	}
	if ref.Cwd != "" && !strict && ref.SessionID == "" {
		type candidate struct {
			path string
			mod  int64
		}
		var list []candidate
		var walk func(dir string, depth int)
		walk = func(dir string, depth int) {
			if depth > 4 || len(list) >= 400 {
				return
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				return
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
			for _, e := range entries {
				if len(list) >= 400 {
					return
				}
				full := filepath.Join(dir, e.Name())
				if e.IsDir() {
					walk(full, depth+1)
					continue
				}
				if strings.HasPrefix(e.Name(), "rollout-") && strings.HasSuffix(e.Name(), ".jsonl") {
					if info, err := e.Info(); err == nil {
						list = append(list, candidate{path: full, mod: info.ModTime().UnixNano()})
					}
				}
			}
		}
		walk(root, 0)
		sort.Slice(list, func(i, j int) bool { return list[i].mod > list[j].mod })
		for _, c := range list {
			mcwd, _, sub := readSessionMeta(c.path)
			if !sub && mcwd == ref.Cwd {
				return c.path
			}
		}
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

func (p *Provider) NormalizeHook(raw map[string]any) *provider.NormalizedHookEvent {
	if raw == nil {
		return nil
	}
	ev := &provider.NormalizedHookEvent{
		ProviderID:     protocol.ProviderCodex,
		PaneID:         strField(raw, "paneId"),
		SessionID:      orDefault(strField(raw, "session_id"), strField(raw, "sessionId")),
		TranscriptPath: strField(raw, "transcript_path"),
		Cwd:            strField(raw, "cwd"),
		TS:             time.Now().UTC().Format(time.RFC3339),
	}

	if name := strField(raw, "hook_event_name"); name != "" {
		switch name {
		case "SessionStart":
			ev.Type = provider.HookSessionStart
		case "UserPromptSubmit":
			ev.Type = provider.HookUserPrompt
		case "PreToolUse":
			tname := strField(raw, "tool_name")
			if codexQuestionTools[tname] {
				if qs := provider.ParseAskQuestions(raw["tool_input"]); len(qs) > 0 {
					ev.Type = provider.HookQuestion
					ev.Summary = tname
					ev.Questions = qs
					return ev
				}
			}
			return nil
		case "PostToolUse":
			ev.Type = provider.HookToolUse
			ev.Summary = strField(raw, "tool_name")
		case "PermissionRequest":
			tname := strField(raw, "tool_name")
			if codexQuestionTools[tname] {
				if qs := provider.ParseAskQuestions(raw["tool_input"]); len(qs) > 0 {
					ev.Type = provider.HookQuestion
					ev.Summary = tname
					ev.Questions = qs
					return ev
				}
			}
			ev.Type = provider.HookPermission
			if tname != "" {
				ev.Summary = summarizeCodexTool(tname, raw["tool_input"])
			} else {
				ev.Summary = orDefault(firstLine(strField(raw, "message"), 120), "等待授权")
			}
		case "Stop":
			ev.Type = provider.HookTurnDone
		case "Interrupt":
			ev.Type = provider.HookTurnDone
			ev.Summary = "interrupted"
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
			} else if msg != "" && codexPermHintRe.MatchString(msg) {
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

	// Legacy notify branch.
	if legacyType := strField(raw, "type"); legacyType != "" {
		detail := firstLine(orDefault(strField(raw, "last-assistant-message"), strField(raw, "last_assistant_message")), 120)
		switch legacyType {
		case "agent-turn-complete":
			ev.Type = provider.HookTurnDone
			ev.Summary = detail
		case "agent-turn-failed", "turn-failed":
			ev.Type = provider.HookError
			ev.Summary = orDefault(detail, "任务执行失败")
		case "agent-turn-aborted", "turn-aborted":
			ev.Type = provider.HookTurnDone
			ev.Summary = orDefault(detail, "interrupted")
		default:
			return nil
		}
		return ev
	}
	return nil
}

// ParseCodexLines parses Codex rollout JSONL lines.
func ParseCodexLines(lines []string) []provider.ChatEntry {
	var out []provider.ChatEntry
	for _, line := range lines {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		payload, ok := rec["payload"].(map[string]any)
		if !ok {
			continue
		}
		ts := strField(rec, "timestamp")
		recType := strField(rec, "type")

		switch recType {
		case "event_msg":
			switch strField(payload, "type") {
			case "item_completed":
				item, ok := payload["item"].(map[string]any)
				if !ok || strField(item, "type") != "UserMessage" {
					continue
				}
				txt := extractCodexParts(item["content"], true)
				if txt != "" {
					out = append(out, provider.ChatEntry{Role: "user", Text: txt, TS: ts})
				}
			case "user_message":
				txt := strField(payload, "message")
				imgCount := sliceLen(payload["images"]) + sliceLen(payload["local_images"])
				parts := []string{}
				if txt != "" {
					parts = append(parts, txt)
				}
				if imgCount == 1 {
					parts = append(parts, "[图片]")
				} else if imgCount > 1 {
					parts = append(parts, fmt.Sprintf("[图片 ×%d]", imgCount))
				}
				if len(parts) > 0 {
					out = append(out, provider.ChatEntry{Role: "user", Text: strings.Join(parts, "\n"), TS: ts})
				}
			case "error":
				errMsg := orDefault(strField(payload, "message"), strField(payload, "error"))
				if errMsg != "" {
					isFinal := true
					out = append(out, provider.ChatEntry{Role: "assistant", Text: "⚠️ " + errMsg, IsFinal: &isFinal, TS: ts})
				}
			}

		case "response_item":
			switch strField(payload, "type") {
			case "message":
				if strField(payload, "role") != "assistant" {
					continue
				}
				txt := extractCodexParts(payload["content"], false)
				if txt == "" {
					continue
				}
				isFinal := strings.ToLower(strField(payload, "phase")) != "commentary"
				out = append(out, provider.ChatEntry{Role: "assistant", Text: txt, IsFinal: &isFinal, TS: ts})

			case "reasoning":
				if arr, ok := payload["summary"].([]any); ok {
					var parts []string
					for _, item := range arr {
						switch v := item.(type) {
						case string:
							if t := strings.TrimSpace(v); t != "" {
								parts = append(parts, t)
							}
						case map[string]any:
							if t := strField(v, "text"); t != "" {
								parts = append(parts, t)
							}
						}
					}
					if len(parts) > 0 {
						out = append(out, provider.ChatEntry{Role: "thinking", Text: provider.ClipLine(strings.Join(parts, " "), 140), TS: ts})
					}
				}

			case "function_call":
				name := strField(payload, "name")
				if name == "" {
					continue
				}
				if codexQuestionTools[name] {
					if qs := provider.ParseAskQuestions(payload["arguments"]); len(qs) > 0 {
						lead := ""
						if len(out) > 0 {
							last := out[len(out)-1]
							if last.Role == "assistant" && last.IsFinal != nil && !*last.IsFinal {
								lead = last.Text
								out = out[:len(out)-1]
							}
						}
						out = append(out, provider.ChatEntry{Role: "question", Text: lead, Questions: qs, TS: ts})
						continue
					}
				}
				lbl := summarizeCodexTool(name, payload["arguments"])
				out = append(out, provider.ChatEntry{
					Role:      "tool",
					Text:      lbl,
					ToolLabel: lbl,
					ToolDiffs: extractCodexToolDiffs(name, payload["arguments"]),
					TS:        ts,
				})

			case "custom_tool_call":
				name := strField(payload, "name")
				if name == "" {
					continue
				}
				lbl := summarizeCodexTool(name, payload["input"])
				out = append(out, provider.ChatEntry{
					Role:      "tool",
					Text:      lbl,
					ToolLabel: lbl,
					ToolDiffs: extractCodexToolDiffs(name, payload["input"]),
					TS:        ts,
				})

			case "function_call_output", "custom_tool_call_output":
				if txt, isErr, ok := summarizeCodexToolOutput(payload["output"]); ok {
					out = append(out, provider.ChatEntry{Role: "tool_result", Text: txt, IsError: isErr, TS: ts})
				}
			}
		}
	}
	return out
}

func extractCodexParts(raw any, includeImages bool) string {
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	arr, ok := raw.([]any)
	if !ok {
		return ""
	}
	var texts []string
	images := 0
	for _, item := range arr {
		b, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t := strings.ToLower(strField(b, "type"))
		switch t {
		case "text", "input_text", "output_text":
			if s := strField(b, "text"); s != "" {
				texts = append(texts, s)
			}
		case "image", "local_image", "input_image":
			images++
		}
	}
	if includeImages {
		if images == 1 {
			texts = append(texts, "[图片]")
		} else if images > 1 {
			texts = append(texts, fmt.Sprintf("[图片 ×%d]", images))
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n"))
}

func summarizeCodexTool(name string, rawInput any) string {
	toolName := strings.TrimSpace(name)
	if toolName == "" {
		toolName = "tool"
	}
	parsed := provider.ParseMaybeJSON(rawInput)
	if toolName == "apply_patch" {
		var text string
		if s, ok := parsed.(string); ok {
			text = s
		} else if m, ok := parsed.(map[string]any); ok {
			text, _ = m["input"].(string)
		}
		if m := codexApplyFileRe.FindStringSubmatch(text); len(m) == 2 {
			return fmt.Sprintf("apply_patch(%s)", provider.ClipLine(m[1], 80))
		}
		return "apply_patch"
	}
	if s, ok := parsed.(string); ok {
		if t := strings.TrimSpace(s); t != "" {
			return fmt.Sprintf("%s(%s)", toolName, provider.ClipLine(t, 80))
		}
		return toolName
	}
	obj, ok := parsed.(map[string]any)
	if !ok {
		return toolName
	}
	if prefKeys, ok := codexToolArgKeys[toolName]; ok {
		for _, k := range prefKeys {
			if arg := extractStringOrSlice(obj[k]); arg != "" {
				return fmt.Sprintf("%s(%s)", toolName, provider.ClipLine(arg, 80))
			}
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if arg := extractStringOrSlice(obj[k]); arg != "" {
			return fmt.Sprintf("%s(%s)", toolName, provider.ClipLine(arg, 80))
		}
	}
	return toolName
}

func extractStringOrSlice(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	if arr, ok := v.([]any); ok && len(arr) > 0 {
		parts := make([]string, 0, len(arr))
		for _, it := range arr {
			s, ok := it.(string)
			if !ok {
				return ""
			}
			parts = append(parts, s)
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	}
	return ""
}

func summarizeCodexToolOutput(raw any) (string, bool, bool) {
	var text string
	switch v := raw.(type) {
	case string:
		text = strings.TrimSpace(v)
	case []any:
		var parts []string
		for _, it := range v {
			if s, ok := it.(string); ok {
				parts = append(parts, s)
			} else if m, ok := it.(map[string]any); ok {
				if s := strField(m, "text"); s != "" {
					parts = append(parts, s)
				}
			}
		}
		text = strings.TrimSpace(strings.Join(parts, "\n"))
	}
	if text == "" || codexAcceptRe.MatchString(text) {
		return "", false, false
	}

	rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		t := strings.TrimSpace(l)
		if t == "" || codexNoiseLineRe.MatchString(t) {
			continue
		}
		lines = append(lines, t)
	}

	m := codexExitCodeRe.FindStringSubmatch(text)
	hasExit := len(m) == 2
	exitCode := 0
	if hasExit {
		exitCode, _ = strconv.Atoi(m[1])
	}
	head := text
	if len(head) > 400 {
		head = head[:400]
	}
	isErr := (hasExit && exitCode != 0) || codexErrHintRe.MatchString(head)

	if hasExit {
		detail := ""
		for _, l := range lines {
			if !codexExitCodeRe.MatchString(l) {
				detail = l
				break
			}
		}
		if detail != "" {
			return provider.ClipLine(fmt.Sprintf("exit %d · %s", exitCode, detail), 100), isErr, true
		}
		return fmt.Sprintf("exit %d", exitCode), isErr, true
	}
	if len(lines) > 0 {
		return provider.ClipLine(lines[0], 100), isErr, true
	}
	if isErr {
		return "执行失败", true, true
	}
	return "", false, false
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
		Entries:    ParseCodexLines(res.Lines),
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
	col := provider.NewHistoryTurnCollector(ref.Cwd, true)
	provider.StreamTailLines(file, provider.MaxHistoryTailBytes, func(line string) {
		if strings.Contains(line, `"function_call_output"`) || strings.Contains(line, `"custom_tool_call_output"`) {
			return
		}
		for _, e := range ParseCodexLines([]string{line}) {
			col.Push(e)
		}
	})
	return col.Results(limit), file, nil
}

func extractCodexToolDiffs(name string, rawInput any) []protocol.DiffFile {
	if strings.TrimSpace(name) != "apply_patch" {
		return nil
	}
	parsed := provider.ParseMaybeJSON(rawInput)
	var patchText string
	switch v := parsed.(type) {
	case string:
		patchText = v
	case map[string]any:
		if s, ok := v["input"].(string); ok {
			patchText = s
		} else if s, ok := v["patch"].(string); ok {
			patchText = s
		}
	}
	if strings.TrimSpace(patchText) == "" {
		return nil
	}
	return provider.ParseApplyPatch(patchText)
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func sliceLen(v any) int {
	if a, ok := v.([]any); ok {
		return len(a)
	}
	return 0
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
