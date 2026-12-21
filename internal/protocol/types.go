package protocol

import "encoding/json"

// ProviderID identifies a supported coding agent backend.
type ProviderID string

const (
	ProviderAgy    ProviderID = "agy"
	ProviderClaude ProviderID = "claude"
	ProviderCodex  ProviderID = "codex"
	ProviderPi     ProviderID = "pi"
)

// ValidProvider reports whether p is a supported ProviderID.
func ValidProvider(p ProviderID) bool {
	switch p {
	case ProviderAgy, ProviderClaude, ProviderCodex, ProviderPi:
		return true
	default:
		return false
	}
}

// SessionStatus represents the live execution state of an AgentSession.
type SessionStatus string

const (
	StatusRunning SessionStatus = "running"
	StatusWaiting SessionStatus = "waiting"
	StatusIdle    SessionStatus = "idle"
)

// DeliveryMode controls how a user prompt is injected into an active session.
type DeliveryMode string

const (
	DeliveryAuto      DeliveryMode = "auto"
	DeliveryQueue     DeliveryMode = "queue"
	DeliveryCutIn     DeliveryMode = "cut_in"
	DeliveryInterrupt DeliveryMode = "interrupt"
)

// ErrorResponse is the standard envelope for all 4xx/5xx API errors.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody carries a machine-readable code and human-readable message.
type ErrorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// Canonical API error codes.
const (
	ErrUnauthorized      = "unauthorized"
	ErrBadRequest        = "bad_request"
	ErrSessionNotFound   = "session_not_found"
	ErrMachineOffline    = "machine_offline"
	ErrQueueItemNotFound = "queue_item_not_found"
	ErrApprovalNotFound  = "approval_not_found"
	ErrQuestionNotFound  = "question_not_found"
	ErrConflict          = "conflict"
	ErrMediaNotFound     = "media_not_found"
	ErrPayloadTooLarge   = "payload_too_large"
	ErrProviderError     = "provider_error"
	ErrInternal          = "internal_error"
)

// MachineNode describes a host participating in the SiliGo cluster.
type MachineNode struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Role         string `json:"role"`
	OS           string `json:"os"`
	TailscaleIP  string `json:"tailscaleIP"`
	DNSName      string `json:"dnsName"`
	RTTMs        int    `json:"rttMs"`
	Online       bool   `json:"online"`
	IsHub        bool   `json:"isHub"`
	SessionCount int    `json:"sessionCount"`
}

// BarePane describes an idle shell terminal pane eligible for launching a coding agent.
type BarePane struct {
	ID        string `json:"id"`
	MachineID string `json:"machineId"`
	PaneID    string `json:"paneId"`
	PaneCoord string `json:"paneCoord"`
	Proc      string `json:"proc"`
	Cwd       string `json:"cwd"`
	CanLaunch bool   `json:"canLaunch"`
}

// QuotaWindow represents a single normalized remaining-quota window (e.g. "5h" or "7d").
type QuotaWindow struct {
	Window       string `json:"window"`       // "5h" | "7d"
	RemainingPct int    `json:"remainingPct"` // 0..100
	ResetIn      string `json:"resetIn"`      // e.g. "3h26m", "1d5h", "" if unknown
}

// QueuedPrompt is a prompt waiting in a session's outbound queue.
type QueuedPrompt struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	CreatedAt string `json:"createdAt"`
}

// BackgroundTaskKind distinguishes background shells from subagents.
type BackgroundTaskKind string

const (
	BackgroundTaskShell    BackgroundTaskKind = "shell"
	BackgroundTaskSubagent BackgroundTaskKind = "subagent"
)

// BackgroundTaskStatus tracks the lifecycle state of a background shell or subagent.
type BackgroundTaskStatus string

const (
	BackgroundTaskRunning BackgroundTaskStatus = "running"
	BackgroundTaskDone    BackgroundTaskStatus = "done"
	BackgroundTaskError   BackgroundTaskStatus = "error"
)

