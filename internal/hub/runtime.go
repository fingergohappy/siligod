package hub

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/filepreview"
	"github.com/fingergohappy/siligod/internal/gitdiff"
	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/push"
	"github.com/fingergohappy/siligod/internal/usage"
	"github.com/fingergohappy/siligod/internal/watcher"
)

// SetMux attaches a live Multiplexer (e.g. tmux.Driver) for local pane discovery and control.
func (h *Hub) SetMux(m mux.Multiplexer) {
	h.mu.Lock()
	h.liveMux = m
	h.mu.Unlock()
}

// SetProviders attaches the 4-provider Registry for live detection, hooks, models, and commands.
func (h *Hub) SetProviders(reg *provider.Registry) {
	h.mu.Lock()
	h.registry = reg
	h.mu.Unlock()
}

// SetCluster attaches a HubBridge for remote node discovery, RPC forwarding, and remote terminal streams.
func (h *Hub) SetCluster(b *cluster.HubBridge) {
	h.mu.Lock()
	h.cluster = b
	h.mu.Unlock()
	if b != nil {
		b.OnNodeConnected = func(info cluster.NodeInfo) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				_ = h.SyncRemoteNode(ctx, info.NodeID)
			}()
		}
		b.OnNodeDisconnected = func(nodeID string) {
			h.mu.Lock()
			for k, bp := range h.barePanes {
				if bp.MachineID == nodeID {
					delete(h.barePanes, k)
				}
			}
			h.mu.Unlock()
		}
		b.OnHook = func(nodeID string, prov protocol.ProviderID, payload map[string]any) {
			if payload == nil {
				return
			}
			if _, ok := payload["provider"]; !ok && prov != "" {
				payload["provider"] = string(prov)
			}
			payload["machineId"] = nodeID
			_ = h.IngestHook(context.Background(), payload)
		}
		b.OnEntries = func(_ string, sessionID, _ string, entries []provider.ChatEntry) {
			h.HandleChatEntries(context.Background(), sessionID, entries)
		}
		b.OnTerminalFrameRaw = func(f cluster.RemoteTerminalFrame) {
			sessID := h.findSessionByMachinePane(context.Background(), f.NodeID, f.PaneID)
			if sessID != "" {
				cols, rows := f.Cols, f.Rows
				if cols <= 0 {
					cols = 80
				}
				if rows <= 0 {
					rows = 24
				}
				if f.Snapshot && h.isDuplicateRecentSnapshot(sessID, cols, rows, 250*time.Millisecond) {
					return
				}
				h.BroadcastTerminalBytes(sessID, f.Data, cols, rows, f.Snapshot)
			}
		}
	}
}

// SetNotifier attaches a push.Notifier (APNs / Push Relay / Bark) for offline iOS alerts.
func (h *Hub) SetNotifier(n push.Notifier) {
	h.mu.Lock()
	h.notifier = n
	h.mu.Unlock()
}

// SetWatcher attaches a local transcript Watcher synced during SyncLocalPanes.
func (h *Hub) SetWatcher(w *watcher.Watcher) {
	h.mu.Lock()
	h.localWatcher = w
	h.mu.Unlock()
}

func (h *Hub) getProvider(id protocol.ProviderID) provider.AgentProvider {
	h.mu.RLock()
	reg := h.registry
	h.mu.RUnlock()
	if reg == nil {
		return nil
	}
	return reg.Get(id)
}

func (h *Hub) isLocalMachine(machineID string) bool {
	return strings.TrimSpace(machineID) == "" ||
		strings.EqualFold(machineID, cluster.LocalNodeID) ||
		strings.EqualFold(machineID, h.machineID)
}

var idleShellCommands = map[string]struct{}{
	"sh":      {},
	"bash":    {},
	"zsh":     {},
	"fish":    {},
	"dash":    {},
	"ash":     {},
	"ksh":     {},
	"mksh":    {},
	"tcsh":    {},
	"csh":     {},
	"nu":      {},
	"nushell": {},
	"pwsh":       {},
	"pwsh.exe":   {},
	"powershell": {},
	"powershell.exe": {},
	"cmd":        {},
	"cmd.exe":    {},
	"elvish":     {},
	"xonsh":   {},
}

// isShellCommand reports whether tmux's pane_current_command denotes an interactive shell.
func isShellCommand(cmd string) bool {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return false
	}
	s = strings.TrimPrefix(s, "-")
	if strings.Contains(s, "/") {
		s = filepath.Base(s)
	}
	s = strings.TrimPrefix(s, "-")
	s = strings.ToLower(strings.TrimSpace(s))
	_, ok := idleShellCommands[s]
	return ok
}

// isIdleShellPane reports whether a non-agent tmux pane is sitting at an idle interactive shell
// prompt where launching an agent or command is safe. Panes running foreground editors/tools
// (e.g. nvim, vim, htop, tail, ssh) or foreground child scripts are excluded from barePanes.
func isIdleShellPane(p mux.PaneInfo, tree []proc.ProcNode) bool {
	if !isShellCommand(p.ForegroundCmd) {
		return false
	}
	if len(tree) == 0 || p.Pid <= 0 {
		return true
	}
	for _, n := range tree {
		if n.PID == p.Pid {
			continue
		}
		// Any descendant process still attached to the terminal's foreground process group ('+')
		// indicates the shell is busy (e.g., running a shell script or subcommand), not idle.
		if strings.Contains(n.Stat, "+") {
			return false
		}
	}
	return true
}

func (h *Hub) hasLiveTarget() bool {
	h.mu.RLock()
	ok := h.liveMux != nil || h.cluster != nil
	h.mu.RUnlock()
	return ok
}

func (h *Hub) resolvePendingQuestionsForTerminal(ctx context.Context, sessionID string) {
	qs, err := h.store.ListPendingQuestions(ctx)
	if err != nil || len(qs) == 0 {
		return
	}
	ts := nowUTC()
	for _, q := range qs {
		if q.SessionID != sessionID || q.Status != protocol.QuestionPending {
			continue
		}
		q.Status = protocol.QuestionResolvedTerminal
		q.ResolvedAt = &ts
		if uerr := h.store.UpsertQuestion(ctx, q); uerr == nil {
			_, _ = h.emit(ctx, protocol.EventQuestionResolved, sessionID, map[string]any{"question": q})
		}
	}
}

func (h *Hub) resetIdleScreenStreak(sessionID string) {
	h.mu.Lock()
	delete(h.idleScreenStreak, sessionID)
	h.mu.Unlock()
}

// reconcileScreenActivity reconciles sess.Status against live terminal screen activity.
// Returns (changed, becameIdle) so callers can emit session.upsert, end LiveActivity, and drain queue.
func (h *Hub) reconcileScreenActivity(sess *protocol.AgentSession, busy, interrupted bool) (changed bool, becameIdle bool) {
	if sess == nil || sess.Status == protocol.StatusWaiting {
		return false, false
	}
	if busy {
		h.resetIdleScreenStreak(sess.ID)
		if sess.Status == protocol.StatusIdle {
			sess.Status = protocol.StatusRunning
			sess.UpdatedAt = nowUTC()
			return true, false
		}
		return false, false
	}
	if sess.Status != protocol.StatusRunning {
		h.resetIdleScreenStreak(sess.ID)
		return false, false
	}
	updatedAt, err := time.Parse(time.RFC3339, sess.UpdatedAt)
	if err != nil {
		return false, false
	}
	age := time.Since(updatedAt)
	if interrupted && age >= 2*time.Second {
		sess.Status = protocol.StatusIdle
		sess.UpdatedAt = nowUTC()
		h.resetIdleScreenStreak(sess.ID)
		return true, true
	}
	if age >= 6*time.Second {
		h.mu.Lock()
		streak := h.idleScreenStreak[sess.ID] + 1
		h.idleScreenStreak[sess.ID] = streak
		h.mu.Unlock()
		if streak >= 2 {
			sess.Status = protocol.StatusIdle
			sess.UpdatedAt = nowUTC()
			h.resetIdleScreenStreak(sess.ID)
			return true, true
		}
	}
	return false, false
}

// reconcileMachineBoot detects an OS reboot for machineID by comparing currentBootID against
// the last persisted boot ID in SQLite. On a confirmed reboot, all sessions previously stored for
// machineID are deleted and session.remove is emitted BEFORE pane discovery runs, preventing newly
// spawned panes that reuse old tmux pane IDs (%0, %1, ...) from inheriting stale metadata.
func (h *Hub) reconcileMachineBoot(ctx context.Context, machineID, currentBootID string) {
	currentBootID = strings.TrimSpace(currentBootID)
	machineID = strings.TrimSpace(machineID)
	if currentBootID == "" || machineID == "" {
		return
	}

	h.mu.RLock()
	cached := h.bootIDs[machineID]
	w := h.localWatcher
	cl := h.cluster
	h.mu.RUnlock()
	if cached == currentBootID {
		return
	}

	metaKey := "boot_id:" + machineID
	stored, err := h.store.GetMeta(ctx, metaKey)
	if err != nil {
		return
	}
	if stored == currentBootID {
		h.mu.Lock()
		h.bootIDs[machineID] = currentBootID
		h.mu.Unlock()
		return
	}
	if stored == "" {
		// First boot after upgrading to boot-ID tracking: record without wiping live sessions.
		if err := h.store.SetMeta(ctx, metaKey, currentBootID); err == nil {
			h.mu.Lock()
			h.bootIDs[machineID] = currentBootID
			h.mu.Unlock()
		}
		return
	}

	// Confirmed OS reboot (stored != currentBootID): purge all stale sessions for this machine.
	isLocal := h.isLocalMachine(machineID)
	reaped := 0
	if allSessions, err := h.store.ListSessions(ctx); err == nil {
		for _, s := range allSessions {
			belongs := (isLocal && h.isLocalMachine(s.MachineID)) || (!isLocal && s.MachineID == machineID)
			if !belongs {
				continue
			}
			_ = h.store.DeleteSession(ctx, s.ID)
			h.mu.Lock()
			delete(h.liveMeta, s.ID)
			delete(h.historyHydrated, s.ID)
			delete(h.historyEmptyAt, s.ID)
			delete(h.recentInjected, s.ID)
			delete(h.liveActivity, s.ID)
			delete(h.termResized, s.ID)
			delete(h.idleScreenStreak, s.ID)
			delete(h.turnDiffs, s.ID)
			delete(h.bgTrackers, s.ID)
			delete(h.bgHydrated, s.ID)
			h.mu.Unlock()
			h.clearAutoDrainGuard(s.ID)
			if isLocal && w != nil && s.PaneID != "" {
				w.Forget(s.PaneID)
			} else if !isLocal && cl != nil && s.PaneID != "" {
				cl.ForgetPane(machineID, s.PaneID)
			}
			_, _ = h.emit(ctx, protocol.EventSessionRemove, s.ID, map[string]any{"sessionId": s.ID})
			reaped++
		}
	}

	h.mu.Lock()
	for k, bp := range h.barePanes {
		if (isLocal && h.isLocalMachine(bp.MachineID)) || (!isLocal && bp.MachineID == machineID) {
			delete(h.barePanes, k)
		}
	}
	h.bootIDs[machineID] = currentBootID
	h.mu.Unlock()

	if err := h.store.SetMeta(ctx, metaKey, currentBootID); err == nil {
		log.Printf("boot_id change detected for machine=%s (old=%s new=%s): purged %d stale sessions", machineID, stored, currentBootID, reaped)
	}
}

