package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// BarkNotifier sends optional fallback push notifications via Bark HTTP POST.
type BarkNotifier struct {
	client *http.Client
}

// NewBarkNotifier constructs a Bark HTTP fallback Notifier.
func NewBarkNotifier() *BarkNotifier {
	return &BarkNotifier{
		client: &http.Client{Timeout: 6 * time.Second},
	}
}

func (b *BarkNotifier) Notify(ctx context.Context, devices []protocol.APNsDeviceRegistration, n Notification) error {
	var errs []error
	for _, dev := range devices {
		u := strings.TrimSpace(dev.BarkURL)
		if u == "" {
			continue
		}
		body, _ := json.Marshal(map[string]any{
			"title": n.Title,
			"body":  n.Body,
			"group": "SiliGo",
			"url":   "siligo://session/" + n.SessionID,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := b.client.Do(req)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			errs = append(errs, fmt.Errorf("bark status %d", resp.StatusCode))
		}
	}
	return errors.Join(errs...)
}

func (b *BarkNotifier) UpdateLiveActivity(_ context.Context, _ []protocol.APNsDeviceRegistration, _ LiveActivityUpdate) error {
	return nil
}
