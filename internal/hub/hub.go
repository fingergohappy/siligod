package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/config"
	"github.com/fingergohappy/siligod/internal/filepreview"
	"github.com/fingergohappy/siligod/internal/gitdiff"
	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/push"
	"github.com/fingergohappy/siligod/internal/store"
	"github.com/fingergohappy/siligod/internal/version"
	"github.com/fingergohappy/siligod/internal/watcher"
)

// Domain errors mapped to canonical API error responses.
var (
	ErrSessionNotFound   = errors.New("session not found")
	ErrQueueItemNotFound = errors.New("queue item not found")
	ErrApprovalNotFound  = errors.New("approval not found")
	ErrQuestionNotFound  = errors.New("question not found")
	ErrBadRequest        = errors.New("bad request")
	ErrConflict          = errors.New("conflict")
	ErrMachineOffline    = errors.New("machine offline")
)

var queueAutoDrainCooldown = 2 * time.Second

type clientPresence struct {
	deviceID         string
	focusedSessionID string
	background       bool
}

type liveSessionMeta struct {
	agentPID           int
	nativeSessionID    string
	transcriptPath     string
	transcriptFallback bool
	supportsSendNow    *bool
}

type injectedPromptEcho struct {
	exact     string
	compact   string
	expiresAt time.Time
}

type liveActivityTrack struct {
	startedAt   time.Time
	lastSentAt  time.Time
	lastStatus  protocol.SessionStatus
	lastStep    string
	lastPending string
}

type termSnapStamp struct {
	cols int
	rows int
	at   time.Time
}

type providerDefaults struct {
	Models   []protocol.ModelOption
	Commands []protocol.SlashCommand
	Keys     []string
}

// Hub coordinates sessions, machines, event persistence, live WebSocket broadcasting, and terminal streams.
type Hub struct {
	store     *store.Store
	machineID string

	mu            sync.RWMutex
	machines      map[string]protocol.MachineNode
	barePanes     map[string]protocol.BarePane
	diffs         map[string][]protocol.DiffFile
	screens       map[string]string
	providers     map[protocol.ProviderID]providerDefaults
	eventSubs     map[uint64]chan protocol.EventEnvelope
	onlineClients map[uint64]clientPresence
	termSubs      map[string]map[uint64]chan protocol.EventEnvelope
	termLive      map[string]context.CancelFunc
	termResizeGen map[string]uint64
	termResized   map[string]bool
	lastTermSnap  map[string]termSnapStamp
	termFrameSeq  atomic.Uint64
	nextSubID     atomic.Uint64
	nextEntitySeq atomic.Uint64

	liveMux         mux.Multiplexer
	registry        *provider.Registry
	cluster         *cluster.HubBridge
	notifier        push.Notifier
	localWatcher    *watcher.Watcher
	mediaDir        string
	launchersFile   string
	liveMeta        map[string]liveSessionMeta
	historyHydrated map[string]bool
	historyEmptyAt  map[string]time.Time
	recentInjected  map[string][]injectedPromptEcho
	liveActivity    map[string]liveActivityTrack
	historyMu       sync.Mutex
	queueMu            sync.Mutex
	lastAutoDrainAt    map[string]time.Time
	idleScreenStreak   map[string]int
	turnDiffs          map[string]*provider.TurnDiffAccumulator
	bgTrackers         map[string]*provider.BackgroundTaskTracker
	bgHydrated         map[string]bool
	bootIDs            map[string]string
	questionAnswerMode string
	questionTimings    questionAnswerTimings
}

// New constructs a Hub backed by st.
func New(st *store.Store, machineID string) *Hub {
	if strings.TrimSpace(machineID) == "" {
		machineID = "hub"
	}
	h := &Hub{
		store:     st,
		machineID: machineID,
		machines: map[string]protocol.MachineNode{
			machineID: {
				ID:     machineID,
				Name:   machineID,
				Role:   "Hub",
				OS:     "linux",
				RTTMs:  0,
				Online: true,
				IsHub:  true,
			},
		},
		barePanes: make(map[string]protocol.BarePane),
		diffs:     make(map[string][]protocol.DiffFile),
		screens:   make(map[string]string),
		providers: defaultProviderCatalogs(),
		eventSubs:     make(map[uint64]chan protocol.EventEnvelope),
		onlineClients: make(map[uint64]clientPresence),
		termSubs:        make(map[string]map[uint64]chan protocol.EventEnvelope),
		termLive:        make(map[string]context.CancelFunc),
		termResizeGen:   make(map[string]uint64),
		termResized:     make(map[string]bool),
		lastTermSnap:    make(map[string]termSnapStamp),
		launchersFile:   config.DefaultLaunchersPath(),
		liveMeta:        make(map[string]liveSessionMeta),
		historyHydrated: make(map[string]bool),
		historyEmptyAt:  make(map[string]time.Time),
		recentInjected:  make(map[string][]injectedPromptEcho),
		liveActivity:     make(map[string]liveActivityTrack),
		lastAutoDrainAt:    make(map[string]time.Time),
		idleScreenStreak:   make(map[string]int),
		turnDiffs:          make(map[string]*provider.TurnDiffAccumulator),
		bgTrackers:         make(map[string]*provider.BackgroundTaskTracker),
		bgHydrated:         make(map[string]bool),
		bootIDs:            make(map[string]string),
		questionAnswerMode: config.QuestionAnswerModeNative,
		questionTimings:    defaultQuestionAnswerTimings(),
	}
	return h
}

func (h *Hub) nextID(prefix string) string {
	n := h.nextEntitySeq.Add(1)
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixMilli(), n)
}

