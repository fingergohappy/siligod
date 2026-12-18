package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemdInstallOwnershipAndUninstall(t *testing.T) {
	home := t.TempDir()
	var calls []string
	mockExec := func(_ context.Context, name string, args ...string) ExecResult {
		line := name + " " + strings.Join(args, " ")
		calls = append(calls, line)
		if len(args) >= 2 && args[1] == "is-active" {
			return ExecResult{Stdout: "active\n"}
		}
		if len(args) >= 2 && args[1] == "is-enabled" {
			return ExecResult{Stdout: "enabled\n"}
		}
		return ExecResult{}
	}

	opts := Options{
		Platform:   "linux",
		Role:       RoleHub,
		BinaryPath: "/usr/local/bin/siligod",
		HomeDir:    home,
		Exec:       mockExec,
	}

	rep := Run(context.Background(), ActionInstall, opts)
	if rep.Action != "installed" || rep.Name != "siligod.service" || !rep.Running || !rep.Enabled {
		t.Fatalf("unexpected install report: %+v", rep)
	}
	raw, err := os.ReadFile(rep.Path)
	if err != nil {
		t.Fatalf("read unit: %v", err)
	}
	if !strings.Contains(string(raw), systemdMarker) || !strings.Contains(string(raw), "ManagedOOMMemoryPressure=auto") || !strings.Contains(string(raw), "ManagedOOMPreference=avoid") {
		t.Fatalf("unit missing marker or oomd hardening:\n%s", string(raw))
	}

	// Uninstall succeeds for siligod-managed unit.
	rep2 := Run(context.Background(), ActionUninstall, opts)
	if rep2.Action != "removed" {
		t.Fatalf("expected removed, got %+v", rep2)
	}

	// Ownership guard: must NOT remove foreign unit file without `# siligod managed service`.
	_ = os.MkdirAll(filepath.Dir(rep.Path), 0o755)
	_ = os.WriteFile(rep.Path, []byte("# user custom unit\n"), 0o644)
	rep3 := Run(context.Background(), ActionUninstall, opts)
	if rep3.Action != "skipped" {
		t.Fatalf("expected skipped for unmanaged unit, got %+v", rep3)
	}
}

func TestLaunchdInstallStopAndUninstall(t *testing.T) {
	home := t.TempDir()
	var calls []string
	mockExec := func(_ context.Context, name string, args ...string) ExecResult {
		line := name + " " + strings.Join(args, " ")
		calls = append(calls, line)
		if len(args) >= 1 && args[0] == "print" {
			return ExecResult{Stdout: "state = running\n"}
		}
		return ExecResult{}
	}

	opts := Options{
		Platform:   "darwin",
		Role:       RoleNode,
		BinaryPath: "/opt/homebrew/bin/siligod",
		HomeDir:    home,
		UID:        501,
		Exec:       mockExec,
	}

	rep := Run(context.Background(), ActionInstall, opts)
	if rep.Action != "installed" || rep.Name != "com.siligod.node" || !rep.Running {
		t.Fatalf("unexpected launchd install report: %+v", rep)
	}
	raw, err := os.ReadFile(rep.Path)
	if err != nil || !strings.Contains(string(raw), launchdMarker) || !strings.Contains(string(raw), "<string>node</string>") {
		t.Fatalf("unexpected plist:\n%s err=%v", string(raw), err)
	}

	// Stop uses bootout (required because KeepAlive=true).
	repStop := Run(context.Background(), ActionStop, opts)
	if repStop.Action != "stopped" || repStop.Running {
		t.Fatalf("unexpected stop report: %+v", repStop)
	}
	foundBootout := false
	for _, c := range calls {
		if strings.Contains(c, "launchctl bootout gui/501") {
			foundBootout = true
			break
		}
	}
	if !foundBootout {
		t.Fatalf("expected launchctl bootout call, got %v", calls)
	}

	repRem := Run(context.Background(), ActionUninstall, opts)
	if repRem.Action != "removed" {
		t.Fatalf("expected removed, got %+v", repRem)
	}
}
