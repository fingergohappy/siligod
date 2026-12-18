package watcher

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

// Target describes one tracked session whose native transcript file should be watched.
type Target struct {
	SessionID       string
	PaneID          string
	ProviderID      protocol.ProviderID
	NativeSessionID string
	TranscriptPath  string
	Cwd             string
}

// OnEntriesFunc is invoked whenever new ChatEntry records are read for a session.
type OnEntriesFunc func(ctx context.Context, target Target, entries []provider.ChatEntry)

// Watcher uses fsnotify (inotify/kqueue) + debounced kicks + periodic fallback polling to stream JSONL entries.
type Watcher struct {
	registry       *provider.Registry
	cursorPath     string
	env            provider.EnvMap
	onEntries      OnEntriesFunc
	pollInterval   time.Duration
	kickDebounce   time.Duration
	maxPerTick     int

	mu           sync.Mutex
	targets      map[string]Target // keyed by PaneID
	cursors      map[string]*provider.StreamCursor
	watchedPath  map[string]string // paneID -> watched file path
	awaitingFile map[string]bool   // paneID -> attached before transcript existed; read first file from offset 0
	fsw          *fsnotify.Watcher
	tickMu         sync.Mutex
	kickTimer      *time.Timer
	cancel         context.CancelFunc
	done           chan struct{}
}

// Options configures a Watcher instance.
type Options struct {
	Registry     *provider.Registry
	CursorPath   string
	Env          provider.EnvMap
	OnEntries    OnEntriesFunc
	PollInterval time.Duration
	KickDebounce time.Duration
	MaxPerTick   int
}

// New creates a new transcript Watcher.
func New(opts Options) *Watcher {
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = 20 * time.Second
	}
	kickDebounce := opts.KickDebounce
	if kickDebounce <= 0 {
		kickDebounce = 250 * time.Millisecond
	}
	maxPerTick := opts.MaxPerTick
	if maxPerTick <= 0 {
		maxPerTick = 15
	}
	w := &Watcher{
		registry:     opts.Registry,
		cursorPath:   opts.CursorPath,
		env:          opts.Env,
		onEntries:    opts.OnEntries,
		pollInterval: pollInterval,
		kickDebounce: kickDebounce,
		maxPerTick:   maxPerTick,
		targets:      make(map[string]Target),
		cursors:      make(map[string]*provider.StreamCursor),
		watchedPath:  make(map[string]string),
		awaitingFile: make(map[string]bool),
	}
	w.loadCursors()
	return w
}

// Start launches the fsnotify event loop and fallback periodic polling ticker.
func (w *Watcher) Start(parent context.Context) error {
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		fsw = nil // Non-fatal: fallback timer still covers polling.
	}

	ctx, cancel := context.WithCancel(parent)
	w.mu.Lock()
	w.fsw = fsw
	w.cancel = cancel
	w.done = make(chan struct{})
	w.mu.Unlock()

	go w.loop(ctx, fsw)
	return nil
}

// Stop halts background watching and closes fsnotify handles cleanly.
func (w *Watcher) Stop() {
	w.mu.Lock()
	cancel := w.cancel
	done := w.done
	if w.kickTimer != nil {
		w.kickTimer.Stop()
		w.kickTimer = nil
	}
	w.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (w *Watcher) loop(ctx context.Context, fsw *fsnotify.Watcher) {
	defer func() {
		if fsw != nil {
			_ = fsw.Close()
		}
		w.mu.Lock()
		if w.done != nil {
			close(w.done)
		}
		w.mu.Unlock()
	}()

	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()

	var evCh <-chan fsnotify.Event
	var errCh <-chan error
	if fsw != nil {
		evCh = fsw.Events
		errCh = fsw.Errors
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.Tick(ctx)
		case ev, ok := <-evCh:
			if !ok {
				evCh = nil
				continue
			}
			if ev.Has(fsnotify.Rename) || ev.Has(fsnotify.Remove) {
				w.dropWatchByPath(ev.Name)
			}
			w.Kick(ctx)
		case _, ok := <-errCh:
			if !ok {
				errCh = nil
			}
		}
	}
}