func nowUTC() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// SeedDemoData populates rich demo data matching the iOS prototype if no sessions exist yet.
func (h *Hub) SeedDemoData(ctx context.Context) error {
	existing, err := h.store.ListSessions(ctx)
	if err != nil {
		return err
	}

	h.mu.Lock()
	h.machines = map[string]protocol.MachineNode{
		"fedora": {
			ID:           "fedora",
			Name:         "fedora",
			Role:         "Hub · Linux",
			OS:           "linux",
			TailscaleIP:  "100.64.0.10",
			DNSName:      "fedora.example.ts.net",
			RTTMs:        12,
			Online:       true,
			IsHub:        true,
			SessionCount: 2,
		},
		"mbp": {
			ID:           "mbp",
			Name:         "mbp",
			Role:         "MacBook Pro · macOS",
			OS:           "darwin",
			TailscaleIP:  "100.64.0.14",
			DNSName:      "mbp.example.ts.net",
			RTTMs:        18,
			Online:       true,
			IsHub:        false,
			SessionCount: 1,
		},
		"gpu": {
			ID:           "gpu",
			Name:         "gpu",
			Role:         "RTX 4090 · Linux",
			OS:           "linux",
			TailscaleIP:  "100.64.0.21",
			DNSName:      "gpu.example.ts.net",
			RTTMs:        24,
			Online:       true,
			IsHub:        false,
			SessionCount: 1,
		},
	}
	h.barePanes = map[string]protocol.BarePane{
		"fedora:%21": {
			ID:        "fedora:%21",
			MachineID: "fedora",
			PaneID:    "%21",
			PaneCoord: "ops:0.2 (%21)",
			Proc:      "zsh",
			Cwd:       "~/deploy/sing-box",
			CanLaunch: true,
		},
		"mbp:%9": {
			ID:        "mbp:%9",
			MachineID: "mbp",
			PaneID:    "%9",
			PaneCoord: "ios:1.0 (%9)",
			Proc:      "xcodebuild",
			Cwd:       "~/code/mycode/ios/SiliGo",
			CanLaunch: false,
		},
	}
	h.screens["sess-agy"] = strings.Join([]string{
		"❯ go test -race ./internal/hub/...",
		"  ok   github.com/fingergohappy/siligod/internal/hub   0.412s",
		"────────────────────────────────────────────────",
		"Gemini 4 Neon (XHigh) | ctx 32% | 5h 86%",
	}, "\n")
	h.screens["sess-claude"] = strings.Join([]string{
		"Claude Code wants to run:",
		"  git push --force-with-lease origin feat/apns",
		"",
		"  ❯ 1. Allow once",
		"    2. Deny (Esc)",
	}, "\n")
	h.screens["sess-pi"] = "Pi v1.10 · ~/code/api-gateway (refactor/auth)\nWaiting for user decision on token rotation…"
	h.screens["sess-codex"] = "codex · ~/lab/eval-runner (bench)\nBatch=64 | Running 62% | GPU 98% | 71°C"
	h.diffs["sess-agy"] = demoDiffFiles()
	h.mu.Unlock()

	if len(existing) > 0 {
		return nil
	}

	ts := nowUTC()
	isFinal := true

	sessions := []protocol.AgentSession{
		{
			ID:          "sess-agy",
			Title:       "siligod · tmux -CC 重连",
			ShortTitle:  "siligod",
			TaskTitle:   "tmux -CC 重连",
			Provider:    protocol.ProviderAgy,
			MachineID:   "fedora",
			Branch:      "main",
			PaneID:      "%12",
			PaneCoord:   "work:1.0 (%12)",
			Cwd:         "~/code/mycode/siligod",
			ModelID:     "gemini-4-neon",
			ModelLabel:  "Gemini 4 Neon",
			ModelShort:  "Neon",
			Effort:      "xhigh",
			CtxPct:      32,
			QuotaText:   "5h 86%",
			QuotaPct:    86,
			Status:      protocol.StatusRunning,
			Attached:    true,
			Pinned:      true,
			Preview:     "go test -race ./internal/hub/...",
			UnreadCount: 0,
			UpdatedAt:   ts,
			QueuePaused: false,
			Queue: []protocol.QueuedPrompt{
				{ID: "q1", Text: "跑通后顺便压测 500 条事件断线补拉内存", CreatedAt: ts},
			},
		},
		{
			ID:          "sess-claude",
			Title:       "SiliGo · 锁屏推送",
			ShortTitle:  "SiliGo",
			TaskTitle:   "锁屏推送",
			Provider:    protocol.ProviderClaude,
			MachineID:   "mbp",
			Branch:      "feat/apns",
			PaneID:      "%4",
			PaneCoord:   "dev:2.1 (%4)",
			Cwd:         "~/code/mycode/ios/SiliGo",
			ModelID:     "opus",
			ModelLabel:  "Claude Opus 5.5",
			ModelShort:  "Opus 5.5",
			Effort:      "high",
			CtxPct:      68,
			QuotaText:   "5h 54%",
			QuotaPct:    54,
			Status:      protocol.StatusWaiting,
			Attached:    true,
			Pinned:      true,
			Preview:     "请求授权执行 git push --force-with-lease",
			UnreadCount: 1,
			UpdatedAt:   ts,
			Queue:       []protocol.QueuedPrompt{},
		},
		{
			ID:          "sess-pi",
			Title:       "api-gateway · 鉴权重构",
			ShortTitle:  "api-gateway",
			TaskTitle:   "鉴权重构",
			Provider:    protocol.ProviderPi,
			MachineID:   "fedora",
			Branch:      "refactor/auth",
			PaneID:      "%15",
			PaneCoord:   "work:2.0 (%15)",
			Cwd:         "~/code/api-gateway",
			ModelID:     "xixiapi/gpt-6.3-astra",
			ModelLabel:  "GPT-6.3 Astra",
			ModelShort:  "Astra",
			Effort:      "medium",
			CtxPct:      44,
			QuotaText:   "5h 91%",
			QuotaPct:    91,
			Status:      protocol.StatusWaiting,
			Attached:    true,
			Pinned:      false,
			Preview:     "2 个设计方案等你选",
			UnreadCount: 1,
			UpdatedAt:   ts,
			Queue:       []protocol.QueuedPrompt{},
		},
		{
			ID:          "sess-codex",
			Title:       "eval-runner · 4090 吞吐基准",
			ShortTitle:  "eval-runner",
			TaskTitle:   "4090 吞吐基准",
			Provider:    protocol.ProviderCodex,
			MachineID:   "gpu",
			Branch:      "bench",
			PaneID:      "%3",
			PaneCoord:   "train:0.0 (%3)",
			Cwd:         "~/lab/eval-runner",
			ModelID:     "gpt-6.3-astra",
			ModelLabel:  "GPT-6.3 Astra",
			ModelShort:  "Astra",
			Effort:      "high",
			CtxPct:      24,
			QuotaText:   "5h 78%",
			QuotaPct:    78,
			Status:      protocol.StatusIdle,
			Attached:    true,
			Pinned:      false,
			Preview:     "已生成 4090 吞吐基准报告，P95 延迟下降 22%",
			UnreadCount: 0,
			UpdatedAt:   ts,
			Queue:       []protocol.QueuedPrompt{},
		},
	}

	for _, s := range sessions {
		if err := h.store.UpsertSession(ctx, s); err != nil {
			return err
		}
	}

	approval := protocol.PendingApproval{
		PermID:     "perm-01",
		SessionID:  "sess-claude",
		Command:    "git push --force-with-lease origin feat/apns",
		Summary:    "请求授权执行 git push --force-with-lease",
		ScreenTail: "Claude Code wants to run:\n  git push --force-with-lease origin feat/apns",
		Status:     protocol.ApprovalPending,
		CreatedAt:  ts,
	}
	if err := h.store.UpsertApproval(ctx, approval); err != nil {
		return err
	}

	question := protocol.PendingQuestion{
		AskID:     "ask-01",
		SessionID: "sess-pi",
		Title:     "需要确认实现方案",
		Questions: []protocol.PromptQuestion{
			{
				ID:          "q1",
				Header:      "轮换策略",
				Question:    "Refresh Token 轮换策略",
				MultiSelect: false,
				Options: []protocol.PromptQuestionOption{
					{ID: "strict", Label: "严格单次轮换", Description: "每次刷新立即作废旧令牌"},
					{ID: "grace", Label: "30 秒宽限窗口", Description: "兼容弱网并发重发"},
				},
			},
			{
				ID:          "q2",
				Header:      "限流后端",
				Question:    "限流计数器存储后端",
				MultiSelect: false,
				Options: []protocol.PromptQuestionOption{
					{ID: "redis", Label: "Redis 滑动窗口", Description: "多实例共享配额"},
					{ID: "memory", Label: "单机内存令牌桶", Description: "零外部依赖、极低延迟"},
				},
			},
		},
		Status:    protocol.QuestionPending,
		CreatedAt: ts,
	}
	if err := h.store.UpsertQuestion(ctx, question); err != nil {
		return err
	}

	// Timeline items across all 6 variants.
	agyTimeline := []protocol.TimelineItem{
		{
			ID:     "tl-agy-1",
			Type:   protocol.TimelineUser,
			TS:     ts,
			Text:   "查一下昨晚笔记本合盖后 tmux -CC 断流，重连时漏掉最后 3 条事件的问题",
			Origin: "terminal",
		},
		{
			ID:         "tl-agy-2",
			Type:       protocol.TimelineSteps,
			TS:         ts,
			Summary:    "已完成 3 个步骤 · 6.8s",
			DurationMs: 6800,
			Items: []protocol.StepItem{
				{ID: "st-1", Kind: "thinking", Label: "对比内存缓冲与 SQLite 回溯窗口", Status: "ok"},
				{ID: "st-2", Kind: "tool", Label: "read(internal/mux/mux.go)", Status: "ok", Badge: "ok"},
				{ID: "st-3", Kind: "tool", Label: "edit(internal/store/sqlite.go)", Status: "ok", Badge: "+14 -2"},
			},
		},
		{
			ID:       "tl-agy-3",
			Type:     protocol.TimelineAssistant,
			TS:       ts,
			Markdown: "问题已定位：节点休眠恢复后 `tmux -CC` 返回 EOF，已在事件回放路径补齐 SQLite 持久化兜底查询。",
			IsFinal:  &isFinal,
			DiffSummary: &protocol.DiffSummary{
				Summary:   "internal/store/sqlite.go 等 2 个文件",
				FileCount: 2,
				Additions: 14,
				Deletions: 2,
			},
		},
		{
			ID:        "tl-agy-4",
			Type:      protocol.TimelineLive,
			TS:        ts,
			StepText:  "正在执行 go test -race ./internal/hub/...",
			ToolName:  "bash",
			StartedAt: ts,
		},
	}
	for _, it := range agyTimeline {
		if err := h.store.AppendTimelineItem(ctx, "sess-agy", it); err != nil {
			return err
		}
	}

	if err := h.store.AppendTimelineItem(ctx, "sess-claude", protocol.TimelineItem{
		ID:       "tl-claude-1",
		Type:     protocol.TimelineApproval,
		TS:       ts,
		Approval: &approval,
	}); err != nil {
		return err
	}

	if err := h.store.AppendTimelineItem(ctx, "sess-pi", protocol.TimelineItem{
		ID:       "tl-pi-1",
		Type:     protocol.TimelineQuestion,
		TS:       ts,
		Question: &question,
	}); err != nil {
		return err
	}

	_, err = h.emit(ctx, protocol.EventSessionUpsert, "sess-agy", map[string]any{"session": sessions[0]})
	return err
}

// Health returns service health and current latestSeq.
func (h *Hub) Health(ctx context.Context) (protocol.HealthResponse, error) {
	_, latest, err := h.store.SeqBounds(ctx)
	if err != nil {
		return protocol.HealthResponse{}, err
	}
	return protocol.HealthResponse{
		OK:              true,
		Version:         version.Version,
		ProtocolVersion: version.ProtocolVersion,
		LatestSeq:       latest,
	}, nil
}

