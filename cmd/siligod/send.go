package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fingergohappy/siligod/internal/api"
	"github.com/fingergohappy/siligod/internal/config"
	"github.com/fingergohappy/siligod/internal/hub"
	"github.com/fingergohappy/siligod/internal/protocol"
)

func runSend(args []string) error {
	_ = config.LoadDefaultEnvFile()
	hubURL := strings.TrimSpace(os.Getenv("SILIGOD_HUB_HTTP_URL"))
	if hubURL == "" {
		hubURL = strings.TrimSpace(os.Getenv("SILIGOD_PUBLIC_URL"))
	}
	if hubURL == "" {
		hubURL = "http://127.0.0.1:7392"
	}
	token := strings.TrimSpace(os.Getenv("SILIGOD_TOKEN"))
	hookSecret := strings.TrimSpace(os.Getenv("SILIGOD_HOOK_SECRET"))
	paneID := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	machineID := strings.TrimSpace(os.Getenv("SILIGOD_MACHINE_ID"))
	sessionID := ""
	text := ""
	name := ""
	title := ""
	taskTitle := ""
	silent := false
	noAttach := false
	asJSON := false
	var files []string

	// Flexible parser so flags may appear before OR after file paths:
	// e.g. `siligod send /abs/a.png /abs/b.png --text "前后对比"`
	for i := 0; i < len(args); i++ {
		arg := args[i]
		nextVal := func(flagName string) (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("missing value for %s", flagName)
			}
			i++
			return args[i], nil
		}
		switch {
		case arg == "-h" || arg == "--help":
			printSendUsage()
			return nil
		case arg == "--silent":
			silent = true
		case arg == "--no-attach":
			noAttach = true
		case arg == "--json":
			asJSON = true
		case arg == "-n" || arg == "--name":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			name = v
		case strings.HasPrefix(arg, "--name="):
			name = strings.TrimPrefix(arg, "--name=")
		case arg == "--title":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			title = v
		case strings.HasPrefix(arg, "--title="):
			title = strings.TrimPrefix(arg, "--title=")
		case arg == "--task":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			taskTitle = v
		case strings.HasPrefix(arg, "--task="):
			taskTitle = strings.TrimPrefix(arg, "--task=")
		case arg == "-t" || arg == "--text":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			text = v
		case strings.HasPrefix(arg, "--text="):
			text = strings.TrimPrefix(arg, "--text=")
		case arg == "--pane":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			paneID = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--pane="):
			paneID = strings.TrimSpace(strings.TrimPrefix(arg, "--pane="))
		case arg == "--machine":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			machineID = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--machine="):
			machineID = strings.TrimSpace(strings.TrimPrefix(arg, "--machine="))
		case arg == "--session":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			sessionID = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--session="):
			sessionID = strings.TrimSpace(strings.TrimPrefix(arg, "--session="))
		case arg == "--hub":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			hubURL = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--hub="):
			hubURL = strings.TrimSpace(strings.TrimPrefix(arg, "--hub="))
		case arg == "--token":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			token = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--token="):
			token = strings.TrimSpace(strings.TrimPrefix(arg, "--token="))
		case arg == "--hook-secret":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			hookSecret = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--hook-secret="):
			hookSecret = strings.TrimSpace(strings.TrimPrefix(arg, "--hook-secret="))
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q", arg)
		default:
			files = append(files, arg)
		}
	}

	if len(files) == 0 && strings.TrimSpace(text) == "" {
		printSendUsage()
		return errors.New("at least one file path or --text is required")
	}
	if len(files) > hub.MaxAttachmentsPerMessage {
		return fmt.Errorf("maximum %d files per send", hub.MaxAttachmentsPerMessage)
	}
	if sessionID == "" && paneID == "" {
		return errors.New("cannot determine target session: set --session, --pane, or run inside tmux ($TMUX_PANE)")
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if sessionID != "" {
		_ = mw.WriteField("sessionId", sessionID)
	}
	if machineID != "" {
		_ = mw.WriteField("machineId", machineID)
	}
	if paneID != "" {
		_ = mw.WriteField("paneId", paneID)
	}
	if text != "" {
		_ = mw.WriteField("text", text)
	}
	if silent {
		_ = mw.WriteField("notify", "false")
	} else {
		_ = mw.WriteField("notify", "true")
	}
	if noAttach {
		_ = mw.WriteField("autoAttach", "false")
	} else {
		_ = mw.WriteField("autoAttach", "true")
	}
	if name != "" {
		_ = mw.WriteField("name", name)
	}
	if title != "" {
		_ = mw.WriteField("title", title)
	}
	if taskTitle != "" {
		_ = mw.WriteField("taskTitle", taskTitle)
	}

	for _, p := range files {
		info, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("stat %q: %w", p, err)
		}
		if info.IsDir() {
			return fmt.Errorf("%q is a directory, expected a file", p)
		}
		if info.Size() > hub.MaxAttachmentBytes {
			return fmt.Errorf("file %q (%d bytes) exceeds 20 MiB limit", p, info.Size())
		}
		f, err := os.Open(p)
		if err != nil {
			return fmt.Errorf("open %q: %w", p, err)
		}
		part, err := mw.CreateFormFile("file", filepath.Base(p))
		if err != nil {
			_ = f.Close()
			return err
		}
		if _, err := io.Copy(part, f); err != nil {
			_ = f.Close()
			return fmt.Errorf("read %q: %w", p, err)
		}
		_ = f.Close()
	}
	if err := mw.Close(); err != nil {
		return err
	}

	endpoint := strings.TrimRight(hubURL, "/") + "/v1/agent/send"
	if token == "" {
		endpoint = strings.TrimRight(hubURL, "/") + "/internal/send"
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if paneID != "" {
		req.Header.Set("X-SiliGo-Pane-ID", paneID)
	}
	if sessionID != "" {
		req.Header.Set("X-SiliGo-Session-ID", sessionID)
	}
	if hookSecret != "" {
		tsStr := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-SiliGo-Timestamp", tsStr)
		req.Header.Set("X-SiliGo-Signature", api.ComputeHMAC(hookSecret, tsStr+":"+paneID+":"+sessionID))
	}

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hub returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	if asJSON {
		fmt.Println(string(respBytes))
		return nil
	}

	var parsed protocol.AgentSendResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		fmt.Println(string(respBytes))
		return nil
	}
	fmt.Printf("sent to %s (attached=%v, item=%s, attachments=%d)\n", parsed.SessionID, parsed.Session.Attached, parsed.Item.ID, len(parsed.Attachments))
	return nil
}

