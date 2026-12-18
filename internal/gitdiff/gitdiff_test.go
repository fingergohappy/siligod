package gitdiff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestComputeRealGitRepoAndNonGitDir(t *testing.T) {
	ctx := context.Background()

	// Non-git dir returns empty cleanly.
	_, files, add, del, err := Compute(ctx, t.TempDir())
	if err != nil || len(files) != 0 || add != 0 || del != 0 {
		t.Fatalf("expected empty non-git diff, got files=%d add=%d del=%d err=%v", len(files), add, del, err)
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	run("init", "-b", "main")
	_ = os.WriteFile(filepath.Join(repo, "a.go"), []byte("package main\n\nfunc main() {}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, "del.txt"), []byte("remove me\n"), 0o600)
	run("add", ".")
	run("commit", "-m", "init")

	// Modify a.go, delete del.txt, add untracked new.txt and binary bin.dat.
	_ = os.WriteFile(filepath.Join(repo, "a.go"), []byte("package main\n\nfunc main() { println(1) }\n"), 0o600)
	_ = os.Remove(filepath.Join(repo, "del.txt"))
	_ = os.WriteFile(filepath.Join(repo, "new.txt"), []byte("line1\nline2\n"), 0o600)
	_ = os.WriteFile(filepath.Join(repo, "bin.dat"), []byte{0x00, 0x01, 0x02}, 0o600)

	branch, files, add, del, err := Compute(ctx, repo)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if branch != "main" {
		t.Fatalf("expected branch main, got %q", branch)
	}
	if len(files) != 3 {
		t.Fatalf("expected 3 diff files (a.go, del.txt, new.txt; bin.dat skipped), got %d: %+v", len(files), files)
	}
	if add != 3 || del != 2 {
		t.Fatalf("expected additions=3 deletions=2, got add=%d del=%d", add, del)
	}
}
