package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/push"
	"github.com/fingergohappy/siligod/internal/store"
)

const (
	MaxAttachmentsPerMessage = 10
	MaxAttachmentBytes       = 20 << 20 // 20 MiB per file
	MaxUploadBodyBytes       = 64 << 20 // 64 MiB total multipart request
)

var (
	ErrMediaNotFound   = errors.New("media not found")
	ErrPayloadTooLarge = errors.New("payload too large")
)

// IncomingFile holds raw uploaded file content for inbox (iOS -> Agent) or outbox (Agent -> iOS).
type IncomingFile struct {
	Name     string
	MimeType string
	Data     []byte
}

// UploadAttachmentsInput carries files and optional prompt text uploaded from iOS to an Agent session.
type UploadAttachmentsInput struct {
	Files    []IncomingFile
	Text     string
	Delivery protocol.DeliveryMode
	Origin   string
	Inject   bool
}

// AgentSendInput carries files and/or text proactively sent by a running Agent CLI to iOS.
type AgentSendInput struct {
	SessionID  string
	MachineID  string
	PaneID     string
	Text       string
	Files      []IncomingFile
	Notify     bool
	AutoAttach bool
	Name       string
	Title      string
	TaskTitle  string
}

// SetMediaDir configures an explicit root directory for persisted inbox/outbox attachments.
func (h *Hub) SetMediaDir(dir string) {
	h.mu.Lock()
	h.mediaDir = strings.TrimSpace(dir)
	h.mu.Unlock()
}

func (h *Hub) mediaRoot() string {
	h.mu.RLock()
	dir := h.mediaDir
	h.mu.RUnlock()
	if dir != "" {
		return dir
	}
	if p := h.store.Path(); p != "" && p != ":memory:" {
		return filepath.Join(filepath.Dir(p), "media")
	}
	return filepath.Join(os.TempDir(), "siligod-media")
}

func sanitizeFilename(name string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	base = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == 0 || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, base)
	base = strings.Trim(base, ". ")
	if base == "" {
		return "file"
	}
	runes := []rune(base)
	if len(runes) > 120 {
		ext := filepath.Ext(base)
		extRunes := []rune(ext)
		if len(extRunes) > 20 {
			ext = ""
			extRunes = nil
		}
		keep := 120 - len(extRunes)
		if keep < 1 {
			keep = 1
		}
		base = string(runes[:keep]) + ext
	}
	return base
}

func sanitizePathSegment(s string) string {
	out := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(s))
	if out == "" {
		return "default"
	}
	return out
}

func detectMimeAndKind(name, hintedMime string, data []byte) (string, protocol.AttachmentKind, int, int) {
	mt := strings.TrimSpace(hintedMime)
	if idx := strings.IndexByte(mt, ';'); idx > 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	if mt == "" || mt == "application/octet-stream" {
		if ext := filepath.Ext(name); ext != "" {
			if byExt := mime.TypeByExtension(strings.ToLower(ext)); byExt != "" {
				if idx := strings.IndexByte(byExt, ';'); idx > 0 {
					byExt = strings.TrimSpace(byExt[:idx])
				}
				mt = byExt
			}
		}
	}
	if (mt == "" || mt == "application/octet-stream") && len(data) > 0 {
		sniff := http.DetectContentType(data)
		if idx := strings.IndexByte(sniff, ';'); idx > 0 {
			sniff = strings.TrimSpace(sniff[:idx])
		}
		if sniff != "" {
			mt = sniff
		}
	}
	if mt == "" {
		mt = "application/octet-stream"
	}

	kind := protocol.AttachmentFile
	var width, height int
	if strings.HasPrefix(strings.ToLower(mt), "image/") {
		kind = protocol.AttachmentImage
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			width = cfg.Width
			height = cfg.Height
		}
	}
	return mt, kind, width, height
}