func runAgentSession(action string, args []string) error {
	_ = config.LoadDefaultEnvFile()
	hubURL := strings.TrimSpace(os.Getenv("SILIGOD_HUB_HTTP_URL"))
	if hubURL == "" {
		hubURL = strings.TrimSpace(os.Getenv("SILIGOD_PUBLIC_URL"))
	}
	if hubURL == "" {
		hubURL = "http://127.0.0.1:7392"
	}
	token := strings.TrimSpace(os.Getenv("SILIGOD_TOKEN"))
	hookSecret := strings.TrimSpace(os.Getenv("SILIGOD_HOOK_SECRET"))
	paneID := strings.TrimSpace(os.Getenv("TMUX_PANE"))
	machineID := strings.TrimSpace(os.Getenv("SILIGOD_MACHINE_ID"))
	sessionID := ""
	name := ""
	title := ""
	taskTitle := ""
	var pinned *bool
	asJSON := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		nextVal := func(flagName string) (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("missing value for %s", flagName)
			}
			i++
			return args[i], nil
		}
		switch {
		case arg == "-h" || arg == "--help":
			printAgentSessionUsage(action)
			return nil
		case arg == "--pin":
			t := true
			pinned = &t
		case arg == "--unpin":
			f := false
			pinned = &f
		case arg == "--json":
			asJSON = true
		case arg == "-n" || arg == "--name":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			name = v
		case strings.HasPrefix(arg, "--name="):
			name = strings.TrimPrefix(arg, "--name=")
		case arg == "--title":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			title = v
		case strings.HasPrefix(arg, "--title="):
			title = strings.TrimPrefix(arg, "--title=")
		case arg == "--task":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			taskTitle = v
		case strings.HasPrefix(arg, "--task="):
			taskTitle = strings.TrimPrefix(arg, "--task=")
		case arg == "--pane":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			paneID = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--pane="):
			paneID = strings.TrimSpace(strings.TrimPrefix(arg, "--pane="))
		case arg == "--machine":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			machineID = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--machine="):
			machineID = strings.TrimSpace(strings.TrimPrefix(arg, "--machine="))
		case arg == "--session":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			sessionID = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--session="):
			sessionID = strings.TrimSpace(strings.TrimPrefix(arg, "--session="))
		case arg == "--hub":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			hubURL = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--hub="):
			hubURL = strings.TrimSpace(strings.TrimPrefix(arg, "--hub="))
		case arg == "--token":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			token = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--token="):
			token = strings.TrimSpace(strings.TrimPrefix(arg, "--token="))
		case arg == "--hook-secret":
			v, err := nextVal(arg)
			if err != nil {
				return err
			}
			hookSecret = strings.TrimSpace(v)
		case strings.HasPrefix(arg, "--hook-secret="):
			hookSecret = strings.TrimSpace(strings.TrimPrefix(arg, "--hook-secret="))
		case strings.HasPrefix(arg, "-"):
			return fmt.Errorf("unknown flag %q", arg)
		default:
			if name == "" && (action == "rename" || action == "attach") {
				name = arg
			}
		}
	}

	if sessionID == "" && paneID == "" {
		return errors.New("cannot determine target session: set --session, --pane, or run inside tmux ($TMUX_PANE)")
	}
	payload := protocol.AgentSessionControlRequest{
		Action:    action,
		SessionID: sessionID,
		MachineID: machineID,
		PaneID:    paneID,
		Name:      name,
		Title:     title,
		TaskTitle: taskTitle,
		Pinned:    pinned,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := strings.TrimRight(hubURL, "/") + "/v1/agent/session"
	if token == "" {
		endpoint = strings.TrimRight(hubURL, "/") + "/internal/session"
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if paneID != "" {
		req.Header.Set("X-SiliGo-Pane-ID", paneID)
	}
	if sessionID != "" {
		req.Header.Set("X-SiliGo-Session-ID", sessionID)
	}
	if hookSecret != "" {
		tsStr := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-SiliGo-Timestamp", tsStr)
		req.Header.Set("X-SiliGo-Signature", api.ComputeHMAC(hookSecret, tsStr+":"+paneID+":"+sessionID))
	}

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("hub returned %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	if asJSON {
		fmt.Println(string(respBytes))
		return nil
	}
	var parsed protocol.AgentSessionControlResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		fmt.Println(string(respBytes))
		return nil
	}
	fmt.Printf("%s ok: %s (%s, attached=%v)\n", action, parsed.Session.ID, parsed.Session.Title, parsed.Session.Attached)
	return nil
}

