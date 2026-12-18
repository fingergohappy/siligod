package watcher

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/builtins"
)

func TestWatcherFSNotifyAndPiLazyFlush(t *testing.T) {
	dir := t.TempDir()
	cursorFile := filepath.Join(dir, "cursors.json")
	transcript := filepath.Join(dir, "pi-turn1.jsonl")

	var mu sync.Mutex
	var received []provider.ChatEntry
	gotCh := make(chan struct{}, 4)

	w := New(Options{
		Registry:     builtins.DefaultRegistry(),
		CursorPath:   cursorFile,
		Env:          provider.EnvMap{"HOME": dir},
		PollInterval: 5 * time.Second,
		KickDebounce: 50 * time.Millisecond,
		OnEntries: func(_ context.Context, _ Target, entries []provider.ChatEntry) {
			mu.Lock()
			received = append(received, entries...)
			mu.Unlock()
			select {
			case gotCh <- struct{}{}:
			default:
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer w.Stop()

	target := Target{
		SessionID:       "sess-pi-1",
		PaneID:          "%9",
		ProviderID:      protocol.ProviderPi,
		NativeSessionID: "pi-1",
		TranscriptPath:  transcript,
	}
	// Anchor before file exists -> offset=0.
	w.AnchorNow(ctx, target)

	// Flush turn #1 to disk, then kick.
	line1 := `{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"turn one ok"}]}}` + "\n"
	if err := os.WriteFile(transcript, []byte(line1), 0o600); err != nil {
		t.Fatalf("write turn1: %v", err)
	}
	w.Kick(ctx)

	select {
	case <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for turn #1 entries")
	}

	// Now fsnotify is watching transcript: append turn #2 without manual Kick!
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"turn two via fsnotify"}]}}` + "\n")
	_ = f.Close()

	select {
	case <-gotCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fsnotify turn #2 entries")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 || received[0].Text != "turn one ok" || received[1].Text != "turn two via fsnotify" {
		t.Fatalf("unexpected received entries: %+v", received)
	}
}
