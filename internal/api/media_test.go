package api

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/push"
	"github.com/fingergohappy/siligod/internal/store"
)

type spyMediaNotifier struct {
	mu     sync.Mutex
	notifs []push.Notification
	hitCh  chan struct{}
}

func (n *spyMediaNotifier) Notify(_ context.Context, _ []protocol.APNsDeviceRegistration, note push.Notification) error {
	n.mu.Lock()
	n.notifs = append(n.notifs, note)
	n.mu.Unlock()
	select {
	case n.hitCh <- struct{}{}:
	default:
	}
	return nil
}

func (n *spyMediaNotifier) UpdateLiveActivity(_ context.Context, _ []protocol.APNsDeviceRegistration, _ push.LiveActivityUpdate) error {
	return nil
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 66, G: 133, B: 244, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestBidirectionalMediaAndAgentSend(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "media.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := hub.New(st, "fedora")
	if err := h.SeedDemoData(ctx); err != nil {
		t.Fatalf("SeedDemoData: %v", err)
	}
	// Make sess-codex idle so UploadSessionAttachments injects immediately.
	sn := &spyMediaNotifier{hitCh: make(chan struct{}, 8)}
	h.SetNotifier(sn)
	_, _ = h.RegisterDevice(ctx, protocol.APNsDeviceRegistration{DeviceID: "iphone-1", APNsToken: "tok-1"})

	const tok = "secret-tok"
	const hookSec = "hook-sec"
	srv := NewServer(h, Options{
		AuthToken:           tok,
		HookSecret:          hookSec,
		ClusterSecret:       "cluster-sec",
		EnforceHookLoopback: true,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	pngBytes := makeTestPNG(t, 2, 3)
	txtBytes := []byte("hello log line\n")

	// 1. iOS -> Agent: POST /v1/sessions/sess-codex/attachments (1 PNG + 1 txt + caption).
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("text", "看下这张报错截图和日志")
	_ = mw.WriteField("origin", "iphone")
	p1, _ := mw.CreateFormFile("file", "err.png")
	_, _ = p1.Write(pngBytes)
	p2, _ := mw.CreateFormFile("file", "app.log")
	_, _ = p2.Write(txtBytes)
	_ = mw.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/sessions/sess-codex/attachments", &body)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload attachments: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 201 upload, got %d: %s", resp.StatusCode, string(b))
	}
	var upRes protocol.UploadAttachmentsResponse
	if err := json.NewDecoder(resp.Body).Decode(&upRes); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if upRes.DeliveryApplied != "sent" || len(upRes.Attachments) != 2 || upRes.Item == nil {
		t.Fatalf("unexpected upload response: %+v", upRes)
	}
	imgAtt := upRes.Attachments[0]
	if imgAtt.Kind != protocol.AttachmentImage || imgAtt.Width != 2 || imgAtt.Height != 3 || imgAtt.MimeType != "image/png" {
		t.Fatalf("unexpected image attachment metadata: %+v", imgAtt)
	}
	if _, err := os.Stat(imgAtt.LocalPath); err != nil {
		t.Fatalf("expected inbox file on disk at %q: %v", imgAtt.LocalPath, err)
	}
	if upRes.Attachments[1].Kind != protocol.AttachmentFile {
		t.Fatalf("expected file attachment kind, got %+v", upRes.Attachments[1])
	}

	// 2. GET /v1/media/{id}: unauthorized without token, succeeds with Bearer header AND ?token= fallback.
	unauthResp, _ := http.Get(ts.URL + imgAtt.URL)
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthResp.StatusCode)
	}
	unauthResp.Body.Close()

	dlReq, _ := http.NewRequest(http.MethodGet, ts.URL+imgAtt.URL, nil)
	dlReq.Header.Set("Authorization", "Bearer "+tok)
	dlResp, err := http.DefaultClient.Do(dlReq)
	if err != nil {
		t.Fatalf("download media: %v", err)
	}
	gotPNG, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK || !bytes.Equal(gotPNG, pngBytes) {
		t.Fatalf("download mismatch: status=%d len=%d", dlResp.StatusCode, len(gotPNG))
	}
	if ct := dlResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Fatalf("unexpected content-type: %q", ct)
	}

	qResp, err := http.Get(ts.URL + imgAtt.URL + "?token=" + tok + "&download=1")
	if err != nil {
		t.Fatalf("download via query token: %v", err)
	}
	qBytes, _ := io.ReadAll(qResp.Body)
	qResp.Body.Close()
	if qResp.StatusCode != http.StatusOK || !bytes.Equal(qBytes, pngBytes) || !strings.Contains(qResp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("query download failed: status=%d disp=%q", qResp.StatusCode, qResp.Header.Get("Content-Disposition"))
	}

	// 3. Agent -> iOS via POST /internal/send (HMAC loopback, resolving sess-agy by paneId=%12).
	var body2 bytes.Buffer
	mw2 := multipart.NewWriter(&body2)
	_ = mw2.WriteField("paneId", "%12")
	_ = mw2.WriteField("text", "这是修复后的截图")
	_ = mw2.WriteField("notify", "true")
	pf, _ := mw2.CreateFormFile("file", "after.png")
	_, _ = pf.Write(pngBytes)
	_ = mw2.Close()

	tsHeader := strconv.FormatInt(time.Now().Unix(), 10)
	sendReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/internal/send", &body2)
	sendReq.Header.Set("Content-Type", mw2.FormDataContentType())
	sendReq.Header.Set("X-SiliGo-Pane-ID", "%12")
	sendReq.Header.Set("X-SiliGo-Timestamp", tsHeader)
	sendReq.Header.Set("X-SiliGo-Signature", ComputeHMAC(hookSec, tsHeader+":%12:"))
	sendResp, err := http.DefaultClient.Do(sendReq)
	if err != nil {
		t.Fatalf("internal send: %v", err)
	}
	defer sendResp.Body.Close()
	if sendResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(sendResp.Body)
		t.Fatalf("expected 201 internal send, got %d: %s", sendResp.StatusCode, string(b))
	}
	var agentRes protocol.AgentSendResponse
	if err := json.NewDecoder(sendResp.Body).Decode(&agentRes); err != nil {
		t.Fatalf("decode agent send response: %v", err)
	}
	if !agentRes.OK || agentRes.SessionID != "sess-agy" || len(agentRes.Attachments) != 1 || agentRes.Item.Type != protocol.TimelineAssistant {
		t.Fatalf("unexpected agent send response: %+v", agentRes)
	}

	// Verify offline APNs fired.
	select {
	case <-sn.hitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected APNs push for agent send")
	}

	// 4. Agent -> iOS via POST /v1/agent/send (Bearer JSON text-only, notify=false).
	jsonResp := doJSON(t, ts, http.MethodPost, "/v1/agent/send", tok, map[string]any{
		"sessionId": "sess-agy",
		"text":      "纯文本主动播报",
		"notify":    false,
	})
	if jsonResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 /v1/agent/send json, got %d", jsonResp.StatusCode)
	}
	jsonResp.Body.Close()

	// 5. Limits: > 10 files rejected with 400, unknown media returns 404.
	var tooMany bytes.Buffer
	mw3 := multipart.NewWriter(&tooMany)
	for i := 0; i < 11; i++ {
		fp, _ := mw3.CreateFormFile("file", "f.txt")
		_, _ = fp.Write([]byte("x"))
	}
	_ = mw3.Close()
	tmReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/sessions/sess-codex/attachments", &tooMany)
	tmReq.Header.Set("Authorization", "Bearer "+tok)
	tmReq.Header.Set("Content-Type", mw3.FormDataContentType())
	tmResp, _ := http.DefaultClient.Do(tmReq)
	if tmResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for >10 files, got %d", tmResp.StatusCode)
	}
	tmResp.Body.Close()

	nfReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/media/att-does-not-exist", nil)
	nfReq.Header.Set("Authorization", "Bearer "+tok)
	nfResp, _ := http.DefaultClient.Do(nfReq)
	if nfResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown media, got %d", nfResp.StatusCode)
	}
	nfResp.Body.Close()

	// 6. Auto-attach on `POST /v1/agent/send` when session starts unattached (attached=false).
	detachFalse := false
	if _, err := h.PatchSession(ctx, "sess-pi", protocol.PatchSessionRequest{Attached: &detachFalse}); err != nil {
		t.Fatalf("detach sess-pi: %v", err)
	}
	autoResp := doJSON(t, ts, http.MethodPost, "/v1/agent/send", tok, map[string]any{
		"paneId":    "%15",
		"text":      "主动推送并自动拉起窗口",
		"name":      "报表助手",
		"taskTitle": "日报生成",
		"notify":    true,
	})
	if autoResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(autoResp.Body)
		t.Fatalf("expected 201 auto-attach agent send, got %d: %s", autoResp.StatusCode, string(b))
	}
	var autoParsed protocol.AgentSendResponse
	_ = json.NewDecoder(autoResp.Body).Decode(&autoParsed)
	autoResp.Body.Close()
	if !autoParsed.Session.Attached || autoParsed.Session.ShortTitle != "报表助手" || autoParsed.Session.TaskTitle != "日报生成" || autoParsed.Session.UnreadCount != 1 {
		t.Fatalf("expected auto-attached session with custom name & unread=1, got %+v", autoParsed.Session)
	}
	select {
	case <-sn.hitCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected APNs push after auto-attach agent send")
	}

	// 7. Explicit agent session control: detach -> attach (join) -> rename.
	detResp := doJSON(t, ts, http.MethodPost, "/v1/agent/session", tok, map[string]any{
		"action": "detach",
		"paneId": "%15",
	})
	if detResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 agent detach, got %d", detResp.StatusCode)
	}
	var detParsed protocol.AgentSessionControlResponse
	_ = json.NewDecoder(detResp.Body).Decode(&detParsed)
	detResp.Body.Close()
	if detParsed.Session.Attached || detParsed.Session.UnreadCount != 0 {
		t.Fatalf("expected detached session with unread=0, got %+v", detParsed.Session)
	}

	pinTrue := true
	attResp := doJSON(t, ts, http.MethodPost, "/v1/agent/session", tok, map[string]any{
		"action":    "attach",
		"paneId":    "%15",
		"name":      "易宝排查",
		"taskTitle": "跟进 #902",
		"pinned":    pinTrue,
	})
	if attResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 agent attach, got %d", attResp.StatusCode)
	}
	var attParsed protocol.AgentSessionControlResponse
	_ = json.NewDecoder(attResp.Body).Decode(&attParsed)
	attResp.Body.Close()
	if !attParsed.Session.Attached || !attParsed.Session.Pinned || attParsed.Session.Title != "易宝排查 · 跟进 #902" {
		t.Fatalf("unexpected agent attach response: %+v", attParsed.Session)
	}

	renResp := doJSON(t, ts, http.MethodPost, "/v1/agent/session", tok, map[string]any{
		"action": "rename",
		"paneId": "%15",
		"name":   "易宝回归",
	})
	if renResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 agent rename, got %d", renResp.StatusCode)
	}
	var renParsed protocol.AgentSessionControlResponse
	_ = json.NewDecoder(renResp.Body).Decode(&renParsed)
	renResp.Body.Close()
	if renParsed.Session.ShortTitle != "易宝回归" {
		t.Fatalf("unexpected agent rename response: %+v", renParsed.Session)
	}
}
