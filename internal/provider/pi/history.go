package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

var (
	piQuestionTools = map[string]bool{
		"ask_user_question": true,
		"AskUserQuestion":   true,
		"ask_question":      true,
		"ask_user":          true,
	}
	piToolArgKeys = map[string][]string{
		"bash":          {"command", "cmd"},
		"powershell":    {"command", "cmd"},
		"read":          {"path", "file_path"},
		"write":         {"path", "file_path"},
		"edit":          {"path", "file_path"},
		"grep":          {"pattern", "query"},
		"ffgrep":        {"pattern", "query"},
		"find":          {"pattern", "query", "path"},
		"fffind":        {"pattern", "query", "path"},
		"ls":            {"path"},
		"web_search":    {"query", "queries"},
		"fetch_content": {"url", "urls"},
		"mcp":           {"tool", "search", "server"},
		"todo":          {"action", "subject"},
		"subagent":      {"agent", "task"},
		"codemode":      {"code", "script"},
	}
)

func findSessionFileInDir(dir, sessionID string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	low := strings.ToLower(sessionID)
	exact := low + ".jsonl"
	suffix := "_" + low + ".jsonl"
	var bestPath string
	var bestMod int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ln := strings.ToLower(e.Name())
		if ln == exact || strings.HasSuffix(ln, suffix) {
			if info, err := e.Info(); err == nil && info.ModTime().UnixNano() > bestMod {
				bestMod = info.ModTime().UnixNano()
				bestPath = filepath.Join(dir, e.Name())
			}
		}
	}
	return bestPath
}

func findSessionFileByID(root, sessionID, cwd string) string {
	if cwd != "" {
		if p := findSessionFileInDir(filepath.Join(root, EncodeCwd(cwd)), sessionID); p != "" {
			return p
		}
	}
	if p := findSessionFileInDir(root, sessionID); p != "" {
		return p
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	type dirEntry struct {
		path string
		mod  int64
	}
	var dirs []dirEntry
	for _, e := range entries {
		if e.IsDir() {
			if info, err := e.Info(); err == nil {
				dirs = append(dirs, dirEntry{path: filepath.Join(root, e.Name()), mod: info.ModTime().UnixNano()})
			}
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].mod > dirs[j].mod })
	for _, d := range dirs {
		if p := findSessionFileInDir(d.path, sessionID); p != "" {
			return p
		}
	}
	return ""
}

func newestJSONLInDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var bestPath string
	var bestMod int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().UnixNano() > bestMod {
			bestMod = info.ModTime().UnixNano()
			bestPath = filepath.Join(dir, e.Name())
		}
	}
	return bestPath
}

