package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/config"
	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/builtins"
	"github.com/fingergohappy/siligod/internal/provider/pi"
	"github.com/fingergohappy/siligod/internal/push"
	"github.com/fingergohappy/siligod/internal/store"
	"github.com/fingergohappy/siligod/internal/watcher"
)

type spyMux struct {
	mu           sync.Mutex
	panes        []mux.PaneInfo
	sentText     []string
	sentOpts     []mux.SendTextOptions
	sentKeys     []string
	sentRaw       [][]byte
	resizedTo     [][2]int
	restoredPanes []string
	killedPanes   []string
	killedSess    []string
	captureFn     func(paneID string, lines int, keepANSI bool) (string, error)
	streamStarts  atomic.Int32
	streamStops   atomic.Int32
}

func (s *spyMux) ListPanes(_ context.Context) ([]mux.PaneInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mux.PaneInfo(nil), s.panes...), nil
}

func (s *spyMux) CreatePane(_ context.Context, opts mux.CreatePaneOpts) (mux.PaneInfo, error) {
	p := mux.PaneInfo{ID: "%77", Session: opts.Session, WindowName: opts.WindowName, Cwd: opts.Cwd, ForegroundCmd: opts.Command}
	s.mu.Lock()
	s.panes = append(s.panes, p)
	s.mu.Unlock()
	return p, nil
}

func (s *spyMux) KillPane(_ context.Context, paneID string) error {
	s.mu.Lock()
	s.killedPanes = append(s.killedPanes, paneID)
	s.mu.Unlock()
	return nil
}

func (s *spyMux) SendText(_ context.Context, paneID, text string, _ time.Duration) error {
	s.mu.Lock()
	s.sentText = append(s.sentText, paneID+":"+text)
	s.mu.Unlock()
	return nil
}

func (s *spyMux) SendTextWithOpts(_ context.Context, paneID, text string, opts mux.SendTextOptions) error {
	s.mu.Lock()
	s.sentText = append(s.sentText, paneID+":"+text)
	s.sentOpts = append(s.sentOpts, opts)
	s.mu.Unlock()
	return nil
}

func (s *spyMux) SendKey(_ context.Context, paneID string, keys ...string) error {
	s.mu.Lock()
	for _, k := range keys {
		s.sentKeys = append(s.sentKeys, paneID+":"+k)
	}
	s.mu.Unlock()
	return nil
}

func (s *spyMux) SendRawInput(_ context.Context, _ string, data []byte) error {
	s.mu.Lock()
	cp := append([]byte(nil), data...)
	s.sentRaw = append(s.sentRaw, cp)
	s.mu.Unlock()
	return nil
}

func (s *spyMux) CaptureTerminalSnapshot(_ context.Context, paneID string) (mux.TerminalFrame, error) {
	return mux.TerminalFrame{
		PaneID:   paneID,
		Data:     []byte("\x1b[0m\x1b[2J\x1b[Hsnapshot-line\r\n\x1b[0m\x1b[2;1H"),
		Cols:     120,
		Rows:     40,
		Snapshot: true,
		TS:       time.Now().UTC(),
	}, nil
}

func (s *spyMux) CapturePane(_ context.Context, paneID string, lines int, keepANSI bool) (string, error) {
	s.mu.Lock()
	fn := s.captureFn
	s.mu.Unlock()
	if fn != nil {
		return fn(paneID, lines, keepANSI)
	}
	return "", nil
}

func (s *spyMux) ResizePane(_ context.Context, _ string, cols, rows int) error {
	s.mu.Lock()
	s.resizedTo = append(s.resizedTo, [2]int{cols, rows})
	s.mu.Unlock()
	return nil
}

func (s *spyMux) RestorePaneSize(_ context.Context, paneID string) error {
	s.mu.Lock()
	s.restoredPanes = append(s.restoredPanes, paneID)
	s.mu.Unlock()
	return nil
}

func (s *spyMux) StreamOutput(ctx context.Context, paneID string) (<-chan mux.TerminalFrame, error) {
	s.streamStarts.Add(1)
	ch := make(chan mux.TerminalFrame, 8)
	go func() {
		defer func() {
			s.streamStops.Add(1)
			close(ch)
		}()
		ch <- mux.TerminalFrame{PaneID: paneID, Data: []byte("live-stream-frame\n"), SeqNo: 1, TS: time.Now().UTC()}
		<-ctx.Done()
	}()
	return ch, nil
}

func (s *spyMux) CreateSession(ctx context.Context, name, windowName, cwd, command string, _ int) (mux.PaneInfo, string, error) {
	p, err := s.CreatePane(ctx, mux.CreatePaneOpts{Session: name, WindowName: windowName, Cwd: cwd, Command: command})
	return p, "created-session", err
}

func (s *spyMux) CreateWindow(ctx context.Context, session, windowName, cwd, command string, _ int) (mux.PaneInfo, string, error) {
	p, err := s.CreatePane(ctx, mux.CreatePaneOpts{Session: session, WindowName: windowName, Cwd: cwd, Command: command})
	return p, "created-window", err
}

func (s *spyMux) RunCommandInPane(_ context.Context, paneID, command string, _, _ int) (mux.PaneInfo, string, error) {
	return mux.PaneInfo{ID: paneID}, "$ " + command + "\nok", nil
}

func (s *spyMux) KillSession(_ context.Context, name string) error {
	s.mu.Lock()
	s.killedSess = append(s.killedSess, name)
	s.mu.Unlock()
	return nil
}

type spyNotifier struct {
	mu      sync.Mutex
	notifs  []push.Notification
	targets [][]string
	hitCh   chan struct{}
}

func (n *spyNotifier) Notify(_ context.Context, devices []protocol.APNsDeviceRegistration, note push.Notification) error {
	ids := make([]string, 0, len(devices))
	for _, d := range devices {
		ids = append(ids, d.DeviceID)
	}
	n.mu.Lock()
	n.notifs = append(n.notifs, note)
	n.targets = append(n.targets, ids)
	n.mu.Unlock()
	select {
	case n.hitCh <- struct{}{}:
	default:
	}
	return nil
}

func (n *spyNotifier) UpdateLiveActivity(_ context.Context, _ []protocol.APNsDeviceRegistration, _ push.LiveActivityUpdate) error {
	return nil
}

func TestMultiClientPresenceAPNsAndRefCountedTerminal(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "multi.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{{ID: "%12", Session: "work", Cwd: "/tmp", ForegroundCmd: "claude"}}}
	sn := &spyNotifier{hitCh: make(chan struct{}, 8)}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())
	h.SetNotifier(sn)

	// Register two devices: iphone (online) and ipad (offline).
	_, _ = h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{DeviceID: "iphone", APNsToken: "tok-iphone"})
	_, _ = h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{DeviceID: "ipad", APNsToken: "tok-ipad"})

	// Create a live session.
	sess, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID: "fedora",
		Provider:  protocol.ProviderClaude,
		Cwd:       "/tmp",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// iPhone connects via WS -> online. iPad stays offline.
	subPhone, _, cancelPhone := h.SubscribeEventsWithDevice("iphone")
	h.SetClientFocus(subPhone, sess.ID)

	// Trigger Claude permission hook -> should push APNs ONLY to offline iPad, skipping online iPhone!
	if err := h.IngestHook(ctx, map[string]any{
		"provider":          "claude",
		"hook_event_name":   "Notification",
		"notification_type": "permission_prompt",
		"message":           "Allow git push?",
		"paneId":            sess.PaneID,
	}); err != nil {
		t.Fatalf("IngestHook permission: %v", err)
	}

	select {
	case <-sn.hitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for APNs notification to offline iPad")
	}

	sn.mu.Lock()
	if len(sn.targets) != 1 || len(sn.targets[0]) != 1 || sn.targets[0][0] != "ipad" {
		t.Fatalf("expected APNs ONLY for offline [ipad], got %v", sn.targets)
	}
	if sn.notifs[0].Category != push.CategoryApproval {
		t.Fatalf("expected SILIGO_APPROVAL, got %q", sn.notifs[0].Category)
	}
	sn.mu.Unlock()

	// Disconnect iPhone -> now BOTH devices are offline; trigger error hook -> both receive APNs!
	cancelPhone()
	_ = h.IngestHook(ctx, map[string]any{
		"provider":        "claude",
		"hook_event_name": "StopFailure",
		"error":           "rate_limit",
		"paneId":          sess.PaneID,
	})
	select {
	case <-sn.hitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for APNs notification to both offline devices")
	}
	sn.mu.Lock()
	if len(sn.targets) != 2 || len(sn.targets[1]) != 2 {
		t.Fatalf("expected APNs for both offline devices, got %v", sn.targets)
	}
	sn.mu.Unlock()

	// Duplicate approval conflict check.
	boot, _ := h.Bootstrap(ctx)
	if len(boot.PendingApprovals) != 1 {
		t.Fatalf("expected 1 pending approval, got %d", len(boot.PendingApprovals))
	}
	permID := boot.PendingApprovals[0].PermID
	if _, err := h.ResolveApproval(ctx, sess.ID, protocol.ApproveRequest{PermID: permID, Decision: "allow"}); err != nil {
		t.Fatalf("first ResolveApproval: %v", err)
	}
	if _, err := h.ResolveApproval(ctx, sess.ID, protocol.ApproveRequest{PermID: permID, Decision: "allow"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate approval, got %v", err)
	}

	// Ref-counted shared terminal stream: 2 subscribers -> 1 StreamOutput start.
	_, ch1, cancelT1 := h.SubscribeTerminal(sess.ID)
	_, ch2, cancelT2 := h.SubscribeTerminal(sess.ID)

	select {
	case <-ch1:
	case <-time.After(time.Second):
		t.Fatal("expected terminal frame on subscriber 1")
	}
	_ = ch2
	if sm.streamStarts.Load() != 1 {
		t.Fatalf("expected exactly 1 underlying StreamOutput for 2 subscribers, got %d", sm.streamStarts.Load())
	}

	// Unsubscribing 1st subscriber must NOT stop underlying stream.
	cancelT1()
	time.Sleep(50 * time.Millisecond)
	if sm.streamStops.Load() != 0 {
		t.Fatalf("stream stopped prematurely while 2nd subscriber active")
	}

	// Unsubscribing 2nd subscriber cancels underlying stream.
	cancelT2()
	deadline := time.Now().Add(time.Second)
	for sm.streamStops.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if sm.streamStops.Load() != 1 {
		t.Fatalf("expected underlying stream to stop after last subscriber unsubscribed")
	}
}

func TestLiveSyncReapAndAgyCutInAndRawTmux(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sm := &spyMux{
		panes: []mux.PaneInfo{
			{ID: "%10", Session: "work", Window: 0, WindowName: "dev", Index: 0, ForegroundCmd: "agy", Cwd: "/tmp/proj"},
			{ID: "%11", Session: "work", Window: 1, WindowName: "shell", Index: 0, ForegroundCmd: "zsh", Cwd: "/tmp/ops"},
		},
	}
	h := New(st, "fedora")
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	// Sync discovers 1 agy session + 1 bare pane.
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes: %v", err)
	}
	boot, _ := h.Bootstrap(ctx)
	if len(boot.Sessions) != 1 || boot.Sessions[0].Provider != protocol.ProviderAgy || len(boot.BarePanes) != 1 {
		t.Fatalf("unexpected sync result: sessions=%d bare=%d", len(boot.Sessions), len(boot.BarePanes))
	}
	sid := boot.Sessions[0].ID

	// Send agy cut_in -> should use M-m (Alt+M) submitKeys!
	if _, err := h.SendPrompt(ctx, sid, protocol.PromptRequest{Text: "urgent", Delivery: protocol.DeliveryCutIn}); err != nil {
		t.Fatalf("SendPrompt cut_in: %v", err)
	}
	sm.mu.Lock()
	if len(sm.sentOpts) == 0 || len(sm.sentOpts[0].SubmitKeys) != 1 || sm.sentOpts[0].SubmitKeys[0] != "M-m" {
		t.Fatalf("expected M-m submit key for agy cut_in, got %+v", sm.sentOpts)
	}
	sm.mu.Unlock()

	// Remove pane %10 from spyMux -> next SyncLocalPanes reaps the dead session!
	sm.mu.Lock()
	sm.panes = sm.panes[1:]
	sm.mu.Unlock()
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes reap: %v", err)
	}
	boot2, _ := h.Bootstrap(ctx)
	if len(boot2.Sessions) != 0 {
		t.Fatalf("expected dead session to be reaped, still got %d", len(boot2.Sessions))
	}

	// Raw tmux operations.
	created, err := h.CreateTmuxSession(ctx, "fedora", protocol.CreateTmuxSessionRequest{Name: "ops", WindowName: "top", Cwd: "/tmp"})
	if err != nil || created.Pane.Session != "ops" {
		t.Fatalf("CreateTmuxSession: %+v err=%v", created, err)
	}
	win, err := h.CreateTmuxWindow(ctx, "fedora", protocol.CreateTmuxWindowRequest{Session: "ops", WindowName: "logs"})
	if err != nil || win.Pane.WindowName != "logs" {
		t.Fatalf("CreateTmuxWindow: %+v err=%v", win, err)
	}
	runRes, err := h.RunTmuxCommand(ctx, "fedora", "%11", protocol.RunTmuxCommandRequest{Command: "uname -a"})
	if err != nil || runRes.ScreenTail == "" {
		t.Fatalf("RunTmuxCommand: %+v err=%v", runRes, err)
	}
	if err := h.KillTmuxSession(ctx, "fedora", "ops"); err != nil {
		t.Fatalf("KillTmuxSession: %v", err)
	}
}

func TestSessionAttachDetachLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "attach.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{{ID: "%42", Session: "work", Cwd: "/tmp", ForegroundCmd: "claude"}}}
	sn := &spyNotifier{hitCh: make(chan struct{}, 8)}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())
	h.SetNotifier(sn)

	// Register an offline device to verify APNs gating.
	_, _ = h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{DeviceID: "ipad", APNsToken: "tok-ipad"})

	// Seed an auto-discovered (unattached) session.
	unattached := protocol.AgentSession{
		ID:         "sess-fedora-42",
		Title:      "work",
		ShortTitle: "work",
		Provider:   protocol.ProviderClaude,
		MachineID:  "fedora",
		PaneID:     "%42",
		Cwd:        "/tmp",
		Status:     protocol.StatusIdle,
		Attached:   false,
		Queue:      []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, unattached); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}

	// While attached=false: hooks and chat entries must be ignored (no APNs, no timeline).
	_ = h.IngestHook(ctx, map[string]any{
		"provider":          "claude",
		"hook_event_name":   "Notification",
		"notification_type": "permission_prompt",
		"message":           "ignored while unattached",
		"paneId":            "%42",
	})
	h.HandleChatEntries(ctx, unattached.ID, []provider.ChatEntry{{Role: "assistant", Text: "ignored reply"}})
	tl0, _ := h.Timeline(ctx, unattached.ID, "", 50)
	if len(tl0.Items) != 0 {
		t.Fatalf("expected 0 timeline items while unattached, got %d", len(tl0.Items))
	}
	sn.mu.Lock()
	if len(sn.notifs) != 0 {
		t.Fatalf("expected 0 APNs notifications while unattached, got %d", len(sn.notifs))
	}
	sn.mu.Unlock()

	// Attach via PATCH -> hooks & APNs now activate.
	yes := true
	attached, err := h.PatchSession(ctx, unattached.ID, protocol.PatchSessionRequest{Attached: &yes})
	if err != nil || !attached.Attached {
		t.Fatalf("PatchSession attach: %+v err=%v", attached, err)
	}
	_ = h.IngestHook(ctx, map[string]any{
		"provider":          "claude",
		"hook_event_name":   "Notification",
		"notification_type": "permission_prompt",
		"message":           "Allow deploy?",
		"paneId":            "%42",
	})
	select {
	case <-sn.hitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected APNs notification after attaching session")
	}

	// Detach via PATCH -> unreadCount resets, tmux pane is NOT killed, further hooks/chat ignored.
	no := false
	detached, err := h.PatchSession(ctx, unattached.ID, protocol.PatchSessionRequest{Attached: &no})
	if err != nil || detached.Attached || detached.UnreadCount != 0 {
		t.Fatalf("PatchSession detach: %+v err=%v", detached, err)
	}
	sm.mu.Lock()
	killed := len(sm.killedPanes)
	sm.mu.Unlock()
	if killed != 0 {
		t.Fatalf("detaching session must NOT kill tmux pane, killed=%d", killed)
	}

	tlBefore, _ := h.Timeline(ctx, unattached.ID, "", 50)
	_ = h.IngestHook(ctx, map[string]any{
		"provider":        "claude",
		"hook_event_name": "StopFailure",
		"error":           "ignored after detach",
		"paneId":          "%42",
	})
	h.HandleChatEntries(ctx, unattached.ID, []provider.ChatEntry{{Role: "assistant", Text: "ignored after detach"}})
	tlAfter, _ := h.Timeline(ctx, unattached.ID, "", 50)
	if len(tlAfter.Items) != len(tlBefore.Items) {
		t.Fatalf("expected no new timeline items after detach, before=%d after=%d", len(tlBefore.Items), len(tlAfter.Items))
	}
	sn.mu.Lock()
	notifCount := len(sn.notifs)
	sn.mu.Unlock()
	if notifCount != 1 {
		t.Fatalf("expected no additional APNs after detach, got total=%d", notifCount)
	}
}

func TestPatchAttachCustomTitleAPNsAndBarePaneCreate(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "rename.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{
		{ID: "%42", Session: "work", Cwd: "/tmp/silico", ForegroundCmd: "claude"},
		{ID: "%21", Session: "ops", Window: 0, Index: 2, Cwd: "~/deploy/app", ForegroundCmd: "zsh"},
	}}
	sn := &spyNotifier{hitCh: make(chan struct{}, 8)}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())
	h.SetNotifier(sn)

	_, _ = h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{DeviceID: "ipad", APNsToken: "tok-ipad"})

	// Seed an unattached session + a bare pane.
	if err := st.UpsertSession(ctx, protocol.AgentSession{
		ID:         "sess-fedora-42",
		Title:      "silico",
		ShortTitle: "silico",
		Provider:   protocol.ProviderClaude,
		MachineID:  "fedora",
		PaneID:     "%42",
		Cwd:        "/tmp/silico",
		Status:     protocol.StatusIdle,
		Attached:   false,
		Queue:      []protocol.QueuedPrompt{},
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	h.mu.Lock()
	h.barePanes["fedora:%21"] = protocol.BarePane{
		ID:        "fedora:%21",
		MachineID: "fedora",
		PaneID:    "%21",
		PaneCoord: "ops:0.2 (%21)",
		Proc:      "zsh",
		Cwd:       "~/deploy/app",
	}
	h.mu.Unlock()

	// Combined connect + custom rename in one PATCH request.
	yes, pinned, muted, unread := true, true, false, 0
	title := "silico · Go 单测补齐"
	shortTitle := "silico"
	taskTitle := "Go 单测补齐"
	patched, err := h.PatchSession(ctx, "sess-fedora-42", protocol.PatchSessionRequest{
		Attached:    &yes,
		Title:       &title,
		ShortTitle:  &shortTitle,
		TaskTitle:   &taskTitle,
		Pinned:      &pinned,
		Muted:       &muted,
		UnreadCount: &unread,
	})
	if err != nil {
		t.Fatalf("PatchSession combined: %v", err)
	}
	if !patched.Attached || !patched.Pinned || patched.Muted || patched.Title != title || patched.ShortTitle != shortTitle || patched.TaskTitle != taskTitle {
		t.Fatalf("unexpected patched session: %+v", patched)
	}

	// Trigger permission hook -> APNs title must prioritize custom name ("Go 单测补齐 · fedora").
	_ = h.IngestHook(ctx, map[string]any{
		"provider":          "claude",
		"hook_event_name":   "Notification",
		"notification_type": "permission_prompt",
		"message":           "Allow go test?",
		"paneId":            "%42",
	})
	select {
	case <-sn.hitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for APNs with custom title")
	}
	sn.mu.Lock()
	gotTitle := sn.notifs[0].Title
	sn.mu.Unlock()
	if gotTitle != "Go 单测补齐 · fedora · 需要授权" {
		t.Fatalf("expected APNs title to prioritize custom name, got %q", gotTitle)
	}

	// Launch agent inside existing bare shell pane (%21) omitting cwd -> auto-fills cwd & paneCoord, defaults attached=true, removes bare pane.
	created, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID: "fedora",
		PaneID:    "%21",
		Provider:  protocol.ProviderClaude,
		Title:     "部署检查",
	})
	if err != nil {
		t.Fatalf("CreateSession in bare pane: %v", err)
	}
	if !created.Attached || created.Title != "部署检查" || created.Cwd != "~/deploy/app" || created.PaneCoord != "ops:0.2 (%21)" {
		t.Fatalf("unexpected bare-pane created session: %+v", created)
	}
	boot, _ := h.Bootstrap(ctx)
	for _, bp := range boot.BarePanes {
		if bp.PaneID == "%21" {
			t.Fatalf("expected bare pane %%21 to be removed after CreateSession")
		}
	}
}

