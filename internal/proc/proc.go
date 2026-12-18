package proc

import (
	"context"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ProcNode represents a single process entry from `ps`.
type ProcNode struct {
	PID  int
	PPID int
	Stat string
	TTY  string
	Comm string
	Args string
}

// Snapshot holds a point-in-time process table indexed by PID and parent-to-children edges.
type Snapshot struct {
	ByPID    map[int]ProcNode
	Children map[int][]int
}

var psLineRe = regexp.MustCompile(`^(\d+)\s+(\d+)\s+(\S+)\s+(\S+)\s+(\S+)\s*(.*)$`)

// ParsePSSnapshot parses output from Linux or macOS `ps` commands into a Snapshot.
func ParsePSSnapshot(raw string) *Snapshot {
	snap := &Snapshot{
		ByPID:    make(map[int]ProcNode),
		Children: make(map[int][]int),
	}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		m := psLineRe.FindStringSubmatch(trimmed)
		if len(m) < 7 {
			continue
		}
		pid, err1 := strconv.Atoi(m[1])
		ppid, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil {
			continue
		}
		comm := m[5]
		if strings.Contains(comm, "/") {
			comm = filepath.Base(comm)
		}
		node := ProcNode{
			PID:  pid,
			PPID: ppid,
			Stat: m[3],
			TTY:  m[4],
			Comm: comm,
			Args: m[6],
		}
		snap.ByPID[pid] = node
		snap.Children[ppid] = append(snap.Children[ppid], pid)
	}
	return snap
}

// SnapshotProcesses executes the platform `ps` command and parses the process tree.
func SnapshotProcesses(ctx context.Context) (*Snapshot, error) {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "ps", psArgs()...)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return &Snapshot{
			ByPID:    make(map[int]ProcNode),
			Children: make(map[int][]int),
		}, err
	}
	return ParsePSSnapshot(string(out)), nil
}

// Subtree returns a BFS slice rooted at rootPID (including self), capped at maxNodes.
func (s *Snapshot) Subtree(rootPID, maxNodes int) []ProcNode {
	if s == nil || rootPID <= 0 {
		return nil
	}
	if maxNodes <= 0 {
		maxNodes = 80
	}
	out := make([]ProcNode, 0, 16)
	seen := make(map[int]struct{}, 16)
	queue := []int{rootPID}
	for len(queue) > 0 && len(out) < maxNodes {
		cur := queue[0]
		queue = queue[1:]
		if _, ok := seen[cur]; ok {
			continue
		}
		seen[cur] = struct{}{}
		if node, ok := s.ByPID[cur]; ok {
			out = append(out, node)
		}
		for _, child := range s.Children[cur] {
			if _, ok := seen[child]; !ok {
				queue = append(queue, child)
			}
		}
	}
	return out
}

// AncestorPIDs walks upward from startPID via PPID up to maxHops (including startPID).
func (s *Snapshot) AncestorPIDs(startPID, maxHops int) []int {
	if s == nil || startPID <= 1 {
		return nil
	}
	if maxHops <= 0 {
		maxHops = 40
	}
	out := make([]int, 0, 8)
	seen := make(map[int]struct{}, 8)
	cur := startPID
	for i := 0; i < maxHops && cur > 1; i++ {
		if _, ok := seen[cur]; ok {
			break
		}
		seen[cur] = struct{}{}
		out = append(out, cur)
		node, ok := s.ByPID[cur]
		if !ok || node.PPID == cur {
			break
		}
		cur = node.PPID
	}
	return out
}
