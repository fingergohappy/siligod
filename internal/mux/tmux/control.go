package tmux

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/mux"
)

// UnescapeOctalOutput decodes tmux control-mode `%output` octal escape sequences (`\ooo`) into raw bytes.
func UnescapeOctalOutput(raw string) []byte {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+3 < len(raw) && isOctalDigit(raw[i+1]) && isOctalDigit(raw[i+2]) && isOctalDigit(raw[i+3]) {
			v := (raw[i+1]-'0')*64 + (raw[i+2]-'0')*8 + (raw[i+3] - '0')
			out = append(out, v)
			i += 3
			continue
		}
		out = append(out, raw[i])
	}
	return out
}

func isOctalDigit(b byte) bool {
	return b >= '0' && b <= '7'
}

// ParseControlOutputLine parses tmux `-CC` `%output` and `%extended-output` lines.
func ParseControlOutputLine(line string) (paneID string, data []byte, ok bool) {
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "%output ") {
		rest := line[len("%output "):]
		sp := strings.IndexByte(rest, ' ')
		if sp <= 0 {
			return "", nil, false
		}
		pid := rest[:sp]
		if !IsPaneID(pid) {
			return "", nil, false
		}
		return pid, UnescapeOctalOutput(rest[sp+1:]), true
	}
	if strings.HasPrefix(line, "%extended-output ") {
		rest := line[len("%extended-output "):]
		sp := strings.IndexByte(rest, ' ')
		if sp <= 0 {
			return "", nil, false
		}
		pid := rest[:sp]
		if !IsPaneID(pid) {
			return "", nil, false
		}
		sep := strings.Index(rest[sp+1:], " : ")
		if sep < 0 {
			return "", nil, false
		}
		payload := rest[sp+1+sep+3:]
		return pid, UnescapeOctalOutput(payload), true
	}
	return "", nil, false
}

const (
	defaultSnapshotScrollback = 200
	maxSnapshotScrollback     = 500
)

// FormatVT100Snapshot converts a raw `tmux capture-pane -e -p` (optionally with `-S -N` scrollback)
// capture into a self-contained VT100 reset+CRLF+cursor-position sequence ready to feed into a terminal emulator.
func FormatVT100Snapshot(captured string, cols, rows, cursorX, cursorY int) []byte {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	lines := strings.Split(captured, "\n")
	if strings.HasSuffix(captured, "\n") && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	maxLines := rows + maxSnapshotScrollback
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}

	var buf bytes.Buffer
	buf.Grow(len(captured) + 64)
	// Reset SGR attributes, clear visible display + stale scrollback (\x1b[3J), and move cursor to top-left (1;1).
	buf.WriteString("\x1b[0m\x1b[2J\x1b[3J\x1b[H")
	for i, ln := range lines {
		if i > 0 {
			buf.WriteString("\r\n")
		}
		buf.WriteString(strings.TrimRight(ln, "\r"))
	}
	buf.WriteString("\x1b[0m")

	row1 := cursorY + 1
	if row1 < 1 {
		row1 = 1
	} else if row1 > rows {
		row1 = rows
	}
	col1 := cursorX + 1
	if col1 < 1 {
		col1 = 1
	} else if col1 > cols {
		col1 = cols
	}
	fmt.Fprintf(&buf, "\x1b[%d;%dH", row1, col1)
	return buf.Bytes()
}

func (d *Driver) queryPaneGeometry(ctx context.Context, paneID string) (cols, rows, cursorX, cursorY int, altScreen bool, err error) {
	stdout, stderr, err := d.run(ctx, 3*time.Second, "display-message", "-p", "-t", paneID, "#{pane_width}\t#{pane_height}\t#{cursor_x}\t#{cursor_y}\t#{alternate_on}")
	if err != nil {
		return 80, 24, 0, 0, false, fmt.Errorf("tmux display-message geometry: %s", strings.TrimSpace(stderr))
	}
	parts := strings.Split(strings.TrimSpace(stdout), "\t")
	cols, rows = 80, 24
	if len(parts) >= 2 {
		if v, e := strconv.Atoi(strings.TrimSpace(parts[0])); e == nil && v > 0 {
			cols = v
		}
		if v, e := strconv.Atoi(strings.TrimSpace(parts[1])); e == nil && v > 0 {
			rows = v
		}
	}
	if len(parts) >= 4 {
		if v, e := strconv.Atoi(strings.TrimSpace(parts[2])); e == nil && v >= 0 {
			cursorX = v
		}
		if v, e := strconv.Atoi(strings.TrimSpace(parts[3])); e == nil && v >= 0 {
			cursorY = v
		}
	}
	if len(parts) >= 5 {
		altScreen = strings.TrimSpace(parts[4]) == "1"
	}
	return cols, rows, cursorX, cursorY, altScreen, nil
}

