package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fingergohappy/siligod/internal/mux"
)

const (
	fieldSep    = "\x1f"
	argvSafeLen = 2000
)

var (
	paneIDRe       = regexp.MustCompile(`^%\d+$`)
	ansiRe         = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	listPaneFormat = strings.Join([]string{
		"#{pane_id}",
		"#{session_name}",
		"#{window_index}",
		"#{window_name}",
		"#{pane_index}",
		"#{pane_current_command}",
		"#{pane_pid}",
		"#{pane_tty}",
		"#{pane_title}",
		"#{pane_current_path}",
	}, fieldSep)
)

// Driver implements mux.Multiplexer, mux.Capturer, and mux.RichTextSender on top of tmux.
type Driver struct {
	Bin        string
	SocketName string // Optional `-L <name>` for isolated tmux server instances (used in tests).

	locksMu   sync.Mutex
	paneLocks map[string]*sync.Mutex
	bufSeq    atomic.Uint64
	frameSeq  atomic.Uint64
}

// NewDriver creates a tmux Driver using the default system tmux socket.
func NewDriver() *Driver {
	return NewDriverWithBin("tmux")
}

// NewDriverWithBin creates a Driver backed by a tmux-compatible multiplexer binary (e.g. "tmux" or "rmux").
func NewDriverWithBin(bin string) *Driver {
	b := strings.TrimSpace(bin)
	if b == "" {
		b = "tmux"
	}
	return &Driver{
		Bin:       b,
		paneLocks: make(map[string]*sync.Mutex),
	}
}

// NewIsolatedDriver creates a tmux Driver targeting a dedicated `-L <socket>` server.
func NewIsolatedDriver(socketName string) *Driver {
	return NewIsolatedDriverWithBin("tmux", socketName)
}

// NewIsolatedDriverWithBin creates a Driver backed by bin targeting a dedicated `-L <socket>` server.
func NewIsolatedDriverWithBin(bin, socketName string) *Driver {
	b := strings.TrimSpace(bin)
	if b == "" {
		b = "tmux"
	}
	return &Driver{
		Bin:        b,
		SocketName: socketName,
		paneLocks:  make(map[string]*sync.Mutex),
	}
}

func (d *Driver) bin() string {
	if strings.TrimSpace(d.Bin) == "" {
		return "tmux"
	}
	return d.Bin
}

func (d *Driver) baseArgs(args ...string) []string {
	if strings.TrimSpace(d.SocketName) != "" {
		out := make([]string, 0, len(args)+2)
		out = append(out, "-L", d.SocketName)
		out = append(out, args...)
		return out
	}
	return args
}

func (d *Driver) lockForPane(paneID string) *sync.Mutex {
	d.locksMu.Lock()
	defer d.locksMu.Unlock()
	if d.paneLocks == nil {
		d.paneLocks = make(map[string]*sync.Mutex)
	}
	mu, ok := d.paneLocks[paneID]
	if !ok {
		mu = &sync.Mutex{}
		d.paneLocks[paneID] = mu
	}
	return mu
}

func (d *Driver) run(ctx context.Context, timeout time.Duration, args ...string) (string, string, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, d.bin(), d.baseArgs(args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (d *Driver) loadBuffer(ctx context.Context, name, content string) error {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, d.bin(), d.baseArgs("load-buffer", "-b", name, "-")...)
	cmd.Stdin = strings.NewReader(content)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("tmux load-buffer: %s", msg)
	}
	return nil
}

// IsPaneID validates that s is a canonical tmux pane ID such as "%12".
func IsPaneID(s string) bool {
	return paneIDRe.MatchString(strings.TrimSpace(s))
}

// ValidateName ensures a tmux session or window name is safe and non-empty.
func ValidateName(raw string) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return "", errors.New("tmux name must not be empty")
	}
	if len([]rune(clean)) > 64 {
		return "", errors.New("tmux name exceeds 64 characters")
	}
	if strings.ContainsAny(clean, ":.\r\n\t\x00") {
		return "", errors.New("tmux name must not contain ':', '.', or control characters")
	}
	return clean, nil
}