func TestTimelineBackfillPaginationAndDedup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "hist.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Write a synthetic agy transcript.jsonl with 65 turns (130 user+assistant entries).
	tp := filepath.Join(dir, "transcript.jsonl")
	var b strings.Builder
	step := 0
	for i := 1; i <= 65; i++ {
		ts := fmt.Sprintf("2026-12-17T07:%02d:%02dZ", i/60, i%60)
		fmt.Fprintf(&b, `{"step_index":%d,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\nquestion %d\n</USER_REQUEST>"}`+"\n", step, ts, i)
		step++
		fmt.Fprintf(&b, `{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"answer %d"}`+"\n", step, ts, i)
		step++
	}
	if err := os.WriteFile(tp, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	h := New(st, "fedora")
	h.SetProviders(builtins.DefaultRegistry())

	sid := "sess-fedora-31"
	if err := st.UpsertSession(ctx, protocol.AgentSession{
		ID:         sid,
		Title:      "silico",
		ShortTitle: "silico",
		Provider:   protocol.ProviderAgy,
		MachineID:  "fedora",
		PaneID:     "%31",
		Cwd:        dir,
		Status:     protocol.StatusIdle,
		Attached:   true,
		Queue:      []protocol.QueuedPrompt{},
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	h.mu.Lock()
	h.liveMeta[sid] = liveSessionMeta{transcriptPath: tp}
	h.mu.Unlock()

	// Pre-populate 2 recent live items matching turn #65 (overlap dedup test).
	isFinal := true
	_ = st.AppendTimelineItem(ctx, sid, protocol.TimelineItem{
		ID:     "live-u65",
		Type:   protocol.TimelineUser,
		TS:     "2026-12-17T07:01:05Z",
		Text:   "question 65",
		Origin: "iphone",
	})
	_ = st.AppendTimelineItem(ctx, sid, protocol.TimelineItem{
		ID:       "live-a65",
		Type:     protocol.TimelineAssistant,
		TS:       "2026-12-17T07:01:05Z",
		Markdown: "answer 65",
		IsFinal:  &isFinal,
	})

	// Page 1: newest 50 items, hasMore == true, ends cleanly with live-u65 / live-a65 (no dupes!).
	p1, err := h.Timeline(ctx, sid, "", 50)
	if err != nil || len(p1.Items) != 50 || !p1.HasMore {
		t.Fatalf("page1: len=%d hasMore=%v err=%v", len(p1.Items), p1.HasMore, err)
	}
	if p1.Items[48].ID != "live-u65" || p1.Items[49].ID != "live-a65" {
		t.Fatalf("expected trailing live items preserved, got %+v %+v", p1.Items[48], p1.Items[49])
	}
	if p1.Items[47].Markdown != "answer 64" {
		t.Fatalf("expected turn 64 immediately before live turn 65 (deduped), got %+v", p1.Items[47])
	}

	// Page 2: next older 50 items, hasMore == true.
	p2, err := h.Timeline(ctx, sid, p1.Items[0].ID, 50)
	if err != nil || len(p2.Items) != 50 || !p2.HasMore {
		t.Fatalf("page2: len=%d hasMore=%v err=%v", len(p2.Items), p2.HasMore, err)
	}

	// Page 3: remaining 30 items (130 total - 50 - 50), hasMore == false.
	p3, err := h.Timeline(ctx, sid, p2.Items[0].ID, 50)
	if err != nil || len(p3.Items) != 30 || p3.HasMore {
		t.Fatalf("page3: len=%d hasMore=%v err=%v", len(p3.Items), p3.HasMore, err)
	}
	if p3.Items[0].Text != "question 1" {
		t.Fatalf("expected oldest item to be question 1, got %+v", p3.Items[0])
	}
}

func TestPromptEchoDedup(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "echo.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{{ID: "%31", Session: "wechat", Cwd: "/tmp", ForegroundCmd: "agy"}}}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	sess, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID: "fedora",
		PaneID:    "%31",
		Provider:  protocol.ProviderAgy,
		Cwd:       "/tmp",
		Title:     "silico",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Send "Hello" from iPhone -> immediately appends origin="iphone".
	if _, err := h.SendPrompt(ctx, sess.ID, protocol.PromptRequest{
		Text:   "Hello",
		Origin: "iphone",
	}); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	// 2. Simulate delayed watcher reading "Hello" + assistant reply from transcript.jsonl.
	h.HandleChatEntries(ctx, sess.ID, []provider.ChatEntry{
		{Role: "user", Text: "Hello"},
		{Role: "assistant", Text: "Hi there!"},
	})
	tl, err := h.Timeline(ctx, sess.ID, "", 50)
	if err != nil {
		t.Fatalf("Timeline: %v", err)
	}
	if len(tl.Items) != 2 {
		t.Fatalf("expected 2 items (no duplicate Hello echo), got %d: %+v", len(tl.Items), tl.Items)
	}
	if tl.Items[0].Origin != "iphone" || tl.Items[0].Text != "Hello" || tl.Items[1].Markdown != "Hi there!" {
		t.Fatalf("unexpected timeline items: %+v", tl.Items)
	}

	// 3. Subsequent desktop terminal user typing "Hello" again MUST still appear as origin="terminal".
	h.HandleChatEntries(ctx, sess.ID, []provider.ChatEntry{
		{Role: "user", Text: "Hello"},
	})
	tl2, _ := h.Timeline(ctx, sess.ID, "", 50)
	if len(tl2.Items) != 3 || tl2.Items[2].Origin != "terminal" || tl2.Items[2].Text != "Hello" {
		t.Fatalf("expected subsequent terminal Hello to be recorded, got %+v", tl2.Items)
	}

	// 4. Queued prompt cut_in -> its watcher echo is also deduplicated.
	pr, err := h.SendPrompt(ctx, sess.ID, protocol.PromptRequest{
		Text:     "Run tests now",
		Delivery: protocol.DeliveryQueue,
	})
	if err != nil || pr.QueuedItem == nil {
		t.Fatalf("enqueue prompt: %+v err=%v", pr, err)
	}
	if _, err := h.ActOnQueueItem(ctx, sess.ID, pr.QueuedItem.ID, "cut_in"); err != nil {
		t.Fatalf("ActOnQueueItem cut_in: %v", err)
	}
	h.HandleChatEntries(ctx, sess.ID, []provider.ChatEntry{
		{Role: "user", Text: "Run tests now"},
	})
	tl3, _ := h.Timeline(ctx, sess.ID, "", 50)
	if len(tl3.Items) != 4 || tl3.Items[3].Origin != "queue" || tl3.Items[3].Text != "Run tests now" {
		t.Fatalf("expected queued cut_in prompt without duplicate echo, got %d items: %+v", len(tl3.Items), tl3.Items)
	}
}

func TestSendNowLiveMuxAcrossProviders(t *testing.T) {
	// Isolate HOME so agy reads default queuedMessages="queue" mode regardless of host settings.
	t.Setenv("HOME", t.TempDir())

	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sendnow-live.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	agySess := protocol.AgentSession{
		ID:        "sess-agy-1",
		Title:     "agy",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%10",
		Cwd:       "/tmp",
		Status:    protocol.StatusRunning,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	codexSess := protocol.AgentSession{
		ID:        "sess-codex-1",
		Title:     "codex",
		Provider:  protocol.ProviderCodex,
		MachineID: "fedora",
		PaneID:    "%11",
		Cwd:       "/tmp",
		Status:    protocol.StatusRunning,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	_ = st.UpsertSession(ctx, agySess)
	_ = st.UpsertSession(ctx, codexSess)

	// 1. agy SendNow with text -> SubmitKeys ["M-m"] + echo dedup.
	r1, err := h.SendNow(ctx, agySess.ID, protocol.SendNowRequest{Text: "urgent agy"})
	if err != nil || r1.Mode != "cut_in_text" {
		t.Fatalf("agy SendNow text: %+v err=%v", r1, err)
	}
	h.HandleChatEntries(ctx, agySess.ID, []provider.ChatEntry{{Role: "user", Text: "urgent agy"}})
	tlAgy, _ := h.Timeline(ctx, agySess.ID, "", 20)
	if len(tlAgy.Items) != 1 {
		t.Fatalf("expected echo dedup on SendNow text, got %d items", len(tlAgy.Items))
	}

	// 2. codex SendNow with text -> standard Enter (empty SubmitKeys).
	r2, err := h.SendNow(ctx, codexSess.ID, protocol.SendNowRequest{Text: "urgent codex"})
	if err != nil || r2.Mode != "cut_in_text" {
		t.Fatalf("codex SendNow text: %+v err=%v", r2, err)
	}

	// 3. agy textless native trigger -> sends raw tmux key "M-m".
	r3, err := h.SendNow(ctx, agySess.ID, protocol.SendNowRequest{})
	if err != nil || r3.Mode != "native_trigger" {
		t.Fatalf("agy SendNow native_trigger: %+v err=%v", r3, err)
	}

	// 4. codex textless with empty queue -> ErrConflict.
	if _, err := h.SendNow(ctx, codexSess.ID, protocol.SendNowRequest{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for codex textless SendNow, got %v", err)
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()
	if len(sm.sentOpts) != 2 {
		t.Fatalf("expected 2 SendTextWithOpts calls, got %d", len(sm.sentOpts))
	}
	if len(sm.sentOpts[0].SubmitKeys) != 1 || sm.sentOpts[0].SubmitKeys[0] != "M-m" {
		t.Fatalf("expected agy SubmitKeys=[M-m], got %+v", sm.sentOpts[0].SubmitKeys)
	}
	if len(sm.sentOpts[1].SubmitKeys) != 0 {
		t.Fatalf("expected codex default Enter (empty SubmitKeys), got %+v", sm.sentOpts[1].SubmitKeys)
	}
	if len(sm.sentKeys) != 1 || sm.sentKeys[0] != "%10:M-m" {
		t.Fatalf("expected raw key %%10:M-m, got %+v", sm.sentKeys)
	}
}

func TestVT100TerminalStreamAndRawInput(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "vt100.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	sess := protocol.AgentSession{
		ID:        "sess-vt-1",
		Title:     "vt",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%55",
		Cwd:       "/tmp",
		Status:    protocol.StatusRunning,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	_ = st.UpsertSession(ctx, sess)

	// First subscriber triggers live stream.
	_, ch1, cancel1 := h.SubscribeTerminal(sess.ID)
	defer cancel1()
	select {
	case ev := <-ch1:
		var p protocol.TerminalFramePayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatalf("unmarshal frame1: %v", err)
		}
		if p.DataBase64 == "" {
			t.Fatalf("expected non-empty dataBase64 on live frame: %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first subscriber frame")
	}

	// Second subscriber immediately receives a VT100 initial snapshot with exact cols/rows.
	_, ch2, cancel2 := h.SubscribeTerminal(sess.ID)
	defer cancel2()
	select {
	case ev := <-ch2:
		var p protocol.TerminalFramePayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			t.Fatalf("unmarshal frame2: %v", err)
		}
		if !p.Snapshot || p.Cols != 120 || p.Rows != 40 {
			t.Fatalf("expected snapshot=true 120x40 for 2nd subscriber, got %+v", p)
		}
		raw, err := base64.StdEncoding.DecodeString(p.DataBase64)
		if err != nil || !strings.HasPrefix(string(raw), "\x1b[0m\x1b[2J\x1b[H") {
			t.Fatalf("unexpected snapshot bytes: %q err=%v", string(raw), err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for 2nd subscriber initial snapshot")
	}

	// SendTerminalRawInput sends exact bytes without Enter and without fake double-echo.
	rawIn := []byte{0x1b, '[', 'A', 0xe4, 0xb8, 0xad} // Up arrow + UTF-8 "中"
	if err := h.SendTerminalRawInput(ctx, sess.ID, rawIn); err != nil {
		t.Fatalf("SendTerminalRawInput: %v", err)
	}
	// SendKeys in live mode must NOT emit fake "[Escape]" double-echo.
	if err := h.SendKeys(ctx, sess.ID, protocol.SendKeysRequest{Keys: []string{"Esc"}}); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	select {
	case unexpected := <-ch2:
		t.Fatalf("expected no fake double-echo in live mode, got %s", string(unexpected.Payload))
	case <-time.After(150 * time.Millisecond):
	}

	sm.mu.Lock()
	if len(sm.sentRaw) != 1 || string(sm.sentRaw[0]) != string(rawIn) {
		sm.mu.Unlock()
		t.Fatalf("unexpected sentRaw: %+v", sm.sentRaw)
	}
	sm.mu.Unlock()

	// Overlapping ResizeTerminal calls debounce to a single post-resize snapshot with actual geometry.
	if err := h.ResizeTerminal(ctx, sess.ID, 55, 30); err != nil {
		t.Fatalf("ResizeTerminal 1: %v", err)
	}
	if err := h.ResizeTerminal(ctx, sess.ID, 60, 30); err != nil {
		t.Fatalf("ResizeTerminal 2: %v", err)
	}
	select {
	case ev := <-ch2:
		var p protocol.TerminalFramePayload
		_ = json.Unmarshal(ev.Payload, &p)
		if !p.Snapshot || p.Cols != 120 || p.Rows != 40 {
			t.Fatalf("expected snapshot frame with actual 120x40 after resize, got %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for post-resize snapshot")
	}
	select {
	case dup := <-ch2:
		t.Fatalf("expected overlapping resizes to emit only 1 snapshot, got extra %s", string(dup.Payload))
	case <-time.After(220 * time.Millisecond):
	}

	// Unsubscribing the last terminal viewer automatically restores the resized pane/window size.
	cancel1()
	cancel2()
	sm.mu.Lock()
	restored := append([]string(nil), sm.restoredPanes...)
	sm.mu.Unlock()
	if len(restored) != 1 || restored[0] != sess.PaneID {
		t.Fatalf("expected RestorePaneSize called once for %s on last unsubscribe, got %v", sess.PaneID, restored)
	}
}

type liveActivityAnd410Notifier struct {
	mu          sync.Mutex
	laUpdates   []push.LiveActivityUpdate
	laTargets   [][]string
	laHitCh     chan struct{}
	alertHitCh  chan struct{}
	nextAlertFn func(devices []protocol.APNsDeviceRegistration, n push.Notification) error
}

func (n *liveActivityAnd410Notifier) Notify(_ context.Context, devices []protocol.APNsDeviceRegistration, note push.Notification) error {
	var err error
	if n.nextAlertFn != nil {
		err = n.nextAlertFn(devices, note)
	}
	select {
	case n.alertHitCh <- struct{}{}:
	default:
	}
	return err
}

func (n *liveActivityAnd410Notifier) UpdateLiveActivity(_ context.Context, devices []protocol.APNsDeviceRegistration, u push.LiveActivityUpdate) error {
	ids := make([]string, 0, len(devices))
	for _, d := range devices {
		ids = append(ids, d.DeviceID)
	}
	n.mu.Lock()
	n.laUpdates = append(n.laUpdates, u)
	n.laTargets = append(n.laTargets, ids)
	n.mu.Unlock()
	select {
	case n.laHitCh <- struct{}{}:
	default:
	}
	return nil
}

func TestRegisterDeviceMerge410CleanupAndLiveActivity(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "push-live.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{{ID: "%55", Session: "work", Cwd: "/tmp", ForegroundCmd: "claude"}}}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	sess, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID: "fedora",
		Provider:  protocol.ProviderClaude,
		Cwd:       "/tmp",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. RegisterDevice non-empty field merge.
	if _, err := h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{
		DeviceID:    "iphone-1",
		APNsToken:   "apns-stale",
		Environment: "sandbox",
		BarkURL:     "https://api.day.app/test",
	}); err != nil {
		t.Fatalf("RegisterDevice apns: %v", err)
	}
	if _, err := h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{
		DeviceID:          "iphone-1",
		LiveActivityToken: "la-tok-1",
		SessionID:         sess.ID,
	}); err != nil {
		t.Fatalf("RegisterDevice liveactivity: %v", err)
	}
	dev, ok, err := st.GetDevice(ctx, "iphone-1")
	if err != nil || !ok {
		t.Fatalf("GetDevice: ok=%v err=%v", ok, err)
	}
	if dev.APNsToken != "apns-stale" || dev.Environment != "sandbox" || dev.LiveActivityToken != "la-tok-1" || dev.BarkURL != "https://api.day.app/test" {
		t.Fatalf("expected merged device fields, got %+v", dev)
	}

	// Also register an online device with LiveActivityToken that must be skipped.
	_, _ = h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{
		DeviceID:          "ipad-online",
		APNsToken:         "apns-ipad",
		LiveActivityToken: "la-ipad",
		SessionID:         sess.ID,
	})
	_, _, cancelIPad := h.SubscribeEventsWithDevice("ipad-online")
	defer cancelIPad()

	notif := &liveActivityAnd410Notifier{
		laHitCh:    make(chan struct{}, 8),
		alertHitCh: make(chan struct{}, 8),
		nextAlertFn: func(devices []protocol.APNsDeviceRegistration, _ push.Notification) error {
			return &push.InvalidTokenError{
				DeviceID: "iphone-1",
				Kind:     push.TokenKindAPNs,
				Token:    "apns-stale",
				Status:   410,
				Reason:   "Unregistered",
			}
		},
	}
	h.SetNotifier(notif)

	// 2. Permission hook triggers both alert (returning 410) and LiveActivity (waiting + pendingAction).
	if err := h.IngestHook(ctx, map[string]any{
		"provider":          "claude",
		"hook_event_name":   "Notification",
		"notification_type": "permission_prompt",
		"message":           "Allow rm -rf build?",
		"paneId":            sess.PaneID,
	}); err != nil {
		t.Fatalf("IngestHook permission: %v", err)
	}

	select {
	case <-notif.alertHitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for alert push")
	}
	select {
	case <-notif.laHitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for LiveActivity waiting update")
	}

	// Wait briefly for handlePushError to commit ClearDeviceToken.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d, _, _ := st.GetDevice(ctx, "iphone-1")
		if d.APNsToken == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	dev, _, _ = st.GetDevice(ctx, "iphone-1")
	if dev.APNsToken != "" || dev.LiveActivityToken != "la-tok-1" {
		t.Fatalf("expected 410 to clear only APNsToken and keep LiveActivityToken, got %+v", dev)
	}

	notif.mu.Lock()
	if len(notif.laUpdates) != 1 || notif.laUpdates[0].Status != "waiting" || notif.laUpdates[0].Event != "update" ||
		notif.laUpdates[0].PendingAction == nil || *notif.laUpdates[0].PendingAction != "需要授权" {
		notif.mu.Unlock()
		t.Fatalf("unexpected waiting LiveActivity update: %+v", notif.laUpdates)
	}
	if len(notif.laTargets[0]) != 1 || notif.laTargets[0][0] != "iphone-1" {
		notif.mu.Unlock()
		t.Fatalf("expected LiveActivity ONLY for offline [iphone-1], got %v", notif.laTargets)
	}
	notif.mu.Unlock()

	// 3. Final assistant entry transitions to idle and emits event="end".
	isFinal := true
	h.HandleChatEntries(ctx, sess.ID, []provider.ChatEntry{
		{Role: "assistant", Text: "All done!", IsFinal: &isFinal},
	})
	select {
	case <-notif.laHitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for LiveActivity end update")
	}
	notif.mu.Lock()
	last := notif.laUpdates[len(notif.laUpdates)-1]
	notif.mu.Unlock()
	if last.Status != "idle" || last.Event != "end" {
		t.Fatalf("expected final LiveActivity status=idle event=end, got %+v", last)
	}
}

func TestQueueAutoDrainOnTranscriptFinalHookAndResume(t *testing.T) {
	// Isolate HOME so agy uses default queuedMessages="queue" mode (where DeliveryCutIn uses M-m, DeliveryAuto uses Enter).
	t.Setenv("HOME", t.TempDir())

	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "queue-autodrain.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	// 1. agy session with 2 queued prompts while running.
	agySess := protocol.AgentSession{
		ID:        "sess-fedora-88",
		Title:     "agy-queue",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%88",
		Status:    protocol.StatusRunning,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, agySess); err != nil {
		t.Fatalf("upsert agy session: %v", err)
	}

	if _, err := h.SendPrompt(ctx, agySess.ID, protocol.PromptRequest{Text: "first queued", Delivery: protocol.DeliveryQueue}); err != nil {
		t.Fatalf("enqueue first: %v", err)
	}
	if _, err := h.SendPrompt(ctx, agySess.ID, protocol.PromptRequest{Text: "second queued", Delivery: protocol.DeliveryQueue}); err != nil {
		t.Fatalf("enqueue second: %v", err)
	}

	// Transcript isFinal -> auto-drains ONLY "first queued" using standard Enter (no M-m).
	isFinal := true
	h.HandleChatEntries(ctx, agySess.ID, []provider.ChatEntry{
		{Role: "assistant", Text: "turn 0 done", IsFinal: &isFinal},
	})

	afterFirst, err := st.GetSession(ctx, agySess.ID)
	if err != nil {
		t.Fatalf("get agy session: %v", err)
	}
	if afterFirst.Status != protocol.StatusRunning || len(afterFirst.Queue) != 1 || afterFirst.Queue[0].Text != "second queued" {
		t.Fatalf("expected running with 1 remaining item [second queued], got status=%s queue=%+v", afterFirst.Status, afterFirst.Queue)
	}
	sm.mu.Lock()
	if len(sm.sentText) != 1 || sm.sentText[0] != "%88:first queued" {
		sm.mu.Unlock()
		t.Fatalf("unexpected sentText after first drain: %+v", sm.sentText)
	}
	if len(sm.sentOpts) != 1 || !sm.sentOpts[0].Enter || len(sm.sentOpts[0].SubmitKeys) != 0 {
		sm.mu.Unlock()
		t.Fatalf("expected standard Enter (no M-m SubmitKeys) when draining from idle, got %+v", sm.sentOpts)
	}
	sm.mu.Unlock()

	// Immediate trailing HookTurnDone for the same turn must NOT double-drain "second queued" or clobber StatusRunning.
	if err := h.IngestHook(ctx, map[string]any{
		"provider":        "agy",
		"hook_event_name": "AfterAgent",
		"paneId":          "%88",
	}); err != nil {
		t.Fatalf("IngestHook trailing AfterAgent: %v", err)
	}
	afterDupHook, _ := st.GetSession(ctx, agySess.ID)
	if afterDupHook.Status != protocol.StatusRunning || len(afterDupHook.Queue) != 1 {
		t.Fatalf("expected trailing HookTurnDone suppressed, got status=%s queue=%+v", afterDupHook.Status, afterDupHook.Queue)
	}

	// Once first queued prompt's user echo arrives and completes, "second queued" immediately auto-drains.
	h.HandleChatEntries(ctx, agySess.ID, []provider.ChatEntry{
		{Role: "user", Text: "first queued"},
		{Role: "assistant", Text: "turn 1 done", IsFinal: &isFinal},
	})
	afterSecond, _ := st.GetSession(ctx, agySess.ID)
	if afterSecond.Status != protocol.StatusRunning || len(afterSecond.Queue) != 0 {
		t.Fatalf("expected second queued item drained, got status=%s queue=%+v", afterSecond.Status, afterSecond.Queue)
	}
	sm.mu.Lock()
	if len(sm.sentText) != 2 || sm.sentText[1] != "%88:second queued" {
		sm.mu.Unlock()
		t.Fatalf("expected 2nd sentText=second queued, got %+v", sm.sentText)
	}
	sm.mu.Unlock()

	// 2. Reverse order dedup on claude session: HookTurnDone drains item 1, trailing Transcript isFinal must NOT drain item 2.
	claudeSess := protocol.AgentSession{
		ID:        "sess-fedora-89",
		Title:     "claude-queue",
		Provider:  protocol.ProviderClaude,
		MachineID: "fedora",
		PaneID:    "%89",
		Status:    protocol.StatusRunning,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, claudeSess); err != nil {
		t.Fatalf("upsert claude session: %v", err)
	}
	_, _ = h.SendPrompt(ctx, claudeSess.ID, protocol.PromptRequest{Text: "claude q1", Delivery: protocol.DeliveryQueue})
	_, _ = h.SendPrompt(ctx, claudeSess.ID, protocol.PromptRequest{Text: "claude q2", Delivery: protocol.DeliveryQueue})

	if err := h.IngestHook(ctx, map[string]any{
		"provider":        "claude",
		"hook_event_name": "Stop",
		"paneId":          "%89",
	}); err != nil {
		t.Fatalf("IngestHook claude Stop: %v", err)
	}
	// Trailing Transcript isFinal from the same completed turn.
	h.HandleChatEntries(ctx, claudeSess.ID, []provider.ChatEntry{
		{Role: "assistant", Text: "claude turn 0 done", IsFinal: &isFinal},
	})
	afterClaude, _ := st.GetSession(ctx, claudeSess.ID)
	if afterClaude.Status != protocol.StatusRunning || len(afterClaude.Queue) != 1 || afterClaude.Queue[0].Text != "claude q2" {
		t.Fatalf("expected reverse-order dedup to keep [claude q2] and status=running, got status=%s queue=%+v", afterClaude.Status, afterClaude.Queue)
	}

	// 3. ControlQueue("resume") auto-drains when session is idle.
	idleSess := protocol.AgentSession{
		ID:        "sess-fedora-90",
		Title:     "resume-queue",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%90",
		Status:    protocol.StatusIdle,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, idleSess); err != nil {
		t.Fatalf("upsert idle session: %v", err)
	}
	if _, err := h.ControlQueue(ctx, idleSess.ID, "pause"); err != nil {
		t.Fatalf("pause queue: %v", err)
	}
	if _, err := h.SendPrompt(ctx, idleSess.ID, protocol.PromptRequest{Text: "resume item", Delivery: protocol.DeliveryQueue}); err != nil {
		t.Fatalf("enqueue resume item: %v", err)
	}
	resumed, err := h.ControlQueue(ctx, idleSess.ID, "resume")
	if err != nil {
		t.Fatalf("resume queue: %v", err)
	}
	if resumed.QueuePaused || len(resumed.Queue) != 0 || resumed.Status != protocol.StatusRunning {
		t.Fatalf("expected resume on idle to auto-drain immediately, got paused=%v status=%s queue=%+v", resumed.QueuePaused, resumed.Status, resumed.Queue)
	}
	sm.mu.Lock()
	lastIdx := len(sm.sentText) - 1
	if lastIdx < 0 || sm.sentText[lastIdx] != "%90:resume item" || len(sm.sentOpts[lastIdx].SubmitKeys) != 0 {
		sm.mu.Unlock()
		t.Fatalf("expected resume item injected with standard Enter, got text=%v opts=%+v", sm.sentText, sm.sentOpts)
	}
	sm.mu.Unlock()
}

func TestPiLazyFlushFirstTurnUnlocksQueueAutoDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tmp := t.TempDir()
	projDir := filepath.Join(tmp, "silico")
	sessionsRoot := filepath.Join(tmp, "pi-sessions-root")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir proj: %v", err)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", sessionsRoot)

	st, err := store.Open(filepath.Join(tmp, "pi-lazy.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	reg := builtins.DefaultRegistry()
	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{{
		ID:            "%984",
		Session:       "wechat",
		Cwd:           projDir,
		ForegroundCmd: "pi",
	}}}
	h.SetMux(sm)
	h.SetProviders(reg)

	w := watcher.New(watcher.Options{
		Registry:     reg,
		CursorPath:   filepath.Join(tmp, "cursors.json"),
		PollInterval: 30 * time.Second,
		KickDebounce: 25 * time.Millisecond,
		OnEntries: func(c context.Context, target watcher.Target, entries []provider.ChatEntry) {
			h.HandleChatEntries(c, target.SessionID, entries)
		},
	})
	if err := w.Start(ctx); err != nil {
		t.Fatalf("watcher Start: %v", err)
	}
	defer w.Stop()
	h.SetWatcher(w)

	// 1. Discover and attach fresh Pi session before any .jsonl exists on disk.
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("initial SyncLocalPanes: %v", err)
	}
	attached := true
	if _, err := h.PatchSession(ctx, "sess-fedora-984", protocol.PatchSessionRequest{Attached: &attached}); err != nil {
		t.Fatalf("PatchSession attach: %v", err)
	}

	// 2. Send first prompt "hh", then queue "bb" and "cc" while running.
	if _, err := h.SendPrompt(ctx, "sess-fedora-984", protocol.PromptRequest{Text: "hh", Delivery: protocol.DeliveryAuto}); err != nil {
		t.Fatalf("SendPrompt hh: %v", err)
	}
	if _, err := h.SendPrompt(ctx, "sess-fedora-984", protocol.PromptRequest{Text: "bb", Delivery: protocol.DeliveryQueue}); err != nil {
		t.Fatalf("SendPrompt bb: %v", err)
	}
	if _, err := h.SendPrompt(ctx, "sess-fedora-984", protocol.PromptRequest{Text: "cc", Delivery: protocol.DeliveryQueue}); err != nil {
		t.Fatalf("SendPrompt cc: %v", err)
	}

	// 3. Pi lazy-flushes turn #1 (user "hh" + final assistant reply) into a brand-new .jsonl file.
	sessDir := filepath.Join(sessionsRoot, pi.EncodeCwd(projDir))
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatalf("mkdir sessDir: %v", err)
	}
	jsonlPath := filepath.Join(sessDir, "2026-12-18T13-05-53-199Z_01a28942.jsonl")
	turn1 := `{"type":"session","version":3,"id":"01a28942","timestamp":"2026-12-18T13:05:53.199Z","cwd":"` + projDir + `"}` + "\n" +
		`{"type":"message","timestamp":"2026-12-18T13:06:10.987Z","message":{"role":"user","content":[{"type":"text","text":"hh"}]}}` + "\n" +
		`{"type":"message","timestamp":"2026-12-18T13:06:19.525Z","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Hi! How can I help?"}]}}` + "\n"
	if err := os.WriteFile(jsonlPath, []byte(turn1), 0o600); err != nil {
		t.Fatalf("write pi turn1: %v", err)
	}

	// 4. SyncLocalPanes discovers the brand-new .jsonl and kicks watcher immediately.
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes after turn1: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		sess, err := st.GetSession(ctx, "sess-fedora-984")
		if err == nil && len(sess.Queue) == 1 && sess.Queue[0].Text == "cc" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected queue to auto-drain bb leaving [cc], got queue=%+v status=%s", sess.Queue, sess.Status)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify timeline has hh (NOT duplicated), assistant "Hi! How can I help?", and drained queue item "bb".
	items, _, err := st.ListTimelineItems(ctx, "sess-fedora-984", "", 50)
	if err != nil {
		t.Fatalf("ListTimelineItems: %v", err)
	}
	hhCount := 0
	sawReply := false
	sawDrainedBB := false
	for _, it := range items {
		if it.Type == protocol.TimelineUser && it.Text == "hh" {
			hhCount++
		}
		if it.Type == protocol.TimelineAssistant && strings.Contains(it.Markdown, "Hi! How can I help?") {
			sawReply = true
		}
		if it.Type == protocol.TimelineUser && it.Text == "bb" && it.Origin == "queue" {
			sawDrainedBB = true
		}
	}
	if hhCount != 1 || !sawReply || !sawDrainedBB {
		t.Fatalf("unexpected timeline: hhCount=%d sawReply=%v sawDrainedBB=%v items=%+v", hhCount, sawReply, sawDrainedBB, items)
	}

	// Verify "bb" was injected into Pi pane with standard Enter.
	sm.mu.Lock()
	foundBBInject := false
	for i, txt := range sm.sentText {
		if txt == "%984:bb" && len(sm.sentOpts[i].SubmitKeys) == 0 {
			foundBBInject = true
		}
	}
	sm.mu.Unlock()
	if !foundBBInject {
		t.Fatalf("expected bb injected with standard Enter, got sentText=%v opts=%+v", sm.sentText, sm.sentOpts)
	}
}

func TestLaunchPresetsBootstrapAndCreateSession(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "launch-presets.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	launchersPath := filepath.Join(tmp, "launchers.json")
	raw := `[
		{"id":"agy","label":"Antigravity","provider":"agy","command":"agy"},
		{"id":"cl","label":"Claude","provider":"claude","command":"cl"},
		{"id":"cl-team","label":"Claude Team","provider":"claude","command":"cl-team"},
		{"id":"co","label":"Codex","provider":"codex","command":"co"}
	]`
	if err := os.WriteFile(launchersPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write launchers.json: %v", err)
	}

	h := New(st, "fedora")
	h.SetLaunchersFile(launchersPath)
	sm := &spyMux{}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	boot, err := h.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if len(boot.LaunchPresets) != 4 || boot.LaunchPresets[2].ID != "cl-team" || boot.LaunchPresets[2].Command != "cl-team" {
		t.Fatalf("unexpected bootstrap launchPresets: %+v", boot.LaunchPresets)
	}

	// 1. Launch via preset into an existing bare pane -> injects preset command "cl-team".
	if _, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID:      "fedora",
		Provider:       protocol.ProviderClaude,
		PaneID:         "%42",
		Cwd:            "/tmp/app",
		LaunchPresetID: "cl-team",
	}); err != nil {
		t.Fatalf("CreateSession bare pane preset: %v", err)
	}
	sm.mu.Lock()
	if len(sm.sentText) != 1 || sm.sentText[0] != "%42:cl-team" {
		sm.mu.Unlock()
		t.Fatalf("expected preset command cl-team sent to %%42, got %v", sm.sentText)
	}
	sm.mu.Unlock()

	// 2. Launch via preset into a brand-new pane -> preserves empty WindowName (tmux automatic-rename).
	if _, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID:      "fedora",
		Cwd:            "/tmp/app",
		LaunchPresetID: "co",
	}); err != nil {
		t.Fatalf("CreateSession new pane preset: %v", err)
	}
	sm.mu.Lock()
	if len(sm.panes) != 1 || sm.panes[0].ForegroundCmd != "co" || sm.panes[0].WindowName != "" {
		sm.mu.Unlock()
		t.Fatalf("expected new pane with cmd=co and empty WindowName, got %+v", sm.panes)
	}
	sm.mu.Unlock()

	// 3. Explicit Command overrides preset command.
	if _, err := h.CreateSession(ctx, protocol.CreateSessionRequest{
		MachineID:      "fedora",
		Provider:       protocol.ProviderClaude,
		PaneID:         "%43",
		Cwd:            "/tmp/app",
		LaunchPresetID: "cl-team",
		Command:        "cl --resume",
	}); err != nil {
		t.Fatalf("CreateSession explicit command: %v", err)
	}
	sm.mu.Lock()
	if len(sm.sentText) != 2 || sm.sentText[1] != "%43:cl --resume" {
		sm.mu.Unlock()
		t.Fatalf("expected explicit command override 'cl --resume', got %v", sm.sentText)
	}
	sm.mu.Unlock()
}

