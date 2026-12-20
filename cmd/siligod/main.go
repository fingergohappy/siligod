package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/fingergohappy/siligod/internal/api"
	"github.com/fingergohappy/siligod/internal/cluster"
	"github.com/fingergohappy/siligod/internal/config"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/mux/tmux"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/builtins"
	"github.com/fingergohappy/siligod/internal/push"
	"github.com/fingergohappy/siligod/internal/service"
	"github.com/fingergohappy/siligod/internal/store"
	"github.com/fingergohappy/siligod/internal/version"
	"github.com/fingergohappy/siligod/internal/watcher"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "hub":
		if err := runHub(os.Args[2:]); err != nil {
			log.Fatalf("siligod hub: %v", err)
		}
	case "node":
		if err := runNode(os.Args[2:]); err != nil {
			log.Fatalf("siligod node: %v", err)
		}
	case "service":
		if err := runService(os.Args[2:]); err != nil {
			log.Fatalf("siligod service: %v", err)
		}
	case "setup":
		if err := runSetup(os.Args[2:]); err != nil {
			log.Fatalf("siligod setup: %v", err)
		}
	case "send":
		if err := runSend(os.Args[2:]); err != nil {
			log.Fatalf("siligod send: %v", err)
		}
	case "attach", "join":
		if err := runAgentSession("attach", os.Args[2:]); err != nil {
			log.Fatalf("siligod %s: %v", os.Args[1], err)
		}
	case "detach", "leave":
		if err := runAgentSession("detach", os.Args[2:]); err != nil {
			log.Fatalf("siligod %s: %v", os.Args[1], err)
		}
	case "rename":
		if err := runAgentSession("rename", os.Args[2:]); err != nil {
			log.Fatalf("siligod rename: %v", err)
		}
	case "version", "-v", "--version":
		fmt.Printf("siligod %s (protocol v%d, commit %s, built %s)\n",
			version.Version, version.ProtocolVersion, version.Commit, version.BuildTime)
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `siligod — Native iOS SiliGo Daemon (Go, zero-CGO)

Usage:
  siligod hub [flags]                             Start the central Hub (REST + WebSocket + SQLite WAL + Cluster)
  siligod node [flags]                            Start a Remote Node worker connecting to Hub over Tailscale WS
  siligod service <install|uninstall|start|stop|restart|status> [--hub|--node]
                                                  Manage isolated systemd/launchd user service (siligod)
  siligod setup [--provider all|agy|claude|codex|pi] [--uninstall] [--hook-script <path>]
                                                  Install or remove isolated siligod agent hooks
  siligod send [files...] [--text "<msg>"] [--name "<alias>"] [flags]
                                                  Send images/files/text from an agent pane to iOS (auto-attaches by default)
  siligod attach|join [--name "<alias>"] [--task "<summary>"] [--pin] [flags]
                                                  Proactively connect current agent pane into the iOS workbench
  siligod rename "<newName>" [--task "<summary>"] [flags]
                                                  Rename current agent session in place
  siligod detach|leave [flags]                    Disconnect current agent session from iOS without killing tmux
  siligod version                                 Print version and protocol version
`)
}

