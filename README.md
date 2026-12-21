# siligod

**English** | [简体中文](README.zh-CN.md) · [Website](https://fingergohappy.github.io/siligod/) · [App Store](https://apps.apple.com/app/id6849102298)

[![Release](https://img.shields.io/github/v/release/fingergohappy/siligod?include_prereleases&style=flat-square)](https://github.com/fingergohappy/siligod/releases)
[![Build & Release](https://img.shields.io/github/actions/workflow/status/fingergohappy/siligod/release.yml?style=flat-square&label=build%20%26%20release)](https://github.com/fingergohappy/siligod/actions/workflows/release.yml)
[![Zero CGO](https://img.shields.io/badge/CGO-0%20(static%20binary)-00ADD8?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-Linux%20%7C%20macOS%20%7C%20Windows%20(rmux)-555555?style=flat-square)](https://github.com/fingergohappy/siligod/releases)

**`siligod`** is the lightweight, zero-CGO Go daemon powering the native **SiliGo** iOS workbench. A single static binary runs as either a central **Hub** (`siligod hub`) or a remote **Worker Node** (`siligod node`), discovering, streaming, and controlling live coding agent sessions (**agy**, **Claude Code**, **Codex**, and **Pi**) inside **`tmux`** or **`rmux`** across Linux, macOS, and Windows.

> **Installing with an AI agent?** Hand [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md) to Claude Code / Codex / agy / Pi. It prompts you first for **single-host vs. cluster mode, Tailscale usage, ACL policies & legacy DERP relay, and `tmux`/`rmux` choice**, then handles setup and verification end to end.

---

## Architecture

```text
┌─────────────────────────────────────────────────────────────────────────┐
│  SiliGo iOS App (iPhone / iPad)                                         │
│  REST Control Plane + WebSocket Event & Terminal Stream + APNs / Island │
└───────────────────────────────▲─────────────────────────────────────────┘
                                │ LAN / Tailscale (IP + Password / TLS)
┌───────────────────────────────┴─────────────────────────────────────────┐
│  siligod hub  (Linux / macOS / Windows — single static binary, SQLite)  │
│   • Auto-discovers local tmux / rmux agents (agy / claude / codex / pi) │
│   • Transcript watcher, Git Diff, quotas(5h/7d), background tasks       │
│   • On-demand -CC control-mode terminal streaming (ref-counted)         │
│   • Multi-device presence & offline push (APNs / Push Relay / Bark)     │
└───────────▲─────────────────────────────────────────▲───────────────────┘
            │ HMAC-authenticated WS (/ws/node)        │ HTTPS POST /v1/notify
┌───────────┴─────────────────────────┐   ┌───────────┴───────────────────┐
│  siligod node (remote worker)       │   │  Optional Stateless Push Relay│
│   • Bridges remote tmux / rmux      │   │  (deploy/push-relay, CF Worker)│
└─────────────────────────────────────┘   └───────────────────────────────┘
```

---

## Key Features

- **100% Native Harness (No API Wrapper)**: Directly attaches to real interactive **agy**, **Claude Code**, **Codex**, and **Pi** sessions running in `tmux` or `rmux`, preserving native MCP servers, skills, hooks, subagents, context, and structured `5h`/`7d` quotas.
- **Zero-CGO Static Binary**: Built with `CGO_ENABLED=0` and pure-Go SQLite WAL (`modernc.org/sqlite`) for Linux / macOS (`amd64` / `arm64`) and Windows (`amd64`, with `rmux`).
- **Real-Time Events & Live Terminal Mirror**: Monotonic `seq` event log (`GET /v1/ws?after_seq=...`) with automatic `resync.required` when `after_seq > latestSeq` or the log is empty; on-demand `-CC` terminal streaming with dynamic `terminal.resize`.
- **Multi-Machine Cluster & Reboot Detection**: One binary plays both `hub` and `node` roles over HMAC-SHA256 authenticated WebSocket (`/ws/node`); OS `boot_id` detection purges stale sessions after reboots so reused pane IDs never inherit old metadata.
- **Smart Prompt Queue, Push & Live Activities**: Supports `auto`, `queue`, `cut_in`, and `interrupt` delivery, automatic idle queue drain, lock-screen approval actions (`SILIGO_APPROVAL`), ActivityKit Dynamic Island updates, and Push Relay / direct APNs / Bark.
- **Bidirectional Media & Agent CLI**: Upload images/files from iOS into the agent pane, or send files proactively from any pane via `siligod send <file> --text "..."`.

---

## Prerequisites: `tmux` or `rmux`

Install **one** terminal multiplexer before running `siligod`:

| Platform | Recommended | Install |
| :--- | :--- | :--- |
| **Linux** (Ubuntu / Debian) | `tmux` | `sudo apt install -y tmux` |
| **Linux** (Fedora / RHEL) | `tmux` | `sudo dnf install -y tmux` |
| **macOS** | `tmux` | `brew install tmux` |
| **Native Windows** | `rmux` (required) | `cargo install rmux --locked` ([Helvesec/rmux](https://github.com/Helvesec/rmux)) |

- Default `--mux auto` (`SILIGOD_MUX`) prefers `tmux` on Linux/macOS and `rmux` on Windows; use `SILIGOD_MUX_BIN` to pass an explicit path.
- Tested with **`rmux v0.11.0`** (`list-panes`, `send-keys`, `capture-pane`, `resize-window`, and `-CC` control-mode streaming).
- **Windows note**: Native `siligod.exe` builds with `rmux` support; process-tree/env discovery and Windows Service management are currently minimal stubs, so WSL2 + `tmux` + Linux `siligod` remains the most complete option.

---

## Install & Quick Start

### 1. Install `siligod`

```bash
# Latest stable release to ~/.local/bin/siligod (with SHA256 verification)
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash

# Specific version (e.g. v0.2.0)
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.2.0

# Install binary AND register auto-starting user service (--service hub or --service node)
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --service hub
```

Or via Go / source:

```bash
CGO_ENABLED=0 go install github.com/fingergohappy/siligod/cmd/siligod@latest

git clone https://github.com/fingergohappy/siligod.git && cd siligod
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/siligod ./cmd/siligod
```

### 2. Start the Hub

Create `~/.config/siligod/env` (`chmod 600`):

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
SILIGOD_LISTEN=0.0.0.0:7392
SILIGOD_TOKEN=your-strong-password
SILIGOD_MACHINE_ID=my-hub
# Optional: multiplexer backend (auto | tmux | rmux)
# SILIGOD_MUX=auto
# Optional: multi-machine cluster secret
# SILIGOD_CLUSTER_SECRET=your-cluster-secret
# Optional: stateless Cloudflare Push Relay
# SILIGOD_PUSH_RELAY_URL=https://your-relay.workers.dev
# SILIGOD_PUSH_RELAY_TOKEN=your-relay-token
EOF
chmod 600 ~/.config/siligod/env

siligod service install --hub
curl -sS http://127.0.0.1:7392/v1/health
```

> To preview without live agents, run `siligod hub --demo --token 1234`.

Open **SiliGo** on iPhone/iPad and enter:
- **Server Address**: LAN or Tailscale IP (e.g. `192.168.1.10` or `100.64.0.10` — `http://` and `:7392` are auto-filled)
- **Access Password**: `SILIGOD_TOKEN`

### 3. Connect Remote Machines (Optional Cluster Mode: `siligod node`)

```bash
siligod node \
  --hub ws://<hub-ip>:7392/ws/node \
  --id mac-mini \
  --secret <cluster-secret>
```

(Store settings in `~/.config/siligod/env` and run `siligod service install --node` for persistence; keep Hub and all Nodes on `v0.2.0+`.)

---

## Remote Access & Latency Tips (Tailscale)

### 1. Basic Setup (No Public IP / Port Forwarding)

1. Install [Tailscale](https://tailscale.com/) on your Hub, Nodes, and iPhone/iPad, signed into the same account.
2. Run `tailscale ip -4` on the Hub (e.g. `100.64.0.10`).
3. Keep `SILIGOD_LISTEN=0.0.0.0:7392` and allow port `7392` on `tailscale0`:
   ```bash
   # Ubuntu / Debian (ufw)
   sudo ufw allow in on tailscale0 to any port 7392 proto tcp

   # Fedora / RHEL (firewalld)
   sudo firewall-cmd --zone=trusted --add-interface=tailscale0 --permanent
   sudo firewall-cmd --reload
   ```
4. Connect from SiliGo iOS using `100.64.0.10` and your password (traffic is end-to-end encrypted by WireGuard).

> Optional MagicDNS HTTPS: bind Hub to `127.0.0.1:7392` and run `tailscale serve --bg --https=7392 http://127.0.0.1:7392`.

### 2. Fixing Lag (Shadowrocket / Older Tailscale Clients)

If SiliGo feels slow, stalls on reconnects, or lags in the live terminal view over **Shadowrocket's built-in Tailscale**:

- **Why**: Shadowrocket bundles an older Tailscale client whose older protocol has weaker compatibility and hole-punching, often falling back to high-latency overseas default DERP relays.
- **How to speed it up**:
  1. **Recommended — Official Tailscale iOS app**: Negotiates the latest protocol, NAT traversal, and DERP relays for the lowest latency.
  2. **If you must use Shadowrocket**: Run a **legacy-protocol-compatible DERP relay** on a nearby low-latency server and register it in your Tailscale ACL `derpMap`.
- **Verify path and RTT**:
  ```bash
  tailscale status
  tailscale ping -c 5 <peer-tailscale-ip>
  tailscale netcheck
  ```
  Aim for `direct` or a nearby custom `relay`. Full ACL policy and `derpMap` templates are in [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md).

---

## Configuration Reference

| Environment Variable | CLI Flag | Default | Description |
| :--- | :--- | :--- | :--- |
| `SILIGOD_LISTEN` | `--listen` | `127.0.0.1:7392` | Hub listen address (`0.0.0.0:7392` for LAN/Tailscale) |
| `SILIGOD_TOKEN` | `--token` | `""` | Client access password (Bearer token) |
| `SILIGOD_MACHINE_ID` | `--machine-id` | Local hostname | Hub identifier shown in SiliGo |
| `SILIGOD_MUX` / `SILIGOD_MUX_BIN` | `--mux` | `auto` | Multiplexer backend: `auto`, `tmux`, `rmux`, or path (`auto` prefers `tmux` on Unix, `rmux` on Windows) |
| `SILIGOD_DB` | `--db` | `~/.local/share/siligod/siligod.db` | SQLite WAL database path |
| `SILIGOD_CLUSTER_SECRET` | `--cluster-secret` / `--secret` | `""` | Shared HMAC secret for Hub ↔ Node `/ws/node` |
| `SILIGOD_HUB_URL` | `--hub` (`node`) | `""` | Hub WebSocket URL (`ws://` or `wss://.../ws/node`) |
| `SILIGOD_NODE_ID` | `--id` (`node`) | Local hostname | Remote node identifier |
| `SILIGOD_HOOK_SECRET` | `--hook-secret` | `""` | Optional HMAC secret for local `/internal/hook` |
| `SILIGOD_TLS_CERT` / `SILIGOD_TLS_KEY` | `--tls-cert` / `--tls-key` | `""` | Native HTTPS/WSS cert & key (hot reload) |
| `SILIGOD_PUSH_RELAY_URL` / `TOKEN` | — | `""` | Stateless Push Relay URL & Bearer token |
| `SILIGOD_APNS_KEY_PATH` / `KEY_ID` / `TEAM_ID` / `BUNDLE_ID` | — | `""` | Direct Apple APNs `.p8` credentials (do not enable with Push Relay) |
| `SILIGOD_LAUNCHERS_FILE` | `--launchers-file` | `~/.config/siligod/launchers.json` | Custom agent launch presets JSON (hot-reloaded) |
| `SILIGOD_QUESTION_ANSWER_MODE` | `--question-answer-mode` | `native` | `ask_question` mode: `native` or `escape` |
| `SILIGOD_DEMO` | `--demo` | `false` | Seed demo data |
| `SILIGOD_EVENT_RETENTION` | — | `10000` | Retained monotonic events for replay |

---

## CLI Subcommands

| Command | Description |
| :--- | :--- |
| `siligod hub [flags]` | Start the central Hub |
| `siligod node [flags]` | Start a Remote Node worker |
| `siligod service <install\|uninstall\|start\|stop\|restart\|status> [--hub\|--node]` | Manage isolated `systemd --user` / `launchd` service |
| `siligod setup [--provider all\|agy\|claude\|codex\|pi] [--uninstall]` | Install or remove isolated agent hooks |
| `siligod send [files...] [--text "<msg>"] [flags]` | Send images/files/text from a pane to iOS |
| `siligod attach\|join [--name "<alias>"] [--task "<summary>"] [--pin]` | Proactively connect current pane to SiliGo |
| `siligod rename "<newName>" [--task "<summary>"]` | Rename current session in place |
| `siligod detach\|leave` | Disconnect current session without killing `tmux` / `rmux` |
| `siligod version` | Print version, protocol version, commit, and build time |

---

## Docs & Releases

- Agent install, cluster, Tailscale ACL & legacy DERP guide: [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md)
- Stateless APNs Push Relay (Cloudflare Worker): [`deploy/push-relay/README.md`](deploy/push-relay/README.md)
- Full REST / WebSocket / APNs specification: [`PROTOCOL.md`](PROTOCOL.md)
- Automated builds & releases: [`.github/workflows/release.yml`](.github/workflows/release.yml) (pushes to `main` update `nightly`; `v*` tags publish Linux/macOS `.tar.gz`, Windows `.zip`, and `SHA256SUMS.txt`)

```bash
go test -race ./...
CGO_ENABLED=0 go test ./...
```