// ResolveSessionByPID checks PID pointer (<siligodHome>/pi-sessions/<pid>.json with procStart), env, and cmdline flags.
func ResolveSessionByPID(agentPID int, env provider.EnvMap, procRoot string) *provider.NativeSession {
	if agentPID <= 1 {
		return nil
	}
	effectiveEnv := provider.EnvMap{}
	for k, v := range env {
		effectiveEnv[k] = v
	}
	procEnv, _ := proc.ReadEnviron(agentPID, procRoot)
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "SILIGOD_HOME", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		if v := strings.TrimSpace(procEnv[k]); v != "" {
			effectiveEnv[k] = v
		}
	}
	liveStart := proc.ReadStartTime(agentPID, procRoot)

	// 1. PID pointer file.
	ptrPath := filepath.Join(provider.SiligodHome(effectiveEnv), "pi-sessions", fmt.Sprintf("%d.json", agentPID))
	if raw, err := os.ReadFile(ptrPath); err == nil {
		var ptr struct {
			PID            *int   `json:"pid"`
			SessionID      string `json:"sessionId"`
			TranscriptPath string `json:"transcriptPath"`
			ProcStart      any    `json:"procStart"`
		}
		if json.Unmarshal(raw, &ptr) == nil {
			pidOK := ptr.PID == nil || *ptr.PID == agentPID
			startOK := true
			if ptr.ProcStart != nil && liveStart != "" {
				ps := strings.TrimSpace(fmt.Sprintf("%v", ptr.ProcStart))
				if ps != "" && ps != liveStart {
					startOK = false
				}
			}
			sid := strings.TrimSpace(ptr.SessionID)
			tp := strings.TrimSpace(ptr.TranscriptPath)
			if pidOK && startOK && (sid != "" || tp != "") {
				return &provider.NativeSession{SessionID: sid, TranscriptPath: tp}
			}
		}
	}

	// 2. Process environment variables.
	if sf, sid := strings.TrimSpace(procEnv["PI_SESSION_FILE"]), strings.TrimSpace(procEnv["PI_SESSION_ID"]); sf != "" || sid != "" {
		return &provider.NativeSession{SessionID: sid, TranscriptPath: sf}
	}

	// 3. Cmdline --session / --session-id flags.
	if tokens, err := proc.ReadCmdline(agentPID, procRoot); err == nil {
		for i := 0; i < len(tokens); i++ {
			tok := tokens[i]
			var flag, val string
			switch {
			case tok == "--session" || tok == "--session-id":
				flag = tok
				if i+1 < len(tokens) {
					val = strings.TrimSpace(tokens[i+1])
				}
			case strings.HasPrefix(tok, "--session="):
				flag = "--session"
				val = strings.TrimSpace(strings.TrimPrefix(tok, "--session="))
			case strings.HasPrefix(tok, "--session-id="):
				flag = "--session-id"
				val = strings.TrimSpace(strings.TrimPrefix(tok, "--session-id="))
			}
			if val == "" {
				continue
			}
			if flag == "--session" && (strings.HasSuffix(val, ".jsonl") || strings.ContainsAny(val, `/\`)) {
				abs, _ := filepath.Abs(val)
				if fileExists(abs) {
					return &provider.NativeSession{TranscriptPath: abs}
				}
			}
			tp := findSessionFileByID(SessionsRoot(effectiveEnv), val, "")
			return &provider.NativeSession{SessionID: val, TranscriptPath: tp}
		}
	}
	return nil
}

func ResolveTranscript(ref provider.TranscriptRef, env provider.EnvMap, strict bool) string {
	if ref.TranscriptPath != "" && fileExists(ref.TranscriptPath) {
		return ref.TranscriptPath
	}
	root := SessionsRoot(env)
	if ref.SessionID != "" {
		return findSessionFileByID(root, ref.SessionID, ref.Cwd)
	}
	if ref.Cwd != "" && !strict && ref.SessionID == "" {
		return newestJSONLInDir(filepath.Join(root, EncodeCwd(ref.Cwd)))
	}
	return ""
}

func (p *Provider) ResolveNativeSession(_ context.Context, paneID string, agentPID int, cwd string, allowCwdFallback bool, env provider.EnvMap) *provider.NativeSession {
	if ns := ResolveSessionByPID(agentPID, env, ""); ns != nil {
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

// PollTranscript implements Pi's critical lazy-flush first-turn `offset=0` anchoring so turn #1 is never swallowed.
func (p *Provider) PollTranscript(_ context.Context, ref provider.TranscriptRef, cursor *provider.StreamCursor, env provider.EnvMap) (*provider.TranscriptPollResult, error) {
	if ref.SessionID == "" && ref.TranscriptPath == "" {
		return nil, nil
	}
	file := ResolveTranscript(ref, env, true)
	if file == "" {
		if strings.HasSuffix(ref.TranscriptPath, ".jsonl") &&
			!(cursor != nil && cursor.File == ref.TranscriptPath && cursor.Offset > 0) {
			return &provider.TranscriptPollResult{
				NextCursor: &provider.StreamCursor{File: ref.TranscriptPath, Offset: 0},
				Entries:    []provider.ChatEntry{},
				Source:     "", // Omit source so fsnotify does not watch a non-existent file yet.
			}, nil
		}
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
		Entries:    ParsePiLines(res.Lines),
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
		if strings.Contains(line, `"role":"toolResult"`) || strings.Contains(line, `"role": "toolResult"`) {
			return
		}
		for _, e := range ParsePiLines([]string{line}) {
			col.Push(e)
		}
	})
	return col.Results(limit), file, nil
}

// NormalizeHook converts Pi extension hook payloads into unified NormalizedHookEvents.
func (p *Provider) NormalizeHook(raw map[string]any) *provider.NormalizedHookEvent {
	if raw == nil {
		return nil
	}
	name := strField(raw, "hook_event_name")
	if name == "" {
		return nil
	}
	ev := &provider.NormalizedHookEvent{
		ProviderID:     protocol.ProviderPi,
		PaneID:         strField(raw, "paneId"),
		SessionID:      orDefault(strField(raw, "session_id"), strField(raw, "sessionId")),
		TranscriptPath: strField(raw, "transcript_path"),
		Cwd:            strField(raw, "cwd"),
		TS:             time.Now().UTC().Format(time.RFC3339),
	}
	switch name {
	case "session_start":
		ev.Type = provider.HookSessionStart
	case "user_prompt", "before_agent_start":
		ev.Type = provider.HookUserPrompt
	case "tool_call":
		tname := strField(raw, "tool_name")
		if piQuestionTools[tname] {
			if qs := provider.ParseAskQuestions(raw["tool_input"]); len(qs) > 0 {
				ev.Type = provider.HookQuestion
				ev.Summary = tname
				ev.Questions = qs
				return ev
			}
		}
		return nil
	case "tool_execution_end", "tool_result":
		ev.Type = provider.HookToolUse
		ev.Summary = strField(raw, "tool_name")
	case "agent_settled", "agent_end":
		ev.Type = provider.HookTurnDone
		if b, ok := raw["aborted"].(bool); ok && b {
			ev.Summary = "interrupted"
		}
	case "ui_prompt_start":
		kind := strings.ToLower(strField(raw, "kind"))
		title := firstLine(strField(raw, "title"), 120)
		switch kind {
		case "confirm":
			ev.Type = provider.HookPermission
			ev.Summary = orDefault(title, "等待确认")
		case "select", "input", "editor", "custom":
			ev.Type = provider.HookWaiting
			ev.Summary = orDefault(title, "等待输入")
		default:
			return nil
		}
	case "error":
		ev.Type = provider.HookError
		ev.Summary = orDefault(firstLine(orDefault(strField(raw, "message"), strField(raw, "error")), 120), "任务执行失败")
	case "session_shutdown":
		reason := strings.ToLower(strField(raw, "reason"))
		if reason == "reload" || reason == "new" || reason == "resume" || reason == "fork" {
			return nil
		}
		ev.Type = provider.HookSessionEnd
		ev.Summary = firstLine(reason, 120)
	default:
		return nil
	}
	return ev
}

// ParsePiLines parses Pi session JSONL message records.
func ParsePiLines(lines []string) []provider.ChatEntry {
	var out []provider.ChatEntry
	for _, line := range lines {
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil || strField(rec, "type") != "message" {
			continue
		}
		msg, ok := rec["message"].(map[string]any)
		if !ok {
			continue
		}
		ts := extractPiTS(rec, msg)
		role := strField(msg, "role")
		switch role {
		case "system", "custom", "compactionSummary", "branchSummary":
			continue

		case "user":
			txt, imgs := extractPiTextAndImages(msg["content"])
			parts := []string{}
			if txt != "" {
				parts = append(parts, txt)
			}
			if imgs == 1 {
				parts = append(parts, "[图片]")
			} else if imgs > 1 {
				parts = append(parts, fmt.Sprintf("[图片 ×%d]", imgs))
			}
			if len(parts) > 0 {
				out = append(out, provider.ChatEntry{Role: "user", Text: strings.Join(parts, "\n"), TS: ts})
			}

		case "bashExecution":
			if cmd := strField(msg, "command"); cmd != "" {
				out = append(out, provider.ChatEntry{Role: "user", Text: "! " + cmd, TS: ts})
			}
			output := strField(msg, "output")
			exitVal, hasExit := msg["exitCode"].(float64)
			cancelled, _ := msg["cancelled"].(bool)
			isErr := cancelled || (hasExit && int(exitVal) != 0)
			firstOut := firstLine(output, 100)
			if firstOut != "" || isErr {
				var detail string
				switch {
				case hasExit && firstOut != "":
					detail = fmt.Sprintf("exit %d · %s", int(exitVal), firstOut)
				case hasExit:
					detail = fmt.Sprintf("exit %d", int(exitVal))
				case cancelled:
					detail = "已取消"
				default:
					detail = firstOut
				}
				out = append(out, provider.ChatEntry{Role: "tool_result", Text: provider.ClipLine(detail, 100), IsError: isErr, TS: ts})
			}

		case "toolResult":
			isErr, _ := msg["isError"].(bool)
			txt, imgs := extractPiTextAndImages(msg["content"])
			firstOut := firstLine(txt, 100)
			switch {
			case firstOut != "":
				out = append(out, provider.ChatEntry{Role: "tool_result", Text: firstOut, IsError: isErr, TS: ts})
			case imgs == 1:
				out = append(out, provider.ChatEntry{Role: "tool_result", Text: "[图片]", IsError: isErr, TS: ts})
			case imgs > 1:
				out = append(out, provider.ChatEntry{Role: "tool_result", Text: fmt.Sprintf("[图片 ×%d]", imgs), IsError: isErr, TS: ts})
			case isErr:
				out = append(out, provider.ChatEntry{Role: "tool_result", Text: "执行失败", IsError: true, TS: ts})
			}

		case "assistant":
			stopReason := strField(msg, "stopReason")
			errMsg := strField(msg, "errorMessage")
			type piToolEntry struct {
				label string
				diffs []protocol.DiffFile
			}
			var thinkings, texts []string
			var tools []piToolEntry
			var askQs []protocol.PromptQuestion

			switch c := msg["content"].(type) {
			case string:
				if t := strings.TrimSpace(c); t != "" {
					texts = append(texts, t)
				}
			case []any:
				for _, rb := range c {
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
					case "toolCall":
						tname := strField(b, "name")
						if tname == "" {
							continue
						}
						if piQuestionTools[tname] {
							if qs := provider.ParseAskQuestions(b["arguments"]); len(qs) > 0 {
								askQs = qs
								continue
							}
						}
						tools = append(tools, piToolEntry{
							label: summarizePiTool(tname, b["arguments"]),
							diffs: extractPiToolDiffs(tname, b["arguments"]),
						})
					}
				}
			}

			for _, th := range thinkings {
				out = append(out, provider.ChatEntry{Role: "thinking", Text: th, TS: ts})
			}
			joined := strings.Join(texts, "\n")
			hasTools := len(tools) > 0 || len(askQs) > 0

			switch stopReason {
			case "error":
				if joined != "" {
					isF := !hasTools
					out = append(out, provider.ChatEntry{Role: "assistant", Text: joined, IsFinal: &isF, TS: ts})
				}
				if errMsg != "" || joined == "" {
					isF := true
					out = append(out, provider.ChatEntry{Role: "assistant", Text: "⚠️ " + orDefault(errMsg, "请求出错"), IsFinal: &isF, TS: ts})
				}
			case "aborted":
				if len(askQs) > 0 {
					out = append(out, provider.ChatEntry{Role: "question", Text: joined, Questions: askQs, TS: ts})
				} else if joined != "" {
					isF := !hasTools
					out = append(out, provider.ChatEntry{Role: "assistant", Text: joined, IsFinal: &isF, TS: ts})
				}
			default:
				isF := !hasTools && stopReason != "toolUse"
				if len(askQs) > 0 {
					out = append(out, provider.ChatEntry{Role: "question", Text: joined, Questions: askQs, TS: ts})
				} else if joined != "" {
					out = append(out, provider.ChatEntry{Role: "assistant", Text: joined, IsFinal: &isF, TS: ts})
				}
			}
			for _, tl := range tools {
				out = append(out, provider.ChatEntry{
					Role:      "tool",
					Text:      tl.label,
					ToolLabel: tl.label,
					ToolDiffs: tl.diffs,
					TS:        ts,
				})
			}
		}
	}
	return out
}

func extractPiTS(rec, msg map[string]any) string {
	if s := strField(rec, "timestamp"); s != "" {
		return s
	}
	if ms, ok := msg["timestamp"].(float64); ok && ms > 0 {
		return time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339)
	}
	return ""
}

func extractPiTextAndImages(content any) (string, int) {
	if s, ok := content.(string); ok {
		return strings.TrimSpace(s), 0
	}
	arr, ok := content.([]any)
	if !ok {
		return "", 0
	}
	var texts []string
	imgs := 0
	for _, it := range arr {
		b, ok := it.(map[string]any)
		if !ok {
			continue
		}
		switch strField(b, "type") {
		case "text":
			if t := strField(b, "text"); t != "" {
				texts = append(texts, t)
			}
		case "image":
			imgs++
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n")), imgs
}

func extractPiToolDiffs(name string, rawInput any) []protocol.DiffFile {
	toolName := strings.ToLower(strings.TrimSpace(name))
	if toolName != "edit" && toolName != "write" {
		return nil
	}
	obj, ok := provider.ParseMaybeJSON(rawInput).(map[string]any)
	if !ok {
		return nil
	}
	pickStr := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := obj[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	path := strings.TrimSpace(pickStr("path", "file_path"))
	if path == "" {
		return nil
	}
	switch toolName {
	case "edit":
		var edits []provider.EditReplacement
		if rawEdits, ok := obj["edits"].([]any); ok {
			for _, item := range rawEdits {
				if m, ok := item.(map[string]any); ok {
					oldS, _ := m["oldText"].(string)
					if oldS == "" {
						oldS, _ = m["old_text"].(string)
					}
					if oldS == "" {
						oldS, _ = m["old_string"].(string)
					}
					newS, _ := m["newText"].(string)
					if newS == "" {
						newS, _ = m["new_text"].(string)
					}
					if newS == "" {
						newS, _ = m["new_string"].(string)
					}
					edits = append(edits, provider.EditReplacement{OldText: oldS, NewText: newS})
				}
			}
		}
		if len(edits) == 0 {
			oldS := pickStr("oldText", "old_text", "old_string", "target")
			newS := pickStr("newText", "new_text", "new_string", "replacement")
			if oldS != "" || newS != "" {
				edits = append(edits, provider.EditReplacement{OldText: oldS, NewText: newS})
			}
		}
		if df, ok := provider.BuildEditDiffFile(path, edits); ok {
			return []protocol.DiffFile{df}
		}
	case "write":
		content := pickStr("content")
		if df, ok := provider.BuildWriteDiffFile(path, content, false); ok {
			return []protocol.DiffFile{df}
		}
	}
	return nil
}

func summarizePiTool(name string, rawInput any) string {
	toolName := strings.TrimSpace(name)
	if toolName == "" {
		toolName = "tool"
	}
	parsed := provider.ParseMaybeJSON(rawInput)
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
	if prefKeys, ok := piToolArgKeys[toolName]; ok {
		for _, k := range prefKeys {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				return fmt.Sprintf("%s(%s)", toolName, provider.ClipLine(s, 80))
			}
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
			return fmt.Sprintf("%s(%s)", toolName, provider.ClipLine(s, 80))
		}
	}
	return toolName
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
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