// MarkAwaitingTranscript marks paneID so the next newly discovered transcript file is read from offset 0
// instead of skipping to EOF (prevents swallowing Turn #1 on lazy-flush agents like Pi).
func (w *Watcher) MarkAwaitingTranscript(paneID string) {
	if paneID == "" {
		return
	}
	w.mu.Lock()
	w.awaitingFile[paneID] = true
	w.mu.Unlock()
}

// SetTargets replaces the authoritative set of watched sessions, garbage-collects stale watches,
// and returns true if any target was added, removed, or changed its transcript/session binding.
func (w *Watcher) SetTargets(targets []Target) bool {
	w.mu.Lock()
	next := make(map[string]Target, len(targets))
	changed := false
	for _, t := range targets {
		if t.PaneID != "" {
			next[t.PaneID] = t
			prev, existed := w.targets[t.PaneID]
			if !existed {
				changed = true
				if t.TranscriptPath == "" && t.NativeSessionID == "" {
					w.awaitingFile[t.PaneID] = true
				}
			} else if prev.TranscriptPath != t.TranscriptPath || prev.NativeSessionID != t.NativeSessionID {
				changed = true
			}
		}
	}
	for paneID := range w.targets {
		if _, keep := next[paneID]; !keep {
			changed = true
			delete(w.awaitingFile, paneID)
		}
	}
	for paneID, path := range w.watchedPath {
		if _, keep := next[paneID]; !keep {
			if w.fsw != nil && path != "" {
				_ = w.fsw.Remove(path)
			}
			delete(w.watchedPath, paneID)
		}
	}
	w.targets = next
	w.mu.Unlock()
	return changed
}

// UpsertTarget adds or updates one target without touching other targets.
func (w *Watcher) UpsertTarget(t Target) {
	if t.PaneID == "" {
		return
	}
	w.mu.Lock()
	w.targets[t.PaneID] = t
	w.mu.Unlock()
}

// Forget removes a pane's target, persisted cursor, and fsnotify watch.
func (w *Watcher) Forget(paneID string) {
	w.mu.Lock()
	delete(w.targets, paneID)
	delete(w.cursors, paneID)
	delete(w.awaitingFile, paneID)
	if path, ok := w.watchedPath[paneID]; ok {
		if w.fsw != nil && path != "" {
			_ = w.fsw.Remove(path)
		}
		delete(w.watchedPath, paneID)
	}
	w.mu.Unlock()
	w.saveCursors()
}

// AnchorNow immediately anchors a target's cursor (EOF for existing files, or offset=0 for Pi lazy-flush files)
// without emitting historical messages.
func (w *Watcher) AnchorNow(ctx context.Context, t Target) {
	if w.registry == nil || t.PaneID == "" {
		return
	}
	w.UpsertTarget(t)

	w.tickMu.Lock()
	defer w.tickMu.Unlock()

	p := w.registry.Get(t.ProviderID)
	if p == nil {
		return
	}
	ref := provider.TranscriptRef{
		PaneID:         t.PaneID,
		SessionID:      t.NativeSessionID,
		TranscriptPath: t.TranscriptPath,
		Cwd:            t.Cwd,
	}
	res, err := p.PollTranscript(ctx, ref, nil, w.env)
	if err != nil || res == nil || res.NextCursor == nil {
		w.mu.Lock()
		w.awaitingFile[t.PaneID] = true
		w.mu.Unlock()
		return
	}
	w.mu.Lock()
	c := *res.NextCursor
	w.cursors[t.PaneID] = &c
	if res.Source != "" {
		delete(w.awaitingFile, t.PaneID)
	} else {
		w.awaitingFile[t.PaneID] = true
	}
	w.mu.Unlock()
	if res.Source != "" {
		w.ensureWatch(t.PaneID, res.Source)
	}
	w.saveCursors()
}

// Kick schedules a debounced Tick.
func (w *Watcher) Kick(ctx context.Context) {
	w.mu.Lock()
	if w.kickTimer != nil {
		w.kickTimer.Reset(w.kickDebounce)
		w.mu.Unlock()
		return
	}
	w.kickTimer = time.AfterFunc(w.kickDebounce, func() {
		w.mu.Lock()
		w.kickTimer = nil
		w.mu.Unlock()
		w.Tick(ctx)
	})
	w.mu.Unlock()
}

