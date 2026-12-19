//go:build linux

package proc

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

var (
	bootIDOnce sync.Once
	bootIDVal  string
)

// ReadBootID returns the kernel boot UUID from /proc/sys/kernel/random/boot_id.
// It changes on every OS reboot and is cached for the lifetime of the process.
func ReadBootID() string {
	bootIDOnce.Do(func() {
		raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			return
		}
		bootIDVal = strings.TrimSpace(string(raw))
	})
	return bootIDVal
}

func psArgs() []string {
	return []string{"-eo", "pid=,ppid=,stat=,tty=,comm=,args="}
}

func resolveProcRoot(procRoot string) string {
	if strings.TrimSpace(procRoot) == "" {
		return "/proc"
	}
	return procRoot
}

// ReadEnviron parses /proc/<pid>/environ (NUL-separated KEY=VAL pairs).
func ReadEnviron(pid int, procRoot string) (map[string]string, error) {
	if pid <= 1 {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(resolveProcRoot(procRoot), strconv.Itoa(pid), "environ"))
	if err != nil {
		return nil, err
	}
	env := make(map[string]string)
	for _, part := range bytes.Split(raw, []byte{0}) {
		if len(part) == 0 {
			continue
		}
		s := string(part)
		idx := strings.IndexByte(s, '=')
		if idx > 0 {
			env[s[:idx]] = s[idx+1:]
		}
	}
	return env, nil
}

// ReadStartTime reads field 22 (starttime) from /proc/<pid>/stat to guard against PID reuse.
func ReadStartTime(pid int, procRoot string) string {
	if pid <= 1 {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(resolveProcRoot(procRoot), strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	s := string(raw)
	rparen := strings.LastIndexByte(s, ')')
	if rparen < 0 || rparen+2 >= len(s) {
		return ""
	}
	fields := strings.Fields(strings.TrimSpace(s[rparen+2:]))
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}

// ReadOpenFiles inspects /proc/<pid>/fd/* symlinks and returns resolved target paths.
func ReadOpenFiles(_ context.Context, pid int, procRoot string) ([]string, error) {
	if pid <= 1 {
		return nil, os.ErrNotExist
	}
	fdDir := filepath.Join(resolveProcRoot(procRoot), strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(fdDir, entry.Name()))
		if err != nil || target == "" {
			continue
		}
		paths = append(paths, target)
	}
	return paths, nil
}

// ReadCmdline reads /proc/<pid>/cmdline (NUL-separated argv tokens).
func ReadCmdline(pid int, procRoot string) ([]string, error) {
	if pid <= 1 {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(resolveProcRoot(procRoot), strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil, err
	}
	parts := bytes.Split(raw, []byte{0})
	tokens := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) > 0 {
			tokens = append(tokens, string(p))
		}
	}
	return tokens, nil
}
