package cluster

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/usage"
)

const (
	LocalNodeID      = "local"
	MaxWSPayloadSize = 32 << 20 // 32 MiB
	HeartbeatEvery   = 20 * time.Second
	LivenessTimeout  = 50 * time.Second
	DefaultRPCTimeout = 12 * time.Second
)

var (
	nonNodeCharRe = regexp.MustCompile(`[^a-z0-9_-]`)
	multiDashRe   = regexp.MustCompile(`-+`)
)

// SanitizeNodeName normalizes a raw node identifier to lowercase [a-z0-9_-], max 24 chars.
func SanitizeNodeName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonNodeCharRe.ReplaceAllString(s, "-")
	s = multiDashRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 24 {
		s = s[:24]
	}
	if s == "" {
		return "node"
	}
	return s
}

// NormalizeNodeID returns "" for local Hub references and sanitized nodeID for remote nodes.
func NormalizeNodeID(nodeID, localNodeName string) string {
	clean := strings.TrimSpace(nodeID)
	if clean == "" || strings.EqualFold(clean, LocalNodeID) || (localNodeName != "" && strings.EqualFold(clean, localNodeName)) {
		return ""
	}
	return SanitizeNodeName(clean)
}

// EncodePaneRef formats a local ("%12") or remote ("mbp@%12") pane reference.
func EncodePaneRef(paneID, nodeID string) string {
	if nodeID == "" || strings.EqualFold(nodeID, LocalNodeID) {
		return paneID
	}
	return nodeID + "@" + paneID
}

// ParsePaneRef splits "mbp@%12" or "mbp:%12" into (nodeID, paneID).
func ParsePaneRef(ref string) (nodeID, paneID string) {
	if idx := strings.Index(ref, "@%"); idx > 0 {
		n := ref[:idx]
		if strings.EqualFold(n, LocalNodeID) {
			n = ""
		}
		return n, ref[idx+1:]
	}
	if idx := strings.Index(ref, ":%"); idx > 0 {
		n := ref[:idx]
		if strings.EqualFold(n, LocalNodeID) {
			n = ""
		}
		return n, ref[idx+1:]
	}
	return "", ref
}

// TrackedSession mirrors minimal session identity synced from Hub to Node for local watching.
type TrackedSession struct {
	SessionID       string              `json:"sessionId"`
	PaneID          string              `json:"paneId"`
	PanePID         int                 `json:"panePid"`
	ProviderID      protocol.ProviderID `json:"providerId"`
	NativeSessionID string              `json:"nativeSessionId,omitempty"`
	TranscriptPath  string              `json:"transcriptPath,omitempty"`
	Cwd             string              `json:"cwd,omitempty"`
}

// HubToNodeFrame is sent from Hub to a Remote Node over `/ws/node`.
type HubToNodeFrame struct {
	Type     string           `json:"type"` // node.welcome | rpc_req | sync_sessions | kick_watcher | forget_pane | terminal_sub | terminal_unsub | pong
	ID       string           `json:"id,omitempty"`
	NodeID   string           `json:"nodeId,omitempty"`
	Method   string           `json:"method,omitempty"`
	Params   json.RawMessage  `json:"params,omitempty"`
	Sessions []TrackedSession `json:"sessions,omitempty"`
	PaneID   string           `json:"paneId,omitempty"`
	TS       string           `json:"ts,omitempty"`
}

