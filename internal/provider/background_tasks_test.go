package provider_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/agy"
	"github.com/fingergohappy/siligod/internal/provider/claude"
	"github.com/fingergohappy/siligod/internal/usage"
)

func applyEntries(t *testing.T, tracker *provider.BackgroundTaskTracker, entries []provider.ChatEntry, now time.Time) {
	t.Helper()
	for _, e := range entries {
		for _, ev := range e.BackgroundEvents {
			tracker.Apply(ev, now)
		}
	}
}

func TestAgyBackgroundShellAndSubagentLifecycle(t *testing.T) {
	tracker := provider.NewBackgroundTaskTracker()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	// Tick 1: PLANNER_RESPONSE calls run_command + invoke_subagent (with compact JSON-quoted args).
	line1 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-18T12:00:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"pnpm dev\"","toolSummary":"\"Start dev server\""}},{"name":"invoke_subagent","args":{"Role":"\"Codebase Researcher\"","TypeName":"\"research\""}}]}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{line1}, ""), t0)
	// Neither should show yet before GENERIC confirms background launch / subagent creation.
	if got := tracker.Items(); len(got) != 0 {
		t.Fatalf("expected 0 items before GENERIC confirmation, got %+v", got)
	}

	// Tick 2: GENERIC confirms background shell start.
	line2 := `{"step_index":2,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-12-18T12:00:02Z","content":"Created At: 2026-12-18T12:00:02Z\nTool is running as a background task with task id: conv-1/task-1\nTask Description: pnpm dev\nTask logs are available at: file:///tmp/brain/conv-1/tasks/task-1.log"}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{line2}, ""), t0.Add(2*time.Second))

	// Tick 3: GENERIC confirms subagent creation.
	line3 := `{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-18T12:00:03Z","content":"Created the following subagent:\n{\"conversationId\":\"20289b8e-e73f-44b3-9609-79b84ae23357\",\"logAbsoluteUri\":\"file:///tmp/brain/20289b8e-e73f-44b3-9609-79b84ae23357/.system_generated/logs/transcript.jsonl\"}"}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{line3}, ""), t0.Add(3*time.Second))

	items := tracker.Items()
	if len(items) != 2 {
		t.Fatalf("expected 2 running items, got %+v", items)
	}
	// Newest running first: subagent (12:00:03Z), then shell (12:00:02Z).
	if items[0].Kind != protocol.BackgroundTaskSubagent || items[0].Title != "Codebase Researcher" || items[0].Subtitle != "research" || items[0].Status != protocol.BackgroundTaskRunning {
		t.Fatalf("unexpected subagent item: %+v", items[0])
	}
	if items[0].LogPath != "/tmp/brain/20289b8e-e73f-44b3-9609-79b84ae23357/.system_generated/logs/transcript.jsonl" {
		t.Fatalf("unexpected subagent logPath: %q", items[0].LogPath)
	}
	if items[1].Kind != protocol.BackgroundTaskShell || items[1].Title != "Start dev server" || items[1].Subtitle != "pnpm dev" || items[1].LogPath != "/tmp/brain/conv-1/tasks/task-1.log" {
		t.Fatalf("unexpected shell item: %+v", items[1])
	}

	// Tick 4: Unknown peer sender UUID in SYSTEM_MESSAGE must NOT create a phantom subagent.
	lineUnknown := `{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-18T12:00:05Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-18T12:00:05Z sender=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee priority=HIGH content=Hello peer\n</SYSTEM_MESSAGE>"}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{lineUnknown}, ""), t0.Add(5*time.Second))
	if got := tracker.Items(); len(got) != 2 {
		t.Fatalf("unknown sender should not add phantom item, got %+v", got)
	}

	// Tick 5: SYSTEM_MESSAGE finishes background shell (exit 0) and subagent reports done.
	line5 := `{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-18T12:00:13Z","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-18T12:00:13Z sender=conv-1/task-1 priority=HIGH content=Task id \"conv-1/task-1\" finished with result:\nDuration: 11s\nCommand exited with code 0.\nLog: file:///tmp/brain/conv-1/tasks/task-1.log\n[Message] timestamp=2026-12-18T12:00:13Z sender=20289b8e-e73f-44b3-9609-79b84ae23357 priority=HIGH content=Found 3 relevant files\n</SYSTEM_MESSAGE>"}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{line5}, ""), t0.Add(13*time.Second))

	items = tracker.Items()
	if len(items) != 2 {
		t.Fatalf("expected 2 finished items, got %+v", items)
	}
	byID := map[string]protocol.BackgroundTaskItem{}
	for _, it := range items {
		byID[it.ID] = it
	}
	sh := byID["conv-1/task-1"]
	if sh.Status != protocol.BackgroundTaskDone || sh.Detail != "exit 0 · 11s" || sh.FinishedAt != "2026-12-18T12:00:13Z" {
		t.Fatalf("unexpected finished shell: %+v", sh)
	}
	sub := byID["20289b8e-e73f-44b3-9609-79b84ae23357"]
	if sub.Status != protocol.BackgroundTaskDone || sub.Detail != "Found 3 relevant files" {
		t.Fatalf("unexpected finished subagent: %+v", sub)
	}

	// Tick 6: Failed shell (exit 1) via USER_INPUT <SYSTEM_MESSAGE> and FetchBackgroundTasks file hydration.
	dir := t.TempDir()
	tf := filepath.Join(dir, "transcript.jsonl")
	failStart := `{"step_index":6,"source":"MODEL","type":"GENERIC","status":"RUNNING","created_at":"2026-12-18T12:01:00Z","content":"Tool is running as a background task with task id: conv-1/task-2\nTask Description: go test ./...\nTask logs are available at: file:///tmp/task-2.log"}`
	failEnd := `{"step_index":7,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-18T12:01:04Z","content":"<SYSTEM_MESSAGE>\nTask id \"conv-1/task-2\" finished with result:\nDuration: 4s\nCommand exited with code 1.\n</SYSTEM_MESSAGE>"}`
	content := line1 + "\n" + line2 + "\n" + line3 + "\n" + line5 + "\n" + failStart + "\n" + failEnd + "\n"
	if err := os.WriteFile(tf, []byte(content), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}
	hydrated, err := agy.New().FetchBackgroundTasks(context.Background(), provider.TranscriptRef{TranscriptPath: tf}, nil)
	if err != nil {
		t.Fatalf("FetchBackgroundTasks: %v", err)
	}
	if len(hydrated) != 3 {
		t.Fatalf("expected 3 hydrated items, got %+v", hydrated)
	}
	if hydrated[0].ID != "conv-1/task-2" || hydrated[0].Status != protocol.BackgroundTaskError || hydrated[0].Detail != "exit 1 · 4s" {
		t.Fatalf("expected newest finished item to be failed task-2, got %+v", hydrated[0])
	}
}

