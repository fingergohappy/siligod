package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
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
	if !strings.HasPrefix(vt, "\x1b[0m\x1b[2J\x1b[3J\x1b[H\x1b[?7l") {
		t.Fatalf("missing VT100 reset+3J+DECAWM-off prefix: %q", vt[:30])
	}
	if !strings.Contains(vt, "line-00\r\n") || !strings.Contains(vt, "line-99") {
		t.Fatalf("expected CRLF lines and scrollback lines > rows preserved")
	}
	if !strings.HasSuffix(vt, "\x1b[?7h\x1b[0m\x1b[13;6H") {
		t.Fatalf("expected DECAWM-on + cursor at 13;6, got suffix %q", vt[len(vt)-25:])
	}
}

func TestControlFrameCoalescer(t *testing.T) {
	origWin := controlCoalesceWindow
	origCursor := controlCursorHiddenHold
	origSync := controlSyncOutputHold
	origLayout := controlLayoutDebounce
	controlCoalesceWindow = 15 * time.Millisecond
	controlCursorHiddenHold = 45 * time.Millisecond
	controlSyncOutputHold = 70 * time.Millisecond
	controlLayoutDebounce = 30 * time.Millisecond
	t.Cleanup(func() {
		controlCoalesceWindow = origWin
		controlCursorHiddenHold = origCursor
		controlSyncOutputHold = origSync
		controlLayoutDebounce = origLayout
	})

	runCase := func(t *testing.T, feed func(evCh chan<- controlEvent), captureSnap func(context.Context) (mux.TerminalFrame, error)) []mux.TerminalFrame {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		evCh := make(chan controlEvent, 64)
		var out []mux.TerminalFrame
		var seq uint64
		cols, rows := 105, 46
		go func() {
			defer close(evCh)
			feed(evCh)
		}()
		err := runControlCoalesceLoop(
			ctx,
			"%31",
			evCh,
			&cols,
			&rows,
			func() uint64 { seq++; return seq },
			captureSnap,
			func(f mux.TerminalFrame) bool {
				out = append(out, f)
				return true
			},
		)
		if err != nil {
			t.Fatalf("runControlCoalesceLoop: %v", err)
		}
		return out
	}

	t.Run("merges rapid burst within coalesce window", func(t *testing.T) {
		frames := runCase(t, func(evCh chan<- controlEvent) {
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("part1-")}
			time.Sleep(3 * time.Millisecond)
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("part2-")}
			time.Sleep(3 * time.Millisecond)
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("part3")}
			time.Sleep(30 * time.Millisecond)
		}, nil)
		if len(frames) != 1 || string(frames[0].Data) != "part1-part2-part3" || frames[0].Cols != 105 || frames[0].Rows != 46 {
			t.Fatalf("expected 1 coalesced frame, got %d: %+v", len(frames), frames)
		}
	})

	t.Run("holds split DEC 2026 sync output into one atomic frame", func(t *testing.T) {
		frames := runCase(t, func(evCh chan<- controlEvent) {
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("\x1b[?2026h\x1b[2Jfirst-half")}
			time.Sleep(25 * time.Millisecond) // longer than 15ms normal window, shorter than 70ms sync hold
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("-second-half\x1b[?2026l")}
			time.Sleep(25 * time.Millisecond)
		}, nil)
		if len(frames) != 1 || string(frames[0].Data) != "\x1b[?2026h\x1b[2Jfirst-half-second-half\x1b[?2026l" {
			t.Fatalf("expected 1 atomic DEC 2026 frame, got %d: %+v", len(frames), frames)
		}
	})

	t.Run("holds split cursor-hidden agy redraw into one atomic frame", func(t *testing.T) {
		frames := runCase(t, func(evCh chan<- controlEvent) {
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("\x1b[?25l\x1b[40Aline1")}
			time.Sleep(22 * time.Millisecond) // longer than 15ms normal window, shorter than 45ms cursor hold
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("line2\x1b[?25h")}
			time.Sleep(25 * time.Millisecond)
		}, nil)
		if len(frames) != 1 || string(frames[0].Data) != "\x1b[?25l\x1b[40Aline1line2\x1b[?25h" {
			t.Fatalf("expected 1 atomic cursor-hidden frame, got %d: %+v", len(frames), frames)
		}
	})

	t.Run("flushes unclosed DEC 2026 after max hold without hanging", func(t *testing.T) {
		frames := runCase(t, func(evCh chan<- controlEvent) {
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("\x1b[?2026hunclosed")}
			time.Sleep(95 * time.Millisecond)
		}, nil)
		if len(frames) != 1 || string(frames[0].Data) != "\x1b[?2026hunclosed" {
			t.Fatalf("expected unclosed sync frame to flush at hold deadline, got %d: %+v", len(frames), frames)
		}
	})

	t.Run("layout change flushes old size and emits debounced snapshot with new size", func(t *testing.T) {
		frames := runCase(t, func(evCh chan<- controlEvent) {
			evCh <- controlEvent{kind: controlEventOutput, data: []byte("before-resize")}
			evCh <- controlEvent{kind: controlEventLayout, cols: 80, rows: 30}
			time.Sleep(60 * time.Millisecond)
		}, func(_ context.Context) (mux.TerminalFrame, error) {
			return mux.TerminalFrame{
				PaneID:   "%31",
				Data:     []byte("\x1b[0m\x1b[2J\x1b[3J\x1b[H\x1b[?7lresized\x1b[?7h\x1b[0m\x1b[1;1H"),
				Cols:     80,
				Rows:     30,
				Snapshot: true,
			}, nil
		})
		if len(frames) != 2 {
			t.Fatalf("expected 2 frames (old output + layout snapshot), got %d: %+v", len(frames), frames)
		}
		if frames[0].Snapshot || frames[0].Cols != 105 || frames[0].Rows != 46 || string(frames[0].Data) != "before-resize" {
			t.Fatalf("unexpected pre-resize frame: %+v", frames[0])
		}
		if !frames[1].Snapshot || frames[1].Cols != 80 || frames[1].Rows != 30 {
			t.Fatalf("unexpected post-layout snapshot frame: %+v", frames[1])
		}
	})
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

	// Verify ResizePane works on single-pane window (via resize-window) and RestorePaneSize unsets window-size manual.
	if err := drv.ResizePane(ctx, pane.ID, 90, 30); err != nil {
		t.Fatalf("ResizePane single-pane: %v", err)
	}
	snapSingle, err := drv.CaptureTerminalSnapshot(ctx, pane.ID)
	if err != nil || snapSingle.Cols != 90 || snapSingle.Rows != 30 {
		t.Fatalf("single-pane resize expected 90x30, got %dx%d err=%v", snapSingle.Cols, snapSingle.Rows, err)
	}
	if wsOut, _, err := drv.run(ctx, 3*time.Second, "show-window-options", "-t", pane.ID, "-v", "window-size"); err != nil || strings.TrimSpace(wsOut) != "manual" {
		t.Fatalf("expected window-size=manual after resize-window, got %q err=%v", strings.TrimSpace(wsOut), err)
	}
	if err := drv.RestorePaneSize(ctx, pane.ID); err != nil {
		t.Fatalf("RestorePaneSize: %v", err)
	}
	if wsOut, _, _ := drv.run(ctx, 3*time.Second, "show-window-options", "-t", pane.ID, "-v", "window-size"); strings.TrimSpace(wsOut) != "" {
		t.Fatalf("expected window-size unset after RestorePaneSize, got %q", strings.TrimSpace(wsOut))
	}
	if err := drv.ResizePane(ctx, pane.ID, 90, 30); err != nil {
		t.Fatalf("ResizePane before split: %v", err)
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

func TestKillPaneReapsStubbornSubtree(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}

	// Self-protection guard: collectPaneVictims must never return os.Getpid().
	selfVictims := collectPaneVictims(context.Background(), []mux.PaneInfo{{ID: "%0", Pid: os.Getpid()}})
	for _, v := range selfVictims {
		if v.pid == os.Getpid() {
			t.Fatalf("collectPaneVictims must never include current process %d", os.Getpid())
		}
	}

	sock := fmt.Sprintf("siligod-reap-%d", time.Now().UnixNano())
	drv := NewIsolatedDriver(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cleanCancel()
		_ = drv.KillServer(cleanCtx)
	})

	pane, err := drv.CreatePane(ctx, mux.CreatePaneOpts{
		Session: "reap_test",
		Cwd:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreatePane: %v", err)
	}

	// Start a background child process that ignores both SIGHUP and SIGTERM.
	cmd := `sh -c 'trap "" HUP TERM; sleep 60; sleep 60' </dev/null >/dev/null 2>&1 & printf 'STUBBORN_PID=%d\n' $!`
	if err := drv.SendText(ctx, pane.ID, cmd, 50*time.Millisecond); err != nil {
		t.Fatalf("SendText: %v", err)
	}

	pidRe := regexp.MustCompile(`STUBBORN_PID=(\d+)`)
	var childPID int
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		capText, _ := drv.CapturePane(ctx, pane.ID, 30, false)
		if m := pidRe.FindStringSubmatch(capText); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 1 {
				childPID = n
				break
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	if childPID <= 1 {
		t.Fatalf("failed to capture stubborn child PID from pane")
	}
	t.Cleanup(func() {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
	})
	if err := syscall.Kill(childPID, 0); err != nil {
		t.Fatalf("expected stubborn child PID %d to be alive before KillPane: %v", childPID, err)
	}

	if err := drv.KillPane(ctx, pane.ID); err != nil {
		t.Fatalf("KillPane: %v", err)
	}

	reapDeadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(reapDeadline) {
		if err := syscall.Kill(childPID, 0); err != nil {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("expected stubborn child PID %d (ignoring SIGHUP+SIGTERM) to be reaped by KillPane", childPID)
}

func TestLiveRmuxIntegration(t *testing.T) {
	if _, err := exec.LookPath("rmux"); err != nil {
		t.Skip("rmux binary not installed")
	}
	sock := fmt.Sprintf("siligod-rmux-test-%d", time.Now().UnixNano())
	drv := NewIsolatedDriverWithBin("rmux", sock)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _, _ = drv.run(context.Background(), 3*time.Second, "kill-server")
	})

	pane, _, err := drv.CreateSession(ctx, "rmux-demo", "main", "/tmp", "sh", 300)
	if err != nil {
		t.Fatalf("rmux CreateSession: %v", err)
	}
	if !IsPaneID(pane.ID) {
		t.Fatalf("unexpected rmux pane ID: %q", pane.ID)
	}

	panes, err := drv.ListPanes(ctx)
	if err != nil || len(panes) == 0 {
		t.Fatalf("rmux ListPanes: panes=%+v err=%v", panes, err)
	}

	if err := drv.SendText(ctx, pane.ID, "echo RMUX_SILIGOD_CHECK", 50*time.Millisecond); err != nil {
		t.Fatalf("rmux SendText: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		capText, capErr := drv.CapturePane(ctx, pane.ID, 30, false)
		if capErr != nil {
			t.Fatalf("rmux CapturePane: %v", capErr)
		}
		if strings.Contains(capText, "RMUX_SILIGOD_CHECK") {
			seen = true
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !seen {
		t.Fatalf("did not observe RMUX_SILIGOD_CHECK in rmux CapturePane")
	}

	if snap, err := drv.CaptureTerminalSnapshot(ctx, pane.ID); err != nil {
		t.Fatalf("rmux CaptureTerminalSnapshot: %v", err)
	} else if len(snap.Data) == 0 {
		t.Fatalf("rmux CaptureTerminalSnapshot returned empty data")
	}

	if err := drv.ResizePane(ctx, pane.ID, 100, 30); err != nil {
		t.Fatalf("rmux ResizePane: %v", err)
	}

	if err := drv.KillPane(ctx, pane.ID); err != nil {
		t.Fatalf("rmux KillPane: %v", err)
	}
}
