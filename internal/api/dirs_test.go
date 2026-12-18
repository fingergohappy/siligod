package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fingergohappy/siligod/internal/api"
	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider/builtins"
	"github.com/fingergohappy/siligod/internal/store"
)

func TestMachineDirsLocalAndRemoteRPC(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	home := t.TempDir()
	t.Setenv("HOME", home)
	_ = os.MkdirAll(filepath.Join(home, "work", "my-repo", ".git"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, "work", "plain-dir"), 0o755)
	_ = os.MkdirAll(filepath.Join(home, "work", ".hidden-dir"), 0o755)
	_ = os.WriteFile(filepath.Join(home, "work", "file.txt"), []byte("x"), 0o600)

	st, err := store.Open(filepath.Join(t.TempDir(), "dirs.db"))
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

	doReq := func(method, target string, body any) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+target, rdr)
		if err != nil {
			t.Fatalf("new req: %v", err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, target, err)
		}
		return resp
	}

	// 1. Local GET ~/work (showHidden=false).
	resp := doReq("GET", "/v1/machines/fedora/dirs?path="+url.QueryEscape("~/work"), nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var localDirs protocol.MachineDirsResponse
	if err := json.NewDecoder(resp.Body).Decode(&localDirs); err != nil {
		t.Fatalf("decode local dirs: %v", err)
	}
	if localDirs.MachineID != "fedora" || !localDirs.Exists || localDirs.DisplayPath != "~/work" || len(localDirs.Entries) != 2 {
		t.Fatalf("unexpected local dirs: %+v", localDirs)
	}
	if localDirs.Entries[0].Name != "my-repo" || !localDirs.Entries[0].IsGitRepo {
		t.Fatalf("expected git repo first, got %+v", localDirs.Entries)
	}

	// 2. Local GET non-existent path -> 200 OK with exists=false, entries=[].
	respMissing := doReq("GET", "/v1/machines/fedora/dirs?path="+url.QueryEscape("~/does-not-exist"), nil)
	defer respMissing.Body.Close()
	if respMissing.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for missing path, got %d", respMissing.StatusCode)
	}
	var missingDirs protocol.MachineDirsResponse
	if err := json.NewDecoder(respMissing.Body).Decode(&missingDirs); err != nil {
		t.Fatalf("decode missing dirs: %v", err)
	}
	if missingDirs.Exists || missingDirs.Entries == nil || len(missingDirs.Entries) != 0 {
		t.Fatalf("expected exists=false entries=[], got %+v", missingDirs)
	}

	// 3. Local POST empty path -> 400 Bad Request.
	respBad := doReq("POST", "/v1/machines/fedora/dirs", protocol.CreateDirRequest{Path: "  "})
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty path, got %d", respBad.StatusCode)
	}

	// 4. Local POST valid path -> 200 OK & directory created.
	respCreate := doReq("POST", "/v1/machines/fedora/dirs", protocol.CreateDirRequest{Path: "~/work/created-local"})
	defer respCreate.Body.Close()
	if respCreate.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for createDir, got %d", respCreate.StatusCode)
	}
	var createdLocal protocol.CreateDirResponse
	if err := json.NewDecoder(respCreate.Body).Decode(&createdLocal); err != nil {
		t.Fatalf("decode createDir: %v", err)
	}
	if !createdLocal.OK || createdLocal.DisplayPath != "~/work/created-local" {
		t.Fatalf("unexpected createdLocal: %+v", createdLocal)
	}

	// 5. Offline remote machine -> 503 Service Unavailable.
	respOff := doReq("GET", "/v1/machines/offline-node/dirs", nil)
	_ = respOff.Body.Close()
	if respOff.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for offline machine, got %d", respOff.StatusCode)
	}

	// 6. Connect real WS NodeRunner ("mini-test") and test remote listDirs + createDir RPCs.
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
		t.Fatal("mini-test node failed to connect")
	}

	respRemList := doReq("GET", "/v1/machines/mini-test/dirs?path="+url.QueryEscape("~/work")+"&showHidden=true", nil)
	defer respRemList.Body.Close()
	if respRemList.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for remote listDirs, got %d", respRemList.StatusCode)
	}
	var remDirs protocol.MachineDirsResponse
	if err := json.NewDecoder(respRemList.Body).Decode(&remDirs); err != nil {
		t.Fatalf("decode remote dirs: %v", err)
	}
	if remDirs.MachineID != "mini-test" || !remDirs.Exists || len(remDirs.Entries) != 4 {
		t.Fatalf("expected machineId=mini-test with 4 entries (incl hidden + created-local), got %+v", remDirs)
	}

	respRemCreate := doReq("POST", "/v1/machines/mini-test/dirs", protocol.CreateDirRequest{Path: "~/work/created-remote"})
	defer respRemCreate.Body.Close()
	if respRemCreate.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for remote createDir, got %d", respRemCreate.StatusCode)
	}
	var createdRem protocol.CreateDirResponse
	if err := json.NewDecoder(respRemCreate.Body).Decode(&createdRem); err != nil {
		t.Fatalf("decode remote createDir: %v", err)
	}
	if !createdRem.OK || createdRem.DisplayPath != "~/work/created-remote" {
		t.Fatalf("unexpected remote createDir response: %+v", createdRem)
	}
	if st, err := os.Stat(filepath.Join(home, "work", "created-remote")); err != nil || !st.IsDir() {
		t.Fatalf("expected remote created dir on disk: %v", err)
	}
}