// BackgroundTaskItem describes one running or recently finished background shell or subagent.
type BackgroundTaskItem struct {
	ID         string               `json:"id"`
	Kind       BackgroundTaskKind   `json:"kind"`
	Title      string               `json:"title"`
	Subtitle   string               `json:"subtitle,omitempty"`
	Status     BackgroundTaskStatus `json:"status"`
	StartedAt  string               `json:"startedAt,omitempty"`
	FinishedAt string               `json:"finishedAt,omitempty"`
	LogPath    string               `json:"logPath,omitempty"`
	Detail     string               `json:"detail,omitempty"`
}

// AgentSession represents a discovered or launched coding agent session.
type AgentSession struct {
	ID              string               `json:"id"`
	Title           string               `json:"title"`
	ShortTitle      string               `json:"shortTitle"`
	TaskTitle       string               `json:"taskTitle"`
	Provider        ProviderID           `json:"provider"`
	MachineID       string               `json:"machineId"`
	Branch          string               `json:"branch"`
	PaneID          string               `json:"paneId"`
	PaneCoord       string               `json:"paneCoord"`
	Cwd             string               `json:"cwd"`
	ModelID         string               `json:"modelId"`
	ModelLabel      string               `json:"modelLabel"`
	ModelShort      string               `json:"modelShort"`
	Effort          string               `json:"effort"`
	CtxPct          int                  `json:"ctxPct"`
	QuotaText       string               `json:"quotaText"`
	QuotaPct        int                  `json:"quotaPct"`
	Quotas          []QuotaWindow        `json:"quotas"`
	Status          SessionStatus        `json:"status"`
	Attached        bool                 `json:"attached"`
	Pinned          bool                 `json:"pinned"`
	Muted           bool                 `json:"muted"`
	Preview         string               `json:"preview"`
	UnreadCount     int                  `json:"unreadCount"`
	UpdatedAt       string               `json:"updatedAt"`
	QueuePaused     bool                 `json:"queuePaused"`
	Queue           []QueuedPrompt       `json:"queue"`
	SupportsSendNow bool                 `json:"supportsSendNow"`
	BackgroundTasks []BackgroundTaskItem `json:"backgroundTasks,omitempty"`
}

// ApprovalStatus represents the resolution state of a command approval request.
type ApprovalStatus string

const (
	ApprovalPending          ApprovalStatus = "pending"
	ApprovalApproved         ApprovalStatus = "approved"
	ApprovalDenied           ApprovalStatus = "denied"
	ApprovalResolvedTerminal ApprovalStatus = "resolved_terminal"
)

// PendingApproval represents a tool/command authorization prompt.
type PendingApproval struct {
	PermID     string         `json:"permId"`
	SessionID  string         `json:"sessionId"`
	Command    string         `json:"command"`
	Summary    string         `json:"summary"`
	ScreenTail string         `json:"screenTail"`
	Status     ApprovalStatus `json:"status"`
	CreatedAt  string         `json:"createdAt"`
	ResolvedAt *string        `json:"resolvedAt"`
}

// QuestionStatus represents the resolution state of an interactive multi-choice prompt.
type QuestionStatus string

const (
	QuestionPending          QuestionStatus = "pending"
	QuestionSubmitted        QuestionStatus = "submitted"
	QuestionResolvedTerminal QuestionStatus = "resolved_terminal"
	QuestionCancelled        QuestionStatus = "cancelled"
)

// PromptQuestionOption is one selectable option within a PromptQuestion.
type PromptQuestionOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// PromptQuestion represents one question in a multi-question prompt.
type PromptQuestion struct {
	ID          string                 `json:"id"`
	Header      string                 `json:"header"`
	Question    string                 `json:"question"`
	MultiSelect bool                   `json:"multiSelect"`
	Options     []PromptQuestionOption `json:"options"`
}

