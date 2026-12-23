package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/store"
)

func setupTestServer(t *testing.T) (*httptest.Server, *hub.Hub) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	h := hub.New(st, "fedora")
	if err := h.SeedDemoData(context.Background()); err != nil {
		t.Fatalf("seed demo: %v", err)
	}
	srv := NewServer(h, Options{
		AuthToken:           "test-bearer-token",
		HookSecret:          "hook-secret",
		ClusterSecret:       "cluster-secret",
		EnforceHookLoopback: true,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, h
}

func doJSON(t *testing.T, ts *httptest.Server, method, path, token string, body any) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode req: %v", err)
		}
	}
	req, err := http.NewRequest(method, ts.URL+path, &buf)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	return resp
}

func TestAuthAndFullRESTLifecycle(t *testing.T) {
	ts, _ := setupTestServer(t)
	tok := "test-bearer-token"

	// 1. /v1/health is public.
	resp := doJSON(t, ts, "GET", "/v1/health", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /v1/health, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 2. Protected route without token -> 401.
	resp = doJSON(t, ts, "GET", "/v1/bootstrap", "", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 3. Bootstrap with token -> 200.
	resp = doJSON(t, ts, "GET", "/v1/bootstrap", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 bootstrap, got %d", resp.StatusCode)
	}
	var boot protocol.BootstrapResponse
	if err := json.NewDecoder(resp.Body).Decode(&boot); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	resp.Body.Close()
	if len(boot.Sessions) != 4 || len(boot.Machines) != 3 || len(boot.PendingApprovals) != 1 || len(boot.PendingQuestions) != 1 {
		t.Fatalf("unexpected bootstrap payload: %+v", boot)
	}

	// 4. Create session.
	resp = doJSON(t, ts, "POST", "/v1/sessions", tok, protocol.CreateSessionRequest{
		MachineID:     "fedora",
		Provider:      protocol.ProviderClaude,
		Cwd:           "~/code/demo",
		InitialPrompt: "hello world",
		Title:         "demo · init",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 create session, got %d", resp.StatusCode)
	}
	var created protocol.SessionResponse
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	sid := created.Session.ID
	if !created.Session.Attached {
		t.Fatalf("expected newly created session to default to attached=true")
	}

	// 4b. Toggle attached=false then attached=true via PATCH /v1/sessions/{id}.
	attachFalse := false
	resp = doJSON(t, ts, "PATCH", "/v1/sessions/"+sid, tok, protocol.PatchSessionRequest{Attached: &attachFalse})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 patch detach, got %d", resp.StatusCode)
	}
	var detached protocol.SessionResponse
	_ = json.NewDecoder(resp.Body).Decode(&detached)
	resp.Body.Close()
	if detached.Session.Attached {
		t.Fatalf("expected attached=false after detach patch")
	}

	attachTrue := true
	pinnedTrue := true
	mutedFalse := false
	unreadZero := 0
	customTitle := "silico · Go 单测补齐"
	customShort := "silico"
	customTask := "Go 单测补齐"
	resp = doJSON(t, ts, "PATCH", "/v1/sessions/"+sid, tok, protocol.PatchSessionRequest{
		Attached:    &attachTrue,
		Title:       &customTitle,
		ShortTitle:  &customShort,
		TaskTitle:   &customTask,
		Pinned:      &pinnedTrue,
		Muted:       &mutedFalse,
		UnreadCount: &unreadZero,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 patch attach+rename, got %d", resp.StatusCode)
	}
	var reattached protocol.SessionResponse
	_ = json.NewDecoder(resp.Body).Decode(&reattached)
	resp.Body.Close()
	if !reattached.Session.Attached || !reattached.Session.Pinned || reattached.Session.Title != customTitle || reattached.Session.ShortTitle != customShort || reattached.Session.TaskTitle != customTask {
		t.Fatalf("unexpected combined patch response: %+v", reattached.Session)
	}

	// 4c. POST /v1/sessions on existing bare shell pane (%21) omitting cwd.
	resp = doJSON(t, ts, "POST", "/v1/sessions", tok, protocol.CreateSessionRequest{
		MachineID: "fedora",
		PaneID:    "%21",
		Provider:  protocol.ProviderClaude,
		Title:     "运维巡检",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 create session in bare pane, got %d", resp.StatusCode)
	}
	var bareCreated protocol.SessionResponse
	_ = json.NewDecoder(resp.Body).Decode(&bareCreated)
	resp.Body.Close()
	if !bareCreated.Session.Attached || bareCreated.Session.Title != "运维巡检" || bareCreated.Session.PaneID != "%21" {
		t.Fatalf("unexpected bare-pane session: %+v", bareCreated.Session)
	}

	// 5. Timeline.
	resp = doJSON(t, ts, "GET", "/v1/sessions/"+sid+"/timeline", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 timeline, got %d", resp.StatusCode)
	}
	var tl protocol.TimelineResponse
	_ = json.NewDecoder(resp.Body).Decode(&tl)
	resp.Body.Close()
	if len(tl.Items) != 1 || tl.Items[0].Text != "hello world" {
		t.Fatalf("unexpected timeline: %+v", tl)
	}

	// 6. Prompt queue -> promote -> pause -> delete.
	resp = doJSON(t, ts, "POST", "/v1/sessions/"+sid+"/prompt", tok, protocol.PromptRequest{Text: "q-item-1", Delivery: protocol.DeliveryQueue})
	var pr1 protocol.PromptResponse
	_ = json.NewDecoder(resp.Body).Decode(&pr1)
	resp.Body.Close()
	if pr1.QueuedItem == nil || pr1.DeliveryApplied != "queued" {
		t.Fatalf("expected queued item, got %+v", pr1)
	}

	resp = doJSON(t, ts, "POST", "/v1/sessions/"+sid+"/prompt", tok, protocol.PromptRequest{Text: "q-item-2", Delivery: protocol.DeliveryQueue})
	var pr2 protocol.PromptResponse
	_ = json.NewDecoder(resp.Body).Decode(&pr2)
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/sessions/"+sid+"/queue", tok, protocol.QueueControlRequest{Action: "pause"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pause queue status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/sessions/"+sid+"/queue/"+pr2.QueuedItem.ID, tok, protocol.QueueItemActionRequest{Action: "promote"})
	var promoted protocol.SessionResponse
	_ = json.NewDecoder(resp.Body).Decode(&promoted)
	resp.Body.Close()
	if len(promoted.Session.Queue) != 2 || promoted.Session.Queue[0].ID != pr2.QueuedItem.ID {
		t.Fatalf("expected promoted item first, got %+v", promoted.Session.Queue)
	}

	resp = doJSON(t, ts, "DELETE", "/v1/sessions/"+sid+"/queue/"+pr1.QueuedItem.ID, tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete queue item status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 7. Approve & duplicate approve conflict (409) & Answer on seeded sessions.
	resp = doJSON(t, ts, "POST", "/v1/sessions/sess-claude/approve", tok, protocol.ApproveRequest{PermID: "perm-01", Decision: "allow"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/sessions/sess-claude/approve", tok, protocol.ApproveRequest{PermID: "perm-01", Decision: "allow"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 conflict on duplicate approve, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Raw tmux REST endpoints.
	resp = doJSON(t, ts, "GET", "/v1/machines/fedora/tmux/panes", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list tmux panes status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/machines/fedora/tmux/sessions", tok, protocol.CreateTmuxSessionRequest{Name: "ops", WindowName: "main", Cwd: "/tmp"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create tmux session status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/machines/fedora/tmux/windows", tok, protocol.CreateTmuxWindowRequest{Session: "ops", WindowName: "logs"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create tmux window status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/machines/fedora/tmux/panes/%21/run", tok, protocol.RunTmuxCommandRequest{Command: "pwd"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("run tmux command status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "GET", "/v1/machines/fedora/tmux/panes/%21/screen?lines=20", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("capture tmux screen status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "DELETE", "/v1/machines/fedora/tmux/sessions/ops", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("kill tmux session status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/sessions/sess-pi/answer", tok, protocol.AnswerRequest{
		AskID:   "ask-01",
		Answers: map[string]protocol.QuestionAnswer{"q1": {SelectedIDs: []string{"strict"}}},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("answer status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 8. Models & switch, commands, keys, diff, patch, APNs, delete.
	resp = doJSON(t, ts, "GET", "/v1/sessions/sess-agy/models", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get models status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/sessions/sess-agy/model", tok, protocol.SwitchModelRequest{ModelID: "gemini-4-carbon", Effort: "high"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("switch model status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "GET", "/v1/sessions/sess-agy/commands", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("commands status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/sessions/sess-agy/keys", tok, protocol.SendKeysRequest{Keys: []string{"Esc"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("keys status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "GET", "/v1/sessions/sess-agy/diff", tok, nil)
	var diff protocol.DiffResponse
	_ = json.NewDecoder(resp.Body).Decode(&diff)
	resp.Body.Close()
	if len(diff.Files) != 1 || diff.Additions != 14 {
		t.Fatalf("unexpected diff response: %+v", diff)
	}

	pinned := true
	resp = doJSON(t, ts, "PATCH", "/v1/sessions/"+sid, tok, protocol.PatchSessionRequest{Pinned: &pinned})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("patch session status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "POST", "/v1/devices/apns", tok, protocol.APNsDeviceRegistration{
		DeviceID:    "iphone-16",
		APNsToken:   "apns-tok",
		Environment: "sandbox",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apns register status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = doJSON(t, ts, "DELETE", "/v1/sessions/"+sid, tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete session status=%d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestWebSocketReplayLiveTerminalAndResync(t *testing.T) {
	ts, h := setupTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Produce a couple of events after initial seed (seq 1).
	_, _ = h.SendPrompt(ctx, "sess-codex", protocol.PromptRequest{Text: "first", Delivery: protocol.DeliveryAuto})

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/ws?after_seq=1"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer test-bearer-token")
	hdr.Set("X-SiliGo-Device-ID", "iphone-16pro")
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.CloseNow()

	// Verify deviceId registered as online and session.focus works cleanly.
	if err := wsjson.Write(ctx, conn, protocol.ClientWSMessage{Type: "session.focus", SessionID: "sess-agy"}); err != nil {
		t.Fatalf("write session.focus: %v", err)
	}
	online := h.OnlineDeviceIDs()
	if len(online) != 1 || online[0] != "iphone-16pro" {
		t.Fatalf("expected online device [iphone-16pro], got %v", online)
	}

	// Should replay seq 2 and 3 (timeline.append + session.upsert).
	var replayed []protocol.EventEnvelope
	for i := 0; i < 2; i++ {
		var ev protocol.EventEnvelope
		if err := wsjson.Read(ctx, conn, &ev); err != nil {
			t.Fatalf("read replayed event %d: %v", i, err)
		}
		replayed = append(replayed, ev)
	}
	if replayed[0].Seq != 2 || replayed[1].Seq != 3 {
		t.Fatalf("expected replayed seq 2,3 got %d,%d", replayed[0].Seq, replayed[1].Seq)
	}

	// Send ping -> receive pong.
	if err := wsjson.Write(ctx, conn, protocol.ClientWSMessage{Type: "ping"}); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	var pong protocol.EventEnvelope
	if err := wsjson.Read(ctx, conn, &pong); err != nil || pong.Type != protocol.EventPong || pong.Seq != 0 {
		t.Fatalf("expected pong frame, got %+v err=%v", pong, err)
	}

	// Subscribe terminal -> receive initial terminal.frame (seq 0).
	if err := wsjson.Write(ctx, conn, protocol.ClientWSMessage{Type: "terminal.subscribe", SessionID: "sess-agy"}); err != nil {
		t.Fatalf("write terminal.subscribe: %v", err)
	}
	var frame protocol.EventEnvelope
	if err := wsjson.Read(ctx, conn, &frame); err != nil || frame.Type != protocol.EventTerminalFrame || frame.Seq != 0 {
		t.Fatalf("expected terminal.frame, got %+v err=%v", frame, err)
	}

	// Unsubscribe terminal.
	_ = wsjson.Write(ctx, conn, protocol.ClientWSMessage{Type: "terminal.unsubscribe", SessionID: "sess-agy"})

	// Trigger live event and ensure it arrives with seq > 3.
	_, _ = h.PatchSession(ctx, "sess-codex", protocol.PatchSessionRequest{})
	var liveEv protocol.EventEnvelope
	if err := wsjson.Read(ctx, conn, &liveEv); err != nil {
		t.Fatalf("read live event: %v", err)
	}
	if liveEv.Seq <= 3 || liveEv.Type != protocol.EventSessionUpsert {
		t.Fatalf("unexpected live event: %+v", liveEv)
	}
	conn.Close(websocket.StatusNormalClosure, "done")

	// Prune events so only the latest 1 remains, then connect with after_seq=1 -> resync.required.
	if _, err := h.PruneEvents(ctx, 1); err != nil {
		t.Fatalf("prune: %v", err)
	}
	conn2, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws dial resync: %v", err)
	}
	defer conn2.CloseNow()

	var resyncEv protocol.EventEnvelope
	if err := wsjson.Read(ctx, conn2, &resyncEv); err != nil {
		t.Fatalf("read resync event: %v", err)
	}
	if resyncEv.Type != protocol.EventResyncRequired || resyncEv.Seq != 0 {
		t.Fatalf("expected resync.required, got %+v", resyncEv)
	}
}

func TestInternalHookAndNodeWSHMAC(t *testing.T) {
	ts, _ := setupTestServer(t)

	// 1. Valid hook HMAC.
	body := `{"sessionId":"sess-agy","type":"tool.step","step":"go test"}`
	tsStr := strconv.FormatInt(time.Now().Unix(), 10)
	sig := ComputeHMAC("hook-secret", tsStr+":"+body)

	req, _ := http.NewRequest("POST", ts.URL+"/internal/hook", strings.NewReader(body))
	req.Header.Set("X-SiliGo-Timestamp", tsStr)
	req.Header.Set("X-SiliGo-Signature", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 valid hook, got status=%d err=%v", resp.StatusCode, err)
	}
	resp.Body.Close()

	// 2. Wrong signature -> 401.
	reqBad, _ := http.NewRequest("POST", ts.URL+"/internal/hook", strings.NewReader(body))
	reqBad.Header.Set("X-SiliGo-Timestamp", tsStr)
	reqBad.Header.Set("X-SiliGo-Signature", "sha256=deadbeef")
	respBad, _ := http.DefaultClient.Do(reqBad)
	if respBad.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 bad hook sig, got %d", respBad.StatusCode)
	}
	respBad.Body.Close()

	// 3. Stale timestamp (>5 min) -> 401.
	oldTS := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	reqOld, _ := http.NewRequest("POST", ts.URL+"/internal/hook", strings.NewReader(body))
	reqOld.Header.Set("X-SiliGo-Timestamp", oldTS)
	reqOld.Header.Set("X-SiliGo-Signature", ComputeHMAC("hook-secret", oldTS+":"+body))
	respOld, _ := http.DefaultClient.Do(reqOld)
	if respOld.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 stale hook ts, got %d", respOld.StatusCode)
	}
	respOld.Body.Close()

	// 4. Cluster /ws/node HMAC handshake.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nodeURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/node"
	nodeTS := strconv.FormatInt(time.Now().Unix(), 10)
	nodeHdr := http.Header{}
	nodeHdr.Set("X-SiliGo-Node-ID", "mbp")
	nodeHdr.Set("X-SiliGo-Timestamp", nodeTS)
	nodeHdr.Set("X-SiliGo-Signature", ComputeHMAC("cluster-secret", "mbp:"+nodeTS))
	conn, _, err := websocket.Dial(ctx, nodeURL, &websocket.DialOptions{HTTPHeader: nodeHdr})
	if err != nil {
		t.Fatalf("dial /ws/node: %v", err)
	}
	defer conn.CloseNow()

	var welcome map[string]any
	if err := wsjson.Read(ctx, conn, &welcome); err != nil {
		t.Fatalf("read node welcome: %v", err)
	}
	if welcome["type"] != "node.welcome" || welcome["nodeId"] != "mbp" {
		t.Fatalf("unexpected node welcome: %+v", welcome)
	}

	// Bad cluster signature fails handshake.
	nodeHdr.Set("X-SiliGo-Signature", "sha256=bad")
	_, badResp, err := websocket.Dial(ctx, nodeURL, &websocket.DialOptions{HTTPHeader: nodeHdr})
	if err == nil || (badResp != nil && badResp.StatusCode != http.StatusUnauthorized) {
		t.Fatalf("expected 401 for bad node signature, err=%v resp=%v", err, badResp)
	}
}

func TestCertReloaderHotReload(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "tls.crt")
	keyPath := filepath.Join(dir, "tls.key")

	writeSelfSigned(t, certPath, keyPath, 1001)
	reloader, err := NewCertReloader(certPath, keyPath)
	if err != nil {
		t.Fatalf("new cert reloader: %v", err)
	}
	c1, err := reloader.GetCertificate(nil)
	if err != nil {
		t.Fatalf("get cert 1: %v", err)
	}
	leaf1, err := x509.ParseCertificate(c1.Certificate[0])
	if err != nil || leaf1.SerialNumber.Int64() != 1001 {
		t.Fatalf("expected serial 1001, got %v err=%v", leaf1.SerialNumber, err)
	}

	// Write a new certificate with a strictly newer mtime.
	writeSelfSigned(t, certPath, keyPath, 2002)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(certPath, future, future)
	_ = os.Chtimes(keyPath, future, future)

	c2, err := reloader.GetCertificate(nil)
	if err != nil {
		t.Fatalf("get cert 2: %v", err)
	}
	leaf2, err := x509.ParseCertificate(c2.Certificate[0])
	if err != nil || leaf2.SerialNumber.Int64() != 2002 {
		t.Fatalf("expected reloaded serial 2002, got %v err=%v", leaf2.SerialNumber, err)
	}
}

func writeSelfSigned(t *testing.T, certPath, keyPath string, serial int64) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: fmt.Sprintf("siligod-test-%d", serial)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
}

func TestClientWSPingTimeoutEvictsDeadDevice(t *testing.T) {
	origInterval, origTimeout := wsPingInterval, wsPongTimeout
	wsPingInterval = 40 * time.Millisecond
	wsPongTimeout = 40 * time.Millisecond
	t.Cleanup(func() {
		wsPingInterval = origInterval
		wsPongTimeout = origTimeout
	})

	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "ws-ping.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := hub.New(st, "fedora")
	srv := NewServer(h, Options{AuthToken: "tok"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/ws"
	hdr := http.Header{
		"Authorization":     []string{"Bearer tok"},
		"X-SiliGo-Device-ID": []string{"dead-iphone"},
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.CloseNow()

	// Do NOT read from conn so coder/websocket never replies to server Ping frames.
	// Server ping timeout should close the connection within ~80-250ms.
	time.Sleep(220 * time.Millisecond)

	readCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if _, _, err := conn.Read(readCtx); err == nil {
		t.Fatalf("expected server to close unresponsive WS client after ping timeout")
	}
}


func TestClientWSReplayOver256DoesNotDeadlockAndEvictsOnlinePresence(t *testing.T) {
	origInterval, origTimeout := wsPingInterval, wsPongTimeout
	wsPingInterval = 40 * time.Millisecond
	wsPongTimeout = 40 * time.Millisecond
	t.Cleanup(func() {
		wsPingInterval = origInterval
		wsPongTimeout = origTimeout
	})

	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "ws-replay.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	const totalEvents = 320
	for i := 0; i < totalEvents; i++ {
		if _, err := st.AppendEvent(ctx, protocol.EventToolStep, "sess-replay", map[string]any{"i": i}); err != nil {
			t.Fatalf("append event %d: %v", i, err)
		}
	}

	h := hub.New(st, "fedora")
	srv := NewServer(h, Options{AuthToken: "tok"})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Active reader drains all >256 replayed events without deadlock, then disconnects cleanly.
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/ws?after_seq=1"
	hdr := http.Header{
		"Authorization":      []string{"Bearer tok"},
		"X-SiliGo-Device-ID": []string{"replay-iphone"},
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}

	readCtx, readCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readCancel()
	received := 0
	want := totalEvents - 1
	for received < want {
		var ev protocol.EventEnvelope
		if err := wsjson.Read(readCtx, conn, &ev); err != nil {
			t.Fatalf("read replayed event %d/%d: %v", received, want, err)
		}
		received++
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.OnlineDeviceIDs()) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ids := h.OnlineDeviceIDs(); len(ids) != 0 {
		t.Fatalf("expected replay-iphone evicted after close, got online=%v", ids)
	}

	// 2. Stalled client that never reads during >256 replay must still be evicted by ping timeout.
	hdrStalled := http.Header{
		"Authorization":      []string{"Bearer tok"},
		"X-SiliGo-Device-ID": []string{"stalled-replay-iphone"},
	}
	stalledConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdrStalled})
	if err != nil {
		t.Fatalf("stalled ws dial: %v", err)
	}
	defer stalledConn.CloseNow()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.OnlineDeviceIDs()) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ids := h.OnlineDeviceIDs(); len(ids) != 0 {
		t.Fatalf("expected stalled-replay-iphone evicted after ping timeout, got online=%v", ids)
	}
}
