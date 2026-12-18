package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/api"
	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/builtins"
	"github.com/fingergohappy/siligod/internal/store"
)

func TestFilePreviewHTTPDiffIsGitRepoRemoteRPCAndLiveTurnDiff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(filepath.Join(t.TempDir(), "preview.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	h := hub.New(st, "fedora")
	h.SetProviders(builtins.DefaultRegistry())
	bridge := cluster.NewHubBridge("test-cluster-secret")
	h.SetCluster(bridge)

	srv := api.NewServer(h, api.Options{
		AuthToken:     "tok",
		ClusterBridge: bridge,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Local non-git directory session.
	nonGitDir := t.TempDir()
	sampleFile := filepath.Join(nonGitDir, "hello.py")
	_ = os.WriteFile(sampleFile, []byte("print('line1')\nprint('line2')\nprint('line3')\n"), 0o600)

	localSess := protocol.AgentSession{
		ID:        "sess-local-1",
		Title:     "local",
		Provider:  protocol.ProviderAgy,
		MachineID: "fedora",
		Cwd:       nonGitDir,
		Attached:  true,
		Status:    protocol.StatusIdle,
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, localSess); err != nil {
		t.Fatalf("upsert local session: %v", err)
	}

	// Missing path -> 400 Bad Request.
	req400, _ := http.NewRequest("GET", ts.URL+"/v1/sessions/sess-local-1/file", nil)
	req400.Header.Set("Authorization", "Bearer tok")
	resp400, err := http.DefaultClient.Do(req400)
	if err != nil {
		t.Fatalf("GET file 400: %v", err)
	}
	_ = resp400.Body.Close()
	if resp400.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when path missing, got %d", resp400.StatusCode)
	}

	// Valid local file preview.
	reqFile, _ := http.NewRequest("GET", ts.URL+"/v1/sessions/sess-local-1/file?path=hello.py&startLine=2&limit=2", nil)
	reqFile.Header.Set("Authorization", "Bearer tok")
	respFile, err := http.DefaultClient.Do(reqFile)
	if err != nil {
		t.Fatalf("GET file: %v", err)
	}
	defer respFile.Body.Close()
	if respFile.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", respFile.StatusCode)
	}
	var fp protocol.FilePreviewResponse
	if err := json.NewDecoder(respFile.Body).Decode(&fp); err != nil {
		t.Fatalf("decode FilePreviewResponse: %v", err)
	}
	if fp.SessionID != "sess-local-1" || fp.Kind != "text" || fp.Language != "python" || fp.StartLine != 2 || fp.EndLine != 3 || fp.TotalLines != 3 {
		t.Fatalf("unexpected local FilePreviewResponse: %+v", fp)
	}

	// Non-git directory -> DiffResponse.IsGitRepo == false.
	reqDiff, _ := http.NewRequest("GET", ts.URL+"/v1/sessions/sess-local-1/diff", nil)
	reqDiff.Header.Set("Authorization", "Bearer tok")
	respDiff, err := http.DefaultClient.Do(reqDiff)
	if err != nil {
		t.Fatalf("GET diff non-git: %v", err)
	}
	defer respDiff.Body.Close()
	var nonGitDiff protocol.DiffResponse
	if err := json.NewDecoder(respDiff.Body).Decode(&nonGitDiff); err != nil {
		t.Fatalf("decode non-git DiffResponse: %v", err)
	}
	if nonGitDiff.IsGitRepo {
		t.Fatalf("expected isGitRepo=false for non-git dir, got %+v", nonGitDiff)
	}

	// 2. Live HandleChatEntries attaches DiffSummary on final assistant reply even in a non-git dir.
	df, ok := provider.BuildEditDiffFile(sampleFile, []provider.EditReplacement{{OldText: "print('line2')", NewText: "print('updated')"}})
	if !ok {
		t.Fatal("BuildEditDiffFile returned false")
	}
	isFinal := true
	h.HandleChatEntries(ctx, "sess-local-1", []provider.ChatEntry{
		{Role: "user", Text: "update line2"},
		{Role: "tool", Text: "edit_file(hello.py)", ToolLabel: "edit_file(hello.py)", ToolDiffs: []protocol.DiffFile{df}},
		{Role: "assistant", Text: "Updated line2!", IsFinal: &isFinal},
	})
	tl, err := h.Timeline(ctx, "sess-local-1", "", 10)
	if err != nil {
		t.Fatalf("Timeline: %v", err)
	}
	var foundDS *protocol.DiffSummary
	for _, it := range tl.Items {
		if it.Type == protocol.TimelineAssistant && it.DiffSummary != nil {
			foundDS = it.DiffSummary
		}
	}
	if foundDS == nil || foundDS.FileCount != 1 || foundDS.Summary != "hello.py" || foundDS.Additions != 1 || foundDS.Deletions != 1 || len(foundDS.Files) != 1 {
		t.Fatalf("expected live DiffSummary attached to TimelineAssistant, got %+v", foundDS)
	}

	// 3. Remote node RPC (`readFile` + `getDiff` with `isGitRepo: true`) over real WS NodeRunner.
	gitDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", gitDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(gitDir, "App.swift"), []byte("struct App {\n    let v = 1\n}\n"), 0o600)
	runGit("add", "App.swift")
	runGit("commit", "-m", "init")

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/node"
	runner := cluster.NewNodeRunner(cluster.NodeRunnerOptions{
		HubURL:         wsURL,
		NodeID:         "mini-test",
		ClusterSecret:  "test-cluster-secret",
		HookListenAddr: "127.0.0.1:0",
		Registry:       builtins.DefaultRegistry(),
	})
	go func() { _ = runner.Run(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if bridge.IsOnline("mini-test") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !bridge.IsOnline("mini-test") {
		t.Fatal("remote test node mini-test failed to come online")
	}

	remoteSess := protocol.AgentSession{
		ID:        "sess-mini-test-2",
		Title:     "remote",
		Provider:  protocol.ProviderAgy,
		MachineID: "mini-test",
		Cwd:       gitDir,
		Attached:  true,
		Status:    protocol.StatusIdle,
		Queue:     []protocol.QueuedPrompt{},
	}
	if err := st.UpsertSession(ctx, remoteSess); err != nil {
		t.Fatalf("upsert remote session: %v", err)
	}

	// Remote readFile RPC via HTTP endpoint.
	q := url.Values{"path": {"App.swift"}}
	reqRemFile, _ := http.NewRequest("GET", ts.URL+"/v1/sessions/sess-mini-test-2/file?"+q.Encode(), nil)
	reqRemFile.Header.Set("Authorization", "Bearer tok")
	respRemFile, err := http.DefaultClient.Do(reqRemFile)
	if err != nil {
		t.Fatalf("GET remote file: %v", err)
	}
	defer respRemFile.Body.Close()
	var remFP protocol.FilePreviewResponse
	if err := json.NewDecoder(respRemFile.Body).Decode(&remFP); err != nil {
		t.Fatalf("decode remote FilePreviewResponse: %v", err)
	}
	if remFP.SessionID != "sess-mini-test-2" || remFP.Kind != "text" || remFP.Language != "swift" || remFP.DisplayPath != "App.swift" {
		t.Fatalf("unexpected remote FilePreviewResponse: %+v", remFP)
	}

	// Remote getDiff RPC returns isGitRepo: true even on clean git worktree.
	reqRemDiff, _ := http.NewRequest("GET", ts.URL+"/v1/sessions/sess-mini-test-2/diff", nil)
	reqRemDiff.Header.Set("Authorization", "Bearer tok")
	respRemDiff, err := http.DefaultClient.Do(reqRemDiff)
	if err != nil {
		t.Fatalf("GET remote diff: %v", err)
	}
	defer respRemDiff.Body.Close()
	var remDiff protocol.DiffResponse
	if err := json.NewDecoder(respRemDiff.Body).Decode(&remDiff); err != nil {
		t.Fatalf("decode remote DiffResponse: %v", err)
	}
	if !remDiff.IsGitRepo || remDiff.Branch != "main" {
		t.Fatalf("expected remote isGitRepo=true branch=main, got %+v", remDiff)
	}
}
