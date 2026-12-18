package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/store"
)

func TestSendNowCrossProviderAPI(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "sendnow.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := hub.New(st, "fedora")
	if err := h.SeedDemoData(ctx); err != nil {
		t.Fatalf("SeedDemoData: %v", err)
	}

	const tok = "secret-tok"
	srv := NewServer(h, Options{
		AuthToken:           tok,
		HookSecret:          "hook-sec",
		ClusterSecret:       "cluster-sec",
		EnforceHookLoopback: true,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(method, path, body string) *http.Response {
		t.Helper()
		var rdr *strings.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		} else {
			rdr = strings.NewReader("")
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do req %s %s: %v", method, path, err)
		}
		return resp
	}

	// 1. Bootstrap reports supportsSendNow=true for agy and false for claude/codex/pi.
	resp := doReq("GET", "/v1/bootstrap", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap status=%d", resp.StatusCode)
	}
	var boot protocol.BootstrapResponse
	if err := json.NewDecoder(resp.Body).Decode(&boot); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	resp.Body.Close()

	byID := make(map[string]protocol.AgentSession, len(boot.Sessions))
	for _, s := range boot.Sessions {
		byID[s.ID] = s
	}
	if !byID["sess-agy"].SupportsSendNow {
		t.Fatalf("expected sess-agy supportsSendNow=true, got false")
	}
	for _, nonTrigger := range []string{"sess-claude", "sess-codex", "sess-pi"} {
		if s, ok := byID[nonTrigger]; ok && s.SupportsSendNow {
			t.Fatalf("expected %s supportsSendNow=false, got true", nonTrigger)
		}
	}

	// 2. GET /v1/sessions/{id}/commands returns supportsSendNow + sendNowLabel.
	resp = doReq("GET", "/v1/sessions/sess-agy/commands", "")
	var agyCmds protocol.CommandsResponse
	_ = json.NewDecoder(resp.Body).Decode(&agyCmds)
	resp.Body.Close()
	if !agyCmds.SupportsSendNow || agyCmds.SendNowLabel == "" {
		t.Fatalf("unexpected agy commands: %+v", agyCmds)
	}

	resp = doReq("GET", "/v1/sessions/sess-codex/commands", "")
	var codexCmds protocol.CommandsResponse
	_ = json.NewDecoder(resp.Body).Decode(&codexCmds)
	resp.Body.Close()
	if codexCmds.SupportsSendNow || codexCmds.SendNowLabel == "" {
		t.Fatalf("unexpected codex commands: %+v", codexCmds)
	}

	// 3. POST /v1/sessions/sess-codex/send-now with explicit text -> cut_in_text.
	resp = doReq("POST", "/v1/sessions/sess-codex/send-now", `{"text":"先改这个 bug","origin":"iphone"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("codex send-now text status=%d", resp.StatusCode)
	}
	var sn1 protocol.SendNowResponse
	_ = json.NewDecoder(resp.Body).Decode(&sn1)
	resp.Body.Close()
	if !sn1.OK || sn1.Mode != "cut_in_text" || sn1.Item == nil || sn1.Item.Text != "先改这个 bug" {
		t.Fatalf("unexpected send-now text resp: %+v", sn1)
	}

	// 4. Queue two prompts on sess-codex, then trigger send-now with empty HTTP body -> pops queue[0] (cut_in_queue).
	resp = doReq("POST", "/v1/sessions/sess-codex/prompt", `{"text":"queued-1","delivery":"queue"}`)
	var p1 protocol.PromptResponse
	_ = json.NewDecoder(resp.Body).Decode(&p1)
	resp.Body.Close()
	resp = doReq("POST", "/v1/sessions/sess-codex/prompt", `{"text":"queued-2","delivery":"queue"}`)
	var p2 protocol.PromptResponse
	_ = json.NewDecoder(resp.Body).Decode(&p2)
	resp.Body.Close()

	resp = doReq("POST", "/v1/sessions/sess-codex/send-now", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("codex send-now empty body with queue status=%d", resp.StatusCode)
	}
	var sn2 protocol.SendNowResponse
	_ = json.NewDecoder(resp.Body).Decode(&sn2)
	resp.Body.Close()
	if !sn2.OK || sn2.Mode != "cut_in_queue" || sn2.ConsumedQueueItemID != p1.QueuedItem.ID || len(sn2.Session.Queue) != 1 {
		t.Fatalf("unexpected send-now queue head resp: %+v", sn2)
	}

	// 5. Explicit queueItemId consumes targeted item; unknown queueItemId returns 404.
	reqBody, _ := json.Marshal(protocol.SendNowRequest{QueueItemID: p2.QueuedItem.ID})
	req, _ := http.NewRequest("POST", ts.URL+"/v1/sessions/sess-codex/send-now", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("codex send-now queueItemId status=%d", resp.StatusCode)
	}
	var sn3 protocol.SendNowResponse
	_ = json.NewDecoder(resp.Body).Decode(&sn3)
	resp.Body.Close()
	if !sn3.OK || sn3.Mode != "cut_in_queue" || sn3.ConsumedQueueItemID != p2.QueuedItem.ID || len(sn3.Session.Queue) != 0 {
		t.Fatalf("unexpected send-now queueItemId resp: %+v", sn3)
	}

	resp = doReq("POST", "/v1/sessions/sess-codex/send-now", `{"queueItemId":"q-missing"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown queueItemId, got %d", resp.StatusCode)
	}

	// 6. Empty body + empty queue on codex -> 409 conflict (no native textless trigger).
	resp = doReq("POST", "/v1/sessions/sess-codex/send-now", `{}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 conflict for empty codex send-now, got %d", resp.StatusCode)
	}

	// 7. Empty body + empty queue on agy -> 200 OK native_trigger (first clear demo queue on sess-agy if any).
	resp = doReq("POST", "/v1/sessions/sess-agy/queue", `{"action":"clear"}`)
	resp.Body.Close()
	resp = doReq("POST", "/v1/sessions/sess-agy/send-now", `{}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK for agy native_trigger, got %d", resp.StatusCode)
	}
	var sn4 protocol.SendNowResponse
	_ = json.NewDecoder(resp.Body).Decode(&sn4)
	resp.Body.Close()
	if !sn4.OK || sn4.Mode != "native_trigger" || sn4.Item != nil {
		t.Fatalf("unexpected agy native_trigger resp: %+v", sn4)
	}
}

func TestWSTerminalBase64AndRawInput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	st, err := store.Open(filepath.Join(t.TempDir(), "wsterm.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := hub.New(st, "fedora")
	if err := h.SeedDemoData(ctx); err != nil {
		t.Fatalf("SeedDemoData: %v", err)
	}

	const tok = "secret-tok"
	srv := NewServer(h, Options{
		AuthToken:           tok,
		HookSecret:          "hook-sec",
		ClusterSecret:       "cluster-sec",
		EnforceHookLoopback: true,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/ws?token=" + tok
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer conn.CloseNow()

	// Subscribe to demo session -> receive initial snapshot with dataBase64 & snapshot=true.
	if err := wsjson.Write(ctx, conn, protocol.ClientWSMessage{
		Type:      "terminal.subscribe",
		SessionID: "sess-agy",
	}); err != nil {
		t.Fatalf("write subscribe: %v", err)
	}
	var env1 protocol.EventEnvelope
	if err := wsjson.Read(ctx, conn, &env1); err != nil {
		t.Fatalf("read initial frame: %v", err)
	}
	var tf1 protocol.TerminalFramePayload
	_ = json.Unmarshal(env1.Payload, &tf1)
	if env1.Type != protocol.EventTerminalFrame || !tf1.Snapshot || tf1.DataBase64 == "" {
		t.Fatalf("expected initial snapshot terminal.frame with dataBase64, got %+v payload=%+v", env1.Type, tf1)
	}

	// Send raw base64 input -> demo hub echoes raw bytes back in dataBase64.
	rawPayload := base64.StdEncoding.EncodeToString([]byte("ls -la\r"))
	if err := wsjson.Write(ctx, conn, protocol.ClientWSMessage{
		Type:       "terminal.input",
		SessionID:  "sess-agy",
		DataBase64: rawPayload,
	}); err != nil {
		t.Fatalf("write terminal.input: %v", err)
	}
	var env2 protocol.EventEnvelope
	if err := wsjson.Read(ctx, conn, &env2); err != nil {
		t.Fatalf("read echo frame: %v", err)
	}
	var tf2 protocol.TerminalFramePayload
	_ = json.Unmarshal(env2.Payload, &tf2)
	if tf2.DataBase64 != rawPayload || tf2.Snapshot {
		t.Fatalf("expected raw base64 echo %q, got %+v", rawPayload, tf2)
	}

	// Send terminal.resize -> should not error or disconnect WS.
	if err := wsjson.Write(ctx, conn, protocol.ClientWSMessage{
		Type:      "terminal.resize",
		SessionID: "sess-agy",
		Cols:      60,
		Rows:      28,
	}); err != nil {
		t.Fatalf("write terminal.resize: %v", err)
	}
}