// Bootstrap returns the full initial state snapshot for an iOS cold start or resync.
func (h *Hub) Bootstrap(ctx context.Context) (protocol.BootstrapResponse, error) {
	minRet, latest, err := h.store.SeqBounds(ctx)
	if err != nil {
		return protocol.BootstrapResponse{}, err
	}
	sessions, err := h.store.ListSessions(ctx)
	if err != nil {
		return protocol.BootstrapResponse{}, err
	}
	for i := range sessions {
		h.populateSessionCapabilities(&sessions[i])
	}
	approvals, err := h.store.ListPendingApprovals(ctx)
	if err != nil {
		return protocol.BootstrapResponse{}, err
	}
	questions, err := h.store.ListPendingQuestions(ctx)
	if err != nil {
		return protocol.BootstrapResponse{}, err
	}

	h.mu.RLock()
	cl := h.cluster
	h.mu.RUnlock()

	if cl != nil {
		visible := make([]protocol.AgentSession, 0, len(sessions))
		visibleIDs := make(map[string]struct{}, len(sessions))
		for _, s := range sessions {
			if h.isLocalMachine(s.MachineID) || cl.IsOnline(s.MachineID) {
				visible = append(visible, s)
				visibleIDs[s.ID] = struct{}{}
			}
		}
		sessions = visible

		filteredApprovals := make([]protocol.PendingApproval, 0, len(approvals))
		for _, a := range approvals {
			if _, ok := visibleIDs[a.SessionID]; ok {
				filteredApprovals = append(filteredApprovals, a)
			}
		}
		approvals = filteredApprovals

		filteredQuestions := make([]protocol.PendingQuestion, 0, len(questions))
		for _, q := range questions {
			if _, ok := visibleIDs[q.SessionID]; ok {
				filteredQuestions = append(filteredQuestions, q)
			}
		}
		questions = filteredQuestions
	}

	counts := make(map[string]int)
	for _, s := range sessions {
		counts[s.MachineID]++
	}

	h.mu.RLock()
	machinesMap := make(map[string]protocol.MachineNode, len(h.machines))
	for k, m := range h.machines {
		m.SessionCount = counts[m.ID]
		machinesMap[k] = m
	}
	barePanes := make([]protocol.BarePane, 0, len(h.barePanes))
	for _, bp := range h.barePanes {
		if cl != nil && !h.isLocalMachine(bp.MachineID) && !cl.IsOnline(bp.MachineID) {
			continue
		}
		barePanes = append(barePanes, bp)
	}
	h.mu.RUnlock()

	if cl != nil {
		for _, m := range cl.Nodes() {
			m.SessionCount = counts[m.ID]
			machinesMap[m.ID] = m
		}
	}
	machines := make([]protocol.MachineNode, 0, len(machinesMap))
	for _, m := range machinesMap {
		machines = append(machines, m)
	}

	slices.SortFunc(machines, func(a, b protocol.MachineNode) int {
		if a.IsHub != b.IsHub {
			if a.IsHub {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	slices.SortFunc(barePanes, func(a, b protocol.BarePane) int {
		return strings.Compare(a.ID, b.ID)
	})

	return protocol.BootstrapResponse{
		ProtocolVersion:  version.ProtocolVersion,
		LatestSeq:        latest,
		MinRetainedSeq:   minRet,
		Machines:         machines,
		Sessions:         sessions,
		BarePanes:        barePanes,
		PendingApprovals: approvals,
		PendingQuestions: questions,
		LaunchPresets:    h.LaunchPresets(),
	}, nil
}

// SetLaunchersFile configures the JSON file path used to hot-load custom agent launch presets.
func (h *Hub) SetLaunchersFile(path string) {
	h.mu.Lock()
	h.launchersFile = strings.TrimSpace(path)
	h.mu.Unlock()
}

// LaunchPresets dynamically loads the current agent launch presets (hot-reloaded on each call).
func (h *Hub) LaunchPresets() []protocol.LaunchPreset {
	h.mu.RLock()
	path := h.launchersFile
	h.mu.RUnlock()
	return config.LoadLaunchPresets(path)
}

func (h *Hub) findLaunchPreset(presetID, machineID string) (protocol.LaunchPreset, bool) {
	id := strings.TrimSpace(presetID)
	if id == "" {
		return protocol.LaunchPreset{}, false
	}
	var fallback *protocol.LaunchPreset
	for _, p := range h.LaunchPresets() {
		if p.ID != id {
			continue
		}
		if p.MachineID != "" && p.MachineID == machineID {
			return p, true
		}
		if p.MachineID == "" && fallback == nil {
			cp := p
			fallback = &cp
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return protocol.LaunchPreset{}, false
}

// EventsSince returns persisted events strictly after afterSeq.
func (h *Hub) EventsSince(ctx context.Context, afterSeq int64, limit int) (protocol.EventsResponse, error) {
	evs, latest, minRet, hasMore, resync, err := h.store.EventsSince(ctx, afterSeq, limit)
	if err != nil {
		return protocol.EventsResponse{}, err
	}
	return protocol.EventsResponse{
		Events:         evs,
		LatestSeq:      latest,
		MinRetainedSeq: minRet,
		HasMore:        hasMore,
		ResyncRequired: resync,
	}, nil
}

// PruneEvents removes old persisted events keeping the latest keepLast entries.
func (h *Hub) PruneEvents(ctx context.Context, keepLast int) (int64, error) {
	return h.store.PruneEvents(ctx, keepLast)
}

// Timeline returns structured conversation history for a session.
func (h *Hub) Timeline(ctx context.Context, sessionID, beforeID string, limit int) (protocol.TimelineResponse, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TimelineResponse{}, ErrSessionNotFound
		}
		return protocol.TimelineResponse{}, err
	}
	h.hydrateSessionHistory(ctx, sess, false)
	items, hasMore, err := h.store.ListTimelineItems(ctx, sessionID, beforeID, limit)
	if err != nil {
		return protocol.TimelineResponse{}, err
	}
	for i := range items {
		switch items[i].Type {
		case protocol.TimelineQuestion:
			if items[i].Question != nil && items[i].Question.AskID != "" {
				if latest, qerr := h.store.GetQuestion(ctx, items[i].Question.AskID); qerr == nil {
					cp := latest
					items[i].Question = &cp
				}
			}
		case protocol.TimelineApproval:
			if items[i].Approval != nil && items[i].Approval.PermID != "" {
				if latest, aerr := h.store.GetApproval(ctx, items[i].Approval.PermID); aerr == nil {
					cp := latest
					items[i].Approval = &cp
				}
			}
		}
	}
	return protocol.TimelineResponse{
		SessionID: sessionID,
		Items:     items,
		HasMore:   hasMore,
	}, nil
}

// CreateSession launches (or registers in M1) a new coding agent session.
func (h *Hub) CreateSession(ctx context.Context, req protocol.CreateSessionRequest) (protocol.AgentSession, error) {
	machineID := strings.TrimSpace(req.MachineID)
	if machineID == "" {
		machineID = h.machineID
	}

	var matchedPreset protocol.LaunchPreset
	hasPreset := false
	if strings.TrimSpace(req.LaunchPresetID) != "" {
		matchedPreset, hasPreset = h.findLaunchPreset(req.LaunchPresetID, machineID)
		if hasPreset && req.Provider == "" {
			req.Provider = matchedPreset.Provider
		}
	}
	if !protocol.ValidProvider(req.Provider) {
		return protocol.AgentSession{}, fmt.Errorf("%w: unsupported provider %q", ErrBadRequest, req.Provider)
	}
	launchCmd := strings.TrimSpace(req.Command)
	if launchCmd == "" && hasPreset {
		launchCmd = strings.TrimSpace(matchedPreset.Command)
	}
	if launchCmd == "" {
		launchCmd = providerLaunchCmd(req.Provider)
	}
	paneID := strings.TrimSpace(req.PaneID)
	cwd := strings.TrimSpace(req.Cwd)

	var bareCoord string
	if paneID != "" {
		h.mu.RLock()
		bp, hasBare := h.barePanes[machineID+":"+paneID]
		h.mu.RUnlock()
		if hasBare {
			bareCoord = bp.PaneCoord
			if cwd == "" && strings.TrimSpace(bp.Cwd) != "" {
				cwd = strings.TrimSpace(bp.Cwd)
			}
		}
		if cwd == "" {
			cwd = "~"
		}
	} else if cwd == "" {
		return protocol.AgentSession{}, fmt.Errorf("%w: cwd is required", ErrBadRequest)
	}

	reqTitle := strings.TrimSpace(req.Title)
	short := filepath.Base(strings.TrimRight(cwd, "/"))
	if short == "" || short == "." || short == "/" || short == "~" {
		if reqTitle != "" {
			short = reqTitle
		} else {
			short = string(req.Provider)
		}
	}
	title := reqTitle
	if title == "" {
		title = short
	}

	h.mu.RLock()
	pdef := h.providers[req.Provider]
	h.mu.RUnlock()

	var modelID, modelLabel, modelShort, effort string
	if len(pdef.Models) > 0 {
		m := pdef.Models[0]
		modelID = m.ID
		modelLabel = m.Label
		modelShort = m.ShortLabel
		effort = m.DefaultEffort
	}

	ts := nowUTC()
	status := protocol.StatusIdle
	preview := "会话已就绪"
	if strings.TrimSpace(req.InitialPrompt) != "" {
		status = protocol.StatusRunning
		preview = strings.TrimSpace(req.InitialPrompt)
	}
	paneCoord := bareCoord
	if createdPane, err := h.launchLiveAgentPane(ctx, machineID, req.Provider, cwd, paneID, launchCmd); err != nil {
		return protocol.AgentSession{}, err
	} else if createdPane != nil {
		paneID = createdPane.ID
		if bareCoord == "" {
			paneCoord = fmt.Sprintf("%s:%d.%d (%s)", createdPane.Session, createdPane.Window, createdPane.Index, createdPane.ID)
		}
	}
	if paneID == "" {
		paneID = fmt.Sprintf("%%%d", h.nextEntitySeq.Add(1)+20)
	}
	if paneCoord == "" {
		paneCoord = fmt.Sprintf("work:0.0 (%s)", paneID)
	}

	sessID := ""
	if paneID != "" {
		sessID = h.findSessionByMachinePane(ctx, machineID, paneID)
	}
	if sessID == "" {
		sessID = h.nextID("sess")
	}

	sess := protocol.AgentSession{
		ID:          sessID,
		Title:       title,
		ShortTitle:  short,
		TaskTitle:   reqTitle,
		Provider:    req.Provider,
		MachineID:   machineID,
		Branch:      "main",
		PaneID:      paneID,
		PaneCoord:   paneCoord,
		Cwd:         cwd,
		ModelID:     modelID,
		ModelLabel:  modelLabel,
		ModelShort:  modelShort,
		Effort:      effort,
		CtxPct:      0,
		QuotaText:   "5h 100%",
		QuotaPct:    100,
		Quotas:      []protocol.QuotaWindow{},
		Status:      status,
		Attached:    true,
		Pinned:      false,
		Preview:     preview,
		UnreadCount: 0,
		UpdatedAt:   ts,
		QueuePaused: false,
		Queue:       []protocol.QueuedPrompt{},
	}
	h.populateSessionCapabilities(&sess)

	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.AgentSession{}, err
	}
	if paneID != "" {
		h.mu.Lock()
		delete(h.barePanes, machineID+":"+paneID)
		h.mu.Unlock()
	}

	if strings.TrimSpace(req.InitialPrompt) != "" {
		initPrompt := strings.TrimSpace(req.InitialPrompt)
		_ = h.injectLivePrompt(ctx, sess, initPrompt, protocol.DeliveryAuto)
		h.recordInjectedEcho(sess.ID, initPrompt)
		item := protocol.TimelineItem{
			ID:     h.nextID("tl"),
			Type:   protocol.TimelineUser,
			TS:     ts,
			Text:   initPrompt,
			Origin: "iphone",
		}
		if err := h.store.AppendTimelineItem(ctx, sess.ID, item); err != nil {
			return protocol.AgentSession{}, err
		}
		_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": item})
	}

	_, err := h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	return sess, err
}

// PatchSession updates UI and tracking metadata (attached, title, shortTitle, taskTitle, pinned, muted, unreadCount).
func (h *Hub) PatchSession(ctx context.Context, sessionID string, req protocol.PatchSessionRequest) (protocol.AgentSession, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentSession{}, ErrSessionNotFound
		}
		return protocol.AgentSession{}, err
	}
	wasAttached := sess.Attached
	if req.Attached != nil {
		sess.Attached = *req.Attached
		if wasAttached && !sess.Attached {
			sess.UnreadCount = 0
		}
	}
	if req.Pinned != nil {
		sess.Pinned = *req.Pinned
	}
	if req.Muted != nil {
		sess.Muted = *req.Muted
	}
	if req.UnreadCount != nil && *req.UnreadCount >= 0 {
		sess.UnreadCount = *req.UnreadCount
	}
	if req.ShortTitle != nil {
		if st := strings.TrimSpace(*req.ShortTitle); st != "" {
			sess.ShortTitle = st
		}
	}
	if req.TaskTitle != nil {
		sess.TaskTitle = strings.TrimSpace(*req.TaskTitle)
	}
	if req.Title != nil {
		if t := strings.TrimSpace(*req.Title); t != "" {
			sess.Title = t
		}
	} else if req.TaskTitle != nil || req.ShortTitle != nil {
		if sess.ShortTitle != "" && sess.TaskTitle != "" {
			sess.Title = sess.ShortTitle + " · " + sess.TaskTitle
		} else if sess.TaskTitle != "" {
			sess.Title = sess.TaskTitle
		} else if sess.ShortTitle != "" {
			sess.Title = sess.ShortTitle
		}
	}
	sess.UpdatedAt = nowUTC()
	h.populateSessionCapabilities(&sess)
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.AgentSession{}, err
	}
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	if err == nil && wasAttached != sess.Attached {
		h.refreshAttachedTargets(ctx, sess)
		if !wasAttached && sess.Attached {
			h.hydrateSessionHistory(ctx, sess, true)
		}
	}
	return sess, err
}

