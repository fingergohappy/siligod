package cluster

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/fingergohappy/siligod/internal/filepreview"
	"github.com/fingergohappy/siligod/internal/gitdiff"
	"github.com/fingergohappy/siligod/internal/mux"
	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/usage"
	"github.com/fingergohappy/siligod/internal/watcher"
)

// NodeRunnerOptions configures a Remote Node worker (`siligod node`).
type NodeRunnerOptions struct {
	HubURL         string
	NodeID         string
	ClusterSecret  string
	HookListenAddr string // Loopback only (default 127.0.0.1:7393)
	HookSecret     string
	CursorPath     string
	Mux            mux.Multiplexer
	Registry       *provider.Registry
	Env            provider.EnvMap
}

// NodeRunner runs on a remote Linux/macOS host, maintaining a single outbound WS to Hub
// while serving local agent hooks, local transcript watching, and Hub RPCs.
type NodeRunner struct {
	opts    NodeRunnerOptions
	watcher *watcher.Watcher

	mu          sync.Mutex
	outCh       chan NodeToHubFrame
	termCancels map[string]context.CancelFunc
	hookSrv     *http.Server
	hookAddr    string
}

// NewNodeRunner constructs a Remote Node worker.
func NewNodeRunner(opts NodeRunnerOptions) *NodeRunner {
	if strings.TrimSpace(opts.NodeID) == "" {
		host, _ := os.Hostname()
		opts.NodeID = SanitizeNodeName(host)
	} else {
		opts.NodeID = SanitizeNodeName(opts.NodeID)
	}
	if strings.TrimSpace(opts.HookListenAddr) == "" {
		opts.HookListenAddr = "127.0.0.1:7393"
	}
	r := &NodeRunner{
		opts:        opts,
		termCancels: make(map[string]context.CancelFunc),
	}
	r.watcher = watcher.New(watcher.Options{
		Registry:   opts.Registry,
		CursorPath: opts.CursorPath,
		Env:        opts.Env,
		OnEntries: func(_ context.Context, t watcher.Target, entries []provider.ChatEntry) {
			r.sendToHub(NodeToHubFrame{
				Type:      "entries",
				SessionID: t.SessionID,
				PaneID:    t.PaneID,
				Entries:   entries,
			})
		},
	})
	return r
}

// HookAddr returns the bound loopback hook address after Start begins listening.
func (r *NodeRunner) HookAddr() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hookAddr
}

// Run starts the local hook HTTP server, transcript watcher, and outbound Hub WS reconnect loop until ctx cancels.
func (r *NodeRunner) Run(ctx context.Context) error {
	ensureCommonBinPaths()
	if r.opts.Registry != nil {
		for _, p := range r.opts.Registry.All() {
			p.WarmModelCatalog(r.opts.Env)
		}
	}

	if err := r.watcher.Start(ctx); err != nil {
		return err
	}
	defer r.watcher.Stop()

	if err := r.startHookServer(ctx); err != nil {
		return err
	}
	defer r.stopHookServer()

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			r.stopAllTerminals()
			return nil
		}
		connectedAt := time.Now()
		if err := r.dialAndServe(ctx); err != nil && ctx.Err() == nil {
			log.Printf("siligod node: hub connection ended: %v (retrying in %s)", err, backoff)
		}
		r.stopAllTerminals()

		if ctx.Err() != nil {
			return nil
		}
		if time.Since(connectedAt) > 10*time.Second {
			backoff = time.Second
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil
		}
		backoff = min(backoff*2, 15*time.Second)
	}
}

