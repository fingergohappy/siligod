package api

import (
	"net/http"

	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/hub"
)

// Options configures API Server authentication and security enforcement.
type Options struct {
	AuthToken           string
	HookSecret          string
	ClusterSecret       string
	EnforceHookLoopback bool
	ClusterBridge       *cluster.HubBridge
}

// Server exposes the full v1 REST + WebSocket control plane and internal/cluster endpoints.
type Server struct {
	hub                 *hub.Hub
	authToken           string
	hookSecret          string
	clusterSecret       string
	enforceHookLoopback bool
	clusterBridge       *cluster.HubBridge
	mux                 *http.ServeMux
}

// NewServer constructs an HTTP/WebSocket API server backed by h.
func NewServer(h *hub.Hub, opts Options) *Server {
	s := &Server{
		hub:                 h,
		authToken:           opts.AuthToken,
		hookSecret:          opts.HookSecret,
		clusterSecret:       opts.ClusterSecret,
		enforceHookLoopback: opts.EnforceHookLoopback,
		clusterBridge:       opts.ClusterBridge,
		mux:                 http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

// Handler returns the root http.Handler for use with http.Server or httptest.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) registerRoutes() {
	// Unauthenticated reachability & RTT probe.
	s.mux.HandleFunc("GET /v1/health", s.handleHealth)

	// Authenticated client REST API.
	s.mux.HandleFunc("GET /v1/bootstrap", s.requireClientAuth(s.handleBootstrap, false))
	s.mux.HandleFunc("GET /v1/events", s.requireClientAuth(s.handleEvents, false))
	s.mux.HandleFunc("GET /v1/sessions/{id}/timeline", s.requireClientAuth(s.handleTimeline, false))
	s.mux.HandleFunc("POST /v1/sessions", s.requireClientAuth(s.handleCreateSession, false))
	s.mux.HandleFunc("PATCH /v1/sessions/{id}", s.requireClientAuth(s.handlePatchSession, false))
	s.mux.HandleFunc("DELETE /v1/sessions/{id}", s.requireClientAuth(s.handleDeleteSession, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/prompt", s.requireClientAuth(s.handleSendPrompt, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/send-now", s.requireClientAuth(s.handleSendNow, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/queue", s.requireClientAuth(s.handleQueueControl, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/queue/{qid}", s.requireClientAuth(s.handleQueueItemAction, false))
	s.mux.HandleFunc("DELETE /v1/sessions/{id}/queue/{qid}", s.requireClientAuth(s.handleDeleteQueueItem, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/approve", s.requireClientAuth(s.handleApprove, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/answer", s.requireClientAuth(s.handleAnswer, false))
	s.mux.HandleFunc("GET /v1/sessions/{id}/models", s.requireClientAuth(s.handleGetModels, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/model", s.requireClientAuth(s.handleSwitchModel, false))
	s.mux.HandleFunc("GET /v1/sessions/{id}/commands", s.requireClientAuth(s.handleGetCommands, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/keys", s.requireClientAuth(s.handleSendKeys, false))
	s.mux.HandleFunc("GET /v1/sessions/{id}/diff", s.requireClientAuth(s.handleGetDiff, false))
	s.mux.HandleFunc("GET /v1/sessions/{id}/file", s.requireClientAuth(s.handleGetFile, false))
	s.mux.HandleFunc("POST /v1/sessions/{id}/attachments", s.requireClientAuth(s.handleUploadSessionAttachments, false))
	s.mux.HandleFunc("GET /v1/media/{id}", s.requireClientAuth(s.handleGetMedia, true))
	s.mux.HandleFunc("POST /v1/agent/send", s.requireClientAuth(s.handleAgentSend, false))
	s.mux.HandleFunc("POST /v1/agent/session", s.requireClientAuth(s.handleAgentSessionControl, false))
	s.mux.HandleFunc("POST /v1/devices/apns", s.requireClientAuth(s.handleRegisterAPNs, false))

	// Machine directory browser & create API.
	s.mux.HandleFunc("GET /v1/machines/{machineId}/dirs", s.requireClientAuth(s.handleListMachineDirs, false))
	s.mux.HandleFunc("POST /v1/machines/{machineId}/dirs", s.requireClientAuth(s.handleCreateMachineDir, false))

	// Raw tmux management REST API (§5.6).
	s.mux.HandleFunc("GET /v1/machines/{machineId}/tmux/panes", s.requireClientAuth(s.handleListTmuxPanes, false))
	s.mux.HandleFunc("POST /v1/machines/{machineId}/tmux/sessions", s.requireClientAuth(s.handleCreateTmuxSession, false))
	s.mux.HandleFunc("POST /v1/machines/{machineId}/tmux/windows", s.requireClientAuth(s.handleCreateTmuxWindow, false))
	s.mux.HandleFunc("POST /v1/machines/{machineId}/tmux/panes/{paneId}/run", s.requireClientAuth(s.handleRunTmuxCommand, false))
	s.mux.HandleFunc("POST /v1/machines/{machineId}/tmux/panes/{paneId}/keys", s.requireClientAuth(s.handleSendTmuxKeys, false))
	s.mux.HandleFunc("GET /v1/machines/{machineId}/tmux/panes/{paneId}/screen", s.requireClientAuth(s.handleCaptureTmuxScreen, false))
	s.mux.HandleFunc("DELETE /v1/machines/{machineId}/tmux/panes/{paneId}", s.requireClientAuth(s.handleKillTmuxPane, false))
	s.mux.HandleFunc("DELETE /v1/machines/{machineId}/tmux/sessions/{name}", s.requireClientAuth(s.handleKillTmuxSession, false))

	// Authenticated client WebSocket event & terminal stream.
	s.mux.HandleFunc("GET /v1/ws", s.requireClientAuth(s.handleClientWS, true))

	// Local loopback HMAC hook & agent-send receivers.
	s.mux.HandleFunc("POST /internal/hook", s.handleInternalHook)
	s.mux.HandleFunc("POST /internal/send", s.handleInternalSend)
	s.mux.HandleFunc("POST /internal/session", s.handleInternalSessionControl)

	// Cluster Hub <-> Remote Node HMAC WebSocket endpoint.
	s.mux.HandleFunc("GET /ws/node", s.handleNodeWS)
}