// ParseListPanes parses `tmux list-panes -a -F <listPaneFormat>` output.
func ParseListPanes(stdout string) []mux.PaneInfo {
	panes := []mux.PaneInfo{}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var parts []string
		if strings.Contains(line, fieldSep) {
			parts = strings.Split(line, fieldSep)
		} else {
			parts = strings.Split(line, `\037`)
		}
		if len(parts) < 10 {
			continue
		}
		paneID := parts[0]
		pid, err := strconv.Atoi(parts[6])
		if !IsPaneID(paneID) || err != nil {
			continue
		}
		win, _ := strconv.Atoi(parts[2])
		idx, _ := strconv.Atoi(parts[4])
		winName := parts[3]
		if winName == "" {
			winName = parts[2]
		}
		panes = append(panes, mux.PaneInfo{
			ID:            paneID,
			Session:       parts[1],
			Window:        win,
			WindowName:    winName,
			Index:         idx,
			ForegroundCmd: parts[5],
			Pid:           pid,
			Tty:           parts[7],
			Title:         parts[8],
			Cwd:           parts[9],
		})
	}
	return panes
}

// ListPanes returns all panes across all tmux sessions. Returns an empty slice if no server is running.
func (d *Driver) ListPanes(ctx context.Context) ([]mux.PaneInfo, error) {
	stdout, stderr, err := d.run(ctx, 5*time.Second, "list-panes", "-a", "-F", listPaneFormat)
	if err != nil {
		msg := strings.ToLower(strings.TrimSpace(stderr))
		if strings.Contains(msg, "no server running") || strings.Contains(msg, "error connecting") || strings.Contains(msg, "no such file") {
			return []mux.PaneInfo{}, nil
		}
		return nil, fmt.Errorf("tmux list-panes: %s", strings.TrimSpace(stderr))
	}
	return ParseListPanes(stdout), nil
}

// GetPane fetches a single PaneInfo by paneID, or returns nil if not found.
func (d *Driver) GetPane(ctx context.Context, paneID string) (*mux.PaneInfo, error) {
	if !IsPaneID(paneID) {
		return nil, fmt.Errorf("invalid pane id: %q", paneID)
	}
	panes, err := d.ListPanes(ctx)
	if err != nil {
		return nil, err
	}
	for i := range panes {
		if panes[i].ID == paneID {
			p := panes[i]
			return &p, nil
		}
	}
	return nil, nil
}

// PaneAlive reports whether paneID currently exists in tmux.
func (d *Driver) PaneAlive(ctx context.Context, paneID string) bool {
	if !IsPaneID(paneID) {
		return false
	}
	stdout, _, err := d.run(ctx, 3*time.Second, "display-message", "-p", "-t", paneID, "#{pane_id}")
	return err == nil && strings.TrimSpace(stdout) == paneID
}

func (d *Driver) hasSession(ctx context.Context, name string) bool {
	_, _, err := d.run(ctx, 3*time.Second, "has-session", "-t", "="+name)
	return err == nil
}

func resolveCwd(raw string) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return home, nil
	}
	if clean == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		clean = home
	} else if strings.HasPrefix(clean, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		clean = filepath.Join(home, clean[2:])
	}
	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("cwd does not exist: %s", abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("cwd is not a directory: %s", abs)
	}
	return abs, nil
}