// QuestionAnswer holds the user's answer for one PromptQuestion.
type QuestionAnswer struct {
	SelectedIDs []string `json:"selectedIds"`
	CustomText  string   `json:"customText,omitempty"`
}

// PendingQuestion represents an interactive question sheet raised by an agent.
type PendingQuestion struct {
	AskID      string                    `json:"askId"`
	SessionID  string                    `json:"sessionId"`
	Title      string                    `json:"title"`
	Questions  []PromptQuestion          `json:"questions"`
	Status     QuestionStatus            `json:"status"`
	Answers    map[string]QuestionAnswer `json:"answers"`
	CreatedAt  string                    `json:"createdAt"`
	ResolvedAt *string                   `json:"resolvedAt"`
}

// TimelineItemType discriminates the 6 structured timeline item variants.
type TimelineItemType string

const (
	TimelineUser      TimelineItemType = "user"
	TimelineSteps     TimelineItemType = "steps"
	TimelineAssistant TimelineItemType = "assistant"
	TimelineApproval  TimelineItemType = "approval"
	TimelineQuestion  TimelineItemType = "question"
	TimelineLive      TimelineItemType = "live"
)

// StepItem is a single thinking or tool-call entry inside a TimelineSteps item.
type StepItem struct {
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind"` // thinking | tool | tool_result
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Status string `json:"status"` // running | ok | error
	Badge  string `json:"badge,omitempty"`
}

// DiffSummary provides compact diff metadata (and optional per-file hunks) attached to an assistant reply.
type DiffSummary struct {
	Summary   string     `json:"summary"`
	FileCount int        `json:"fileCount"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	Files     []DiffFile `json:"files,omitempty"`
}

// AttachmentKind discriminates media attachment types.
type AttachmentKind string

const (
	AttachmentImage AttachmentKind = "image"
	AttachmentFile  AttachmentKind = "file"
)

// Attachment describes an image or file attached to a user or assistant TimelineItem.
type Attachment struct {
	ID        string         `json:"id"`
	Kind      AttachmentKind `json:"kind"` // image | file
	Name      string         `json:"name"`
	MimeType  string         `json:"mimeType"`
	Size      int64          `json:"size"`
	URL       string         `json:"url"`
	LocalPath string         `json:"localPath"`
	Width     int            `json:"width,omitempty"`
	Height    int            `json:"height,omitempty"`
	CreatedAt string         `json:"createdAt"`
}

// TimelineItem is the unified tagged-union structure for session conversation history.
type TimelineItem struct {
	ID   string           `json:"id"`
	Type TimelineItemType `json:"type"`
	TS   string           `json:"ts"`

	// type == "user"
	Text   string `json:"text,omitempty"`
	Origin string `json:"origin,omitempty"` // iphone | terminal | queue | system

	// type == "steps"
	Summary    string     `json:"summary,omitempty"`
	DurationMs int64      `json:"durationMs,omitempty"`
	Items      []StepItem `json:"items,omitempty"`

	// type == "assistant"
	Markdown    string       `json:"markdown,omitempty"`
	IsFinal     *bool        `json:"isFinal,omitempty"`
	DiffSummary *DiffSummary `json:"diffSummary,omitempty"`

	// type == "user" | "assistant" (optional images/files)
	Attachments []Attachment `json:"attachments,omitempty"`

	// type == "approval"
	Approval *PendingApproval `json:"approval,omitempty"`

	// type == "question"
	Question *PendingQuestion `json:"question,omitempty"`

	// type == "live"
	StepText  string `json:"stepText,omitempty"`
	ToolName  string `json:"toolName,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
}

// DiffLine represents a single line in a unified diff hunk.
type DiffLine struct {
	Kind    string `json:"kind"` // ctx | add | del
	OldLine *int   `json:"oldLine"`
	NewLine *int   `json:"newLine"`
	Text    string `json:"text"`
}

// DiffHunk represents a contiguous hunk inside a DiffFile.
type DiffHunk struct {
	Header string     `json:"header"`
	Lines  []DiffLine `json:"lines"`
}

