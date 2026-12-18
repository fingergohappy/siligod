package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const launchdMarker = "<!-- siligod managed service -->"

var launchdRunningRe = regexp.MustCompile(`(?i)state\s*=\s*running`)

func launchdLabel(role Role) string {
	if role == RoleNode {
		return "com.siligod.node"
	}
	return "com.siligod.hub"
}

func launchdPlistPath(opts Options) string {
	return filepath.Join(opts.HomeDir, "Library", "LaunchAgents", launchdLabel(opts.Role)+".plist")
}

func xmlEscape(s string) string {
	return strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	).Replace(s)
}

// RenderLaunchdPlist renders an isolated macOS LaunchAgent plist for siligod.
func RenderLaunchdPlist(opts Options) string {
	opts = normalizeOpts(opts)
	label := launchdLabel(opts.Role)
	subcmd := "hub"
	logName := "hub.log"
	if opts.Role == RoleNode {
		subcmd = "node"
		logName = "node.log"
	}
	logPath := filepath.Join(opts.DataDir, logName)
	pathEnv := dedupPaths([]string{
		filepath.Join(opts.HomeDir, ".gemini", "antigravity-cli", "bin"),
		filepath.Join(opts.HomeDir, ".local", "bin"),
		filepath.Dir(opts.BinaryPath),
		filepath.Join(opts.HomeDir, ".asdf", "shims"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	})

	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
%s
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>%s</string>
  </array>
  <key>WorkingDirectory</key>
  <string>%s</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>%s</string>
    <key>LANG</key>
    <string>en_US.UTF-8</string>
    <key>PATH</key>
    <string>%s</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, launchdMarker, xmlEscape(label), xmlEscape(opts.BinaryPath), subcmd,
		xmlEscape(opts.ConfigDir), xmlEscape(opts.HomeDir), xmlEscape(pathEnv),
		xmlEscape(logPath), xmlEscape(logPath))
}

func runLaunchd(ctx context.Context, action Action, opts Options) Report {
	label := launchdLabel(opts.Role)
	plistPath := launchdPlistPath(opts)
	domain := fmt.Sprintf("gui/%d", opts.UID)
	target := domain + "/" + label

	rep := Report{
		Platform: "darwin",
		Role:     opts.Role,
		Name:     label,
		Path:     plistPath,
	}

	isRunning := func() bool {
		r := opts.Exec(ctx, "launchctl", "print", target)
		return r.Err == nil && launchdRunningRe.MatchString(r.Stdout)
	}
	plistExists := func() bool {
		_, err := os.Stat(plistPath)
		return err == nil
	}

	switch action {
	case ActionInstall:
		_ = os.MkdirAll(opts.ConfigDir, 0o700)
		_ = os.MkdirAll(opts.DataDir, 0o755)
		_ = os.MkdirAll(filepath.Dir(plistPath), 0o755)
		content := RenderLaunchdPlist(opts)
		if err := os.WriteFile(plistPath, []byte(content), 0o644); err != nil {
			rep.Action = "skipped"
			rep.Note = err.Error()
			return rep
		}
		_ = opts.Exec(ctx, "launchctl", "bootout", domain, plistPath)
		_ = opts.Exec(ctx, "launchctl", "bootstrap", domain, plistPath)
		_ = opts.Exec(ctx, "launchctl", "kickstart", "-k", target)
		rep.Action = "installed"
		rep.Enabled = true
		rep.Running = isRunning()
		return rep

	case ActionUninstall:
		raw, err := os.ReadFile(plistPath)
		if os.IsNotExist(err) {
			rep.Action = "unchanged"
			return rep
		}
		if err != nil || !strings.Contains(string(raw), launchdMarker) {
			rep.Action = "skipped"
			rep.Note = "plist not managed by siligod"
			return rep
		}
		_ = opts.Exec(ctx, "launchctl", "bootout", domain, plistPath)
		_ = os.Remove(plistPath)
		rep.Action = "removed"
		return rep

	case ActionStart:
		if !plistExists() {
			rep.Action = "skipped"
			rep.Note = "plist not installed"
			return rep
		}
		if r := opts.Exec(ctx, "launchctl", "print", target); r.Err != nil {
			_ = opts.Exec(ctx, "launchctl", "bootstrap", domain, plistPath)
		}
		_ = opts.Exec(ctx, "launchctl", "kickstart", target)
		rep.Action = "started"
		rep.Enabled = true
		rep.Running = isRunning()
		return rep

	case ActionStop:
		if !plistExists() {
			rep.Action = "skipped"
			rep.Note = "plist not installed"
			return rep
		}
		// KeepAlive=true requires bootout to stop cleanly without respawning.
		_ = opts.Exec(ctx, "launchctl", "bootout", domain, plistPath)
		rep.Action = "stopped"
		rep.Enabled = true
		rep.Running = false
		return rep

	case ActionRestart:
		if !plistExists() {
			rep.Action = "skipped"
			rep.Note = "plist not installed"
			return rep
		}
		if r := opts.Exec(ctx, "launchctl", "kickstart", "-k", target); r.Err != nil {
			_ = opts.Exec(ctx, "launchctl", "bootstrap", domain, plistPath)
			_ = opts.Exec(ctx, "launchctl", "kickstart", "-k", target)
		}
		rep.Action = "restarted"
		rep.Enabled = true
		rep.Running = isRunning()
		return rep

	case ActionStatus:
		rep.Action = "status"
		rep.Enabled = plistExists()
		rep.Running = isRunning()
		return rep
	}
	rep.Action = "skipped"
	return rep
}
