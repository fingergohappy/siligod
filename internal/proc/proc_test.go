package proc

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestParsePSSnapshotAndTree(t *testing.T) {
	raw := `
  100     1 Ss   pts/0 zsh -zsh
  200   100 S+   pts/0 /usr/local/bin/node node /opt/pi/dist/cli.js
  300   200 S+   pts/0 claude claude --resume
  400   100 T    pts/0 agy agy
`
	snap := ParsePSSnapshot(raw)
	if len(snap.ByPID) != 4 {
		t.Fatalf("expected 4 processes, got %d", len(snap.ByPID))
	}
	if snap.ByPID[200].Comm != "node" {
		t.Fatalf("expected basename comm 'node', got %q", snap.ByPID[200].Comm)
	}

	sub := snap.Subtree(100, 80)
	if len(sub) != 4 {
		t.Fatalf("expected 4 nodes in subtree, got %d", len(sub))
	}

	anc := snap.AncestorPIDs(300, 40)
	if len(anc) != 3 || anc[0] != 300 || anc[1] != 200 || anc[2] != 100 {
		t.Fatalf("unexpected ancestors: %v", anc)
	}
}

func TestSyntheticProcRootLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux-only synthetic /proc test")
	}
	root := t.TempDir()
	pidDir := filepath.Join(root, "4242")
	fdDir := filepath.Join(pidDir, "fd")
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte("HOME=/tmp/home\x00CLAUDE_CONFIG_DIR=/tmp/claude-team\x00"), 0o600); err != nil {
		t.Fatalf("write environ: %v", err)
	}
	// Field 22 (starttime) is index 19 after ') '.
	statLine := "4242 (claude code) S 100 4242 100 34816 4242 4194304 10 0 0 0 5 2 0 0 20 0 8 0 987654321 1000 100\n"
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o600); err != nil {
		t.Fatalf("write stat: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("pi\x00--session-id\x00abc-123\x00"), 0o600); err != nil {
		t.Fatalf("write cmdline: %v", err)
	}
	targetFile := filepath.Join(root, "target.lock")
	_ = os.WriteFile(targetFile, []byte("x"), 0o600)
	if err := os.Symlink(targetFile, filepath.Join(fdDir, "7")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	env, err := ReadEnviron(4242, root)
	if err != nil || env["CLAUDE_CONFIG_DIR"] != "/tmp/claude-team" {
		t.Fatalf("ReadEnviron: env=%v err=%v", env, err)
	}
	if got := ReadStartTime(4242, root); got != "987654321" {
		t.Fatalf("ReadStartTime: got %q, want 987654321", got)
	}
	files, err := ReadOpenFiles(context.Background(), 4242, root)
	if err != nil || len(files) != 1 || files[0] != targetFile {
		t.Fatalf("ReadOpenFiles: files=%v err=%v", files, err)
	}
	argv, err := ReadCmdline(4242, root)
	if err != nil || len(argv) != 3 || argv[2] != "abc-123" {
		t.Fatalf("ReadCmdline: argv=%v err=%v", argv, err)
	}
}