// SyncLocalPanes discovers local tmux panes, identifies running coding agents and bare shell panes,
// refreshes ctx%/quota snapshots, reaps dead local panes, and updates the local transcript watcher.
func (h *Hub) SyncLocalPanes(ctx context.Context) error {
	h.reconcileMachineBoot(ctx, h.machineID, proc.ReadBootID())

	h.mu.RLock()
	m := h.liveMux
	reg := h.registry
	w := h.localWatcher
	h.mu.RUnlock()
	if m == nil || reg == nil {
		return nil
	}

	panes, err := m.ListPanes(ctx)
	if err != nil {
		return err
	}
	snap, _ := proc.SnapshotProcesses(ctx)

	newBare := make(map[string]protocol.BarePane)
	alivePanes := make(map[string]struct{})
	var watchTargets []watcher.Target

	for _, p := range panes {
		var tree []proc.ProcNode
		if snap != nil {
			tree = snap.Subtree(p.Pid, 80)
		}
		hit := reg.DetectPane(provider.DetectContext{
			PaneID:      p.ID,
			PanePID:     p.Pid,
			PaneTTY:     p.Tty,
			FgCommand:   p.ForegroundCmd,
			Cwd:         p.Cwd,
			ProcessTree: tree,
		})
		if hit == nil {
			if isIdleShellPane(p, tree) {
				bpID := h.machineID + ":" + p.ID
				newBare[bpID] = protocol.BarePane{
					ID:        bpID,
					MachineID: h.machineID,
					PaneID:    p.ID,
					PaneCoord: fmt.Sprintf("%s:%d.%d (%s)", p.Session, p.Window, p.Index, p.ID),
					Proc:      p.ForegroundCmd,
					Cwd:       p.Cwd,
					CanLaunch: true,
				}
			}
			continue
		}

		alivePanes[p.ID] = struct{}{}
		sessID := h.findSessionByMachinePane(ctx, h.machineID, p.ID)
		if sessID == "" {
			sessID = fmt.Sprintf("sess-%s-%s", h.machineID, strings.TrimPrefix(p.ID, "%"))
		}
		existing, getErr := h.store.GetSession(ctx, sessID)
		ts := nowUTC()
		short := filepath.Base(strings.TrimRight(p.Cwd, "/"))
		if short == "" || short == "." || short == "/" {
			short = string(hit.ProviderID)
		}

		sess := existing
		if getErr != nil {
			sess = protocol.AgentSession{
				ID:         sessID,
				Title:      short,
				ShortTitle: short,
				Provider:   hit.ProviderID,
				MachineID:  h.machineID,
				Branch:     "main",
				PaneID:     p.ID,
				PaneCoord:  fmt.Sprintf("%s:%d.%d (%s)", p.Session, p.Window, p.Index, p.ID),
				Cwd:        p.Cwd,
				Status:     protocol.StatusIdle,
				Attached:   false,
				Preview:    hit.Label + " 运行中",
				UpdatedAt:  ts,
				Queue:      []protocol.QueuedPrompt{},
			}
		} else {
			sess.Provider = hit.ProviderID
			sess.PaneID = p.ID
			sess.PaneCoord = fmt.Sprintf("%s:%d.%d (%s)", p.Session, p.Window, p.Index, p.ID)
			sess.Cwd = p.Cwd
		}

		prevBranch, prevModel, prevModelShort, prevEffort, prevCtx, prevQuota, prevSendNow, prevStatus := sess.Branch, sess.ModelID, sess.ModelShort, sess.Effort, sess.CtxPct, sess.QuotaText, sess.SupportsSendNow, sess.Status
		prevQuotas := slices.Clone(sess.Quotas)
		sess.SupportsSendNow = h.sendNowCapability(hit.ProviderID).SupportsTrigger
		if br := gitdiff.ReadBranchFast(p.Cwd); br != "" {
			sess.Branch = br
		}

		h.mu.Lock()
		meta := h.liveMeta[sess.ID]
		meta.agentPID = hit.PID
		h.liveMeta[sess.ID] = meta
		h.mu.Unlock()

		statusChanged, becameIdle, bgChanged := false, false, false
		var capturedBgSnap usage.ScreenBackgroundSnapshot
		if capper, ok := m.(mux.Capturer); ok {
			if screen, capErr := capper.CapturePane(ctx, p.ID, 30, true); capErr == nil && screen != "" {
				if u := usage.ParseFromScreen(screen, string(hit.ProviderID), usage.ParseOptions{}); u != nil {
					if u.ContextUsedPct != nil {
						sess.CtxPct = *u.ContextUsedPct
					}
					if qt, qp := usage.FormatQuotaText(u); qt != "" {
						sess.QuotaText = qt
						sess.QuotaPct = qp
					}
					if qws := quotaWindowsFromUsage(u); len(qws) > 0 {
						sess.Quotas = qws
					}
				}
				if prov := reg.Get(hit.ProviderID); prov != nil {
					if ms, msErr := prov.InspectModelState(ctx, p.ID, screen, meta.transcriptPath, nil); msErr == nil {
						if ms.CurrentModelID != "" {
							sess.ModelID = ms.CurrentModelID
						}
						if ms.CurrentModelLabel != "" {
							sess.ModelLabel = ms.CurrentModelLabel
							sess.ModelShort = ms.CurrentModelLabel
							for _, opt := range ms.Models {
								if (opt.ID == ms.CurrentModelID || opt.Label == ms.CurrentModelLabel) && opt.ShortLabel != "" {
									sess.ModelShort = opt.ShortLabel
									break
								}
							}
						}
						if ms.CurrentEffort != "" {
							sess.Effort = ms.CurrentEffort
						} else if ms.CurrentModelLabel != "" && !ms.SupportsEffortSwitch {
							sess.Effort = ""
						}
					}
				}
				busy, interrupted := usage.DetectScreenActivity(screen, string(hit.ProviderID))
				statusChanged, becameIdle = h.reconcileScreenActivity(&sess, busy, interrupted)
				capturedBgSnap = usage.DetectScreenBackgroundTasks(screen, string(hit.ProviderID))
				bgChanged = h.reconcileBackgroundTasks(&sess, capturedBgSnap, time.Now())
			}
		}

		h.populateSessionCapabilities(&sess)
		changed := getErr != nil ||
			sess.Branch != prevBranch ||
			sess.ModelID != prevModel ||
			sess.ModelShort != prevModelShort ||
			sess.Effort != prevEffort ||
			sess.CtxPct != prevCtx ||
			sess.QuotaText != prevQuota ||
			!slices.Equal(sess.Quotas, prevQuotas) ||
			sess.SupportsSendNow != prevSendNow ||
			sess.Status != prevStatus ||
			bgChanged
		if err := h.store.UpsertSession(ctx, sess); err == nil && changed {
			_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
			if becameIdle {
				h.updateLiveActivityAsync(ctx, sess, sess.Preview, "end")
				go func(id string) {
					_, _, _ = h.drainNextQueuedIfIdle(context.Background(), id, false)
				}(sess.ID)
			} else if statusChanged {
				h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
			}
		}

		if sess.Attached {
			if prov := reg.Get(hit.ProviderID); prov != nil {
				h.mu.RLock()
				cached := h.liveMeta[sess.ID]
				h.mu.RUnlock()

				var nativeSID, tp string
				usedFallback := false
				if ns := prov.ResolveNativeSession(ctx, p.ID, hit.PID, p.Cwd, false, nil); ns != nil {
					nativeSID = ns.SessionID
					tp = ns.TranscriptPath
				}
				if tp == "" && cached.transcriptPath != "" && !cached.transcriptFallback {
					if nativeSID == "" {
						nativeSID = cached.nativeSessionID
					}
					tp = cached.transcriptPath
				}
				if tp == "" {
					if ns := prov.ResolveNativeSession(ctx, p.ID, hit.PID, p.Cwd, true, nil); ns != nil {
						if nativeSID == "" {
							nativeSID = ns.SessionID
						}
						tp = ns.TranscriptPath
						if tp != "" {
							usedFallback = true
						}
					}
				}
				if tp != "" && cached.transcriptFallback && cached.transcriptPath != "" && tp != cached.transcriptPath && w != nil {
					w.MarkAwaitingTranscript(p.ID)
				}
				if nativeSID != "" || tp != "" {
					h.mu.Lock()
					m2 := h.liveMeta[sess.ID]
					if nativeSID != "" {
						m2.nativeSessionID = nativeSID
					}
					if tp != "" {
						m2.transcriptPath = tp
						m2.transcriptFallback = usedFallback
					}
					h.liveMeta[sess.ID] = m2
					alreadyBgHydrated := h.bgHydrated[sess.ID]
					h.mu.Unlock()

					if tp != "" && !alreadyBgHydrated {
						if bgProv, ok := prov.(provider.BackgroundHistoryProvider); ok {
							bgItems, bgErr := bgProv.FetchBackgroundTasks(ctx, provider.TranscriptRef{
								PaneID:         p.ID,
								SessionID:      nativeSID,
								TranscriptPath: tp,
								Cwd:            p.Cwd,
							}, nil)
							if bgErr == nil {
								h.mu.Lock()
								h.bgHydrated[sess.ID] = true
								h.mu.Unlock()
								h.seedBackgroundTasks(ctx, sess.ID, bgItems, capturedBgSnap)
							}
						}
					}
				}
				watchTargets = append(watchTargets, watcher.Target{
					SessionID:       sess.ID,
					PaneID:          p.ID,
					ProviderID:      hit.ProviderID,
					NativeSessionID: nativeSID,
					TranscriptPath:  tp,
					Cwd:             p.Cwd,
				})
			}
		}
	}

	// Reap stale local sessions whose pane died or no longer runs an agent.
	if allSessions, err := h.store.ListSessions(ctx); err == nil {
		for _, s := range allSessions {
			if !h.isLocalMachine(s.MachineID) || s.PaneID == "" {
				continue
			}
			if _, stillAlive := alivePanes[s.PaneID]; !stillAlive {
				_ = h.store.DeleteSession(ctx, s.ID)
				h.mu.Lock()
				delete(h.liveMeta, s.ID)
				delete(h.historyHydrated, s.ID)
				delete(h.historyEmptyAt, s.ID)
				delete(h.recentInjected, s.ID)
				delete(h.idleScreenStreak, s.ID)
				delete(h.turnDiffs, s.ID)
				delete(h.bgTrackers, s.ID)
				delete(h.bgHydrated, s.ID)
				h.mu.Unlock()
				if w != nil {
					w.Forget(s.PaneID)
				}
				_, _ = h.emit(ctx, protocol.EventSessionRemove, s.ID, map[string]any{"sessionId": s.ID})
			}
		}
	}

	// Replace local barePanes while preserving remote nodes' barePanes.
	h.mu.Lock()
	for k, bp := range h.barePanes {
		if h.isLocalMachine(bp.MachineID) {
			delete(h.barePanes, k)
		}
	}
	for k, bp := range newBare {
		h.barePanes[k] = bp
	}
	h.mu.Unlock()

	if w != nil {
		if w.SetTargets(watchTargets) {
			w.Kick(ctx)
		}
	}
	return nil
}

// pollForNewTranscript quickly re-syncs panes after SendPrompt when a session has not yet bound
// an authoritative transcript file (e.g. Pi lazy-flush creating its first .jsonl on turn #1).
func (h *Hub) pollForNewTranscript(sessionID, machineID, startPath string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, wait := range []time.Duration{350 * time.Millisecond, 850 * time.Millisecond, 1300 * time.Millisecond} {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
		if h.isLocalMachine(machineID) {
			_ = h.SyncLocalPanes(ctx)
		} else {
			h.mu.RLock()
			cl := h.cluster
			h.mu.RUnlock()
			if cl != nil && cl.IsOnline(machineID) {
				_ = h.SyncRemoteNode(ctx, machineID)
			}
		}
		h.mu.RLock()
		meta := h.liveMeta[sessionID]
		h.mu.RUnlock()
		if meta.transcriptPath != "" && (!meta.transcriptFallback || meta.transcriptPath != startPath) {
			return
		}
	}
}

