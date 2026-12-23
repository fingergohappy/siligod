package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/fingergohappy/siligod/internal/protocol"
)

var (
	wsPingInterval = 15 * time.Second
	wsPongTimeout  = 5 * time.Second
)

func (s *Server) handleClientWS(w http.ResponseWriter, r *http.Request) {
	var afterSeq int64
	if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, protocol.ErrBadRequest, "invalid after_seq parameter", nil)
			return
		}
		afterSeq = n
	}

	// Extract client deviceId and subscribe BEFORE sending HTTP 101 Switching Protocols
	// so online presence & live event delivery are guaranteed active by the time Dial returns.
	deviceID := strings.TrimSpace(r.Header.Get("X-SiliGo-Device-ID"))
	if deviceID == "" {
		deviceID = strings.TrimSpace(r.Header.Get("X-Silico-Device-ID"))
	}
	if deviceID == "" {
		deviceID = strings.TrimSpace(r.URL.Query().Get("device_id"))
	}
	subID, liveCh, cancelLive := s.hub.SubscribeEventsWithDevice(deviceID)
	defer cancelLive()

	// Native iOS URLSessionWebSocketTask sends no Origin header; auth is enforced by Bearer Token.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Single outbound channel serialized by one writer goroutine.
	outCh := make(chan protocol.EventEnvelope, 256)
	enqueue := func(ev protocol.EventEnvelope) bool {
		select {
		case outCh <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}

	// Track per-connection terminal subscriptions so all are cleaned up synchronously on unsubscribe/disconnect.
	var termMu sync.Mutex
	termCancels := make(map[string]func())
	cleanupAllTerm := func() {
		termMu.Lock()
		stops := make([]func(), 0, len(termCancels))
		for sid, stop := range termCancels {
			stops = append(stops, stop)
			delete(termCancels, sid)
		}
		termMu.Unlock()
		for _, stop := range stops {
			stop()
		}
	}
	defer cleanupAllTerm()

	subscribeTerm := func(sessionID string) {
		if strings.TrimSpace(sessionID) == "" {
			return
		}
		termMu.Lock()
		if _, exists := termCancels[sessionID]; exists {
			termMu.Unlock()
			return
		}
		subCtx, subCancel := context.WithCancel(ctx)
		done := make(chan struct{})
		termCancels[sessionID] = func() {
			subCancel()
			<-done
		}
		termMu.Unlock()

		_, frameCh, cancelHubSub := s.hub.SubscribeTerminal(sessionID)
		go func() {
			defer close(done)
			defer cancelHubSub()
			for {
				select {
				case <-subCtx.Done():
					return
				case frame := <-frameCh:
					select {
					case outCh <- frame:
					case <-subCtx.Done():
						return
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}

	unsubscribeTerm := func(sessionID string) {
		termMu.Lock()
		stop, ok := termCancels[sessionID]
		if ok {
			delete(termCancels, sessionID)
		}
		termMu.Unlock()
		if ok && stop != nil {
			stop()
		}
	}

	// Dedicated writer goroutine (coder/websocket forbids concurrent writes).
	// Started BEFORE replay so large replays (>cap(outCh)) can drain without deadlocking.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-outCh:
				writeCtx, writeCancel := context.WithTimeout(ctx, 10*time.Second)
				err := wsjson.Write(writeCtx, conn, ev)
				writeCancel()
				if err != nil {
					cancel()
					_ = conn.CloseNow()
					return
				}
			}
		}
	}()

	// Replay missed events and forward live durable events strictly newer than lastSentSeq
	// inside a background goroutine so the reader and ping loops start immediately.
	forwardDone := make(chan struct{})
	go func() {
		defer close(forwardDone)
		var lastSentSeq int64
		if afterSeq > 0 {
			evResp, err := s.hub.EventsSince(ctx, afterSeq, 1000)
			if err == nil {
				if evResp.ResyncRequired {
					payload, _ := json.Marshal(protocol.ResyncRequiredPayload{
						AfterSeq:       afterSeq,
						MinRetainedSeq: evResp.MinRetainedSeq,
						LatestSeq:      evResp.LatestSeq,
					})
					if !enqueue(protocol.EventEnvelope{
						Seq:     0,
						TS:      time.Now().UTC().Format(time.RFC3339),
						Type:    protocol.EventResyncRequired,
						Payload: payload,
					}) {
						return
					}
					lastSentSeq = evResp.LatestSeq
				} else {
					for _, ev := range evResp.Events {
						if !enqueue(ev) {
							return
						}
						if ev.Seq > lastSentSeq {
							lastSentSeq = ev.Seq
						}
					}
				}
			}
		}

		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-liveCh:
				if ev.Seq > 0 && ev.Seq <= lastSentSeq {
					continue
				}
				if ev.Seq > lastSentSeq {
					lastSentSeq = ev.Seq
				}
				if !enqueue(ev) {
					return
				}
			}
		}
	}()

	// Periodic WebSocket Ping detects half-open / iOS-suspended TCP connections so onlineClients clears promptly.
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		interval := wsPingInterval
		timeout := wsPongTimeout
		if interval <= 0 {
			return
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pCtx, pCancel := context.WithTimeout(ctx, timeout)
				err := conn.Ping(pCtx)
				pCancel()
				if err != nil {
					cancel()
					_ = conn.CloseNow()
					return
				}
			}
		}
	}()

	// Reader loop handles upstream client control messages.
	for {
		var msg protocol.ClientWSMessage
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			cancel()
			_ = conn.CloseNow()
			<-forwardDone
			<-writerDone
			<-pingDone
			return
		}
		switch msg.Type {
		case "ping":
			health, _ := s.hub.Health(ctx)
			payload, _ := json.Marshal(map[string]any{"latestSeq": health.LatestSeq})
			enqueue(protocol.EventEnvelope{
				Seq:     0,
				TS:      time.Now().UTC().Format(time.RFC3339),
				Type:    protocol.EventPong,
				Payload: payload,
			})
		case "session.focus":
			s.hub.SetClientFocus(subID, msg.SessionID)
		case "client.state":
			s.hub.SetClientState(subID, msg.State)
		case "terminal.subscribe":
			subscribeTerm(msg.SessionID)
		case "terminal.unsubscribe":
			unsubscribeTerm(msg.SessionID)
		case "terminal.input":
			if msg.SessionID != "" {
				if msg.DataBase64 != "" {
					if raw, err := base64.StdEncoding.DecodeString(msg.DataBase64); err == nil && len(raw) > 0 {
						_ = s.hub.SendTerminalRawInput(ctx, msg.SessionID, raw)
					}
				} else if len(msg.Keys) > 0 || msg.Text != "" {
					_ = s.hub.SendKeys(ctx, msg.SessionID, protocol.SendKeysRequest{
						Keys: msg.Keys,
						Text: msg.Text,
					})
				}
			}
		case "terminal.resize":
			if msg.SessionID != "" && msg.Cols > 0 && msg.Rows > 0 {
				_ = s.hub.ResizeTerminal(ctx, msg.SessionID, msg.Cols, msg.Rows)
			}
		}
	}
}

