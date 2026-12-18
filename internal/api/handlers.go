package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/filepreview"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	writeJSON(w, status, protocol.ErrorResponse{
		Error: protocol.ErrorBody{
			Code:    code,
			Message: message,
			Details: details,
		},
	})
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return errors.New("empty request body")
	}
	return json.Unmarshal(body, dst)
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	return json.Unmarshal(body, dst)
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hub.ErrSessionNotFound):
		writeError(w, http.StatusNotFound, protocol.ErrSessionNotFound, err.Error(), nil)
	case errors.Is(err, hub.ErrQueueItemNotFound):
		writeError(w, http.StatusNotFound, protocol.ErrQueueItemNotFound, err.Error(), nil)
	case errors.Is(err, hub.ErrApprovalNotFound):
		writeError(w, http.StatusNotFound, protocol.ErrApprovalNotFound, err.Error(), nil)
	case errors.Is(err, hub.ErrQuestionNotFound):
		writeError(w, http.StatusNotFound, protocol.ErrQuestionNotFound, err.Error(), nil)
	case errors.Is(err, hub.ErrBadRequest):
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
	case errors.Is(err, hub.ErrConflict):
		writeError(w, http.StatusConflict, protocol.ErrConflict, err.Error(), nil)
	case errors.Is(err, hub.ErrMediaNotFound):
		writeError(w, http.StatusNotFound, protocol.ErrMediaNotFound, err.Error(), nil)
	case errors.Is(err, hub.ErrPayloadTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, protocol.ErrPayloadTooLarge, err.Error(), nil)
	case errors.Is(err, hub.ErrMachineOffline):
		writeError(w, http.StatusServiceUnavailable, protocol.ErrMachineOffline, err.Error(), nil)
	default:
		writeError(w, http.StatusInternalServerError, protocol.ErrInternal, err.Error(), nil)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	resp, err := s.hub.Health(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	resp, err := s.hub.Bootstrap(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	var afterSeq int64
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid after_seq parameter", nil)
			return
		}
		afterSeq = n
	}
	limit := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid limit parameter", nil)
			return
		}
		limit = n
	}
	resp, err := s.hub.EventsSince(r.Context(), afterSeq, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	before := strings.TrimSpace(r.URL.Query().Get("before"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid limit parameter", nil)
			return
		}
		limit = n
	}
	resp, err := s.hub.Timeline(r.Context(), sessionID, before, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	sess, err := s.hub.CreateSession(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, protocol.SessionResponse{Session: sess})
}

func (s *Server) handlePatchSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.PatchSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	sess, err := s.hub.PatchSession(r.Context(), sessionID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.SessionResponse{Session: sess})
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if err := s.hub.DeleteSession(r.Context(), sessionID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.DeleteSessionResponse{OK: true, SessionID: sessionID})
}