func runHub(args []string) error {
	_ = config.LoadDefaultEnvFile()
	cfg := config.LoadHubFromEnv()

	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP/HTTPS listen address")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.AuthToken, "token", cfg.AuthToken, "Client Bearer token")
	fs.StringVar(&cfg.HookSecret, "hook-secret", cfg.HookSecret, "HMAC secret for /internal/hook")
	fs.StringVar(&cfg.ClusterSecret, "cluster-secret", cfg.ClusterSecret, "HMAC secret for /ws/node")
	fs.StringVar(&cfg.TLSCertFile, "tls-cert", cfg.TLSCertFile, "TLS certificate PEM file (enables HTTPS/WSS with hot reload)")
	fs.StringVar(&cfg.TLSKeyFile, "tls-key", cfg.TLSKeyFile, "TLS private key PEM file")
	fs.StringVar(&cfg.PublicURL, "public-url", cfg.PublicURL, "Public or Tailscale URL for pairing QR URI")
	fs.StringVar(&cfg.MachineID, "machine-id", cfg.MachineID, "Hub machine identifier")
	fs.StringVar(&cfg.LaunchersFile, "launchers-file", cfg.LaunchersFile, "Path to custom agent launch presets JSON file")
	fs.StringVar(&cfg.QuestionAnswerMode, "question-answer-mode", cfg.QuestionAnswerMode, "How to submit ask_question answers to agent TUI: native or escape")
	fs.StringVar(&cfg.MuxBin, "mux", cfg.MuxBin, "Multiplexer backend: auto|tmux|rmux or binary path")
	fs.BoolVar(&cfg.DemoMode, "demo", cfg.DemoMode, "Seed demo machines, sessions, approvals, questions, and diffs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg.QuestionAnswerMode = strings.ToLower(strings.TrimSpace(cfg.QuestionAnswerMode))
	if err := cfg.Validate(); err != nil {
		return err
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	h := hub.New(st, cfg.MachineID)
	h.SetLaunchersFile(cfg.LaunchersFile)
	h.SetQuestionAnswerMode(cfg.EffectiveQuestionAnswerMode())
	log.Printf("question answer mode: %s", h.QuestionAnswerMode())

	// Configure optional push notifiers (direct APNs, official Push Relay, Bark fallback).
	var pushBackends []push.Notifier
	if cfg.APNsKeyPath != "" && cfg.APNsKeyID != "" && cfg.APNsTeamID != "" && cfg.APNsBundleID != "" {
		apns, err := push.NewAPNsNotifier(push.APNsConfig{
			KeyPath:  cfg.APNsKeyPath,
			KeyID:    cfg.APNsKeyID,
			TeamID:   cfg.APNsTeamID,
			BundleID: cfg.APNsBundleID,
		})
		if err != nil {
			log.Printf("warning: APNs notifier disabled: %v", err)
		} else {
			pushBackends = append(pushBackends, apns)
		}
	}
	if cfg.PushRelayURL != "" {
		pushBackends = append(pushBackends, push.NewRelayNotifier(cfg.PushRelayURL, cfg.PushRelayToken))
		log.Printf("push relay enabled: %s (auth=%v)", cfg.PushRelayURL, cfg.PushRelayToken != "")
	}
	pushBackends = append(pushBackends, push.NewBarkNotifier())
	h.SetNotifier(push.NewMultiNotifier(pushBackends...))

	var bridge *cluster.HubBridge
	if cfg.ClusterSecret != "" {
		bridge = cluster.NewHubBridge(cfg.ClusterSecret)
		defer bridge.Close()
		h.SetCluster(bridge)
	}

	if cfg.DemoMode {
		if err := h.SeedDemoData(rootCtx); err != nil {
			return fmt.Errorf("seed demo data: %w", err)
		}
	} else {
		reg := builtins.DefaultRegistry()
		muxBin := config.ResolveMuxBin(cfg.MuxBin)
		log.Printf("multiplexer backend: %s", muxBin)
		tmuxDrv := tmux.NewDriverWithBin(muxBin)
		cursorFile := filepath.Join(filepath.Dir(cfg.DBPath), "cursors.json")
		w := watcher.New(watcher.Options{
			Registry:   reg,
			CursorPath: cursorFile,
			OnEntries: func(ctx context.Context, t watcher.Target, entries []provider.ChatEntry) {
				h.HandleChatEntries(ctx, t.SessionID, entries)
			},
		})
		if err := w.Start(rootCtx); err != nil {
			log.Printf("warning: transcript watcher start: %v", err)
		}
		defer w.Stop()

		h.SetMux(tmuxDrv)
		h.SetProviders(reg)
		h.SetWatcher(w)
		for _, p := range reg.All() {
			p.WarmModelCatalog(nil)
		}
		go func() {
			_ = h.SyncLocalPanes(rootCtx)
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-rootCtx.Done():
					return
				case <-ticker.C:
					_ = h.SyncLocalPanes(rootCtx)
					if bridge != nil {
						for _, n := range bridge.Nodes() {
							if n.Online {
								_ = h.SyncRemoteNode(rootCtx, n.ID)
							}
						}
					}
				}
			}
		}()
	}

	apiSrv := api.NewServer(h, api.Options{
		AuthToken:           cfg.AuthToken,
		HookSecret:          cfg.HookSecret,
		ClusterSecret:       cfg.ClusterSecret,
		EnforceHookLoopback: true,
		ClusterBridge:       bridge,
	})

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiSrv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	scheme := "http"
	if cfg.TLSEnabled() {
		reloader, err := api.NewCertReloader(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			return err
		}
		httpSrv.TLSConfig = reloader.TLSConfig()
		scheme = "https"
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.ListenAddr, err)
	}

	log.Printf("siligod hub %s (protocol v%d) listening on %s://%s (db=%s, demo=%v)",
		version.Version, version.ProtocolVersion, scheme, ln.Addr().String(), cfg.DBPath, cfg.DemoMode)
	if pair := cfg.PairingURI(); pair != "" {
		log.Printf("pairing URI: %s", pair)
	}

	errCh := make(chan error, 1)
	go func() {
		if cfg.TLSEnabled() {
			errCh <- httpSrv.ServeTLS(ln, "", "")
		} else {
			errCh <- httpSrv.Serve(ln)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		log.Printf("received %s, shutting down...", sig)
		rootCancel()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func runNode(args []string) error {
	_ = config.LoadDefaultEnvFile()
	cfg := config.LoadNodeFromEnv()
	hookSecret := strings.TrimSpace(os.Getenv("SILIGOD_HOOK_SECRET"))

	fs := flag.NewFlagSet("node", flag.ContinueOnError)
	fs.StringVar(&cfg.HubURL, "hub", cfg.HubURL, "Hub WebSocket URL (ws:// or wss://.../ws/node)")
	fs.StringVar(&cfg.NodeID, "id", cfg.NodeID, "Remote node identifier")
	fs.StringVar(&cfg.ClusterSecret, "secret", cfg.ClusterSecret, "Cluster HMAC shared secret")
	fs.StringVar(&cfg.HookListenAddr, "hook-listen", cfg.HookListenAddr, "Loopback listen address for local agent hooks")
	fs.StringVar(&cfg.MuxBin, "mux", cfg.MuxBin, "Multiplexer backend: auto|tmux|rmux or binary path")
	fs.StringVar(&hookSecret, "hook-secret", hookSecret, "HMAC secret for local /internal/hook")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	muxBin := config.ResolveMuxBin(cfg.MuxBin)
	log.Printf("multiplexer backend: %s", muxBin)
	cursorFile := filepath.Join(filepath.Dir(config.DefaultDBPath()), "node-cursors.json")
	runner := cluster.NewNodeRunner(cluster.NodeRunnerOptions{
		HubURL:         cfg.HubURL,
		NodeID:         cfg.NodeID,
		ClusterSecret:  cfg.ClusterSecret,
		HookListenAddr: cfg.HookListenAddr,
		HookSecret:     hookSecret,
		CursorPath:     cursorFile,
		Mux:            tmux.NewDriverWithBin(muxBin),
		Registry:       builtins.DefaultRegistry(),
	})

	log.Printf("siligod node %s starting (nodeId=%s, hub=%s, hookListen=%s)",
		version.Version, cfg.NodeID, cfg.HubURL, cfg.HookListenAddr)
	return runner.Run(ctx)
}

func runService(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: siligod service <install|uninstall|start|stop|restart|status> [--hub|--node]")
	}
	action := service.Action(strings.ToLower(strings.TrimSpace(args[0])))
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	var isHub, isNode bool
	fs.BoolVar(&isHub, "hub", false, "Manage siligod Hub service")
	fs.BoolVar(&isNode, "node", false, "Manage siligod Node service")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	role := service.RoleHub
	if isNode && !isHub {
		role = service.RoleNode
	}

	rep := service.Run(context.Background(), action, service.Options{Role: role})
	fmt.Printf("[%s] %s (%s): action=%s enabled=%v running=%v path=%s",
		rep.Platform, rep.Name, rep.Role, rep.Action, rep.Enabled, rep.Running, rep.Path)
	if rep.Note != "" {
		fmt.Printf(" (%s)", rep.Note)
	}
	fmt.Println()
	return nil
}

func runSetup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	providerArg := "all"
	uninstall := false
	hookScript := "siligod-hook.sh"
	fs.StringVar(&providerArg, "provider", providerArg, "Provider to configure: all|agy|claude|codex|pi")
	fs.BoolVar(&uninstall, "uninstall", uninstall, "Remove siligod hooks instead of installing")
	fs.StringVar(&hookScript, "hook-script", hookScript, "Absolute path to siligod hook script")
	if err := fs.Parse(args); err != nil {
		return err
	}

	reg := builtins.DefaultRegistry()
	var targets []provider.AgentProvider
	if strings.EqualFold(providerArg, "all") {
		targets = reg.All()
	} else {
		p := reg.Get(protocol.ProviderID(strings.ToLower(strings.TrimSpace(providerArg))))
		if p == nil {
			return fmt.Errorf("unknown provider %q", providerArg)
		}
		targets = []provider.AgentProvider{p}
	}

	ctx := provider.HookInstallContext{HookScriptPath: hookScript}
	for _, p := range targets {
		var reports []provider.HookInstallReport
		if uninstall {
			reports = p.UninstallHook(ctx)
		} else {
			reports = p.InstallHook(ctx)
		}
		for _, r := range reports {
			fmt.Printf("[%s] %s -> %s", r.ProviderID, r.Action, r.Path)
			if r.Note != "" {
				fmt.Printf(" (%s)", r.Note)
			}
			fmt.Println()
		}
	}
	return nil
}