func TestIsIdleShellPaneAndBarePaneFiltering(t *testing.T) {
	cases := []struct {
		name string
		pane mux.PaneInfo
		tree []proc.ProcNode
		want bool
	}{
		{name: "zsh", pane: mux.PaneInfo{ForegroundCmd: "zsh"}, want: true},
		{name: "login -zsh", pane: mux.PaneInfo{ForegroundCmd: "-zsh"}, want: true},
		{name: "full path /bin/bash", pane: mux.PaneInfo{ForegroundCmd: "/bin/bash"}, want: true},
		{name: "fish", pane: mux.PaneInfo{ForegroundCmd: "fish"}, want: true},
		{name: "sh", pane: mux.PaneInfo{ForegroundCmd: "sh"}, want: true},
		{name: "nu", pane: mux.PaneInfo{ForegroundCmd: "nu"}, want: true},
		{name: "pwsh", pane: mux.PaneInfo{ForegroundCmd: "pwsh"}, want: true},
		{name: "empty", pane: mux.PaneInfo{ForegroundCmd: ""}, want: false},
		{name: "nvim", pane: mux.PaneInfo{ForegroundCmd: "nvim"}, want: false},
		{name: "vim", pane: mux.PaneInfo{ForegroundCmd: "vim"}, want: false},
		{name: "htop", pane: mux.PaneInfo{ForegroundCmd: "htop"}, want: false},
		{name: "tail", pane: mux.PaneInfo{ForegroundCmd: "tail"}, want: false},
		{name: "ssh", pane: mux.PaneInfo{ForegroundCmd: "ssh"}, want: false},
		{name: "python3", pane: mux.PaneInfo{ForegroundCmd: "python3"}, want: false},
		{name: "lazygit", pane: mux.PaneInfo{ForegroundCmd: "lazygit"}, want: false},
		{
			name: "idle zsh with background helper (gitstatusd)",
			pane: mux.PaneInfo{Pid: 100, ForegroundCmd: "zsh"},
			tree: []proc.ProcNode{
				{PID: 100, PPID: 1, Stat: "Ss+", Comm: "zsh"},
				{PID: 101, PPID: 100, Stat: "Sl", Comm: "gitstatusd"},
			},
			want: true,
		},
		{
			name: "busy zsh running foreground script",
			pane: mux.PaneInfo{Pid: 100, ForegroundCmd: "bash"},
			tree: []proc.ProcNode{
				{PID: 100, PPID: 1, Stat: "Ss", Comm: "zsh"},
				{PID: 102, PPID: 100, Stat: "S+", Comm: "bash", Args: "bash deploy.sh"},
			},
			want: false,
		},
	}
	for _, tc := range cases {
		if got := isIdleShellPane(tc.pane, tc.tree); got != tc.want {
			t.Errorf("%s: isIdleShellPane(%q) = %v, want %v", tc.name, tc.pane.ForegroundCmd, got, tc.want)
		}
	}

	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "barefilter.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sm := &spyMux{
		panes: []mux.PaneInfo{
			{ID: "%10", Session: "work", Window: 0, Index: 0, ForegroundCmd: "agy", Cwd: "/tmp/proj"},
			{ID: "%11", Session: "work", Window: 1, Index: 0, ForegroundCmd: "zsh", Cwd: "/tmp/ops"},
			{ID: "%12", Session: "ops", Window: 2, Index: 2, ForegroundCmd: "nvim", Cwd: "/tmp/edit"},
			{ID: "%13", Session: "ops", Window: 3, Index: 0, ForegroundCmd: "htop", Cwd: "/tmp/mon"},
		},
	}
	h := New(st, "fedora")
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes #1: %v", err)
	}
	boot, _ := h.Bootstrap(ctx)
	if len(boot.Sessions) != 1 || len(boot.BarePanes) != 1 || boot.BarePanes[0].PaneID != "%11" || !boot.BarePanes[0].CanLaunch {
		t.Fatalf("expected 1 session + 1 launchable bare zsh pane %%11, got sessions=%d bare=%+v", len(boot.Sessions), boot.BarePanes)
	}

	// Raw tmux pane list returns all 4 panes, with CanLaunch=true ONLY for idle shell %11.
	panesResp, err := h.ListTmuxPanes(ctx, "fedora")
	if err != nil {
		t.Fatalf("ListTmuxPanes: %v", err)
	}
	if len(panesResp.Panes) != 4 {
		t.Fatalf("expected 4 raw tmux panes, got %d", len(panesResp.Panes))
	}
	wantCanLaunch := map[string]bool{"%10": false, "%11": true, "%12": false, "%13": false}
	for _, pv := range panesResp.Panes {
		if want, ok := wantCanLaunch[pv.PaneID]; !ok || pv.CanLaunch != want {
			t.Errorf("pane %s (fg=%s tracked=%s): CanLaunch=%v, want %v", pv.PaneID, pv.Fg, pv.TrackedSessionID, pv.CanLaunch, want)
		}
	}

	// Mutate %11 from zsh -> nvim: barePanes must drop to 0.
	sm.mu.Lock()
	sm.panes[1].ForegroundCmd = "nvim"
	sm.mu.Unlock()
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes #2: %v", err)
	}
	boot, _ = h.Bootstrap(ctx)
	if len(boot.BarePanes) != 0 {
		t.Fatalf("expected 0 bare panes when %%11 runs nvim, got %+v", boot.BarePanes)
	}

	// Mutate %11 back to -zsh: barePanes must restore to 1 with CanLaunch=true.
	sm.mu.Lock()
	sm.panes[1].ForegroundCmd = "-zsh"
	sm.mu.Unlock()
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes #3: %v", err)
	}
	boot, _ = h.Bootstrap(ctx)
	if len(boot.BarePanes) != 1 || boot.BarePanes[0].PaneID != "%11" || !boot.BarePanes[0].CanLaunch {
		t.Fatalf("expected launchable bare pane %%11 restored on -zsh, got %+v", boot.BarePanes)
	}
}