func (s *Server) handleSendPrompt(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.PromptRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.SendPrompt(r.Context(), sessionID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSendNow(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.SendNowRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.SendNow(r.Context(), sessionID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleQueueControl(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.QueueControlRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	sess, err := s.hub.ControlQueue(r.Context(), sessionID, req.Action)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.SessionResponse{Session: sess})
}

func (s *Server) handleQueueItemAction(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	qid := r.PathValue("qid")
	var req protocol.QueueItemActionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	sess, err := s.hub.ActOnQueueItem(r.Context(), sessionID, qid, req.Action)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.SessionResponse{Session: sess})
}

func (s *Server) handleDeleteQueueItem(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	qid := r.PathValue("qid")
	sess, err := s.hub.DeleteQueueItem(r.Context(), sessionID, qid)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.SessionResponse{Session: sess})
}

func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.ApproveRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.ResolveApproval(r.Context(), sessionID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.AnswerRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.SubmitAnswer(r.Context(), sessionID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetModels(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	resp, err := s.hub.GetModels(r.Context(), sessionID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSwitchModel(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.SwitchModelRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.SwitchModel(r.Context(), sessionID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetCommands(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	resp, err := s.hub.GetCommands(r.Context(), sessionID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSendKeys(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	var req protocol.SendKeysRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	if err := s.hub.SendKeys(r.Context(), sessionID, req); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.OKResponse{OK: true})
}

func (s *Server) handleGetDiff(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	resp, err := s.hub.GetDiff(r.Context(), sessionID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetFile(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	q := r.URL.Query()
	reqPath := strings.TrimSpace(q.Get("path"))
	if reqPath == "" {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "path is required", nil)
		return
	}
	startLine, _ := strconv.Atoi(strings.TrimSpace(q.Get("startLine")))
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	highlightStart, _ := strconv.Atoi(strings.TrimSpace(q.Get("highlightStart")))
	mode := strings.TrimSpace(q.Get("mode"))

	resp, err := s.hub.GetFile(r.Context(), sessionID, filepreview.Request{
		Path:           reqPath,
		StartLine:      startLine,
		Limit:          limit,
		HighlightStart: highlightStart,
		Mode:           mode,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRegisterAPNs(w http.ResponseWriter, r *http.Request) {
	var req protocol.APNsDeviceRegistration
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.RegisterDevice(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleInternalHook(w http.ResponseWriter, r *http.Request) {
	if s.enforceHookLoopback && !IsLoopbackAddr(r.RemoteAddr) {
		writeError(w, http.StatusForbidden, protocol.ErrUnauthorized, "internal hook only accepts loopback requests", nil)
		return
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "failed to read hook body", nil)
		return
	}

	tsHeader := r.Header.Get("X-SiliGo-Timestamp")
	sigHeader := r.Header.Get("X-SiliGo-Signature")
	if err := VerifyHMAC(s.hookSecret, tsHeader+":"+string(body), sigHeader, tsHeader, time.Now(), DefaultMaxHMACSkew); err != nil {
		writeError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, err.Error(), nil)
		return
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid json hook payload", nil)
		return
	}
	if err := s.hub.IngestHook(r.Context(), payload); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.OKResponse{OK: true})
}

// Raw tmux management REST handlers (§5.6).

func (s *Server) handleListTmuxPanes(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	resp, err := s.hub.ListTmuxPanes(r.Context(), machineID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCreateTmuxSession(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	var req protocol.CreateTmuxSessionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.CreateTmuxSession(r.Context(), machineID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleCreateTmuxWindow(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	var req protocol.CreateTmuxWindowRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.CreateTmuxWindow(r.Context(), machineID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleRunTmuxCommand(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	paneID := r.PathValue("paneId")
	var req protocol.RunTmuxCommandRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.RunTmuxCommand(r.Context(), machineID, paneID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSendTmuxKeys(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	paneID := r.PathValue("paneId")
	var req protocol.SendKeysRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	if err := s.hub.SendTmuxKeys(r.Context(), machineID, paneID, req); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.OKResponse{OK: true})
}

func (s *Server) handleCaptureTmuxScreen(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	paneID := r.PathValue("paneId")
	lines := 45
	if raw := strings.TrimSpace(r.URL.Query().Get("lines")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			lines = n
		}
	}
	ansi := false
	if raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("ansi"))); raw == "1" || raw == "true" {
		ansi = true
	}
	resp, err := s.hub.CaptureTmuxScreen(r.Context(), machineID, paneID, lines, ansi)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleKillTmuxPane(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	paneID := r.PathValue("paneId")
	if err := s.hub.KillTmuxPane(r.Context(), machineID, paneID); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.DeleteTmuxResponse{OK: true, Target: paneID})
}

func (s *Server) handleKillTmuxSession(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	name := r.PathValue("name")
	if err := s.hub.KillTmuxSession(r.Context(), machineID, name); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, protocol.DeleteTmuxResponse{OK: true, Target: name})
}

func (s *Server) handleListMachineDirs(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	rawPath := r.URL.Query().Get("path")
	showHiddenRaw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("showHidden")))
	showHidden := showHiddenRaw == "1" || showHiddenRaw == "true"
	resp, err := s.hub.ListMachineDirs(r.Context(), machineID, rawPath, showHidden)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCreateMachineDir(w http.ResponseWriter, r *http.Request) {
	machineID := r.PathValue("machineId")
	var req protocol.CreateDirRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	resp, err := s.hub.CreateMachineDir(r.Context(), machineID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
