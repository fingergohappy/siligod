package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/usage"
)

const (
	MaxFinishedBackgroundTasks     = 8
	defaultBgGraceWindow           = 15 * time.Second
	defaultBgZombieStreakThreshold = 2
	maxPendingByAlias              = 64
	maxPendingByKind               = 16
	maxRetainedFinishedInMap       = 32
)

// BackgroundTaskAction classifies a transcript-derived background task lifecycle event.
type BackgroundTaskAction string

const (
	BgActionPendingCall       BackgroundTaskAction = "pending_call"
	BgActionStart             BackgroundTaskAction = "start"
	BgActionToolResult        BackgroundTaskAction = "tool_result"
	BgActionFinish            BackgroundTaskAction = "finish"
	BgActionKillAllSubagents  BackgroundTaskAction = "kill_all_subagents"
	BgActionSnapshotSubagents BackgroundTaskAction = "snapshot_subagents"
	BgActionResumeSubagent    BackgroundTaskAction = "resume_subagent"
)

// BackgroundTaskEvent is emitted by transcript parsers to drive BackgroundTaskTracker.
type BackgroundTaskEvent struct {
	Action    BackgroundTaskAction          `json:"action"`
	ID        string                        `json:"id,omitempty"`
	AliasID   string                        `json:"aliasId,omitempty"`
	Kind      protocol.BackgroundTaskKind   `json:"kind,omitempty"`
	Title     string                        `json:"title,omitempty"`
	Subtitle  string                        `json:"subtitle,omitempty"`
	Status    protocol.BackgroundTaskStatus `json:"status,omitempty"`
	TS        string                        `json:"ts,omitempty"`
	LogPath   string                        `json:"logPath,omitempty"`
	Detail    string                        `json:"detail,omitempty"`
	Immediate bool                          `json:"immediate,omitempty"`
	OnlyKnown bool                          `json:"onlyKnown,omitempty"`
	Snapshot  []protocol.BackgroundTaskItem `json:"snapshot,omitempty"`
}

// BackgroundHistoryProvider is an optional interface implemented by providers that can
// hydrate initial background shells & subagents from a session's transcript tail.
type BackgroundHistoryProvider interface {
	FetchBackgroundTasks(ctx context.Context, ref TranscriptRef, env EnvMap) ([]protocol.BackgroundTaskItem, error)
}

type pendingToolCall struct {
	aliasID  string
	kind     protocol.BackgroundTaskKind
	title    string
	subtitle string
	ts       string
	seenAt   time.Time
}

type bgItemState struct {
	item             protocol.BackgroundTaskItem
	orderSeq         uint64
	firstSeenAt      time.Time
	zeroScreenStreak int
	fromTUI          bool
}

// BackgroundTaskTracker maintains per-session background shells and subagents by combining
// transcript lifecycle events with TUI statusline reconciliation (anti-zombie & backfill).
type BackgroundTaskTracker struct {
	items          map[string]*bgItemState
	aliases        map[string]string
	pendingByKind  map[protocol.BackgroundTaskKind][]pendingToolCall
	pendingByAlias map[string]pendingToolCall
	aliasOrder     []string
	seq            uint64

	GraceWindow           time.Duration
	ZombieStreakThreshold int
}

// NewBackgroundTaskTracker creates an empty tracker with production defaults.
func NewBackgroundTaskTracker() *BackgroundTaskTracker {
	return &BackgroundTaskTracker{
		items:                 make(map[string]*bgItemState),
		aliases:               make(map[string]string),
		pendingByKind:         make(map[protocol.BackgroundTaskKind][]pendingToolCall),
		pendingByAlias:        make(map[string]pendingToolCall),
		GraceWindow:           defaultBgGraceWindow,
		ZombieStreakThreshold: defaultBgZombieStreakThreshold,
	}
}

func (t *BackgroundTaskTracker) graceWindow() time.Duration {
	if t.GraceWindow > 0 {
		return t.GraceWindow
	}
	return defaultBgGraceWindow
}

func (t *BackgroundTaskTracker) zombieThreshold() int {
	if t.ZombieStreakThreshold > 0 {
		return t.ZombieStreakThreshold
	}
	return defaultBgZombieStreakThreshold
}