func printAgentSessionUsage(action string) {
	fmt.Fprintf(os.Stderr, `Usage:
  siligod %s [--name "<alias>"] [--task "<summary>"] [--title "<full>"] [--pin] [flags]

Flags:
  -n, --name <string>       Short display name (shortTitle)
      --task <string>       Task subtitle (taskTitle)
      --title <string>      Full display title
      --pin / --unpin       Pin or unpin session in sidebar
      --pane <paneId>       Target tmux pane ID (default: $TMUX_PANE)
      --machine <id>        Target machine ID (default: $SILIGOD_MACHINE_ID or Hub local)
      --session <id>        Explicit session ID (overrides --pane lookup)
      --hub <url>           Hub HTTP URL (default: $SILIGOD_HUB_HTTP_URL or http://127.0.0.1:7392)
      --token <token>       Bearer token (default: $SILIGOD_TOKEN)
      --hook-secret <sec>   Loopback HMAC secret (default: $SILIGOD_HOOK_SECRET)
      --json                Print raw JSON response
`, action)
}

func printSendUsage() {
	fmt.Fprintf(os.Stderr, `Usage:
  siligod send [file1 file2 ...] [--text "<caption or message>"] [flags]

Flags:
  -t, --text <string>       Optional Markdown caption or text message
  -n, --name <string>       Optional short display name when auto-attaching
      --task <string>       Optional task subtitle when auto-attaching
      --title <string>      Optional full display title when auto-attaching
      --no-attach           Do not auto-attach an unattached session
      --pane <paneId>       Target tmux pane ID (default: $TMUX_PANE)
      --machine <id>        Target machine ID (default: $SILIGOD_MACHINE_ID or Hub local)
      --session <id>        Explicit session ID (overrides --pane lookup)
      --hub <url>           Hub HTTP URL (default: $SILIGOD_HUB_HTTP_URL or http://127.0.0.1:7392)
      --token <token>       Bearer token (default: $SILIGOD_TOKEN)
      --hook-secret <sec>   Loopback HMAC secret (default: $SILIGOD_HOOK_SECRET)
      --silent              Skip APNs push notification
      --json                Print raw JSON response
`)
}
