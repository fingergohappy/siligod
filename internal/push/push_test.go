package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
)

func TestAPNsKeyLoadAndPayloads(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen p256: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	p8Path := filepath.Join(t.TempDir(), "AuthKey_TEST.p8")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(p8Path, pemBytes, 0o600); err != nil {
		t.Fatalf("write p8: %v", err)
	}

	apns, err := NewAPNsNotifier(APNsConfig{
		KeyPath:  p8Path,
		KeyID:    "KEY1234567",
		TeamID:   "TEAM123456",
		BundleID: "com.siligo.ios",
	})
	if err != nil || apns == nil {
		t.Fatalf("NewAPNsNotifier: %v", err)
	}

	alertRaw, err := BuildAlertPayload(Notification{
		Category:  CategoryApproval,
		Title:     "Claude Code · mbp",
		Body:      "请求授权执行 git push",
		Event:     protocol.EventApprovalRequested,
		SessionID: "sess-claude",
		PermID:    "perm-01",
		MachineID: "mbp",
		Provider:  protocol.ProviderClaude,
		Seq:       42,
	})
	if err != nil {
		t.Fatalf("BuildAlertPayload: %v", err)
	}
	if !strings.Contains(string(alertRaw), `"category":"SILIGO_APPROVAL"`) || !strings.Contains(string(alertRaw), `"permId":"perm-01"`) {
		t.Fatalf("unexpected alert payload: %s", string(alertRaw))
	}

	laRaw, err := BuildLiveActivityPayload(LiveActivityUpdate{
		SessionID:  "sess-agy",
		Status:     "running",
		StepText:   "go test ./...",
		CtxPct:     32,
		ElapsedSec: 14,
	}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("BuildLiveActivityPayload: %v", err)
	}
	if !strings.Contains(string(laRaw), `"event":"update"`) || !strings.Contains(string(laRaw), `"ctxPct":32`) {
		t.Fatalf("unexpected liveactivity payload: %s", string(laRaw))
	}
}

func TestRelayBarkAndMultiNotifier(t *testing.T) {
	var relayHits, barkHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/notify":
			if r.Header.Get("Authorization") != "Bearer relay-sec" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			relayHits.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/bark-key":
			barkHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	multi := NewMultiNotifier(NewRelayNotifier(srv.URL, "relay-sec"), NewBarkNotifier())
	devices := []protocol.APNsDeviceRegistration{
		{
			DeviceID:          "iphone-1",
			APNsToken:         "apns-abc",
			LiveActivityToken: "la-xyz",
			SessionID:         "sess-1",
			BarkURL:           srv.URL + "/bark-key",
		},
	}

	if err := multi.Notify(context.Background(), devices, Notification{
		Category:  CategoryTurnDone,
		Title:     "Done",
		Body:      "Tests passed",
		SessionID: "sess-1",
	}); err != nil {
		t.Fatalf("multi.Notify: %v", err)
	}
	if err := multi.UpdateLiveActivity(context.Background(), devices, LiveActivityUpdate{
		SessionID: "sess-1",
		Status:    "running",
		StepText:  "building",
	}); err != nil {
		t.Fatalf("multi.UpdateLiveActivity: %v", err)
	}

	if relayHits.Load() != 2 || barkHits.Load() != 1 {
		t.Fatalf("expected relayHits=2 barkHits=1, got relay=%d bark=%d", relayHits.Load(), barkHits.Load())
	}
}

func TestBuildLiveActivityEndEventAndRelay410InvalidToken(t *testing.T) {
	endRaw, err := BuildLiveActivityPayload(LiveActivityUpdate{
		SessionID: "sess-1",
		Status:    "idle",
		StepText:  "done",
		Event:     "end",
	}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("BuildLiveActivityPayload end: %v", err)
	}
	if !strings.Contains(string(endRaw), `"event":"end"`) {
		t.Fatalf("expected event=end in payload: %s", string(endRaw))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(`{"ok":false,"apnsStatus":410,"reason":"Unregistered","invalidToken":true}`))
	}))
	defer srv.Close()

	multi := NewMultiNotifier(NewRelayNotifier(srv.URL, "sec"))
	devs := []protocol.APNsDeviceRegistration{
		{
			DeviceID:          "ios-stale",
			APNsToken:         "tok-apns-old",
			LiveActivityToken: "tok-la-old",
			SessionID:         "sess-1",
			Environment:       "sandbox",
		},
	}

	errAlert := multi.Notify(context.Background(), devs, Notification{
		Category:  CategoryTurnDone,
		Title:     "Done",
		Body:      "ok",
		SessionID: "sess-1",
	})
	invalidAlert := ExtractInvalidTokenErrors(errAlert)
	if len(invalidAlert) != 1 || invalidAlert[0].DeviceID != "ios-stale" || invalidAlert[0].Kind != TokenKindAPNs || invalidAlert[0].Token != "tok-apns-old" || invalidAlert[0].Reason != "Unregistered" {
		t.Fatalf("unexpected alert invalid tokens: %+v (err=%v)", invalidAlert, errAlert)
	}

	errLA := multi.UpdateLiveActivity(context.Background(), devs, LiveActivityUpdate{
		SessionID: "sess-1",
		Status:    "running",
		StepText:  "testing",
	})
	invalidLA := ExtractInvalidTokenErrors(errLA)
	if len(invalidLA) != 1 || invalidLA[0].DeviceID != "ios-stale" || invalidLA[0].Kind != TokenKindLiveActivity || invalidLA[0].Token != "tok-la-old" {
		t.Fatalf("unexpected liveactivity invalid tokens: %+v (err=%v)", invalidLA, errLA)
	}

	// DeviceTokenNotForTopic (HTTP 400 from old bundle token) must also produce InvalidTokenError.
	topicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"apnsStatus":400,"reason":"DeviceTokenNotForTopic","invalidToken":false}`))
	}))
	defer topicSrv.Close()
	topicRelay := NewRelayNotifier(topicSrv.URL, "sec")
	errTopic := topicRelay.Notify(context.Background(), devs, Notification{
		Category:  CategoryTurnDone,
		Title:     "Done",
		Body:      "ok",
		SessionID: "sess-1",
	})
	invalidTopic := ExtractInvalidTokenErrors(errTopic)
	if len(invalidTopic) != 1 || invalidTopic[0].DeviceID != "ios-stale" || invalidTopic[0].Reason != "DeviceTokenNotForTopic" || invalidTopic[0].Status != http.StatusBadRequest {
		t.Fatalf("expected DeviceTokenNotForTopic to return InvalidTokenError, got %+v (err=%v)", invalidTopic, errTopic)
	}
}
