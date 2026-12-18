package push

import (
	"context"
	"errors"
	"fmt"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// Notification category IDs aligned with PROTOCOL.md §7.
const (
	CategoryApproval = "SILIGO_APPROVAL"
	CategoryQuestion = "SILIGO_QUESTION"
	CategoryTurnDone = "SILIGO_TURN_DONE"
	CategoryError    = "SILIGO_ERROR"
)

// Notification describes a high-value offline alert delivered to iOS devices.
type Notification struct {
	Category  string              `json:"category"`
	Title     string              `json:"title"`
	Body      string              `json:"body"`
	Event     string              `json:"event"`
	SessionID string              `json:"sessionId"`
	PermID    string              `json:"permId,omitempty"`
	AskID     string              `json:"askId,omitempty"`
	MachineID string              `json:"machineId,omitempty"`
	Provider  protocol.ProviderID `json:"provider,omitempty"`
	Seq       int64               `json:"seq,omitempty"`
}

// LiveActivityUpdate carries ActivityKit Dynamic Island Push-to-Update content-state.
type LiveActivityUpdate struct {
	SessionID     string  `json:"sessionId"`
	Status        string  `json:"status"`
	StepText      string  `json:"stepText"`
	CtxPct        int     `json:"ctxPct"`
	ElapsedSec    int     `json:"elapsedSec"`
	PendingAction *string `json:"pendingAction"`
	Event         string  `json:"event,omitempty"` // "update" (default) | "end"
}

// TokenKind identifies which push token on a device record became invalid.
type TokenKind string

const (
	TokenKindAPNs         TokenKind = "apns"
	TokenKindLiveActivity TokenKind = "liveactivity"
)

// InvalidTokenError reports that APNs or Push Relay permanently rejected a device's push token
// (e.g. HTTP 410 Unregistered / BadDeviceToken) so callers can clear only that token.
type InvalidTokenError struct {
	DeviceID string
	Kind     TokenKind
	Token    string
	Status   int
	Reason   string
}

func (e *InvalidTokenError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("invalid %s token for device %s (status=%d reason=%s)", e.Kind, e.DeviceID, e.Status, e.Reason)
	}
	return fmt.Sprintf("invalid %s token for device %s (status=%d)", e.Kind, e.DeviceID, e.Status)
}

// ExtractInvalidTokenErrors collects all InvalidTokenError entries from an error tree (including errors.Join).
func ExtractInvalidTokenErrors(err error) []*InvalidTokenError {
	var out []*InvalidTokenError
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		if it, ok := e.(*InvalidTokenError); ok {
			out = append(out, it)
			return
		}
		if u, ok := e.(interface{ Unwrap() []error }); ok {
			for _, child := range u.Unwrap() {
				walk(child)
			}
			return
		}
		if u, ok := e.(interface{ Unwrap() error }); ok {
			walk(u.Unwrap())
		}
	}
	walk(err)
	return out
}

// Notifier abstracts push notification delivery (direct APNs, official Push Relay, Bark fallback).
type Notifier interface {
	Notify(ctx context.Context, devices []protocol.APNsDeviceRegistration, n Notification) error
	UpdateLiveActivity(ctx context.Context, devices []protocol.APNsDeviceRegistration, u LiveActivityUpdate) error
}

// MultiNotifier fans out push notifications to all configured Notifier backends.
type MultiNotifier struct {
	backends []Notifier
}

// NewMultiNotifier creates a fan-out Notifier ignoring nil entries.
func NewMultiNotifier(backends ...Notifier) *MultiNotifier {
	out := make([]Notifier, 0, len(backends))
	for _, b := range backends {
		if b != nil {
			out = append(out, b)
		}
	}
	return &MultiNotifier{backends: out}
}

func (m *MultiNotifier) Notify(ctx context.Context, devices []protocol.APNsDeviceRegistration, n Notification) error {
	var errs []error
	for _, b := range m.backends {
		if err := b.Notify(ctx, devices, n); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *MultiNotifier) UpdateLiveActivity(ctx context.Context, devices []protocol.APNsDeviceRegistration, u LiveActivityUpdate) error {
	var errs []error
	for _, b := range m.backends {
		if err := b.UpdateLiveActivity(ctx, devices, u); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