// CreatePane opens a new window in an existing session or creates a new detached tmux session.
func (d *Driver) CreatePane(ctx context.Context, opts mux.CreatePaneOpts) (mux.PaneInfo, error) {
	sessionName := strings.TrimSpace(opts.Session)
	if sessionName == "" {
		sessionName = "siligod"
	}
	var err error
	sessionName, err = ValidateName(sessionName)
	if err != nil {
		return mux.PaneInfo{}, err
	}
	winName := strings.TrimSpace(opts.WindowName)
	if winName != "" {
		winName, err = ValidateName(winName)
		if err != nil {
			return mux.PaneInfo{}, err
		}
	}
	cwd, err := resolveCwd(opts.Cwd)
	if err != nil {
		return mux.PaneInfo{}, err
	}

	var args []string
	if d.hasSession(ctx, sessionName) {
		args = []string{"new-window", "-d", "-t", "=" + sessionName + ":", "-c", cwd, "-P", "-F", "#{pane_id}"}
	} else {
		args = []string{"new-session", "-d", "-s", sessionName, "-c", cwd, "-P", "-F", "#{pane_id}"}
	}
	if winName != "" {
		args = append(args, "-n", winName)
	}

	stdout, stderr, err := d.run(ctx, 5*time.Second, args...)
	if err != nil {
		return mux.PaneInfo{}, fmt.Errorf("tmux create pane: %s", strings.TrimSpace(stderr))
	}
	paneID := strings.TrimSpace(stdout)

	if cmd := strings.TrimSpace(opts.Command); cmd != "" {
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
			return mux.PaneInfo{}, ctx.Err()
		}
		if err := d.SendTextWithOpts(ctx, paneID, cmd, mux.SendTextOptions{
			Enter:          true,
			EnterDelay:     60 * time.Millisecond,
			BracketedPaste: false,
		}); err != nil {
			return mux.PaneInfo{}, err
		}
	}

	pane, err := d.GetPane(ctx, paneID)
	if err != nil {
		return mux.PaneInfo{}, err
	}
	if pane == nil {
		return mux.PaneInfo{}, fmt.Errorf("created pane %s not found", paneID)
	}
	return *pane, nil
}

// KillPane closes a single pane by paneID and reaps any surviving descendant processes.
func (d *Driver) KillPane(ctx context.Context, paneID string) error {
	if !IsPaneID(paneID) {
		return fmt.Errorf("invalid pane id: %q", paneID)
	}
	var victims []paneVictim
	if pane, err := d.GetPane(ctx, paneID); err == nil && pane != nil {
		victims = collectPaneVictims(ctx, []mux.PaneInfo{*pane})
	}
	_, stderr, err := d.run(ctx, 4*time.Second, "kill-pane", "-t", paneID)
	if err != nil {
		return fmt.Errorf("tmux kill-pane %s: %s", paneID, strings.TrimSpace(stderr))
	}
	reapPaneVictims(ctx, victims, 600*time.Millisecond)
	return nil
}

// KillSession terminates an entire tmux session by exact name and reaps surviving descendant processes.
func (d *Driver) KillSession(ctx context.Context, name string) error {
	clean, err := ValidateName(name)
	if err != nil {
		return err
	}
	var victims []paneVictim
	if panes, err := d.ListPanes(ctx); err == nil {
		var matching []mux.PaneInfo
		for _, p := range panes {
			if p.Session == clean {
				matching = append(matching, p)
			}
		}
		victims = collectPaneVictims(ctx, matching)
	}
	_, stderr, err := d.run(ctx, 4*time.Second, "kill-session", "-t", "="+clean)
	if err != nil {
		return fmt.Errorf("tmux kill-session %s: %s", clean, strings.TrimSpace(stderr))
	}
	reapPaneVictims(ctx, victims, 600*time.Millisecond)
	return nil
}

// CreateSession explicitly creates a new detached tmux session (erroring if it already exists).
func (d *Driver) CreateSession(ctx context.Context, name, windowName, cwd, command string, waitMs int) (mux.PaneInfo, string, error) {
	cleanName, err := ValidateName(name)
	if err != nil {
		return mux.PaneInfo{}, "", err
	}
	if d.hasSession(ctx, cleanName) {
		return mux.PaneInfo{}, "", fmt.Errorf("tmux session %q already exists", cleanName)
	}
	return d.createAndRun(ctx, mux.CreatePaneOpts{
		Session:    cleanName,
		WindowName: windowName,
		Cwd:        cwd,
		Command:    command,
	}, waitMs)
}

