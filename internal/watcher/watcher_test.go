package watcher

import (
	"context"
	"fmt"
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

func TestWatcherLazyCreatedTranscriptWithoutPreknownPath(t *testing.T) {
	ctx := context.Background()

	t.Run("emits turn #1 when transcript appears after empty-path attach", func(t *testing.T) {
		dir := t.TempDir()
		var mu sync.Mutex
		var received []provider.ChatEntry
		w := New(Options{
			Registry:   builtins.DefaultRegistry(),
			CursorPath: filepath.Join(dir, "cursors.json"),
			Env:        provider.EnvMap{"HOME": dir},
			OnEntries: func(_ context.Context, _ Target, entries []provider.ChatEntry) {
				mu.Lock()
				received = append(received, entries...)
				mu.Unlock()
			},
		})

		// Attached before Pi creates any .jsonl file (no extension installed).
		if changed := w.SetTargets([]Target{{
			SessionID:  "sess-pi-lazy",
			PaneID:     "%99",
			ProviderID: protocol.ProviderPi,
			Cwd:        dir,
		}}); !changed {
			t.Fatal("expected initial SetTargets to report changed=true")
		}
		w.Tick(ctx)

		// Pi flushes turn #1 (user + assistant) to a brand-new .jsonl file.
		transcript := filepath.Join(dir, "2026-12-18T13-05-53-199Z_new.jsonl")
		content := `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"hh"}]}}` + "\n" +
			`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Hi! How can I help?"}]}}` + "\n"
		if err := os.WriteFile(transcript, []byte(content), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}

		if changed := w.SetTargets([]Target{{
			SessionID:      "sess-pi-lazy",
			PaneID:         "%99",
			ProviderID:     protocol.ProviderPi,
			TranscriptPath: transcript,
			Cwd:            dir,
		}}); !changed {
			t.Fatal("expected SetTargets with discovered transcript to report changed=true")
		}
		w.Tick(ctx)

		mu.Lock()
		defer mu.Unlock()
		if len(received) != 2 || received[0].Role != "user" || received[0].Text != "hh" ||
			received[1].Role != "assistant" || received[1].Text != "Hi! How can I help?" {
			t.Fatalf("expected turn #1 user+assistant emitted without swallow, got %+v", received)
		}
	})

	t.Run("does not replay historical turns for existing file on initial attach", func(t *testing.T) {
		dir := t.TempDir()
		existing := filepath.Join(dir, "existing.jsonl")
		oldContent := `{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"old history"}]}}` + "\n"
		if err := os.WriteFile(existing, []byte(oldContent), 0o600); err != nil {
			t.Fatalf("write existing: %v", err)
		}

		var received []provider.ChatEntry
		w := New(Options{
			Registry:   builtins.DefaultRegistry(),
			CursorPath: filepath.Join(dir, "cursors.json"),
			Env:        provider.EnvMap{"HOME": dir},
			OnEntries: func(_ context.Context, _ Target, entries []provider.ChatEntry) {
				received = append(received, entries...)
			},
		})

		w.SetTargets([]Target{{
			SessionID:      "sess-pi-existing",
			PaneID:         "%98",
			ProviderID:     protocol.ProviderPi,
			TranscriptPath: existing,
			Cwd:            dir,
		}})
		w.Tick(ctx)

		if len(received) != 0 {
			t.Fatalf("expected existing file to anchor at EOF without replaying history, got %+v", received)
		}
	})

	t.Run("reads new file from offset 0 after MarkAwaitingTranscript rotation", func(t *testing.T) {
		dir := t.TempDir()
		oldFile := filepath.Join(dir, "old.jsonl")
		newFile := filepath.Join(dir, "new.jsonl")
		_ = os.WriteFile(oldFile, []byte(`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"yesterday"}]}}`+"\n"), 0o600)

		var received []provider.ChatEntry
		w := New(Options{
			Registry:   builtins.DefaultRegistry(),
			CursorPath: filepath.Join(dir, "cursors.json"),
			Env:        provider.EnvMap{"HOME": dir},
			OnEntries: func(_ context.Context, _ Target, entries []provider.ChatEntry) {
				received = append(received, entries...)
			},
		})
		w.SetTargets([]Target{{
			SessionID:      "sess-pi-rot",
			PaneID:         "%97",
			ProviderID:     protocol.ProviderPi,
			TranscriptPath: oldFile,
			Cwd:            dir,
		}})
		w.Tick(ctx)

		_ = os.WriteFile(newFile, []byte(`{"type":"message","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"fresh turn one"}]}}`+"\n"), 0o600)
		w.MarkAwaitingTranscript("%97")
		w.SetTargets([]Target{{
			SessionID:      "sess-pi-rot",
			PaneID:         "%97",
			ProviderID:     protocol.ProviderPi,
			TranscriptPath: newFile,
			Cwd:            dir,
		}})
		w.Tick(ctx)

		if len(received) != 1 || received[0].Text != "fresh turn one" {
			t.Fatalf("expected rotated new file turn #1 emitted, got %+v", received)
		}
	})

	t.Run("persists and reloads agy LastStepIndex when upgrading legacy offset-only cursor", func(t *testing.T) {
		dir := t.TempDir()
		cursorPath := filepath.Join(dir, "cursors.json")
		transcript := filepath.Join(dir, "transcript.jsonl")
		content := `{"step_index":42,"source":"MODEL","type":"PLANNER_RESPONSE","content":"existing reply"}` + "\n"
		if err := os.WriteFile(transcript, []byte(content), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
		// Seed a legacy cursors.json with Offset == file size and no lastStepIndex.
		legacy := fmt.Sprintf(`{"version":1,"cursors":{"%%55":{"file":%q,"offset":%d}}}`, transcript, len(content))
		if err := os.WriteFile(cursorPath, []byte(legacy), 0o600); err != nil {
			t.Fatalf("write legacy cursors: %v", err)
		}

		w1 := New(Options{
			Registry:   builtins.DefaultRegistry(),
			CursorPath: cursorPath,
			Env:        provider.EnvMap{"HOME": dir},
		})
		w1.SetTargets([]Target{{
			SessionID:      "sess-agy-upgrade",
			PaneID:         "%55",
			ProviderID:     protocol.ProviderAgy,
			TranscriptPath: transcript,
			Cwd:            dir,
		}})
		w1.Tick(ctx)

		// Reload in a fresh Watcher instance and confirm LastStepIndex=42 was persisted.
		w2 := New(Options{
			Registry:   builtins.DefaultRegistry(),
			CursorPath: cursorPath,
			Env:        provider.EnvMap{"HOME": dir},
		})
		w2.mu.Lock()
		got := w2.cursors["%55"]
		w2.mu.Unlock()
		if got == nil || got.LastStepIndex == nil || *got.LastStepIndex != 42 {
			t.Fatalf("expected persisted LastStepIndex=42, got %+v", got)
		}
	})
}
