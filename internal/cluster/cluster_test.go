package cluster

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider/builtins"
)

type fakeMux struct {
	mu       sync.Mutex
	panes    []mux.PaneInfo
	sentText []string
	sentKeys []string
}

func (f *fakeMux) ListPanes(_ context.Context) ([]mux.PaneInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mux.PaneInfo(nil), f.panes...), nil
}

func (f *fakeMux) CreatePane(_ context.Context, opts mux.CreatePaneOpts) (mux.PaneInfo, error) {
	p := mux.PaneInfo{ID: "%99", Session: opts.Session, Cwd: opts.Cwd, Pid: 9999}
	f.mu.Lock()
	f.panes = append(f.panes, p)
	f.mu.Unlock()
	return p, nil
}

func (f *fakeMux) KillPane(_ context.Context, _ string) error { return nil }

func (f *fakeMux) SendText(_ context.Context, paneID, text string, _ time.Duration) error {
	f.mu.Lock()
	f.sentText = append(f.sentText, paneID+":"+text)
	f.mu.Unlock()
	return nil
}

func (f *fakeMux) SendKey(_ context.Context, paneID string, keys ...string) error {
	f.mu.Lock()
	f.sentKeys = append(f.sentKeys, paneID+":"+strings.Join(keys, ","))
	f.mu.Unlock()
	return nil
}

func (f *fakeMux) StreamOutput(ctx context.Context, paneID string) (<-chan mux.TerminalFrame, error) {
	ch := make(chan mux.TerminalFrame, 4)
	go func() {
		defer close(ch)
		ch <- mux.TerminalFrame{PaneID: paneID, Data: []byte("remote-term-line\n"), SeqNo: 1, TS: time.Now().UTC()}
		<-ctx.Done()
	}()
	return ch, nil
}

func TestHubBridgeAndNodeRunnerEndToEnd(t *testing.T) {
	const secret = "cluster-e2e-secret"
	const hookSecret = "node-hook-secret"

	bridge := NewHubBridge(secret)
	defer bridge.Close()

	connectedCh := make(chan NodeInfo, 2)
	hookCh := make(chan string, 2)
	termCh := make(chan string, 2)

	bridge.OnNodeConnected = func(info NodeInfo) {
		connectedCh <- info
	}
	bridge.OnHook = func(nodeID string, prov protocol.ProviderID, payload map[string]any) {
		hookCh <- nodeID + ":" + string(prov)
	}
	bridge.OnTerminalFrame = func(nodeID, paneID, data string) {
		termCh <- nodeID + ":" + paneID + ":" + strings.TrimSpace(data)
	}

	m := http.NewServeMux()
	m.HandleFunc("GET /ws/node", bridge.HandleNodeWS)
	srv := httptest.NewServer(m)
	defer srv.Close()

	fm := &fakeMux{
		panes: []mux.PaneInfo{{ID: "%4", Session: "dev", Cwd: t.TempDir(), Pid: 4444}},
	}
	runner := NewNodeRunner(NodeRunnerOptions{
		HubURL:         "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/node",
		NodeID:         "mbp",
		ClusterSecret:  secret,
		HookListenAddr: "127.0.0.1:0",
		HookSecret:     hookSecret,
		CursorPath:     filepath.Join(t.TempDir(), "cursors.json"),
		Mux:            fm,
		Registry:       builtins.DefaultRegistry(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_ = runner.Run(ctx)
	}()

	// 1. Wait for node hello handshake.
	select {
	case info := <-connectedCh:
		if info.NodeID != "mbp" || !info.Online {
			t.Fatalf("unexpected node info: %+v", info)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for node hello")
	}

	// 2. Call listPanes, sendText, sendKeys, and getDiff RPCs.
	var panes []mux.PaneInfo
	if err := bridge.CallRPC(ctx, "mbp", "listPanes", nil, &panes); err != nil || len(panes) != 1 || panes[0].ID != "%4" {
		t.Fatalf("listPanes RPC: panes=%+v err=%v", panes, err)
	}
	if err := bridge.CallRPC(ctx, "mbp", "sendText", SendTextParams{PaneID: "%4", Text: "hello remote", Enter: true}, nil); err != nil {
		t.Fatalf("sendText RPC: %v", err)
	}
	if err := bridge.CallRPC(ctx, "mbp", "sendKeys", SendKeysParams{PaneID: "%4", Keys: []string{"Escape"}}, nil); err != nil {
		t.Fatalf("sendKeys RPC: %v", err)
	}
	var diff GetDiffResult
	if err := bridge.CallRPC(ctx, "mbp", "getDiff", GetDiffParams{Cwd: t.TempDir()}, &diff); err != nil {
		t.Fatalf("getDiff RPC: %v", err)
	}

	// 3. Test remote terminal subscription & frame forwarding.
	bridge.SubscribeTerminal("mbp", "%4")
	select {
	case got := <-termCh:
		if got != "mbp:%4:remote-term-line" {
			t.Fatalf("unexpected remote terminal frame: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for remote terminal frame")
	}
	bridge.UnsubscribeTerminal("mbp", "%4")

	// 4. Test local hook HTTP endpoint forwarding over WS to Hub.
	hookAddr := runner.HookAddr()
	body := `{"provider":"pi","hook_event_name":"agent_settled"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req, _ := http.NewRequest("POST", "http://"+hookAddr+"/internal/hook", strings.NewReader(body))
	req.Header.Set("X-SiliGo-Timestamp", ts)
	req.Header.Set("X-SiliGo-Signature", computeClusterHMAC(hookSecret, ts+":"+body))
	req.Header.Set("X-SiliGo-Provider", "pi")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("node hook POST failed: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	select {
	case got := <-hookCh:
		if got != "mbp:pi" {
			t.Fatalf("unexpected forwarded hook: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for forwarded hook")
	}

	cancel()
	<-runDone
}
