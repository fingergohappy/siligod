package tmux

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/mux"
)

func TestParseListPanesAndControlModeOctal(t *testing.T) {
	raw := "%12\x1fwork\x1f1\x1fdev\x1f0\x1fzsh\x1f4321\x1f/dev/pts/3\x1ftitle\x1f/tmp/proj\n"
	panes := ParseListPanes(raw)
	if len(panes) != 1 {
		t.Fatalf("expected 1 pane, got %d", len(panes))
	}
	if panes[0].ID != "%12" || panes[0].Session != "work" || panes[0].Pid != 4321 || panes[0].Cwd != "/tmp/proj" {
		t.Fatalf("unexpected pane: %+v", panes[0])
	}

	decoded := string(UnescapeOctalOutput(`\033[32mhello\033[0m\134ok\015\012`))
	want := "\x1b[32mhello\x1b[0m\\ok\r\n"
	if decoded != want {
		t.Fatalf("UnescapeOctalOutput = %q, want %q", decoded, want)
	}

	pid, data, ok := ParseControlOutputLine(`%output %12 hi\015\012`)
	if !ok || pid != "%12" || string(data) != "hi\r\n" {
		t.Fatalf("ParseControlOutputLine %%output: ok=%v pid=%q data=%q", ok, pid, string(data))
	}

	pid2, data2, ok2 := ParseControlOutputLine(`%extended-output %12 0 : ok\012`)
	if !ok2 || pid2 != "%12" || string(data2) != "ok\n" {
		t.Fatalf("ParseControlOutputLine %%extended-output: ok=%v pid=%q data=%q", ok2, pid2, string(data2))
	}

	if _, err := ValidateName("bad:name"); err == nil {
		t.Fatal("expected error for colon in tmux name")
	}

	// Verify FormatVT100Snapshot emits reset+clear-scrollback+CRLF+cursor positioning and preserves scrollback > rows.
	var sb strings.Builder
	for i := 0; i < 100; i++ {
		if i == 10 {
			sb.WriteString("\n")
		} else {
			fmt.Fprintf(&sb, "line-%02d\n", i)
		}
	}
	vt := string(FormatVT100Snapshot(sb.String(), 100, 40, 5, 12))
	if !strings.HasPrefix(vt, "\x1b[0m\x1b[2J\x1b[3J\x1b[H") {
		t.Fatalf("missing VT100 reset+3J prefix: %q", vt[:24])
	}
	if !strings.Contains(vt, "line-00\r\n") || !strings.Contains(vt, "line-99") {
		t.Fatalf("expected CRLF lines and scrollback lines > rows preserved")
	}
	if !strings.HasSuffix(vt, "\x1b[0m\x1b[13;6H") {
		t.Fatalf("expected cursor at 13;6, got suffix %q", vt[len(vt)-20:])
	}
}

