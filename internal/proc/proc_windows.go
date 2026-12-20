//go:build windows

package proc

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	bootIDOnce sync.Once
	bootIDVal  string
)

// psArgs is unused on Windows (ps is unavailable).
func psArgs() []string {
	return nil
}

// ReadBootID returns a stable identifier for the current Windows boot derived from LastBootUpTime.
// It changes on every OS reboot and is cached for the lifetime of the process.
func ReadBootID() string {
	bootIDOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
			"(Get-CimInstance Win32_OperatingSystem).LastBootUpTime.ToUniversalTime().ToString('yyyyMMddHHmmss')").Output()
		if err != nil {
			return
		}
		if s := strings.TrimSpace(string(out)); s != "" {
			bootIDVal = "windows-" + s
		}
	})
	return bootIDVal
}

// ReadEnviron is not directly exposed for arbitrary processes on Windows without elevated handles.
func ReadEnviron(_ int, _ string) (map[string]string, error) {
	return nil, os.ErrNotExist
}

// ReadStartTime returns empty on Windows (reboot detection uses ReadBootID instead).
func ReadStartTime(_ int, _ string) string {
	return ""
}

// ReadOpenFiles is not implemented natively on Windows.
func ReadOpenFiles(_ context.Context, _ int, _ string) ([]string, error) {
	return nil, os.ErrNotExist
}

// ReadCmdline queries Win32_Process CommandLine via PowerShell for pid.
func ReadCmdline(pid int, _ string) ([]string, error) {
	if pid <= 0 {
		return nil, os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	script := "(Get-CimInstance Win32_Process -Filter \"ProcessId=" + strconv.Itoa(pid) + "\").CommandLine"
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return nil, err
	}
	return strings.Fields(strings.TrimSpace(string(out))), nil
}
