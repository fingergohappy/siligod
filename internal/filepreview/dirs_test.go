package filepreview

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestListDirsAndCreateDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Layout inside fake HOME:
	//   ~/code/zeta-repo (.git dir + subdir src/)
	//   ~/code/Alpha-Repo (.git file worktree, no subdirs)
	//   ~/code/beta-dir (regular dir with nested child/)
	//   ~/code/empty-dir (no subdirs, only a file)
	//   ~/code/.secret-dir (hidden dir)
	//   ~/code/README.md (regular file - must be ignored)
	//   ~/code/link-to-beta -> beta-dir (symlink to dir - must be included)
	//   ~/code/broken-link -> /nonexistent (broken symlink - must be ignored)
	codeDir := filepath.Join(home, "code")
	mustMkdir := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	mustMkdir(filepath.Join(codeDir, "zeta-repo", ".git"))
	mustMkdir(filepath.Join(codeDir, "zeta-repo", "src"))
	mustMkdir(filepath.Join(codeDir, "Alpha-Repo"))
	if err := os.WriteFile(filepath.Join(codeDir, "Alpha-Repo", ".git"), []byte("gitdir: /tmp/wt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustMkdir(filepath.Join(codeDir, "beta-dir", "child"))
	mustMkdir(filepath.Join(codeDir, "empty-dir"))
	_ = os.WriteFile(filepath.Join(codeDir, "empty-dir", "only.txt"), []byte("hi"), 0o600)
	mustMkdir(filepath.Join(codeDir, ".secret-dir"))
	_ = os.WriteFile(filepath.Join(codeDir, "README.md"), []byte("readme"), 0o600)
	_ = os.Symlink(filepath.Join(codeDir, "beta-dir"), filepath.Join(codeDir, "link-to-beta"))
	_ = os.Symlink(filepath.Join(codeDir, "does-not-exist"), filepath.Join(codeDir, "broken-link"))

	// 1. Empty path defaults to ~.
	homeResp := ListDirs("", false)
	if !homeResp.Exists || homeResp.Path != home || homeResp.DisplayPath != "~" || homeResp.HomePath != home {
		t.Fatalf("unexpected home response: %+v", homeResp)
	}
	if len(homeResp.Entries) != 1 || homeResp.Entries[0].Name != "code" || homeResp.Entries[0].DisplayPath != "~/code" || !homeResp.Entries[0].HasSubdirs {
		t.Fatalf("unexpected home entries: %+v", homeResp.Entries)
	}

	// 2. ~/code with showHidden=false: git repos first (case-insensitive), then non-git dirs; hidden & files excluded.
	resp := ListDirs("~/code", false)
	if !resp.Exists || resp.Path != codeDir || resp.DisplayPath != "~/code" || resp.ParentPath != home {
		t.Fatalf("unexpected ~/code response: %+v", resp)
	}
	wantOrder := []string{"Alpha-Repo", "zeta-repo", "beta-dir", "empty-dir", "link-to-beta"}
	if len(resp.Entries) != len(wantOrder) {
		t.Fatalf("expected %d entries %v, got %+v", len(wantOrder), wantOrder, resp.Entries)
	}
	for i, name := range wantOrder {
		if resp.Entries[i].Name != name {
			t.Fatalf("entry[%d]: got %q, want %q (all=%+v)", i, resp.Entries[i].Name, name, resp.Entries)
		}
	}
	if !resp.Entries[0].IsGitRepo || resp.Entries[0].HasSubdirs {
		t.Fatalf("Alpha-Repo: expected isGitRepo=true hasSubdirs=false, got %+v", resp.Entries[0])
	}
	if !resp.Entries[1].IsGitRepo || !resp.Entries[1].HasSubdirs {
		t.Fatalf("zeta-repo: expected isGitRepo=true hasSubdirs=true, got %+v", resp.Entries[1])
	}
	if resp.Entries[2].IsGitRepo || !resp.Entries[2].HasSubdirs {
		t.Fatalf("beta-dir: expected isGitRepo=false hasSubdirs=true, got %+v", resp.Entries[2])
	}
	if resp.Entries[3].HasSubdirs {
		t.Fatalf("empty-dir: expected hasSubdirs=false, got %+v", resp.Entries[3])
	}
	if !resp.Entries[4].HasSubdirs || resp.Entries[4].DisplayPath != "~/code/link-to-beta" {
		t.Fatalf("link-to-beta: expected symlink dir with hasSubdirs=true, got %+v", resp.Entries[4])
	}

	// 3. showHidden=true includes .secret-dir and never includes "." or "..".
	hiddenResp := ListDirs("~/code", true)
	foundSecret := false
	for _, e := range hiddenResp.Entries {
		if e.Name == "." || e.Name == ".." {
			t.Fatalf("must never include %q", e.Name)
		}
		if e.Name == ".secret-dir" {
			foundSecret = true
		}
	}
	if !foundSecret {
		t.Fatalf("expected .secret-dir when showHidden=true, got %+v", hiddenResp.Entries)
	}

	// 4. Root "/" has empty parentPath.
	rootResp := ListDirs("/", false)
	if !rootResp.Exists || rootResp.ParentPath != "" {
		t.Fatalf("expected root exists=true parentPath='', got %+v", rootResp)
	}

	// 5. Non-existent path and regular file path return exists=false, non-nil empty entries.
	missing := ListDirs("~/code/nope-missing", false)
	if missing.Exists || missing.Entries == nil || len(missing.Entries) != 0 {
		t.Fatalf("expected exists=false and empty non-nil entries, got %+v", missing)
	}
	fileTarget := ListDirs("~/code/README.md", false)
	if fileTarget.Exists || fileTarget.Entries == nil || len(fileTarget.Entries) != 0 {
		t.Fatalf("expected exists=false for regular file target, got %+v", fileTarget)
	}

	// 6. CreateDir creates nested dir and expands ~; empty path returns ErrEmptyDirPath.
	if _, err := CreateDir("   "); !errors.Is(err, ErrEmptyDirPath) {
		t.Fatalf("expected ErrEmptyDirPath for blank path, got %v", err)
	}
	created, err := CreateDir("~/code/new-project/nested")
	if err != nil {
		t.Fatalf("CreateDir: %v", err)
	}
	wantPath := filepath.Join(home, "code", "new-project", "nested")
	if !created.OK || created.Path != wantPath || created.DisplayPath != "~/code/new-project/nested" {
		t.Fatalf("unexpected CreateDirResponse: %+v", created)
	}
	if st, err := os.Stat(wantPath); err != nil || !st.IsDir() {
		t.Fatalf("expected created directory on disk at %s: %v", wantPath, err)
	}
}