// NodeToHubFrame is sent from a Remote Node to Hub over `/ws/node`.
type NodeToHubFrame struct {
	Type        string               `json:"type"` // hello | rpc_res | hook | entries | terminal_frame | ping
	ID          string               `json:"id,omitempty"`
	NodeID      string               `json:"nodeId,omitempty"`
	Hostname    string               `json:"hostname,omitempty"`
	Platform    string               `json:"platform,omitempty"`
	Arch        string               `json:"arch,omitempty"`
	TailscaleIP string               `json:"tailscaleIP,omitempty"`
	BootID      string               `json:"bootId,omitempty"`
	OK          bool                 `json:"ok,omitempty"`
	Result      json.RawMessage      `json:"result,omitempty"`
	Error       string               `json:"error,omitempty"`
	ProviderID  protocol.ProviderID  `json:"providerId,omitempty"`
	Payload     map[string]any       `json:"payload,omitempty"`
	SessionID   string               `json:"sessionId,omitempty"`
	PaneID      string               `json:"paneId,omitempty"`
	Entries     []provider.ChatEntry `json:"entries,omitempty"`
	Data        string               `json:"data,omitempty"`
	DataBase64  string               `json:"dataBase64,omitempty"`
	Cols        int                  `json:"cols,omitempty"`
	Rows        int                  `json:"rows,omitempty"`
	Snapshot    bool                 `json:"snapshot,omitempty"`
	TS          string               `json:"ts,omitempty"`
}

// RPC parameter & result structs.

type RemoteDetectedPane struct {
	PaneID         string              `json:"paneId"`
	PanePID        int                 `json:"panePid"`
	PaneTTY        string              `json:"paneTty"`
	Session        string              `json:"session"`
	Window         int                 `json:"window"`
	WindowName     string              `json:"windowName"`
	Index          int                 `json:"index"`
	Cwd            string              `json:"cwd"`
	ProviderID     protocol.ProviderID `json:"providerId"`
	ProviderLabel  string              `json:"providerLabel"`
	AgentPID           int    `json:"agentPid,omitempty"`
	SessionID          string `json:"sessionId,omitempty"`
	TranscriptPath     string `json:"transcriptPath,omitempty"`
	TranscriptFallback bool   `json:"transcriptFallback,omitempty"`
	SupportsSendNow    bool   `json:"supportsSendNow,omitempty"`
	Branch             string `json:"branch,omitempty"`
	ModelID            string `json:"modelId,omitempty"`
	ModelLabel         string `json:"modelLabel,omitempty"`
	ModelShort         string `json:"modelShort,omitempty"`
	Effort             string `json:"effort,omitempty"`
	CtxPct             *int   `json:"ctxPct,omitempty"`
	QuotaText          string                 `json:"quotaText,omitempty"`
	QuotaPct           int                    `json:"quotaPct,omitempty"`
	Quotas             []protocol.QuotaWindow `json:"quotas,omitempty"`
	ScreenBusy         *bool                  `json:"screenBusy,omitempty"`
	ScreenInterrupted  bool                            `json:"screenInterrupted,omitempty"`
	ScreenBackground   *usage.ScreenBackgroundSnapshot `json:"screenBackground,omitempty"`
}