// UploadSessionAttachments handles iOS -> Agent image/file uploads, persists copies on Hub
// (and Remote Node inbox when applicable), optionally injects local paths + caption into tmux,
// records echo suppression, and appends a TimelineUser item with attachments.
func (h *Hub) UploadSessionAttachments(ctx context.Context, sessionID string, in UploadAttachmentsInput) (protocol.UploadAttachmentsResponse, error) {
	if len(in.Files) == 0 {
		return protocol.UploadAttachmentsResponse{}, fmt.Errorf("%w: at least one file is required", ErrBadRequest)
	}
	if len(in.Files) > MaxAttachmentsPerMessage {
		return protocol.UploadAttachmentsResponse{}, fmt.Errorf("%w: maximum %d files per upload", ErrBadRequest, MaxAttachmentsPerMessage)
	}
	for _, f := range in.Files {
		if int64(len(f.Data)) > MaxAttachmentBytes {
			return protocol.UploadAttachmentsResponse{}, fmt.Errorf("%w: file %q exceeds %d bytes", ErrPayloadTooLarge, f.Name, MaxAttachmentBytes)
		}
	}

	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.UploadAttachmentsResponse{}, ErrSessionNotFound
		}
		return protocol.UploadAttachmentsResponse{}, err
	}
	h.populateSessionCapabilities(&sess)

	h.mu.RLock()
	cl := h.cluster
	h.mu.RUnlock()

	ts := nowUTC()
	isLocal := h.isLocalMachine(sess.MachineID)
	inboxDir := filepath.Join(h.mediaRoot(), "inbox", sanitizePathSegment(sess.ID))
	if err := os.MkdirAll(inboxDir, 0o755); err != nil {
		return protocol.UploadAttachmentsResponse{}, fmt.Errorf("create inbox dir: %w", err)
	}

	atts := make([]protocol.Attachment, 0, len(in.Files))
	injectLines := make([]string, 0, len(in.Files)+1)

	for _, f := range in.Files {
		attID := h.nextID("att")
		safeName := sanitizeFilename(f.Name)
		mt, kind, w, ht := detectMimeAndKind(safeName, f.MimeType, f.Data)

		hubPath := filepath.Join(inboxDir, attID+"_"+safeName)
		if err := os.WriteFile(hubPath, f.Data, 0o600); err != nil {
			return protocol.UploadAttachmentsResponse{}, fmt.Errorf("write inbox file: %w", err)
		}
		absHubPath, err := filepath.Abs(hubPath)
		if err != nil {
			absHubPath = hubPath
		}
		targetLocalPath := absHubPath

		if !isLocal && cl != nil && cl.IsOnline(sess.MachineID) {
			var res cluster.SaveInboxFileResult
			if rpcErr := cl.CallRPC(ctx, sess.MachineID, "saveInboxFile", cluster.SaveInboxFileParams{
				SessionID:    sess.ID,
				AttachmentID: attID,
				FileName:     safeName,
				Data:         f.Data,
			}, &res); rpcErr == nil && res.LocalPath != "" {
				targetLocalPath = res.LocalPath
			}
		}

		att := protocol.Attachment{
			ID:        attID,
			Kind:      kind,
			Name:      safeName,
			MimeType:  mt,
			Size:      int64(len(f.Data)),
			URL:       "/v1/media/" + attID,
			LocalPath: targetLocalPath,
			Width:     w,
			Height:    ht,
			CreatedAt: ts,
		}
		if err := h.store.UpsertMedia(ctx, sess.ID, "inbox", absHubPath, att); err != nil {
			return protocol.UploadAttachmentsResponse{}, err
		}
		atts = append(atts, att)

		if kind == protocol.AttachmentImage {
			injectLines = append(injectLines, "图片在: "+targetLocalPath)
		} else {
			injectLines = append(injectLines, "文件在: "+targetLocalPath)
		}
	}

	caption := strings.TrimSpace(in.Text)
	if caption != "" {
		injectLines = append(injectLines, caption)
	}
	injectedText := strings.Join(injectLines, "\n")

	displayText := caption
	if displayText == "" {
		displayText = summarizeAttachmentsLabel(atts)
	}

	if !in.Inject {
		return protocol.UploadAttachmentsResponse{
			Session:         sess,
			Item:            nil,
			Attachments:     atts,
			QueuedItem:      nil,
			DeliveryApplied: "uploaded_only",
		}, nil
	}

	delivery := in.Delivery
	if delivery == "" {
		delivery = protocol.DeliveryAuto
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == "" {
		origin = "iphone"
	}

	shouldQueue := delivery == protocol.DeliveryQueue || (delivery == protocol.DeliveryAuto && sess.Status == protocol.StatusRunning)
	if shouldQueue {
		h.queueMu.Lock()
		if latest, lerr := h.store.GetSession(ctx, sess.ID); lerr == nil {
			sess = latest
			h.populateSessionCapabilities(&sess)
		}
		qp := protocol.QueuedPrompt{
			ID:        h.nextID("q"),
			Text:      injectedText,
			CreatedAt: ts,
		}
		sess.Queue = append(sess.Queue, qp)
		sess.UpdatedAt = ts
		upsertErr := h.store.UpsertSession(ctx, sess)
		h.queueMu.Unlock()
		if upsertErr != nil {
			return protocol.UploadAttachmentsResponse{}, upsertErr
		}
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		return protocol.UploadAttachmentsResponse{
			Session:         sess,
			Item:            nil,
			Attachments:     atts,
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
		return protocol.UploadAttachmentsResponse{}, fmt.Errorf("%w: invalid delivery mode %q", ErrBadRequest, delivery)
	}

	if err := h.injectLivePrompt(ctx, sess, injectedText, delivery); err != nil {
		return protocol.UploadAttachmentsResponse{}, err
	}
	h.recordInjectedEcho(sess.ID, injectedText)

	item := protocol.TimelineItem{
		ID:          h.nextID("tl"),
		Type:        protocol.TimelineUser,
		TS:          ts,
		Text:        displayText,
		Origin:      origin,
		Attachments: atts,
	}
	if err := h.store.AppendTimelineItem(ctx, sess.ID, item); err != nil {
		return protocol.UploadAttachmentsResponse{}, err
	}
	sess.Status = protocol.StatusRunning
	sess.Preview = provider.ClipLine(displayText, 80)
	sess.UpdatedAt = ts
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.UploadAttachmentsResponse{}, err
	}

	_, _ = h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": item})
	_, err = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
	return protocol.UploadAttachmentsResponse{
		Session:         sess,
		Item:            &item,
		Attachments:     atts,
		QueuedItem:      nil,
		DeliveryApplied: applied,
	}, err
}