// SyncRemoteNode discovers agent sessions and bare panes on a connected Remote Node,
// reaps dead remote sessions, and pushes the authoritative TrackedSession list back to the node.
func (h *Hub) SyncRemoteNode(ctx context.Context, nodeID string) error {
	h.mu.RLock()
	cl := h.cluster
	h.mu.RUnlock()
	if cl == nil || !cl.IsOnline(nodeID) {
		return ErrMachineOffline
	}
	h.reconcileMachineBoot(ctx, nodeID, cl.NodeBootID(nodeID))

	var detected []cluster.RemoteDetectedPane
	if err := cl.CallRPC(ctx, nodeID, "discoverPanes", nil, &detected); err != nil {
		return err
	}
	var allPanes []mux.PaneInfo
	_ = cl.CallRPC(ctx, nodeID, "listPanes", nil, &allPanes)

	agentPanes := make(map[string]struct{}, len(detected))
	tracked := make([]cluster.TrackedSession, 0, len(detected))
	ts := nowUTC()

	for _, d := range detected {
		agentPanes[d.PaneID] = struct{}{}
		sessID := h.findSessionByMachinePane(ctx, nodeID, d.PaneID)
		if sessID == "" {
			sessID = fmt.Sprintf("sess-%s-%s", nodeID, strings.TrimPrefix(d.PaneID, "%"))
		}
		existing, getErr := h.store.GetSession(ctx, sessID)
		short := filepath.Base(strings.TrimRight(d.Cwd, "/"))
		if short == "" || short == "." || short == "/" {
			short = string(d.ProviderID)
		}
		sess := existing
		prevBranch, prevModel, prevModelShort, prevEffort, prevCtx, prevQuota, prevSendNow, prevStatus := sess.Branch, sess.ModelID, sess.ModelShort, sess.Effort, sess.CtxPct, sess.QuotaText, sess.SupportsSendNow, sess.Status
		prevQuotas := slices.Clone(sess.Quotas)
		if getErr != nil {
			sess = protocol.AgentSession{
				ID:              sessID,
				Title:           short,
				ShortTitle:      short,
				Provider:        d.ProviderID,
				MachineID:       nodeID,
				Branch:          "main",
				PaneID:          d.PaneID,
				PaneCoord:       fmt.Sprintf("%s:%d.%d (%s)", d.Session, d.Window, d.Index, d.PaneID),
				Cwd:             d.Cwd,
				Status:          protocol.StatusIdle,
				Attached:        false,
				Preview:         d.ProviderLabel + " 运行中",
				UpdatedAt:       ts,
				Queue:           []protocol.QueuedPrompt{},
				SupportsSendNow: d.SupportsSendNow,
			}
		} else {
			sess.Provider = d.ProviderID
			sess.PaneCoord = fmt.Sprintf("%s:%d.%d (%s)", d.Session, d.Window, d.Index, d.PaneID)
			sess.Cwd = d.Cwd
			sess.SupportsSendNow = d.SupportsSendNow
		}
		if d.Branch != "" {
			sess.Branch = d.Branch
		}
		if d.CtxPct != nil {
			sess.CtxPct = *d.CtxPct
		}
		if d.QuotaText != "" {
			sess.QuotaText = d.QuotaText
			sess.QuotaPct = d.QuotaPct
		}
		if len(d.Quotas) > 0 {
			sess.Quotas = slices.Clone(d.Quotas)
		}
		if d.ModelID != "" {
			sess.ModelID = d.ModelID
		}
		if d.ModelLabel != "" {
			sess.ModelLabel = d.ModelLabel
		}
		if d.ModelShort != "" {
			sess.ModelShort = d.ModelShort
		} else if d.ModelLabel != "" && sess.ModelShort == "" {
			sess.ModelShort = d.ModelLabel
		}
		if d.Effort != "" {
			sess.Effort = d.Effort
		} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(d.ModelLabel)), "orchestrator") {
			sess.Effort = ""
		}

		statusChanged, becameIdle, bgChanged := false, false, false
		if d.ScreenBusy != nil {
			statusChanged, becameIdle = h.reconcileScreenActivity(&sess, *d.ScreenBusy, d.ScreenInterrupted)
		}
		if d.ScreenBackground != nil {
			bgChanged = h.reconcileBackgroundTasks(&sess, *d.ScreenBackground, time.Now())
		}

		h.populateSessionCapabilities(&sess)
		changed := getErr != nil ||
			sess.Branch != prevBranch ||
			sess.ModelID != prevModel ||
			sess.ModelShort != prevModelShort ||
			sess.Effort != prevEffort ||
			sess.CtxPct != prevCtx ||
			sess.QuotaText != prevQuota ||
			!slices.Equal(sess.Quotas, prevQuotas) ||
			sess.SupportsSendNow != prevSendNow ||
			sess.Status != prevStatus ||
			bgChanged
		if err := h.store.UpsertSession(ctx, sess); err == nil && changed {
			_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
			if becameIdle {
				h.updateLiveActivityAsync(ctx, sess, sess.Preview, "end")
				go func(id string) {
					_, _, _ = h.drainNextQueuedIfIdle(context.Background(), id, false)
				}(sess.ID)
			} else if statusChanged {
				h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
			}
		}

		agentPID := d.AgentPID
		if agentPID <= 0 {
			agentPID = d.PanePID
		}
		supportsCopy := d.SupportsSendNow
		h.mu.Lock()
		cached := h.liveMeta[sess.ID]
		nativeSID := d.SessionID
		tp := d.TranscriptPath
		usedFallback := d.TranscriptFallback
		if tp == "" && cached.transcriptPath != "" && !cached.transcriptFallback {
			if nativeSID == "" {
				nativeSID = cached.nativeSessionID
			}
			tp = cached.transcriptPath
			usedFallback = false
		}
		newlyResolvedTranscript := cached.transcriptPath == "" && tp != ""
		needHydrate := sess.Attached && tp != "" && (newlyResolvedTranscript || !h.historyHydrated[sess.ID])
		if newlyResolvedTranscript {
			delete(h.historyEmptyAt, sess.ID)
		}
		h.liveMeta[sess.ID] = liveSessionMeta{
			agentPID:           agentPID,
			nativeSessionID:    nativeSID,
			transcriptPath:     tp,
			transcriptFallback: usedFallback,
			supportsSendNow:    &supportsCopy,
		}
		h.mu.Unlock()
		if sess.Attached {
			tracked = append(tracked, cluster.TrackedSession{
				SessionID:       sess.ID,
				PaneID:          d.PaneID,
				PanePID:         agentPID,
				ProviderID:      d.ProviderID,
				NativeSessionID: nativeSID,
				TranscriptPath:  tp,
				Cwd:             d.Cwd,
			})
			if needHydrate {
				go h.hydrateSessionHistory(context.Background(), sess, false)
			}
		}
	}

	// Reap dead remote sessions belonging to nodeID.
	if allSessions, err := h.store.ListSessions(ctx); err == nil {
		for _, s := range allSessions {
			if s.MachineID != nodeID || s.PaneID == "" {
				continue
			}
			if _, alive := agentPanes[s.PaneID]; !alive {
				_ = h.store.DeleteSession(ctx, s.ID)
				h.mu.Lock()
				delete(h.liveMeta, s.ID)
				delete(h.historyHydrated, s.ID)
				delete(h.historyEmptyAt, s.ID)
				delete(h.recentInjected, s.ID)
				delete(h.idleScreenStreak, s.ID)
				delete(h.turnDiffs, s.ID)
				delete(h.bgTrackers, s.ID)
				delete(h.bgHydrated, s.ID)
				h.mu.Unlock()
				cl.ForgetPane(nodeID, s.PaneID)
				_, _ = h.emit(ctx, protocol.EventSessionRemove, s.ID, map[string]any{"sessionId": s.ID})
			}
		}
	}

	// Refresh remote bare panes for nodeID.
	h.mu.Lock()
	for k, bp := range h.barePanes {
		if bp.MachineID == nodeID {
			delete(h.barePanes, k)
		}
	}
	for _, p := range allPanes {
		if _, isAgent := agentPanes[p.ID]; isAgent {
			continue
		}
		if !isIdleShellPane(p, nil) {
			continue
		}
		bpID := nodeID + ":" + p.ID
		h.barePanes[bpID] = protocol.BarePane{
			ID:        bpID,
			MachineID: nodeID,
			PaneID:    p.ID,
			PaneCoord: fmt.Sprintf("%s:%d.%d (%s)", p.Session, p.Window, p.Index, p.ID),
			Proc:      p.ForegroundCmd,
			Cwd:       p.Cwd,
			CanLaunch: true,
		}
	}
	h.mu.Unlock()

	cl.SyncSessions(nodeID, tracked)
	return nil
}

// refreshAttachedTargets immediately updates local watcher or remote node tracked
// sessions when a session's attached state is toggled via PATCH /v1/sessions/{id}.
func (h *Hub) refreshAttachedTargets(ctx context.Context, sess protocol.AgentSession) {
	h.mu.RLock()
	hasLocal := h.liveMux != nil && h.registry != nil
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(sess.MachineID) {
		if hasLocal {
			_ = h.SyncLocalPanes(ctx)
		}
		return
	}
	if cl != nil && cl.IsOnline(sess.MachineID) {
		_ = h.SyncRemoteNode(ctx, sess.MachineID)
	}
}

const historyFetchLimit = 500

// hydrateSessionHistory backfills historical conversation turns from the session's native
// JSONL transcript (local or remote node) into SQLite strictly before any existing live items.
func (h *Hub) hydrateSessionHistory(ctx context.Context, sess protocol.AgentSession, forceRefresh bool) {
	if sess.ID == "" {
		return
	}
	h.mu.RLock()
	if !forceRefresh {
		if h.historyHydrated[sess.ID] {
			h.mu.RUnlock()
			return
		}
		if emptyAt, ok := h.historyEmptyAt[sess.ID]; ok && time.Since(emptyAt) < 10*time.Second {
			h.mu.RUnlock()
			return
		}
	}
	reg := h.registry
	cl := h.cluster
	meta := h.liveMeta[sess.ID]
	h.mu.RUnlock()

	if reg == nil && cl == nil {
		return
	}

	h.historyMu.Lock()
	defer h.historyMu.Unlock()

	h.mu.RLock()
	if !forceRefresh && h.historyHydrated[sess.ID] {
		h.mu.RUnlock()
		return
	}
	meta = h.liveMeta[sess.ID]
	h.mu.RUnlock()

	existing, _, _ := h.store.ListTimelineItems(ctx, sess.ID, "", 500)
	liveExisting := make([]protocol.TimelineItem, 0, len(existing))
	for _, it := range existing {
		if !strings.HasPrefix(it.ID, "hist-") {
			liveExisting = append(liveExisting, it)
		}
	}

	ref := provider.TranscriptRef{
		PaneID:         sess.PaneID,
		SessionID:      meta.nativeSessionID,
		TranscriptPath: meta.transcriptPath,
		Cwd:            sess.Cwd,
	}

	var entries []provider.ChatEntry
	var hydratedBg []protocol.BackgroundTaskItem
	if h.isLocalMachine(sess.MachineID) {
		if reg == nil {
			return
		}
		prov := reg.Get(sess.Provider)
		if prov == nil {
			return
		}
		if ref.TranscriptPath == "" {
			if ns := prov.ResolveNativeSession(ctx, sess.PaneID, meta.agentPID, sess.Cwd, true, nil); ns != nil {
				if ns.SessionID != "" {
					ref.SessionID = ns.SessionID
				}
				if ns.TranscriptPath != "" {
					ref.TranscriptPath = ns.TranscriptPath
				}
				h.mu.Lock()
				m2 := h.liveMeta[sess.ID]
				m2.nativeSessionID = ref.SessionID
				m2.transcriptPath = ref.TranscriptPath
				h.liveMeta[sess.ID] = m2
				h.mu.Unlock()
			}
		}
		fetched, src, err := prov.FetchHistory(ctx, ref, historyFetchLimit, nil)
		if err != nil {
			return
		}
		entries = fetched
		if src != "" && ref.TranscriptPath == "" {
			ref.TranscriptPath = src
			h.mu.Lock()
			m2 := h.liveMeta[sess.ID]
			m2.transcriptPath = src
			h.liveMeta[sess.ID] = m2
			h.mu.Unlock()
		}
		if bgProv, ok := prov.(provider.BackgroundHistoryProvider); ok {
			hydratedBg, _ = bgProv.FetchBackgroundTasks(ctx, ref, nil)
		}
	} else {
		if cl == nil || !cl.IsOnline(sess.MachineID) {
			return
		}
		var res cluster.FetchHistoryResult
		if err := cl.CallRPC(ctx, sess.MachineID, "fetchHistory", cluster.FetchHistoryParams{
			ProviderID:     sess.Provider,
			PaneID:         sess.PaneID,
			AgentPID:       meta.agentPID,
			SessionID:      ref.SessionID,
			TranscriptPath: ref.TranscriptPath,
			Cwd:            sess.Cwd,
			Limit:          historyFetchLimit,
		}, &res); err != nil {
			return
		}
		entries = res.Entries
		hydratedBg = res.BackgroundTasks
		if res.Source != "" && ref.TranscriptPath == "" {
			h.mu.Lock()
			m2 := h.liveMeta[sess.ID]
			m2.transcriptPath = res.Source
			h.liveMeta[sess.ID] = m2
			h.mu.Unlock()
		}
	}

	if len(hydratedBg) > 0 {
		h.mu.Lock()
		h.bgHydrated[sess.ID] = true
		h.mu.Unlock()
		h.seedBackgroundTasks(ctx, sess.ID, hydratedBg, usage.ScreenBackgroundSnapshot{})
	}

	if len(entries) == 0 {
		h.mu.Lock()
		h.historyEmptyAt[sess.ID] = time.Now()
		h.mu.Unlock()
		return
	}

	histItems := chatEntriesToTimelineItems(sess.ID, entries)
	histItems = trimOverlappingHistory(histItems, liveExisting)
	if len(histItems) > 0 {
		_ = h.store.ReplaceHistoryTimelineItems(ctx, sess.ID, histItems)
	}

	h.mu.Lock()
	if sess.Attached {
		h.historyHydrated[sess.ID] = true
		delete(h.historyEmptyAt, sess.ID)
	} else {
		// Unattached previews stay fresh across reconnects with a 10s cooldown.
		h.historyEmptyAt[sess.ID] = time.Now()
	}
	h.mu.Unlock()
}