// CaptureTerminalSnapshot captures the exact visible grid (plus up to 200 lines of scrollback
// when not on the alternate screen, with ANSI SGR escapes) and cursor position of paneID
// formatted as a VT100-ready initial snapshot frame.
func (d *Driver) CaptureTerminalSnapshot(ctx context.Context, paneID string) (mux.TerminalFrame, error) {
	if !IsPaneID(paneID) {
		return mux.TerminalFrame{}, fmt.Errorf("invalid pane id: %q", paneID)
	}
	cols, rows, cx, cy, altScreen, geomErr := d.queryPaneGeometry(ctx, paneID)
	if geomErr != nil {
		cols, rows, cx, cy, altScreen = 80, 24, 0, 0, false
	}
	args := []string{"capture-pane", "-e", "-p", "-t", paneID}
	if !altScreen {
		args = append(args, "-S", fmt.Sprintf("-%d", defaultSnapshotScrollback))
	}
	stdout, stderr, err := d.run(ctx, 3*time.Second, args...)
	if err != nil {
		return mux.TerminalFrame{}, fmt.Errorf("tmux capture-pane: %s", strings.TrimSpace(stderr))
	}
	vtBytes := FormatVT100Snapshot(stdout, cols, rows, cx, cy)
	return mux.TerminalFrame{
		PaneID:   paneID,
		Data:     vtBytes,
		SeqNo:    d.frameSeq.Add(1),
		Cols:     cols,
		Rows:     rows,
		Snapshot: true,
		TS:       time.Now().UTC(),
	}, nil
}

// StreamOutput subscribes on-demand to real-time terminal output for paneID using `tmux -CC` control mode.
// Cancelling ctx terminates the control-mode child process cleanly with zero background polling.
func (d *Driver) StreamOutput(ctx context.Context, paneID string) (<-chan mux.TerminalFrame, error) {
	if !IsPaneID(paneID) {
		return nil, fmt.Errorf("invalid pane id: %q", paneID)
	}
	pane, err := d.GetPane(ctx, paneID)
	if err != nil {
		return nil, err
	}
	if pane == nil {
		return nil, fmt.Errorf("pane %s not found", paneID)
	}

	ch := make(chan mux.TerminalFrame, 64)
	sessionName := pane.Session

	go func() {
		defer close(ch)

		curCols, curRows := 80, 24
		// Emit initial VT100-ready visible screen snapshot so the terminal viewer renders immediately.
		if snapFrame, err := d.CaptureTerminalSnapshot(ctx, paneID); err == nil {
			if snapFrame.Cols > 0 {
				curCols = snapFrame.Cols
			}
			if snapFrame.Rows > 0 {
				curRows = snapFrame.Rows
			}
			select {
			case ch <- snapFrame:
			case <-ctx.Done():
				return
			}
		} else if snap, err := d.CapturePane(ctx, paneID, 45, true); err == nil && snap != "" {
			select {
			case ch <- mux.TerminalFrame{
				PaneID:   paneID,
				Data:     FormatVT100Snapshot(snap, curCols, curRows, 0, 0),
				SeqNo:    d.frameSeq.Add(1),
				Cols:     curCols,
				Rows:     curRows,
				Snapshot: true,
				TS:       time.Now().UTC(),
			}:
			case <-ctx.Done():
				return
			}
		}

		backoff := 200 * time.Millisecond
		for {
			if ctx.Err() != nil {
				return
			}
			started := time.Now()
			_ = d.runControlStream(ctx, sessionName, paneID, &curCols, &curRows, ch)
			if ctx.Err() != nil {
				return
			}
			if !d.PaneAlive(ctx, paneID) {
				return
			}
			if time.Since(started) > 5*time.Second {
				backoff = 200 * time.Millisecond
			}
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return
			}
			backoff = min(backoff*2, 2*time.Second)
		}
	}()

	return ch, nil
}

func (d *Driver) runControlStream(ctx context.Context, sessionName, paneID string, curCols, curRows *int, ch chan<- mux.TerminalFrame) error {
	// `-C` runs tmux control mode over pipes without requiring a TTY; `-f ignore-size` prevents resizing the user's window.
	cmd := exec.CommandContext(ctx, d.bin(), d.baseArgs("-C", "attach-session", "-t", "="+sessionName, "-f", "ignore-size")...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return err
	}

	defer func() {
		_, _ = io.WriteString(stdin, "detach-client\n")
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			if strings.HasPrefix(line, "%layout-change ") {
				if c, r, _, _, _, gErr := d.queryPaneGeometry(ctx, paneID); gErr == nil {
					*curCols, *curRows = c, r
				}
			} else if pid, data, ok := ParseControlOutputLine(line); ok && pid == paneID && len(data) > 0 {
				frame := mux.TerminalFrame{
					PaneID:   paneID,
					Data:     bytes.Clone(data),
					SeqNo:    d.frameSeq.Add(1),
					Cols:     *curCols,
					Rows:     *curRows,
					Snapshot: false,
					TS:       time.Now().UTC(),
				}
				select {
				case ch <- frame:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		if err != nil {
			return err
		}
	}
}