// Tick polls all registered targets incrementally, attaches fsnotify watches, and emits new entries.
func (w *Watcher) Tick(ctx context.Context) {
	if w.registry == nil {
		return
	}
	w.tickMu.Lock()
	defer w.tickMu.Unlock()

	w.mu.Lock()
	targets := make([]Target, 0, len(w.targets))
	for _, t := range w.targets {
		targets = append(targets, t)
	}
	w.mu.Unlock()

	dirty := false
	for _, t := range targets {
		p := w.registry.Get(t.ProviderID)
		if p == nil {
			continue
		}
		w.mu.Lock()
		prev := w.cursors[t.PaneID]
		awaiting := w.awaitingFile[t.PaneID]
		var prevCopy *provider.StreamCursor
		if prev != nil {
			c := *prev
			prevCopy = &c
		}
		w.mu.Unlock()

		if awaiting && t.TranscriptPath != "" && (prevCopy == nil || prevCopy.File != t.TranscriptPath) {
			prevCopy = &provider.StreamCursor{File: t.TranscriptPath, Offset: 0}
		}

		ref := provider.TranscriptRef{
			PaneID:         t.PaneID,
			SessionID:      t.NativeSessionID,
			TranscriptPath: t.TranscriptPath,
			Cwd:            t.Cwd,
		}
		res, err := p.PollTranscript(ctx, ref, prevCopy, w.env)
		if err != nil || res == nil {
			continue
		}
		if awaiting && res.Source != "" && prevCopy == nil && len(res.Entries) == 0 {
			zeroCursor := &provider.StreamCursor{File: res.Source, Offset: 0}
			if r2, err2 := p.PollTranscript(ctx, ref, zeroCursor, w.env); err2 == nil && r2 != nil {
				res = r2
			}
		}
		if res.Source != "" {
			w.ensureWatch(t.PaneID, res.Source)
			if awaiting {
				w.mu.Lock()
				delete(w.awaitingFile, t.PaneID)
				w.mu.Unlock()
			}
		}
		if res.NextCursor != nil {
			if prevCopy == nil || prevCopy.File != res.NextCursor.File || prevCopy.Offset != res.NextCursor.Offset {
				c := *res.NextCursor
				w.mu.Lock()
				w.cursors[t.PaneID] = &c
				w.mu.Unlock()
				dirty = true
			}
		}
		if len(res.Entries) > 0 && w.onEntries != nil {
			entries := res.Entries
			if len(entries) > w.maxPerTick {
				entries = entries[len(entries)-w.maxPerTick:]
			}
			w.onEntries(ctx, t, entries)
		}
	}

	if dirty {
		w.saveCursors()
	}
}

func (w *Watcher) ensureWatch(paneID, path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fsw == nil || path == "" {
		return
	}
	if prev, ok := w.watchedPath[paneID]; ok {
		if prev == path {
			return
		}
		_ = w.fsw.Remove(prev)
	}
	if err := w.fsw.Add(path); err == nil {
		w.watchedPath[paneID] = path
	}
}

func (w *Watcher) dropWatchByPath(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for paneID, p := range w.watchedPath {
		if p == path {
			if w.fsw != nil {
				_ = w.fsw.Remove(path)
			}
			delete(w.watchedPath, paneID)
		}
	}
}

type cursorFileDoc struct {
	Version int                               `json:"version"`
	Cursors map[string]*provider.StreamCursor `json:"cursors"`
}

func (w *Watcher) loadCursors() {
	if stringsTrim(w.cursorPath) == "" {
		return
	}
	raw, err := os.ReadFile(w.cursorPath)
	if err != nil {
		return
	}
	var doc cursorFileDoc
	if json.Unmarshal(raw, &doc) == nil && doc.Cursors != nil {
		w.cursors = doc.Cursors
	}
}

func (w *Watcher) saveCursors() {
	if stringsTrim(w.cursorPath) == "" {
		return
	}
	w.mu.Lock()
	copyMap := make(map[string]*provider.StreamCursor, len(w.cursors))
	for k, v := range w.cursors {
		if v != nil {
			c := *v
			copyMap[k] = &c
		}
	}
	w.mu.Unlock()

	raw, err := json.MarshalIndent(cursorFileDoc{Version: 1, Cursors: copyMap}, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(w.cursorPath), 0o755)
	tmp := w.cursorPath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, w.cursorPath)
	}
}

func stringsTrim(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
