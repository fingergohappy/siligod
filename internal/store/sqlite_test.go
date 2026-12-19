package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fingergohappy/siligod/internal/protocol"
)

func TestSQLiteWALMonotonicAndResync(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "siligod.db")

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	mode, err := st.JournalMode(ctx)
	if err != nil {
		t.Fatalf("journal mode: %v", err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("expected WAL journal mode, got %q", mode)
	}

	// Empty table check.
	evs, latest, minRet, hasMore, resync, err := st.EventsSince(ctx, 0, 10)
	if err != nil || len(evs) != 0 || latest != 0 || minRet != 0 || hasMore || resync {
		t.Fatalf("unexpected empty EventsSince: len=%d latest=%d min=%d hasMore=%v resync=%v err=%v", len(evs), latest, minRet, hasMore, resync, err)
	}
	// Stale after_seq against an empty/rebuilt event log must trigger resyncRequired.
	evs, latest, minRet, hasMore, resync, err = st.EventsSince(ctx, 42, 10)
	if err != nil || !resync || len(evs) != 0 || latest != 0 || minRet != 0 || hasMore {
		t.Fatalf("expected resyncRequired=true on empty DB with after_seq=42, got resync=%v len=%d latest=%d min=%d err=%v", resync, len(evs), latest, minRet, err)
	}

	// Append 10 events and verify monotonic seq.
	for i := 1; i <= 10; i++ {
		ev, err := st.AppendEvent(ctx, protocol.EventSessionUpsert, "sess-1", map[string]int{"i": i})
		if err != nil {
			t.Fatalf("append event %d: %v", i, err)
		}
		if ev.Seq != int64(i) {
			t.Fatalf("expected seq %d, got %d", i, ev.Seq)
		}
	}

	// Reopen DB and verify seq continues monotonically.
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	st, err = Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer st.Close()

	ev11, err := st.AppendEvent(ctx, protocol.EventSessionUpsert, "sess-1", map[string]int{"i": 11})
	if err != nil {
		t.Fatalf("append event 11: %v", err)
	}
	if ev11.Seq != 11 {
		t.Fatalf("expected seq 11 after reopen, got %d", ev11.Seq)
	}

	// Pagination check.
	evs, latest, minRet, hasMore, resync, err = st.EventsSince(ctx, 3, 4)
	if err != nil {
		t.Fatalf("EventsSince paginated: %v", err)
	}
	if len(evs) != 4 || evs[0].Seq != 4 || evs[3].Seq != 7 || !hasMore || resync || latest != 11 || minRet != 1 {
		t.Fatalf("unexpected paginated result: len=%d hasMore=%v resync=%v latest=%d min=%d", len(evs), hasMore, resync, latest, minRet)
	}

	// Prune to keep last 5 events -> retained seqs are 7..11 (minRetainedSeq == 7).
	deleted, err := st.PruneEvents(ctx, 5)
	if err != nil {
		t.Fatalf("prune events: %v", err)
	}
	if deleted != 6 {
		t.Fatalf("expected 6 pruned events, got %d", deleted)
	}

	// after_seq = 5 (minRetainedSeq - 2) -> gap exists -> resyncRequired = true.
	evs, latest, minRet, _, resync, err = st.EventsSince(ctx, 5, 10)
	if err != nil {
		t.Fatalf("EventsSince gap: %v", err)
	}
	if !resync || len(evs) != 0 || minRet != 7 || latest != 11 {
		t.Fatalf("expected resyncRequired=true for after_seq=5, got resync=%v len=%d min=%d latest=%d", resync, len(evs), minRet, latest)
	}

	// after_seq = 6 (minRetainedSeq - 1) -> next event is 7, which IS retained -> resyncRequired = false.
	evs, _, minRet, hasMore, resync, err = st.EventsSince(ctx, 6, 10)
	if err != nil {
		t.Fatalf("EventsSince exact boundary: %v", err)
	}
	if resync || hasMore || len(evs) != 5 || evs[0].Seq != 7 || minRet != 7 {
		t.Fatalf("expected 5 events starting at 7 without resync, got resync=%v len=%d", resync, len(evs))
	}

	// after_seq > latestSeq (e.g. Hub DB reset/recreated with lower seq) -> resyncRequired = true.
	evs, latest, minRet, _, resync, err = st.EventsSince(ctx, 999, 10)
	if err != nil {
		t.Fatalf("EventsSince ahead after_seq: %v", err)
	}
	if !resync || len(evs) != 0 || latest != 11 || minRet != 7 {
		t.Fatalf("expected resyncRequired=true for after_seq=999 > latest=11, got resync=%v len=%d latest=%d min=%d", resync, len(evs), latest, minRet)
	}
}