func TestReconcileScreenActivityStatusTransitions(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reconcile.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	h := New(st, "fedora")

	// 1. StatusWaiting is never overwritten by screen activity.
	waiting := protocol.AgentSession{
		ID:        "sess-wait",
		Status:    protocol.StatusWaiting,
		UpdatedAt: time.Now().UTC().Add(-20 * time.Second).Format(time.RFC3339),
	}
	if ch, idle := h.reconcileScreenActivity(&waiting, false, true); ch || idle || waiting.Status != protocol.StatusWaiting {
		t.Fatalf("StatusWaiting must not change: ch=%v idle=%v status=%s", ch, idle, waiting.Status)
	}

	// 2. StatusRunning + explicit interrupt cue after >=2s flips to StatusIdle on first tick.
	interrupted := protocol.AgentSession{
		ID:        "sess-int",
		Status:    protocol.StatusRunning,
		UpdatedAt: time.Now().UTC().Add(-3 * time.Second).Format(time.RFC3339),
	}
	if ch, idle := h.reconcileScreenActivity(&interrupted, false, true); !ch || !idle || interrupted.Status != protocol.StatusIdle {
		t.Fatalf("expected immediate idle on explicit interrupt: ch=%v idle=%v status=%s", ch, idle, interrupted.Status)
	}

	// 3. StatusRunning + quiet idle screen requires 2 consecutive ticks past 6s grace.
	quiet := protocol.AgentSession{
		ID:        "sess-quiet",
		Status:    protocol.StatusRunning,
		UpdatedAt: time.Now().UTC().Add(-8 * time.Second).Format(time.RFC3339),
	}
	if ch, idle := h.reconcileScreenActivity(&quiet, false, false); ch || idle || quiet.Status != protocol.StatusRunning {
		t.Fatalf("expected 1st quiet tick to keep running: ch=%v idle=%v status=%s", ch, idle, quiet.Status)
	}
	if ch, idle := h.reconcileScreenActivity(&quiet, false, false); !ch || !idle || quiet.Status != protocol.StatusIdle {
		t.Fatalf("expected 2nd quiet tick to flip to idle: ch=%v idle=%v status=%s", ch, idle, quiet.Status)
	}

	// 4. StatusIdle + busy spinner flips to StatusRunning.
	if ch, idle := h.reconcileScreenActivity(&quiet, true, false); !ch || idle || quiet.Status != protocol.StatusRunning {
		t.Fatalf("expected busy screen to flip idle->running: ch=%v idle=%v status=%s", ch, idle, quiet.Status)
	}
}