func chatEntriesToTimelineItems(sessionID string, entries []provider.ChatEntry) []protocol.TimelineItem {
	out := make([]protocol.TimelineItem, 0, len(entries))
	occ := make(map[string]int, len(entries))
	fallbackTS := nowUTC()

	for _, e := range entries {
		ts := strings.TrimSpace(e.TS)
		if ts == "" {
			ts = fallbackTS
		}
		sig := sessionID + "|" + e.Role + "|" + ts + "|" + e.Text
		occ[sig]++
		sum := sha256.Sum256([]byte(sig + "|" + strconv.Itoa(occ[sig])))
		id := "hist-" + hex.EncodeToString(sum[:6])

		switch e.Role {
		case "user":
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			out = append(out, protocol.TimelineItem{
				ID:     id,
				Type:   protocol.TimelineUser,
				TS:     ts,
				Text:   e.Text,
				Origin: "terminal",
			})
		case "assistant":
			if strings.TrimSpace(e.Text) == "" {
				continue
			}
			isFinal := e.IsFinal == nil || *e.IsFinal
			out = append(out, protocol.TimelineItem{
				ID:          id,
				Type:        protocol.TimelineAssistant,
				TS:          ts,
				Markdown:    e.Text,
				IsFinal:     &isFinal,
				DiffSummary: e.DiffSummary,
			})
		case "question":
			if len(e.Questions) == 0 {
				continue
			}
			title := provider.ClipLine(e.Text, 80)
			if title == "" {
				title = "需要你确认选项"
			}
			q := protocol.PendingQuestion{
				AskID:     "ask-" + id,
				SessionID: sessionID,
				Title:     title,
				Questions: e.Questions,
				Status:    protocol.QuestionResolvedTerminal,
				CreatedAt: ts,
			}
			out = append(out, protocol.TimelineItem{
				ID:       id,
				Type:     protocol.TimelineQuestion,
				TS:       ts,
				Question: &q,
			})
		}
	}
	return out
}

func timelineItemComparableText(it protocol.TimelineItem) string {
	switch it.Type {
	case protocol.TimelineUser:
		return strings.TrimSpace(it.Text)
	case protocol.TimelineAssistant:
		return strings.TrimSpace(it.Markdown)
	default:
		return ""
	}
}

// trimOverlappingHistory removes trailing historical items that are already present
// at the start of existing live SQLite timeline items so prepending never duplicates turns.
func trimOverlappingHistory(hist, existing []protocol.TimelineItem) []protocol.TimelineItem {
	if len(hist) == 0 || len(existing) == 0 {
		return hist
	}
	firstLive := existing[0]
	wantText := timelineItemComparableText(firstLive)
	if wantText == "" {
		return hist
	}
	startIdx := len(hist) - (len(existing) + 16)
	if startIdx < 0 {
		startIdx = 0
	}
	for i := len(hist) - 1; i >= startIdx; i-- {
		if hist[i].Type == firstLive.Type && timelineItemComparableText(hist[i]) == wantText {
			return hist[:i]
		}
	}
	return hist
}

const injectedEchoTTL = 10 * time.Minute

func normalizePromptEcho(s string) (exact, compact string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	exact = strings.TrimSpace(s)
	if exact == "" {
		return "", ""
	}
	compact = strings.Join(strings.Fields(exact), " ")
	return exact, compact
}

// recordInjectedEcho registers a prompt sent via iOS/queue so that when the agent's
// transcript watcher reads the same user turn back, Hub suppresses the duplicate echo.
func (h *Hub) recordInjectedEcho(sessionID, text string) {
	exact, compact := normalizePromptEcho(text)
	if sessionID == "" || exact == "" {
		return
	}
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.recentInjected[sessionID]
	kept := list[:0]
	for _, e := range list {
		if now.Before(e.expiresAt) {
			kept = append(kept, e)
		}
	}
	kept = append(kept, injectedPromptEcho{
		exact:     exact,
		compact:   compact,
		expiresAt: now.Add(injectedEchoTTL),
	})
	h.recentInjected[sessionID] = kept
}

// consumeInjectedEcho checks if text matches an unexpired prompt recently injected from
// SiliGo and removes that single FIFO entry (1-to-1) so repeated or later terminal prompts still appear.
func (h *Hub) consumeInjectedEcho(sessionID, text string) bool {
	exact, compact := normalizePromptEcho(text)
	if sessionID == "" || exact == "" {
		return false
	}
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.recentInjected[sessionID]
	if len(list) == 0 {
		return false
	}
	kept := make([]injectedPromptEcho, 0, len(list))
	matched := false
	for _, e := range list {
		if !now.Before(e.expiresAt) {
			continue
		}
		if !matched && (e.exact == exact || (compact != "" && e.compact == compact)) {
			matched = true
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) == 0 {
		delete(h.recentInjected, sessionID)
	} else {
		h.recentInjected[sessionID] = kept
	}
	return matched
}

func (h *Hub) resetTurnDiff(sessionID string) {
	if sessionID == "" {
		return
	}
	h.mu.Lock()
	delete(h.turnDiffs, sessionID)
	h.mu.Unlock()
}

func (h *Hub) recordTurnDiff(sessionID string, files []protocol.DiffFile) {
	if sessionID == "" || len(files) == 0 {
		return
	}
	h.mu.Lock()
	acc := h.turnDiffs[sessionID]
	if acc == nil {
		acc = provider.NewTurnDiffAccumulator()
		h.turnDiffs[sessionID] = acc
	}
	acc.Add(files)
	h.mu.Unlock()
}

func (h *Hub) consumeTurnDiff(sessionID, cwd string) *protocol.DiffSummary {
	if sessionID == "" {
		return nil
	}
	h.mu.Lock()
	acc := h.turnDiffs[sessionID]
	delete(h.turnDiffs, sessionID)
	h.mu.Unlock()
	if acc == nil {
		return nil
	}
	return acc.Build(cwd)
}

func (h *Hub) getOrCreateBgTrackerLocked(sessionID string, seed []protocol.BackgroundTaskItem) *provider.BackgroundTaskTracker {
	tracker := h.bgTrackers[sessionID]
	if tracker == nil {
		tracker = provider.NewBackgroundTaskTracker()
		if len(seed) > 0 {
			tracker.Seed(seed, time.Now())
		}
		h.bgTrackers[sessionID] = tracker
	}
	return tracker
}

func (h *Hub) applyBackgroundEvents(sess *protocol.AgentSession, evs []provider.BackgroundTaskEvent, now time.Time) bool {
	if sess == nil || sess.ID == "" || len(evs) == 0 {
		return false
	}
	h.mu.Lock()
	tracker := h.getOrCreateBgTrackerLocked(sess.ID, sess.BackgroundTasks)
	changed := false
	for _, ev := range evs {
		if tracker.Apply(ev, now) {
			changed = true
		}
	}
	sess.BackgroundTasks = tracker.Items()
	h.mu.Unlock()
	return changed
}

func (h *Hub) reconcileBackgroundTasks(sess *protocol.AgentSession, snap usage.ScreenBackgroundSnapshot, now time.Time) bool {
	if sess == nil || sess.ID == "" || !snap.HasScreen {
		return false
	}
	h.mu.Lock()
	tracker := h.getOrCreateBgTrackerLocked(sess.ID, sess.BackgroundTasks)
	changed := tracker.ReconcileScreen(snap, now)
	sess.BackgroundTasks = tracker.Items()
	h.mu.Unlock()
	return changed
}

func (h *Hub) seedBackgroundTasks(ctx context.Context, sessionID string, items []protocol.BackgroundTaskItem, snap usage.ScreenBackgroundSnapshot) {
	if sessionID == "" || len(items) == 0 {
		return
	}
	now := time.Now()
	h.mu.Lock()
	tracker := h.getOrCreateBgTrackerLocked(sessionID, nil)
	changed := tracker.Seed(items, now)
	if snap.HasScreen && tracker.ReconcileScreen(snap, now) {
		changed = true
	}
	latestItems := tracker.Items()
	h.mu.Unlock()
	if !changed {
		return
	}
	h.queueMu.Lock()
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		h.queueMu.Unlock()
		return
	}
	if provider.BackgroundTaskItemsEqual(sess.BackgroundTasks, latestItems) {
		h.queueMu.Unlock()
		return
	}
	sess.BackgroundTasks = latestItems
	h.populateSessionCapabilities(&sess)
	uerr := h.store.UpsertSession(ctx, sess)
	h.queueMu.Unlock()
	if uerr == nil {
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sessionID, map[string]any{"session": sess})
	}
}