func (h *Hub) resolveSessionByIDOrPane(ctx context.Context, sessionID, machineID, paneID string) (protocol.AgentSession, error) {
	sessionID = strings.TrimSpace(sessionID)
	machineID = strings.TrimSpace(machineID)
	if machineID == "" {
		machineID = h.machineID
	}
	paneID = strings.TrimSpace(paneID)

	if sessionID == "" && paneID != "" {
		sessionID = h.findSessionByMachinePane(ctx, machineID, paneID)
		if sessionID == "" {
			// On-demand discovery refresh for freshly started agent panes.
			h.mu.RLock()
			hasLocal := h.liveMux != nil && h.registry != nil
			cl := h.cluster
			h.mu.RUnlock()
			if h.isLocalMachine(machineID) && hasLocal {
				_ = h.SyncLocalPanes(ctx)
			} else if !h.isLocalMachine(machineID) && cl != nil && cl.IsOnline(machineID) {
				_ = h.SyncRemoteNode(ctx, machineID)
			}
			sessionID = h.findSessionByMachinePane(ctx, machineID, paneID)
		}
	}
	if sessionID == "" {
		return protocol.AgentSession{}, ErrSessionNotFound
	}
	sess, err := h.store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AgentSession{}, ErrSessionNotFound
		}
		return protocol.AgentSession{}, err
	}
	return sess, nil
}