func TestAgyAskQuestionSubmitAndTerminalAutoResolve(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "askq.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sm := &spyMux{
		panes: []mux.PaneInfo{
			{ID: "%2", Session: "ios", Window: 1, Index: 1, ForegroundCmd: "agy", Cwd: "/tmp/ios"},
		},
	}
	sm.captureFn = func(_ string, _ int, _ bool) (string, error) {
		sm.mu.Lock()
		sent := append([]string(nil), sm.sentKeys...)
		sm.mu.Unlock()
		for _, k := range sent {
			if strings.HasSuffix(k, ":Enter") {
				return "? 选项卡片渲染怎么样？\n> 渲染完美\n⢿  Working...", nil
			}
		}
		return "? 选项卡片渲染怎么样？\n1. 渲染完美\n2. 还要微调\nEsc to skip", nil
	}
	h := New(st, "fedora")
	h.questionTimings = questionAnswerTimings{
		keyDelay:        time.Millisecond,
		questionDelay:   time.Millisecond,
		otherInputDelay: time.Millisecond,
		verifyDelay:     time.Millisecond,
		escapeDelay:     time.Millisecond,
		escapeSettle:    time.Millisecond,
	}
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes: %v", err)
	}
	boot, _ := h.Bootstrap(ctx)
	sid := boot.Sessions[0].ID
	yes := true
	if _, err := h.PatchSession(ctx, sid, protocol.PatchSessionRequest{Attached: &yes}); err != nil {
		t.Fatalf("PatchSession attach: %v", err)
	}

	qs := []protocol.PromptQuestion{
		{
			ID:       "q1",
			Question: "选项卡片渲染怎么样？",
			Options: []protocol.PromptQuestionOption{
				{ID: "opt-1", Label: "渲染完美"},
				{ID: "opt-2", Label: "还要微调"},
			},
		},
	}

	// 1. Live question entry creates PendingQuestion + StatusWaiting + TimelineQuestion.
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "选项卡片渲染怎么样？", Questions: qs}})
	boot, _ = h.Bootstrap(ctx)
	if len(boot.PendingQuestions) != 1 || boot.PendingQuestions[0].Status != protocol.QuestionPending {
		t.Fatalf("expected 1 pending question, got %+v", boot.PendingQuestions)
	}
	askID := boot.PendingQuestions[0].AskID
	if boot.Sessions[0].Status != protocol.StatusWaiting {
		t.Fatalf("expected session status=waiting, got %s", boot.Sessions[0].Status)
	}

	// 2. SubmitAnswer uses native mode by default: sends Enter for option index 0 (no Escape / fallback text) and updates Timeline status.
	ansResp, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID: askID,
		Answers: map[string]protocol.QuestionAnswer{
			"q1": {SelectedIDs: []string{"opt-1"}},
		},
	})
	if err != nil {
		t.Fatalf("SubmitAnswer: %v", err)
	}
	if ansResp.Question.Status != protocol.QuestionSubmitted || ansResp.Session.Status != protocol.StatusRunning {
		t.Fatalf("unexpected SubmitAnswer result: %+v", ansResp)
	}
	sm.mu.Lock()
	gotKeys := append([]string(nil), sm.sentKeys...)
	gotText := append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if strings.Join(gotKeys, ",") != "%2:Enter" {
		t.Fatalf("expected native Enter only for option 0, got keys=%v", gotKeys)
	}
	if len(gotText) != 0 {
		t.Fatalf("expected no fallback text when native succeeded, got text=%v", gotText)
	}
	tl, err := h.Timeline(ctx, sid, "", 20)
	if err != nil {
		t.Fatalf("Timeline: %v", err)
	}
	foundSubmitted := false
	for _, it := range tl.Items {
		if it.Type == protocol.TimelineQuestion && it.Question != nil && it.Question.AskID == askID {
			if it.Question.Status != protocol.QuestionSubmitted {
				t.Fatalf("expected timeline question refreshed to submitted, got %s", it.Question.Status)
			}
			foundSubmitted = true
		}
	}
	if !foundSubmitted {
		t.Fatalf("expected submitted question in timeline: %+v", tl.Items)
	}

	// 3. Second question answered in terminal -> tool_result auto-resolves to QuestionResolvedTerminal.
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "第二题", Questions: qs}})
	boot, _ = h.Bootstrap(ctx)
	if len(boot.PendingQuestions) != 1 {
		t.Fatalf("expected 1 pending question for round 2, got %+v", boot.PendingQuestions)
	}
	askID2 := boot.PendingQuestions[0].AskID
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "tool_result", Text: "A1: 渲染完美"}})

	boot, _ = h.Bootstrap(ctx)
	if len(boot.PendingQuestions) != 0 {
		t.Fatalf("expected 0 pending questions after terminal tool_result, got %+v", boot.PendingQuestions)
	}
	q2, err := st.GetQuestion(ctx, askID2)
	if err != nil || q2.Status != protocol.QuestionResolvedTerminal {
		t.Fatalf("expected q2 status=resolved_terminal, got %+v err=%v", q2, err)
	}
	tl2, _ := h.Timeline(ctx, sid, "", 20)
	foundResolved := false
	for _, it := range tl2.Items {
		if it.Type == protocol.TimelineQuestion && it.Question != nil && it.Question.AskID == askID2 && it.Question.Status == protocol.QuestionResolvedTerminal {
			foundResolved = true
		}
	}
	if !foundResolved {
		t.Fatalf("expected timeline q2 refreshed to resolved_terminal")
	}
}

func fastQuestionTimings() questionAnswerTimings {
	return questionAnswerTimings{
		keyDelay:        time.Millisecond,
		questionDelay:   time.Millisecond,
		otherInputDelay: time.Millisecond,
		verifyDelay:     time.Millisecond,
		escapeDelay:     time.Millisecond,
		escapeSettle:    time.Millisecond,
	}
}

func newQuestionTestHub(t *testing.T, prov protocol.ProviderID, cmd string) (*Hub, *spyMux, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "qtest.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sm := &spyMux{
		panes: []mux.PaneInfo{
			{ID: "%2", Session: "ios", Window: 1, Index: 1, ForegroundCmd: cmd, Cwd: "/tmp/ios"},
		},
	}
	h := New(st, "fedora")
	h.questionTimings = fastQuestionTimings()
	h.SetMux(sm)
	h.SetProviders(builtins.DefaultRegistry())

	sess := protocol.AgentSession{
		ID:        "sess-fedora-2",
		Title:     "qtest",
		Provider:  prov,
		MachineID: "fedora",
		PaneID:    "%2",
		Status:    protocol.StatusIdle,
		Attached:  true,
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, sess); err != nil {
		t.Fatalf("upsert session: %v", err)
	}
	return h, sm, sess.ID
}

func TestQuestionAnswerNativeSingleMultiAndCustomOther(t *testing.T) {
	ctx := context.Background()
	h, sm, sid := newQuestionTestHub(t, protocol.ProviderAgy, "agy")

	resetSpy := func(openScreen, closedScreen string, closeAfterKeys int) {
		sm.mu.Lock()
		sm.sentKeys = nil
		sm.sentText = nil
		sm.captureFn = func(_ string, _ int, _ bool) (string, error) {
			sm.mu.Lock()
			n := len(sm.sentKeys)
			sm.mu.Unlock()
			if n >= closeAfterKeys {
				return closedScreen, nil
			}
			return openScreen, nil
		}
		sm.mu.Unlock()
	}

	// 1. Single-select option index 1 -> Down, Enter (no Escape, no fallback text).
	qSingle := []protocol.PromptQuestion{{
		ID:       "q1",
		Question: "选择方案",
		Options: []protocol.PromptQuestionOption{
			{ID: "a", Label: "方案A"},
			{ID: "b", Label: "方案B"},
		},
	}}
	resetSpy("? 选择方案\n1. 方案A\n2. 方案B\nEsc to skip", "? 选择方案\n> 方案B\n⢿  Working...", 2)
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "选择方案", Questions: qSingle}})
	boot, _ := h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID:   boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{"q1": {SelectedIDs: []string{"b"}}},
	}); err != nil {
		t.Fatalf("SubmitAnswer single: %v", err)
	}
	sm.mu.Lock()
	gotKeys := strings.Join(sm.sentKeys, ",")
	gotText := append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if gotKeys != "%2:Down,%2:Enter" {
		t.Fatalf("single-select expected Down,Enter, got %s", gotKeys)
	}
	if len(gotText) != 0 {
		t.Fatalf("single-select expected no text, got %v", gotText)
	}

	// 2. Multi-select unsorted [c, a] -> sorted indices [0, 2] -> Space, Down, Down, Space, Enter.
	qMulti := []protocol.PromptQuestion{{
		ID:          "q1",
		Question:    "多选功能",
		MultiSelect: true,
		Options: []protocol.PromptQuestionOption{
			{ID: "a", Label: "功能A"},
			{ID: "b", Label: "功能B"},
			{ID: "c", Label: "功能C"},
		},
	}}
	resetSpy("? 多选功能\n[ ] 功能A\n[ ] 功能B\n[ ] 功能C\nSpace to toggle", "? 多选功能\n> 功能A, 功能C\n⢿  Working...", 5)
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "多选功能", Questions: qMulti}})
	boot, _ = h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID:   boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{"q1": {SelectedIDs: []string{"c", "a"}}},
	}); err != nil {
		t.Fatalf("SubmitAnswer multi: %v", err)
	}
	sm.mu.Lock()
	gotKeys = strings.Join(sm.sentKeys, ",")
	gotText = append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if gotKeys != "%2:Space,%2:Down,%2:Down,%2:Space,%2:Enter" {
		t.Fatalf("multi-select expected Space,Down,Down,Space,Enter, got %s", gotKeys)
	}
	if len(gotText) != 0 {
		t.Fatalf("multi-select expected no fallback text, got %v", gotText)
	}

	// 3. Single-select custom Other (2 preset options) -> Down, Down, Enter + text "自定义方案", no Escape.
	resetSpy("? 选择方案\n1. 方案A\n2. 方案B\n3. Other\nEsc to skip", "? 选择方案\n> 自定义方案\n⢿  Working...", 3)
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "选择方案", Questions: qSingle}})
	boot, _ = h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID:   boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{"q1": {CustomText: "自定义方案"}},
	}); err != nil {
		t.Fatalf("SubmitAnswer custom Other: %v", err)
	}
	sm.mu.Lock()
	gotKeys = strings.Join(sm.sentKeys, ",")
	gotText = append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if gotKeys != "%2:Down,%2:Down,%2:Enter" {
		t.Fatalf("custom Other expected Down,Down,Enter, got %s", gotKeys)
	}
	if len(gotText) != 1 || gotText[0] != "%2:自定义方案" {
		t.Fatalf("custom Other expected text %%2:自定义方案, got %v", gotText)
	}

	// 4. Multi-question (2 questions) -> Q1 keys then Q2 keys without Escape.
	qPair := []protocol.PromptQuestion{
		{
			ID:       "q1",
			Question: "第一题",
			Options: []protocol.PromptQuestionOption{
				{ID: "1a", Label: "一A"},
				{ID: "1b", Label: "一B"},
			},
		},
		{
			ID:       "q2",
			Question: "第二题",
			Options: []protocol.PromptQuestionOption{
				{ID: "2a", Label: "二A"},
				{ID: "2b", Label: "二B"},
			},
		},
	}
	resetSpy("? 第一题\n1. 一A\n2. 一B\nEsc to skip", "? 第二题\n> 二A\n⢿  Working...", 3)
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "两题", Questions: qPair}})
	boot, _ = h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID: boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{
			"q1": {SelectedIDs: []string{"1b"}},
			"q2": {SelectedIDs: []string{"2a"}},
		},
	}); err != nil {
		t.Fatalf("SubmitAnswer multi-question: %v", err)
	}
	sm.mu.Lock()
	gotKeys = strings.Join(sm.sentKeys, ",")
	gotText = append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if gotKeys != "%2:Down,%2:Enter,%2:Enter" {
		t.Fatalf("multi-question expected Down,Enter,Enter, got %s", gotKeys)
	}
	if len(gotText) != 0 {
		t.Fatalf("multi-question expected no fallback text, got %v", gotText)
	}
}

