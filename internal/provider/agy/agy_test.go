package agy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

func TestAgyPollTranscriptInPlaceRewriteAndTruncateRecovery(t *testing.T) {
	ctx := context.Background()
	p := New()

	dir := t.TempDir()
	file := filepath.Join(dir, "transcript.jsonl")
	ref := provider.TranscriptRef{TranscriptPath: file}

	bulky := strings.Repeat("x", 600)
	step100Bulky := `{"step_index":100,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>` + bulky + `</USER_REQUEST>"}` + "\n"
	step101 := `{"step_index":101,"source":"MODEL","type":"PLANNER_RESPONSE","content":"old reply 101"}` + "\n"
	if err := os.WriteFile(file, []byte(step100Bulky+step101), 0o600); err != nil {
		t.Fatalf("write initial transcript: %v", err)
	}

	// 0. Fresh anchor records Offset + LastStepIndex=101 without replaying history.
	res0, err := p.PollTranscript(ctx, ref, nil, nil)
	if err != nil || res0 == nil || res0.NextCursor == nil {
		t.Fatalf("anchor PollTranscript: res=%+v err=%v", res0, err)
	}
	if len(res0.Entries) != 0 {
		t.Fatalf("expected no replayed entries on fresh anchor, got %+v", res0.Entries)
	}
	if res0.NextCursor.LastStepIndex == nil || *res0.NextCursor.LastStepIndex != 101 {
		t.Fatalf("expected LastStepIndex=101 on anchor, got %+v", res0.NextCursor)
	}
	oldOffset := res0.NextCursor.Offset

	// 1. In-place shrink rewrite (size < oldOffset) + new step 102 -> emits ONLY step 102.
	step100Short := `{"step_index":100,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>short</USER_REQUEST>"}` + "\n"
	step102 := `{"step_index":102,"source":"MODEL","type":"PLANNER_RESPONSE","content":"final reply after rewrite"}` + "\n"
	rewritten1 := step100Short + step101 + step102
	if int64(len(rewritten1)) >= oldOffset {
		t.Fatalf("test setup error: rewritten1 len %d must be < oldOffset %d", len(rewritten1), oldOffset)
	}
	if err := os.WriteFile(file, []byte(rewritten1), 0o600); err != nil {
		t.Fatalf("rewrite1: %v", err)
	}
	res1, err := p.PollTranscript(ctx, ref, res0.NextCursor, nil)
	if err != nil || res1 == nil || res1.NextCursor == nil {
		t.Fatalf("PollTranscript after shrink rewrite: res=%+v err=%v", res1, err)
	}
	if len(res1.Entries) != 1 || res1.Entries[0].Role != "assistant" || res1.Entries[0].Text != "final reply after rewrite" {
		t.Fatalf("expected ONLY step 102 assistant reply, got %+v", res1.Entries)
	}
	if res1.NextCursor.LastStepIndex == nil || *res1.NextCursor.LastStepIndex != 102 || res1.NextCursor.Offset != int64(len(rewritten1)) {
		t.Fatalf("unexpected cursor after rewrite1: %+v (want offset=%d step=102)", res1.NextCursor, len(rewritten1))
	}

	// 2. Transient size == 0 during O_TRUNC preserves cursor; subsequent shrunk rewrite with step 103 emits ONLY step 103.
	if err := os.Truncate(file, 0); err != nil {
		t.Fatalf("truncate to 0: %v", err)
	}
	resZero, err := p.PollTranscript(ctx, ref, res1.NextCursor, nil)
	if err != nil || resZero == nil || resZero.NextCursor == nil {
		t.Fatalf("PollTranscript at size=0: res=%+v err=%v", resZero, err)
	}
	if len(resZero.Entries) != 0 {
		t.Fatalf("expected 0 entries at size=0, got %+v", resZero.Entries)
	}
	if !resZero.NextCursor.Equal(res1.NextCursor) {
		t.Fatalf("expected cursor preserved at size=0, got %+v want %+v", resZero.NextCursor, res1.NextCursor)
	}

	step103 := `{"step_index":103,"source":"MODEL","type":"PLANNER_RESPONSE","content":"reply 103"}` + "\n"
	rewritten2 := `{"step_index":102,"source":"MODEL","type":"PLANNER_RESPONSE","content":"r102"}` + "\n" + step103
	if int64(len(rewritten2)) >= resZero.NextCursor.Offset {
		t.Fatalf("test setup error: rewritten2 len %d must be < old offset %d", len(rewritten2), resZero.NextCursor.Offset)
	}
	if err := os.WriteFile(file, []byte(rewritten2), 0o600); err != nil {
		t.Fatalf("rewrite2: %v", err)
	}
	res2, err := p.PollTranscript(ctx, ref, resZero.NextCursor, nil)
	if err != nil || res2 == nil || res2.NextCursor == nil {
		t.Fatalf("PollTranscript after size=0 recovery: res=%+v err=%v", res2, err)
	}
	if len(res2.Entries) != 1 || res2.Entries[0].Text != "reply 103" {
		t.Fatalf("expected ONLY step 103 reply, got %+v", res2.Entries)
	}
	if res2.NextCursor.LastStepIndex == nil || *res2.NextCursor.LastStepIndex != 103 {
		t.Fatalf("expected LastStepIndex=103, got %+v", res2.NextCursor)
	}

	// 3. Mid-rewrite partial flush (size < oldOffset, maxStep <= 103, incomplete trailing line) followed by full flush + step 104.
	partialPrefix := `{"step_index":100,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>a</USER_REQUEST>"}` + "\n"
	partialHalf := `{"step_index":102,"source":"MODEL","type":"PLANNER_RES`
	if err := os.WriteFile(file, []byte(partialPrefix+partialHalf), 0o600); err != nil {
		t.Fatalf("write partial mid-rewrite: %v", err)
	}
	resMid, err := p.PollTranscript(ctx, ref, res2.NextCursor, nil)
	if err != nil || resMid == nil || resMid.NextCursor == nil {
		t.Fatalf("PollTranscript mid-rewrite: res=%+v err=%v", resMid, err)
	}
	if len(resMid.Entries) != 0 {
		t.Fatalf("expected 0 entries mid-rewrite, got %+v", resMid.Entries)
	}
	if resMid.NextCursor.Offset != int64(len(partialPrefix)) || resMid.NextCursor.LastStepIndex == nil || *resMid.NextCursor.LastStepIndex != 103 {
		t.Fatalf("expected Offset=%d and LastStepIndex=103 mid-rewrite, got %+v", len(partialPrefix), resMid.NextCursor)
	}

	step104 := `{"step_index":104,"source":"MODEL","type":"PLANNER_RESPONSE","content":"reply 104 after mid-rewrite"}` + "\n"
	completed := partialPrefix + step102 + step103 + step104
	if err := os.WriteFile(file, []byte(completed), 0o600); err != nil {
		t.Fatalf("write completed rewrite: %v", err)
	}
	res3, err := p.PollTranscript(ctx, ref, resMid.NextCursor, nil)
	if err != nil || res3 == nil || res3.NextCursor == nil {
		t.Fatalf("PollTranscript after completed rewrite: res=%+v err=%v", res3, err)
	}
	if len(res3.Entries) != 1 || res3.Entries[0].Text != "reply 104 after mid-rewrite" {
		t.Fatalf("expected ONLY step 104 without duplicating 102/103, got %+v", res3.Entries)
	}
	if res3.NextCursor.LastStepIndex == nil || *res3.NextCursor.LastStepIndex != 104 {
		t.Fatalf("expected LastStepIndex=104, got %+v", res3.NextCursor)
	}

	// 4. In-place rewrite whose final size > oldOffset shifts byte boundaries so oldOffset lands mid-line.
	step105 := `{"step_index":105,"source":"MODEL","type":"PLANNER_RESPONSE","content":"reply 105 ` + strings.Repeat("z", 120) + `"}` + "\n"
	shifted := `{"step_index":100,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>shifted-by-7-bytes</USER_REQUEST>"}` + "\n" +
		step102 + step103 + step104 + step105
	if int64(len(shifted)) <= res3.NextCursor.Offset {
		t.Fatalf("test setup error: shifted len %d must be > old offset %d", len(shifted), res3.NextCursor.Offset)
	}
	if err := os.WriteFile(file, []byte(shifted), 0o600); err != nil {
		t.Fatalf("write shifted rewrite: %v", err)
	}
	res4, err := p.PollTranscript(ctx, ref, res3.NextCursor, nil)
	if err != nil || res4 == nil || res4.NextCursor == nil {
		t.Fatalf("PollTranscript after shifted rewrite: res=%+v err=%v", res4, err)
	}
	if len(res4.Entries) != 1 || !strings.HasPrefix(res4.Entries[0].Text, "reply 105 ") {
		t.Fatalf("expected ONLY step 105 after mid-line byte shift, got %+v", res4.Entries)
	}
	if res4.NextCursor.LastStepIndex == nil || *res4.NextCursor.LastStepIndex != 105 || res4.NextCursor.Offset != int64(len(shifted)) {
		t.Fatalf("unexpected cursor after shifted rewrite: %+v", res4.NextCursor)
	}
}