// HandleChatEntries translates incremental provider ChatEntries into structured TimelineItems,
// updates session state, emits live events, and triggers per-device offline push notifications.
func (h *Hub) HandleChatEntries(ctx context.Context, sessionID string, entries []provider.ChatEntry) {
	if sessionID == "" || len(entries) == 0 {
		return
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil || !sess.Attached {
		return
	}

	now := time.Now()
	ts := nowUTC()
	sawNewTurnActivity := false
	hasVisibleEntry := false
	bgChanged := false
	for _, e := range entries {
		if len(e.BackgroundEvents) > 0 {
			if h.applyBackgroundEvents(&sess, e.BackgroundEvents, now) {
				bgChanged = true
			}
		}
		itemTS := e.TS
		if itemTS == "" {
			itemTS = ts
		}
		switch e.Role {
		case "user":
			hasVisibleEntry = true
			sawNewTurnActivity = true
			h.resolvePendingQuestionsForTerminal(ctx, sessionID)
			h.resetIdleScreenStreak(sessionID)
			h.resetTurnDiff(sessionID)
			if h.consumeInjectedEcho(sessionID, e.Text) {
				sess.Status = protocol.StatusRunning
				sess.Preview = provider.ClipLine(e.Text, 80)
				continue
			}
			item := protocol.TimelineItem{
				ID:     h.nextID("tl"),
				Type:   protocol.TimelineUser,
				TS:     itemTS,
				Text:   e.Text,
				Origin: "terminal",
			}
			_ = h.store.AppendTimelineItem(ctx, sessionID, item)
			_, _ = h.emit(ctx, protocol.EventTimelineAppend, sessionID, map[string]any{"item": item})
			sess.Status = protocol.StatusRunning
			sess.Preview = provider.ClipLine(e.Text, 80)

		case "thinking", "tool", "tool_result":
			hasVisibleEntry = true
			sawNewTurnActivity = true
			h.resolvePendingQuestionsForTerminal(ctx, sessionID)
			h.resetIdleScreenStreak(sessionID)
			if e.Role == "tool" && len(e.ToolDiffs) > 0 {
				h.recordTurnDiff(sessionID, e.ToolDiffs)
			}
			itemID := h.nextID("tl")
			status := "ok"
			if e.IsError {
				status = "error"
			}
			_, _ = h.emit(ctx, protocol.EventToolStep, sessionID, map[string]any{
				"itemId":   itemID,
				"stepText": e.Text,
				"toolName": e.ToolLabel,
				"status":   status,
			})
			sess.Status = protocol.StatusRunning
			sess.Preview = provider.ClipLine(e.Text, 80)

		case "assistant":
			hasVisibleEntry = true
			h.resolvePendingQuestionsForTerminal(ctx, sessionID)
			isFinal := e.IsFinal == nil || *e.IsFinal
			diffSummary := e.DiffSummary
			if isFinal && diffSummary == nil {
				diffSummary = h.consumeTurnDiff(sessionID, sess.Cwd)
			}
			item := protocol.TimelineItem{
				ID:          h.nextID("tl"),
				Type:        protocol.TimelineAssistant,
				TS:          itemTS,
				Markdown:    e.Text,
				IsFinal:     &isFinal,
				DiffSummary: diffSummary,
			}
			_ = h.store.AppendTimelineItem(ctx, sessionID, item)
			ev, _ := h.emit(ctx, protocol.EventTimelineAppend, sessionID, map[string]any{"item": item})
			sess.Preview = provider.ClipLine(e.Text, 80)
			if isFinal {
				sess.Status = protocol.StatusIdle
				sess.UnreadCount++
				h.notifyAsync(ctx, sess, push.Notification{
					Category:  push.CategoryTurnDone,
					Title:     fmt.Sprintf("%s · %s", sessionAPNsDisplayName(sess), sess.MachineID),
					Body:      sess.Preview,
					Event:     protocol.EventTimelineAppend,
					SessionID: sess.ID,
					MachineID: sess.MachineID,
					Provider:  sess.Provider,
					Seq:       ev.Seq,
				})
			}

		case "question":
			hasVisibleEntry = true
			q := protocol.PendingQuestion{
				AskID:     h.nextID("ask"),
				SessionID: sessionID,
				Title:     provider.ClipLine(e.Text, 80),
				Questions: e.Questions,
				Status:    protocol.QuestionPending,
				CreatedAt: itemTS,
			}
			if q.Title == "" {
				q.Title = "需要你确认选项"
			}
			_ = h.store.UpsertQuestion(ctx, q)
			item := protocol.TimelineItem{
				ID:       h.nextID("tl"),
				Type:     protocol.TimelineQuestion,
				TS:       itemTS,
				Question: &q,
			}
			_ = h.store.AppendTimelineItem(ctx, sessionID, item)
			ev, _ := h.emit(ctx, protocol.EventQuestionRequested, sessionID, map[string]any{"question": q})
			sess.Status = protocol.StatusWaiting
			sess.UnreadCount++
			sess.Preview = q.Title
			h.notifyAsync(ctx, sess, push.Notification{
				Category:  push.CategoryQuestion,
				Title:     fmt.Sprintf("%s · %s · 等待选择", sessionAPNsDisplayName(sess), sess.MachineID),
				Body:      q.Title,
				Event:     protocol.EventQuestionRequested,
				SessionID: sess.ID,
				AskID:     q.AskID,
				MachineID: sess.MachineID,
				Provider:  sess.Provider,
				Seq:       ev.Seq,
			})
		}
	}

	if !hasVisibleEntry {
		if !bgChanged {
			return
		}
		h.queueMu.Lock()
		latest, lerr := h.store.GetSession(ctx, sessionID)
		if lerr != nil {
			h.queueMu.Unlock()
			return
		}
		latest.BackgroundTasks = sess.BackgroundTasks
		h.populateSessionCapabilities(&latest)
		uerr := h.store.UpsertSession(ctx, latest)
		h.queueMu.Unlock()
		if uerr == nil {
			_, _ = h.emit(ctx, protocol.EventSessionUpsert, sessionID, map[string]any{"session": latest})
		}
		return
	}

	if sawNewTurnActivity {
		h.clearAutoDrainGuard(sessionID)
	}

	h.queueMu.Lock()
	if latest, lerr := h.store.GetSession(ctx, sessionID); lerr == nil {
		sess.Queue = latest.Queue
		sess.QueuePaused = latest.QueuePaused
		if sess.Status == protocol.StatusIdle && !sawNewTurnActivity && latest.Status == protocol.StatusRunning {
			if drainedAt, ok := h.lastAutoDrainAt[sessionID]; ok && time.Since(drainedAt) < queueAutoDrainCooldown {
				sess.Status = protocol.StatusRunning
				sess.Preview = latest.Preview
			}
		}
	}
	sess.UpdatedAt = ts
	h.populateSessionCapabilities(&sess)
	_ = h.store.UpsertSession(ctx, sess)
	h.queueMu.Unlock()

	_, _ = h.emit(ctx, protocol.EventSessionUpsert, sessionID, map[string]any{"session": sess})
	if sess.Status == protocol.StatusIdle {
		drained, _, _ := h.drainNextQueuedIfIdle(ctx, sessionID, false)
		if !drained {
			h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
		}
		return
	}
	pendingAction := ""
	if sess.Status == protocol.StatusWaiting {
		pendingAction = "等待选择"
	}
	h.updateLiveActivityAsync(ctx, sess, sess.Preview, pendingAction)
}

// drainNextQueuedIfIdle pops and injects the head queued prompt using standard Enter (DeliveryAuto)
// when the session is attached, idle, and unpaused. Cooldown prevents duplicate drains when both
// Transcript isFinal and HookTurnDone fire for the same turn unless force is true (e.g. manual resume).
func (h *Hub) drainNextQueuedIfIdle(ctx context.Context, sessionID string, force bool) (bool, protocol.AgentSession, error) {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()

	if !force {
		if drainedAt, ok := h.lastAutoDrainAt[sessionID]; ok && time.Since(drainedAt) < queueAutoDrainCooldown {
			return false, protocol.AgentSession{}, nil
		}
	}

	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		return false, protocol.AgentSession{}, err
	}
	if !sess.Attached || sess.Status != protocol.StatusIdle || sess.QueuePaused || len(sess.Queue) == 0 {
		return false, sess, nil
	}

	target := sess.Queue[0]
	// Session is idle: use normal DeliveryAuto (standard Enter) instead of busy-only CutIn (e.g. agy Alt+M).
	if err := h.injectLivePrompt(ctx, sess, target.Text, protocol.DeliveryAuto); err != nil {
		log.Printf("queue autodrain inject failed: session=%s qid=%s err=%v", sess.ID, target.ID, err)
		return false, sess, err
	}
	h.recordInjectedEcho(sess.ID, target.Text)
	sess.Queue = append([]protocol.QueuedPrompt{}, sess.Queue[1:]...)

	ts := nowUTC()
	tl := protocol.TimelineItem{
		ID:     h.nextID("tl"),
		Type:   protocol.TimelineUser,
		TS:     ts,
		Text:   target.Text,
		Origin: "queue",
	}
	if err := h.store.AppendTimelineItem(ctx, sess.ID, tl); err != nil {
		return false, sess, err
	}
	sess.Status = protocol.StatusRunning
	sess.Preview = target.Text
	sess.UpdatedAt = ts
	h.populateSessionCapabilities(&sess)
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return false, sess, err
	}
	h.lastAutoDrainAt[sessionID] = time.Now()

	_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": tl})
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
	return true, sess, err
}

// sessionAPNsDisplayName prioritizes user-customized taskTitle / title / shortTitle for APNs alert titles.
func sessionAPNsDisplayName(sess protocol.AgentSession) string {
	if t := strings.TrimSpace(sess.TaskTitle); t != "" {
		return t
	}
	if t := strings.TrimSpace(sess.Title); t != "" {
		return t
	}
	if s := strings.TrimSpace(sess.ShortTitle); s != "" {
		return s
	}
	return string(sess.Provider)
}

func (h *Hub) handlePushError(ctx context.Context, kind string, err error) {
	if err == nil {
		return
	}
	for _, it := range push.ExtractInvalidTokenErrors(err) {
		cleared, cerr := h.store.ClearDeviceToken(ctx, it.DeviceID, string(it.Kind), it.Token)
		if cerr != nil {
			log.Printf("push: failed to clear stale %s token for device=%s: %v", it.Kind, it.DeviceID, cerr)
		} else if cleared {
			log.Printf("push: cleared stale %s token for device=%s (status=%d reason=%s)", it.Kind, it.DeviceID, it.Status, it.Reason)
		}
	}
	log.Printf("push %s failed: %v", kind, err)
}

// notifyAsync dispatches APNs/Relay/Bark to registered devices that do NOT currently have a foreground WS connection.
func (h *Hub) notifyAsync(ctx context.Context, sess protocol.AgentSession, n push.Notification) {
	if !sess.Attached || sess.Muted {
		return
	}
	h.mu.RLock()
	notifier := h.notifier
	onlineSet := make(map[string]struct{}, len(h.onlineClients))
	for _, p := range h.onlineClients {
		if p.deviceID != "" && !p.background {
			onlineSet[p.deviceID] = struct{}{}
		}
	}
	h.mu.RUnlock()
	if notifier == nil {
		return
	}
	devices, err := h.store.ListDevices(ctx)
	if err != nil || len(devices) == 0 {
		return
	}
	offline := make([]protocol.APNsDeviceRegistration, 0, len(devices))
	skippedFG := 0
	for _, dev := range devices {
		if strings.TrimSpace(dev.APNsToken) == "" && strings.TrimSpace(dev.BarkURL) == "" {
			continue
		}
		if _, isOnline := onlineSet[dev.DeviceID]; isOnline {
			skippedFG++
			continue
		}
		offline = append(offline, dev)
	}
	if len(offline) == 0 {
		if skippedFG > 0 {
			log.Printf("push alert skipped: session=%s category=%s skipped_fg=%d", n.SessionID, n.Category, skippedFG)
		}
		return
	}
	go func() {
		pCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := notifier.Notify(pCtx, offline, n); err != nil {
			h.handlePushError(pCtx, "alert", err)
			return
		}
		log.Printf("push alert delivered: session=%s category=%s targets=%d skipped_fg=%d", n.SessionID, n.Category, len(offline), skippedFG)
	}()
}

// updateLiveActivityAsync dispatches throttled ActivityKit push-to-update notifications to devices
// without an active foreground WS connection that have registered a LiveActivityToken for this session.
func (h *Hub) updateLiveActivityAsync(ctx context.Context, sess protocol.AgentSession, stepText string, pendingAction string) {
	if !sess.Attached {
		return
	}
	h.mu.RLock()
	notifier := h.notifier
	onlineSet := make(map[string]struct{}, len(h.onlineClients))
	for _, p := range h.onlineClients {
		if p.deviceID != "" && !p.background {
			onlineSet[p.deviceID] = struct{}{}
		}
	}
	h.mu.RUnlock()
	if notifier == nil {
		return
	}
	devices, err := h.store.ListDevices(ctx)
	if err != nil || len(devices) == 0 {
		return
	}
	targets := make([]protocol.APNsDeviceRegistration, 0, len(devices))
	for _, dev := range devices {
		if _, isOnline := onlineSet[dev.DeviceID]; isOnline {
			continue
		}
		if strings.TrimSpace(dev.LiveActivityToken) == "" {
			continue
		}
		if dev.SessionID != "" && dev.SessionID != sess.ID {
			continue
		}
		targets = append(targets, dev)
	}
	if len(targets) == 0 {
		return
	}

	now := time.Now()
	event := "update"
	cleanStep := provider.ClipLine(strings.TrimSpace(stepText), 80)
	if cleanStep == "" {
		cleanStep = provider.ClipLine(strings.TrimSpace(sess.Preview), 80)
	}
	if cleanStep == "" {
		if sess.Status == protocol.StatusIdle {
			cleanStep = "任务已完成"
		} else {
			cleanStep = "正在执行任务…"
		}
	}
	cleanPending := strings.TrimSpace(pendingAction)

	h.mu.Lock()
	tr := h.liveActivity[sess.ID]
	if sess.Status == protocol.StatusIdle {
		if tr.lastStatus == protocol.StatusIdle && !tr.lastSentAt.IsZero() {
			h.mu.Unlock()
			return
		}
		event = "end"
	} else {
		if tr.startedAt.IsZero() || tr.lastStatus == protocol.StatusIdle {
			tr.startedAt = now
		}
		if sess.Status == tr.lastStatus && cleanPending == tr.lastPending && !tr.lastSentAt.IsZero() {
			if now.Sub(tr.lastSentAt) < 3*time.Second {
				h.mu.Unlock()
				return
			}
			if cleanStep == tr.lastStep && now.Sub(tr.lastSentAt) < 10*time.Second {
				h.mu.Unlock()
				return
			}
		}
	}
	elapsedSec := 0
	if !tr.startedAt.IsZero() {
		elapsedSec = max(0, int(now.Sub(tr.startedAt).Seconds()))
	}
	tr.lastSentAt = now
	tr.lastStatus = sess.Status
	tr.lastStep = cleanStep
	tr.lastPending = cleanPending
	if event == "end" {
		tr.startedAt = time.Time{}
	}
	h.liveActivity[sess.ID] = tr
	h.mu.Unlock()

	var pendingPtr *string
	if cleanPending != "" {
		p := cleanPending
		pendingPtr = &p
	}
	u := push.LiveActivityUpdate{
		SessionID:     sess.ID,
		Status:        string(sess.Status),
		StepText:      cleanStep,
		CtxPct:        sess.CtxPct,
		ElapsedSec:    elapsedSec,
		PendingAction: pendingPtr,
		Event:         event,
	}
	go func() {
		pCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := notifier.UpdateLiveActivity(pCtx, targets, u); err != nil {
			h.handlePushError(pCtx, "liveactivity", err)
			return
		}
		log.Printf("push liveactivity delivered: session=%s status=%s event=%s targets=%d", u.SessionID, u.Status, u.Event, len(targets))
	}()
}

func (h *Hub) startLiveTerminalStream(sessionID string) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()
	if m == nil && cl == nil {
		return
	}

	sess, err := h.store.GetSession(context.Background(), sessionID)
	if err != nil || sess.PaneID == "" {
		return
	}

	if !h.isLocalMachine(sess.MachineID) {
		if cl != nil && cl.IsOnline(sess.MachineID) {
			cl.SubscribeTerminal(sess.MachineID, sess.PaneID)
		}
		return
	}
	if m == nil {
		return
	}

	streamCtx, cancel := context.WithCancel(context.Background())
	h.mu.Lock()
	if prev, ok := h.termLive[sessionID]; ok {
		prev()
	}
	h.termLive[sessionID] = cancel
	h.mu.Unlock()

	go func() {
		frames, err := m.StreamOutput(streamCtx, sess.PaneID)
		if err != nil {
			return
		}
		seenInitialSnap := false
		for f := range frames {
			cols, rows := f.Cols, f.Rows
			if cols <= 0 {
				cols = 80
			}
			if rows <= 0 {
				rows = 24
			}
			if f.Snapshot {
				if seenInitialSnap && h.isDuplicateRecentSnapshot(sessionID, cols, rows, 250*time.Millisecond) {
					continue
				}
				seenInitialSnap = true
			}
			h.BroadcastTerminalBytes(sessionID, f.Data, cols, rows, f.Snapshot)
		}
	}()
}