func TestAgyManageSubagentsKillAndListSnapshot(t *testing.T) {
	tracker := provider.NewBackgroundTaskTracker()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	lines := []string{
		`{"step_index":1,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-18T12:00:01Z","content":"You have 2 active subagent(s):\n[{\"role\":\"Auditor\",\"type\":\"research\",\"conversationId\":\"11111111-1111-1111-1111-111111111111\",\"transcript\":\"file:///tmp/sub1.jsonl\",\"state\":\"running\"},{\"role\":\"Builder\",\"type\":\"self\",\"conversationId\":\"22222222-2222-2222-2222-222222222222\",\"transcript\":\"file:///tmp/sub2.jsonl\",\"state\":\"running\"}]"}`,
	}
	applyEntries(t, tracker, agy.ParseAgyLines(lines, ""), t0)
	if got := tracker.Items(); len(got) != 2 || got[0].Status != protocol.BackgroundTaskRunning || got[1].Status != protocol.BackgroundTaskRunning {
		t.Fatalf("expected 2 running subagents from list snapshot, got %+v", got)
	}

	killOne := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-18T12:00:10Z","tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill\"","ConversationIds":["\"11111111-1111-1111-1111-111111111111\""]}}]}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{killOne}, ""), t0.Add(10*time.Second))

	items := tracker.Items()
	if items[0].ID != "22222222-2222-2222-2222-222222222222" || items[0].Status != protocol.BackgroundTaskRunning {
		t.Fatalf("expected sub2 still running first, got %+v", items)
	}
	if items[1].ID != "11111111-1111-1111-1111-111111111111" || items[1].Status != protocol.BackgroundTaskDone {
		t.Fatalf("expected sub1 killed/done, got %+v", items)
	}

	killAll := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-18T12:00:20Z","tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill_all\""}}]}`
	applyEntries(t, tracker, agy.ParseAgyLines([]string{killAll}, ""), t0.Add(20*time.Second))
	for _, it := range tracker.Items() {
		if it.Status != protocol.BackgroundTaskDone {
			t.Fatalf("expected all subagents done after kill_all, got %+v", it)
		}
	}
}

func TestClaudeBackgroundBashAsyncAndSyncAgentLifecycle(t *testing.T) {
	tracker := provider.NewBackgroundTaskTracker()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	// 1. Background Bash tool_use -> tool_result -> <task-notification>
	bashUse := `{"type":"assistant","timestamp":"2026-12-18T12:00:01Z","message":{"id":"m1","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_bash1","name":"Bash","input":{"command":"go test ./...","description":"Run full Go tests","run_in_background":true}}]}}`
	bashRes := `{"type":"user","timestamp":"2026-12-18T12:00:02Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_bash1","content":"Command running in background with ID: biwdqc43y. Output is being written to: /tmp/claude-1000/tasks/biwdqc43y.output. To read output later use Read."}]}}`
	applyEntries(t, tracker, claude.ParseClaudeLines([]string{bashUse}), t0)
	applyEntries(t, tracker, claude.ParseClaudeLines([]string{bashRes}), t0.Add(2*time.Second))

	items := tracker.Items()
	if len(items) != 1 {
		t.Fatalf("expected 1 running bash item, got %+v", items)
	}
	if items[0].ID != "biwdqc43y" || items[0].Kind != protocol.BackgroundTaskShell || items[0].Title != "Run full Go tests" || items[0].Subtitle != "go test ./..." || items[0].LogPath != "/tmp/claude-1000/tasks/biwdqc43y.output" {
		t.Fatalf("unexpected promoted bash item: %+v", items[0])
	}

	// 2. Async Agent tool_use -> async tool_result -> <task-notification>
	asyncUse := `{"type":"assistant","timestamp":"2026-12-18T12:00:03Z","message":{"id":"m2","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_agt1","name":"Agent","input":{"description":"Explore auth module","subagent_type":"Explore","run_in_background":true}}]}}`
	asyncRes := `{"type":"user","timestamp":"2026-12-18T12:00:04Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_agt1","content":"Async agent launched successfully.\nagentId: aa131c43a4fbd26e1\noutput_file: /tmp/claude-1000/tasks/aa131c43a4fbd26e1.output"}]}}`
	applyEntries(t, tracker, claude.ParseClaudeLines([]string{asyncUse, asyncRes}), t0.Add(4*time.Second))

	// 3. Sync Agent tool_use -> non-async tool_result (must immediately close, never linger as running!)
	syncUse := `{"type":"assistant","timestamp":"2026-12-18T12:00:05Z","message":{"id":"m3","stop_reason":"tool_use","content":[{"type":"tool_use","id":"toolu_sync1","name":"Task","input":{"description":"Quick grep check","subagent_type":"general-purpose"}}]}}`
	syncRes := `{"type":"user","timestamp":"2026-12-18T12:00:06Z","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_sync1","content":"All 4 call sites verified."}]}}`
	applyEntries(t, tracker, claude.ParseClaudeLines([]string{syncUse}), t0.Add(5*time.Second))
	if got := tracker.Items(); len(got) != 3 || got[0].ID != "toolu_sync1" || got[0].Status != protocol.BackgroundTaskRunning {
		t.Fatalf("expected sync agent running while in-flight, got %+v", got)
	}
	applyEntries(t, tracker, claude.ParseClaudeLines([]string{syncRes}), t0.Add(6*time.Second))

	items = tracker.Items()
	if len(items) != 3 {
		t.Fatalf("expected 3 items (2 running + 1 sync done), got %+v", items)
	}
	if items[2].ID != "toolu_sync1" || items[2].Status != protocol.BackgroundTaskDone {
		t.Fatalf("expected sync agent finished immediately, got %+v", items[2])
	}

	// 4. <task-notification> finishes async agent (completed) and bash (failed).
	notif := `{"type":"user","timestamp":"2026-12-18T12:00:20Z","message":{"content":"<task-notification>\n<task-id>aa131c43a4fbd26e1</task-id>\n<tool-use-id>toolu_agt1</tool-use-id>\n<output-file>/tmp/claude-1000/tasks/aa131c43a4fbd26e1.output</output-file>\n<status>completed</status>\n<summary>Agent \"Explore auth module\" finished</summary>\n</task-notification>\n<task-notification>\n<task-id>biwdqc43y</task-id>\n<tool-use-id>toolu_bash1</tool-use-id>\n<output-file>/tmp/claude-1000/tasks/biwdqc43y.output</output-file>\n<status>failed</status>\n<summary>Background command exited with code 1</summary>\n</task-notification>"}}`
	applyEntries(t, tracker, claude.ParseClaudeLines([]string{notif}), t0.Add(20*time.Second))

	byID := map[string]protocol.BackgroundTaskItem{}
	for _, it := range tracker.Items() {
		byID[it.ID] = it
	}
	if byID["aa131c43a4fbd26e1"].Status != protocol.BackgroundTaskDone || byID["aa131c43a4fbd26e1"].Kind != protocol.BackgroundTaskSubagent {
		t.Fatalf("expected async agent done, got %+v", byID["aa131c43a4fbd26e1"])
	}
	if byID["biwdqc43y"].Status != protocol.BackgroundTaskError || byID["biwdqc43y"].Kind != protocol.BackgroundTaskShell {
		t.Fatalf("expected bash failed/error, got %+v", byID["biwdqc43y"])
	}

	// 5. Verify Claude FetchBackgroundTasks end-to-end on file.
	dir := t.TempDir()
	tf := filepath.Join(dir, "claude.jsonl")
	raw := bashUse + "\n" + bashRes + "\n" + asyncUse + "\n" + asyncRes + "\n" + notif + "\n"
	if err := os.WriteFile(tf, []byte(raw), 0o644); err != nil {
		t.Fatalf("write claude file: %v", err)
	}
	hydrated, err := claude.New().FetchBackgroundTasks(context.Background(), provider.TranscriptRef{TranscriptPath: tf}, nil)
	if err != nil {
		t.Fatalf("FetchBackgroundTasks: %v", err)
	}
	if len(hydrated) != 2 {
		t.Fatalf("expected 2 hydrated claude items, got %+v", hydrated)
	}
}

func TestBackgroundTaskTrackerRetentionAndTUICalibration(t *testing.T) {
	tracker := provider.NewBackgroundTaskTracker()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	// Add 10 finished items + 2 running items -> must keep ALL 2 running + 8 newest finished.
	for i := 1; i <= 10; i++ {
		ts := t0.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		tracker.Apply(provider.BackgroundTaskEvent{
			Action: provider.BgActionFinish,
			ID:     fmt.Sprintf("fin-%02d", i),
			Kind:   protocol.BackgroundTaskShell,
			Title:  fmt.Sprintf("Done %02d", i),
			Status: protocol.BackgroundTaskDone,
			TS:     ts,
		}, t0.Add(time.Duration(i)*time.Second))
	}
	for i := 1; i <= 2; i++ {
		ts := t0.Add(time.Duration(20+i) * time.Second).Format(time.RFC3339)
		tracker.Apply(provider.BackgroundTaskEvent{
			Action: provider.BgActionStart,
			ID:     fmt.Sprintf("run-%02d", i),
			Kind:   protocol.BackgroundTaskShell,
			Title:  fmt.Sprintf("Run %02d", i),
			Status: protocol.BackgroundTaskRunning,
			TS:     ts,
		}, t0.Add(time.Duration(20+i)*time.Second))
	}

	items := tracker.Items()
	if len(items) != 10 {
		t.Fatalf("expected 2 running + 8 finished = 10 items, got %d", len(items))
	}
	if items[0].ID != "run-02" || items[1].ID != "run-01" {
		t.Fatalf("expected running newest-first, got %s, %s", items[0].ID, items[1].ID)
	}
	if items[2].ID != "fin-10" || items[9].ID != "fin-03" {
		t.Fatalf("expected finished newest-first fin-10..fin-03, got %s..%s", items[2].ID, items[9].ID)
	}

	// Anti-zombie calibration:
	// 1) Within 15s grace window -> must NOT close running tasks.
	zeroSnap := usage.ScreenBackgroundSnapshot{HasScreen: true, HasPromptChrome: true}
	if changed := tracker.ReconcileScreen(zeroSnap, t0.Add(30*time.Second)); changed {
		t.Fatalf("should not close running items inside grace window")
	}
	// 2) Past grace window, 1st zero frame -> streak=1, still running.
	if changed := tracker.ReconcileScreen(zeroSnap, t0.Add(60*time.Second)); changed {
		t.Fatalf("should require 2 consecutive zero frames before closing zombies")
	}
	// 3) Past grace window, 2nd zero frame -> zombies closed to done!
	if changed := tracker.ReconcileScreen(zeroSnap, t0.Add(65*time.Second)); !changed {
		t.Fatalf("expected zombie running items to close on 2nd zero frame")
	}
	for _, it := range tracker.Items() {
		if it.Status == protocol.BackgroundTaskRunning {
			t.Fatalf("expected 0 running items after anti-zombie reconciliation, still running: %+v", it)
		}
	}

	// Anti-omission backfill: TUI shows 1 explicit shell line + 1 subagent.
	tuiSnap := usage.ScreenBackgroundSnapshot{
		HasScreen:       true,
		HasPromptChrome: true,
		ShellCount:      1,
		SubagentCount:   1,
		ShellLines:      []usage.ScreenBackgroundShell{{Clock: "02:41:19", Command: "pnpm dev"}},
	}
	if changed := tracker.ReconcileScreen(tuiSnap, t0.Add(70*time.Second)); !changed {
		t.Fatalf("expected backfill change")
	}
	// Repeating identical TUI snapshot MUST NOT churn StartedAt or report changed=true!
	if changed := tracker.ReconcileScreen(tuiSnap, t0.Add(75*time.Second)); changed {
		t.Fatalf("identical TUI snapshot must not report changed=true")
	}

	items = tracker.Items()
	var sawShell, sawSub bool
	for _, it := range items {
		if it.ID == "tui-shell-1" && it.Title == "pnpm dev" && it.Status == protocol.BackgroundTaskRunning {
			sawShell = true
		}
		if it.ID == "tui-subagent-1" && it.Title == "子代理运行中" && it.Status == protocol.BackgroundTaskRunning {
			sawSub = true
		}
	}
	if !sawShell || !sawSub {
		t.Fatalf("expected backfilled tui-shell-1 and tui-subagent-1, got %+v", items)
	}

	// When screen returns to 0, synthetic placeholders vanish immediately on 1st poll.
	if changed := tracker.ReconcileScreen(zeroSnap, t0.Add(80*time.Second)); !changed {
		t.Fatalf("expected placeholders to clear immediately when TUI returns to 0")
	}
	for _, it := range tracker.Items() {
		if it.Status == protocol.BackgroundTaskRunning {
			t.Fatalf("expected no running placeholders remaining, got %+v", it)
		}
	}
}
