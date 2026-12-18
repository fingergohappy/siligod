package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Role identifies which siligod daemon role is being managed.
type Role string

const (
	RoleHub  Role = "hub"
	RoleNode Role = "node"
)

// Action identifies a service lifecycle command.
type Action string

const (
	ActionInstall   Action = "install"
	ActionUninstall Action = "uninstall"
	ActionStart     Action = "start"
	ActionStop      Action = "stop"
	ActionRestart   Action = "restart"
	ActionStatus    Action = "status"
)

// ExecResult captures stdout/stderr/error from a service manager CLI invocation.
type ExecResult struct {
	Stdout string
	Stderr string
	Err    error
}

// ExecFunc allows unit tests to mock systemctl/loginctl/launchctl without touching host services.
type ExecFunc func(ctx context.Context, name string, args ...string) ExecResult

// Options configures isolated service management.
type Options struct {
	Platform   string // defaults to runtime.GOOS ("linux" | "darwin")
	Role       Role
	BinaryPath string
	HomeDir    string
	ConfigDir  string
	DataDir    string
	UID        int
	Exec       ExecFunc
}

// Report summarizes the outcome of a service management action.
type Report struct {
	Platform string
	Role     Role
	Name     string
	Path     string
	Action   string // installed | removed | unchanged | skipped | started | stopped | restarted | status
	Enabled  bool
	Running  bool
	Note     string
}

func defaultExec(ctx context.Context, name string, args ...string) ExecResult {
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return ExecResult{Stdout: outBuf.String(), Stderr: errBuf.String(), Err: err}
}

func normalizeOpts(opts Options) Options {
	if opts.Platform == "" {
		opts.Platform = runtime.GOOS
	}
	if opts.Role == "" {
		opts.Role = RoleHub
	}
	if opts.HomeDir == "" {
		opts.HomeDir, _ = os.UserHomeDir()
	}
	if opts.ConfigDir == "" {
		opts.ConfigDir = filepath.Join(opts.HomeDir, ".config", "siligod")
	}
	if opts.DataDir == "" {
		opts.DataDir = filepath.Join(opts.HomeDir, ".local", "share", "siligod")
	}
	if opts.BinaryPath == "" {
		if exe, err := os.Executable(); err == nil {
			if real, err := filepath.EvalSymlinks(exe); err == nil {
				opts.BinaryPath = real
			} else {
				opts.BinaryPath = exe
			}
		} else {
			opts.BinaryPath = "siligod"
		}
	}
	if opts.UID <= 0 {
		opts.UID = os.Getuid()
	}
	if opts.Exec == nil {
		opts.Exec = defaultExec
	}
	return opts
}

// Run dispatches install/uninstall/start/stop/restart/status for the target platform.
func Run(ctx context.Context, action Action, opts Options) Report {
	opts = normalizeOpts(opts)
	switch opts.Platform {
	case "linux":
		return runSystemd(ctx, action, opts)
	case "darwin":
		return runLaunchd(ctx, action, opts)
	default:
		return Report{
			Platform: opts.Platform,
			Role:     opts.Role,
			Action:   "skipped",
			Note:     "unsupported platform: " + opts.Platform,
		}
	}
}

func dedupPaths(paths []string) string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return strings.Join(out, ":")
}
