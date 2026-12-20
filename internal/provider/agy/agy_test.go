package agy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestAgyPollTranscriptPendingRunningStepsAndRewrites(t *testing.T) {
	ctx := context.Background()
	p := New()

	t.Run("RUNNING PLANNER_RESPONSE rewritten in-place to DONE (grow and shrink)", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "transcript.jsonl")
		ref := provider.TranscriptRef{TranscriptPath: file}

		step200 := `{"step_index":200,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>` + strings.Repeat("a", 500) + `</USER_REQUEST>"}` + "\n"
		if err := os.WriteFile(file, []byte(step200), 0o600); err != nil {
			t.Fatalf("write step200: %v", err)
		}
		res0, err := p.PollTranscript(ctx, ref, nil, nil)
		if err != nil || res0 == nil || res0.NextCursor == nil || res0.NextCursor.LastStepIndex == nil || *res0.NextCursor.LastStepIndex != 200 {
			t.Fatalf("anchor failed: res=%+v err=%v", res0, err)
		}

		// Append RUNNING PLANNER_RESPONSE with thinking only -> must NOT emit or advance cursor!
		step201Running := `{"step_index":201,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","thinking":"draft thinking...","content":""}` + "\n"
		if err := os.WriteFile(file, []byte(step200+step201Running), 0o600); err != nil {
			t.Fatalf("write running: %v", err)
		}
		resRun, err := p.PollTranscript(ctx, ref, res0.NextCursor, nil)
		if err != nil || resRun == nil || resRun.NextCursor == nil {
			t.Fatalf("poll running: res=%+v err=%v", resRun, err)
		}
		if len(resRun.Entries) != 0 {
			t.Fatalf("expected 0 entries while RUNNING, got %+v", resRun.Entries)
		}
		if resRun.NextCursor.LastStepIndex == nil || *resRun.NextCursor.LastStepIndex != 200 || resRun.NextCursor.Offset != int64(len(step200)) {
			t.Fatalf("expected cursor held at step 200 offset %d while RUNNING, got %+v", len(step200), resRun.NextCursor)
		}

		// Subcase A: in-place rewrite to DONE where file grows -> emits thinking + final assistant reply!
		step201Done := `{"step_index":201,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","thinking":"final thinking","content":"full final reply"}` + "\n"
		if err := os.WriteFile(file, []byte(step200+step201Done), 0o600); err != nil {
			t.Fatalf("write done grow: %v", err)
		}
		resDone, err := p.PollTranscript(ctx, ref, resRun.NextCursor, nil)
		if err != nil || resDone == nil || resDone.NextCursor == nil {
			t.Fatalf("poll done grow: res=%+v err=%v", resDone, err)
		}
		if len(resDone.Entries) != 2 || resDone.Entries[0].Role != "thinking" || resDone.Entries[1].Role != "assistant" || resDone.Entries[1].Text != "full final reply" {
			t.Fatalf("expected thinking + assistant 'full final reply', got %+v", resDone.Entries)
		}
		if resDone.NextCursor.LastStepIndex == nil || *resDone.NextCursor.LastStepIndex != 201 {
			t.Fatalf("expected LastStepIndex=201, got %+v", resDone.NextCursor)
		}

		// Subcase B: RUNNING -> in-place shrink rewrite (newSize < oldOffset) to DONE -> emits reply cleanly!
		step202Running := `{"step_index":202,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","content":""}` + "\n"
		if err := os.WriteFile(file, []byte(step200+step201Done+step202Running), 0o600); err != nil {
			t.Fatalf("write 202 running: %v", err)
		}
		resRun2, _ := p.PollTranscript(ctx, ref, resDone.NextCursor, nil)
		if len(resRun2.Entries) != 0 || *resRun2.NextCursor.LastStepIndex != 201 {
			t.Fatalf("expected held at 201 for 202 RUNNING, got entries=%+v cur=%+v", resRun2.Entries, resRun2.NextCursor)
		}
		step200Short := `{"step_index":200,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>s</USER_REQUEST>"}` + "\n"
		step202Done := `{"step_index":202,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"shrunk final reply"}` + "\n"
		shrunk := step200Short + step201Done + step202Done
		if int64(len(shrunk)) >= resRun2.NextCursor.Offset {
			t.Fatalf("setup error: shrunk len %d must be < old offset %d", len(shrunk), resRun2.NextCursor.Offset)
		}
		if err := os.WriteFile(file, []byte(shrunk), 0o600); err != nil {
			t.Fatalf("write shrunk done: %v", err)
		}
		resDone2, _ := p.PollTranscript(ctx, ref, resRun2.NextCursor, nil)
		if len(resDone2.Entries) != 1 || resDone2.Entries[0].Role != "assistant" || resDone2.Entries[0].Text != "shrunk final reply" {
			t.Fatalf("expected ONLY 'shrunk final reply', got %+v", resDone2.Entries)
		}
		if *resDone2.NextCursor.LastStepIndex != 202 || resDone2.NextCursor.Offset != int64(len(shrunk)) {
			t.Fatalf("unexpected cursor after shrunk done: %+v", resDone2.NextCursor)
		}
	})

	t.Run("same-size in-place rewrite detected via mtime", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "transcript.jsonl")
		ref := provider.TranscriptRef{TranscriptPath: file}

		line1 := `{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>hello world</USER_REQUEST>"}` + "\n"
		line2 := `{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"initial-aaaa"}` + "\n"
		if err := os.WriteFile(file, []byte(line1+line2), 0o600); err != nil {
			t.Fatalf("write initial: %v", err)
		}
		t0 := time.Now().Add(-5 * time.Second)
		_ = os.Chtimes(file, t0, t0)

		res0, _ := p.PollTranscript(ctx, ref, nil, nil)
		if res0 == nil || *res0.NextCursor.LastStepIndex != 11 {
			t.Fatalf("anchor failed: %+v", res0)
		}

		// Rewrite same exact byte length where line1 shrinks and step 12 is added so total size == oldOffset.
		line1Short := `{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>hi</USER_REQUEST>"}` + "\n"
		line2Short := `{"step_index":11,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"i"}` + "\n"
		// Pad step 12 content so total bytes == len(line1+line2).
		prefix := line1Short + line2Short
		base12 := `{"step_index":12,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"ok-"}` + "\n"
		padLen := len(line1+line2) - len(prefix) - len(base12)
		if padLen < 0 {
			// Make initial line1 longer if needed; here len(line1+line2) is ~235 and prefix+base12 is ~290, so adjust.
			line1 = `{"step_index":10,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>` + strings.Repeat("w", 200) + `</USER_REQUEST>"}` + "\n"
			if err := os.WriteFile(file, []byte(line1+line2), 0o600); err != nil {
				t.Fatalf("rewrite longer initial: %v", err)
			}
			_ = os.Chtimes(file, t0, t0)
			res0, _ = p.PollTranscript(ctx, ref, nil, nil)
			padLen = len(line1+line2) - len(prefix) - len(base12)
		}
		line12 := `{"step_index":12,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"ok-` + strings.Repeat("p", padLen) + `"}` + "\n"
		sameSize := prefix + line12
		if int64(len(sameSize)) != res0.NextCursor.Offset {
			t.Fatalf("setup error: len %d != offset %d", len(sameSize), res0.NextCursor.Offset)
		}
		if err := os.WriteFile(file, []byte(sameSize), 0o600); err != nil {
			t.Fatalf("write sameSize: %v", err)
		}
		t1 := t0.Add(2 * time.Second)
		_ = os.Chtimes(file, t1, t1)

		res1, _ := p.PollTranscript(ctx, ref, res0.NextCursor, nil)
		if len(res1.Entries) != 1 || res1.Entries[0].Role != "assistant" || !strings.HasPrefix(res1.Entries[0].Text, "ok-") {
			t.Fatalf("expected step 12 emitted on same-size mtime change, got %+v", res1.Entries)
		}
		if *res1.NextCursor.LastStepIndex != 12 {
			t.Fatalf("expected LastStepIndex=12, got %+v", res1.NextCursor)
		}
	})

	t.Run("multi-step mini:%2 chain replay (3240..3245) drops zero replies", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "transcript.jsonl")
		ref := provider.TranscriptRef{TranscriptPath: file}

		s3239 := `{"step_index":3239,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"prev turn"}` + "\n"
		_ = os.WriteFile(file, []byte(s3239), 0o600)
		cur := func() *provider.StreamCursor {
			r, _ := p.PollTranscript(ctx, ref, nil, nil)
			return r.NextCursor
		}()

		// Tick 1: 3240 USER_INPUT DONE + 3241 PLANNER_RESPONSE RUNNING (empty)
		s3240 := `{"step_index":3240,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>q1</USER_REQUEST>"}` + "\n"
		s3241Run := `{"step_index":3241,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","content":""}` + "\n"
		_ = os.WriteFile(file, []byte(s3239+s3240+s3241Run), 0o600)
		r1, _ := p.PollTranscript(ctx, ref, cur, nil)
		if len(r1.Entries) != 1 || r1.Entries[0].Role != "user" || *r1.NextCursor.LastStepIndex != 3240 {
			t.Fatalf("tick1 expected user q1 & step=3240, got entries=%+v cur=%+v", r1.Entries, r1.NextCursor)
		}
		cur = r1.NextCursor

		// Tick 2: 3241 DONE (tool_calls=1) + 3242 GENERIC RUNNING (empty)
		s3241Done := `{"step_index":3241,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","thinking":"checking","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls"}}]}` + "\n"
		s3242Run := `{"step_index":3242,"source":"MODEL","type":"GENERIC","status":"RUNNING","content":""}` + "\n"
		_ = os.WriteFile(file, []byte(s3239+s3240+s3241Done+s3242Run), 0o600)
		r2, _ := p.PollTranscript(ctx, ref, cur, nil)
		if len(r2.Entries) != 2 || r2.Entries[0].Role != "thinking" || r2.Entries[1].Role != "tool" || *r2.NextCursor.LastStepIndex != 3241 {
			t.Fatalf("tick2 expected thinking+tool & step=3241, got entries=%+v cur=%+v", r2.Entries, r2.NextCursor)
		}
		cur = r2.NextCursor

		// Tick 3: 3242 DONE + 3243 PLANNER_RESPONSE RUNNING (thinking only)
		s3242Done := `{"step_index":3242,"source":"MODEL","type":"GENERIC","status":"DONE","content":"Command exited with code 0\nCommand output:\nok"}` + "\n"
		s3243Run := `{"step_index":3243,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","thinking":"forming answer","content":""}` + "\n"
		_ = os.WriteFile(file, []byte(s3239+s3240+s3241Done+s3242Done+s3243Run), 0o600)
		r3, _ := p.PollTranscript(ctx, ref, cur, nil)
		if len(r3.Entries) != 1 || r3.Entries[0].Role != "tool_result" || *r3.NextCursor.LastStepIndex != 3242 {
			t.Fatalf("tick3 expected tool_result & step=3242, got entries=%+v cur=%+v", r3.Entries, r3.NextCursor)
		}
		cur = r3.NextCursor

		// Tick 4: 3243 rewritten to DONE with final reply
		s3243Done := `{"step_index":3243,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","thinking":"forming answer","content":"answer 3243"}` + "\n"
		_ = os.WriteFile(file, []byte(s3239+s3240+s3241Done+s3242Done+s3243Done), 0o600)
		r4, _ := p.PollTranscript(ctx, ref, cur, nil)
		if len(r4.Entries) != 2 || r4.Entries[1].Role != "assistant" || r4.Entries[1].Text != "answer 3243" || *r4.NextCursor.LastStepIndex != 3243 {
			t.Fatalf("tick4 expected assistant 'answer 3243' & step=3243, got entries=%+v cur=%+v", r4.Entries, r4.NextCursor)
		}
		cur = r4.NextCursor

		// Tick 5: 3244 USER_INPUT + 3245 PLANNER_RESPONSE DONE
		s3244 := `{"step_index":3244,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>q2</USER_REQUEST>"}` + "\n"
		s3245 := `{"step_index":3245,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"answer 3245"}` + "\n"
		_ = os.WriteFile(file, []byte(s3239+s3240+s3241Done+s3242Done+s3243Done+s3244+s3245), 0o600)
		r5, _ := p.PollTranscript(ctx, ref, cur, nil)
		if len(r5.Entries) != 2 || r5.Entries[0].Role != "user" || r5.Entries[1].Role != "assistant" || r5.Entries[1].Text != "answer 3245" || *r5.NextCursor.LastStepIndex != 3245 {
			t.Fatalf("tick5 expected user q2 + assistant 'answer 3245', got entries=%+v cur=%+v", r5.Entries, r5.NextCursor)
		}
	})

	t.Run("background task GENERIC RUNNING does not block subsequent DONE reply", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "transcript.jsonl")
		ref := provider.TranscriptRef{TranscriptPath: file}

		s1 := `{"step_index":3372,"source":"MODEL","type":"GENERIC","status":"DONE","content":"OK"}` + "\n"
		_ = os.WriteFile(file, []byte(s1), 0o600)
		r0, _ := p.PollTranscript(ctx, ref, nil, nil)

		sBg := `{"step_index":3373,"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Created At: 2026-12-18\nTool is running as a background task with task id: t-3373"}` + "\n"
		sReply := `{"step_index":3374,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"background build started"}` + "\n"
		_ = os.WriteFile(file, []byte(s1+sBg+sReply), 0o600)

		r1, _ := p.PollTranscript(ctx, ref, r0.NextCursor, nil)
		if len(r1.Entries) != 2 || r1.Entries[0].Role != "tool_result" || r1.Entries[1].Role != "assistant" || r1.Entries[1].Text != "background build started" {
			t.Fatalf("expected background task + assistant reply both emitted, got %+v", r1.Entries)
		}
		if *r1.NextCursor.LastStepIndex != 3374 {
			t.Fatalf("expected LastStepIndex=3374, got %+v", r1.NextCursor)
		}
	})

	t.Run("exact-line-boundary skip gap recovers skipped step", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "transcript.jsonl")
		ref := provider.TranscriptRef{TranscriptPath: file}

		s301 := `{"step_index":301,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"step 301 reply"}` + "\n"
		s302 := `{"step_index":302,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"step 302 reply"}` + "\n"
		// Make initial s300 longer by EXACTLY len(s301) so after shrinking s300 and adding s301+s302,
		// oldOffset lands on the EXACT first byte of s302 (valid JSON, skipping s301!).
		s300Short := `{"step_index":300,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>x</USER_REQUEST>"}` + "\n"
		s300Long := `{"step_index":300,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>x` + strings.Repeat("y", len(s301)) + `</USER_REQUEST>"}` + "\n"
		_ = os.WriteFile(file, []byte(s300Long), 0o600)
		r0, _ := p.PollTranscript(ctx, ref, nil, nil)
		if r0.NextCursor.Offset != int64(len(s300Short)+len(s301)) {
			t.Fatalf("setup mismatch: offset=%d want=%d", r0.NextCursor.Offset, len(s300Short)+len(s301))
		}

		_ = os.WriteFile(file, []byte(s300Short+s301+s302), 0o600)
		r1, _ := p.PollTranscript(ctx, ref, r0.NextCursor, nil)
		if len(r1.Entries) != 2 || r1.Entries[0].Text != "step 301 reply" || r1.Entries[1].Text != "step 302 reply" {
			t.Fatalf("expected BOTH step 301 and 302 recovered on gap, got %+v", r1.Entries)
		}
		if *r1.NextCursor.LastStepIndex != 302 {
			t.Fatalf("expected LastStepIndex=302, got %+v", r1.NextCursor)
		}
	})

	t.Run("fresh anchor stops before trailing RUNNING step", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "transcript.jsonl")
		ref := provider.TranscriptRef{TranscriptPath: file}

		s1 := `{"step_index":50,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>hi</USER_REQUEST>"}` + "\n"
		s2Run := `{"step_index":51,"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","content":""}` + "\n"
		_ = os.WriteFile(file, []byte(s1+s2Run), 0o600)

		r0, _ := p.PollTranscript(ctx, ref, nil, nil)
		if len(r0.Entries) != 0 || *r0.NextCursor.LastStepIndex != 50 || r0.NextCursor.Offset != int64(len(s1)) {
			t.Fatalf("expected fresh anchor to stop before RUNNING step 51, got entries=%+v cur=%+v", r0.Entries, r0.NextCursor)
		}

		s2Done := `{"step_index":51,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"finished after anchor"}` + "\n"
		_ = os.WriteFile(file, []byte(s1+s2Done), 0o600)
		r1, _ := p.PollTranscript(ctx, ref, r0.NextCursor, nil)
		if len(r1.Entries) != 1 || r1.Entries[0].Text != "finished after anchor" || *r1.NextCursor.LastStepIndex != 51 {
			t.Fatalf("expected step 51 delivered once DONE after anchor, got entries=%+v cur=%+v", r1.Entries, r1.NextCursor)
		}
	})
}