// PublishAgentMessage handles Agent -> iOS proactive sends (via `siligod send` CLI),
// auto-attaching unattached sessions by default so they immediately appear in the iOS
// workbench, storing outbox files, appending a TimelineAssistant item, and pushing APNs.
func (h *Hub) PublishAgentMessage(ctx context.Context, in AgentSendInput) (protocol.AgentSendResponse, error) {
	caption := strings.TrimSpace(in.Text)
	if len(in.Files) == 0 && caption == "" {
		return protocol.AgentSendResponse{}, fmt.Errorf("%w: text or at least one file is required", ErrBadRequest)
	}
	if len(in.Files) > MaxAttachmentsPerMessage {
		return protocol.AgentSendResponse{}, fmt.Errorf("%w: maximum %d files per send", ErrBadRequest, MaxAttachmentsPerMessage)
	}
	for _, f := range in.Files {
		if int64(len(f.Data)) > MaxAttachmentBytes {
			return protocol.AgentSendResponse{}, fmt.Errorf("%w: file %q exceeds %d bytes", ErrPayloadTooLarge, f.Name, MaxAttachmentBytes)
		}
	}

	sess, err := h.resolveSessionByIDOrPane(ctx, in.SessionID, in.MachineID, in.PaneID)
	if err != nil {
		return protocol.AgentSendResponse{}, err
	}

	wasAttached := sess.Attached
	if !wasAttached && in.AutoAttach {
		sess.Attached = true
	}
	if name := strings.TrimSpace(in.Name); name != "" {
		sess.ShortTitle = name
	}
	if tt := strings.TrimSpace(in.TaskTitle); tt != "" {
		sess.TaskTitle = tt
	}
	if title := strings.TrimSpace(in.Title); title != "" {
		sess.Title = title
	} else if strings.TrimSpace(in.Name) != "" || strings.TrimSpace(in.TaskTitle) != "" {
		if sess.ShortTitle != "" && sess.TaskTitle != "" {
			sess.Title = sess.ShortTitle + " · " + sess.TaskTitle
		} else if sess.TaskTitle != "" {
			sess.Title = sess.TaskTitle
		} else if sess.ShortTitle != "" {
			sess.Title = sess.ShortTitle
		}
	}

	ts := nowUTC()
	if !wasAttached && sess.Attached {
		sess.UpdatedAt = ts
		if err := h.store.UpsertSession(ctx, sess); err != nil {
			return protocol.AgentSendResponse{}, err
		}
		_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})
		h.refreshAttachedTargets(ctx, sess)
		h.hydrateSessionHistory(ctx, sess, true)
	}
	atts := make([]protocol.Attachment, 0, len(in.Files))
	for _, f := range in.Files {
		attID := h.nextID("att")
		safeName := sanitizeFilename(f.Name)
		mt, kind, w, ht := detectMimeAndKind(safeName, f.MimeType, f.Data)

		dir := filepath.Join(h.mediaRoot(), "outbox", attID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return protocol.AgentSendResponse{}, fmt.Errorf("create outbox dir: %w", err)
		}
		dst := filepath.Join(dir, safeName)
		if err := os.WriteFile(dst, f.Data, 0o600); err != nil {
			return protocol.AgentSendResponse{}, fmt.Errorf("write outbox file: %w", err)
		}
		absDst, err := filepath.Abs(dst)
		if err != nil {
			absDst = dst
		}

		att := protocol.Attachment{
			ID:        attID,
			Kind:      kind,
			Name:      safeName,
			MimeType:  mt,
			Size:      int64(len(f.Data)),
			URL:       "/v1/media/" + attID,
			LocalPath: absDst,
			Width:     w,
			Height:    ht,
			CreatedAt: ts,
		}
		if err := h.store.UpsertMedia(ctx, sess.ID, "outbox", absDst, att); err != nil {
			return protocol.AgentSendResponse{}, err
		}
		atts = append(atts, att)
	}

	isFinal := true
	markdown := caption
	if markdown == "" {
		markdown = summarizeAttachmentsLabel(atts)
	}
	item := protocol.TimelineItem{
		ID:          h.nextID("tl"),
		Type:        protocol.TimelineAssistant,
		TS:          ts,
		Markdown:    markdown,
		IsFinal:     &isFinal,
		Attachments: atts,
	}
	if err := h.store.AppendTimelineItem(ctx, sess.ID, item); err != nil {
		return protocol.AgentSendResponse{}, err
	}

	sess.Preview = provider.ClipLine(markdown, 80)
	if sess.Attached {
		sess.UnreadCount++
	}
	sess.UpdatedAt = ts
	h.populateSessionCapabilities(&sess)
	if err := h.store.UpsertSession(ctx, sess); err != nil {
		return protocol.AgentSendResponse{}, err
	}

	ev, err := h.emit(ctx, protocol.EventTimelineAppend, sess.ID, map[string]any{"item": item})
	if err != nil {
		return protocol.AgentSendResponse{}, err
	}
	_, _ = h.emit(ctx, protocol.EventSessionUpsert, sess.ID, map[string]any{"session": sess})

	if in.Notify {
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
		h.updateLiveActivityAsync(ctx, sess, sess.Preview, "")
	}

	return protocol.AgentSendResponse{
		OK:          true,
		SessionID:   sess.ID,
		Session:     sess,
		Item:        item,
		Attachments: atts,
	}, nil
}

