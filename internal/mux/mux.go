package mux

import (
	"context"
	"time"
)

// PaneInfo describes a single terminal pane discovered from the underlying multiplexer.
type PaneInfo struct {
	ID            string
	Session       string
	Window        int
	WindowName    string
	Index         int
	Pid           int
	Tty           string
	Title         string
	Cwd           string
	ForegroundCmd string
}

// CreatePaneOpts configures launching a new pane or window.
type CreatePaneOpts struct {
	Session    string
	WindowName string
	Cwd        string
	Command    string
}

// TerminalFrame carries incremental terminal output from a subscribed pane.
type TerminalFrame struct {
	PaneID   string
	Data     []byte
	SeqNo    uint64
	Cols     int
	Rows     int
	Snapshot bool
	TS       time.Time
}

// Multiplexer abstracts terminal multiplexing (tmux in M2, optional rmux later).
type Multiplexer interface {
	ListPanes(ctx context.Context) ([]PaneInfo, error)
	CreatePane(ctx context.Context, opts CreatePaneOpts) (PaneInfo, error)
	KillPane(ctx context.Context, paneID string) error
	SendText(ctx context.Context, paneID string, text string, enterDelay time.Duration) error
	SendKey(ctx context.Context, paneID string, keys ...string) error
	StreamOutput(ctx context.Context, paneID string) (<-chan TerminalFrame, error)
}

// Capturer is an optional interface implemented by multiplexers that support capturing recent screen text.
type Capturer interface {
	CapturePane(ctx context.Context, paneID string, lines int, keepANSI bool) (string, error)
}

// SendTextOptions configures advanced text injection (bracketed paste, custom submit keys like Alt+M).
type SendTextOptions struct {
	Enter          bool
	EnterDelay     time.Duration
	BracketedPaste bool
	SubmitKeys     []string
}

// RichTextSender is an optional interface implemented by multiplexers that support custom submit keys.
type RichTextSender interface {
	SendTextWithOpts(ctx context.Context, paneID, text string, opts SendTextOptions) error
}

// RawInputSender injects raw PTY bytes (e.g. from a VT100 terminal emulator) without appending Enter.
type RawInputSender interface {
	SendRawInput(ctx context.Context, paneID string, data []byte) error
}

// TerminalSnapshotter captures a VT100-ready visible screen snapshot with exact geometry and cursor position.
type TerminalSnapshotter interface {
	CaptureTerminalSnapshot(ctx context.Context, paneID string) (TerminalFrame, error)
}

// PaneResizer resizes a tmux pane when explicitly requested by a client.
type PaneResizer interface {
	ResizePane(ctx context.Context, paneID string, cols, rows int) error
}

// PaneResizeRestorer restores a window/pane back to automatic client sizing after mobile resize.
type PaneResizeRestorer interface {
	RestorePaneSize(ctx context.Context, paneID string) error
}

// TmuxAdmin is an optional interface for raw session/window management beyond the 6-method Multiplexer core.
type TmuxAdmin interface {
	CreateSession(ctx context.Context, name, windowName, cwd, command string, waitMs int) (PaneInfo, string, error)
	CreateWindow(ctx context.Context, session, windowName, cwd, command string, waitMs int) (PaneInfo, string, error)
	RunCommandInPane(ctx context.Context, paneID, command string, waitMs, captureLines int) (PaneInfo, string, error)
	KillSession(ctx context.Context, name string) error
}