func (t *BackgroundTaskTracker) nextSeq() uint64 {
	t.seq++
	return t.seq
}

func normalizeBGKind(k protocol.BackgroundTaskKind) protocol.BackgroundTaskKind {
	if k == protocol.BackgroundTaskSubagent {
		return protocol.BackgroundTaskSubagent
	}
	return protocol.BackgroundTaskShell
}

func defaultBGTitle(k protocol.BackgroundTaskKind) string {
	if k == protocol.BackgroundTaskSubagent {
		return "子代理"
	}
	return "后台 Shell"
}

func normalizeBGTS(ts string, now time.Time) string {
	if s := strings.TrimSpace(ts); s != "" {
		return s
	}
	if now.IsZero() {
		now = time.Now()
	}
	return now.UTC().Format(time.RFC3339)
}

func parseBGTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func (s *bgItemState) startedOrFirstSeen(fallback time.Time) time.Time {
	if ts := parseBGTime(s.item.StartedAt); !ts.IsZero() {
		return ts
	}
	if !s.firstSeenAt.IsZero() {
		return s.firstSeenAt
	}
	return fallback
}

func isTUIPlaceholderID(id string) bool {
	return strings.HasPrefix(id, "tui-shell-") || strings.HasPrefix(id, "tui-subagent-")
}