func (h *Hub) isDuplicateRecentSnapshot(sessionID string, cols, rows int, window time.Duration) bool {
	h.mu.RLock()
	prev := h.lastTermSnap[sessionID]
	h.mu.RUnlock()
	return prev.cols == cols && prev.rows == rows && !prev.at.IsZero() && time.Since(prev.at) < window
}

func (h *Hub) captureLiveTerminalSnapshot(ctx context.Context, sessionID string) (mux.TerminalFrame, bool) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil || sess.PaneID == "" {
		return mux.TerminalFrame{}, false
	}

	if h.isLocalMachine(sess.MachineID) {
		if snap, ok := m.(mux.TerminalSnapshotter); ok {
			frame, err := snap.CaptureTerminalSnapshot(ctx, sess.PaneID)
			if err == nil && len(frame.Data) > 0 {
				return frame, true
			}
		}
		return mux.TerminalFrame{}, false
	}

	if cl != nil && cl.IsOnline(sess.MachineID) {
		var res cluster.CaptureTerminalSnapshotResult
		if err := cl.CallRPC(ctx, sess.MachineID, "captureTerminalSnapshot", cluster.CaptureTerminalSnapshotParams{
			PaneID: sess.PaneID,
		}, &res); err == nil && res.DataBase64 != "" {
			if raw, decErr := base64.StdEncoding.DecodeString(res.DataBase64); decErr == nil && len(raw) > 0 {
				cols, rows := res.Cols, res.Rows
				if cols <= 0 {
					cols = 80
				}
				if rows <= 0 {
					rows = 24
				}
				return mux.TerminalFrame{
					PaneID:   sess.PaneID,
					Data:     raw,
					Cols:     cols,
					Rows:     rows,
					Snapshot: true,
					TS:       time.Now().UTC(),
				}, true
			}
		}
	}
	return mux.TerminalFrame{}, false
}

func (h *Hub) injectLiveRawInput(ctx context.Context, sess protocol.AgentSession, raw []byte) error {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()
	if m == nil && cl == nil {
		return nil
	}
	if sess.PaneID == "" {
		return nil
	}

	if h.isLocalMachine(sess.MachineID) {
		if m == nil {
			return nil
		}
		if rawSender, ok := m.(mux.RawInputSender); ok {
			return rawSender.SendRawInput(ctx, sess.PaneID, raw)
		}
		return fmt.Errorf("%w: local multiplexer does not support raw PTY input", ErrConflict)
	}

	if cl == nil || !cl.IsOnline(sess.MachineID) {
		return fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, sess.MachineID)
	}
	return cl.CallRPC(ctx, sess.MachineID, "sendRawInput", cluster.SendRawInputParams{
		PaneID:     sess.PaneID,
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	}, nil)
}

func (h *Hub) resizeLiveTerminal(ctx context.Context, sess protocol.AgentSession, cols, rows int) error {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()
	if m == nil && cl == nil {
		return nil
	}
	if sess.PaneID == "" {
		return nil
	}

	if h.isLocalMachine(sess.MachineID) {
		if m == nil {
			return nil
		}
		if resizer, ok := m.(mux.PaneResizer); ok {
			return resizer.ResizePane(ctx, sess.PaneID, cols, rows)
		}
		return nil
	}

	if cl == nil || !cl.IsOnline(sess.MachineID) {
		return fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, sess.MachineID)
	}
	return cl.CallRPC(ctx, sess.MachineID, "resizePane", cluster.ResizePaneParams{
		PaneID: sess.PaneID,
		Cols:   cols,
		Rows:   rows,
	}, nil)
}

func (h *Hub) restoreLiveTerminalSize(ctx context.Context, sess protocol.AgentSession) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()
	if sess.PaneID == "" {
		return
	}
	if h.isLocalMachine(sess.MachineID) {
		if restorer, ok := m.(mux.PaneResizeRestorer); ok {
			_ = restorer.RestorePaneSize(ctx, sess.PaneID)
		}
		return
	}
	if cl != nil && cl.IsOnline(sess.MachineID) {
		_ = cl.CallRPC(ctx, sess.MachineID, "restorePaneSize", cluster.RestorePaneSizeParams{
			PaneID: sess.PaneID,
		}, nil)
	}
}

func (h *Hub) stopLiveTerminalStream(sessionID string) {
	h.mu.Lock()
	cancel, hasLocal := h.termLive[sessionID]
	delete(h.termLive, sessionID)
	wasResized := h.termResized[sessionID]
	delete(h.termResized, sessionID)
	cl := h.cluster
	h.mu.Unlock()

	if hasLocal && cancel != nil {
		cancel()
	}
	sess, sessErr := h.store.GetSession(context.Background(), sessionID)
	if cl != nil && sessErr == nil && !h.isLocalMachine(sess.MachineID) && sess.PaneID != "" {
		cl.UnsubscribeTerminal(sess.MachineID, sess.PaneID)
	}
	if wasResized && sessErr == nil && sess.PaneID != "" {
		restoreCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer rCancel()
		h.restoreLiveTerminalSize(restoreCtx, sess)
	}
}

func providerLaunchCmd(p protocol.ProviderID) string {
	switch p {
	case protocol.ProviderAgy:
		return "agy"
	case protocol.ProviderClaude:
		return "claude"
	case protocol.ProviderCodex:
		return "codex"
	case protocol.ProviderPi:
		return "pi"
	default:
		return ""
	}
}

func (h *Hub) launchLiveAgentPane(ctx context.Context, machineID string, prov protocol.ProviderID, cwd, existingPaneID, launchCmd string) (*mux.PaneInfo, error) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()
	if m == nil && cl == nil {
		return nil, nil
	}

	cmd := strings.TrimSpace(launchCmd)
	if cmd == "" {
		cmd = providerLaunchCmd(prov)
	}
	if h.isLocalMachine(machineID) {
		if m == nil {
			return nil, nil
		}
		if existingPaneID != "" {
			if err := m.SendText(ctx, existingPaneID, cmd, 60*time.Millisecond); err != nil {
				return nil, err
			}
			return &mux.PaneInfo{ID: existingPaneID, Session: "work", Cwd: cwd}, nil
		}
		pane, err := m.CreatePane(ctx, mux.CreatePaneOpts{
			Session:    "siligod",
			WindowName: "",
			Cwd:        cwd,
			Command:    cmd,
		})
		if err != nil {
			return nil, err
		}
		return &pane, nil
	}

	if cl == nil || !cl.IsOnline(machineID) {
		return nil, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	if existingPaneID != "" {
		err := cl.CallRPC(ctx, machineID, "sendText", cluster.SendTextParams{
			PaneID:       existingPaneID,
			Text:         cmd,
			Enter:        true,
			EnterDelayMs: 60,
		}, nil)
		if err != nil {
			return nil, err
		}
		return &mux.PaneInfo{ID: existingPaneID, Session: "work", Cwd: cwd}, nil
	}
	var res cluster.CreatePaneResult
	if err := cl.CallRPC(ctx, machineID, "createPane", cluster.CreatePaneParams{
		Session:    "siligod",
		WindowName: "",
		Cwd:        cwd,
		Command:    cmd,
	}, &res); err != nil {
		return nil, err
	}
	return &res.Pane, nil
}

func (h *Hub) killLiveSessionPane(ctx context.Context, sess protocol.AgentSession) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	w := h.localWatcher
	h.mu.RUnlock()

	if sess.PaneID == "" {
		return
	}
	if h.isLocalMachine(sess.MachineID) {
		if m != nil {
			_ = m.KillPane(ctx, sess.PaneID)
		}
		if w != nil {
			w.Forget(sess.PaneID)
		}
		return
	}
	if cl != nil && cl.IsOnline(sess.MachineID) {
		_ = cl.CallRPC(ctx, sess.MachineID, "killPane", cluster.KillPaneParams{PaneID: sess.PaneID}, nil)
		cl.ForgetPane(sess.MachineID, sess.PaneID)
	}
}

func (h *Hub) injectLivePrompt(ctx context.Context, sess protocol.AgentSession, text string, delivery protocol.DeliveryMode) error {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	reg := h.registry
	h.mu.RUnlock()
	if m == nil && cl == nil {
		return nil
	}
	if sess.PaneID == "" {
		return nil
	}

	fi := provider.FormattedInput{Keys: text, Enter: true, EnterDelayMs: 150}
	if reg != nil {
		if prov := reg.Get(sess.Provider); prov != nil {
			fi = prov.FormatInput(text, delivery == protocol.DeliveryCutIn, nil)
		}
	}

	if delivery == protocol.DeliveryInterrupt {
		_ = h.injectLiveKeys(ctx, sess, []string{"Escape"}, "")
		select {
		case <-time.After(120 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	if h.isLocalMachine(sess.MachineID) {
		if m == nil {
			return nil
		}
		if rich, ok := m.(mux.RichTextSender); ok {
			return rich.SendTextWithOpts(ctx, sess.PaneID, fi.Keys, mux.SendTextOptions{
				Enter:          fi.Enter,
				EnterDelay:     time.Duration(fi.EnterDelayMs) * time.Millisecond,
				BracketedPaste: true,
				SubmitKeys:     fi.SubmitKeys,
			})
		}
		return m.SendText(ctx, sess.PaneID, fi.Keys, time.Duration(fi.EnterDelayMs)*time.Millisecond)
	}

	if cl == nil || !cl.IsOnline(sess.MachineID) {
		return fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, sess.MachineID)
	}
	return cl.CallRPC(ctx, sess.MachineID, "sendText", cluster.SendTextParams{
		PaneID:         sess.PaneID,
		Text:           fi.Keys,
		Enter:          fi.Enter,
		EnterDelayMs:   fi.EnterDelayMs,
		BracketedPaste: true,
		SubmitKeys:     fi.SubmitKeys,
	}, nil)
}

func (h *Hub) injectLiveKeys(ctx context.Context, sess protocol.AgentSession, keys []string, text string) error {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	reg := h.registry
	h.mu.RUnlock()
	if m == nil && cl == nil {
		return nil
	}
	if sess.PaneID == "" {
		return nil
	}

	var resolvedKeys []string
	var shortcuts []provider.Shortcut
	if reg != nil {
		if prov := reg.Get(sess.Provider); prov != nil {
			shortcuts = prov.Shortcuts()
		}
	}
	for _, raw := range keys {
		if mapped, _, err := provider.ResolveKeySpec(raw, shortcuts); err == nil {
			resolvedKeys = append(resolvedKeys, mapped...)
		} else {
			resolvedKeys = append(resolvedKeys, raw)
		}
	}

	if h.isLocalMachine(sess.MachineID) {
		if m == nil {
			return nil
		}
		if text != "" {
			if err := m.SendText(ctx, sess.PaneID, text, 60*time.Millisecond); err != nil {
				return err
			}
		}
		if len(resolvedKeys) > 0 {
			return m.SendKey(ctx, sess.PaneID, resolvedKeys...)
		}
		return nil
	}

	if cl == nil || !cl.IsOnline(sess.MachineID) {
		return fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, sess.MachineID)
	}
	if text != "" {
		if err := cl.CallRPC(ctx, sess.MachineID, "sendText", cluster.SendTextParams{
			PaneID:       sess.PaneID,
			Text:         text,
			Enter:        true,
			EnterDelayMs: 60,
		}, nil); err != nil {
			return err
		}
	}
	if len(resolvedKeys) > 0 {
		return cl.CallRPC(ctx, sess.MachineID, "sendKeys", cluster.SendKeysParams{
			PaneID: sess.PaneID,
			Keys:   resolvedKeys,
		}, nil)
	}
	return nil
}

func (h *Hub) inspectLiveModels(ctx context.Context, sess protocol.AgentSession) (protocol.ModelCatalogResponse, bool) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	reg := h.registry
	h.mu.RUnlock()
	if reg == nil || (m == nil && cl == nil) {
		return protocol.ModelCatalogResponse{}, false
	}

	var snap provider.ModelStateSnapshot
	if h.isLocalMachine(sess.MachineID) {
		prov := reg.Get(sess.Provider)
		if prov == nil {
			return protocol.ModelCatalogResponse{}, false
		}
		var screen string
		if capper, ok := m.(mux.Capturer); ok && sess.PaneID != "" {
			screen, _ = capper.CapturePane(ctx, sess.PaneID, 30, false)
		}
		s, err := prov.InspectModelState(ctx, sess.PaneID, screen, "", nil)
		if err != nil {
			return protocol.ModelCatalogResponse{}, false
		}
		snap = s
	} else if cl != nil && cl.IsOnline(sess.MachineID) {
		var screenRes cluster.CaptureScreenResult
		if sess.PaneID != "" {
			_ = cl.CallRPC(ctx, sess.MachineID, "captureScreen", cluster.CaptureScreenParams{PaneID: sess.PaneID, Lines: 30}, &screenRes)
		}
		if err := cl.CallRPC(ctx, sess.MachineID, "getModels", cluster.GetModelsParams{
			ProviderID: sess.Provider,
			PaneID:     sess.PaneID,
			ScreenTail: screenRes.Text,
		}, &snap); err != nil {
			return protocol.ModelCatalogResponse{}, false
		}
	} else {
		return protocol.ModelCatalogResponse{}, false
	}

	if len(snap.Models) == 0 {
		return protocol.ModelCatalogResponse{}, false
	}
	models := make([]protocol.ModelOption, 0, len(snap.Models))
	for _, f := range snap.Models {
		effs := f.Efforts
		if effs == nil {
			effs = []string{}
		}
		models = append(models, protocol.ModelOption{
			ID:            f.ID,
			Label:         f.Label,
			ShortLabel:    f.ShortLabel,
			Description:   f.Description,
			Efforts:       effs,
			DefaultEffort: f.DefaultEffort,
		})
	}
	curID := snap.CurrentModelID
	if curID == "" {
		curID = sess.ModelID
	}
	curLbl := snap.CurrentModelLabel
	if curLbl == "" {
		curLbl = sess.ModelLabel
	}
	curEff := snap.CurrentEffort
	if curEff == "" {
		curEff = sess.Effort
	}
	quotas := make([]protocol.QuotaWindow, len(sess.Quotas))
	copy(quotas, sess.Quotas)
	return protocol.ModelCatalogResponse{
		SessionID:            sess.ID,
		Provider:             sess.Provider,
		CurrentModelID:       curID,
		CurrentModelLabel:    curLbl,
		CurrentEffort:        curEff,
		CtxPct:               sess.CtxPct,
		QuotaText:            sess.QuotaText,
		QuotaPct:             sess.QuotaPct,
		Quotas:               quotas,
		SupportsModelSwitch:  snap.SupportsModelSwitch,
		SupportsEffortSwitch: snap.SupportsEffortSwitch,
		Models:               models,
	}, true
}