// DeleteSession terminates and removes a session.
func (h *Hub) DeleteSession(ctx context.Context, sessionID string) error {
	sess, getErr := h.store.GetSession(ctx, sessionID)
	if err := h.store.DeleteSession(ctx, sessionID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	h.mu.Lock()
	delete(h.liveMeta, sessionID)
	delete(h.historyHydrated, sessionID)
	delete(h.historyEmptyAt, sessionID)
	delete(h.recentInjected, sessionID)
	delete(h.liveActivity, sessionID)
	delete(h.termResized, sessionID)
	delete(h.idleScreenStreak, sessionID)
	delete(h.turnDiffs, sessionID)
	delete(h.bgTrackers, sessionID)
	delete(h.bgHydrated, sessionID)
	h.mu.Unlock()
	h.clearAutoDrainGuard(sessionID)
	if getErr == nil {
		h.killLiveSessionPane(ctx, sess)
	}
	_, err := h.emit(ctx, protocol.EventSessionRemove, sessionID, map[string]any{"sessionId": sessionID})
	return err
}

// SendPrompt dispatches or enqueues a user prompt according to DeliveryMode.
func (h *Hub) SendPrompt(ctx context.Context, sessionID string, req protocol.PromptRequest) (protocol.PromptResponse, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return protocol.PromptResponse{}, fmt.Errorf("%w: text is required", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.PromptResponse{}, ErrSessionNotFound
		}
		return protocol.PromptResponse{}, err
	}
	h.populateSessionCapabilities(&sess)

	delivery := req.Delivery
	if delivery == "" {
		delivery = protocol.DeliveryAuto
	}
	origin := strings.TrimSpace(req.Origin)
	if origin == "" {
		origin = "iphone"
	}

	ts := nowUTC()
	shouldQueue := delivery == protocol.DeliveryQueue || (delivery == protocol.DeliveryAuto && sess.Status == protocol.StatusRunning)
	if shouldQueue {
		h.queueMu.Lock()
		if latest, lerr := h.store.GetSession(ctx, sessionID); lerr == nil {
			sess = latest
			h.populateSessionCapabilities(&sess)
		}
		qp := protocol.QueuedPrompt{
			ID:        h.nextID("q"),
			Text:      text,
			CreatedAt: ts,
		}
		sess.Queue = append(sess.Queue, qp)
		sess.UpdatedAt = ts
		upsertErr := h.store.UpsertSession(ctx, sess)
		h.queueMu.Unlock()
		if upsertErr != nil {
			return protocol.PromptResponse{}, upsertErr
		}
		if _, err := h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess}); err != nil {
			return protocol.PromptResponse{}, err
		}
		return protocol.PromptResponse{
			Session:         sess,
			QueuedItem:      &qp,
			DeliveryApplied: "queued",
		}, nil
	}

	applied := "sent"
	switch delivery {
	case protocol.DeliveryCutIn:
		applied = "cut_in"
	case protocol.DeliveryInterrupt:
		applied = "interrupted"
	case protocol.DeliveryAuto:
		applied = "sent"
	default:
		return protocol.PromptResponse{}, fmt.Errorf("%w: invalid delivery mode %q", ErrBadRequest, delivery)
	}

	if err := h.injectLivePrompt(ctx, sess, text, delivery); err != nil {
		return protocol.PromptResponse{}, err
	}
	h.recordInjectedEcho(sess.ID, text)
	h.resetTurnDiff(sess.ID)

	item := protocol.TimelineItem{
		ID:     h.nextID("tl"),
		Type:   protocol.TimelineUser,
		TS:     ts,
		Text:   text,
		Origin: origin,
	}
	if err := h.store.AppendTimelineItem(ctx, sess.ID, item); err != nil {
		return protocol.PromptResponse{}, err
	}
	sess.Status = protocol.StatusRunning
	sess.Preview = text
	sess.UpdatedAt = ts
	h.resetIdleScreenStreak(sess.ID)
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.PromptResponse{}, err
	}

	_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": item})
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
	h.mu.RLock()
	meta := h.liveMeta[sess.ID]
	hasLive := h.liveMux != nil || h.cluster != nil
	h.mu.RUnlock()
	if hasLive && (meta.transcriptPath == "" || meta.transcriptFallback) {
		go h.pollForNewTranscript(sess.ID, sess.MachineID, meta.transcriptPath)
	}
	return protocol.PromptResponse{
		Session:         sess,
		QueuedItem:      nil,
		DeliveryApplied: applied,
	}, err
}

func (h *Hub) sendNowCapability(p protocol.ProviderID) provider.SendNowInfo {
	h.mu.RLock()
	reg := h.registry
	h.mu.RUnlock()
	if reg != nil {
		if prov := reg.Get(p); prov != nil {
			info := prov.SendNowCapability(nil)
			if info.Label == "" {
				info.Label = "立即发送"
			}
			return info
		}
	}
	if p == protocol.ProviderAgy {
		return provider.SendNowInfo{
			SupportsTrigger: true,
			TriggerKeys:     []string{"M-m"},
			Label:           "立即发送",
		}
	}
	return provider.SendNowInfo{
		SupportsTrigger: false,
		Label:           "立即发送",
	}
}

func (h *Hub) populateSessionCapabilities(sess *protocol.AgentSession) {
	if sess == nil {
		return
	}
	h.mu.RLock()
	meta, ok := h.liveMeta[sess.ID]
	if tracker := h.bgTrackers[sess.ID]; tracker != nil {
		sess.BackgroundTasks = tracker.Items()
	}
	h.mu.RUnlock()
	if ok && meta.supportsSendNow != nil {
		sess.SupportsSendNow = *meta.supportsSendNow
		return
	}
	sess.SupportsSendNow = h.sendNowCapability(sess.Provider).SupportsTrigger
}

// SendNow provides a cross-provider semantic "立即发送" operation:
//   - If req.Text is non-empty: immediately cuts in and injects the text via provider-compatible FormatInput(immediate=true).
//   - Else if req.QueueItemID is specified or session.Queue is non-empty: pops that queued prompt (or queue head) and cuts it in immediately.
//   - Else: triggers the provider's native text-less immediate-send shortcut (e.g. agy Alt+M / M-m) when supported.
func (h *Hub) SendNow(ctx context.Context, sessionID string, req protocol.SendNowRequest) (protocol.SendNowResponse, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SendNowResponse{}, ErrSessionNotFound
		}
		return protocol.SendNowResponse{}, err
	}
	h.populateSessionCapabilities(&sess)

	text := strings.TrimSpace(req.Text)
	qid := strings.TrimSpace(req.QueueItemID)
	origin := strings.TrimSpace(req.Origin)
	if origin == "" {
		origin = "iphone"
	}
	ts := nowUTC()

	// Case A: explicit text -> immediate cut-in across all providers.
	if text != "" {
		if err := h.injectLivePrompt(ctx, sess, text, protocol.DeliveryCutIn); err != nil {
			return protocol.SendNowResponse{}, err
		}
		h.recordInjectedEcho(sess.ID, text)

		item := protocol.TimelineItem{
			ID:     h.nextID("tl"),
			Type:   protocol.TimelineUser,
			TS:     ts,
			Text:   text,
			Origin: origin,
		}
		if err := h.store.AppendTimelineItem(ctx, sess.ID, item); err != nil {
			return protocol.SendNowResponse{}, err
		}
		sess.Status = protocol.StatusRunning
		sess.Preview = text
		sess.UpdatedAt = ts
		if err := h.store.UpsertSession(ctx, sess); err != nil {
			return protocol.SendNowResponse{}, err
		}
		_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": item})
		_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		return protocol.SendNowResponse{
			OK:      true,
			Mode:    "cut_in_text",
			Session: sess,
			Item:    &item,
		}, err
	}

	// Case B: specific queued item or non-empty server queue -> pop and cut-in immediately.
	if qid != "" || len(sess.Queue) > 0 {
		h.queueMu.Lock()
		if latest, lerr := h.store.GetSession(ctx, sessionID); lerr == nil {
			sess = latest
			h.populateSessionCapabilities(&sess)
		}
		idx := 0
		if qid != "" {
			idx = -1
			for i, q := range sess.Queue {
				if q.ID == qid {
					idx = i
					break
				}
			}
			if idx < 0 {
				h.queueMu.Unlock()
				return protocol.SendNowResponse{}, ErrQueueItemNotFound
			}
		} else if len(sess.Queue) == 0 {
			h.queueMu.Unlock()
			return protocol.SendNowResponse{}, ErrQueueItemNotFound
		}
		target := sess.Queue[idx]
		if err := h.injectLivePrompt(ctx, sess, target.Text, protocol.DeliveryCutIn); err != nil {
			h.queueMu.Unlock()
			return protocol.SendNowResponse{}, err
		}
		h.recordInjectedEcho(sess.ID, target.Text)
		sess.Queue = append(sess.Queue[:idx], sess.Queue[idx+1:]...)

		tl := protocol.TimelineItem{
			ID:     h.nextID("tl"),
			Type:   protocol.TimelineUser,
			TS:     ts,
			Text:   target.Text,
			Origin: "queue",
		}
		if err := h.store.AppendTimelineItem(ctx, sess.ID, tl); err != nil {
			h.queueMu.Unlock()
			return protocol.SendNowResponse{}, err
		}
		sess.Status = protocol.StatusRunning
		sess.Preview = target.Text
		sess.UpdatedAt = ts
		upsertErr := h.store.UpsertSession(ctx, sess)
		h.queueMu.Unlock()
		if upsertErr != nil {
			return protocol.SendNowResponse{}, upsertErr
		}
		_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": tl})
		_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		return protocol.SendNowResponse{
			OK:                  true,
			Mode:                "cut_in_queue",
			Session:             sess,
			Item:                &tl,
			ConsumedQueueItemID: target.ID,
		}, err
	}

	// Case C: textless + empty server queue -> provider native trigger (e.g. agy Alt+M).
	h.mu.RLock()
	cl := h.cluster
	liveMux := h.liveMux
	h.mu.RUnlock()

	if !h.isLocalMachine(sess.MachineID) && cl != nil {
		if !cl.IsOnline(sess.MachineID) {
			return protocol.SendNowResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, sess.MachineID)
		}
		var res cluster.SendNowTriggerResult
		if err := cl.CallRPC(ctx, sess.MachineID, "sendNowTrigger", cluster.SendNowTriggerParams{
			PaneID:     sess.PaneID,
			ProviderID: sess.Provider,
		}, &res); err != nil {
			return protocol.SendNowResponse{}, err
		}
		if !res.Supported {
			return protocol.SendNowResponse{}, fmt.Errorf("%w: no queued prompt and provider %s does not support textless send-now trigger", ErrConflict, sess.Provider)
		}
		if len(res.Keys) > 0 {
			h.BroadcastTerminalFrame(sessionID, fmt.Sprintf("[%s]\n", strings.Join(res.Keys, " ")), 80, 24)
		}
		return protocol.SendNowResponse{
			OK:      true,
			Mode:    "native_trigger",
			Session: sess,
			Item:    nil,
		}, nil
	}

	capInfo := h.sendNowCapability(sess.Provider)
	if !capInfo.SupportsTrigger || len(capInfo.TriggerKeys) == 0 {
		return protocol.SendNowResponse{}, fmt.Errorf("%w: no queued prompt and provider %s does not support textless send-now trigger", ErrConflict, sess.Provider)
	}
	if liveMux != nil {
		if err := h.injectLiveKeys(ctx, sess, capInfo.TriggerKeys, ""); err != nil {
			return protocol.SendNowResponse{}, err
		}
	}
	h.BroadcastTerminalFrame(sessionID, fmt.Sprintf("[%s]\n", strings.Join(capInfo.TriggerKeys, " ")), 80, 24)
	return protocol.SendNowResponse{
		OK:      true,
		Mode:    "native_trigger",
		Session: sess,
		Item:    nil,
	}, nil
}