type CreatePaneParams struct {
	Session    string `json:"session"`
	WindowName string `json:"windowName,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Command    string `json:"command,omitempty"`
}

type CreatePaneResult struct {
	Pane mux.PaneInfo `json:"pane"`
}

type KillPaneParams struct {
	PaneID string `json:"paneId"`
}

type SendTextParams struct {
	PaneID         string   `json:"paneId"`
	Text           string   `json:"text"`
	Enter          bool     `json:"enter"`
	EnterDelayMs   int      `json:"enterDelayMs,omitempty"`
	BracketedPaste bool     `json:"bracketedPaste"`
	SubmitKeys     []string `json:"submitKeys,omitempty"`
}

type SendKeysParams struct {
	PaneID string   `json:"paneId"`
	Keys   []string `json:"keys"`
}

type SendRawInputParams struct {
	PaneID     string `json:"paneId"`
	DataBase64 string `json:"dataBase64"`
}

type CaptureTerminalSnapshotParams struct {
	PaneID string `json:"paneId"`
}

type CaptureTerminalSnapshotResult struct {
	DataBase64 string `json:"dataBase64"`
	Cols       int    `json:"cols"`
	Rows       int    `json:"rows"`
}

type ResizePaneParams struct {
	PaneID string `json:"paneId"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

type RestorePaneSizeParams struct {
	PaneID string `json:"paneId"`
}

type CaptureScreenParams struct {
	PaneID   string `json:"paneId"`
	Lines    int    `json:"lines,omitempty"`
	KeepANSI bool   `json:"keepAnsi,omitempty"`
}

type CaptureScreenResult struct {
	Text string `json:"text"`
}

type FetchHistoryParams struct {
	ProviderID     protocol.ProviderID `json:"providerId"`
	PaneID         string              `json:"paneId"`
	AgentPID       int                 `json:"agentPid,omitempty"`
	SessionID      string              `json:"sessionId,omitempty"`
	TranscriptPath string              `json:"transcriptPath,omitempty"`
	Cwd            string              `json:"cwd,omitempty"`
	Limit          int                 `json:"limit"`
}

type FetchHistoryResult struct {
	Entries         []provider.ChatEntry          `json:"entries"`
	BackgroundTasks []protocol.BackgroundTaskItem `json:"backgroundTasks,omitempty"`
	Source          string                        `json:"source,omitempty"`
}

type GetModelsParams struct {
	ProviderID     protocol.ProviderID `json:"providerId"`
	PaneID         string              `json:"paneId"`
	ScreenTail     string              `json:"screenTail,omitempty"`
	TranscriptPath string              `json:"transcriptPath,omitempty"`
}

type GetCommandsParams struct {
	ProviderID     protocol.ProviderID `json:"providerId"`
	Cwd            string              `json:"cwd,omitempty"`
	TranscriptPath string              `json:"transcriptPath,omitempty"`
}

type GetCommandsResult struct {
	Commands        []protocol.SlashCommand `json:"commands"`
	Keys            []string                `json:"keys"`
	SupportsSendNow bool                    `json:"supportsSendNow"`
	SendNowLabel    string                  `json:"sendNowLabel"`
}

type SendNowTriggerParams struct {
	PaneID     string              `json:"paneId"`
	ProviderID protocol.ProviderID `json:"providerId"`
}

type SendNowTriggerResult struct {
	OK        bool     `json:"ok"`
	Supported bool     `json:"supported"`
	Keys      []string `json:"keys,omitempty"`
}

type GetDiffParams struct {
	Cwd string `json:"cwd"`
}

type GetDiffResult struct {
	IsGitRepo bool                `json:"isGitRepo"`
	Branch    string              `json:"branch"`
	Files     []protocol.DiffFile `json:"files"`
	Additions int                 `json:"additions"`
	Deletions int                 `json:"deletions"`
}

type ReadFileParams struct {
	Cwd            string `json:"cwd"`
	Path           string `json:"path"`
	StartLine      int    `json:"startLine,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	HighlightStart int    `json:"highlightStart,omitempty"`
	Mode           string `json:"mode,omitempty"`
}

type AnchorSessionParams struct {
	Session TrackedSession `json:"session"`
}

type CreateTmuxSessionParams struct {
	Name       string `json:"name"`
	WindowName string `json:"windowName,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Command    string `json:"command,omitempty"`
	WaitMs     int    `json:"waitMs,omitempty"`
}

type CreateTmuxWindowParams struct {
	Session    string `json:"session"`
	WindowName string `json:"windowName,omitempty"`
	Cwd        string `json:"cwd,omitempty"`
	Command    string `json:"command,omitempty"`
	WaitMs     int    `json:"waitMs,omitempty"`
}

type RunTmuxCommandParams struct {
	PaneID       string `json:"paneId"`
	Command      string `json:"command"`
	WaitMs       int    `json:"waitMs,omitempty"`
	CaptureLines int    `json:"captureLines,omitempty"`
}

type TmuxPaneActionResult struct {
	Pane       mux.PaneInfo `json:"pane"`
	ScreenTail string       `json:"screenTail,omitempty"`
}

type KillTmuxSessionParams struct {
	Name string `json:"name"`
}

type SaveInboxFileParams struct {
	SessionID    string `json:"sessionId"`
	AttachmentID string `json:"attachmentId"`
	FileName     string `json:"fileName"`
	Data         []byte `json:"data"`
}

type SaveInboxFileResult struct {
	LocalPath string `json:"localPath"`
}

type ListDirsParams struct {
	Path       string `json:"path,omitempty"`
	ShowHidden bool   `json:"showHidden,omitempty"`
}

type CreateDirParams struct {
	Path string `json:"path"`
}
