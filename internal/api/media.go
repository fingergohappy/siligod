package api

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
)

func parseMultipartFiles(form *multipart.Form) ([]hub.IncomingFile, error) {
	if form == nil || form.File == nil {
		return nil, nil
	}
	var headers []*multipart.FileHeader
	headers = append(headers, form.File["file"]...)
	headers = append(headers, form.File["files"]...)
	if len(headers) > hub.MaxAttachmentsPerMessage {
		return nil, fmt.Errorf("%w: maximum %d files per request", hub.ErrBadRequest, hub.MaxAttachmentsPerMessage)
	}
	out := make([]hub.IncomingFile, 0, len(headers))
	for _, fh := range headers {
		if fh.Size > hub.MaxAttachmentBytes {
			return nil, fmt.Errorf("%w: file %q exceeds %d bytes", hub.ErrPayloadTooLarge, fh.Filename, hub.MaxAttachmentBytes)
		}
		f, err := fh.Open()
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(io.LimitReader(f, hub.MaxAttachmentBytes+1))
		_ = f.Close()
		if readErr != nil {
			return nil, readErr
		}
		if int64(len(data)) > hub.MaxAttachmentBytes {
			return nil, fmt.Errorf("%w: file %q exceeds %d bytes", hub.ErrPayloadTooLarge, fh.Filename, hub.MaxAttachmentBytes)
		}
		out = append(out, hub.IncomingFile{
			Name:     fh.Filename,
			MimeType: fh.Header.Get("Content-Type"),
			Data:     data,
		})
	}
	return out, nil
}

func parseBoolDefault(raw string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// handleUploadSessionAttachments handles POST /v1/sessions/{id}/attachments (iOS -> Agent).
func (s *Server) handleUploadSessionAttachments(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	r.Body = http.MaxBytesReader(w, r.Body, hub.MaxUploadBodyBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "request body too large") {
			writeError(w, http.StatusRequestEntityTooLarge, protocol.ErrPayloadTooLarge, err.Error(), nil)
			return
		}
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid multipart form: "+err.Error(), nil)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	files, err := parseMultipartFiles(r.MultipartForm)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	in := hub.UploadAttachmentsInput{
		Files:    files,
		Text:     r.FormValue("text"),
		Delivery: protocol.DeliveryMode(strings.TrimSpace(r.FormValue("delivery"))),
		Origin:   strings.TrimSpace(r.FormValue("origin")),
		Inject:   parseBoolDefault(r.FormValue("inject"), true),
	}
	resp, err := s.hub.UploadSessionAttachments(r.Context(), sessionID, in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

// handleGetMedia streams an uploaded or agent-sent attachment (GET /v1/media/{id}).
func (s *Server) handleGetMedia(w http.ResponseWriter, r *http.Request) {
	mediaID := strings.TrimSpace(r.PathValue("id"))
	att, filePath, err := s.hub.GetMediaFile(r.Context(), mediaID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		writeError(w, http.StatusNotFound, protocol.ErrMediaNotFound, "media file missing on disk", nil)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		writeError(w, http.StatusNotFound, protocol.ErrMediaNotFound, "media file unreadable", nil)
		return
	}

	dispType := "inline"
	if parseBoolDefault(r.URL.Query().Get("download"), false) {
		dispType = "attachment"
	}
	if att.MimeType != "" {
		w.Header().Set("Content-Type", att.MimeType)
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType(dispType, map[string]string{"filename": att.Name}))
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, att.Name, info.ModTime(), f)
}

// handleAgentSend handles Bearer-authenticated POST /v1/agent/send (local or remote CLI).
func (s *Server) handleAgentSend(w http.ResponseWriter, r *http.Request) {
	s.decodeAndPublishAgentSend(w, r)
}

// handleInternalSend handles loopback-only POST /internal/send (accepts Bearer or HMAC).
func (s *Server) handleInternalSend(w http.ResponseWriter, r *http.Request) {
	if s.enforceHookLoopback && !IsLoopbackAddr(r.RemoteAddr) {
		writeError(w, http.StatusForbidden, protocol.ErrUnauthorized, "internal send only accepts loopback requests", nil)
		return
	}
	authed := false
	if s.authToken != "" && CheckBearer(r, s.authToken, false) {
		authed = true
	}
	if !authed && s.hookSecret != "" {
		tsHeader := r.Header.Get("X-SiliGo-Timestamp")
		sigHeader := r.Header.Get("X-SiliGo-Signature")
		paneHeader := strings.TrimSpace(r.Header.Get("X-SiliGo-Pane-ID"))
		sessHeader := strings.TrimSpace(r.Header.Get("X-SiliGo-Session-ID"))
		if err := VerifyHMAC(s.hookSecret, tsHeader+":"+paneHeader+":"+sessHeader, sigHeader, tsHeader, time.Now(), DefaultMaxHMACSkew); err == nil {
			authed = true
		}
	}
	if !authed && s.authToken == "" && s.hookSecret == "" {
		authed = true
	}
	if !authed {
		writeError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid bearer token or hmac signature", nil)
		return
	}
	s.decodeAndPublishAgentSend(w, r)
}

func (s *Server) decodeAndPublishAgentSend(w http.ResponseWriter, r *http.Request) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	var in hub.AgentSendInput

	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, hub.MaxUploadBodyBytes)
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "request body too large") {
				writeError(w, http.StatusRequestEntityTooLarge, protocol.ErrPayloadTooLarge, err.Error(), nil)
				return
			}
			writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid multipart form: "+err.Error(), nil)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		files, err := parseMultipartFiles(r.MultipartForm)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		in = hub.AgentSendInput{
			SessionID:  strings.TrimSpace(r.FormValue("sessionId")),
			MachineID:  strings.TrimSpace(r.FormValue("machineId")),
			PaneID:     strings.TrimSpace(r.FormValue("paneId")),
			Text:       r.FormValue("text"),
			Files:      files,
			Notify:     parseBoolDefault(r.FormValue("notify"), true),
			AutoAttach: parseBoolDefault(r.FormValue("autoAttach"), true),
			Name:       strings.TrimSpace(r.FormValue("name")),
			Title:      strings.TrimSpace(r.FormValue("title")),
			TaskTitle:  strings.TrimSpace(r.FormValue("taskTitle")),
		}
	} else {
		var req struct {
			SessionID  string `json:"sessionId"`
			MachineID  string `json:"machineId"`
			PaneID     string `json:"paneId"`
			Text       string `json:"text"`
			Notify     *bool  `json:"notify"`
			AutoAttach *bool  `json:"autoAttach"`
			Name       string `json:"name"`
			Title      string `json:"title"`
			TaskTitle  string `json:"taskTitle"`
		}
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
			return
		}
		notify := true
		if req.Notify != nil {
			notify = *req.Notify
		}
		autoAttach := true
		if req.AutoAttach != nil {
			autoAttach = *req.AutoAttach
		}
		in = hub.AgentSendInput{
			SessionID:  strings.TrimSpace(req.SessionID),
			MachineID:  strings.TrimSpace(req.MachineID),
			PaneID:     strings.TrimSpace(req.PaneID),
			Text:       req.Text,
			Notify:     notify,
			AutoAttach: autoAttach,
			Name:       strings.TrimSpace(req.Name),
			Title:      strings.TrimSpace(req.Title),
			TaskTitle:  strings.TrimSpace(req.TaskTitle),
		}
	}

	if in.PaneID == "" {
		in.PaneID = strings.TrimSpace(r.Header.Get("X-SiliGo-Pane-ID"))
	}
	if in.SessionID == "" {
		in.SessionID = strings.TrimSpace(r.Header.Get("X-SiliGo-Session-ID"))
	}

	resp, err := s.hub.PublishAgentMessage(r.Context(), in)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

