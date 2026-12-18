package hub

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/store"
)

func newTestHub(t *testing.T) *Hub {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := New(st, "fedora")
	if err := h.SeedDemoData(context.Background()); err != nil {
		t.Fatalf("seed demo: %v", err)
	}
	return h
}

func TestDemoBootstrapAndLiveBroadcast(t *testing.T) {
	ctx := context.Background()
	h := newTestHub(t)

	boot, err := h.Bootstrap(ctx)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if len(boot.Machines) != 3 || len(boot.Sessions) != 4 || len(boot.PendingApprovals) != 1 || len(boot.PendingQuestions) != 1 {
		t.Fatalf("unexpected demo bootstrap counts: machines=%d sessions=%d approvals=%d questions=%d",
			len(boot.Machines), len(boot.Sessions), len(boot.PendingApprovals), len(boot.PendingQuestions))
	}

	_, evCh, cancel := h.SubscribeEvents()
	defer cancel()

	// Send prompt to running session with delivery=auto -> queued.
	resp, err := h.SendPrompt(ctx, "sess-agy", protocol.PromptRequest{Text: "check tests", Delivery: protocol.DeliveryAuto})
	if err != nil {
		t.Fatalf("send prompt auto: %v", err)
	}
	if resp.DeliveryApplied != "queued" || resp.QueuedItem == nil || len(resp.Session.Queue) != 2 {
		t.Fatalf("expected queued prompt, got %+v", resp)
	}

	select {
	case ev := <-evCh:
		if ev.Type != protocol.EventSessionUpsert || ev.SessionID != "sess-agy" || ev.Seq <= 0 {
			t.Fatalf("unexpected live event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for live event")
	}

	// Cut-in prompt should append timeline item immediately.
	resp2, err := h.SendPrompt(ctx, "sess-agy", protocol.PromptRequest{Text: "urgent fix", Delivery: protocol.DeliveryCutIn})
	if err != nil {
		t.Fatalf("send prompt cut_in: %v", err)
	}
	if resp2.DeliveryApplied != "cut_in" || resp2.Session.Preview != "urgent fix" {
		t.Fatalf("unexpected cut_in response: %+v", resp2)
	}
}

func TestApprovalQuestionAndModelSwitch(t *testing.T) {
	ctx := context.Background()
	h := newTestHub(t)

	apResp, err := h.ResolveApproval(ctx, "sess-claude", protocol.ApproveRequest{PermID: "perm-01", Decision: "allow"})
	if err != nil {
		t.Fatalf("resolve approval: %v", err)
	}
	if apResp.Approval.Status != protocol.ApprovalApproved || apResp.Session.Status != protocol.StatusRunning {
		t.Fatalf("unexpected approval result: %+v", apResp)
	}

	qResp, err := h.SubmitAnswer(ctx, "sess-pi", protocol.AnswerRequest{
		AskID: "ask-01",
		Answers: map[string]protocol.QuestionAnswer{
			"q1": {SelectedIDs: []string{"strict"}},
		},
	})
	if err != nil {
		t.Fatalf("submit answer: %v", err)
	}
	if qResp.Question.Status != protocol.QuestionSubmitted || qResp.Session.Status != protocol.StatusRunning {
		t.Fatalf("unexpected answer result: %+v", qResp)
	}

	mResp, err := h.SwitchModel(ctx, "sess-agy", protocol.SwitchModelRequest{ModelID: "gemini-4-carbon", Effort: "medium"})
	if err != nil {
		t.Fatalf("switch model: %v", err)
	}
	if mResp.Session.ModelID != "gemini-4-carbon" || mResp.Session.Effort != "medium" || mResp.Catalog.CurrentModelID != "gemini-4-carbon" {
		t.Fatalf("unexpected model switch: %+v", mResp)
	}

	// Terminal subscription delivers initial frame and key echo.
	_, termCh, cancelTerm := h.SubscribeTerminal("sess-agy")
	defer cancelTerm()

	select {
	case frame := <-termCh:
		if frame.Type != protocol.EventTerminalFrame || frame.Seq != 0 {
			t.Fatalf("unexpected initial terminal frame: %+v", frame)
		}
	case <-time.After(time.Second):
		t.Fatal("expected initial terminal frame")
	}
}