func quotaWindowsFromUsage(u *usage.Snapshot) []protocol.QuotaWindow {
	raw := usage.FormatQuotaWindows(u)
	if len(raw) == 0 {
		return nil
	}
	out := make([]protocol.QuotaWindow, len(raw))
	for i, q := range raw {
		out[i] = protocol.QuotaWindow{
			Window:       q.Window,
			RemainingPct: q.RemainingPct,
			ResetIn:      q.ResetIn,
		}
	}
	return out
}

func (h *Hub) injectLiveModelSwitch(ctx context.Context, sess protocol.AgentSession, modelID, effort string) {
	prov := h.getProvider(sess.Provider)
	if prov == nil {
		return
	}
	if modelID != "" {
		if cmd := prov.BuildSwitchModelCommand(provider.ModelFamilyOption{ID: modelID}, effort); cmd != "" {
			_ = h.injectLiveKeys(ctx, sess, nil, cmd)
		}
	}
	if effort != "" {
		if cmd := prov.BuildSwitchEffortCommand(effort); cmd != "" {
			_ = h.injectLiveKeys(ctx, sess, nil, cmd)
		}
	}
}

func (h *Hub) discoverLiveCommands(ctx context.Context, sess protocol.AgentSession) (protocol.CommandsResponse, bool) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	reg := h.registry
	meta := h.liveMeta[sess.ID]
	h.mu.RUnlock()
	if reg == nil || (m == nil && cl == nil) {
		return protocol.CommandsResponse{}, false
	}

	if h.isLocalMachine(sess.MachineID) {
		prov := reg.Get(sess.Provider)
		if prov == nil {
			return protocol.CommandsResponse{}, false
		}
		cmds := append(prov.BuiltinCommands(), prov.DiscoverCommands(sess.Cwd, meta.transcriptPath, nil)...)
		var keys []string
		for _, sc := range prov.Shortcuts() {
			if sc.Label != "" {
				keys = append(keys, sc.Label)
			}
		}
		capInfo := prov.SendNowCapability(nil)
		label := capInfo.Label
		if label == "" {
			label = "立即发送"
		}
		return protocol.CommandsResponse{
			SessionID:       sess.ID,
			Provider:        sess.Provider,
			Commands:        cmds,
			Keys:            keys,
			SupportsSendNow: capInfo.SupportsTrigger,
			SendNowLabel:    label,
		}, true
	}

	if cl != nil && cl.IsOnline(sess.MachineID) {
		var res cluster.GetCommandsResult
		if err := cl.CallRPC(ctx, sess.MachineID, "getCommands", cluster.GetCommandsParams{
			ProviderID: sess.Provider,
			Cwd:        sess.Cwd,
		}, &res); err == nil {
			label := res.SendNowLabel
			if label == "" {
				label = "立即发送"
			}
			return protocol.CommandsResponse{
				SessionID:       sess.ID,
				Provider:        sess.Provider,
				Commands:        res.Commands,
				Keys:            res.Keys,
				SupportsSendNow: res.SupportsSendNow,
				SendNowLabel:    label,
			}, true
		}
	}
	return protocol.CommandsResponse{}, false
}

func (h *Hub) ingestNormalizedHook(ctx context.Context, raw map[string]any) (bool, error) {
	h.mu.RLock()
	reg := h.registry
	w := h.localWatcher
	h.mu.RUnlock()
	if reg == nil {
		return false, nil
	}

	provStr, _ := raw["provider"].(string)
	if provStr == "" {
		return false, nil
	}
	prov := reg.Get(protocol.ProviderID(strings.ToLower(strings.TrimSpace(provStr))))
	if prov == nil {
		return false, nil
	}
	norm := prov.NormalizeHook(raw)
	if norm == nil {
		return true, nil
	}

	machineID, _ := raw["machineId"].(string)
	if machineID == "" {
		machineID = h.machineID
	}
	sessID, _ := raw["sessionId"].(string)
	if sessID == "" && norm.PaneID != "" {
		sessID = h.findSessionByMachinePane(ctx, machineID, norm.PaneID)
	}
	if sessID == "" {
		return true, nil
	}
	sess, err := h.store.GetSession(ctx, sessID)
	if err != nil || !sess.Attached {
		return true, nil
	}

	ts := nowUTC()
	switch norm.Type {
	case provider.HookPermission:
		ap := protocol.PendingApproval{
			PermID:    h.nextID("perm"),
			SessionID: sess.ID,
			Command:   norm.Summary,
			Summary:   norm.Summary,
			Status:    protocol.ApprovalPending,
			CreatedAt: ts,
		}
		_ = h.store.UpsertApproval(ctx, ap)
		item := protocol.TimelineItem{ID: h.nextID("tl"), Type: protocol.TimelineApproval, TS: ts, Approval: &ap}
		_ = h.store.AppendTimelineItem(ctx, sess.ID, item)
		ev, _ := h.emit(ctx, protocol.EventApprovalRequested, sess.ID, map[string]any{"approval": ap})
		sess.Status = protocol.StatusWaiting
		sess.UnreadCount++
		sess.Preview = ap.Summary
		sess.UpdatedAt = ts
		_ = h.store.UpsertSession(ctx, sess)
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		h.notifyAsync(ctx, sess, push.Notification{
			Category:  push.CategoryApproval,
			Title:     fmt.Sprintf("%s · %s · 需要授权", sessionAPNsDisplayName(sess), sess.MachineID),
			Body:      ap.Summary,
			Event:     protocol.EventApprovalRequested,
			SessionID: sess.ID,
			PermID:    ap.PermID,
			MachineID: sess.MachineID,
			Provider:  sess.Provider,
			Seq:       ev.Seq,
		})
		h.updateLiveActivityAsync(ctx, sess, ap.Summary, "需要授权")

	case provider.HookQuestion:
		q := protocol.PendingQuestion{
			AskID:     h.nextID("ask"),
			SessionID: sess.ID,
			Title:     norm.Summary,
			Questions: norm.Questions,
			Status:    protocol.QuestionPending,
			CreatedAt: ts,
		}
		if q.Title == "" {
			q.Title = "需要你确认选项"
		}
		_ = h.store.UpsertQuestion(ctx, q)
		item := protocol.TimelineItem{ID: h.nextID("tl"), Type: protocol.TimelineQuestion, TS: ts, Question: &q}
		_ = h.store.AppendTimelineItem(ctx, sess.ID, item)
		ev, _ := h.emit(ctx, protocol.EventQuestionRequested, sess.ID, map[string]any{"question": q})
		sess.Status = protocol.StatusWaiting
		sess.UnreadCount++
		sess.Preview = q.Title
		sess.UpdatedAt = ts
		_ = h.store.UpsertSession(ctx, sess)
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		h.notifyAsync(ctx, sess, push.Notification{
			Category:  push.CategoryQuestion,
			Title:     fmt.Sprintf("%s · %s · 等待选择", sessionAPNsDisplayName(sess), sess.MachineID),
			Body:      q.Title,
			Event:     protocol.EventQuestionRequested,
			SessionID: sess.ID,
			AskID:     q.AskID,
			MachineID: sess.MachineID,
			Provider:  sess.Provider,
			Seq:       ev.Seq,
		})
		h.updateLiveActivityAsync(ctx, sess, q.Title, "等待选择")

	case provider.HookError:
		sess.Status = protocol.StatusIdle
		sess.Preview = norm.Summary
		sess.UpdatedAt = ts
		_ = h.store.UpsertSession(ctx, sess)
		ev, _ := h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		h.notifyAsync(ctx, sess, push.Notification{
			Category:  push.CategoryError,
			Title:     fmt.Sprintf("%s · %s · 执行出错", sessionAPNsDisplayName(sess), sess.MachineID),
			Body:      norm.Summary,
			Event:     protocol.EventSessionUpsert,
			SessionID: sess.ID,
			MachineID: sess.MachineID,
			Provider:  sess.Provider,
			Seq:       ev.Seq,
		})
		h.updateLiveActivityAsync(ctx, sess, norm.Summary, "")

	case provider.HookTurnDone:
		h.resolvePendingQuestionsForTerminal(ctx, sess.ID)
		alreadyDrained := false
		h.queueMu.Lock()
		if latest, lerr := h.store.GetSession(ctx, sess.ID); lerr == nil {
			sess.Queue = latest.Queue
			sess.QueuePaused = latest.QueuePaused
			if latest.Status == protocol.StatusRunning {
				if drainedAt, ok := h.lastAutoDrainAt[sess.ID]; ok && time.Since(drainedAt) < queueAutoDrainCooldown {
					alreadyDrained = true
					sess.Status = protocol.StatusRunning
					sess.Preview = latest.Preview
				}
			}
		}
		if !alreadyDrained {
			sess.Status = protocol.StatusIdle
		}
		sess.UpdatedAt = ts
		h.populateSessionCapabilities(&sess)
		_ = h.store.UpsertSession(ctx, sess)
		h.queueMu.Unlock()

		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		if w != nil {
			w.Kick(ctx)
		}
		if !alreadyDrained {
			drained, _, _ := h.drainNextQueuedIfIdle(ctx, sess.ID, false)
			if !drained {
				h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
			}
		}

	case provider.HookUserPrompt, provider.HookToolUse:
		h.resolvePendingQuestionsForTerminal(ctx, sess.ID)
		h.clearAutoDrainGuard(sess.ID)
		h.resetIdleScreenStreak(sess.ID)
		sess.Status = protocol.StatusRunning
		if norm.Summary != "" {
			sess.Preview = norm.Summary
		}
		sess.UpdatedAt = ts
		_ = h.store.UpsertSession(ctx, sess)
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
		if w != nil {
			w.Kick(ctx)
		}
	}
	return true, nil
}

// Raw tmux management Hub methods (§5.6) supporting both local Hub and connected Remote Nodes.

func (h *Hub) ListTmuxPanes(ctx context.Context, machineID string) (protocol.TmuxPanesResponse, error) {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	var rawPanes []mux.PaneInfo
	var snap *proc.Snapshot
	if h.isLocalMachine(machineID) {
		machineID = h.machineID
		if m != nil {
			var err error
			rawPanes, err = m.ListPanes(ctx)
			if err != nil {
				return protocol.TmuxPanesResponse{}, err
			}
			if len(rawPanes) > 0 {
				snap, _ = proc.SnapshotProcesses(ctx)
			}
		}
	} else {
		if cl == nil || !cl.IsOnline(machineID) {
			return protocol.TmuxPanesResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
		}
		if err := cl.CallRPC(ctx, machineID, "listPanes", nil, &rawPanes); err != nil {
			return protocol.TmuxPanesResponse{}, err
		}
	}

	sessions, _ := h.store.ListSessions(ctx)
	trackedByPane := make(map[string]string)
	for _, s := range sessions {
		if s.MachineID == machineID && s.PaneID != "" {
			trackedByPane[s.PaneID] = s.ID
		}
	}

	views := make([]protocol.TmuxPaneView, 0, len(rawPanes))
	for _, p := range rawPanes {
		var tree []proc.ProcNode
		if snap != nil && p.Pid > 0 {
			tree = snap.Subtree(p.Pid, 80)
		}
		views = append(views, paneInfoToView(machineID, p, trackedByPane[p.ID], tree))
	}
	return protocol.TmuxPanesResponse{MachineID: machineID, Panes: views}, nil
}