func (h *Hub) clearAutoDrainGuard(sessionID string) {
	h.queueMu.Lock()
	delete(h.lastAutoDrainAt, sessionID)
	h.queueMu.Unlock()
}

// ControlQueue handles queue-level actions: pause | resume | clear.
func (h *Hub) ControlQueue(ctx context.Context, sessionID, action string) (protocol.AgentSession, error) {
	h.queueMu.Lock()
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		h.queueMu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentSession{}, ErrSessionNotFound
		}
		return protocol.AgentSession{}, err
	}
	switch action {
	case "pause":
		sess.QueuePaused = true
	case "resume":
		sess.QueuePaused = false
	case "clear":
		sess.Queue = []protocol.QueuedPrompt{}
	default:
		h.queueMu.Unlock()
		return protocol.AgentSession{}, fmt.Errorf("%w: unsupported queue action %q", ErrBadRequest, action)
	}
	sess.UpdatedAt = nowUTC()
	h.populateSessionCapabilities(&sess)
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		h.queueMu.Unlock()
		return protocol.AgentSession{}, err
	}
	h.queueMu.Unlock()
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	if err != nil {
		return sess, err
	}
	if action == "resume" {
		drained, updated, drainErr := h.drainNextQueuedIfIdle(ctx, sess.ID, true)
		if drainErr != nil {
			log.Printf("queue resume autodrain failed: session=%s err=%v", sess.ID, drainErr)
			return sess, nil
		}
		if drained {
			return updated, nil
		}
	}
	return sess, nil
}

// ActOnQueueItem executes promote | cut_in | interrupt on a specific queued item.
func (h *Hub) ActOnQueueItem(ctx context.Context, sessionID, qid, action string) (protocol.AgentSession, error) {
	h.queueMu.Lock()
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		h.queueMu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentSession{}, ErrSessionNotFound
		}
		return protocol.AgentSession{}, err
	}
	h.populateSessionCapabilities(&sess)
	idx := -1
	for i, item := range sess.Queue {
		if item.ID == qid {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.queueMu.Unlock()
		return protocol.AgentSession{}, ErrQueueItemNotFound
	}
	target := sess.Queue[idx]
	ts := nowUTC()
	var emittedTL *protocol.TimelineItem

	switch action {
	case "promote":
		if idx > 0 {
			sess.Queue = append([]protocol.QueuedPrompt{target}, append(sess.Queue[:idx], sess.Queue[idx+1:]...)...)
		}
	case "cut_in", "interrupt":
		deliv := protocol.DeliveryCutIn
		if action == "interrupt" {
			deliv = protocol.DeliveryInterrupt
		}
		if err := h.injectLivePrompt(ctx, sess, target.Text, deliv); err != nil {
			h.queueMu.Unlock()
			return protocol.AgentSession{}, err
		}
		h.recordInjectedEcho(sess.ID, target.Text)
		sess.Queue = append(sess.Queue[:idx], sess.Queue[idx+1:]...)
		tl := protocol.TimelineItem{
			ID:     h.nextID("tl"),
			Type:   protocol.TimelineUser,
			TS:     ts,
			Text:   target.Text,
			Origin: "queue",
		}
		if err := h.store.AppendTimelineItem(ctx, sess.ID, tl); err != nil {
			h.queueMu.Unlock()
			return protocol.AgentSession{}, err
		}
		sess.Status = protocol.StatusRunning
		sess.Preview = target.Text
		emittedTL = &tl
	default:
		h.queueMu.Unlock()
		return protocol.AgentSession{}, fmt.Errorf("%w: unsupported queue item action %q", ErrBadRequest, action)
	}

	sess.UpdatedAt = ts
	upsertErr := h.store.UpsertSession(ctx, sess)
	h.queueMu.Unlock()
	if upsertErr != nil {
		return protocol.AgentSession{}, upsertErr
	}
	if emittedTL != nil {
		_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": *emittedTL})
	}
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	return sess, err
}

// DeleteQueueItem removes one prompt from a session's queue.
func (h *Hub) DeleteQueueItem(ctx context.Context, sessionID, qid string) (protocol.AgentSession, error) {
	h.queueMu.Lock()
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		h.queueMu.Unlock()
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentSession{}, ErrSessionNotFound
		}
		return protocol.AgentSession{}, err
	}
	idx := -1
	for i, item := range sess.Queue {
		if item.ID == qid {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.queueMu.Unlock()
		return protocol.AgentSession{}, ErrQueueItemNotFound
	}
	sess.Queue = append(sess.Queue[:idx], sess.Queue[idx+1:]...)
	sess.UpdatedAt = nowUTC()
	h.populateSessionCapabilities(&sess)
	upsertErr := h.store.UpsertSession(ctx, sess)
	h.queueMu.Unlock()
	if upsertErr != nil {
		return protocol.AgentSession{}, upsertErr
	}
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	return sess, err
}

// ResolveApproval records an allow/deny decision for a pending command approval.
func (h *Hub) ResolveApproval(ctx context.Context, sessionID string, req protocol.ApproveRequest) (protocol.ApproveResponse, error) {
	if req.Decision != "allow" && req.Decision != "deny" {
		return protocol.ApproveResponse{}, fmt.Errorf("%w: decision must be allow or deny", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ApproveResponse{}, ErrSessionNotFound
		}
		return protocol.ApproveResponse{}, err
	}
	ap, err := h.store.GetApproval(ctx, req.PermID)
	if err != nil || ap.SessionID != sessionID {
		return protocol.ApproveResponse{}, ErrApprovalNotFound
	}
	if ap.Status != protocol.ApprovalPending {
		return protocol.ApproveResponse{}, fmt.Errorf("%w: approval %s already %s", ErrConflict, ap.PermID, ap.Status)
	}

	if req.Decision == "allow" {
		_ = h.injectLiveKeys(ctx, sess, []string{"Enter"}, "")
	} else {
		_ = h.injectLiveKeys(ctx, sess, []string{"Escape"}, "")
	}

	ts := nowUTC()
	ap.ResolvedAt = &ts
	if req.Decision == "allow" {
		ap.Status = protocol.ApprovalApproved
		sess.Status = protocol.StatusRunning
		sess.Preview = "已允许执行：" + ap.Command
	} else {
		ap.Status = protocol.ApprovalDenied
		sess.Status = protocol.StatusIdle
		sess.Preview = "已拒绝执行：" + ap.Command
	}
	sess.UnreadCount = 0
	sess.UpdatedAt = ts
	h.populateSessionCapabilities(&sess)

	if err := h.store.UpsertApproval(ctx, ap); err != nil {
		return protocol.ApproveResponse{}, err
	}
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.ApproveResponse{}, err
	}

	_, _ = h.emit(ctx, protocol.EventApprovalResolved, sess.ID, map[string]any{"approval": ap})
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
	return protocol.ApproveResponse{Approval: ap, Session: sess}, err
}

