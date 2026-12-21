package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sideshow/apns2"
	"github.com/sideshow/apns2/token"
	"github.com/fingergohappy/siligod/internal/protocol"
)

// APNsConfig holds Apple Push Notification service JWT (.p8) credentials.
type APNsConfig struct {
	KeyPath  string
	KeyID    string
	TeamID   string
	BundleID string
}

// APNsNotifier sends native HTTP/2 APNs alerts and ActivityKit Live Activity updates.
type APNsNotifier struct {
	bundleID string
	prod     *apns2.Client
	dev      *apns2.Client
}

// NewAPNsNotifier loads an ECDSA .p8 key and constructs sandbox + production APNs HTTP/2 clients.
func NewAPNsNotifier(cfg APNsConfig) (*APNsNotifier, error) {
	if strings.TrimSpace(cfg.KeyPath) == "" || strings.TrimSpace(cfg.KeyID) == "" ||
		strings.TrimSpace(cfg.TeamID) == "" || strings.TrimSpace(cfg.BundleID) == "" {
		return nil, errors.New("apns keyPath, keyId, teamId, and bundleId are all required")
	}
	authKey, err := token.AuthKeyFromFile(cfg.KeyPath)
	if err != nil {
		return nil, fmt.Errorf("load apns p8 key: %w", err)
	}
	tok := &token.Token{
		AuthKey: authKey,
		KeyID:   cfg.KeyID,
		TeamID:  cfg.TeamID,
	}
	return &APNsNotifier{
		bundleID: cfg.BundleID,
		prod:     apns2.NewTokenClient(tok).Production(),
		dev:      apns2.NewTokenClient(tok).Development(),
	}, nil
}

// BuildAlertPayload constructs the exact APNs JSON payload defined in PROTOCOL.md §7.2.
func BuildAlertPayload(n Notification) ([]byte, error) {
	siligoMeta := map[string]any{
		"event":     n.Event,
		"sessionId": n.SessionID,
		"machineId": n.MachineID,
		"provider":  string(n.Provider),
		"seq":       n.Seq,
	}
	if n.PermID != "" {
		siligoMeta["permId"] = n.PermID
	}
	if n.AskID != "" {
		siligoMeta["askId"] = n.AskID
	}
	doc := map[string]any{
		"aps": map[string]any{
			"alert": map[string]any{
				"title": n.Title,
				"body":  n.Body,
			},
			"category":           n.Category,
			"sound":              "default",
			"interruption-level": "time-sensitive",
		},
		"siligo": siligoMeta,
	}
	return json.Marshal(doc)
}

// BuildLiveActivityPayload constructs the ActivityKit Push-to-Update payload defined in PROTOCOL.md §7.3.
func BuildLiveActivityPayload(u LiveActivityUpdate, now time.Time) ([]byte, error) {
	event := strings.TrimSpace(u.Event)
	if event == "" {
		event = "update"
	}
	doc := map[string]any{
		"aps": map[string]any{
			"timestamp": now.Unix(),
			"event":     event,
			"content-state": map[string]any{
				"status":        u.Status,
				"stepText":      u.StepText,
				"ctxPct":        u.CtxPct,
				"elapsedSec":    u.ElapsedSec,
				"pendingAction": u.PendingAction,
			},
		},
	}
	return json.Marshal(doc)
}

func (a *APNsNotifier) clientFor(env string) *apns2.Client {
	if strings.EqualFold(strings.TrimSpace(env), "sandbox") {
		return a.dev
	}
	return a.prod
}

func (a *APNsNotifier) Notify(ctx context.Context, devices []protocol.APNsDeviceRegistration, n Notification) error {
	payload, err := BuildAlertPayload(n)
	if err != nil {
		return err
	}
	var errs []error
	for _, dev := range devices {
		if strings.TrimSpace(dev.APNsToken) == "" {
			continue
		}
		note := &apns2.Notification{
			DeviceToken: dev.APNsToken,
			Topic:       a.bundleID,
			PushType:    apns2.PushTypeAlert,
			Priority:    apns2.PriorityHigh,
			Payload:     payload,
		}
		res, err := a.clientFor(dev.Environment).PushWithContext(ctx, note)
		if err != nil {
			errs = append(errs, fmt.Errorf("apns push %s: %w", dev.DeviceID, err))
		} else if !res.Sent() {
			if res.StatusCode == http.StatusGone || res.Reason == apns2.ReasonUnregistered || res.Reason == apns2.ReasonBadDeviceToken || res.Reason == apns2.ReasonDeviceTokenNotForTopic {
				errs = append(errs, &InvalidTokenError{
					DeviceID: dev.DeviceID,
					Kind:     TokenKindAPNs,
					Token:    dev.APNsToken,
					Status:   res.StatusCode,
					Reason:   res.Reason,
				})
			} else {
				errs = append(errs, fmt.Errorf("apns rejected %s (%d %s)", dev.DeviceID, res.StatusCode, res.Reason))
			}
		}
	}
	return errors.Join(errs...)
}

func (a *APNsNotifier) UpdateLiveActivity(ctx context.Context, devices []protocol.APNsDeviceRegistration, u LiveActivityUpdate) error {
	payload, err := BuildLiveActivityPayload(u, time.Now())
	if err != nil {
		return err
	}
	topic := a.bundleID + ".push-type.liveactivity"
	var errs []error
	for _, dev := range devices {
		if strings.TrimSpace(dev.LiveActivityToken) == "" {
			continue
		}
		if dev.SessionID != "" && u.SessionID != "" && dev.SessionID != u.SessionID {
			continue
		}
		note := &apns2.Notification{
			DeviceToken: dev.LiveActivityToken,
			Topic:       topic,
			PushType:    apns2.PushTypeLiveActivity,
			Priority:    apns2.PriorityHigh,
			Payload:     payload,
		}
		res, err := a.clientFor(dev.Environment).PushWithContext(ctx, note)
		if err != nil {
			errs = append(errs, fmt.Errorf("apns liveactivity %s: %w", dev.DeviceID, err))
		} else if !res.Sent() {
			if res.StatusCode == http.StatusGone || res.Reason == apns2.ReasonUnregistered || res.Reason == apns2.ReasonBadDeviceToken || res.Reason == apns2.ReasonDeviceTokenNotForTopic {
				errs = append(errs, &InvalidTokenError{
					DeviceID: dev.DeviceID,
					Kind:     TokenKindLiveActivity,
					Token:    dev.LiveActivityToken,
					Status:   res.StatusCode,
					Reason:   res.Reason,
				})
			} else {
				errs = append(errs, fmt.Errorf("apns liveactivity rejected %s (%d %s)", dev.DeviceID, res.StatusCode, res.Reason))
			}
		}
	}
	return errors.Join(errs...)
}