func TestInspectModelStateOrchestratorPriority(t *testing.T) {
	dir := t.TempDir()
	tp := filepath.Join(dir, "transcript.jsonl")
	content := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-helium-high","content":"done"}` + "\n"
	if err := os.WriteFile(tp, []byte(content), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	raw := []rawAgyModel{
		{ID: "gemini-helium-high", Label: "Gemini Helium (High)"},
		{ID: "gemini-helium-medium", Label: "Gemini Helium (Medium)"},
		{ID: "gemini-4-neon-high", Label: "Gemini Neon (High)"},
		{ID: "gemini-pro-orchestrator-neon", Label: "Orchestrator (Neon)"},
		{ID: "gemini-pro-orchestrator", Label: "Orchestrator (Carbon)"},
	}
	makeProvider := func() *Provider {
		p := New()
		p.catalogRaw = raw
		p.catalogFams = GroupAgyModels(raw)
		p.catalogAt = time.Now()
		return p
	}

	t.Run("status bar Orchestrator (Neon) overrides transcript gemini-helium-high", func(t *testing.T) {
		p := makeProvider()
		screen := "Orchestrator (Neon) │ ctx ███░░░░░ 41% (434k/1M) │ 5h ████████ 98% (4h33m) │ week ████████ 94% (6d5h)"
		snap, err := p.InspectModelState(context.Background(), "%4", screen, tp, nil)
		if err != nil {
			t.Fatalf("InspectModelState: %v", err)
		}
		if snap.CurrentModelID != "gemini-pro-orchestrator-neon" || snap.CurrentModelLabel != "Orchestrator (Neon)" {
			t.Fatalf("expected Orchestrator (Neon), got id=%q label=%q", snap.CurrentModelID, snap.CurrentModelLabel)
		}
		if snap.CurrentEffort != "" || snap.SupportsEffortSwitch || len(snap.AvailableEfforts) != 0 {
			t.Fatalf("expected no effort switch for Orchestrator (Neon), got effort=%q supports=%v avail=%v", snap.CurrentEffort, snap.SupportsEffortSwitch, snap.AvailableEfforts)
		}
	})

	t.Run("status bar Orchestrator (Carbon) overrides transcript gemini-helium-high", func(t *testing.T) {
		p := makeProvider()
		screen := "Orchestrator (Carbon) │ ctx ██░░░░░░ 25% │ 5h ████████ 95%"
		snap, err := p.InspectModelState(context.Background(), "%5", screen, tp, nil)
		if err != nil {
			t.Fatalf("InspectModelState: %v", err)
		}
		if snap.CurrentModelID != "gemini-pro-orchestrator" || snap.CurrentModelLabel != "Orchestrator (Carbon)" {
			t.Fatalf("expected Orchestrator (Carbon), got id=%q label=%q", snap.CurrentModelID, snap.CurrentModelLabel)
		}
		if snap.CurrentEffort != "" || snap.SupportsEffortSwitch || len(snap.AvailableEfforts) != 0 {
			t.Fatalf("expected no effort switch for Orchestrator (Carbon), got effort=%q supports=%v avail=%v", snap.CurrentEffort, snap.SupportsEffortSwitch, snap.AvailableEfforts)
		}
	})

	t.Run("non-Orchestrator status bar still parses model and effort", func(t *testing.T) {
		p := makeProvider()
		screen := "Gemini Helium (Medium) │ ctx ██░░░░░░ 21% (224k/1M) │ 5h ████████ 96%"
		snap, err := p.InspectModelState(context.Background(), "%8", screen, tp, nil)
		if err != nil {
			t.Fatalf("InspectModelState: %v", err)
		}
		if snap.CurrentModelID != "gemini-helium-medium" || snap.CurrentModelLabel != "Gemini Helium (Medium)" {
			t.Fatalf("expected Gemini Helium (Medium), got id=%q label=%q", snap.CurrentModelID, snap.CurrentModelLabel)
		}
		if snap.CurrentEffort != "medium" || !snap.SupportsEffortSwitch {
			t.Fatalf("expected effort=medium and SupportsEffortSwitch=true, got effort=%q supports=%v", snap.CurrentEffort, snap.SupportsEffortSwitch)
		}
	})

	t.Run("fallback to transcript model when status bar has no model", func(t *testing.T) {
		p := makeProvider()
		screen := "plain output without status bar"
		snap, err := p.InspectModelState(context.Background(), "%9", screen, tp, nil)
		if err != nil {
			t.Fatalf("InspectModelState: %v", err)
		}
		if snap.CurrentModelID != "gemini-helium-high" || snap.CurrentModelLabel != "Gemini Helium (High)" || snap.CurrentEffort != "high" {
			t.Fatalf("expected fallback to gemini-helium-high, got id=%q label=%q effort=%q", snap.CurrentModelID, snap.CurrentModelLabel, snap.CurrentEffort)
		}
	})
}