// Seed merges persisted or history-hydrated items without clobbering already-tracked live IDs.
// Returns true iff the observable Items() slice changed.
func (t *BackgroundTaskTracker) Seed(items []protocol.BackgroundTaskItem, now time.Time) bool {
	if len(items) == 0 {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	before := t.Items()
	for _, it := range items {
		id := strings.TrimSpace(it.ID)
		if id == "" {
			continue
		}
		if _, exists := t.items[id]; exists {
			continue
		}
		fromTUI := isTUIPlaceholderID(id)
		cp := it
		cp.ID = id
		cp.Kind = normalizeBGKind(cp.Kind)
		if cp.Status == "" {
			cp.Status = protocol.BackgroundTaskDone
		}
		t.items[id] = &bgItemState{
			item:        cp,
			orderSeq:    t.nextSeq(),
			firstSeenAt: now,
			fromTUI:     fromTUI,
		}
		if !fromTUI && cp.Status == protocol.BackgroundTaskRunning {
			t.popOnePlaceholder(cp.Kind)
		}
	}
	t.pruneFinishedLocked()
	return !BackgroundTaskItemsEqual(before, t.Items())
}

// Apply processes one transcript-derived BackgroundTaskEvent.
// Returns true iff the observable Items() slice changed.
func (t *BackgroundTaskTracker) Apply(ev BackgroundTaskEvent, now time.Time) bool {
	if now.IsZero() {
		now = time.Now()
	}
	before := t.Items()

	switch ev.Action {
	case BgActionPendingCall:
		t.applyPendingCall(ev, now)
	case BgActionStart:
		t.applyStart(ev, now)
	case BgActionToolResult:
		t.applyToolResult(ev, now)
	case BgActionFinish:
		t.applyFinish(ev, now)
	case BgActionKillAllSubagents:
		t.applyKillAllSubagents(ev, now)
	case BgActionResumeSubagent:
		t.applyResumeSubagent(ev, now)
	case BgActionSnapshotSubagents:
		t.applySnapshotSubagents(ev, now)
	}

	t.pruneFinishedLocked()
	return !BackgroundTaskItemsEqual(before, t.Items())
}

func (t *BackgroundTaskTracker) applyPendingCall(ev BackgroundTaskEvent, now time.Time) {
	kind := normalizeBGKind(ev.Kind)
	call := pendingToolCall{
		aliasID:  strings.TrimSpace(ev.AliasID),
		kind:     kind,
		title:    strings.TrimSpace(ev.Title),
		subtitle: strings.TrimSpace(ev.Subtitle),
		ts:       strings.TrimSpace(ev.TS),
		seenAt:   now,
	}
	if call.aliasID != "" {
		if _, exists := t.pendingByAlias[call.aliasID]; !exists {
			t.aliasOrder = append(t.aliasOrder, call.aliasID)
			for len(t.aliasOrder) > maxPendingByAlias {
				oldest := t.aliasOrder[0]
				t.aliasOrder = t.aliasOrder[1:]
				delete(t.pendingByAlias, oldest)
			}
		}
		t.pendingByAlias[call.aliasID] = call
	} else {
		q := append(t.pendingByKind[kind], call)
		if len(q) > maxPendingByKind {
			q = q[len(q)-maxPendingByKind:]
		}
		t.pendingByKind[kind] = q
	}

	if ev.Immediate && call.aliasID != "" {
		title := call.title
		if title == "" {
			title = defaultBGTitle(kind)
		}
		sub := call.subtitle
		if sub == title {
			sub = ""
		}
		t.items[call.aliasID] = &bgItemState{
			item: protocol.BackgroundTaskItem{
				ID:        call.aliasID,
				Kind:      kind,
				Title:     title,
				Subtitle:  sub,
				Status:    protocol.BackgroundTaskRunning,
				StartedAt: normalizeBGTS(call.ts, now),
				LogPath:   strings.TrimSpace(ev.LogPath),
			},
			orderSeq:    t.nextSeq(),
			firstSeenAt: now,
		}
		t.popOnePlaceholder(kind)
	}
}

func (t *BackgroundTaskTracker) popPendingByKind(kind protocol.BackgroundTaskKind, hint string) (pendingToolCall, bool) {
	q := t.pendingByKind[kind]
	if len(q) == 0 {
		return pendingToolCall{}, false
	}
	normHint := strings.ToLower(strings.TrimSpace(hint))
	if normHint != "" && len(q) > 1 {
		for i, p := range q {
			sub := strings.ToLower(strings.TrimSpace(p.subtitle))
			tit := strings.ToLower(strings.TrimSpace(p.title))
			if (sub != "" && (strings.Contains(sub, normHint) || strings.Contains(normHint, sub))) ||
				(tit != "" && (strings.Contains(tit, normHint) || strings.Contains(normHint, tit))) {
				t.pendingByKind[kind] = append(q[:i], q[i+1:]...)
				return p, true
			}
		}
	}
	p := q[0]
	t.pendingByKind[kind] = q[1:]
	return p, true
}

func (t *BackgroundTaskTracker) applyStart(ev BackgroundTaskEvent, now time.Time) {
	id := strings.TrimSpace(ev.ID)
	alias := strings.TrimSpace(ev.AliasID)
	if id == "" {
		id = alias
	}
	if id == "" {
		return
	}
	kind := normalizeBGKind(ev.Kind)

	var pending pendingToolCall
	hasPending := false
	if alias != "" {
		if p, ok := t.pendingByAlias[alias]; ok {
			pending = p
			hasPending = true
			delete(t.pendingByAlias, alias)
		}
	}
	if !hasPending {
		if p, ok := t.popPendingByKind(kind, ev.Title); ok {
			pending = p
			hasPending = true
		}
	}

	var existing *bgItemState
	if alias != "" && alias != id {
		t.aliases[alias] = id
		if st, ok := t.items[alias]; ok {
			existing = st
			delete(t.items, alias)
		}
	}
	if st, ok := t.items[id]; ok {
		existing = st
	}

	title := strings.TrimSpace(ev.Title)
	subtitle := strings.TrimSpace(ev.Subtitle)
	if hasPending {
		if pending.title != "" {
			title = pending.title
		} else if title == "" && pending.subtitle != "" {
			title = pending.subtitle
		}
		if pending.subtitle != "" && pending.subtitle != title {
			subtitle = pending.subtitle
		}
	}
	if existing != nil {
		if title == "" {
			title = existing.item.Title
		}
		if subtitle == "" && existing.item.Subtitle != title {
			subtitle = existing.item.Subtitle
		}
	}
	if title == "" {
		title = defaultBGTitle(kind)
	}
	if subtitle == title {
		subtitle = ""
	}

	startedAt := strings.TrimSpace(ev.TS)
	if existing != nil && existing.item.StartedAt != "" {
		startedAt = existing.item.StartedAt
	} else if startedAt == "" && hasPending && pending.ts != "" {
		startedAt = pending.ts
	}
	startedAt = normalizeBGTS(startedAt, now)

	logPath := strings.TrimSpace(ev.LogPath)
	if logPath == "" && existing != nil {
		logPath = existing.item.LogPath
	}

	orderSeq := t.nextSeq()
	firstSeen := now
	if existing != nil {
		orderSeq = existing.orderSeq
		if !existing.firstSeenAt.IsZero() {
			firstSeen = existing.firstSeenAt
		}
	}

	t.items[id] = &bgItemState{
		item: protocol.BackgroundTaskItem{
			ID:        id,
			Kind:      kind,
			Title:     title,
			Subtitle:  subtitle,
			Status:    protocol.BackgroundTaskRunning,
			StartedAt: startedAt,
			LogPath:   logPath,
			Detail:    strings.TrimSpace(ev.Detail),
		},
		orderSeq:         orderSeq,
		firstSeenAt:      firstSeen,
		zeroScreenStreak: 0,
		fromTUI:          false,
	}
	t.popOnePlaceholder(kind)
}

func (t *BackgroundTaskTracker) applyToolResult(ev BackgroundTaskEvent, now time.Time) {
	alias := strings.TrimSpace(ev.AliasID)
	if alias == "" {
		return
	}
	delete(t.pendingByAlias, alias)

	// If alias was promoted to an async canonical ID via BgActionStart, do NOT finish it here.
	if canonical, promoted := t.aliases[alias]; promoted && canonical != alias {
		return
	}
	st, ok := t.items[alias]
	if !ok || st.item.Status != protocol.BackgroundTaskRunning {
		return
	}
	status := ev.Status
	if status != protocol.BackgroundTaskError {
		status = protocol.BackgroundTaskDone
	}
	st.item.Status = status
	st.item.FinishedAt = normalizeBGTS(ev.TS, now)
	if d := strings.TrimSpace(ev.Detail); d != "" {
		st.item.Detail = d
	}
	if lp := strings.TrimSpace(ev.LogPath); lp != "" && st.item.LogPath == "" {
		st.item.LogPath = lp
	}
	st.zeroScreenStreak = 0
}

func (t *BackgroundTaskTracker) resolveState(id, alias string) (*bgItemState, string) {
	id = strings.TrimSpace(id)
	alias = strings.TrimSpace(alias)
	if id != "" {
		if st, ok := t.items[id]; ok {
			return st, id
		}
		if canonical, ok := t.aliases[id]; ok {
			if st, ok2 := t.items[canonical]; ok2 {
				return st, canonical
			}
		}
	}
	if alias != "" {
		if canonical, ok := t.aliases[alias]; ok {
			if st, ok2 := t.items[canonical]; ok2 {
				return st, canonical
			}
		}
		if st, ok := t.items[alias]; ok {
			return st, alias
		}
	}
	return nil, id
}

func (t *BackgroundTaskTracker) applyFinish(ev BackgroundTaskEvent, now time.Time) {
	status := ev.Status
	if status != protocol.BackgroundTaskError {
		status = protocol.BackgroundTaskDone
	}
	finishedAt := normalizeBGTS(ev.TS, now)

	st, canonicalID := t.resolveState(ev.ID, ev.AliasID)
	if st != nil {
		// If matched by aliasID and a canonical ID is now known, migrate key if needed.
		if evID := strings.TrimSpace(ev.ID); evID != "" && evID != canonicalID {
			delete(t.items, canonicalID)
			t.aliases[canonicalID] = evID
			st.item.ID = evID
			t.items[evID] = st
		}
		st.item.Status = status
		st.item.FinishedAt = finishedAt
		if lp := strings.TrimSpace(ev.LogPath); lp != "" && st.item.LogPath == "" {
			st.item.LogPath = lp
		}
		if d := strings.TrimSpace(ev.Detail); d != "" {
			st.item.Detail = d
		}
		if st.item.Title == "" && strings.TrimSpace(ev.Title) != "" {
			st.item.Title = strings.TrimSpace(ev.Title)
		}
		st.zeroScreenStreak = 0
		return
	}

	if ev.OnlyKnown {
		return
	}

	id := strings.TrimSpace(ev.ID)
	if id == "" {
		id = strings.TrimSpace(ev.AliasID)
	}
	if id == "" {
		return
	}
	kind := normalizeBGKind(ev.Kind)
	title := strings.TrimSpace(ev.Title)
	if title == "" {
		title = defaultBGTitle(kind)
	}
	t.items[id] = &bgItemState{
		item: protocol.BackgroundTaskItem{
			ID:         id,
			Kind:       kind,
			Title:      title,
			Subtitle:   strings.TrimSpace(ev.Subtitle),
			Status:     status,
			StartedAt:  finishedAt,
			FinishedAt: finishedAt,
			LogPath:    strings.TrimSpace(ev.LogPath),
			Detail:     strings.TrimSpace(ev.Detail),
		},
		orderSeq:    t.nextSeq(),
		firstSeenAt: now,
	}
}

func (t *BackgroundTaskTracker) applyKillAllSubagents(ev BackgroundTaskEvent, now time.Time) {
	finishedAt := normalizeBGTS(ev.TS, now)
	detail := strings.TrimSpace(ev.Detail)
	if detail == "" {
		detail = "已停止"
	}
	for _, st := range t.items {
		if st.fromTUI || st.item.Kind != protocol.BackgroundTaskSubagent || st.item.Status != protocol.BackgroundTaskRunning {
			continue
		}
		st.item.Status = protocol.BackgroundTaskDone
		st.item.FinishedAt = finishedAt
		st.item.Detail = detail
		st.zeroScreenStreak = 0
	}
}

func (t *BackgroundTaskTracker) applyResumeSubagent(ev BackgroundTaskEvent, now time.Time) {
	id := strings.TrimSpace(ev.ID)
	if id == "" {
		return
	}
	st, ok := t.items[id]
	if !ok || st.fromTUI || st.item.Kind != protocol.BackgroundTaskSubagent {
		return
	}
	st.item.Status = protocol.BackgroundTaskRunning
	st.item.FinishedAt = ""
	st.firstSeenAt = now
	st.zeroScreenStreak = 0
	st.orderSeq = t.nextSeq()
}

func (t *BackgroundTaskTracker) applySnapshotSubagents(ev BackgroundTaskEvent, now time.Time) {
	activeIDs := make(map[string]struct{}, len(ev.Snapshot))
	ts := normalizeBGTS(ev.TS, now)
	for _, snapItem := range ev.Snapshot {
		id := strings.TrimSpace(snapItem.ID)
		if id == "" {
			continue
		}
		status := snapItem.Status
		if status == "" {
			status = protocol.BackgroundTaskRunning
		}
		if status == protocol.BackgroundTaskRunning {
			activeIDs[id] = struct{}{}
		}
		if existing, ok := t.items[id]; ok {
			existing.item.Status = status
			if snapItem.Title != "" {
				existing.item.Title = snapItem.Title
			}
			if snapItem.Subtitle != "" {
				existing.item.Subtitle = snapItem.Subtitle
			}
			if snapItem.LogPath != "" && existing.item.LogPath == "" {
				existing.item.LogPath = snapItem.LogPath
			}
			if snapItem.Detail != "" {
				existing.item.Detail = snapItem.Detail
			}
			if status == protocol.BackgroundTaskRunning {
				existing.item.FinishedAt = ""
				existing.zeroScreenStreak = 0
			} else if existing.item.FinishedAt == "" {
				existing.item.FinishedAt = ts
			}
		} else {
			cp := snapItem
			cp.ID = id
			cp.Kind = protocol.BackgroundTaskSubagent
			cp.Status = status
			if cp.Title == "" {
				cp.Title = defaultBGTitle(protocol.BackgroundTaskSubagent)
			}
			if cp.StartedAt == "" {
				cp.StartedAt = ts
			}
			if status != protocol.BackgroundTaskRunning && cp.FinishedAt == "" {
				cp.FinishedAt = ts
			}
			t.items[id] = &bgItemState{
				item:        cp,
				orderSeq:    t.nextSeq(),
				firstSeenAt: now,
			}
			if status == protocol.BackgroundTaskRunning {
				t.popOnePlaceholder(protocol.BackgroundTaskSubagent)
			}
		}
	}

	for id, st := range t.items {
		if st.fromTUI || st.item.Kind != protocol.BackgroundTaskSubagent || st.item.Status != protocol.BackgroundTaskRunning {
			continue
		}
		if _, stillActive := activeIDs[id]; !stillActive {
			st.item.Status = protocol.BackgroundTaskDone
			st.item.FinishedAt = ts
			st.zeroScreenStreak = 0
		}
	}
}

func (t *BackgroundTaskTracker) popOnePlaceholder(kind protocol.BackgroundTaskKind) {
	var victims []string
	for id, st := range t.items {
		if st.fromTUI && st.item.Kind == kind {
			victims = append(victims, id)
		}
	}
	if len(victims) == 0 {
		return
	}
	slices.Sort(victims)
	delete(t.items, victims[len(victims)-1])
}

// ReconcileScreen calibrates tracked background tasks against a live TUI screen snapshot:
//   - Anti-zombie: closes stale transcript-tracked running items when the TUI persistently shows 0 / fewer tasks.
//   - Anti-omission backfill: synthesizes stable tui-shell-N / tui-subagent-N placeholders when the TUI reports more tasks.
//
// Returns true iff the observable Items() slice changed.
func (t *BackgroundTaskTracker) ReconcileScreen(snap usage.ScreenBackgroundSnapshot, now time.Time) bool {
	if !snap.HasScreen {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	before := t.Items()

	wantShells := snap.ShellCount
	if len(snap.ShellLines) > wantShells {
		wantShells = len(snap.ShellLines)
	}
	wantSubagents := snap.SubagentCount
	wantTotal := snap.TotalCount
	reportedSpecific := wantShells + wantSubagents
	effectiveTotal := max(wantTotal, reportedSpecific)

	trackedShells := t.runningTranscriptByKind(protocol.BackgroundTaskShell)
	trackedSubagents := t.runningTranscriptByKind(protocol.BackgroundTaskSubagent)
	trackedAll := make([]*bgItemState, 0, len(trackedShells)+len(trackedSubagents))
	trackedAll = append(trackedAll, trackedShells...)
	trackedAll = append(trackedAll, trackedSubagents...)
	slices.SortFunc(trackedAll, func(a, b *bgItemState) int {
		if a.orderSeq < b.orderSeq {
			return -1
		}
		if a.orderSeq > b.orderSeq {
			return 1
		}
		return strings.Compare(a.item.ID, b.item.ID)
	})

	// 1. Anti-zombie cleanup (only when screen shows TUI prompt/footer chrome or explicit zero).
	if snap.HasPromptChrome || snap.ExplicitZero {
		switch {
		case effectiveTotal == 0:
			t.ageOutExcess(trackedAll, 0, snap.ExplicitZero, now)
		case wantTotal == 0:
			t.ageOutExcess(trackedShells, wantShells, snap.ExplicitZero, now)
			t.ageOutExcess(trackedSubagents, wantSubagents, snap.ExplicitZero, now)
		default:
			if len(trackedAll) <= effectiveTotal {
				for _, st := range trackedAll {
					st.zeroScreenStreak = 0
				}
			} else {
				t.ageOutExcess(trackedAll, effectiveTotal, snap.ExplicitZero, now)
			}
		}
	}

	// 2. Recompute live transcript-backed running counts after anti-zombie step.
	liveShells := t.runningTranscriptByKind(protocol.BackgroundTaskShell)
	liveSubagents := t.runningTranscriptByKind(protocol.BackgroundTaskSubagent)

	needShellPlaceholders := max(0, wantShells-len(liveShells))
	needSubagentPlaceholders := max(0, wantSubagents-len(liveSubagents))
	genericExtra := 0
	currentTotal := len(liveShells) + needShellPlaceholders + len(liveSubagents) + needSubagentPlaceholders
	if wantTotal > currentTotal {
		genericExtra = wantTotal - currentTotal
		needShellPlaceholders += genericExtra
	}

	// Match explicit agy shell lines against already-tracked shells so we only use unmatched
	// shell lines as titles for placeholders.
	unmatchedShellLines := make([]usage.ScreenBackgroundShell, 0, len(snap.ShellLines))
	for _, sl := range snap.ShellLines {
		if !shellLineMatchesAny(sl.Command, liveShells) {
			unmatchedShellLines = append(unmatchedShellLines, sl)
		}
	}

	t.syncPlaceholders(protocol.BackgroundTaskShell, needShellPlaceholders, unmatchedShellLines, wantShells == 0 && len(snap.ShellLines) == 0 && genericExtra > 0, now)
	t.syncPlaceholders(protocol.BackgroundTaskSubagent, needSubagentPlaceholders, nil, false, now)

	t.pruneFinishedLocked()
	return !BackgroundTaskItemsEqual(before, t.Items())
}

func (t *BackgroundTaskTracker) runningTranscriptByKind(kind protocol.BackgroundTaskKind) []*bgItemState {
	out := make([]*bgItemState, 0)
	for _, st := range t.items {
		if !st.fromTUI && st.item.Kind == kind && st.item.Status == protocol.BackgroundTaskRunning {
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b *bgItemState) int {
		if a.orderSeq < b.orderSeq {
			return -1
		}
		if a.orderSeq > b.orderSeq {
			return 1
		}
		return strings.Compare(a.item.ID, b.item.ID)
	})
	return out
}

func (t *BackgroundTaskTracker) ageOutExcess(runningOldestFirst []*bgItemState, allowed int, explicitZero bool, now time.Time) {
	excess := len(runningOldestFirst) - allowed
	if excess <= 0 {
		for _, st := range runningOldestFirst {
			st.zeroScreenStreak = 0
		}
		return
	}
	// Reset streak for the newest `allowed` items that are still accounted for.
	for i := excess; i < len(runningOldestFirst); i++ {
		runningOldestFirst[i].zeroScreenStreak = 0
	}
	grace := t.graceWindow()
	thresh := t.zombieThreshold()
	for i := 0; i < excess; i++ {
		st := runningOldestFirst[i]
		age := now.Sub(st.startedOrFirstSeen(now))
		if !explicitZero && age < grace {
			continue
		}
		st.zeroScreenStreak++
		if explicitZero || st.zeroScreenStreak >= thresh {
			st.item.Status = protocol.BackgroundTaskDone
			st.item.FinishedAt = now.UTC().Format(time.RFC3339)
			if strings.TrimSpace(st.item.Detail) == "" {
				st.item.Detail = "已在终端结束"
			}
			st.zeroScreenStreak = 0
		}
	}
}

func shellLineMatchesAny(cmd string, tracked []*bgItemState) bool {
	norm := strings.ToLower(strings.TrimSpace(cmd))
	if norm == "" {
		return false
	}
	for _, st := range tracked {
		sub := strings.ToLower(strings.TrimSpace(st.item.Subtitle))
		tit := strings.ToLower(strings.TrimSpace(st.item.Title))
		if (sub != "" && (strings.Contains(sub, norm) || strings.Contains(norm, sub))) ||
			(tit != "" && (strings.Contains(tit, norm) || strings.Contains(norm, tit))) {
			return true
		}
	}
	return false
}

func (t *BackgroundTaskTracker) syncPlaceholders(kind protocol.BackgroundTaskKind, want int, shellLines []usage.ScreenBackgroundShell, genericTask bool, now time.Time) {
	prefix := "tui-shell-"
	if kind == protocol.BackgroundTaskSubagent {
		prefix = "tui-subagent-"
	}

	keepIDs := make(map[string]struct{}, want)
	for i := 1; i <= want; i++ {
		id := fmt.Sprintf("%s%d", prefix, i)
		keepIDs[id] = struct{}{}

		title := "后台 Shell 运行中"
		subtitle := "来自终端状态栏"
		if kind == protocol.BackgroundTaskSubagent {
			title = "子代理运行中"
		} else if i-1 < len(shellLines) {
			sl := shellLines[i-1]
			title = ClipLine(sl.Command, 80)
			if sl.Clock != "" {
				subtitle = "来自终端状态栏 · " + sl.Clock
			}
		} else if genericTask {
			title = "后台任务运行中"
		}

		if existing, ok := t.items[id]; ok && existing.fromTUI {
			// Preserve StartedAt & orderSeq so identical polls do not churn session.upsert.
			existing.item.Kind = kind
			existing.item.Title = title
			existing.item.Subtitle = subtitle
			existing.item.Status = protocol.BackgroundTaskRunning
			existing.item.FinishedAt = ""
			continue
		}
		t.items[id] = &bgItemState{
			item: protocol.BackgroundTaskItem{
				ID:        id,
				Kind:      kind,
				Title:     title,
				Subtitle:  subtitle,
				Status:    protocol.BackgroundTaskRunning,
				StartedAt: now.UTC().Format(time.RFC3339),
			},
			orderSeq:    t.nextSeq(),
			firstSeenAt: now,
			fromTUI:     true,
		}
	}

	for id, st := range t.items {
		if st.fromTUI && st.item.Kind == kind {
			if _, keep := keepIDs[id]; !keep {
				delete(t.items, id)
			}
		}
	}
}

func (t *BackgroundTaskTracker) pruneFinishedLocked() {
	var finished []*bgItemState
	for _, st := range t.items {
		if st.item.Status != protocol.BackgroundTaskRunning {
			finished = append(finished, st)
		}
	}
	if len(finished) <= maxRetainedFinishedInMap {
		return
	}
	sortFinishedStates(finished)
	for _, st := range finished[maxRetainedFinishedInMap:] {
		delete(t.items, st.item.ID)
	}
}

func sortRunningStates(list []*bgItemState) {
	slices.SortFunc(list, func(a, b *bgItemState) int {
		ta, tb := parseBGTime(a.item.StartedAt), parseBGTime(b.item.StartedAt)
		if !ta.Equal(tb) {
			if ta.After(tb) {
				return -1
			}
			return 1
		}
		if a.orderSeq != b.orderSeq {
			if a.orderSeq > b.orderSeq {
				return -1
			}
			return 1
		}
		return strings.Compare(a.item.ID, b.item.ID)
	})
}

func sortFinishedStates(list []*bgItemState) {
	slices.SortFunc(list, func(a, b *bgItemState) int {
		ta := parseBGTime(a.item.FinishedAt)
		if ta.IsZero() {
			ta = parseBGTime(a.item.StartedAt)
		}
		tb := parseBGTime(b.item.FinishedAt)
		if tb.IsZero() {
			tb = parseBGTime(b.item.StartedAt)
		}
		if !ta.Equal(tb) {
			if ta.After(tb) {
				return -1
			}
			return 1
		}
		if a.orderSeq != b.orderSeq {
			if a.orderSeq > b.orderSeq {
				return -1
			}
			return 1
		}
		return strings.Compare(a.item.ID, b.item.ID)
	})
}

// Items returns all running items (newest-first) followed by at most 8 most recently finished items (newest-first).
func (t *BackgroundTaskTracker) Items() []protocol.BackgroundTaskItem {
	if t == nil || len(t.items) == 0 {
		return nil
	}
	var running, finished []*bgItemState
	for _, st := range t.items {
		if st.item.Status == protocol.BackgroundTaskRunning {
			running = append(running, st)
		} else {
			finished = append(finished, st)
		}
	}
	sortRunningStates(running)
	sortFinishedStates(finished)
	if len(finished) > MaxFinishedBackgroundTasks {
		finished = finished[:MaxFinishedBackgroundTasks]
	}
	total := len(running) + len(finished)
	if total == 0 {
		return nil
	}
	out := make([]protocol.BackgroundTaskItem, 0, total)
	for _, st := range running {
		out = append(out, st.item)
	}
	for _, st := range finished {
		out = append(out, st.item)
	}
	return out
}

// BackgroundTaskItemsEqual reports whether two BackgroundTaskItem slices are deeply identical.
func BackgroundTaskItemsEqual(a, b []protocol.BackgroundTaskItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