// AgentSessionControl lets a running agent CLI proactively attach (join), rename, or detach (leave)
// its own session in the iOS workbench without killing tmux.
func (h *Hub) AgentSessionControl(ctx context.Context, req protocol.AgentSessionControlRequest) (protocol.AgentSessionControlResponse, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		return protocol.AgentSessionControlResponse{}, fmt.Errorf("%w: action is required", ErrBadRequest)
	}
	sess, err := h.resolveSessionByIDOrPane(ctx, req.SessionID, req.MachineID, req.PaneID)
	if err != nil {
		return protocol.AgentSessionControlResponse{}, err
	}

	var patch protocol.PatchSessionRequest
	switch action {
	case "attach", "join":
		yes := true
		patch.Attached = &yes
		if v := strings.TrimSpace(req.Name); v != "" {
			patch.ShortTitle = &v
		}
		if v := strings.TrimSpace(req.Title); v != "" {
			patch.Title = &v
		}
		if v := strings.TrimSpace(req.TaskTitle); v != "" {
			patch.TaskTitle = &v
		}
		patch.Pinned = req.Pinned
		patch.Muted = req.Muted
	case "detach", "leave":
		no := false
		patch.Attached = &no
	case "rename":
		if strings.TrimSpace(req.Name) == "" && strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.TaskTitle) == "" {
			return protocol.AgentSessionControlResponse{}, fmt.Errorf("%w: name, title, or taskTitle is required for rename", ErrBadRequest)
		}
		if v := strings.TrimSpace(req.Name); v != "" {
			patch.ShortTitle = &v
		}
		if v := strings.TrimSpace(req.Title); v != "" {
			patch.Title = &v
		}
		if v := strings.TrimSpace(req.TaskTitle); v != "" {
			patch.TaskTitle = &v
		}
	default:
		return protocol.AgentSessionControlResponse{}, fmt.Errorf("%w: unsupported agent session action %q", ErrBadRequest, action)
	}

	updated, err := h.PatchSession(ctx, sess.ID, patch)
	if err != nil {
		return protocol.AgentSessionControlResponse{}, err
	}
	return protocol.AgentSessionControlResponse{
		OK:      true,
		Session: updated,
	}, nil
}

// GetMediaFile returns an attachment's metadata and on-disk path for HTTP streaming.
func (h *Hub) GetMediaFile(ctx context.Context, mediaID string) (protocol.Attachment, string, error) {
	att, path, _, err := h.store.GetMedia(ctx, mediaID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.Attachment{}, "", ErrMediaNotFound
		}
		return protocol.Attachment{}, "", err
	}
	return att, path, nil
}

func summarizeAttachmentsLabel(atts []protocol.Attachment) string {
	if len(atts) == 0 {
		return ""
	}
	imgCount := 0
	for _, a := range atts {
		if a.Kind == protocol.AttachmentImage {
			imgCount++
		}
	}
	if imgCount == len(atts) {
		if imgCount == 1 {
			return fmt.Sprintf("[图片] %s", atts[0].Name)
		}
		return fmt.Sprintf("[%d 张图片] %s 等", imgCount, atts[0].Name)
	}
	if len(atts) == 1 {
		return fmt.Sprintf("[文件] %s", atts[0].Name)
	}
	return fmt.Sprintf("[%d 个附件] %s 等", len(atts), atts[0].Name)
}