// SubmitAnswer records answers (or cancellation) for a pending multi-choice question.
func (h *Hub) SubmitAnswer(ctx context.Context, sessionID string, req protocol.AnswerRequest) (protocol.AnswerResponse, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AnswerResponse{}, ErrSessionNotFound
		}
		return protocol.AnswerResponse{}, err
	}
	q, err := h.store.GetQuestion(ctx, req.AskID)
	if err != nil || q.SessionID != sessionID {
		return protocol.AnswerResponse{}, ErrQuestionNotFound
	}
	if q.Status != protocol.QuestionPending {
		return protocol.AnswerResponse{}, fmt.Errorf("%w: question %s already %s", ErrConflict, q.AskID, q.Status)
	}
	if req.Cancel {
		escCount := 1
		if prov := h.getProvider(sess.Provider); prov != nil {
			escCount = prov.DismissQuestionEscCount(len(q.Questions))
		}
		keys := make([]string, escCount)
		for i := range keys {
			keys[i] = "Escape"
		}
		_ = h.injectLiveKeys(ctx, sess, keys, "")
	} else if h.hasLiveTarget() && sess.PaneID != "" {
		h.deliverQuestionAnswer(ctx, sess, q, req.Answers)
	}

	ts := nowUTC()
	q.ResolvedAt = &ts
	if req.Cancel {
		q.Status = protocol.QuestionCancelled
		sess.Status = protocol.StatusIdle
		sess.Preview = "已取消问题作答"
	} else {
		q.Status = protocol.QuestionSubmitted
		q.Answers = req.Answers
		sess.Status = protocol.StatusRunning
		sess.Preview = "已提交方案选择，继续执行中"
		h.resetIdleScreenStreak(sess.ID)
	}
	sess.UnreadCount = 0
	sess.UpdatedAt = ts
	h.populateSessionCapabilities(&sess)

	if err := h.store.UpsertQuestion(ctx, q); err != nil {
		return protocol.AnswerResponse{}, err
	}
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.AnswerResponse{}, err
	}

	_, _ = h.emit(ctx, protocol.EventQuestionResolved, sess.ID, map[string]any{"question": q})
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
	return protocol.AnswerResponse{Question: q, Session: sess}, err
}

func formatQuestionAnswerText(q protocol.PendingQuestion, answers map[string]protocol.QuestionAnswer) string {
	if len(answers) == 0 {
		return ""
	}
	flatten := func(s string) string {
		s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"))
		lines := strings.Split(s, "\n")
		out := make([]string, 0, len(lines))
		for _, l := range lines {
			if t := strings.TrimSpace(l); t != "" {
				out = append(out, t)
			}
		}
		return strings.Join(out, "；")
	}

	parts := make([]string, 0, len(q.Questions))
	onlyCustom := make([]string, 0, len(q.Questions))
	for i, pq := range q.Questions {
		ans, ok := answers[pq.ID]
		if !ok {
			continue
		}
		optMap := make(map[string]string, len(pq.Options))
		for _, o := range pq.Options {
			optMap[o.ID] = o.Label
		}
		chosen := make([]string, 0, len(ans.SelectedIDs))
		for _, id := range ans.SelectedIDs {
			if lbl, found := optMap[id]; found && strings.TrimSpace(lbl) != "" {
				chosen = append(chosen, strings.TrimSpace(lbl))
			} else if strings.TrimSpace(id) != "" {
				chosen = append(chosen, strings.TrimSpace(id))
			}
		}
		custom := flatten(ans.CustomText)
		switch {
		case len(chosen) > 0 && custom != "":
			parts = append(parts, fmt.Sprintf("%d) %s → %s（补充：%s）", i+1, pq.Question, strings.Join(chosen, "、"), custom))
		case len(chosen) > 0:
			parts = append(parts, fmt.Sprintf("%d) %s → %s", i+1, pq.Question, strings.Join(chosen, "、")))
		case custom != "":
			onlyCustom = append(onlyCustom, custom)
			parts = append(parts, fmt.Sprintf("%d) %s → %s", i+1, pq.Question, custom))
		}
	}
	if len(parts) == 0 {
		// Fallback for answers keyed outside q.Questions.
		for _, ans := range answers {
			if c := flatten(ans.CustomText); c != "" {
				onlyCustom = append(onlyCustom, c)
			} else if len(ans.SelectedIDs) > 0 {
				parts = append(parts, strings.Join(ans.SelectedIDs, "、"))
			}
		}
	}
	if len(parts) == 0 && len(onlyCustom) > 0 {
		return "关于刚才的问题，我的回答：" + strings.Join(onlyCustom, "；")
	}
	if len(parts) == 1 && len(onlyCustom) == 1 && len(q.Questions) == 1 {
		return "关于刚才的问题，我的回答：" + onlyCustom[0]
	}
	if len(parts) == 0 {
		return ""
	}
	return "关于刚才的问题，我的选择：" + strings.Join(parts, "；")
}

// GetModels returns the model catalog and current context/quota state for a session.
func (h *Hub) GetModels(ctx context.Context, sessionID string) (protocol.ModelCatalogResponse, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.ModelCatalogResponse{}, ErrSessionNotFound
		}
		return protocol.ModelCatalogResponse{}, err
	}
	if liveCat, ok := h.inspectLiveModels(ctx, sess); ok {
		return liveCat, nil
	}
	return h.buildModelCatalog(sess), nil
}

// SwitchModel updates a session's model and/or effort level.
func (h *Hub) SwitchModel(ctx context.Context, sessionID string, req protocol.SwitchModelRequest) (protocol.SwitchModelResponse, error) {
	if strings.TrimSpace(req.ModelID) == "" && strings.TrimSpace(req.Effort) == "" {
		return protocol.SwitchModelResponse{}, fmt.Errorf("%w: modelId or effort is required", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.SwitchModelResponse{}, ErrSessionNotFound
		}
		return protocol.SwitchModelResponse{}, err
	}

	h.mu.RLock()
	pdef := h.providers[sess.Provider]
	h.mu.RUnlock()

	if req.ModelID != "" {
		var matched *protocol.ModelOption
		for i := range pdef.Models {
			if pdef.Models[i].ID == req.ModelID {
				matched = &pdef.Models[i]
				break
			}
		}
		if matched == nil {
			return protocol.SwitchModelResponse{}, fmt.Errorf("%w: unknown modelId %q for provider %s", ErrBadRequest, req.ModelID, sess.Provider)
		}
		sess.ModelID = matched.ID
		sess.ModelLabel = matched.Label
		sess.ModelShort = matched.ShortLabel
		if req.Effort == "" {
			if len(matched.Efforts) == 0 {
				sess.Effort = ""
			} else if !slices.Contains(matched.Efforts, sess.Effort) {
				sess.Effort = matched.DefaultEffort
			}
		}
	}
	if req.Effort != "" {
		sess.Effort = req.Effort
	}
	sess.UpdatedAt = nowUTC()
	h.populateSessionCapabilities(&sess)

	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.SwitchModelResponse{}, err
	}
	h.injectLiveModelSwitch(ctx, sess, req.ModelID, req.Effort)
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	return protocol.SwitchModelResponse{
		Session: sess,
		Catalog: h.buildModelCatalog(sess),
	}, err
}

func (h *Hub) buildModelCatalog(sess protocol.AgentSession) protocol.ModelCatalogResponse {
	h.mu.RLock()
	pdef := h.providers[sess.Provider]
	h.mu.RUnlock()

	models := make([]protocol.ModelOption, len(pdef.Models))
	copy(models, pdef.Models)
	quotas := make([]protocol.QuotaWindow, len(sess.Quotas))
	copy(quotas, sess.Quotas)
	return protocol.ModelCatalogResponse{
		SessionID:            sess.ID,
		Provider:             sess.Provider,
		CurrentModelID:       sess.ModelID,
		CurrentModelLabel:    sess.ModelLabel,
		CurrentEffort:        sess.Effort,
		CtxPct:               sess.CtxPct,
		QuotaText:            sess.QuotaText,
		QuotaPct:             sess.QuotaPct,
		Quotas:               quotas,
		SupportsModelSwitch:  len(models) > 0,
		SupportsEffortSwitch: true,
		Models:               models,
	}
}

// GetCommands returns slash commands and terminal shortcut keys for a session's provider.
func (h *Hub) GetCommands(ctx context.Context, sessionID string) (protocol.CommandsResponse, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.CommandsResponse{}, ErrSessionNotFound
		}
		return protocol.CommandsResponse{}, err
	}
	if liveCmds, ok := h.discoverLiveCommands(ctx, sess); ok {
		return liveCmds, nil
	}
	h.mu.RLock()
	pdef := h.providers[sess.Provider]
	h.mu.RUnlock()

	cmds := make([]protocol.SlashCommand, len(pdef.Commands))
	copy(cmds, pdef.Commands)
	keys := make([]string, len(pdef.Keys))
	copy(keys, pdef.Keys)

	capInfo := h.sendNowCapability(sess.Provider)
	return protocol.CommandsResponse{
		SessionID:       sess.ID,
		Provider:        sess.Provider,
		Commands:        cmds,
		Keys:            keys,
		SupportsSendNow: capInfo.SupportsTrigger,
		SendNowLabel:    capInfo.Label,
	}, nil
}

// SendKeys injects keys or literal terminal text into a session's pane (simulated in M1).
func (h *Hub) SendKeys(ctx context.Context, sessionID string, req protocol.SendKeysRequest) error {
	if len(req.Keys) == 0 && req.Text == "" {
		return fmt.Errorf("%w: keys or text is required", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}

	if err := h.injectLiveKeys(ctx, sess, req.Keys, req.Text); err != nil {
		return err
	}

	// Simulate Escape / Ctrl+C interrupting a running session in M1 demo mode.
	interrupted := false
	for _, k := range req.Keys {
		lower := strings.ToLower(strings.TrimSpace(k))
		if lower == "esc" || lower == "escape" || lower == "ctrl+c" || lower == "c-c" {
			interrupted = true
			break
		}
	}
	if interrupted && sess.Status == protocol.StatusRunning {
		sess.Status = protocol.StatusIdle
		sess.Preview = "已中断当前操作"
		sess.UpdatedAt = nowUTC()
		if err := h.store.UpsertSession(ctx, sess); err != nil {
			return err
		}
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	}

	// Only echo synthetic terminal frames in demo/non-live mode; live tmux -C streams real PTY echo.
	h.mu.RLock()
	isLive := h.liveMux != nil || h.cluster != nil
	h.mu.RUnlock()
	if !isLive {
		var echo string
		if req.Text != "" {
			echo = req.Text
		} else {
			echo = fmt.Sprintf("[%s]\n", strings.Join(req.Keys, " "))
		}
		h.BroadcastTerminalFrame(sessionID, echo, 80, 24)
	}
	return nil
}

// SendTerminalRawInput forwards raw VT100/xterm PTY bytes directly to a session's tmux pane without Enter.
func (h *Hub) SendTerminalRawInput(ctx context.Context, sessionID string, raw []byte) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: raw input data is required", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	h.mu.RLock()
	isLive := h.liveMux != nil || h.cluster != nil
	h.mu.RUnlock()
	if !isLive {
		// Demo mode: echo raw bytes back to active terminal viewers.
		h.BroadcastTerminalBytes(sessionID, raw, 80, 24, false)
		return nil
	}
	return h.injectLiveRawInput(ctx, sess, raw)
}