// DiffFile represents structured git diff changes for one file.
type DiffFile struct {
	Path      string     `json:"path"`
	Status    string     `json:"status"` // added | modified | deleted | renamed
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
	Hunks     []DiffHunk `json:"hunks"`
}

// SlashCommand describes an available slash command or skill for a provider.
type SlashCommand struct {
	Cmd         string `json:"cmd"`
	Description string `json:"description"`
	Group       string `json:"group"` // builtin | skill | prompt | user
}

// ModelOption describes one selectable model and its supported effort levels.
type ModelOption struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	ShortLabel    string   `json:"shortLabel"`
	Description   string   `json:"description"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"defaultEffort"`
}

// ModelCatalogResponse is returned by GET /v1/sessions/{id}/models.
type ModelCatalogResponse struct {
	SessionID            string        `json:"sessionId"`
	Provider             ProviderID    `json:"provider"`
	CurrentModelID       string        `json:"currentModelId"`
	CurrentModelLabel    string        `json:"currentModelLabel"`
	CurrentEffort        string        `json:"currentEffort"`
	CtxPct               int           `json:"ctxPct"`
	CtxTokens            string        `json:"ctxTokens"`
	QuotaText            string        `json:"quotaText"`
	QuotaPct             int           `json:"quotaPct"`
	Quotas               []QuotaWindow `json:"quotas"`
	SupportsModelSwitch  bool          `json:"supportsModelSwitch"`
	SupportsEffortSwitch bool          `json:"supportsEffortSwitch"`
	Models               []ModelOption `json:"models"`
}

// Event types emitted over WebSocket and persisted in the SQLite event log.
const (
	EventSessionUpsert     = "session.upsert"
	EventSessionRemove     = "session.remove"
	EventMachineUpsert     = "machine.upsert"
	EventTimelineAppend    = "timeline.append"
	EventTurnDelta         = "turn.delta"
	EventToolStep          = "tool.step"
	EventApprovalRequested = "approval.requested"
	EventApprovalResolved  = "approval.resolved"
	EventQuestionRequested = "question.requested"
	EventQuestionResolved  = "question.resolved"

	// Ephemeral frames (seq == 0, never stored in SQLite).
	EventTerminalFrame  = "terminal.frame"
	EventResyncRequired = "resync.required"
	EventPong           = "pong"
)

// EventEnvelope wraps every server-to-client WebSocket or /v1/events item.
type EventEnvelope struct {
	Seq       int64           `json:"seq"`
	TS        string          `json:"ts"`
	Type      string          `json:"type"`
	SessionID string          `json:"sessionId,omitempty"`
	Payload   json.RawMessage `json:"payload"`
}