// handleNodeWS delegates to cluster.HubBridge when attached, or falls back to standalone HMAC handshake.
func (s *Server) handleNodeWS(w http.ResponseWriter, r *http.Request) {
	if s.clusterBridge != nil {
		s.clusterBridge.HandleNodeWS(w, r)
		return
	}
	nodeID := strings.TrimSpace(r.Header.Get("X-SiliGo-Node-ID"))
	tsHeader := r.Header.Get("X-SiliGo-Timestamp")
	sigHeader := r.Header.Get("X-SiliGo-Signature")
	if nodeID == "" {
		writeError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, "missing X-SiliGo-Node-ID header", nil)
		return
	}
	if err := VerifyHMAC(s.clusterSecret, nodeID+":"+tsHeader, sigHeader, tsHeader, time.Now(), DefaultMaxHMACSkew); err != nil {
		writeError(w, http.StatusUnauthorized, protocol.ErrUnauthorized, err.Error(), nil)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	defer conn.CloseNow()

	ctx := r.Context()
	_ = wsjson.Write(ctx, conn, map[string]any{
		"type":   "node.welcome",
		"nodeId": nodeID,
		"ts":     time.Now().UTC().Format(time.RFC3339),
	})

	// Hold connection open until node closes or context cancels.
	for {
		var frame map[string]any
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			return
		}
		if frame["type"] == "ping" {
			_ = wsjson.Write(ctx, conn, map[string]any{
				"type": "pong",
				"ts":   time.Now().UTC().Format(time.RFC3339),
			})
		}
	}
}
