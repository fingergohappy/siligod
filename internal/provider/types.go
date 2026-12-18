package provider

import (
	"context"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
)

// DetectContext carries foreground & process-tree info for identifying an agent running in a pane.
type DetectContext struct {
	PaneID      string
	PanePID     int
	PaneTTY     string
	FgCommand   string
	Cwd         string
	ProcessTree []proc.ProcNode
}

// DetectResult describes a provider match inside a pane.
type DetectResult struct {
	ProviderID protocol.ProviderID
	Confidence float64
	Label      string
	PID        int
}

// NormalizedHookEventType categorizes provider-agnostic hook events.
type NormalizedHookEventType string

const (
	HookSessionStart NormalizedHookEventType = "session_start"
	HookUserPrompt   NormalizedHookEventType = "user_prompt"
	HookToolUse      NormalizedHookEventType = "tool_use"
	HookQuestion     NormalizedHookEventType = "question"
	HookTurnDone     NormalizedHookEventType = "turn_done"
	HookWaiting      NormalizedHookEventType = "waiting"
	HookPermission   NormalizedHookEventType = "permission"
	HookError        NormalizedHookEventType = "error"
	HookSessionEnd   NormalizedHookEventType = "session_end"
)

// NormalizedHookEvent is the unified output of any provider's NormalizeHook method.
type NormalizedHookEvent struct {
	ProviderID     protocol.ProviderID
	PaneID         string
	SessionID      string
	TranscriptPath string
	Cwd            string
	Type           NormalizedHookEventType
	Summary        string
	Questions      []protocol.PromptQuestion
	TS             string
}

// ChatEntry is one normalized conversation/tool entry parsed from a provider's JSONL transcript.
type ChatEntry struct {
	Role             string                    // user | assistant | tool | thinking | tool_result | question | background | bg_event
	Text             string
	IsFinal          *bool
	ToolLabel        string
	IsError          bool
	Questions        []protocol.PromptQuestion
	ToolDiffs        []protocol.DiffFile   `json:"toolDiffs,omitempty"`
	DiffSummary      *protocol.DiffSummary `json:"diffSummary,omitempty"`
	BackgroundEvents []BackgroundTaskEvent `json:"backgroundEvents,omitempty"`
	TS               string
}

// TranscriptRef locates a session's native transcript file.
type TranscriptRef struct {
	PaneID         string
	SessionID      string
	TranscriptPath string
	Cwd            string
}

// TranscriptPollResult holds incrementally read ChatEntries and the next cursor.
type TranscriptPollResult struct {
	NextCursor *StreamCursor
	Entries    []ChatEntry
	Source     string
}

// NativeSession is returned when resolving a running agent PID to its native session files.
type NativeSession struct {
	SessionID      string
	TranscriptPath string
}

// HookInstallContext configures idempotent hook installation/uninstallation.
type HookInstallContext struct {
	HookScriptPath string
	Env            EnvMap
}

// HookInstallReport summarizes one config file modified/skipped by InstallHook/UninstallHook.
type HookInstallReport struct {
	ProviderID protocol.ProviderID
	Path       string
	Action     string // created | updated | unchanged | removed | skipped
	Note       string
}

// Shortcut describes a provider-specific terminal shortcut key sequence.
type Shortcut struct {
	ID          string
	Label       string
	Description string
	Group       string // primary | nav
	TmuxKeys    []string
	Aliases     []string
}

// ModelFamilyOption describes one selectable model and its effort/thinking levels.
type ModelFamilyOption struct {
	ID            string
	Label         string
	ShortLabel    string
	Description   string
	Efforts       []string
	DefaultEffort string
	VariantIDs    map[string]string
}

// ModelStateSnapshot is returned by InspectModelState.
type ModelStateSnapshot struct {
	CurrentModelLabel    string
	CurrentFamilyID      string
	CurrentModelID       string
	CurrentEffort        string
	Models               []ModelFamilyOption
	AvailableEfforts     []string
	SupportsModelSwitch  bool
	SupportsEffortSwitch bool
}

// FormattedInput holds provider-tuned text injection parameters.
type FormattedInput struct {
	Keys         string
	Enter        bool
	EnterDelayMs int
	SubmitKeys   []string
}

// SendNowInfo describes how a provider supports immediate execution ("立即发送")
// while a turn is already running.
type SendNowInfo struct {
	SupportsTrigger bool
	TriggerKeys     []string
	Label           string
}

// AgentProvider is the clean Go contract implemented by agy, claude, codex, and pi.
type AgentProvider interface {
	ID() protocol.ProviderID
	DisplayName() string
	Shortcuts() []Shortcut
	BuiltinCommands() []protocol.SlashCommand
	DiscoverCommands(cwd, transcriptPath string, env EnvMap) []protocol.SlashCommand

	Detect(ctx DetectContext) *DetectResult
	NormalizeHook(raw map[string]any) *NormalizedHookEvent
	PollTranscript(ctx context.Context, ref TranscriptRef, cursor *StreamCursor, env EnvMap) (*TranscriptPollResult, error)
	FetchHistory(ctx context.Context, ref TranscriptRef, limit int, env EnvMap) ([]ChatEntry, string, error)
	ResolveNativeSession(ctx context.Context, paneID string, agentPID int, cwd string, allowCwdFallback bool, env EnvMap) *NativeSession

	InstallHook(ctx HookInstallContext) []HookInstallReport
	UninstallHook(ctx HookInstallContext) []HookInstallReport

	FormatInput(text string, immediate bool, env EnvMap) FormattedInput
	SendNowCapability(env EnvMap) SendNowInfo
	DismissQuestionEscCount(questionCount int) int

	InspectModelState(ctx context.Context, paneID, screenTail, transcriptPath string, env EnvMap) (ModelStateSnapshot, error)
	BuildSwitchModelCommand(family ModelFamilyOption, effort string) string
	BuildSwitchEffortCommand(effort string) string
	WarmModelCatalog(env EnvMap)
}