// ClientWSMessage represents an upstream WebSocket control message from iOS.
type ClientWSMessage struct {
	Type       string   `json:"type"` // session.focus | client.state | terminal.subscribe | terminal.unsubscribe | terminal.input | terminal.resize | ping
	SessionID  string   `json:"sessionId,omitempty"`
	State      string   `json:"state,omitempty"` // foreground | background
	Cols       int      `json:"cols,omitempty"`
	Rows       int      `json:"rows,omitempty"`
	Text       string   `json:"text,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	DataBase64 string   `json:"dataBase64,omitempty"`
}

// TerminalFramePayload is carried in EventTerminalFrame envelopes.
type TerminalFramePayload struct {
	Data       string `json:"data"`
	DataBase64 string `json:"dataBase64"`
	SeqNo      uint64 `json:"seqNo"`
	Cols       int    `json:"cols,omitempty"`
	Rows       int    `json:"rows,omitempty"`
	Snapshot   bool   `json:"snapshot"`
}

// ResyncRequiredPayload notifies the client that after_seq fell behind retention.
type ResyncRequiredPayload struct {
	AfterSeq       int64 `json:"afterSeq"`
	MinRetainedSeq int64 `json:"minRetainedSeq"`
	LatestSeq      int64 `json:"latestSeq"`
}

// REST request / response payloads.

type HealthResponse struct {
	OK              bool   `json:"ok"`
	Version         string `json:"version"`
	ProtocolVersion int    `json:"protocolVersion"`
	LatestSeq       int64  `json:"latestSeq"`
}

// LaunchPreset describes a user-configurable agent launch command exposed to clients.
type LaunchPreset struct {
	ID          string     `json:"id"`
	Label       string     `json:"label"`
	Provider    ProviderID `json:"provider"`
	Command     string     `json:"command"`
	Description string     `json:"description,omitempty"`
	MachineID   string     `json:"machineId,omitempty"`
}

type BootstrapResponse struct {
	ProtocolVersion  int               `json:"protocolVersion"`
	LatestSeq        int64             `json:"latestSeq"`
	MinRetainedSeq   int64             `json:"minRetainedSeq"`
	Machines         []MachineNode     `json:"machines"`
	Sessions         []AgentSession    `json:"sessions"`
	BarePanes        []BarePane        `json:"barePanes"`
	PendingApprovals []PendingApproval `json:"pendingApprovals"`
	PendingQuestions []PendingQuestion `json:"pendingQuestions"`
	LaunchPresets    []LaunchPreset    `json:"launchPresets,omitempty"`
}

type EventsResponse struct {
	Events         []EventEnvelope `json:"events"`
	LatestSeq      int64           `json:"latestSeq"`
	MinRetainedSeq int64           `json:"minRetainedSeq"`
	HasMore        bool            `json:"hasMore"`
	ResyncRequired bool            `json:"resyncRequired"`
}

type TimelineResponse struct {
	SessionID string         `json:"sessionId"`
	Items     []TimelineItem `json:"items"`
	HasMore   bool           `json:"hasMore"`
}

type CreateSessionRequest struct {
	MachineID      string     `json:"machineId"`
	Provider       ProviderID `json:"provider"`
	Cwd            string     `json:"cwd"`
	PaneID         string     `json:"paneId,omitempty"`
	InitialPrompt  string     `json:"initialPrompt,omitempty"`
	Title          string     `json:"title,omitempty"`
	LaunchPresetID string     `json:"launchPresetId,omitempty"`
	Command        string     `json:"command,omitempty"`
}

type SessionResponse struct {
	Session AgentSession `json:"session"`
}

type PatchSessionRequest struct {
	Attached    *bool   `json:"attached,omitempty"`
	Title       *string `json:"title,omitempty"`
	ShortTitle  *string `json:"shortTitle,omitempty"`
	TaskTitle   *string `json:"taskTitle,omitempty"`
	Pinned      *bool   `json:"pinned,omitempty"`
	Muted       *bool   `json:"muted,omitempty"`
	UnreadCount *int    `json:"unreadCount,omitempty"`
}

type DeleteSessionResponse struct {
	OK        bool   `json:"ok"`
	SessionID string `json:"sessionId"`
}

type PromptRequest struct {
	Text     string       `json:"text"`
	Delivery DeliveryMode `json:"delivery,omitempty"`
	Origin   string       `json:"origin,omitempty"`
}

type PromptResponse struct {
	Session         AgentSession  `json:"session"`
	QueuedItem      *QueuedPrompt `json:"queuedItem"`
	DeliveryApplied string        `json:"deliveryApplied"` // sent | queued | cut_in | interrupted
}

type SendNowRequest struct {
	Text        string `json:"text,omitempty"`
	QueueItemID string `json:"queueItemId,omitempty"`
	Origin      string `json:"origin,omitempty"`
}

type SendNowResponse struct {
	OK                  bool          `json:"ok"`
	Mode                string        `json:"mode"` // cut_in_text | cut_in_queue | native_trigger
	Session             AgentSession  `json:"session"`
	Item                *TimelineItem `json:"item"`
	ConsumedQueueItemID string        `json:"consumedQueueItemId,omitempty"`
}

type QueueControlRequest struct {
	Action string `json:"action"` // pause | resume | clear
}

type QueueItemActionRequest struct {
	Action string `json:"action"` // promote | cut_in | interrupt
}

type ApproveRequest struct {
	PermID   string `json:"permId"`
	Decision string `json:"decision"` // allow | deny
}

type ApproveResponse struct {
	Approval PendingApproval `json:"approval"`
	Session  AgentSession    `json:"session"`
}

type AnswerRequest struct {
	AskID   string                    `json:"askId"`
	Answers map[string]QuestionAnswer `json:"answers,omitempty"`
	Cancel  bool                      `json:"cancel,omitempty"`
}

type AnswerResponse struct {
	Question PendingQuestion `json:"question"`
	Session  AgentSession    `json:"session"`
}

type SwitchModelRequest struct {
	ModelID string `json:"modelId,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

type SwitchModelResponse struct {
	Session AgentSession         `json:"session"`
	Catalog ModelCatalogResponse `json:"catalog"`
}

type CommandsResponse struct {
	SessionID       string         `json:"sessionId"`
	Provider        ProviderID     `json:"provider"`
	Commands        []SlashCommand `json:"commands"`
	Keys            []string       `json:"keys"`
	SupportsSendNow bool           `json:"supportsSendNow"`
	SendNowLabel    string         `json:"sendNowLabel"`
}

type SendKeysRequest struct {
	Keys []string `json:"keys,omitempty"`
	Text string   `json:"text,omitempty"`
}

type OKResponse struct {
	OK bool `json:"ok"`
}

type DiffResponse struct {
	SessionID string     `json:"sessionId"`
	IsGitRepo bool       `json:"isGitRepo"`
	Branch    string     `json:"branch"`
	Files     []DiffFile `json:"files"`
	Additions int        `json:"additions"`
	Deletions int        `json:"deletions"`
}

// FilePreviewResponse is returned by GET /v1/sessions/{id}/file.
type FilePreviewResponse struct {
	SessionID      string   `json:"sessionId"`
	Path           string   `json:"path"`
	DisplayPath    string   `json:"displayPath"`
	FileName       string   `json:"fileName"`
	Kind           string   `json:"kind"` // text | markdown | image | binary | not_found | ambiguous
	Language       string   `json:"language"`
	MimeType       string   `json:"mimeType"`
	Size           int64    `json:"size"`
	TotalLines     int      `json:"totalLines"`
	StartLine      int      `json:"startLine"`
	EndLine        int      `json:"endLine"`
	HasMoreBefore  bool     `json:"hasMoreBefore"`
	HasMoreAfter   bool     `json:"hasMoreAfter"`
	TruncatedLines bool     `json:"truncatedLines"`
	Content        string   `json:"content"`
	ImageBase64    *string  `json:"imageBase64"`
	Candidates     []string `json:"candidates"`
}

type APNsDeviceRegistration struct {
	DeviceID          string `json:"deviceId"`
	APNsToken         string `json:"apnsToken,omitempty"`
	Environment       string `json:"environment,omitempty"` // sandbox | production
	LiveActivityToken string `json:"liveActivityToken,omitempty"`
	SessionID         string `json:"sessionId,omitempty"`
	BarkURL           string `json:"barkUrl,omitempty"`
	UpdatedAt         string `json:"updatedAt,omitempty"`
}

type APNsDeviceResponse struct {
	OK        bool   `json:"ok"`
	DeviceID  string `json:"deviceId"`
	UpdatedAt string `json:"updatedAt"`
}

// Raw tmux management REST types (§5.6).

type TmuxPaneView struct {
	ID               string `json:"id"`
	MachineID        string `json:"machineId"`
	PaneID           string `json:"paneId"`
	Session          string `json:"session"`
	Window           int    `json:"window"`
	WindowName       string `json:"windowName"`
	Index            int    `json:"index"`
	Fg               string `json:"fg"`
	Pid              int    `json:"pid"`
	Tty              string `json:"tty"`
	Cwd              string `json:"cwd"`
	PaneCoord        string `json:"paneCoord"`
	TrackedSessionID string `json:"trackedSessionId,omitempty"`
	CanLaunch        bool   `json:"canLaunch"`
}

type TmuxPanesResponse struct {
	MachineID string         `json:"machineId"`
	Panes     []TmuxPaneView `json:"panes"`
}

type CreateTmuxSessionRequest struct {
	Name       string `json:"name"`
	WindowName string `json:"windowName,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Command    string `json:"command,omitempty"`
	WaitMs     int    `json:"waitMs,omitempty"`
}

type CreateTmuxWindowRequest struct {
	Session    string `json:"session"`
	WindowName string `json:"windowName,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Command    string `json:"command,omitempty"`
	WaitMs     int    `json:"waitMs,omitempty"`
}

type TmuxPaneActionResponse struct {
	Pane       TmuxPaneView `json:"pane"`
	ScreenTail string       `json:"screenTail"`
}

type RunTmuxCommandRequest struct {
	Command      string `json:"command"`
	WaitMs       int    `json:"waitMs,omitempty"`
	CaptureLines int    `json:"captureLines,omitempty"`
}

type TmuxScreenResponse struct {
	MachineID string `json:"machineId"`
	PaneID    string `json:"paneId"`
	Text      string `json:"text"`
	ANSI      bool   `json:"ansi"`
}

type DeleteTmuxResponse struct {
	OK     bool   `json:"ok"`
	Target string `json:"target"`
}

// Bidirectional media & agent-send REST responses (§5.7).

type UploadAttachmentsResponse struct {
	Session         AgentSession  `json:"session"`
	Item            *TimelineItem `json:"item"`
	Attachments     []Attachment  `json:"attachments"`
	QueuedItem      *QueuedPrompt `json:"queuedItem"`
	DeliveryApplied string        `json:"deliveryApplied"` // sent | queued | cut_in | interrupted | uploaded_only
}

type AgentSendResponse struct {
	OK          bool         `json:"ok"`
	SessionID   string       `json:"sessionId"`
	Session     AgentSession `json:"session"`
	Item        TimelineItem `json:"item"`
	Attachments []Attachment `json:"attachments"`
}

type AgentSessionControlRequest struct {
	Action    string `json:"action"` // attach | join | detach | leave | rename
	SessionID string `json:"sessionId,omitempty"`
	MachineID string `json:"machineId,omitempty"`
	PaneID    string `json:"paneId,omitempty"`
	Name      string `json:"name,omitempty"`
	Title     string `json:"title,omitempty"`
	TaskTitle string `json:"taskTitle,omitempty"`
	Pinned    *bool  `json:"pinned,omitempty"`
	Muted     *bool  `json:"muted,omitempty"`
}

type AgentSessionControlResponse struct {
	OK      bool         `json:"ok"`
	Session AgentSession `json:"session"`
}

// Machine directory browser & create API types (GET/POST /v1/machines/{machineId}/dirs).

type MachineDirEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	DisplayPath string `json:"displayPath"`
	IsGitRepo   bool   `json:"isGitRepo"`
	HasSubdirs  bool   `json:"hasSubdirs"`
}

type MachineDirsResponse struct {
	MachineID   string            `json:"machineId"`
	Path        string            `json:"path"`
	DisplayPath string            `json:"displayPath"`
	ParentPath  string            `json:"parentPath"`
	HomePath    string            `json:"homePath"`
	Exists      bool              `json:"exists"`
	Entries     []MachineDirEntry `json:"entries"`
}

type CreateDirRequest struct {
	Path string `json:"path"`
}

type CreateDirResponse struct {
	OK          bool   `json:"ok"`
	Path        string `json:"path"`
	DisplayPath string `json:"displayPath"`
}
