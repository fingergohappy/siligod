# siligod

**English** | [简体中文](README.zh-CN.md)

[![Release](https://img.shields.io/github/v/release/fingergohappy/siligod?include_prereleases&style=flat-square)](https://github.com/fingergohappy/siligod/releases)
[![Build & Release](https://img.shields.io/github/actions/workflow/status/fingergohappy/siligod/release.yml?style=flat-square&label=build%20%26%20release)](https://github.com/fingergohappy/siligod/actions/workflows/release.yml)
[![Zero CGO](https://img.shields.io/badge/CGO-0%20(static%20binary)-00ADD8?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-Linux%20%7C%20macOS%20%7C%20Windows%20(rmux)-555555?style=flat-square)](https://github.com/fingergohappy/siligod/releases)

**`siligod`** is the lightweight, zero-CGO Go daemon powering the native **SiliGo** iOS workbench. A single static binary runs as either a central **Hub** (`siligod hub`) or a remote **Worker Node** (`siligod node`), discovering, streaming, and controlling live `tmux` coding agent sessions (**agy**, **Claude Code**, **Codex**, and **Pi**) across Linux and macOS machines.

---

## Architecture

```text
┌─────────────────────────────────────────────────────────────────────────┐
│  SiliGo iOS App (iPhone / iPad)                                         │
│  REST Control Plane + WebSocket Event & Terminal Stream + APNs / Island │
└───────────────────────────────▲─────────────────────────────────────────┘
                                │ LAN / Tailscale (IP + Password / TLS)
┌───────────────────────────────┴─────────────────────────────────────────┐
│  siligod hub  (Linux / macOS — single static binary, SQLite WAL)        │
│   • Auto-discovers local tmux agents (agy / claude / codex / pi)        │
│   • Transcript watcher, structured timeline, Git Diff, prompt queue     │
│   • On-demand tmux -CC control-mode terminal streaming (ref-counted)    │
│   • Multi-device presence & offline push (APNs / Push Relay / Bark)     │
└───────────▲─────────────────────────────────────────▲───────────────────┘
            │ HMAC-authenticated WS (/ws/node)        │ HTTPS POST /v1/notify
┌───────────┴─────────────────────────┐   ┌───────────┴───────────────────┐
│  siligod node (remote Linux/macOS)  │   │  Optional Stateless Push Relay│
│   • Bridges remote tmux & agents    │   │  (deploy/push-relay, CF Worker)│
│   • Local git diff & media inbox    │   └───────────────────────────────┘
└─────────────────────────────────────┘
```

---

## Key Features

- **100% Native Harness (No API Wrapper)**: Directly attaches to real interactive **agy**, **Claude Code**, **Codex**, and **Pi** sessions running in `tmux`. Preserves native MCP servers, skills, hooks, subagents, quotas, and model/effort switching—seamlessly hand off between desktop `tmux` and iPhone.
- **Zero-CGO Static Binary**: Built with `CGO_ENABLED=0` and pure-Go SQLite WAL (`modernc.org/sqlite`). Single self-contained binary (~15–20 MB) for Linux and macOS (`amd64` / `arm64`).
- **Real-Time Events & Live Terminal Mirror**: Monotonic `seq` event log (`GET /v1/ws?after_seq=...`) for lossless reconnects, plus on-demand `tmux -CC` terminal streaming with multi-client reference counting and dynamic `terminal.resize`.
- **Smart Prompt Queue & Cross-Provider Send-Now**: Supports `auto`, `queue`, `cut_in`, and `interrupt` delivery modes, automatic idle queue drain (with duplicate-trigger protection), pause/resume, and provider-aware `POST /v1/sessions/{id}/send-now`.
- **Multi-Machine Cluster**: One binary plays both `hub` and `node` roles. Connect additional Linux/macOS machines over HMAC-SHA256 authenticated WebSocket (`/ws/node`) with ±5 min anti-replay protection.
- **Offline Push & Live Activities**: Multi-device online presence routing (skips APNs for active foreground devices), lock-screen approval actions (`SILIGO_APPROVAL`), ActivityKit Dynamic Island push-to-update, and automatic `410` stale-token cleanup. Supports direct `.p8` APNs, stateless Cloudflare Worker Push Relay (`deploy/push-relay/`), and Bark fallback.
- **Bidirectional Media & Agent CLI**: Upload images/files from iOS directly into the agent's pane, or send files/images proactively from any terminal pane via `siligod send <file> --text "..."`.
- **Isolated User Service Management**: Built-in `siligod service install|start|stop|restart|status` for Linux `systemd --user` (with Fedora `systemd-oomd` protection) and macOS `launchd`.

---

## Prerequisites: `tmux` or `rmux`

`siligod` attaches to live coding agent sessions running inside a terminal multiplexer. Install **one** of the following before starting `siligod`:

- **`tmux`** (recommended on **Linux / macOS**):
  - Ubuntu / Debian: `sudo apt install tmux`
  - Fedora / RHEL: `sudo dnf install tmux`
  - macOS: `brew install tmux`
- **`rmux`** (cross-platform Rust `tmux`-compatible multiplexer — required for **native Windows**, also supported on Linux / macOS):
  - Install via Cargo: `cargo install rmux --locked`
  - Repository: <https://github.com/Helvesec/rmux>

Select the backend with `--mux` or `SILIGOD_MUX` (`auto` | `tmux` | `rmux`, or `SILIGOD_MUX_BIN=<path>`):
- Default is `auto`: prefers `tmux` on Linux/macOS and `rmux` on Windows.
- Tested with `rmux v0.11.0` (including `list-panes`, `send-keys`, `capture-pane`, `resize-window`, and `-CC` control-mode streaming).

> **Note for Windows**: Native `siligod.exe` builds with `rmux` support (process-tree/env discovery and Windows Service management are currently minimal stubs; WSL2 + `tmux` + Linux `siligod` remains the most complete option for full auto-discovery).

---

## One-Click Install

### Linux & macOS (Prebuilt Release Binary — Recommended)

```bash
# Install latest stable release to ~/.local/bin/siligod (with SHA256 verification)
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash
```

More installer options:

```bash
# Install a specific version
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.2.0

# Install rolling nightly build from main
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version nightly

# Install to a custom directory (e.g. /usr/local/bin)
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --dir /usr/local/bin

# Install binary AND register auto-starting user service (--service hub or --service node)
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --service hub
```

### Install via Go

```bash
CGO_ENABLED=0 go install github.com/fingergohappy/siligod/cmd/siligod@latest
```

### Build from Source

```bash
git clone https://github.com/fingergohappy/siligod.git
cd siligod
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/siligod ./cmd/siligod
siligod version
```

---

## Quick Start

### 1. Start the Hub

```bash
siligod hub \
  --listen 0.0.0.0:7392 \
  --token <your-password> \
  --machine-id my-linux
```

Open **SiliGo** on your iPhone/iPad and enter:
- **Server Address**: your server's LAN or Tailscale IP (e.g. `192.168.1.10` or `100.64.0.10` — `http://` and `:7392` are filled automatically)
- **Access Password**: `<your-password>`

Verify health from terminal:

```bash
curl -s http://127.0.0.1:7392/v1/health
```

> Want to preview without running live `tmux` agents? Append `--demo` to seed sample machines, sessions, approvals, questions, and Git diffs.

> Want to let an AI coding agent (Claude Code / Codex / agy / Pi) install and verify everything for you? Hand it [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md).

### 2. Run as a Persistent User Service (Optional)

Create `~/.config/siligod/env` (`chmod 600`):

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
SILIGOD_LISTEN=0.0.0.0:7392
SILIGOD_TOKEN=your-strong-password
SILIGOD_MACHINE_ID=my-hub
# Optional: multi-machine cluster secret
# SILIGOD_CLUSTER_SECRET=your-cluster-secret
# Optional: stateless Cloudflare Push Relay for APNs & Live Activities
# SILIGOD_PUSH_RELAY_URL=https://your-relay.workers.dev
# SILIGOD_PUSH_RELAY_TOKEN=your-relay-token
EOF
chmod 600 ~/.config/siligod/env

siligod service install --hub
siligod service status --hub
```

### 3. Connect Additional Machines (`siligod node`)

On any remote Linux or macOS machine (using the same `--cluster-secret` configured on the Hub):

```bash
siligod node \
  --hub ws://<hub-ip>:7392/ws/node \
  --id mac-mini \
  --secret <cluster-secret>
```

---

## Remote Access with Tailscale

To connect to your `siligod hub` from outside your LAN (over 5G / cellular / remote Wi-Fi) without opening public router ports, we recommend [Tailscale](https://tailscale.com/).

### 1. Install & Sign In on Both Devices

Sign in with the **same Tailscale account** on your Hub machine and your iPhone/iPad:

- **Linux (Ubuntu / Debian / Fedora)**:
  ```bash
  curl -fsSL https://tailscale.com/install.sh | sh
  sudo tailscale up
  ```
- **macOS**: Install from the Mac App Store or `brew install --cask tailscale`, then sign in.
- **iPhone / iPad**: Install **Tailscale** from the iOS App Store and sign in.

### 2. Find Your Hub's Tailscale IP

On the machine running `siligod hub`:

```bash
tailscale ip -4
# Example output: 100.64.0.10
```

### 3. Bind `siligod hub` Safely

Choose one of the following listen modes:

- **Option A — LAN + Tailscale (Recommended for `systemd --user` / `launchd` auto-start)**:
  Listen on `0.0.0.0:7392` (or set `SILIGOD_LISTEN=0.0.0.0:7392` in `~/.config/siligod/env`) so boot-time services never race against the `tailscale0` interface coming up:
  ```bash
  siligod hub \
    --listen 0.0.0.0:7392 \
    --token <your-password> \
    --machine-id my-linux
  ```
  If your Linux host runs a firewall, allow port `7392` on `tailscale0`:
  ```bash
  # Ubuntu / Debian (ufw)
  sudo ufw allow in on tailscale0 to any port 7392 proto tcp

  # Fedora / RHEL (firewalld)
  sudo firewall-cmd --zone=trusted --add-interface=tailscale0 --permanent
  sudo firewall-cmd --reload
  ```
- **Option B — Tailscale-only (Zero LAN / public exposure)**:
  Bind directly to your Tailscale IPv4 address:
  ```bash
  siligod hub \
    --listen 100.64.0.10:7392 \
    --token <your-password> \
    --machine-id my-linux
  ```
  > Note: If you run `siligod` as an auto-starting user service on boot, prefer Option A + firewall rules to avoid bind failures before `tailscale0` is ready.

### 4. Connect from SiliGo iOS

1. Turn **Tailscale** ON on your iPhone/iPad (works over 5G or any external Wi-Fi).
2. Open **SiliGo** and enter:
   - **Server Address**: `100.64.0.10` (`http://` and `:7392` are auto-completed)
   - **Access Password**: `<your-password>`

> Traffic over Tailscale is already end-to-end encrypted by WireGuard, even when connecting with plain `http://`.

### 5. Performance & Latency Tips (Shadowrocket / Older Tailscale Clients)

If SiliGo feels slow, stalls during reconnects, or lags in the live terminal view over **Shadowrocket's built-in Tailscale**:

- **Why it happens**: Shadowrocket bundles an older Tailscale client version that uses an older protocol and may fail to work well with newer official DERP relays or direct hole-punching, often falling back to high-latency overseas relays.
- **How to speed it up**:
  1. **Recommended — Use the official Tailscale iOS app**: Install the latest official Tailscale app from the App Store so both ends negotiate the latest protocol, NAT traversal, and DERP relays.
  2. **If you must use Shadowrocket**: Deploy a **legacy-protocol-compatible DERP relay** on your own nearby/low-latency relay server and register it in your Tailscale ACL `derpMap` so older clients can route through a fast regional relay instead of distant default relays.
- **Verify your path and RTT**:
  ```bash
  tailscale status
  tailscale ping -c 5 <peer-tailscale-ip>
  tailscale netcheck
  ```
  Aim for `direct` (or a nearby custom `relay` region) rather than a distant default DERP region. For step-by-step troubleshooting and a `derpMap` template, see [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md).

### 6. Optional: HTTPS via MagicDNS & Multi-Machine Cluster

- **HTTPS with `tailscale serve` (MagicDNS)**:
  Enable **MagicDNS** and **HTTPS Certificates** in your Tailscale Admin Console, keep `siligod hub` bound to `127.0.0.1:7392`, and expose it with:
  ```bash
  tailscale serve --bg --https=7392 http://127.0.0.1:7392
  ```
  Then enter `https://<machine>.<tailnet>.ts.net:7392` as the Server Address in SiliGo.

- **Multi-machine `siligod node` across networks**:
  Any remote Linux or macOS machine on the same tailnet can join your Hub directly via its Tailscale IP:
  ```bash
  siligod node \
    --hub ws://100.64.0.10:7392/ws/node \
    --id mac-mini \
    --secret <cluster-secret>
  ```

---

## Configuration Reference

All Hub and Node settings can be configured via environment variables (`~/.config/siligod/env`) or CLI flags (flags override env vars):

| Environment Variable | CLI Flag | Default | Description |
| :--- | :--- | :--- | :--- |
| `SILIGOD_LISTEN` | `--listen` | `127.0.0.1:7392` | Hub HTTP/HTTPS listen address (`0.0.0.0:7392` for LAN/Tailscale) |
| `SILIGOD_TOKEN` | `--token` | `""` | Client access password (Bearer token) |
| `SILIGOD_MACHINE_ID` | `--machine-id` | Local hostname | Hub machine identifier shown in SiliGo |
| `SILIGOD_DB` | `--db` | `~/.local/share/siligod/siligod.db` | SQLite WAL database path |
| `SILIGOD_PUBLIC_URL` | `--public-url` | `""` | Optional public or Tailscale URL |
| `SILIGOD_CLUSTER_SECRET` | `--cluster-secret` / `--secret` | `""` | Shared HMAC secret for Hub ↔ Node `/ws/node` |
| `SILIGOD_HOOK_SECRET` | `--hook-secret` | `""` | Optional HMAC secret for local `/internal/hook` |
| `SILIGOD_TLS_CERT` / `SILIGOD_TLS_KEY` | `--tls-cert` / `--tls-key` | `""` | PEM cert & key for native HTTPS/WSS with hot reload |
| `SILIGOD_PUSH_RELAY_URL` | — | `""` | Stateless Push Relay base URL (e.g. Cloudflare Worker) |
| `SILIGOD_PUSH_RELAY_TOKEN` | — | `""` | Bearer token for Push Relay `POST /v1/notify` |
| `SILIGOD_APNS_KEY_PATH` / `KEY_ID` / `TEAM_ID` / `BUNDLE_ID` | — | `""` | Direct Apple APNs HTTP/2 `.p8` credentials (do not enable together with Push Relay) |
| `SILIGOD_DEMO` | `--demo` | `false` | Seed demo machines, sessions, approvals, and diffs |
| `SILIGOD_EVENT_RETENTION` | — | `10000` | Number of monotonic events retained for incremental WS replay |
| `SILIGOD_HUB_URL` | `--hub` (`node`) | `""` | Hub WebSocket URL (`ws://` or `wss://.../ws/node`) |
| `SILIGOD_NODE_ID` | `--id` (`node`) | Local hostname | Remote node identifier |
| `SILIGOD_LAUNCHERS_FILE` | `--launchers-file` | `~/.config/siligod/launchers.json` | Custom agent launch presets JSON file (hot-reloaded) |
| `SILIGOD_QUESTION_ANSWER_MODE` | `--question-answer-mode` | `native` | Interactive `ask_question` submission strategy: `native` (TUI keystrokes with auto-fallback to `escape`) or `escape` (dismiss with Esc + text prompt) |
| `SILIGOD_MUX` / `SILIGOD_MUX_BIN` | `--mux` | `auto` | Terminal multiplexer backend: `auto`, `tmux`, `rmux`, or explicit binary path (`auto` prefers `tmux` on Unix, `rmux` on Windows) |

### Custom Agent Launch Presets (`launchers.json`)

If you use shell aliases or multiple accounts (e.g. `cl`, `cl-work`, `co`), create `~/.config/siligod/launchers.json` (changes hot-reload immediately without restarting `siligod`):

```json
[
  { "id": "agy", "label": "Antigravity", "provider": "agy", "command": "agy" },
  { "id": "cl", "label": "Claude", "provider": "claude", "command": "cl", "description": "Default account" },
  { "id": "cl-work", "label": "Claude Work", "provider": "claude", "command": "cl-work", "description": "Work profile" },
  { "id": "co", "label": "Codex", "provider": "codex", "command": "co" },
  { "id": "pi", "label": "Pi", "provider": "pi", "command": "pi" }
]
```

---

## CLI Subcommands

| Command | Description |
| :--- | :--- |
| `siligod hub [flags]` | Start the central Hub (REST + WebSocket + SQLite WAL + Cluster) |
| `siligod node [flags]` | Start a Remote Node worker connecting to Hub over WebSocket |
| `siligod service <install\|uninstall\|start\|stop\|restart\|status> [--hub\|--node]` | Manage isolated `systemd --user` (Linux) or `launchd` (macOS) service |
| `siligod setup [--provider all\|agy\|claude\|codex\|pi] [--uninstall]` | Install or remove isolated `siligod` agent hooks |
| `siligod send [files...] [--text "<msg>"] [flags]` | Send images/files/text from an agent pane to iOS (auto-attaches by default) |
| `siligod attach\|join [--name "<alias>"] [--task "<summary>"] [--pin]` | Proactively connect current agent pane into SiliGo |
| `siligod rename "<newName>" [--task "<summary>"]` | Rename current agent session in place |
| `siligod detach\|leave` | Disconnect current session from SiliGo without killing `tmux` |
| `siligod version` | Print version, protocol version, commit, and build time |

---

## Optional: Stateless APNs Push Relay

If you want lock-screen notifications and Dynamic Island push-to-update without storing Apple `.p8` keys on every self-hosted machine, deploy the included Cloudflare Worker in [`deploy/push-relay/`](deploy/push-relay/README.md).

---

## Development & Automated Releases

```bash
# Run full test suite (with race detector and zero-CGO)
go test -race ./...
CGO_ENABLED=0 go test ./...

# Cross-compile static binaries locally
CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/siligod-linux-amd64 ./cmd/siligod
CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/siligod-linux-arm64 ./cmd/siligod
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/siligod-darwin-arm64 ./cmd/siligod
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/siligod-darwin-amd64 ./cmd/siligod
```

- Pushing to `main` automatically runs tests, cross-builds all 4 targets, and updates the rolling `nightly` prerelease.
- Pushing a version tag (`git tag -a v0.1.0 -m "Release v0.1.0" && git push origin v0.1.0`) automatically builds and publishes a GitHub Release with `siligod-{linux,darwin}-{amd64,arm64}.tar.gz`, `SHA256SUMS.txt`, and `install.sh`.

For the complete REST, WebSocket, and APNs protocol specification, see [`PROTOCOL.md`](PROTOCOL.md).
