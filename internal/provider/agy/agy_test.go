package agy

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fingergohappy/siligod/internal/provider"
)

func TestAgyTruncatedBackLookupAndMultiUserRequest(t *testing.T) {
	dir := t.TempDir()
	compact := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")

	compactLines := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>first ask</USER_REQUEST>\n<USER_REQUEST>second ask</USER_REQUEST>"}` + "\n" +
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","content":"short...","truncated_fields":["content"]}` + "\n"
	fullLines := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","content":"full untruncated answer"}` + "\n"

	_ = os.WriteFile(compact, []byte(compactLines), 0o600)
	_ = os.WriteFile(full, []byte(fullLines), 0o600)

	p := New()
	entries, _, err := p.FetchHistory(context.Background(), provider.TranscriptRef{TranscriptPath: compact}, 10, nil)
	if err != nil {
		t.Fatalf("FetchHistory: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries (2 split user requests + 1 full assistant), got %d: %+v", len(entries), entries)
	}
	if entries[0].Text != "first ask" || entries[1].Text != "second ask" {
		t.Fatalf("unexpected split user requests: %+v", entries[:2])
	}
	if entries[2].Text != "full untruncated answer" {
		t.Fatalf("expected back-looked-up full content, got %q", entries[2].Text)
	}
}

func TestAgyFormatInputAltMCutInAndHookInstall(t *testing.T) {
	home := t.TempDir()
	env := provider.EnvMap{"HOME": home}
	p := New()

	// Default queue mode: immediate=true -> submitKeys ["M-m"] (Alt+M).
	fi := p.FormatInput("hurry", true, env)
	if len(fi.SubmitKeys) != 1 || fi.SubmitKeys[0] != "M-m" {
		t.Fatalf("expected M-m submit key in queue mode, got %+v", fi)
	}
	cap1 := p.SendNowCapability(env)
	if !cap1.SupportsTrigger || len(cap1.TriggerKeys) != 1 || cap1.TriggerKeys[0] != "M-m" {
		t.Fatalf("expected SendNowCapability trigger M-m in queue mode, got %+v", cap1)
	}

	// send-immediately mode -> standard Enter (no custom submitKeys).
	settingsDir := filepath.Join(home, ".gemini", "antigravity-cli")
	_ = os.MkdirAll(settingsDir, 0o755)
	_ = os.WriteFile(filepath.Join(settingsDir, "settings.json"), []byte(`{"queuedMessages":"send-immediately"}`), 0o600)
	fi2 := p.FormatInput("hurry", true, env)
	if len(fi2.SubmitKeys) != 0 {
		t.Fatalf("expected default Enter in send-immediately mode, got %+v", fi2)
	}
	cap2 := p.SendNowCapability(env)
	if cap2.SupportsTrigger || len(cap2.TriggerKeys) != 0 {
		t.Fatalf("expected SendNowCapability trigger disabled in send-immediately mode, got %+v", cap2)
	}

	// Hook install/idempotency/uninstall without disturbing existing keys.
	hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	_ = os.MkdirAll(filepath.Dir(hooksPath), 0o755)
	_ = os.WriteFile(hooksPath, []byte(`{"userHook":{"enabled":true}}`), 0o600)

	rep1 := p.InstallHook(provider.HookInstallContext{HookScriptPath: "/usr/local/bin/siligod-hook", Env: env})
	if len(rep1) != 1 || rep1[0].Action != "updated" {
		t.Fatalf("expected updated, got %+v", rep1)
	}
	rep2 := p.InstallHook(provider.HookInstallContext{HookScriptPath: "/usr/local/bin/siligod-hook", Env: env})
	if len(rep2) != 1 || rep2[0].Action != "unchanged" {
		t.Fatalf("expected unchanged on second install, got %+v", rep2)
	}
	rep3 := p.UninstallHook(provider.HookInstallContext{Env: env})
	if len(rep3) != 1 || rep3[0].Action != "removed" {
		t.Fatalf("expected removed, got %+v", rep3)
	}
	doc := provider.LoadJSONObject(hooksPath)
	if _, ok := doc["userHook"]; !ok {
		t.Fatal("userHook was accidentally removed")
	}
}

func TestParseAgyAskQuestionStringifiedJSON(t *testing.T) {
	line := `{"step_index":2958,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-18T17:15:29Z","model":"gemini-4-neon-high","tool_calls":[{"name":"ask_question","args":{"questions":"[{\"is_multi_select\":false,\"options\":[\"(Recommended) 渲染完美，按钮清晰好点\",\"能看到选项，但样式还能微调\",\"手机端还没弹出选项卡片\"],\"question\":\"老大，这条 SiliGo 选项卡片在手机端渲染得怎么样？\"}]"}}]}`
	entries := ParseAgyLines([]string{line}, "")
	if len(entries) != 1 {
		t.Fatalf("expected 1 question entry, got %d: %+v", len(entries), entries)
	}
	e := entries[0]
	if e.Role != "question" || len(e.Questions) != 1 {
		t.Fatalf("expected role=question with 1 question, got %+v", e)
	}
	q := e.Questions[0]
	if q.MultiSelect || q.Question != "老大，这条 SiliGo 选项卡片在手机端渲染得怎么样？" {
		t.Fatalf("unexpected parsed question: %+v", q)
	}
	if len(q.Options) != 3 ||
		q.Options[0].Label != "(Recommended) 渲染完美，按钮清晰好点" ||
		q.Options[1].Label != "能看到选项，但样式还能微调" ||
		q.Options[2].Label != "手机端还没弹出选项卡片" {
		t.Fatalf("unexpected parsed options: %+v", q.Options)
	}
}