// ListMachineDirs lists one level of child directories on a local or remote machine.
func (h *Hub) ListMachineDirs(ctx context.Context, machineID, rawPath string, showHidden bool) (protocol.MachineDirsResponse, error) {
	h.mu.RLock()
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		resp := filepreview.ListDirs(rawPath, showHidden)
		resp.MachineID = h.machineID
		return resp, nil
	}
	if cl == nil || !cl.IsOnline(machineID) {
		return protocol.MachineDirsResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	var resp protocol.MachineDirsResponse
	if err := cl.CallRPC(ctx, machineID, "listDirs", cluster.ListDirsParams{
		Path:       rawPath,
		ShowHidden: showHidden,
	}, &resp); err != nil {
		return protocol.MachineDirsResponse{}, err
	}
	resp.MachineID = machineID
	if resp.Entries == nil {
		resp.Entries = []protocol.MachineDirEntry{}
	}
	return resp, nil
}

// CreateMachineDir creates a directory (mkdir -p) on a local or remote machine.
func (h *Hub) CreateMachineDir(ctx context.Context, machineID string, req protocol.CreateDirRequest) (protocol.CreateDirResponse, error) {
	if strings.TrimSpace(req.Path) == "" {
		return protocol.CreateDirResponse{}, fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	h.mu.RLock()
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		resp, err := filepreview.CreateDir(req.Path)
		if err != nil {
			if errors.Is(err, filepreview.ErrEmptyDirPath) {
				return protocol.CreateDirResponse{}, fmt.Errorf("%w: %v", ErrBadRequest, err)
			}
			return protocol.CreateDirResponse{}, err
		}
		return resp, nil
	}
	if cl == nil || !cl.IsOnline(machineID) {
		return protocol.CreateDirResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	var resp protocol.CreateDirResponse
	if err := cl.CallRPC(ctx, machineID, "createDir", cluster.CreateDirParams{
		Path: req.Path,
	}, &resp); err != nil {
		return protocol.CreateDirResponse{}, err
	}
	return resp, nil
}

func (h *Hub) CreateTmuxSession(ctx context.Context, machineID string, req protocol.CreateTmuxSessionRequest) (protocol.TmuxPaneActionResponse, error) {
	if strings.TrimSpace(req.Name) == "" {
		return protocol.TmuxPaneActionResponse{}, fmt.Errorf("%w: session name is required", ErrBadRequest)
	}
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		machineID = h.machineID
		if admin, ok := m.(mux.TmuxAdmin); ok {
			p, screen, err := admin.CreateSession(ctx, req.Name, req.WindowName, req.Cwd, req.Command, req.WaitMs)
			if err != nil {
				return protocol.TmuxPaneActionResponse{}, err
			}
			return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, p, "", nil), ScreenTail: screen}, nil
		}
		if m != nil {
			p, err := m.CreatePane(ctx, mux.CreatePaneOpts{Session: req.Name, WindowName: req.WindowName, Cwd: req.Cwd, Command: req.Command})
			if err != nil {
				return protocol.TmuxPaneActionResponse{}, err
			}
			return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, p, "", nil)}, nil
		}
		// Demo fallback.
		pid := fmt.Sprintf("%%%d", h.nextEntitySeq.Add(1)+50)
		return protocol.TmuxPaneActionResponse{
			Pane: paneInfoToView(machineID, mux.PaneInfo{ID: pid, Session: req.Name, WindowName: req.WindowName, Cwd: req.Cwd, ForegroundCmd: "zsh"}, "", nil),
		}, nil
	}

	if cl == nil || !cl.IsOnline(machineID) {
		return protocol.TmuxPaneActionResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	var res cluster.TmuxPaneActionResult
	if err := cl.CallRPC(ctx, machineID, "createTmuxSession", cluster.CreateTmuxSessionParams{
		Name:       req.Name,
		WindowName: req.WindowName,
		Cwd:        req.Cwd,
		Command:    req.Command,
		WaitMs:     req.WaitMs,
	}, &res); err != nil {
		return protocol.TmuxPaneActionResponse{}, err
	}
	return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, res.Pane, "", nil), ScreenTail: res.ScreenTail}, nil
}

func (h *Hub) CreateTmuxWindow(ctx context.Context, machineID string, req protocol.CreateTmuxWindowRequest) (protocol.TmuxPaneActionResponse, error) {
	if strings.TrimSpace(req.Session) == "" {
		return protocol.TmuxPaneActionResponse{}, fmt.Errorf("%w: session is required", ErrBadRequest)
	}
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		machineID = h.machineID
		if admin, ok := m.(mux.TmuxAdmin); ok {
			p, screen, err := admin.CreateWindow(ctx, req.Session, req.WindowName, req.Cwd, req.Command, req.WaitMs)
			if err != nil {
				return protocol.TmuxPaneActionResponse{}, err
			}
			return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, p, "", nil), ScreenTail: screen}, nil
		}
		if m != nil {
			p, err := m.CreatePane(ctx, mux.CreatePaneOpts{Session: req.Session, WindowName: req.WindowName, Cwd: req.Cwd, Command: req.Command})
			if err != nil {
				return protocol.TmuxPaneActionResponse{}, err
			}
			return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, p, "", nil)}, nil
		}
		pid := fmt.Sprintf("%%%d", h.nextEntitySeq.Add(1)+60)
		return protocol.TmuxPaneActionResponse{
			Pane: paneInfoToView(machineID, mux.PaneInfo{ID: pid, Session: req.Session, WindowName: req.WindowName, Cwd: req.Cwd, ForegroundCmd: "zsh"}, "", nil),
		}, nil
	}

	if cl == nil || !cl.IsOnline(machineID) {
		return protocol.TmuxPaneActionResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	var res cluster.TmuxPaneActionResult
	if err := cl.CallRPC(ctx, machineID, "createTmuxWindow", cluster.CreateTmuxWindowParams{
		Session:    req.Session,
		WindowName: req.WindowName,
		Cwd:        req.Cwd,
		Command:    req.Command,
		WaitMs:     req.WaitMs,
	}, &res); err != nil {
		return protocol.TmuxPaneActionResponse{}, err
	}
	return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, res.Pane, "", nil), ScreenTail: res.ScreenTail}, nil
}

func (h *Hub) RunTmuxCommand(ctx context.Context, machineID, paneID string, req protocol.RunTmuxCommandRequest) (protocol.TmuxPaneActionResponse, error) {
	if strings.TrimSpace(req.Command) == "" {
		return protocol.TmuxPaneActionResponse{}, fmt.Errorf("%w: command is required", ErrBadRequest)
	}
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		machineID = h.machineID
		if admin, ok := m.(mux.TmuxAdmin); ok {
			p, screen, err := admin.RunCommandInPane(ctx, paneID, req.Command, req.WaitMs, req.CaptureLines)
			if err != nil {
				return protocol.TmuxPaneActionResponse{}, err
			}
			return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, p, "", nil), ScreenTail: screen}, nil
		}
		if m != nil {
			if err := m.SendText(ctx, paneID, req.Command, 60*time.Millisecond); err != nil {
				return protocol.TmuxPaneActionResponse{}, err
			}
		}
		return protocol.TmuxPaneActionResponse{
			Pane:       paneInfoToView(machineID, mux.PaneInfo{ID: paneID}, "", nil),
			ScreenTail: "$ " + req.Command,
		}, nil
	}

	if cl == nil || !cl.IsOnline(machineID) {
		return protocol.TmuxPaneActionResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	var res cluster.TmuxPaneActionResult
	if err := cl.CallRPC(ctx, machineID, "runTmuxCommand", cluster.RunTmuxCommandParams{
		PaneID:       paneID,
		Command:      req.Command,
		WaitMs:       req.WaitMs,
		CaptureLines: req.CaptureLines,
	}, &res); err != nil {
		return protocol.TmuxPaneActionResponse{}, err
	}
	return protocol.TmuxPaneActionResponse{Pane: paneInfoToView(machineID, res.Pane, "", nil), ScreenTail: res.ScreenTail}, nil
}

func (h *Hub) SendTmuxKeys(ctx context.Context, machineID, paneID string, req protocol.SendKeysRequest) error {
	if len(req.Keys) == 0 && req.Text == "" {
		return fmt.Errorf("%w: keys or text is required", ErrBadRequest)
	}
	return h.injectLiveKeys(ctx, protocol.AgentSession{MachineID: machineID, PaneID: paneID}, req.Keys, req.Text)
}

func (h *Hub) CaptureTmuxScreen(ctx context.Context, machineID, paneID string, lines int, ansi bool) (protocol.TmuxScreenResponse, error) {
	if lines <= 0 {
		lines = 45
	}
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		machineID = h.machineID
		if capper, ok := m.(mux.Capturer); ok {
			txt, err := capper.CapturePane(ctx, paneID, lines, ansi)
			if err != nil {
				return protocol.TmuxScreenResponse{}, err
			}
			return protocol.TmuxScreenResponse{MachineID: machineID, PaneID: paneID, Text: txt, ANSI: ansi}, nil
		}
		return protocol.TmuxScreenResponse{MachineID: machineID, PaneID: paneID, Text: "", ANSI: ansi}, nil
	}

	if cl == nil || !cl.IsOnline(machineID) {
		return protocol.TmuxScreenResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	var res cluster.CaptureScreenResult
	if err := cl.CallRPC(ctx, machineID, "captureScreen", cluster.CaptureScreenParams{
		PaneID:   paneID,
		Lines:    lines,
		KeepANSI: ansi,
	}, &res); err != nil {
		return protocol.TmuxScreenResponse{}, err
	}
	return protocol.TmuxScreenResponse{MachineID: machineID, PaneID: paneID, Text: res.Text, ANSI: ansi}, nil
}

func (h *Hub) KillTmuxPane(ctx context.Context, machineID, paneID string) error {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		if m != nil {
			return m.KillPane(ctx, paneID)
		}
		return nil
	}
	if cl == nil || !cl.IsOnline(machineID) {
		return fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	return cl.CallRPC(ctx, machineID, "killPane", cluster.KillPaneParams{PaneID: paneID}, nil)
}

func (h *Hub) KillTmuxSession(ctx context.Context, machineID, sessionName string) error {
	h.mu.RLock()
	m := h.liveMux
	cl := h.cluster
	h.mu.RUnlock()

	if h.isLocalMachine(machineID) {
		if admin, ok := m.(mux.TmuxAdmin); ok {
			return admin.KillSession(ctx, sessionName)
		}
		return nil
	}
	if cl == nil || !cl.IsOnline(machineID) {
		return fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, machineID)
	}
	return cl.CallRPC(ctx, machineID, "killTmuxSession", cluster.KillTmuxSessionParams{Name: sessionName}, nil)
}

func paneInfoToView(machineID string, p mux.PaneInfo, trackedSessionID string, tree []proc.ProcNode) protocol.TmuxPaneView {
	return protocol.TmuxPaneView{
		ID:               machineID + ":" + p.ID,
		MachineID:        machineID,
		PaneID:           p.ID,
		Session:          p.Session,
		Window:           p.Window,
		WindowName:       p.WindowName,
		Index:            p.Index,
		Fg:               p.ForegroundCmd,
		Pid:              p.Pid,
		Tty:              p.Tty,
		Cwd:              p.Cwd,
		PaneCoord:        fmt.Sprintf("%s:%d.%d (%s)", p.Session, p.Window, p.Index, p.ID),
		TrackedSessionID: trackedSessionID,
		CanLaunch:        trackedSessionID == "" && isIdleShellPane(p, tree),
	}
}

func sanitizeWinName(title, fallback string) string {
	clean := strings.TrimSpace(title)
	clean = strings.NewReplacer(":", "-", ".", "-", "\n", " ", "\r", " ", "\t", " ").Replace(clean)
	if clean == "" {
		return fallback
	}
	runes := []rune(clean)
	if len(runes) > 32 {
		return string(runes[:32])
	}
	return clean
}

func (h *Hub) findSessionByMachinePane(ctx context.Context, machineID, paneID string) string {
	sessions, err := h.store.ListSessions(ctx)
	if err != nil {
		return ""
	}
	for _, s := range sessions {
		if s.MachineID == machineID && s.PaneID == paneID {
			return s.ID
		}
	}
	return ""
}