func TestQuestionAnswerNativeVerifyFailureAutoFallback(t *testing.T) {
	ctx := context.Background()
	h, sm, sid := newQuestionTestHub(t, protocol.ProviderAgy, "agy")

	qs := []protocol.PromptQuestion{{
		ID:       "q1",
		Question: "请选择",
		Options: []protocol.PromptQuestionOption{
			{ID: "a", Label: "选项A"},
			{ID: "b", Label: "选项B"},
		},
	}}

	// Subcase A: captureFn keeps returning open menu ("Esc to skip") -> auto-fallback to Escape + structured text.
	sm.mu.Lock()
	sm.captureFn = func(_ string, _ int, _ bool) (string, error) {
		return "? 请选择\n1. 选项A\n2. 选项B\nEsc to skip", nil
	}
	sm.mu.Unlock()

	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "请选择", Questions: qs}})
	boot, _ := h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID:   boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{"q1": {SelectedIDs: []string{"b"}}},
	}); err != nil {
		t.Fatalf("SubmitAnswer verify-fail: %v", err)
	}
	sm.mu.Lock()
	gotKeys := strings.Join(sm.sentKeys, ",")
	gotText := append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if !strings.HasPrefix(gotKeys, "%2:Down,%2:Enter") || !strings.Contains(gotKeys, "%2:Escape") {
		t.Fatalf("expected native keys followed by Escape fallback, got keys=%s", gotKeys)
	}
	if len(gotText) == 0 || !strings.Contains(gotText[len(gotText)-1], "选项B") {
		t.Fatalf("expected fallback structured text containing '选项B', got %v", gotText)
	}

	// Subcase B: unchanged screen with "Esc to cancel" footer (regression test for DetectScreenActivity pitfall).
	sm.mu.Lock()
	sm.sentKeys = nil
	sm.sentText = nil
	sm.captureFn = func(_ string, _ int, _ bool) (string, error) {
		return "? 请选择\n1. 选项A\n2. 选项B\nEsc to cancel", nil
	}
	sm.mu.Unlock()

	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "请选择", Questions: qs}})
	boot, _ = h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID:   boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{"q1": {SelectedIDs: []string{"a"}}},
	}); err != nil {
		t.Fatalf("SubmitAnswer esc-to-cancel: %v", err)
	}
	sm.mu.Lock()
	gotKeys = strings.Join(sm.sentKeys, ",")
	gotText = append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if !strings.Contains(gotKeys, "%2:Escape") {
		t.Fatalf("expected Escape fallback when screen stays on 'Esc to cancel' dialog, got keys=%s", gotKeys)
	}
	if len(gotText) == 0 || !strings.Contains(gotText[len(gotText)-1], "选项A") {
		t.Fatalf("expected fallback text containing '选项A', got %v", gotText)
	}

	// Subcase C: preset selection + custom note -> skips native keys directly and uses Escape + text.
	sm.mu.Lock()
	sm.sentKeys = nil
	sm.sentText = nil
	sm.captureFn = nil
	sm.mu.Unlock()

	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "请选择", Questions: qs}})
	boot, _ = h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID: boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{
			"q1": {SelectedIDs: []string{"b"}, CustomText: "顺便加日志"},
		},
	}); err != nil {
		t.Fatalf("SubmitAnswer preset+note: %v", err)
	}
	sm.mu.Lock()
	gotKeys = strings.Join(sm.sentKeys, ",")
	gotText = append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if strings.Contains(gotKeys, "Down") || strings.Contains(gotKeys, "Space") || !strings.Contains(gotKeys, "%2:Escape") {
		t.Fatalf("expected direct Escape fallback without Down/Space for preset+customNote, got keys=%s", gotKeys)
	}
	if len(gotText) == 0 || !strings.Contains(gotText[len(gotText)-1], "选项B") || !strings.Contains(gotText[len(gotText)-1], "顺便加日志") {
		t.Fatalf("expected structured text with both option and custom note, got %v", gotText)
	}
}

func TestQuestionAnswerExplicitEscapeMode(t *testing.T) {
	ctx := context.Background()
	h, sm, sid := newQuestionTestHub(t, protocol.ProviderAgy, "agy")
	h.SetQuestionAnswerMode(config.QuestionAnswerModeEscape)

	qs := []protocol.PromptQuestion{{
		ID:       "q1",
		Question: "请选择",
		Options: []protocol.PromptQuestionOption{
			{ID: "a", Label: "选项A"},
			{ID: "b", Label: "选项B"},
		},
	}}
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{Role: "question", Text: "请选择", Questions: qs}})
	boot, _ := h.Bootstrap(ctx)
	if _, err := h.SubmitAnswer(ctx, sid, protocol.AnswerRequest{
		AskID:   boot.PendingQuestions[0].AskID,
		Answers: map[string]protocol.QuestionAnswer{"q1": {SelectedIDs: []string{"b"}}},
	}); err != nil {
		t.Fatalf("SubmitAnswer escape mode: %v", err)
	}

	sm.mu.Lock()
	gotKeys := strings.Join(sm.sentKeys, ",")
	gotText := append([]string(nil), sm.sentText...)
	sm.mu.Unlock()
	if gotKeys != "%2:Escape" {
		t.Fatalf("expected only Escape in escape mode, got keys=%s", gotKeys)
	}
	if len(gotText) != 1 || !strings.Contains(gotText[0], "选项B") {
		t.Fatalf("expected structured answer containing '选项B', got %v", gotText)
	}
}

func TestBackgroundTasksLiveUpsertAndTUICalibration(t *testing.T) {
	ctx := context.Background()
	h, sm, sid := newQuestionTestHub(t, protocol.ProviderAgy, "agy")

	_, evCh, unsub := h.SubscribeEvents()
	defer unsub()

	drainUpserts := func() []protocol.AgentSession {
		var out []protocol.AgentSession
		for {
			select {
			case ev := <-evCh:
				if ev.Type != protocol.EventSessionUpsert {
					continue
				}
				var payload struct {
					Session protocol.AgentSession `json:"session"`
				}
				if json.Unmarshal(ev.Payload, &payload) == nil && payload.Session.ID == sid {
					out = append(out, payload.Session)
				}
			default:
				return out
			}
		}
	}

	// 1. Live transcript start event via HandleChatEntries updates Bootstrap and emits session.upsert.
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{
		{
			Role:      "tool",
			Text:      "run_command(pnpm dev)",
			ToolLabel: "run_command(pnpm dev)",
			BackgroundEvents: []provider.BackgroundTaskEvent{{
				Action:   provider.BgActionPendingCall,
				Kind:     protocol.BackgroundTaskShell,
				Title:    "Start dev server",
				Subtitle: "pnpm dev",
				TS:       "2026-12-18T12:00:00Z",
			}},
		},
		{
			Role: "tool_result",
			Text: "Tool is running as a background task",
			BackgroundEvents: []provider.BackgroundTaskEvent{{
				Action:  provider.BgActionStart,
				ID:      "conv-1/task-1",
				Kind:    protocol.BackgroundTaskShell,
				Status:  protocol.BackgroundTaskRunning,
				LogPath: "/tmp/task-1.log",
				TS:      "2026-12-18T12:00:01Z",
			}},
		},
	})

	boot, err := h.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if len(boot.Sessions) != 1 || len(boot.Sessions[0].BackgroundTasks) != 1 {
		t.Fatalf("expected 1 background task in bootstrap, got %+v", boot.Sessions)
	}
	if got := boot.Sessions[0].BackgroundTasks[0]; got.ID != "conv-1/task-1" || got.Title != "Start dev server" || got.Status != protocol.BackgroundTaskRunning || got.LogPath != "/tmp/task-1.log" {
		t.Fatalf("unexpected running background task: %+v", got)
	}
	upserts := drainUpserts()
	if len(upserts) == 0 || len(upserts[len(upserts)-1].BackgroundTasks) != 1 {
		t.Fatalf("expected session.upsert carrying backgroundTasks, got %+v", upserts)
	}

	// Set session idle with a known preview to verify silent bg_event finish does NOT clobber Status/Preview.
	sess, _ := h.store.GetSession(ctx, sid)
	sess.Status = protocol.StatusIdle
	sess.Preview = "等待下一条指令"
	_ = h.store.UpsertSession(ctx, sess)

	// 2. Silent bg_event finish emits session.upsert while preserving Status=idle and Preview.
	h.HandleChatEntries(ctx, sid, []provider.ChatEntry{{
		Role: "bg_event",
		TS:   "2026-12-18T12:00:12Z",
		BackgroundEvents: []provider.BackgroundTaskEvent{{
			Action: provider.BgActionFinish,
			ID:     "conv-1/task-1",
			Kind:   protocol.BackgroundTaskShell,
			Status: protocol.BackgroundTaskDone,
			Detail: "exit 0 · 11s",
			TS:     "2026-12-18T12:00:12Z",
		}},
	}})
	upserts = drainUpserts()
	if len(upserts) != 1 {
		t.Fatalf("expected 1 session.upsert for silent bg_event finish, got %d", len(upserts))
	}
	if upserts[0].Status != protocol.StatusIdle || upserts[0].Preview != "等待下一条指令" {
		t.Fatalf("silent bg_event must preserve Status & Preview, got status=%s preview=%q", upserts[0].Status, upserts[0].Preview)
	}
	if len(upserts[0].BackgroundTasks) != 1 || upserts[0].BackgroundTasks[0].Status != protocol.BackgroundTaskDone || upserts[0].BackgroundTasks[0].Detail != "exit 0 · 11s" {
		t.Fatalf("expected finished background task in upsert, got %+v", upserts[0].BackgroundTasks)
	}

	// 3. TUI screen backfill via SyncLocalPanes adds tui-shell-1 + tui-subagent-1 and emits session.upsert once (no churn on repeat).
	sm.mu.Lock()
	sm.captureFn = func(string, int, bool) (string, error) {
		return "────────────────────────────────────────────────────────────\n>\n────────────────────────────────────────────────────────────\n  ● [02:41:19] python3 -m http.server 5179 running\n  1 subagent\n────────────────────────────────────────────────────────────\nOrchestrator (Neon) │ ctx 34%\n", nil
	}
	sm.mu.Unlock()

	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes backfill: %v", err)
	}
	upserts = drainUpserts()
	if len(upserts) != 1 {
		t.Fatalf("expected 1 session.upsert after TUI backfill, got %d", len(upserts))
	}
	if len(upserts[0].BackgroundTasks) != 3 {
		t.Fatalf("expected 2 TUI running + 1 finished = 3 items, got %+v", upserts[0].BackgroundTasks)
	}

	// Repeating SyncLocalPanes with identical TUI screen must NOT emit another session.upsert.
	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes repeat: %v", err)
	}
	if repeatUpserts := drainUpserts(); len(repeatUpserts) != 0 {
		t.Fatalf("expected 0 session.upsert on identical TUI screen, got %d", len(repeatUpserts))
	}

	// 4. Screen clears to idle -> TUI placeholders vanish immediately and emit session.upsert.
	sm.mu.Lock()
	sm.captureFn = func(string, int, bool) (string, error) {
		return "────────────────────────────────────────────────────────────\n>\n────────────────────────────────────────────────────────────\nOrchestrator (Neon) │ ctx 34%\n", nil
	}
	sm.mu.Unlock()

	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes clear: %v", err)
	}
	upserts = drainUpserts()
	if len(upserts) != 1 {
		t.Fatalf("expected 1 session.upsert when TUI placeholders cleared, got %d", len(upserts))
	}
	if len(upserts[0].BackgroundTasks) != 1 || upserts[0].BackgroundTasks[0].ID != "conv-1/task-1" {
		t.Fatalf("expected only finished transcript task remaining, got %+v", upserts[0].BackgroundTasks)
	}
}