func (r *NodeRunner) startHookServer(ctx context.Context) error {
	m := http.NewServeMux()
	m.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"mode":   "node",
			"nodeId": r.opts.NodeID,
		})
	})
	m.HandleFunc("POST /internal/hook", func(w http.ResponseWriter, req *http.Request) {
		defer req.Body.Close()
		body, err := io.ReadAll(io.LimitReader(req.Body, 2<<20))
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if r.opts.HookSecret != "" {
			ts := req.Header.Get("X-SiliGo-Timestamp")
			sig := req.Header.Get("X-SiliGo-Signature")
			if verifyClusterHMAC(r.opts.HookSecret, ts+":"+string(body), sig, ts, time.Now()) != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		var payload map[string]any
		if json.Unmarshal(body, &payload) != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		provID := protocol.ProviderID(strings.TrimSpace(req.Header.Get("X-SiliGo-Provider")))
		if provID == "" {
			if s, ok := payload["provider"].(string); ok {
				provID = protocol.ProviderID(strings.TrimSpace(s))
			}
		}
		r.sendToHub(NodeToHubFrame{
			Type:       "hook",
			ProviderID: provID,
			Payload:    payload,
		})
		r.watcher.Kick(ctx)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	ln, err := net.Listen("tcp", r.opts.HookListenAddr)
	if err != nil {
		return fmt.Errorf("node hook listen %s: %w", r.opts.HookListenAddr, err)
	}
	srv := &http.Server{Handler: m, ReadHeaderTimeout: 10 * time.Second}
	r.mu.Lock()
	r.hookSrv = srv
	r.hookAddr = ln.Addr().String()
	r.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func (r *NodeRunner) stopHookServer() {
	r.mu.Lock()
	srv := r.hookSrv
	r.hookSrv = nil
	r.mu.Unlock()
	if srv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}
}

func (r *NodeRunner) dialAndServe(parent context.Context) error {
	dialCtx, dialCancel := context.WithTimeout(parent, 10*time.Second)
	defer dialCancel()

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	hdr := http.Header{}
	hdr.Set("X-SiliGo-Node-ID", r.opts.NodeID)
	hdr.Set("X-SiliGo-Timestamp", ts)
	hdr.Set("X-SiliGo-Signature", computeClusterHMAC(r.opts.ClusterSecret, r.opts.NodeID+":"+ts))
	conn, _, err := websocket.Dial(dialCtx, r.opts.HubURL, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		return err
	}
	log.Printf("siligod node: connected to hub %s as %s", r.opts.HubURL, r.opts.NodeID)
	conn.SetReadLimit(MaxWSPayloadSize)

	connCtx, cancel := context.WithCancel(parent)
	defer cancel()

	outCh := make(chan NodeToHubFrame, 128)
	r.mu.Lock()
	r.outCh = outCh
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		if r.outCh == outCh {
			r.outCh = nil
		}
		r.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "node disconnect")
	}()

	// Dedicated writer goroutine.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-connCtx.Done():
				return
			case frame := <-outCh:
				wCtx, wCancel := context.WithTimeout(connCtx, 10*time.Second)
				err := wsjson.Write(wCtx, conn, frame)
				wCancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Send hello immediately.
	host, _ := os.Hostname()
	r.sendToHub(NodeToHubFrame{
		Type:        "hello",
		NodeID:      r.opts.NodeID,
		Hostname:    host,
		Platform:    runtime.GOOS,
		Arch:        runtime.GOARCH,
		TailscaleIP: detectTailscaleIP(),
		BootID:      proc.ReadBootID(),
	})

	// 50s liveness watchdog breaks half-open TCP sockets after sleep/network switches.
	watchdog := time.AfterFunc(LivenessTimeout, func() {
		cancel()
		_ = conn.CloseNow()
	})
	defer watchdog.Stop()

	for {
		var frame HubToNodeFrame
		if err := wsjson.Read(connCtx, conn, &frame); err != nil {
			cancel()
			<-writerDone
			return err
		}
		watchdog.Reset(LivenessTimeout)

		switch frame.Type {
		case "rpc_req":
			go r.handleRPC(connCtx, frame)
		case "sync_sessions":
			targets := make([]watcher.Target, 0, len(frame.Sessions))
			for _, s := range frame.Sessions {
				targets = append(targets, watcher.Target{
					SessionID:       s.SessionID,
					PaneID:          s.PaneID,
					ProviderID:      s.ProviderID,
					NativeSessionID: s.NativeSessionID,
					TranscriptPath:  s.TranscriptPath,
					Cwd:             s.Cwd,
				})
			}
			r.watcher.SetTargets(targets)
			r.watcher.Kick(connCtx)
		case "kick_watcher":
			r.watcher.Kick(connCtx)
		case "forget_pane":
			r.watcher.Forget(frame.PaneID)
		case "terminal_sub":
			r.startTerminalSub(connCtx, frame.PaneID)
		case "terminal_unsub":
			r.stopTerminalSub(frame.PaneID)
		}
	}
}

