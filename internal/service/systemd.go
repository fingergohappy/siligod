package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const systemdMarker = "# siligod managed service"

var safeBareArgRe = regexp.MustCompile(`^[A-Za-z0-9_./:@+-]+$`)

func systemdUnitName(role Role) string {
	if role == RoleNode {
		return "siligod-node.service"
	}
	return "siligod.service"
}

func systemdUnitPath(opts Options) string {
	xdg := filepath.Join(opts.HomeDir, ".config")
	return filepath.Join(xdg, "systemd", "user", systemdUnitName(opts.Role))
}

func quoteSystemdArg(arg string) string {
	if safeBareArgRe.MatchString(arg) {
		return arg
	}
	escaped := strings.ReplaceAll(strings.ReplaceAll(arg, `\`, `\\`), `"`, `\"`)
	return `"` + escaped + `"`
}

// RenderSystemdUnit renders an isolated siligod systemd --user unit file with Fedora systemd-oomd hardening.
func RenderSystemdUnit(opts Options) string {
	opts = normalizeOpts(opts)
	desc := "siligod Hub daemon"
	subcmd := "hub"
	if opts.Role == RoleNode {
		desc = "siligod Worker Node"
		subcmd = "node"
	}
	pathEnv := dedupPaths([]string{
		filepath.Join(opts.HomeDir, ".gemini", "antigravity-cli", "bin"),
		filepath.Join(opts.HomeDir, ".local", "bin"),
		filepath.Dir(opts.BinaryPath),
		filepath.Join(opts.HomeDir, ".asdf", "shims"),
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	})
	envFile := filepath.Join(opts.ConfigDir, "env")
	return fmt.Sprintf(`%s
[Unit]
Description=%s
After=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
Environment=PATH=%s
EnvironmentFile=-%s
ExecStart=%s %s
OOMScoreAdjust=0
OOMPolicy=continue
ManagedOOMMemoryPressure=auto
ManagedOOMSwap=auto
ManagedOOMPreference=avoid
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
`, systemdMarker, desc, opts.ConfigDir, pathEnv, envFile, quoteSystemdArg(opts.BinaryPath), subcmd)
}

func runSystemd(ctx context.Context, action Action, opts Options) Report {
	name := systemdUnitName(opts.Role)
	unitPath := systemdUnitPath(opts)
	rep := Report{
		Platform: "linux",
		Role:     opts.Role,
		Name:     name,
		Path:     unitPath,
	}

	isActive := func() bool {
		r := opts.Exec(ctx, "systemctl", "--user", "is-active", name)
		return r.Err == nil && strings.TrimSpace(r.Stdout) == "active"
	}
	isEnabled := func() bool {
		r := opts.Exec(ctx, "systemctl", "--user", "is-enabled", name)
		return r.Err == nil && strings.TrimSpace(r.Stdout) == "enabled"
	}

	switch action {
	case ActionInstall:
		_ = os.MkdirAll(opts.ConfigDir, 0o700)
		_ = os.MkdirAll(opts.DataDir, 0o755)
		_ = os.MkdirAll(filepath.Dir(unitPath), 0o755)
		content := RenderSystemdUnit(opts)
		prev, err := os.ReadFile(unitPath)
		changed := err != nil || string(prev) != content
		if changed {
			if err := os.WriteFile(unitPath, []byte(content), 0o644); err != nil {
				rep.Action = "skipped"
				rep.Note = err.Error()
				return rep
			}
		}
		if r := opts.Exec(ctx, "systemctl", "--user", "daemon-reload"); r.Err != nil {
			rep.Action = "installed"
			rep.Note = "unit written, daemon-reload failed: " + strings.TrimSpace(r.Stderr)
			return rep
		}
		_ = opts.Exec(ctx, "systemctl", "--user", "enable", "--now", name)
		if changed {
			_ = opts.Exec(ctx, "systemctl", "--user", "restart", name)
		}
		rep.Action = "installed"
		rep.Enabled = isEnabled()
		rep.Running = isActive()
		return rep

	case ActionUninstall:
		raw, err := os.ReadFile(unitPath)
		if os.IsNotExist(err) {
			rep.Action = "unchanged"
			return rep
		}
		if err != nil || !strings.Contains(string(raw), systemdMarker) {
			rep.Action = "skipped"
			rep.Note = "unit file not managed by siligod"
			return rep
		}
		_ = opts.Exec(ctx, "systemctl", "--user", "disable", "--now", name)
		_ = os.Remove(unitPath)
		_ = opts.Exec(ctx, "systemctl", "--user", "daemon-reload")
		rep.Action = "removed"
		return rep

	case ActionStart:
		if _, err := os.Stat(unitPath); os.IsNotExist(err) {
			rep.Action = "skipped"
			rep.Note = "service not installed"
			return rep
		}
		_ = opts.Exec(ctx, "systemctl", "--user", "start", name)
		rep.Action = "started"
		rep.Enabled = isEnabled()
		rep.Running = isActive()
		return rep

	case ActionStop:
		if _, err := os.Stat(unitPath); os.IsNotExist(err) {
			rep.Action = "skipped"
			rep.Note = "service not installed"
			return rep
		}
		_ = opts.Exec(ctx, "systemctl", "--user", "stop", name)
		rep.Action = "stopped"
		rep.Enabled = isEnabled()
		rep.Running = isActive()
		return rep

	case ActionRestart:
		if _, err := os.Stat(unitPath); os.IsNotExist(err) {
			rep.Action = "skipped"
			rep.Note = "service not installed"
			return rep
		}
		_ = opts.Exec(ctx, "systemctl", "--user", "restart", name)
		rep.Action = "restarted"
		rep.Enabled = isEnabled()
		rep.Running = isActive()
		return rep

	case ActionStatus:
		rep.Action = "status"
		rep.Enabled = isEnabled()
		rep.Running = isActive()
		if _, err := os.Stat(unitPath); os.IsNotExist(err) {
			rep.Note = "unit file not installed"
		}
		return rep
	}
	rep.Action = "skipped"
	return rep
}