func TestBootstrapFiltersOfflineRemoteNodeSessions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	bridge := cluster.NewHubBridge("secret")
	defer bridge.Close()
	h.SetCluster(bridge)

	// Persist one local session and one stale session from an offline remote node "mbp".
	localSess := protocol.AgentSession{
		ID:        "sess-fedora-1",
		Title:     "local",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%1",
		Status:    protocol.StatusIdle,
		UpdatedAt: nowUTC(),
		Queue:     []protocol.QueuedPrompt{},
	}
	remoteSess := protocol.AgentSession{
		ID:        "sess-mbp-575",
		Title:     "stale-remote",
		Provider:  protocol.ProviderAgy,
		MachineID: "mbp",
		PaneID:    "%575",
		Status:    protocol.StatusIdle,
		UpdatedAt: nowUTC(),
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, localSess); err != nil {
		t.Fatalf("upsert local: %v", err)
	}
	if err := st.UpsertSession(ctx, remoteSess); err != nil {
		t.Fatalf("upsert remote: %v", err)
	}
	_ = st.UpsertApproval(ctx, protocol.PendingApproval{
		PermID:    "perm-stale",
		SessionID: "sess-mbp-575",
		Status:    protocol.ApprovalPending,
		CreatedAt: nowUTC(),
	})
	_ = st.UpsertQuestion(ctx, protocol.PendingQuestion{
		AskID:     "ask-stale",
		SessionID: "sess-mbp-575",
		Status:    protocol.QuestionPending,
		CreatedAt: nowUTC(),
	})
	h.mu.Lock()
	h.barePanes["mbp:%2"] = protocol.BarePane{ID: "mbp:%2", MachineID: "mbp", PaneID: "%2", Proc: "zsh", CanLaunch: true}
	h.barePanes["fedora:%3"] = protocol.BarePane{ID: "fedora:%3", MachineID: "fedora", PaneID: "%3", Proc: "zsh", CanLaunch: true}
	h.mu.Unlock()

	boot, err := h.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if len(boot.Sessions) != 1 || boot.Sessions[0].ID != "sess-fedora-1" {
		t.Fatalf("expected only local session in bootstrap, got %+v", boot.Sessions)
	}
	if len(boot.PendingApprovals) != 0 {
		t.Fatalf("expected offline remote approval to be filtered, got %+v", boot.PendingApprovals)
	}
	if len(boot.PendingQuestions) != 0 {
		t.Fatalf("expected offline remote question to be filtered, got %+v", boot.PendingQuestions)
	}
	if len(boot.BarePanes) != 1 || boot.BarePanes[0].ID != "fedora:%3" {
		t.Fatalf("expected only local bare pane in bootstrap, got %+v", boot.BarePanes)
	}
	// OnNodeDisconnected clears cached bare panes for the disconnected node.
	h.mu.Lock()
	h.barePanes["mbp:%9"] = protocol.BarePane{ID: "mbp:%9", MachineID: "mbp", PaneID: "%9", Proc: "zsh", CanLaunch: true}
	h.mu.Unlock()
	bridge.OnNodeDisconnected("mbp")
	h.mu.RLock()
	_, stillExists := h.barePanes["mbp:%9"]
	h.mu.RUnlock()
	if stillExists {
		t.Fatalf("expected OnNodeDisconnected to clear remote bare panes")
	}
}

func TestSyncLocalPanesReapsAllWhenEmpty(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sm := &spyMux{panes: []mux.PaneInfo{}}
	reg := builtins.DefaultRegistry()
	h.SetMux(sm)
	h.SetProviders(reg)

	stale := protocol.AgentSession{
		ID:        "sess-fedora-9",
		Title:     "old-session",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%9",
		Status:    protocol.StatusIdle,
		UpdatedAt: nowUTC(),
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, stale); err != nil {
		t.Fatalf("upsert stale: %v", err)
	}

	_, evCh, cancel := h.SubscribeEvents()
	defer cancel()

	if err := h.SyncLocalPanes(ctx); err != nil {
		t.Fatalf("SyncLocalPanes: %v", err)
	}
	remaining, err := st.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected stale local session to be reaped when ListPanes is empty, got %+v", remaining)
	}
	select {
	case ev := <-evCh:
		if ev.Type != protocol.EventSessionRemove || ev.SessionID != "sess-fedora-9" {
			t.Fatalf("expected session.remove for sess-fedora-9, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for session.remove event")
	}
}

func TestReconcileMachineBootPurgesStaleSessionsOnReboot(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sLocal := protocol.AgentSession{
		ID:        "sess-fedora-0",
		Title:     "old-title",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		PaneID:    "%0",
		Attached:  true,
		Pinned:    true,
		Status:    protocol.StatusIdle,
		UpdatedAt: nowUTC(),
		Queue:     []protocol.QueuedPrompt{{ID: "q1", Text: "old queued", CreatedAt: nowUTC()}},
	}
	sOther := protocol.AgentSession{
		ID:        "sess-mini-0",
		Title:     "mini-live",
		Provider:  protocol.ProviderAgy,
		MachineID: "mini",
		PaneID:    "%0",
		Status:    protocol.StatusIdle,
		UpdatedAt: nowUTC(),
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, sLocal); err != nil {
		t.Fatalf("upsert local: %v", err)
	}
	if err := st.UpsertSession(ctx, sOther); err != nil {
		t.Fatalf("upsert other: %v", err)
	}
	h.mu.Lock()
	h.barePanes["fedora:%1"] = protocol.BarePane{ID: "fedora:%1", MachineID: "fedora", PaneID: "%1", Proc: "zsh", CanLaunch: true}
	h.barePanes["mini:%1"] = protocol.BarePane{ID: "mini:%1", MachineID: "mini", PaneID: "%1", Proc: "zsh", CanLaunch: true}
	h.mu.Unlock()

	_, evCh, cancel := h.SubscribeEvents()
	defer cancel()

	// 1. First boot ID seen (upgrade case): record without deleting existing sessions.
	h.reconcileMachineBoot(ctx, "fedora", "boot-old")
	if got, err := st.GetMeta(ctx, "boot_id:fedora"); err != nil || got != "boot-old" {
		t.Fatalf("expected boot_id:fedora=boot-old, got %q err=%v", got, err)
	}
	if _, err := st.GetSession(ctx, "sess-fedora-0"); err != nil {
		t.Fatalf("first boot ID observation must not wipe existing session: %v", err)
	}

	// 2. Same boot ID: no-op.
	h.reconcileMachineBoot(ctx, "fedora", "boot-old")
	if _, err := st.GetSession(ctx, "sess-fedora-0"); err != nil {
		t.Fatalf("unchanged boot ID must not wipe existing session: %v", err)
	}

	// 3. Reboot detected (boot-old -> boot-new): purge only fedora sessions & bare panes, emit session.remove.
	h.reconcileMachineBoot(ctx, "fedora", "boot-new")
	if _, err := st.GetSession(ctx, "sess-fedora-0"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected sess-fedora-0 to be purged on boot change, got err=%v", err)
	}
	if _, err := st.GetSession(ctx, "sess-mini-0"); err != nil {
		t.Fatalf("expected other machine session sess-mini-0 to remain intact, got err=%v", err)
	}
	h.mu.RLock()
	_, hasFedoraBare := h.barePanes["fedora:%1"]
	_, hasMiniBare := h.barePanes["mini:%1"]
	h.mu.RUnlock()
	if hasFedoraBare || !hasMiniBare {
		t.Fatalf("expected only fedora bare pane cleared, got fedora=%v mini=%v", hasFedoraBare, hasMiniBare)
	}
	if got, err := st.GetMeta(ctx, "boot_id:fedora"); err != nil || got != "boot-new" {
		t.Fatalf("expected boot_id:fedora updated to boot-new, got %q err=%v", got, err)
	}
	select {
	case ev := <-evCh:
		if ev.Type != protocol.EventSessionRemove || ev.SessionID != "sess-fedora-0" {
			t.Fatalf("expected session.remove for sess-fedora-0, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for session.remove on reboot")
	}
}

func TestClientStateBackgroundReceivesAPNs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := New(st, "fedora")
	sess := protocol.AgentSession{
		ID:        "sess-bg-1",
		Title:     "bg-test",
		Provider:  protocol.ProviderClaude,
		MachineID: "fedora",
		PaneID:    "%1",
		Attached:  true,
		Status:    protocol.StatusRunning,
		UpdatedAt: nowUTC(),
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, sess); err != nil {
		t.Fatalf("upsert session: %v", err)
	}
	_, _ = st.UpsertDevice(ctx, protocol.APNsDeviceRegistration{
		DeviceID:    "iphone-bg",
		APNsToken:   "tok-bg",
		Environment: "production",
	})

	alertCh := make(chan []string, 4)
	h.SetNotifier(&liveActivityAnd410Notifier{
		laHitCh:    make(chan struct{}, 4),
		alertHitCh: make(chan struct{}, 4),
		nextAlertFn: func(devices []protocol.APNsDeviceRegistration, _ push.Notification) error {
			ids := make([]string, len(devices))
			for i, d := range devices {
				ids[i] = d.DeviceID
			}
			alertCh <- ids
			return nil
		},
	})

	subID, _, cancel := h.SubscribeEventsWithDevice("iphone-bg")
	defer cancel()

	// 1. Default (foreground): must skip APNs.
	h.notifyAsync(ctx, sess, push.Notification{Category: push.CategoryTurnDone, SessionID: sess.ID, Title: "t1", Body: "b1"})
	select {
	case ids := <-alertCh:
		t.Fatalf("expected foreground WS client to skip APNs, got %v", ids)
	case <-time.After(150 * time.Millisecond):
	}

	// 2. Background: WS stays open, APNs must be delivered immediately.
	h.SetClientState(subID, "background")
	if got := h.OnlineDeviceIDs(); len(got) != 0 {
		t.Fatalf("expected background client excluded from OnlineDeviceIDs, got %v", got)
	}
	h.notifyAsync(ctx, sess, push.Notification{Category: push.CategoryTurnDone, SessionID: sess.ID, Title: "t2", Body: "b2"})
	select {
	case ids := <-alertCh:
		if len(ids) != 1 || ids[0] != "iphone-bg" {
			t.Fatalf("expected iphone-bg to receive APNs in background, got %v", ids)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for APNs while client is in background")
	}

	// 3. Back to foreground: APNs must be skipped again.
	h.SetClientState(subID, "foreground")
	if got := h.OnlineDeviceIDs(); len(got) != 1 || got[0] != "iphone-bg" {
		t.Fatalf("expected foreground client back in OnlineDeviceIDs, got %v", got)
	}
	h.notifyAsync(ctx, sess, push.Notification{Category: push.CategoryTurnDone, SessionID: sess.ID, Title: "t3", Body: "b3"})
	select {
	case ids := <-alertCh:
		t.Fatalf("expected foreground WS client to skip APNs after resume, got %v", ids)
	case <-time.After(150 * time.Millisecond):
	}
}