// ResizeTerminal explicitly resizes a session's tmux pane and pushes a fresh VT100 snapshot.
func (h *Hub) ResizeTerminal(ctx context.Context, sessionID string, cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("%w: cols and rows must be positive", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrSessionNotFound
		}
		return err
	}
	h.mu.Lock()
	h.termResizeGen[sessionID]++
	gen := h.termResizeGen[sessionID]
	h.mu.Unlock()

	if err := h.resizeLiveTerminal(ctx, sess, cols, rows); err != nil {
		return err
	}
	h.mu.Lock()
	h.termResized[sessionID] = true
	h.mu.Unlock()
	go func() {
		// Brief grace window so TUI apps handle SIGWINCH and repaint before we capture.
		time.Sleep(120 * time.Millisecond)
		h.mu.RLock()
		superseded := h.termResizeGen[sessionID] != gen
		h.mu.RUnlock()
		if superseded {
			return
		}
		snapCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if frame, ok := h.captureLiveTerminalSnapshot(snapCtx, sessionID); ok && len(frame.Data) > 0 {
			h.mu.RLock()
			superseded = h.termResizeGen[sessionID] != gen
			prev := h.lastTermSnap[sessionID]
			h.mu.RUnlock()
			if superseded {
				return
			}
			if prev.cols == frame.Cols && prev.rows == frame.Rows && time.Since(prev.at) < 220*time.Millisecond {
				return
			}
			h.BroadcastTerminalBytes(sessionID, frame.Data, frame.Cols, frame.Rows, true)
		}
	}()
	return nil
}

// GetDiff returns structured git diff files for a session.
func (h *Hub) GetDiff(ctx context.Context, sessionID string) (protocol.DiffResponse, error) {
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.DiffResponse{}, ErrSessionNotFound
		}
		return protocol.DiffResponse{}, err
	}

	h.mu.RLock()
	files := h.diffs[sessionID]
	cl := h.cluster
	hasLive := h.liveMux != nil || cl != nil
	h.mu.RUnlock()

	if len(files) == 0 && hasLive && strings.TrimSpace(sess.Cwd) != "" {
		if cl != nil && sess.MachineID != "" && sess.MachineID != h.machineID && cl.IsOnline(sess.MachineID) {
			var res cluster.GetDiffResult
			if err := cl.CallRPC(ctx, sess.MachineID, "getDiff", cluster.GetDiffParams{Cwd: sess.Cwd}, &res); err == nil {
				return protocol.DiffResponse{
					SessionID: sess.ID,
					IsGitRepo: res.IsGitRepo,
					Branch:    res.Branch,
					Files:     res.Files,
					Additions: res.Additions,
					Deletions: res.Deletions,
				}, nil
			}
		} else if sess.MachineID == "" || sess.MachineID == h.machineID {
			if isRepo, branch, liveFiles, add, del, err := gitdiff.ComputeRepo(ctx, sess.Cwd); err == nil {
				return protocol.DiffResponse{
					SessionID: sess.ID,
					IsGitRepo: isRepo,
					Branch:    branch,
					Files:     liveFiles,
					Additions: add,
					Deletions: del,
				}, nil
			}
		}
	}

	if files == nil {
		files = []protocol.DiffFile{}
	}
	additions, deletions := 0, 0
	for _, f := range files {
		additions += f.Additions
		deletions += f.Deletions
	}
	return protocol.DiffResponse{
		SessionID: sess.ID,
		IsGitRepo: len(files) > 0 || strings.TrimSpace(sess.Branch) != "",
		Branch:    sess.Branch,
		Files:     files,
		Additions: additions,
		Deletions: deletions,
	}, nil
}

// GetFile returns a read-only sliced preview of a file referenced by a session (local or remote node).
func (h *Hub) GetFile(ctx context.Context, sessionID string, req filepreview.Request) (protocol.FilePreviewResponse, error) {
	if strings.TrimSpace(req.Path) == "" {
		return protocol.FilePreviewResponse{}, fmt.Errorf("%w: path is required", ErrBadRequest)
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.FilePreviewResponse{}, ErrSessionNotFound
		}
		return protocol.FilePreviewResponse{}, err
	}

	h.mu.RLock()
	cl := h.cluster
	h.mu.RUnlock()

	if sess.MachineID != "" && !h.isLocalMachine(sess.MachineID) {
		if cl == nil || !cl.IsOnline(sess.MachineID) {
			return protocol.FilePreviewResponse{}, fmt.Errorf("%w: machine %s is offline", ErrMachineOffline, sess.MachineID)
		}
		var res protocol.FilePreviewResponse
		if err := cl.CallRPC(ctx, sess.MachineID, "readFile", cluster.ReadFileParams{
			Cwd:            sess.Cwd,
			Path:           req.Path,
			StartLine:      req.StartLine,
			Limit:          req.Limit,
			HighlightStart: req.HighlightStart,
			Mode:           req.Mode,
		}, &res); err != nil {
			return protocol.FilePreviewResponse{}, err
		}
		res.SessionID = sess.ID
		return res, nil
	}

	res := filepreview.Read(ctx, sess.Cwd, req)
	res.SessionID = sess.ID
	return res, nil
}

// RegisterDevice stores or updates APNs / LiveActivity / Bark push tokens.
// Non-empty fields are merged onto any existing device record so partial updates never wipe sibling tokens.
func (h *Hub) RegisterDevice(ctx context.Context, req protocol.APNsDeviceRegistration) (protocol.APNsDeviceResponse, error) {
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	if req.DeviceID == "" {
		return protocol.APNsDeviceResponse{}, fmt.Errorf("%w: deviceId is required", ErrBadRequest)
	}
	req.APNsToken = strings.TrimSpace(req.APNsToken)
	req.Environment = strings.TrimSpace(req.Environment)
	req.LiveActivityToken = strings.TrimSpace(req.LiveActivityToken)
	req.SessionID = strings.TrimSpace(req.SessionID)
	req.BarkURL = strings.TrimSpace(req.BarkURL)

	if existing, ok, err := h.store.GetDevice(ctx, req.DeviceID); err == nil && ok {
		if req.APNsToken == "" {
			req.APNsToken = existing.APNsToken
		}
		if req.Environment == "" {
			req.Environment = existing.Environment
		}
		if req.LiveActivityToken == "" {
			req.LiveActivityToken = existing.LiveActivityToken
		}
		if req.SessionID == "" {
			req.SessionID = existing.SessionID
		}
		if req.BarkURL == "" {
			req.BarkURL = existing.BarkURL
		}
	}

	req.UpdatedAt = nowUTC()
	saved, err := h.store.UpsertDevice(ctx, req)
	if err != nil {
		return protocol.APNsDeviceResponse{}, err
	}
	return protocol.APNsDeviceResponse{
		OK:        true,
		DeviceID:  saved.DeviceID,
		UpdatedAt: saved.UpdatedAt,
	}, nil
}

// IngestHook normalizes local or remote provider hook payloads and drives real Hub state transitions.
func (h *Hub) IngestHook(ctx context.Context, raw map[string]any) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: empty hook payload", ErrBadRequest)
	}
	if handled, err := h.ingestNormalizedHook(ctx, raw); handled {
		return err
	}
	sessionID, _ := raw["sessionId"].(string)
	evType, _ := raw["type"].(string)
	if evType == "" {
		evType = protocol.EventToolStep
	}
	_, err := h.emit(ctx, evType, sessionID, raw)
	return err
}

// SubscribeEvents registers a live subscriber channel for durable hub events (anonymous device).
func (h *Hub) SubscribeEvents() (uint64, <-chan protocol.EventEnvelope, func()) {
	return h.SubscribeEventsWithDevice("")
}

// SubscribeEventsWithDevice registers a live subscriber channel associated with deviceID for per-device APNs routing.
func (h *Hub) SubscribeEventsWithDevice(deviceID string) (uint64, <-chan protocol.EventEnvelope, func()) {
	id := h.nextSubID.Add(1)
	ch := make(chan protocol.EventEnvelope, 128)
	cleanDev := strings.TrimSpace(deviceID)
	h.mu.Lock()
	h.eventSubs[id] = ch
	h.onlineClients[id] = clientPresence{deviceID: cleanDev}
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		delete(h.eventSubs, id)
		delete(h.onlineClients, id)
		h.mu.Unlock()
	}
	return id, ch, cancel
}

// SetClientFocus records which session a connected WS client is currently viewing.
func (h *Hub) SetClientFocus(subID uint64, sessionID string) {
	h.mu.Lock()
	if p, ok := h.onlineClients[subID]; ok {
		p.focusedSessionID = strings.TrimSpace(sessionID)
		h.onlineClients[subID] = p
	}
	h.mu.Unlock()
}

// SetClientState records whether a connected WS client is in foreground or background.
// Background clients keep their WS socket open for fast resume while still receiving APNs pushes.
func (h *Hub) SetClientState(subID uint64, state string) {
	bg := strings.EqualFold(strings.TrimSpace(state), "background")
	h.mu.Lock()
	if p, ok := h.onlineClients[subID]; ok {
		p.background = bg
		h.onlineClients[subID] = p
	}
	h.mu.Unlock()
}

// OnlineDeviceIDs returns the deduplicated list of foreground deviceIds with active WS connections.
func (h *Hub) OnlineDeviceIDs() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	seen := make(map[string]struct{})
	var out []string
	for _, p := range h.onlineClients {
		if p.deviceID == "" || p.background {
			continue
		}
		if _, dup := seen[p.deviceID]; !dup {
			seen[p.deviceID] = struct{}{}
			out = append(out, p.deviceID)
		}
	}
	slices.Sort(out)
	return out
}