// CreateWindow explicitly creates a new detached window inside an existing tmux session.
func (d *Driver) CreateWindow(ctx context.Context, session, windowName, cwd, command string, waitMs int) (mux.PaneInfo, string, error) {
	cleanSession, err := ValidateName(session)
	if err != nil {
		return mux.PaneInfo{}, "", err
	}
	if !d.hasSession(ctx, cleanSession) {
		return mux.PaneInfo{}, "", fmt.Errorf("tmux session %q does not exist", cleanSession)
	}
	return d.createAndRun(ctx, mux.CreatePaneOpts{
		Session:    cleanSession,
		WindowName: windowName,
		Cwd:        cwd,
		Command:    command,
	}, waitMs)
}

func (d *Driver) createAndRun(ctx context.Context, opts mux.CreatePaneOpts, waitMs int) (mux.PaneInfo, string, error) {
	pane, err := d.CreatePane(ctx, opts)
	if err != nil {
		return mux.PaneInfo{}, "", err
	}
	if strings.TrimSpace(opts.Command) != "" {
		w := clampWaitMs(waitMs, 800)
		if w > 0 {
			select {
			case <-time.After(time.Duration(w) * time.Millisecond):
			case <-ctx.Done():
				return pane, "", ctx.Err()
			}
		}
		if refreshed, _ := d.GetPane(ctx, pane.ID); refreshed != nil {
			pane = *refreshed
		}
		screen, _ := d.CapturePane(ctx, pane.ID, 45, false)
		return pane, screen, nil
	}
	return pane, "", nil
}

// RunCommandInPane sends a command to an existing pane, waits briefly, and captures screen tail.
func (d *Driver) RunCommandInPane(ctx context.Context, paneID, command string, waitMs, captureLines int) (mux.PaneInfo, string, error) {
	paneBefore, err := d.GetPane(ctx, paneID)
	if err != nil {
		return mux.PaneInfo{}, "", err
	}
	if paneBefore == nil {
		return mux.PaneInfo{}, "", fmt.Errorf("pane %s not found", paneID)
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" {
		return mux.PaneInfo{}, "", errors.New("command must not be empty")
	}
	if err := d.SendTextWithOpts(ctx, paneID, cmd, mux.SendTextOptions{
		Enter:          true,
		EnterDelay:     60 * time.Millisecond,
		BracketedPaste: false,
	}); err != nil {
		return mux.PaneInfo{}, "", err
	}
	w := clampWaitMs(waitMs, 800)
	if w > 0 {
		select {
		case <-time.After(time.Duration(w) * time.Millisecond):
		case <-ctx.Done():
			return *paneBefore, "", ctx.Err()
		}
	}
	pane := *paneBefore
	if refreshed, _ := d.GetPane(ctx, paneID); refreshed != nil {
		pane = *refreshed
	}
	if captureLines <= 0 {
		captureLines = 45
	}
	screen, _ := d.CapturePane(ctx, paneID, captureLines, false)
	return pane, screen, nil
}

func clampWaitMs(v, def int) int {
	if v == 0 {
		return def
	}
	if v < 0 {
		return 0
	}
	if v > 10000 {
		return 10000
	}
	return v
}

// KillServer shuts down the tmux server (intended for isolated test sockets).
func (d *Driver) KillServer(ctx context.Context) error {
	_, _, err := d.run(ctx, 3*time.Second, "kill-server")
	return err
}

// SendText injects text into paneID followed by Enter after enterDelay.
func (d *Driver) SendText(ctx context.Context, paneID string, text string, enterDelay time.Duration) error {
	return d.SendTextWithOpts(ctx, paneID, text, mux.SendTextOptions{
		Enter:          true,
		EnterDelay:     enterDelay,
		BracketedPaste: true,
	})
}

