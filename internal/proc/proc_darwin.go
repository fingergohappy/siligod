//go:build darwin

package proc

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	bootIDOnce        sync.Once
	bootIDVal         string
	darwinBootSecRe   = regexp.MustCompile(`sec\s*=\s*(\d+)`)
)

// ReadBootID returns a stable identifier for the current macOS boot derived from kern.boottime.
// It changes on every OS reboot and is cached for the lifetime of the process.
func ReadBootID() string {
	bootIDOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "sysctl", "-n", "kern.boottime").Output()
		if err != nil {
			return
		}
		bootIDVal = parseDarwinBootTime(string(out))
	})
	return bootIDVal
}

func parseDarwinBootTime(raw string) string {
	if m := darwinBootSecRe.FindStringSubmatch(raw); len(m) == 2 {
		return "darwin-" + m[1]
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	return "darwin-" + s
}

func psArgs() []string {
	return []string{"-axo", "pid=,ppid=,stat=,tty=,ucomm=,args="}
}

// ReadEnviron extracts KEY=VAL tokens from `ps eww -p <pid> -o command=` on macOS.
func ReadEnviron(pid int, _ string) (map[string]string, error) {
	if pid <= 1 {
		return nil, os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "eww", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return nil, err
	}
	env := make(map[string]string)
	for _, tok := range strings.Fields(string(out)) {
		idx := strings.IndexByte(tok, '=')
		if idx <= 0 {
			continue
		}
		key := tok[:idx]
		if !isEnvKey(key) {
			continue
		}
		env[key] = tok[idx+1:]
	}
	return env, nil
}

func isEnvKey(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return len(s) > 0
}

// ReadStartTime is not used for PID reuse validation on macOS.
func ReadStartTime(_ int, _ string) string {
	return ""
}

// ReadOpenFiles runs `lsof -Fn -p <pid>` and returns absolute open file paths on macOS.
func ReadOpenFiles(ctx context.Context, pid int, _ string) ([]string, error) {
	if pid <= 1 {
		return nil, os.ErrNotExist
	}
	runCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(runCtx, "lsof", "-Fn", "-p", strconv.Itoa(pid)).Output()
	if err != nil && len(out) == 0 {
		return nil, err
	}
	paths := make([]string, 0, 32)
	for _, line := range strings.Split(string(out), "\n") {
		if len(line) < 2 || line[0] != 'n' {
			continue
		}
		p := strings.TrimSpace(line[1:])
		if strings.HasPrefix(p, "/") {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// ReadCmdline runs `ps -p <pid> -o command=` on macOS.
func ReadCmdline(pid int, _ string) ([]string, error) {
	if pid <= 1 {
		return nil, os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}