// SubscribeTerminal registers an on-demand subscriber for a session's terminal output stream.
// Multiple clients share a single underlying tmux -C / remote terminal stream via reference counting.
func (h *Hub) SubscribeTerminal(sessionID string) (uint64, <-chan protocol.EventEnvelope, func()) {
	id := h.nextSubID.Add(1)
	ch := make(chan protocol.EventEnvelope, 256)

	h.mu.Lock()
	if h.termSubs[sessionID] == nil {
		h.termSubs[sessionID] = make(map[uint64]chan protocol.EventEnvelope)
	}
	h.termSubs[sessionID][id] = ch
	firstSubscriber := len(h.termSubs[sessionID]) == 1
	initialScreen := h.screens[sessionID]
	hasLiveRuntime := h.liveMux != nil || h.cluster != nil
	h.mu.Unlock()

	if firstSubscriber {
		h.startLiveTerminalStream(sessionID)
	} else if hasLiveRuntime {
		// Ensure secondary / reconnecting subscribers immediately receive a VT100 initial snapshot.
		go func() {
			snapCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			frame, ok := h.captureLiveTerminalSnapshot(snapCtx, sessionID)
			if !ok || len(frame.Data) == 0 {
				return
			}
			payload, err := json.Marshal(protocol.TerminalFramePayload{
				Data:       string(frame.Data),
				DataBase64: base64.StdEncoding.EncodeToString(frame.Data),
				SeqNo:      h.termFrameSeq.Add(1),
				Cols:       frame.Cols,
				Rows:       frame.Rows,
				Snapshot:   true,
			})
			if err != nil {
				return
			}
			env := protocol.EventEnvelope{
				Seq:       0,
				TS:        nowUTC(),
				Type:      protocol.EventTerminalFrame,
				SessionID: sessionID,
				Payload:   payload,
			}
			select {
			case ch <- env:
			default:
			}
		}()
	}

	// Emit an initial screen snapshot frame immediately when available (demo mode).
	if initialScreen != "" {
		vtSnap := "\x1b[0m\x1b[2J\x1b[H" + strings.ReplaceAll(strings.ReplaceAll(initialScreen, "\r\n", "\n"), "\n", "\r\n") + "\r\n"
		raw := []byte(vtSnap)
		payload, _ := json.Marshal(protocol.TerminalFramePayload{
			Data:       vtSnap,
			DataBase64: base64.StdEncoding.EncodeToString(raw),
			SeqNo:      h.termFrameSeq.Add(1),
			Cols:       80,
			Rows:       24,
			Snapshot:   true,
		})
		ch <- protocol.EventEnvelope{
			Seq:       0,
			TS:        nowUTC(),
			Type:      protocol.EventTerminalFrame,
			SessionID: sessionID,
			Payload:   payload,
		}
	}

	cancel := func() {
		stopStream := false
		h.mu.Lock()
		if subs := h.termSubs[sessionID]; subs != nil {
			delete(subs, id)
			if len(subs) == 0 {
				delete(h.termSubs, sessionID)
				stopStream = true
			}
		}
		h.mu.Unlock()
		if stopStream {
			h.stopLiveTerminalStream(sessionID)
		}
	}
	return id, ch, cancel
}

// BroadcastTerminalFrame delivers an ephemeral terminal.frame (seq == 0) only to active subscribers.
func (h *Hub) BroadcastTerminalFrame(sessionID, data string, cols, rows int) {
	h.BroadcastTerminalBytes(sessionID, []byte(data), cols, rows, false)
}

// BroadcastTerminalBytes delivers raw lossless PTY bytes as an ephemeral terminal.frame (seq == 0).
func (h *Hub) BroadcastTerminalBytes(sessionID string, raw []byte, cols, rows int, snapshot bool) {
	payload, err := json.Marshal(protocol.TerminalFramePayload{
		Data:       string(raw),
		DataBase64: base64.StdEncoding.EncodeToString(raw),
		SeqNo:      h.termFrameSeq.Add(1),
		Cols:       cols,
		Rows:       rows,
		Snapshot:   snapshot,
	})
	if err != nil {
		return
	}
	env := protocol.EventEnvelope{
		Seq:       0,
		TS:        nowUTC(),
		Type:      protocol.EventTerminalFrame,
		SessionID: sessionID,
		Payload:   payload,
	}

	if snapshot {
		h.mu.Lock()
		h.lastTermSnap[sessionID] = termSnapStamp{cols: cols, rows: rows, at: time.Now()}
		h.mu.Unlock()
	}

	h.mu.RLock()
	subs := h.termSubs[sessionID]
	for _, ch := range subs {
		select {
		case ch <- env:
		default:
			// Drop frame for slow terminal viewer rather than blocking hub.
		}
	}
	h.mu.RUnlock()
}

func (h *Hub) emit(ctx context.Context, evType, sessionID string, payload any) (protocol.EventEnvelope, error) {
	ev, err := h.store.AppendEvent(ctx, evType, sessionID, payload)
	if err != nil {
		return protocol.EventEnvelope{}, err
	}
	h.mu.RLock()
	for _, ch := range h.eventSubs {
		select {
		case ch <- ev:
		default:
		}
	}
	h.mu.RUnlock()
	return ev, nil
}

func defaultProviderCatalogs() map[protocol.ProviderID]providerDefaults {
	return map[protocol.ProviderID]providerDefaults{
		protocol.ProviderAgy: {
			Models: []protocol.ModelOption{
				{ID: "gemini-4-neon", Label: "Gemini 4 Neon", ShortLabel: "Neon", Description: "旗舰推理模型 · 1M", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
				{ID: "gemini-4-carbon", Label: "Gemini 4 Carbon", ShortLabel: "Carbon", Description: "快速均衡模型 · 1M", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
				{ID: "orchestrator-neon", Label: "Orchestrator (Neon)", ShortLabel: "Orch", Description: "固定推理预算", Efforts: []string{}},
			},
			Commands: []protocol.SlashCommand{
				{Cmd: "/compact", Description: "压缩上下文窗口", Group: "builtin"},
				{Cmd: "/plan", Description: "切换规划模式", Group: "builtin"},
				{Cmd: "/goal", Description: "持续执行直到达成目标", Group: "builtin"},
				{Cmd: "/new", Description: "开启全新对话", Group: "builtin"},
			},
			Keys: []string{"Esc", "Tab", "S-Tab", "Alt+M", "Ctrl+C", "↑", "↓", "↵"},
		},
		protocol.ProviderClaude: {
			Models: []protocol.ModelOption{
				{ID: "opus", Label: "Claude Opus 5.6", ShortLabel: "Opus", Description: "For complex work and everyday tasks", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "medium"},
				{ID: "fable", Label: "Claude Fable 5.2", ShortLabel: "Fable", Description: "For your toughest challenges", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "medium"},
				{ID: "sonnet", Label: "Claude Sonnet 5.6", ShortLabel: "Sonnet", Description: "Most efficient for simpler tasks", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "medium"},
				{ID: "haiku", Label: "Claude Haiku 5.5", ShortLabel: "Haiku", Description: "Fastest for quick answers", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "medium"},
			},
			Commands: []protocol.SlashCommand{
				{Cmd: "/compact", Description: "压缩当前上下文", Group: "builtin"},
				{Cmd: "/review", Description: "审查本地 Git 变更", Group: "builtin"},
				{Cmd: "/clear", Description: "清空会话记录", Group: "builtin"},
			},
			Keys: []string{"Esc", "Tab", "S-Tab", "Ctrl+O", "Ctrl+C", "↑", "↓", "↵"},
		},
		protocol.ProviderPi: {
			Models: []protocol.ModelOption{
				{ID: "xixiapi/gpt-6.3-astra", Label: "GPT-6.3 Astra", ShortLabel: "Astra", Description: "xixiapi · 272K", Efforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "medium"},
				{ID: "google/gemini-4-neon", Label: "Gemini 4 Neon", ShortLabel: "Neon", Description: "google · 1.0M", Efforts: []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high"},
				{ID: "deepseek/flash", Label: "DeepSeek V4.1 Flash", ShortLabel: "DS Flash", Description: "deepseek · 1.0M", Efforts: []string{"off", "low", "high", "max"}, DefaultEffort: "low"},
			},
			Commands: []protocol.SlashCommand{
				{Cmd: "/compact", Description: "压缩上下文", Group: "builtin"},
				{Cmd: "/tree", Description: "浏览会话分支树", Group: "builtin"},
				{Cmd: "/reload", Description: "热重载扩展与 Skills", Group: "builtin"},
			},
			Keys: []string{"Esc", "Tab", "S-Tab", "Ctrl+O", "Ctrl+C", "↑", "↓", "↵"},
		},
		protocol.ProviderCodex: {
			Models: []protocol.ModelOption{
				{ID: "gpt-6.3-astra", Label: "GPT-6.3 Astra", ShortLabel: "Astra", Description: "OpenAI Codex 旗舰", Efforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high"},
				{ID: "gpt-5.4-mini", Label: "GPT-5.4 Mini", ShortLabel: "5.4 Mini", Description: "低延迟快速改动", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
			},
			Commands: []protocol.SlashCommand{
				{Cmd: "/compact", Description: "压缩上下文", Group: "builtin"},
				{Cmd: "/plan", Description: "切换到规划模式", Group: "builtin"},
				{Cmd: "/diff", Description: "查看 Git 变更差异", Group: "builtin"},
			},
			Keys: []string{"Esc", "Tab", "S-Tab", "Ctrl+T", "Ctrl+C", "↑", "↓", "↵"},
		},
	}
}

func demoDiffFiles() []protocol.DiffFile {
	intPtr := func(v int) *int { return &v }
	return []protocol.DiffFile{
		{
			Path:      "internal/store/sqlite.go",
			Status:    "modified",
			Additions: 14,
			Deletions: 2,
			Hunks: []protocol.DiffHunk{
				{
					Header: "@@ -185,6 +185,12 @@ func (s *Store) EventsSince(ctx context.Context, afterSeq int64, limit int)",
					Lines: []protocol.DiffLine{
						{Kind: "ctx", OldLine: intPtr(185), NewLine: intPtr(185), Text: "  if latestSeq == 0 {"},
						{Kind: "del", OldLine: intPtr(186), NewLine: nil, Text: "-   return events, 0, 0, false, false, nil"},
						{Kind: "add", OldLine: nil, NewLine: intPtr(186), Text: "+   return events, 0, 0, false, false, nil // empty log"},
					},
				},
			},
		},
	}
}