func (r *NodeRunner) sendToHub(frame NodeToHubFrame) {
	r.mu.Lock()
	ch := r.outCh
	r.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- frame:
	default:
	}
}

func (r *NodeRunner) startTerminalSub(parent context.Context, paneID string) {
	if r.opts.Mux == nil || paneID == "" {
		return
	}
	r.mu.Lock()
	if _, exists := r.termCancels[paneID]; exists {
		r.mu.Unlock()
		return
	}
	subCtx, cancel := context.WithCancel(parent)
	r.termCancels[paneID] = cancel
	r.mu.Unlock()

	go func() {
		defer r.stopTerminalSub(paneID)
		frames, err := r.opts.Mux.StreamOutput(subCtx, paneID)
		if err != nil {
			return
		}
		for f := range frames {
			r.sendToHub(NodeToHubFrame{
				Type:       "terminal_frame",
				PaneID:     paneID,
				Data:       string(f.Data),
				DataBase64: base64.StdEncoding.EncodeToString(f.Data),
				Cols:       f.Cols,
				Rows:       f.Rows,
				Snapshot:   f.Snapshot,
				TS:         f.TS.Format(time.RFC3339),
			})
		}
	}()
}

func (r *NodeRunner) stopTerminalSub(paneID string) {
	r.mu.Lock()
	if c, ok := r.termCancels[paneID]; ok {
		c()
		delete(r.termCancels, paneID)
	}
	r.mu.Unlock()
}

func (r *NodeRunner) stopAllTerminals() {
	r.mu.Lock()
	for id, c := range r.termCancels {
		c()
		delete(r.termCancels, id)
	}
	r.mu.Unlock()
}

func (r *NodeRunner) handleRPC(ctx context.Context, req HubToNodeFrame) {
	res, err := r.dispatchRPC(ctx, req.Method, req.Params)
	if err != nil {
		r.sendToHub(NodeToHubFrame{Type: "rpc_res", ID: req.ID, OK: false, Error: err.Error()})
		return
	}
	raw, err := json.Marshal(res)
	if err != nil {
		r.sendToHub(NodeToHubFrame{Type: "rpc_res", ID: req.ID, OK: false, Error: err.Error()})
		return
	}
	r.sendToHub(NodeToHubFrame{Type: "rpc_res", ID: req.ID, OK: true, Result: raw})
}

