package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// RelayNotifier forwards APNs alerts/LiveActivity updates to a stateless official Push Relay
// (used by public App Store users who self-host siligod without possessing the App's .p8 key).
type RelayNotifier struct {
	baseURL string
	token   string
	client  *http.Client
}

// NewRelayNotifier constructs a Push Relay client.
func NewRelayNotifier(baseURL, bearerToken string) *RelayNotifier {
	return &RelayNotifier{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(bearerToken),
		client:  &http.Client{Timeout: 8 * time.Second},
	}
}

func (r *RelayNotifier) Notify(ctx context.Context, devices []protocol.APNsDeviceRegistration, n Notification) error {
	if r.baseURL == "" {
		return nil
	}
	var errs []error
	for _, dev := range devices {
		if strings.TrimSpace(dev.APNsToken) == "" {
			continue
		}
		body, _ := json.Marshal(map[string]any{
			"kind":         "alert",
			"apnsToken":    dev.APNsToken,
			"environment":  dev.Environment,
			"notification": n,
		})
		if err := r.post(ctx, "/v1/notify", body, dev.DeviceID, TokenKindAPNs, dev.APNsToken); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *RelayNotifier) UpdateLiveActivity(ctx context.Context, devices []protocol.APNsDeviceRegistration, u LiveActivityUpdate) error {
	if r.baseURL == "" {
		return nil
	}
	var errs []error
	for _, dev := range devices {
		if strings.TrimSpace(dev.LiveActivityToken) == "" {
			continue
		}
		if dev.SessionID != "" && u.SessionID != "" && dev.SessionID != u.SessionID {
			continue
		}
		body, _ := json.Marshal(map[string]any{
			"kind":              "liveactivity",
			"liveActivityToken": dev.LiveActivityToken,
			"environment":       dev.Environment,
			"update":            u,
		})
		if err := r.post(ctx, "/v1/notify", body, dev.DeviceID, TokenKindLiveActivity, dev.LiveActivityToken); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type relayErrorResponse struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error"`
	APNsStatus   int    `json:"apnsStatus"`
	Reason       string `json:"reason"`
	InvalidToken bool   `json:"invalidToken"`
}

func (r *RelayNotifier) post(ctx context.Context, path string, body []byte, deviceID string, kind TokenKind, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var parsed relayErrorResponse
		_ = json.Unmarshal(rawBody, &parsed)
		reason := strings.TrimSpace(parsed.Reason)
		if reason == "" {
			reason = strings.TrimSpace(parsed.Error)
		}
		if resp.StatusCode == http.StatusGone || parsed.InvalidToken || reason == "Unregistered" || reason == "BadDeviceToken" || reason == "DeviceTokenNotForTopic" {
			return &InvalidTokenError{
				DeviceID: deviceID,
				Kind:     kind,
				Token:    token,
				Status:   resp.StatusCode,
				Reason:   reason,
			}
		}
		detail := reason
		if detail == "" {
			detail = strings.TrimSpace(string(rawBody))
		}
		if detail != "" {
			return fmt.Errorf("push relay %s device=%s status=%d reason=%s", kind, deviceID, resp.StatusCode, detail)
		}
		return fmt.Errorf("push relay %s device=%s status=%d", kind, deviceID, resp.StatusCode)
	}
	return nil
}
