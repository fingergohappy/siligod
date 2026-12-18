package provider

import (
	"regexp"
	"strings"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
)

const (
	commBaseScore = 0.95
	argsBaseScore = 0.92
	depthPenalty  = 0.05
	minClaimScore = 0.55
)

var (
	// WrapperComm matches runtime wrappers and macOS semver native binary names (e.g. 2.1.326).
	WrapperComm   = regexp.MustCompile(`^(node|nodejs|bun|deno|python3?|bash|sh|\d+\.\d+\.\d+(?:[-+.\w]*)?)$`)
	bareShellComm = regexp.MustCompile(`^-?(bash|zsh|fish|sh|dash|ksh|tcsh|csh|nu|pwsh)$`)
)

// DetectSignature defines process matching rules for a provider.
type DetectSignature struct {
	ProviderID protocol.ProviderID
	Label      string
	Comm       *regexp.Regexp
	Args       *regexp.Regexp
}

func isStopped(stat string) bool {
	return len(stat) > 0 && (stat[0] == 'T' || stat[0] == 't')
}

func onPaneTTY(procTTY, paneTTY string) bool {
	if procTTY == "" || paneTTY == "" {
		return true
	}
	if procTTY == "?" {
		return false
	}
	a := strings.TrimPrefix(procTTY, "/dev/")
	b := strings.TrimPrefix(paneTTY, "/dev/")
	return a == b
}

func inForegroundGroup(stat string) bool {
	return stat == "" || strings.Contains(stat, "+")
}

// DetectForegroundAgent scores matching foreground processes in a pane's process tree.
func DetectForegroundAgent(ctx DetectContext, sig DetectSignature) *DetectResult {
	if len(ctx.ProcessTree) == 0 {
		fg := strings.TrimSpace(ctx.FgCommand)
		if sig.Comm.MatchString(fg) {
			return &DetectResult{
				ProviderID: sig.ProviderID,
				Confidence: 0.90,
				Label:      sig.Label,
			}
		}
		return nil
	}

	byPID := make(map[int]proc.ProcNode, len(ctx.ProcessTree))
	for _, p := range ctx.ProcessTree {
		byPID[p.PID] = p
	}

	var best *DetectResult
	for _, p := range ctx.ProcessTree {
		commHit := sig.Comm.MatchString(p.Comm)
		argsHit := !commHit && WrapperComm.MatchString(p.Comm) && sig.Args.MatchString(p.Args)
		if !commHit && !argsHit {
			continue
		}
		if isStopped(p.Stat) || !onPaneTTY(p.TTY, ctx.PaneTTY) || !inForegroundGroup(p.Stat) {
			continue
		}

		depth := 0
		cur := p.PID
		for cur != ctx.PanePID && depth < 50 {
			node, ok := byPID[cur]
			if !ok || node.PPID == cur {
				break
			}
			cur = node.PPID
			depth++
		}

		base := argsBaseScore
		if commHit {
			base = commBaseScore
		}
		conf := base - float64(depth)*depthPenalty
		if conf < minClaimScore {
			conf = minClaimScore
		}
		if best == nil || conf > best.Confidence {
			best = &DetectResult{
				ProviderID: sig.ProviderID,
				Confidence: conf,
				Label:      sig.Label,
				PID:        p.PID,
			}
		}
	}
	return best
}

// IsBareShell reports whether a pane is sitting at an idle interactive shell prompt.
func IsBareShell(fgCommand string, tree []proc.ProcNode, paneTTY string) bool {
	if !bareShellComm.MatchString(strings.TrimSpace(fgCommand)) {
		return false
	}
	for _, p := range tree {
		if isStopped(p.Stat) || !onPaneTTY(p.TTY, paneTTY) || !inForegroundGroup(p.Stat) {
			continue
		}
		if !bareShellComm.MatchString(p.Comm) {
			return false
		}
	}
	return true
}
