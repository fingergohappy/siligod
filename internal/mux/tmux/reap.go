package tmux

import (
	"context"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/proc"
)

type paneVictim struct {
	pid       int
	startTime string
}

// collectPaneVictims snapshots all descendant processes of the given tmux panes (plus any
// reparented processes still holding the exact same pane TTY), ordered deepest-descendant-first.
// Excludes PID <= 1, the current siligod process, and all ancestors of siligod.
func collectPaneVictims(ctx context.Context, panes []mux.PaneInfo) []paneVictim {
	if len(panes) == 0 {
		return nil
	}
	snap, _ := proc.SnapshotProcesses(ctx)
	if snap == nil {
		return nil
	}

	protected := map[int]struct{}{0: {}, 1: {}}
	myPID := os.Getpid()
	protected[myPID] = struct{}{}
	for _, anc := range snap.AncestorPIDs(myPID, 64) {
		protected[anc] = struct{}{}
	}

	seen := make(map[int]struct{})
	var ordered []int
	paneTTYs := make(map[string]struct{})

	for _, p := range panes {
		if tty := normalizeTTY(p.Tty); tty != "" {
			paneTTYs[tty] = struct{}{}
		}
		if p.Pid <= 1 {
			continue
		}
		// Subtree returns BFS (root first); walk in reverse so children/grandchildren are
		// signaled before their parent shell/agent.
		tree := snap.Subtree(p.Pid, 256)
		for i := len(tree) - 1; i >= 0; i-- {
			pid := tree[i].PID
			if _, skip := protected[pid]; skip {
				continue
			}
			if _, dup := seen[pid]; dup {
				continue
			}
			seen[pid] = struct{}{}
			ordered = append(ordered, pid)
		}
	}

	// Also catch any reparented process still holding the pane's TTY.
	if len(paneTTYs) > 0 {
		for pid, node := range snap.ByPID {
			if _, skip := protected[pid]; skip {
				continue
			}
			if _, dup := seen[pid]; dup {
				continue
			}
			tty := normalizeTTY(node.TTY)
			if tty == "" {
				continue
			}
			if _, match := paneTTYs[tty]; match {
				seen[pid] = struct{}{}
				ordered = append(ordered, pid)
			}
		}
	}

	victims := make([]paneVictim, 0, len(ordered))
	for _, pid := range ordered {
		victims = append(victims, paneVictim{
			pid:       pid,
			startTime: proc.ReadStartTime(pid, ""),
		})
	}
	return victims
}

func normalizeTTY(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "?" || s == "??" {
		return ""
	}
	return strings.TrimPrefix(s, "/dev/")
}

// reapPaneVictims sends SIGTERM to any surviving processes from killed pane(s), polls briefly
// up to grace for clean exit, and escalates remaining survivors to SIGKILL (verifying Linux
// /proc starttime to guard against PID reuse).
func reapPaneVictims(ctx context.Context, victims []paneVictim, grace time.Duration) {
	if len(victims) == 0 {
		return
	}
	if grace <= 0 {
		grace = 600 * time.Millisecond
	}

	alive := filterAliveVictims(victims)
	if len(alive) == 0 {
		return
	}

	for _, v := range alive {
		_ = syscall.Kill(v.pid, syscall.SIGTERM)
	}

	deadline := time.Now().Add(grace)
	for len(alive) > 0 && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
		alive = filterAliveVictims(alive)
	}

	for _, v := range alive {
		if victimMatches(v) {
			_ = syscall.Kill(v.pid, syscall.SIGKILL)
		}
	}
}

func filterAliveVictims(victims []paneVictim) []paneVictim {
	out := make([]paneVictim, 0, len(victims))
	for _, v := range victims {
		if victimMatches(v) {
			out = append(out, v)
		}
	}
	return out
}

func victimMatches(v paneVictim) bool {
	if v.pid <= 1 {
		return false
	}
	if err := syscall.Kill(v.pid, 0); err != nil {
		return false
	}
	if v.startTime != "" {
		cur := proc.ReadStartTime(v.pid, "")
		if cur == "" || cur != v.startTime {
			return false
		}
	}
	return true
}
