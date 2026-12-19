package cluster

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

// ErrNodeOffline is returned when attempting an RPC against a disconnected node.
var ErrNodeOffline = errors.New("cluster node offline")

// NodeInfo summarizes a known remote node's metadata and live status.
type NodeInfo struct {
	NodeID      string
	Hostname    string
	Platform    string
	Arch        string
	TailscaleIP string
	BootID      string
	Online      bool
	ConnectedAt time.Time
}

type pendingRPC struct {
	ch chan rpcResult
}

type rpcResult struct {
	raw json.RawMessage
	err error
}

type connectedNode struct {
	nodeID            string
	conn              *websocket.Conn
	outCh             chan HubToNodeFrame
	cancel            context.CancelFunc
	notifiedConnected bool

	mu      sync.Mutex
	pending map[string]*pendingRPC
}

func (n *connectedNode) send(frame HubToNodeFrame) bool {
	select {
	case n.outCh <- frame:
		return true
	default:
		return false
	}
}

func (n *connectedNode) failAllPending(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, p := range n.pending {
		select {
		case p.ch <- rpcResult{err: err}:
		default:
		}
		delete(n.pending, id)
	}
}

// RemoteTerminalFrame carries lossless terminal output & geometry forwarded from a Remote Node.
type RemoteTerminalFrame struct {
	NodeID   string
	PaneID   string
	Data     []byte
	Cols     int
	Rows     int
	Snapshot bool
}

// HubBridge manages Hub <-> Remote Node WebSocket connections, HMAC auth, heartbeats, and RPCs.
type HubBridge struct {
	clusterSecret string

	OnNodeConnected    func(info NodeInfo)
	OnNodeDisconnected func(nodeID string)
	OnHook             func(nodeID string, providerID protocol.ProviderID, payload map[string]any)
	OnEntries          func(nodeID, sessionID, paneID string, entries []provider.ChatEntry)
	OnTerminalFrame    func(nodeID, paneID, data string)
	OnTerminalFrameRaw func(frame RemoteTerminalFrame)

	mu        sync.RWMutex
	nodes     map[string]*connectedNode
	knownInfo map[string]NodeInfo
	stopCh    chan struct{}
	stopOnce  sync.Once
}

// NewHubBridge creates a HubBridge authenticated with clusterSecret.
func NewHubBridge(clusterSecret string) *HubBridge {
	b := &HubBridge{
		clusterSecret: clusterSecret,
		nodes:         make(map[string]*connectedNode),
		knownInfo:     make(map[string]NodeInfo),
		stopCh:        make(chan struct{}),
	}
	go b.heartbeatLoop()
	return b
}

// Close shuts down all active node connections and stops the heartbeat loop.
func (b *HubBridge) Close() {
	b.stopOnce.Do(func() {
		close(b.stopCh)
	})
	b.mu.Lock()
	conns := make([]*connectedNode, 0, len(b.nodes))
	for id, cn := range b.nodes {
		conns = append(conns, cn)
		delete(b.nodes, id)
	}
	b.mu.Unlock()

	for _, cn := range conns {
		cn.failAllPending(ErrNodeOffline)
		cn.cancel()
		_ = cn.conn.Close(websocket.StatusGoingAway, "hub shutdown")
	}
}

func (b *HubBridge) heartbeatLoop() {
	ticker := time.NewTicker(HeartbeatEvery)
	defer ticker.Stop()
	for {
		select {
		case <-b.stopCh:
			return
		case <-ticker.C:
			b.mu.RLock()
			conns := make([]*connectedNode, 0, len(b.nodes))
			for _, cn := range b.nodes {
				conns = append(conns, cn)
			}
			b.mu.RUnlock()

			for _, cn := range conns {
				go func(n *connectedNode) {
					pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if err := n.conn.Ping(pingCtx); err != nil {
						n.cancel()
						_ = n.conn.CloseNow()
					}
				}(cn)
			}
		}
	}
}