func TestStoreCRUDAndConcurrentEvents(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "crud.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	// Session CRUD.
	sess := protocol.AgentSession{
		ID:         "sess-agy",
		Title:      "siligod · M1",
		ShortTitle: "siligod",
		Provider:   protocol.ProviderAgy,
		MachineID:  "fedora",
		Status:     protocol.StatusRunning,
		UpdatedAt:  "2026-12-17T05:10:00Z",
		Queue:      []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, sess); err != nil {
		t.Fatalf("upsert session: %v", err)
	}
	got, err := st.GetSession(ctx, "sess-agy")
	if err != nil || got.Title != "siligod · M1" {
		t.Fatalf("get session: got=%+v err=%v", got, err)
	}
	list, err := st.ListSessions(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list sessions: len=%d err=%v", len(list), err)
	}

	// Timeline pagination.
	for i := 1; i <= 5; i++ {
		item := protocol.TimelineItem{
			ID:   "tl-" + string(rune('0'+i)),
			Type: protocol.TimelineUser,
			Text: "msg",
		}
		if err := st.AppendTimelineItem(ctx, "sess-agy", item); err != nil {
			t.Fatalf("append timeline %d: %v", i, err)
		}
	}
	page1, hasMore, err := st.ListTimelineItems(ctx, "sess-agy", "", 3)
	if err != nil || len(page1) != 3 || !hasMore || page1[0].ID != "tl-3" || page1[2].ID != "tl-5" {
		t.Fatalf("unexpected page1: len=%d hasMore=%v err=%v items=%+v", len(page1), hasMore, err, page1)
	}
	page2, hasMore, err := st.ListTimelineItems(ctx, "sess-agy", page1[0].ID, 3)
	if err != nil || len(page2) != 2 || hasMore || page2[0].ID != "tl-1" || page2[1].ID != "tl-2" {
		t.Fatalf("unexpected page2: len=%d hasMore=%v err=%v items=%+v", len(page2), hasMore, err, page2)
	}

	// Approvals, Questions, Devices.
	if err := st.UpsertApproval(ctx, protocol.PendingApproval{
		PermID:    "perm-1",
		SessionID: "sess-agy",
		Command:   "git push",
		Status:    protocol.ApprovalPending,
	}); err != nil {
		t.Fatalf("upsert approval: %v", err)
	}
	aps, err := st.ListPendingApprovals(ctx)
	if err != nil || len(aps) != 1 {
		t.Fatalf("list approvals: len=%d err=%v", len(aps), err)
	}

	if err := st.UpsertQuestion(ctx, protocol.PendingQuestion{
		AskID:     "ask-1",
		SessionID: "sess-agy",
		Title:     "choose",
		Status:    protocol.QuestionPending,
	}); err != nil {
		t.Fatalf("upsert question: %v", err)
	}
	qs, err := st.ListPendingQuestions(ctx)
	if err != nil || len(qs) != 1 {
		t.Fatalf("list questions: len=%d err=%v", len(qs), err)
	}

	if _, err := st.UpsertDevice(ctx, protocol.APNsDeviceRegistration{
		DeviceID:  "iphone-1",
		APNsToken: "tok-abc",
	}); err != nil {
		t.Fatalf("upsert device: %v", err)
	}
	devs, err := st.ListDevices(ctx)
	if err != nil || len(devs) != 1 || devs[0].APNsToken != "tok-abc" {
		t.Fatalf("list devices: %+v err=%v", devs, err)
	}

	// Concurrent AppendEvent under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for k := 0; k < 5; k++ {
				if _, err := st.AppendEvent(ctx, protocol.EventToolStep, "sess-agy", map[string]int{"g": id, "k": k}); err != nil {
					t.Errorf("concurrent append: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()

	_, latest, err := st.SeqBounds(ctx)
	if err != nil || latest != 40 {
		t.Fatalf("expected latestSeq 40 after concurrent appends, got %d err=%v", latest, err)
	}

	if err := st.DeleteSession(ctx, "sess-agy"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, err := st.GetSession(ctx, "sess-agy"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestPrependTimelineItemsAndPagination(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "prepend.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	sid := "sess-hist"
	for i := 1; i <= 3; i++ {
		if err := st.AppendTimelineItem(ctx, sid, protocol.TimelineItem{
			ID:     fmt.Sprintf("live-%d", i),
			Type:   protocol.TimelineUser,
			Text:   fmt.Sprintf("live msg %d", i),
			Origin: "iphone",
		}); err != nil {
			t.Fatalf("append live %d: %v", i, err)
		}
	}

	hist := make([]protocol.TimelineItem, 0, 70)
	for i := 1; i <= 70; i++ {
		hist = append(hist, protocol.TimelineItem{
			ID:     fmt.Sprintf("hist-%d", i),
			Type:   protocol.TimelineUser,
			Text:   fmt.Sprintf("hist msg %d", i),
			Origin: "terminal",
		})
	}
	if err := st.PrependTimelineItems(ctx, sid, hist); err != nil {
		t.Fatalf("prepend hist: %v", err)
	}
	// Idempotent second call must not duplicate items.
	if err := st.PrependTimelineItems(ctx, sid, hist); err != nil {
		t.Fatalf("prepend hist idempotent: %v", err)
	}

	page1, hasMore1, err := st.ListTimelineItems(ctx, sid, "", 50)
	if err != nil || len(page1) != 50 || !hasMore1 {
		t.Fatalf("page1: len=%d hasMore=%v err=%v", len(page1), hasMore1, err)
	}
	if page1[0].ID != "hist-24" || page1[49].ID != "live-3" {
		t.Fatalf("unexpected page1 bounds: first=%s last=%s", page1[0].ID, page1[49].ID)
	}

	page2, hasMore2, err := st.ListTimelineItems(ctx, sid, page1[0].ID, 50)
	if err != nil || len(page2) != 23 || hasMore2 {
		t.Fatalf("page2: len=%d hasMore=%v err=%v", len(page2), hasMore2, err)
	}
	if page2[0].ID != "hist-1" || page2[22].ID != "hist-23" {
		t.Fatalf("unexpected page2 bounds: first=%s last=%s", page2[0].ID, page2[22].ID)
	}
}

func TestGetDeviceAndClearDeviceToken(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "devices.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()

	if _, ok, err := st.GetDevice(ctx, "missing"); err != nil || ok {
		t.Fatalf("expected missing device ok=false err=nil, got ok=%v err=%v", ok, err)
	}

	if _, err := st.UpsertDevice(ctx, protocol.APNsDeviceRegistration{
		DeviceID:          "ios-1",
		APNsToken:         "apns-v1",
		LiveActivityToken: "la-v1",
		SessionID:         "sess-1",
		Environment:       "sandbox",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Mismatched expected token must not wipe a rotated token.
	cleared, err := st.ClearDeviceToken(ctx, "ios-1", "apns", "apns-stale-old")
	if err != nil || cleared {
		t.Fatalf("expected no-op on mismatched token, cleared=%v err=%v", cleared, err)
	}

	// Matching APNs token clears only APNsToken, preserving LiveActivityToken.
	cleared, err = st.ClearDeviceToken(ctx, "ios-1", "apns", "apns-v1")
	if err != nil || !cleared {
		t.Fatalf("expected cleared=true for matching apns token, cleared=%v err=%v", cleared, err)
	}
	dev, ok, err := st.GetDevice(ctx, "ios-1")
	if err != nil || !ok {
		t.Fatalf("get device: ok=%v err=%v", ok, err)
	}
	if dev.APNsToken != "" || dev.LiveActivityToken != "la-v1" || dev.Environment != "sandbox" {
		t.Fatalf("unexpected device after apns clear: %+v", dev)
	}

	// Matching LiveActivity token clears LiveActivityToken.
	cleared, err = st.ClearDeviceToken(ctx, "ios-1", "liveactivity", "la-v1")
	if err != nil || !cleared {
		t.Fatalf("expected cleared=true for matching liveactivity token, cleared=%v err=%v", cleared, err)
	}
	dev, _, _ = st.GetDevice(ctx, "ios-1")
	if dev.LiveActivityToken != "" {
		t.Fatalf("expected empty LiveActivityToken, got %+v", dev)
	}
}