func (r *NodeRunner) dispatchRPC(ctx context.Context, method string, rawParams json.RawMessage) (any, error) {
	switch method {
	case "listPanes":
		if r.opts.Mux == nil {
			return []mux.PaneInfo{}, nil
		}
		return r.opts.Mux.ListPanes(ctx)

	case "discoverPanes":
		if r.opts.Mux == nil || r.opts.Registry == nil {
			return []RemoteDetectedPane{}, nil
		}
		panes, err := r.opts.Mux.ListPanes(ctx)
		if err != nil {
			return nil, err
		}
		snap, _ := proc.SnapshotProcesses(ctx)
		out := []RemoteDetectedPane{}
		for _, p := range panes {
			var tree []proc.ProcNode
			if snap != nil {
				tree = snap.Subtree(p.Pid, 80)
			}
			hit := r.opts.Registry.DetectPane(provider.DetectContext{
				PaneID:      p.ID,
				PanePID:     p.Pid,
				PaneTTY:     p.Tty,
				FgCommand:   p.ForegroundCmd,
				Cwd:         p.Cwd,
				ProcessTree: tree,
			})
			if hit == nil {
				continue
			}
			det := RemoteDetectedPane{
				PaneID:        p.ID,
				PanePID:       p.Pid,
				PaneTTY:       p.Tty,
				Session:       p.Session,
				Window:        p.Window,
				WindowName:    p.WindowName,
				Index:         p.Index,
				Cwd:           p.Cwd,
				ProviderID:    hit.ProviderID,
				ProviderLabel: hit.Label,
				AgentPID:      hit.PID,
				Branch:        gitdiff.ReadBranchFast(p.Cwd),
			}
			if prov := r.opts.Registry.Get(hit.ProviderID); prov != nil {
				det.SupportsSendNow = prov.SendNowCapability(r.opts.Env).SupportsTrigger
				if ns := prov.ResolveNativeSession(ctx, p.ID, hit.PID, p.Cwd, false, r.opts.Env); ns != nil {
					det.SessionID = ns.SessionID
					det.TranscriptPath = ns.TranscriptPath
				}
				if det.TranscriptPath == "" {
					if ns := prov.ResolveNativeSession(ctx, p.ID, hit.PID, p.Cwd, true, r.opts.Env); ns != nil {
						if det.SessionID == "" {
							det.SessionID = ns.SessionID
						}
						if ns.TranscriptPath != "" {
							det.TranscriptPath = ns.TranscriptPath
							det.TranscriptFallback = true
						}
					}
				}
				if capper, ok := r.opts.Mux.(mux.Capturer); ok {
					if screen, capErr := capper.CapturePane(ctx, p.ID, 30, true); capErr == nil && screen != "" {
						if u := usage.ParseFromScreen(screen, string(hit.ProviderID), usage.ParseOptions{}); u != nil {
							if u.ContextUsedPct != nil {
								pct := *u.ContextUsedPct
								det.CtxPct = &pct
							}
							if qt, qp := usage.FormatQuotaText(u); qt != "" {
								det.QuotaText = qt
								det.QuotaPct = qp
							}
							if qws := usage.FormatQuotaWindows(u); len(qws) > 0 {
								det.Quotas = make([]protocol.QuotaWindow, len(qws))
								for i, q := range qws {
									det.Quotas[i] = protocol.QuotaWindow{
										Window:       q.Window,
										RemainingPct: q.RemainingPct,
										ResetIn:      q.ResetIn,
									}
								}
							}
						}
						if ms, msErr := prov.InspectModelState(ctx, p.ID, screen, det.TranscriptPath, r.opts.Env); msErr == nil {
							det.ModelID = ms.CurrentModelID
							if ms.CurrentModelLabel != "" {
								det.ModelLabel = ms.CurrentModelLabel
								det.ModelShort = ms.CurrentModelLabel
								for _, opt := range ms.Models {
									if (opt.ID == ms.CurrentModelID || opt.Label == ms.CurrentModelLabel) && opt.ShortLabel != "" {
										det.ModelShort = opt.ShortLabel
										break
									}
								}
							}
							det.Effort = ms.CurrentEffort
						}
						busy, interrupted := usage.DetectScreenActivity(screen, string(hit.ProviderID))
						det.ScreenBusy = &busy
						det.ScreenInterrupted = interrupted
						bgSnap := usage.DetectScreenBackgroundTasks(screen, string(hit.ProviderID))
						det.ScreenBackground = &bgSnap
					}
				}
			}
			out = append(out, det)
		}
		return out, nil

	case "createPane":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p CreatePaneParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		pane, err := r.opts.Mux.CreatePane(ctx, mux.CreatePaneOpts{
			Session:    p.Session,
			WindowName: p.WindowName,
			Cwd:        p.Cwd,
			Command:    p.Command,
		})
		if err != nil {
			return nil, err
		}
		return CreatePaneResult{Pane: pane}, nil

	case "killPane":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p KillPaneParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, r.opts.Mux.KillPane(ctx, p.PaneID)

	case "sendText":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p SendTextParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		if rich, ok := r.opts.Mux.(mux.RichTextSender); ok {
			err := rich.SendTextWithOpts(ctx, p.PaneID, p.Text, mux.SendTextOptions{
				Enter:          p.Enter,
				EnterDelay:     time.Duration(p.EnterDelayMs) * time.Millisecond,
				BracketedPaste: p.BracketedPaste,
				SubmitKeys:     p.SubmitKeys,
			})
			return map[string]bool{"ok": err == nil}, err
		}
		err := r.opts.Mux.SendText(ctx, p.PaneID, p.Text, time.Duration(p.EnterDelayMs)*time.Millisecond)
		return map[string]bool{"ok": err == nil}, err

	case "sendKeys":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p SendKeysParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		err := r.opts.Mux.SendKey(ctx, p.PaneID, p.Keys...)
		return map[string]bool{"ok": err == nil}, err

	case "sendRawInput":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p SendRawInputParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(p.DataBase64)
		if err != nil {
			return nil, fmt.Errorf("invalid base64: %w", err)
		}
		if rawSender, ok := r.opts.Mux.(mux.RawInputSender); ok {
			err = rawSender.SendRawInput(ctx, p.PaneID, raw)
			return map[string]bool{"ok": err == nil}, err
		}
		return nil, errors.New("mux does not support raw PTY input")

	case "captureTerminalSnapshot":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p CaptureTerminalSnapshotParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		if snap, ok := r.opts.Mux.(mux.TerminalSnapshotter); ok {
			frame, err := snap.CaptureTerminalSnapshot(ctx, p.PaneID)
			if err != nil {
				return nil, err
			}
			return CaptureTerminalSnapshotResult{
				DataBase64: base64.StdEncoding.EncodeToString(frame.Data),
				Cols:       frame.Cols,
				Rows:       frame.Rows,
			}, nil
		}
		return CaptureTerminalSnapshotResult{}, nil

	case "resizePane":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p ResizePaneParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		if resizer, ok := r.opts.Mux.(mux.PaneResizer); ok {
			err := resizer.ResizePane(ctx, p.PaneID, p.Cols, p.Rows)
			return map[string]bool{"ok": err == nil}, err
		}
		return map[string]bool{"ok": false}, errors.New("mux does not support pane resize")

	case "restorePaneSize":
		if r.opts.Mux == nil {
			return nil, errors.New("mux not configured")
		}
		var p RestorePaneSizeParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		if restorer, ok := r.opts.Mux.(mux.PaneResizeRestorer); ok {
			err := restorer.RestorePaneSize(ctx, p.PaneID)
			return map[string]bool{"ok": err == nil}, err
		}
		return map[string]bool{"ok": true}, nil

	case "captureScreen":
		var p CaptureScreenParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		if capper, ok := r.opts.Mux.(mux.Capturer); ok {
			txt, err := capper.CapturePane(ctx, p.PaneID, p.Lines, p.KeepANSI)
			if err != nil {
				return nil, err
			}
			return CaptureScreenResult{Text: txt}, nil
		}
		return CaptureScreenResult{}, nil

	case "fetchHistory":
		var p FetchHistoryParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		prov := r.opts.Registry.Get(p.ProviderID)
		if prov == nil {
			return nil, fmt.Errorf("unknown provider %q", p.ProviderID)
		}
		if p.TranscriptPath == "" {
			if ns := prov.ResolveNativeSession(ctx, p.PaneID, p.AgentPID, p.Cwd, false, r.opts.Env); ns != nil {
				if p.SessionID == "" {
					p.SessionID = ns.SessionID
				}
				p.TranscriptPath = ns.TranscriptPath
			}
		}
		if p.TranscriptPath == "" {
			if ns := prov.ResolveNativeSession(ctx, p.PaneID, p.AgentPID, p.Cwd, true, r.opts.Env); ns != nil {
				if p.SessionID == "" {
					p.SessionID = ns.SessionID
				}
				p.TranscriptPath = ns.TranscriptPath
			}
		}
		ref := provider.TranscriptRef{
			PaneID:         p.PaneID,
			SessionID:      p.SessionID,
			TranscriptPath: p.TranscriptPath,
			Cwd:            p.Cwd,
		}
		entries, src, err := prov.FetchHistory(ctx, ref, p.Limit, r.opts.Env)
		if err != nil {
			return nil, err
		}
		var bgTasks []protocol.BackgroundTaskItem
		if bgProv, ok := prov.(provider.BackgroundHistoryProvider); ok {
			if src != "" && ref.TranscriptPath == "" {
				ref.TranscriptPath = src
			}
			bgTasks, _ = bgProv.FetchBackgroundTasks(ctx, ref, r.opts.Env)
		}
		return FetchHistoryResult{Entries: entries, BackgroundTasks: bgTasks, Source: src}, nil

	case "getModels":
		var p GetModelsParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		prov := r.opts.Registry.Get(p.ProviderID)
		if prov == nil {
			return nil, fmt.Errorf("unknown provider %q", p.ProviderID)
		}
		return prov.InspectModelState(ctx, p.PaneID, p.ScreenTail, p.TranscriptPath, r.opts.Env)

	case "getCommands":
		var p GetCommandsParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		prov := r.opts.Registry.Get(p.ProviderID)
		if prov == nil {
			return nil, fmt.Errorf("unknown provider %q", p.ProviderID)
		}
		cmds := append(prov.BuiltinCommands(), prov.DiscoverCommands(p.Cwd, p.TranscriptPath, r.opts.Env)...)
		var keys []string
		for _, sc := range prov.Shortcuts() {
			if sc.Label != "" {
				keys = append(keys, sc.Label)
			}
		}
		capInfo := prov.SendNowCapability(r.opts.Env)
		label := capInfo.Label
		if label == "" {
			label = "立即发送"
		}
		return GetCommandsResult{
			Commands:        cmds,
			Keys:            keys,
			SupportsSendNow: capInfo.SupportsTrigger,
			SendNowLabel:    label,
		}, nil

	case "sendNowTrigger":
		if r.opts.Mux == nil || r.opts.Registry == nil {
			return nil, errors.New("mux or registry not configured")
		}
		var p SendNowTriggerParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		prov := r.opts.Registry.Get(p.ProviderID)
		if prov == nil {
			return nil, fmt.Errorf("unknown provider %q", p.ProviderID)
		}
		capInfo := prov.SendNowCapability(r.opts.Env)
		if !capInfo.SupportsTrigger || len(capInfo.TriggerKeys) == 0 {
			return SendNowTriggerResult{OK: false, Supported: false}, nil
		}
		if err := r.opts.Mux.SendKey(ctx, p.PaneID, capInfo.TriggerKeys...); err != nil {
			return nil, err
		}
		return SendNowTriggerResult{OK: true, Supported: true, Keys: capInfo.TriggerKeys}, nil

	case "getDiff":
		var p GetDiffParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		isRepo, branch, files, add, del, err := gitdiff.ComputeRepo(ctx, p.Cwd)
		if err != nil {
			return nil, err
		}
		return GetDiffResult{IsGitRepo: isRepo, Branch: branch, Files: files, Additions: add, Deletions: del}, nil

	case "readFile":
		var p ReadFileParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		return filepreview.Read(ctx, p.Cwd, filepreview.Request{
			Path:           p.Path,
			StartLine:      p.StartLine,
			Limit:          p.Limit,
			HighlightStart: p.HighlightStart,
			Mode:           p.Mode,
		}), nil

	case "listDirs":
		var p ListDirsParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		return filepreview.ListDirs(p.Path, p.ShowHidden), nil

	case "createDir":
		var p CreateDirParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		return filepreview.CreateDir(p.Path)

	case "anchorSession":
		var p AnchorSessionParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		r.watcher.AnchorNow(ctx, watcher.Target{
			SessionID:       p.Session.SessionID,
			PaneID:          p.Session.PaneID,
			ProviderID:      p.Session.ProviderID,
			NativeSessionID: p.Session.NativeSessionID,
			TranscriptPath:  p.Session.TranscriptPath,
			Cwd:             p.Session.Cwd,
		})
		return map[string]bool{"ok": true}, nil

	case "createTmuxSession":
		admin, ok := r.opts.Mux.(mux.TmuxAdmin)
		if !ok {
			return nil, errors.New("tmux admin not supported by mux")
		}
		var p CreateTmuxSessionParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		pane, screen, err := admin.CreateSession(ctx, p.Name, p.WindowName, p.Cwd, p.Command, p.WaitMs)
		if err != nil {
			return nil, err
		}
		return TmuxPaneActionResult{Pane: pane, ScreenTail: screen}, nil

	case "createTmuxWindow":
		admin, ok := r.opts.Mux.(mux.TmuxAdmin)
		if !ok {
			return nil, errors.New("tmux admin not supported by mux")
		}
		var p CreateTmuxWindowParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		pane, screen, err := admin.CreateWindow(ctx, p.Session, p.WindowName, p.Cwd, p.Command, p.WaitMs)
		if err != nil {
			return nil, err
		}
		return TmuxPaneActionResult{Pane: pane, ScreenTail: screen}, nil

	case "runTmuxCommand":
		admin, ok := r.opts.Mux.(mux.TmuxAdmin)
		if !ok {
			return nil, errors.New("tmux admin not supported by mux")
		}
		var p RunTmuxCommandParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		pane, screen, err := admin.RunCommandInPane(ctx, p.PaneID, p.Command, p.WaitMs, p.CaptureLines)
		if err != nil {
			return nil, err
		}
		return TmuxPaneActionResult{Pane: pane, ScreenTail: screen}, nil

	case "killTmuxSession":
		admin, ok := r.opts.Mux.(mux.TmuxAdmin)
		if !ok {
			return nil, errors.New("tmux admin not supported by mux")
		}
		var p KillTmuxSessionParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, admin.KillSession(ctx, p.Name)

	case "saveInboxFile":
		var p SaveInboxFileParams
		if err := json.Unmarshal(rawParams, &p); err != nil {
			return nil, err
		}
		baseDir := os.TempDir()
		if r.opts.CursorPath != "" {
			baseDir = filepath.Dir(r.opts.CursorPath)
		}
		sessDir := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return '_'
		}, strings.TrimSpace(p.SessionID))
		if sessDir == "" {
			sessDir = "default"
		}
		safeName := filepath.Base(strings.ReplaceAll(strings.TrimSpace(p.FileName), "\\", "/"))
		if safeName == "" || safeName == "." || safeName == "/" {
			safeName = "file"
		}
		dir := filepath.Join(baseDir, "media", "inbox", sessDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		fileName := safeName
		if p.AttachmentID != "" {
			fileName = p.AttachmentID + "_" + safeName
		}
		dst := filepath.Join(dir, fileName)
		if err := os.WriteFile(dst, p.Data, 0o600); err != nil {
			return nil, err
		}
		absDst, err := filepath.Abs(dst)
		if err != nil {
			absDst = dst
		}
		return SaveInboxFileResult{LocalPath: absDst}, nil

	default:
		return nil, fmt.Errorf("unsupported cluster rpc method %q", method)
	}
}

func ensureCommonBinPaths() {
	cur := os.Getenv("PATH")
	home, _ := os.UserHomeDir()
	extras := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home != "" {
		extras = append(extras, filepath.Join(home, ".local", "bin"))
	}
	parts := strings.Split(cur, string(os.PathListSeparator))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		seen[p] = struct{}{}
	}
	changed := false
	for _, e := range extras {
		if _, ok := seen[e]; !ok {
			parts = append(parts, e)
			seen[e] = struct{}{}
			changed = true
		}
	}
	if changed {
		_ = os.Setenv("PATH", strings.Join(parts, string(os.PathListSeparator)))
	}
}

// detectTailscaleIP returns the first local IPv4 address in the Tailscale CGNAT range (100.64.0.0/10).
func detectTailscaleIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
				return ip4.String()
			}
		}
	}
	return ""
}