// handleAgentSessionControl handles Bearer-authenticated POST /v1/agent/session.
func (s *Server) handleAgentSessionControl(w http.ResponseWriter, r *http.Request) {
	s.decodeAndRunAgentSessionControl(w, r)
}

// handleInternalSessionControl handles loopback-only POST /internal/session (Bearer or HMAC).
func (s *Server) handleInternalSessionControl(w http.ResponseWriter, r *http.Request) {
	if s.enforceHookLoopback && !IsLoopbackAddr(r.RemoteAddr) {
		writeError(w, http.StatusForbidden, protocol.ErrUnauthorized, "internal session control only accepts loopback requests", nil)
		return
	}
	authed := false
	if s.authToken != "" && CheckBearer(r, s.authToken, false) {
		authed = true
	}
	if !authed && s.hookSecret != "" {
		tsHeader := r.Header.Get("X-SiliGo-Timestamp")
		sigHeader := r.Header.Get("X-SiliGo-Signature")
		paneHeader := strings.TrimSpace(r.Header.Get("X-SiliGo-Pane-ID"))
		sessHeader := strings.TrimSpace(r.Header.Get("X-SiliGo-Session-ID"))
		if err := VerifyHMAC(s.hookSecret, tsHeader+":"+paneHeader+":"+sessHeader, sigHeader, tsHeader, time.Now(), DefaultMaxHMACSkew); err == nil {
			authed = true
		}
	}
	if !authed && s.authToken == "" && s.hookSecret == "" {
		authed = true
	}
	if !authed {
		writeError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "invalid bearer token or hmac signature", nil)
		return
	}
	s.decodeAndRunAgentSessionControl(w, r)
}

func (s *Server) decodeAndRunAgentSessionControl(w http.ResponseWriter, r *http.Request) {
	var req protocol.AgentSessionControlRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, err.Error(), nil)
		return
	}
	if req.PaneID == "" {
		req.PaneID = strings.TrimSpace(r.Header.Get("X-SiliGo-Pane-ID"))
	}
	if req.SessionID == "" {
		req.SessionID = strings.TrimSpace(r.Header.Get("X-SiliGo-Session-ID"))
	}
	resp, err := s.hub.AgentSessionControl(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Keep json import used if needed in future expansions.
var _ = json.Marshal