// SendTextWithOpts injects literal or bracketed-paste text and optional submit keys serialized per pane.
func (d *Driver) SendTextWithOpts(ctx context.Context, paneID, text string, opts mux.SendTextOptions) error {
	if !IsPaneID(paneID) {
		return fmt.Errorf("invalid pane id: %q", paneID)
	}
	if text == "" {
		return errors.New("text must not be empty")
	}

	mu := d.lockForPane(paneID)
	mu.Lock()
	defer mu.Unlock()

	usePaste := (opts.BracketedPaste && strings.Contains(text, "\n")) || len(text) > argvSafeLen
	if usePaste {
		bufName := fmt.Sprintf("siligod-%d-%d", os.Getpid(), d.bufSeq.Add(1))
		if err := d.loadBuffer(ctx, bufName, text); err != nil {
			return err
		}
		_, stderr, err := d.run(ctx, 5*time.Second, "paste-buffer", "-p", "-r", "-d", "-b", bufName, "-t", paneID)
		if err != nil {
			_, _, _ = d.run(ctx, 2*time.Second, "delete-buffer", "-b", bufName)
			return fmt.Errorf("tmux paste-buffer: %s", strings.TrimSpace(stderr))
		}
	} else {
		_, stderr, err := d.run(ctx, 5*time.Second, "send-keys", "-t", paneID, "-l", "--", text)
		if err != nil {
			return fmt.Errorf("tmux send-keys: %s", strings.TrimSpace(stderr))
		}
	}

	if opts.Enter {
		delay := opts.EnterDelay
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		submitKeys := opts.SubmitKeys
		if len(submitKeys) == 0 {
			submitKeys = []string{"Enter"}
		}
		for i, k := range submitKeys {
			_, stderr, err := d.run(ctx, 3*time.Second, "send-keys", "-t", paneID, k)
			if err != nil {
				return fmt.Errorf("tmux send-keys %s: %s", k, strings.TrimSpace(stderr))
			}
			if i < len(submitKeys)-1 {
				select {
				case <-time.After(60 * time.Millisecond):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	}
	return nil
}

// SendKey sends one or more raw tmux key specifications (e.g. Escape, BTab, C-c, M-m) without Enter.
func (d *Driver) SendKey(ctx context.Context, paneID string, keys ...string) error {
	if !IsPaneID(paneID) {
		return fmt.Errorf("invalid pane id: %q", paneID)
	}
	if len(keys) == 0 {
		return errors.New("keys must not be empty")
	}

	mu := d.lockForPane(paneID)
	mu.Lock()
	defer mu.Unlock()

	for i, k := range keys {
		_, stderr, err := d.run(ctx, 3*time.Second, "send-keys", "-t", paneID, k)
		if err != nil {
			return fmt.Errorf("tmux send-keys %s: %s", k, strings.TrimSpace(stderr))
		}
		if i < len(keys)-1 {
			select {
			case <-time.After(60 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

// SendRawInput injects raw PTY bytes via `tmux send-keys -H` without appending Enter.
func (d *Driver) SendRawInput(ctx context.Context, paneID string, data []byte) error {
	if !IsPaneID(paneID) {
		return fmt.Errorf("invalid pane id: %q", paneID)
	}
	if len(data) == 0 {
		return errors.New("data must not be empty")
	}

	mu := d.lockForPane(paneID)
	mu.Lock()
	defer mu.Unlock()

	const chunkSize = 512
	for offset := 0; offset < len(data); offset += chunkSize {
		end := offset + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[offset:end]
		args := make([]string, 0, 4+len(chunk))
		args = append(args, "send-keys", "-t", paneID, "-H")
		for _, b := range chunk {
			args = append(args, fmt.Sprintf("%02x", b))
		}
		_, stderr, err := d.run(ctx, 5*time.Second, args...)
		if err != nil {
			return fmt.Errorf("tmux send-keys -H: %s", strings.TrimSpace(stderr))
		}
	}
	return nil
}

// ResizePane resizes paneID to cols x rows (clamped to safe bounds).
// For single-pane windows (window_panes <= 1), it uses `tmux resize-window` so the
// window itself shrinks/expands cleanly; for multi-pane splits it uses `tmux resize-pane`.
func (d *Driver) ResizePane(ctx context.Context, paneID string, cols, rows int) error {
	if !IsPaneID(paneID) {
		return fmt.Errorf("invalid pane id: %q", paneID)
	}
	if cols < 20 {
		cols = 20
	} else if cols > 400 {
		cols = 400
	}
	if rows < 5 {
		rows = 5
	} else if rows > 200 {
		rows = 200
	}

	colsStr := strconv.Itoa(cols)
	rowsStr := strconv.Itoa(rows)

	if out, _, qErr := d.run(ctx, 3*time.Second, "display-message", "-p", "-t", paneID, "#{window_panes}\t#{pane_width}\t#{pane_height}"); qErr == nil {
		parts := strings.Split(strings.TrimSpace(out), "\t")
		if len(parts) >= 3 {
			curCols, cErr := strconv.Atoi(strings.TrimSpace(parts[1]))
			curRows, rErr := strconv.Atoi(strings.TrimSpace(parts[2]))
			if cErr == nil && rErr == nil && curCols == cols && curRows == rows {
				return nil
			}
		}
		if len(parts) >= 1 {
			if windowPanes, pErr := strconv.Atoi(strings.TrimSpace(parts[0])); pErr == nil && windowPanes <= 1 {
				if _, _, winErr := d.run(ctx, 3*time.Second, "resize-window", "-t", paneID, "-x", colsStr, "-y", rowsStr); winErr == nil {
					return nil
				}
			}
		}
	}

	_, stderr, err := d.run(ctx, 3*time.Second, "resize-pane", "-t", paneID, "-x", colsStr, "-y", rowsStr)
	if err != nil {
		return fmt.Errorf("tmux resize-pane: %s", strings.TrimSpace(stderr))
	}
	return nil
}

// RestorePaneSize snaps the window back to the attached client's dimensions and clears
// the per-window `window-size manual` pin set by `tmux resize-window`.
func (d *Driver) RestorePaneSize(ctx context.Context, paneID string) error {
	if !IsPaneID(paneID) {
		return fmt.Errorf("invalid pane id: %q", paneID)
	}
	// Best-effort snap back to attached client dimensions first (note: `resize-window -A` itself
	// may set `window-size manual`, so we MUST unset `window-size` AFTERWARD).
	_, _, _ = d.run(ctx, 3*time.Second, "resize-window", "-A", "-t", paneID)
	if _, stderr, err := d.run(ctx, 3*time.Second, "set-window-option", "-u", "-t", paneID, "window-size"); err != nil {
		return fmt.Errorf("tmux unset window-size: %s", strings.TrimSpace(stderr))
	}
	return nil
}

// CapturePane captures the recent visible screen tail of paneID.
func (d *Driver) CapturePane(ctx context.Context, paneID string, lines int, keepANSI bool) (string, error) {
	if !IsPaneID(paneID) {
		return "", fmt.Errorf("invalid pane id: %q", paneID)
	}
	if lines <= 0 {
		lines = 45
	} else if lines > 500 {
		lines = 500
	}
	args := []string{"capture-pane", "-p", "-t", paneID, "-S", fmt.Sprintf("-%d", lines)}
	if keepANSI {
		args = []string{"capture-pane", "-e", "-p", "-t", paneID, "-S", fmt.Sprintf("-%d", lines)}
	}
	stdout, stderr, err := d.run(ctx, 3*time.Second, args...)
	if err != nil {
		return "", fmt.Errorf("tmux capture-pane: %s", strings.TrimSpace(stderr))
	}

	raw := stdout
	if !keepANSI {
		raw = ansiRe.ReplaceAllString(raw, "")
	}
	split := strings.Split(raw, "\n")
	for i := range split {
		split[i] = strings.TrimRight(split[i], " \t\r")
	}
	isBlank := func(s string) bool {
		if keepANSI {
			return strings.TrimSpace(ansiRe.ReplaceAllString(s, "")) == ""
		}
		return strings.TrimSpace(s) == ""
	}
	for len(split) > 0 && isBlank(split[len(split)-1]) {
		split = split[:len(split)-1]
	}
	for len(split) > 0 && isBlank(split[0]) {
		split = split[1:]
	}
	if len(split) > lines {
		split = split[len(split)-lines:]
	}
	return strings.Join(split, "\n"), nil
}