func TestIsolatedTmuxEndToEndAndControlModeStream(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	sock := fmt.Sprintf("siligod-test-%d", time.Now().UnixNano())
	drv := NewIsolatedDriver(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cleanCancel()
		_ = drv.KillServer(cleanCtx)
	})

	pane, err := drv.CreatePane(ctx, mux.CreatePaneOpts{
		Session:    "siligod_e2e",
		WindowName: "main",
		Cwd:        t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreatePane: %v", err)
	}
	if !IsPaneID(pane.ID) {
		t.Fatalf("unexpected pane id: %q", pane.ID)
	}

	panes, err := drv.ListPanes(ctx)
	if err != nil || len(panes) != 1 || panes[0].ID != pane.ID {
		t.Fatalf("ListPanes: panes=%+v err=%v", panes, err)
	}

	streamCtx, cancelStream := context.WithCancel(ctx)
	frames, err := drv.StreamOutput(streamCtx, pane.ID)
	if err != nil {
		t.Fatalf("StreamOutput: %v", err)
	}

	// Give tmux -CC a brief moment to attach, then send a unique echo marker via printf
	// so the marker only appears in real shell stdout (never the PTY input echo).
	time.Sleep(300 * time.Millisecond)
	marker := "SILIGOD_CC_MARKER_9876"
	if err := drv.SendText(ctx, pane.ID, "printf '%s_%s\\n' SILIGOD_CC MARKER_9876", 50*time.Millisecond); err != nil {
		t.Fatalf("SendText: %v", err)
	}

	var collected strings.Builder
	deadline := time.After(5 * time.Second)
	found := false
	for !found {
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatalf("stream closed before receiving marker; collected=%q", collected.String())
			}
			collected.Write(f.Data)
			if strings.Contains(collected.String(), marker) {
				found = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for tmux -CC output marker; collected=%q", collected.String())
		}
	}

	cancelStream()
	// Drain until channel closes cleanly.
	for range frames {
	}

	capText, err := drv.CapturePane(ctx, pane.ID, 20, false)
	if err != nil || !strings.Contains(capText, marker) {
		t.Fatalf("CapturePane missing marker: err=%v text=%q", err, capText)
	}

	// Verify CapturePane honors lines > 28 (no hardcoded 28-line cap) and CaptureTerminalSnapshot includes scrollback.
	if err := drv.SendText(ctx, pane.ID, "printf 'HIST_ROW_%02d\\n' $(seq 1 40)", 50*time.Millisecond); err != nil {
		t.Fatalf("SendText seq: %v", err)
	}
	var capMany string
	histDeadline := time.Now().Add(4 * time.Second)
	for {
		capMany, err = drv.CapturePane(ctx, pane.ID, 60, false)
		if err != nil {
			t.Fatalf("CapturePane 60: %v", err)
		}
		if strings.Contains(capMany, "HIST_ROW_40") && len(strings.Split(capMany, "\n")) > 28 {
			break
		}
		if time.Now().After(histDeadline) {
			t.Fatalf("expected CapturePane(60) to return >28 lines containing HIST_ROW_40, got %d lines: %q", len(strings.Split(capMany, "\n")), capMany)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Verify VT100 snapshot returns exact geometry, scrollback history, and snapshot=true.
	snapFrame, err := drv.CaptureTerminalSnapshot(ctx, pane.ID)
	if err != nil || !snapFrame.Snapshot || snapFrame.Cols <= 0 || snapFrame.Rows <= 0 {
		t.Fatalf("CaptureTerminalSnapshot: %+v err=%v", snapFrame, err)
	}
	if !strings.HasPrefix(string(snapFrame.Data), "\x1b[0m\x1b[2J\x1b[3J\x1b[H") {
		t.Fatalf("unexpected VT100 snapshot prefix: %q", string(snapFrame.Data[:min(24, len(snapFrame.Data))]))
	}
	if !strings.Contains(string(snapFrame.Data), "HIST_ROW_01") || !strings.Contains(string(snapFrame.Data), "HIST_ROW_40") {
		t.Fatalf("expected VT100 snapshot to include scrollback HIST_ROW_01..40")
	}

	// Verify SendRawInput injects bytes via -H without appending Enter, then Enter executes it.
	rawMarker := "RAW_HEX_OK_42"
	if err := drv.SendRawInput(ctx, pane.ID, []byte("printf '%s_%s\\n' RAW_HEX OK_42\r")); err != nil {
		t.Fatalf("SendRawInput: %v", err)
	}
	var capRaw string
	rawDeadline := time.Now().Add(3 * time.Second)
	for {
		capRaw, err = drv.CapturePane(ctx, pane.ID, 20, false)
		if err == nil && strings.Contains(capRaw, rawMarker) {
			break
		}
		if time.Now().After(rawDeadline) {
			t.Fatalf("CapturePane missing rawMarker after SendRawInput: err=%v text=%q", err, capRaw)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if err := drv.SendKey(ctx, pane.ID, "C-l"); err != nil {
		t.Fatalf("SendKey: %v", err)
	}

	// Verify ResizePane works on single-pane window (via resize-window) and split window (via resize-pane).
	if err := drv.ResizePane(ctx, pane.ID, 90, 30); err != nil {
		t.Fatalf("ResizePane single-pane: %v", err)
	}
	snapSingle, err := drv.CaptureTerminalSnapshot(ctx, pane.ID)
	if err != nil || snapSingle.Cols != 90 || snapSingle.Rows != 30 {
		t.Fatalf("single-pane resize expected 90x30, got %dx%d err=%v", snapSingle.Cols, snapSingle.Rows, err)
	}

	if _, stderr, err := drv.run(ctx, 3*time.Second, "split-window", "-h", "-t", pane.ID); err != nil {
		t.Fatalf("split-window: %v (%s)", err, stderr)
	}
	if err := drv.ResizePane(ctx, pane.ID, 50, 30); err != nil {
		t.Fatalf("ResizePane split-pane: %v", err)
	}
	snapSplit, err := drv.CaptureTerminalSnapshot(ctx, pane.ID)
	if err != nil || snapSplit.Cols != 50 {
		t.Fatalf("split-pane resize expected cols=50, got %dx%d err=%v", snapSplit.Cols, snapSplit.Rows, err)
	}

	if err := drv.KillPane(ctx, pane.ID); err != nil {
		t.Fatalf("KillPane: %v", err)
	}
}