// HandleNodeWS authenticates and serves an incoming `/ws/node` WebSocket upgrade from a Remote Node.
func (b *HubBridge) HandleNodeWS(w http.ResponseWriter, r *http.Request) {
	rawNode := strings.TrimSpace(r.Header.Get("X-SiliGo-Node-ID"))
	tsHeader := strings.TrimSpace(r.Header.Get("X-SiliGo-Timestamp"))
	sigHeader := strings.TrimSpace(r.Header.Get("X-SiliGo-Signature"))

	if rawNode == "" || verifyClusterHMAC(b.clusterSecret, rawNode+":"+tsHeader, sigHeader, tsHeader, time.Now()) != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"invalid cluster node handshake"}}`))
		return
	}

	nodeID := SanitizeNodeName(rawNode)
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(MaxWSPayloadSize)

	ctx, cancel := context.WithCancel(r.Context())
	cn := &connectedNode{
		nodeID:  nodeID,
		conn:    conn,
		outCh:   make(chan HubToNodeFrame, 128),
		cancel:  cancel,
		pending: make(map[string]*pendingRPC),
	}

	// Seamless same-node replacement (critical for laptop sleep/wake instant reconnect).
	b.mu.Lock()
	prev := b.nodes[nodeID]
	b.nodes[nodeID] = cn
	info := b.knownInfo[nodeID]
	info.NodeID = nodeID
	info.Online = true
	info.ConnectedAt = time.Now().UTC()
	b.knownInfo[nodeID] = info
	b.mu.Unlock()

	if prev != nil && prev != cn {
		prev.failAllPending(ErrNodeOffline)
		prev.cancel()
		_ = prev.conn.Close(websocket.StatusNormalClosure, "replaced by newer connection")
	}

	// Dedicated serialized writer goroutine.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-ctx.Done():
				return
			case frame := <-cn.outCh:
				writeCtx, wCancel := context.WithTimeout(ctx, 10*time.Second)
				err := wsjson.Write(writeCtx, conn, frame)
				wCancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Emit immediate welcome frame (matches PROTOCOL.md & M1 handshake test).
	cn.send(HubToNodeFrame{
		Type:   "node.welcome",
		NodeID: nodeID,
		TS:     time.Now().UTC().Format(time.RFC3339),
	})

	defer func() {
		cancel()
		<-writerDone
		_ = conn.CloseNow()
		cn.failAllPending(ErrNodeOffline)

		// Race guard: only mark offline if this socket is still the active connection for nodeID.
		disconnected := false
		b.mu.Lock()
		if b.nodes[nodeID] == cn {
			delete(b.nodes, nodeID)
			ki := b.knownInfo[nodeID]
			ki.Online = false
			b.knownInfo[nodeID] = ki
			disconnected = true
		}
		b.mu.Unlock()
		if disconnected && b.OnNodeDisconnected != nil {
			b.OnNodeDisconnected(nodeID)
		}
	}()

	for {
		var frame NodeToHubFrame
		if err := wsjson.Read(ctx, conn, &frame); err != nil {
			return
		}
		switch frame.Type {
		case "hello":
			b.mu.Lock()
			ki := b.knownInfo[nodeID]
			ki.NodeID = nodeID
			if frame.Hostname != "" {
				ki.Hostname = frame.Hostname
			}
			if frame.Platform != "" {
				ki.Platform = frame.Platform
			}
			if frame.Arch != "" {
				ki.Arch = frame.Arch
			}
			if frame.TailscaleIP != "" {
				ki.TailscaleIP = frame.TailscaleIP
			}
			if frame.BootID != "" {
				ki.BootID = frame.BootID
			}
			ki.Online = true
			b.knownInfo[nodeID] = ki
			fire := !cn.notifiedConnected
			cn.notifiedConnected = true
			b.mu.Unlock()
			if fire && b.OnNodeConnected != nil {
				go b.OnNodeConnected(ki)
			}

		case "ping":
			cn.send(HubToNodeFrame{Type: "pong", TS: time.Now().UTC().Format(time.RFC3339)})

		case "rpc_res":
			cn.mu.Lock()
			p := cn.pending[frame.ID]
			delete(cn.pending, frame.ID)
			cn.mu.Unlock()
			if p != nil {
				if frame.OK {
					p.ch <- rpcResult{raw: frame.Result}
				} else {
					p.ch <- rpcResult{err: errors.New(frame.Error)}
				}
			}

		case "hook":
			if b.OnHook != nil {
				go b.OnHook(nodeID, frame.ProviderID, frame.Payload)
			}

		case "entries":
			if b.OnEntries != nil && len(frame.Entries) > 0 {
				go b.OnEntries(nodeID, frame.SessionID, frame.PaneID, frame.Entries)
			}

		case "terminal_frame":
			var rawBytes []byte
			if frame.DataBase64 != "" {
				if decoded, err := base64.StdEncoding.DecodeString(frame.DataBase64); err == nil {
					rawBytes = decoded
				}
			}
			if len(rawBytes) == 0 && frame.Data != "" {
				rawBytes = []byte(frame.Data)
			}
			if len(rawBytes) > 0 {
				if b.OnTerminalFrameRaw != nil {
					b.OnTerminalFrameRaw(RemoteTerminalFrame{
						NodeID:   nodeID,
						PaneID:   frame.PaneID,
						Data:     rawBytes,
						Cols:     frame.Cols,
						Rows:     frame.Rows,
						Snapshot: frame.Snapshot,
					})
				}
				if b.OnTerminalFrame != nil {
					b.OnTerminalFrame(nodeID, frame.PaneID, string(rawBytes))
				}
			}
		}
	}
}

// CallRPC invokes method on nodeID and decodes the JSON result into out (if non-nil).
func (b *HubBridge) CallRPC(ctx context.Context, nodeID, method string, params any, out any) error {
	b.mu.RLock()
	cn := b.nodes[SanitizeNodeName(nodeID)]
	b.mu.RUnlock()
	if cn == nil {
		return ErrNodeOffline
	}

	var rawParams json.RawMessage
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = raw
	}

	reqID := randomRPCID()
	pr := &pendingRPC{ch: make(chan rpcResult, 1)}
	cn.mu.Lock()
	cn.pending[reqID] = pr
	cn.mu.Unlock()

	if !cn.send(HubToNodeFrame{
		Type:   "rpc_req",
		ID:     reqID,
		Method: method,
		Params: rawParams,
	}) {
		cn.mu.Lock()
		delete(cn.pending, reqID)
		cn.mu.Unlock()
		return ErrNodeOffline
	}

	rpcCtx, cancel := context.WithTimeout(ctx, DefaultRPCTimeout)
	defer cancel()

	select {
	case res := <-pr.ch:
		if res.err != nil {
			return res.err
		}
		if out != nil && len(res.raw) > 0 {
			return json.Unmarshal(res.raw, out)
		}
		return nil
	case <-rpcCtx.Done():
		cn.mu.Lock()
		delete(cn.pending, reqID)
		cn.mu.Unlock()
		return fmt.Errorf("rpc %s on %s: %w", method, nodeID, rpcCtx.Err())
	}
}

// SyncSessions pushes the authoritative tracked session list to nodeID.
func (b *HubBridge) SyncSessions(nodeID string, sessions []TrackedSession) {
	b.mu.RLock()
	cn := b.nodes[SanitizeNodeName(nodeID)]
	b.mu.RUnlock()
	if cn != nil {
		cn.send(HubToNodeFrame{Type: "sync_sessions", Sessions: sessions})
	}
}

// ForgetPane instructs nodeID to drop cursor and fsnotify watch for paneID.
func (b *HubBridge) ForgetPane(nodeID, paneID string) {
	b.mu.RLock()
	cn := b.nodes[SanitizeNodeName(nodeID)]
	b.mu.RUnlock()
	if cn != nil {
		cn.send(HubToNodeFrame{Type: "forget_pane", PaneID: paneID})
	}
}

// SubscribeTerminal requests on-demand terminal output streaming for paneID on nodeID.
func (b *HubBridge) SubscribeTerminal(nodeID, paneID string) {
	b.mu.RLock()
	cn := b.nodes[SanitizeNodeName(nodeID)]
	b.mu.RUnlock()
	if cn != nil {
		cn.send(HubToNodeFrame{Type: "terminal_sub", PaneID: paneID})
	}
}

// UnsubscribeTerminal cancels on-demand terminal output streaming for paneID on nodeID.
func (b *HubBridge) UnsubscribeTerminal(nodeID, paneID string) {
	b.mu.RLock()
	cn := b.nodes[SanitizeNodeName(nodeID)]
	b.mu.RUnlock()
	if cn != nil {
		cn.send(HubToNodeFrame{Type: "terminal_unsub", PaneID: paneID})
	}
}

// Nodes returns MachineNode snapshots for all known remote nodes.
func (b *HubBridge) Nodes() []protocol.MachineNode {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]protocol.MachineNode, 0, len(b.knownInfo))
	for _, info := range b.knownInfo {
		role := "Node"
		if info.Platform != "" {
			role = "Node · " + info.Platform
		}
		name := info.Hostname
		if name == "" {
			name = info.NodeID
		}
		out = append(out, protocol.MachineNode{
			ID:          info.NodeID,
			Name:        name,
			Role:        role,
			OS:          info.Platform,
			TailscaleIP: info.TailscaleIP,
			Online:      info.Online,
			IsHub:       false,
		})
	}
	return out
}

// IsOnline reports whether nodeID currently has an active connection.
func (b *HubBridge) IsOnline(nodeID string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	_, ok := b.nodes[SanitizeNodeName(nodeID)]
	return ok
}

// NodeBootID returns the most recent boot ID reported by nodeID in its hello frame.
func (b *HubBridge) NodeBootID(nodeID string) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.knownInfo[SanitizeNodeName(nodeID)].BootID
}

func randomRPCID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "r_" + hex.EncodeToString(b[:])
}

func computeClusterHMAC(secret, msg string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(msg))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func verifyClusterHMAC(secret, msg, sigHeader, tsHeader string, now time.Time) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("cluster secret not configured")
	}
	tsSec, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return errors.New("invalid timestamp")
	}
	diff := now.Sub(time.Unix(tsSec, 0))
	if diff < 0 {
		diff = -diff
	}
	if diff > 5*time.Minute {
		return errors.New("timestamp expired")
	}
	want := computeClusterHMAC(secret, msg)
	if subtle.ConstantTimeCompare([]byte(sigHeader), []byte(want)) != 1 {
		return errors.New("signature mismatch")
	}
	return nil
}
