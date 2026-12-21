# siligod

[English](README.md) | **简体中文** · [宣传主页](https://fingergohappy.github.io/siligod/) · [App Store](https://apps.apple.com/app/id6849102298)

[![Release](https://img.shields.io/github/v/release/fingergohappy/siligod?include_prereleases&style=flat-square)](https://github.com/fingergohappy/siligod/releases)
[![Build & Release](https://img.shields.io/github/actions/workflow/status/fingergohappy/siligod/release.yml?style=flat-square&label=build%20%26%20release)](https://github.com/fingergohappy/siligod/actions/workflows/release.yml)
[![Zero CGO](https://img.shields.io/badge/CGO-0%20(%E9%9D%99%E6%80%81%E5%8D%95%E4%BA%8C%E8%BF%9B%E5%88%B6)-00ADD8?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-Linux%20%7C%20macOS%20%7C%20Windows%20(rmux)-555555?style=flat-square)](https://github.com/fingergohappy/siligod/releases)

**`siligod`** 是原生 **SiliGo** iOS 客户端的轻量级、零 CGO Go 后台守护进程。单一静态二进制同时支持 **中心主控（`siligod hub`）** 与 **远端工作节点（`siligod node`）** 双角色，用于在 Linux、macOS 和 Windows 上通过 `tmux` / `rmux` 自动发现、实时监听、汇总并操控 **agy**、**Claude Code**、**Codex**、**Pi** 会话。

> **让 AI Agent 帮你安装？** 直接把 [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md) 交给 Claude Code / Codex / agy / Pi，它会先向你确认**单机/集群模式、是否使用 Tailscale、ACL 策略与 DERP 中继、复用器选择**，再自动完成安装和验证。

---

## 系统架构

```text
┌─────────────────────────────────────────────────────────────────────────┐
│  SiliGo iOS 客户端（iPhone / iPad）                                       │
│  REST 控制面 + WebSocket 实时事件/终端流 + APNs 锁屏审批 / 灵动岛         │
└───────────────────────────────▲─────────────────────────────────────────┘
                                │ 局域网 / Tailscale（IP + 密码 / TLS）
┌───────────────────────────────┴─────────────────────────────────────────┐
│  siligod hub（Linux / macOS / Windows — 零 CGO 单二进制 + SQLite WAL）   │
│   • 自动发现本机 tmux / rmux 会话（agy / claude / codex / pi）            │
│   • 对话时间线监听、结构化 Git Diff、配额(5h/7d)、后台任务与队列出队       │
│   • 按需订阅 -CC 真终端实时流（多端引用计数扇出 + 自适应缩放）             │
│   • 多端在线感知与离线推送分流（APNs / Push Relay / Bark）                │
└───────────▲─────────────────────────────────────────▲───────────────────┘
            │ HMAC 鉴权长连接（/ws/node）               │ HTTPS POST /v1/notify
┌───────────┴─────────────────────────┐   ┌───────────┴───────────────────┐
│  siligod node（远端工作节点）         │   │  可选无状态 Push Relay        │
│   • 桥接远端 tmux / rmux 与四家 Agent│   │  （deploy/push-relay CF Worker）│
└─────────────────────────────────────┘   └───────────────────────────────┘
```

---

## 核心特性

- **100% 原生 Harness 直连**：直接接管 `tmux` / `rmux` 里运行中的真实 **agy**、**Claude Code**、**Codex**、**Pi** 会话，完整保留原生 MCP、Skills、Hooks、子代理、上下文与结构化 `5h`/`7d` 配额信息。
- **零 CGO 单文件静态二进制**：严格 `CGO_ENABLED=0`，纯 Go SQLite WAL（`modernc.org/sqlite`），开箱支持 Linux / macOS（`amd64` / `arm64`）与 Windows（`amd64`，搭配 `rmux`）。
- **实时事件流与真终端镜像**：全局单调递增 `seq` 增量补拉（`GET /v1/ws?after_seq=...`），库重建或 `after_seq > latestSeq` 自动触发 `resync.required`；按需开启 `-CC` 实时终端流与动态 `terminal.resize`。
- **多机集群与重启自检**：单二进制双角色（`hub` / `node`），HMAC-SHA256 鉴权 WebSocket（±5 分钟防重放）；基于 OS `boot_id` 自动检测机器重启并清理过期会话，防止 `paneId` 复用继承旧元数据。
- **智能队列、锁屏审批与灵动岛**：支持 `auto`、`queue`、`cut_in`、`interrupt` 投递策略与回合结束自动出队；支持 `SILIGO_APPROVAL` 锁屏快捷审批、ActivityKit 灵动岛与 Push Relay / 直连 APNs / Bark。
- **双向文件传输与 Agent CLI**：iOS 发图自动落盘并注入 pane；终端 Agent 可通过 `siligod send <文件> --text "..."` 主动把图片/文件发到手机。

---

## 前置依赖：`tmux` 或 `rmux`

启动 `siligod` 前，请先在目标机器安装以下**任意一个**终端复用器：

| 平台 | 推荐 | 安装命令 |
| :--- | :--- | :--- |
| **Linux**（Ubuntu/Debian） | `tmux` | `sudo apt install -y tmux` |
| **Linux**（Fedora/RHEL） | `tmux` | `sudo dnf install -y tmux` |
| **macOS** | `tmux` | `brew install tmux` |
| **原生 Windows** | `rmux`（必需） | `cargo install rmux --locked`（[Helvesec/rmux](https://github.com/Helvesec/rmux)） |

- `siligod` 默认 `--mux auto`（环境变量 `SILIGOD_MUX`）：Linux/macOS 优先查找 `tmux`，Windows 优先查找 `rmux`；也可用 `SILIGOD_MUX_BIN` 指定具体路径。
- 已实测兼容 **`rmux v0.11.0`**（`list-panes`、`send-keys`、`capture-pane`、`resize-window` 及 `-CC` 实时输出流）。
- **Windows 提示**：原生 `siligod.exe` 已支持交叉编译并搭配 `rmux`；当前 Windows 进程树/环境变量探测与系统服务托管仍为最小占位，追求完整开箱体验仍推荐 **WSL2 + `tmux` + Linux 版 `siligod`**。

---

## 安装与快速开始

### 1. 安装 `siligod`

```bash
# 一键安装最新正式版到 ~/.local/bin/siligod（自动校验 SHA256）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash

# 安装指定版本（如 v0.2.0）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.2.0

# 安装并顺手注册开机自启用户服务（--service hub 或 --service node）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --service hub
```

也可以通过 Go 安装或本地源码编译：

```bash
# Go install
CGO_ENABLED=0 go install github.com/fingergohappy/siligod/cmd/siligod@latest

# 源码编译
git clone https://github.com/fingergohappy/siligod.git && cd siligod
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/siligod ./cmd/siligod
```

### 2. 启动主控 Hub（单机 / 集群主控）

创建 `~/.config/siligod/env`（权限 `0600`）：

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
SILIGOD_LISTEN=0.0.0.0:7392
SILIGOD_TOKEN=请替换为你的强密码
SILIGOD_MACHINE_ID=my-hub
# 可选：指定复用器（auto | tmux | rmux）
# SILIGOD_MUX=auto
# 可选：多机集群共享密钥
# SILIGOD_CLUSTER_SECRET=请替换为随机集群密钥
# 可选：无状态 Cloudflare Worker Push Relay
# SILIGOD_PUSH_RELAY_URL=https://your-relay.workers.dev
# SILIGOD_PUSH_RELAY_TOKEN=请替换为Relay鉴权Token
EOF
chmod 600 ~/.config/siligod/env

siligod service install --hub
curl -sS http://127.0.0.1:7392/v1/health
```

> 暂未运行真实 Agent 时，可前台执行 `siligod hub --demo --token 1234` 预览演示数据。

打开 **SiliGo iOS**，填写两项即可连接：
- **服务器地址**：服务器局域网或 Tailscale IP（如 `192.168.1.10` 或 `100.64.0.10`，可省略 `http://` 与 `:7392`）
- **访问密码**：`SILIGOD_TOKEN`

### 3. 接入远端节点（集群模式可选：`siligod node`）

在其他 Linux / macOS / Windows 机器上安装 `siligod` 后，使用与 Hub 相同的 `SILIGOD_CLUSTER_SECRET` 启动：

```bash
siligod node \
  --hub ws://<Hub地址>:7392/ws/node \
  --id mac-mini \
  --secret <集群密钥>
```

（建议写入 `~/.config/siligod/env` 后执行 `siligod service install --node` 常驻运行；Hub 与所有 Node 推荐同步保持 `v0.2.0+`。）

---

## Tailscale 远程连接与卡顿提速

### 1. 基础接入（免公网 IP / 端口转发）

1. 在 Hub 机、所有 Node 机、以及 iPhone 上安装 [Tailscale](https://tailscale.com/) 并登录同一账号。
2. 在 Hub 机执行 `tailscale ip -4` 获取地址（如 `100.64.0.10`）。
3. 保持 `SILIGOD_LISTEN=0.0.0.0:7392`（避免开机时 `tailscale0` 未就绪绑定失败），Linux 宿主机仅放行 `tailscale0:7392`：
   ```bash
   # Ubuntu / Debian (ufw)
   sudo ufw allow in on tailscale0 to any port 7392 proto tcp

   # Fedora / RHEL (firewalld)
   sudo firewall-cmd --zone=trusted --add-interface=tailscale0 --permanent
   sudo firewall-cmd --reload
   ```
4. 在 SiliGo iOS 中填入 `100.64.0.10` 与密码即可（Tailscale 内部已通过 WireGuard 端到端加密）。

> 可选 MagicDNS HTTPS：保持 Hub 监听 `127.0.0.1:7392`，执行 `tailscale serve --bg --https=7392 http://127.0.0.1:7392`。

### 2. 连接卡顿优化与提速（小火箭 / 旧版 Tailscale）

如果使用 **Shadowrocket（小火箭）自带的 Tailscale** 连接时感觉明显卡顿、列表加载慢或终端掉帧：

- **原因**：小火箭自带的 Tailscale 客户端版本偏低，协议较旧，兼容性与打洞能力弱于最新版官方客户端，容易被迫绕行高延迟的官方海外 DERP 中继。
- **如何提速**：
  1. **最推荐：改用官方 Tailscale iOS App**：支持最新协议、更稳定的打洞直连与 DERP 中继，延迟最低。
  2. **若必须用小火箭：启用兼容旧版协议的自建 DERP 中继**：在低延迟中继服务器上搭建兼容旧版协议的 DERP 服务，并添加到 Tailscale 控制台 ACL 的 `derpMap`（让旧版客户端走就近中继而非远端官方节点）。
- **验证路径与延迟**：
  ```bash
  tailscale status
  tailscale ping -c 5 <对端Tailscale_IP>
  tailscale netcheck
  ```
  理想状态是 `direct`（直连）或命中就近的自建 `relay`。完整的 ACL 最小权限策略与 `derpMap` 配置模板见 [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md#第-5-步tailscaleacl-策略与中继derp配置)。

---

## 配置速查表

所有配置支持环境变量（`~/.config/siligod/env`）或命令行参数（参数优先）：

| 环境变量 | 命令行参数 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `SILIGOD_LISTEN` | `--listen` | `127.0.0.1:7392` | Hub 监听地址（局域网 / Tailscale 建议 `0.0.0.0:7392`） |
| `SILIGOD_TOKEN` | `--token` | `""` | 客户端访问密码（Bearer Token） |
| `SILIGOD_MACHINE_ID` | `--machine-id` | 本机主机名 | SiliGo 中显示的主机标识 |
| `SILIGOD_MUX` / `SILIGOD_MUX_BIN` | `--mux` | `auto` | 终端复用器：`auto`、`tmux`、`rmux` 或二进制路径（Unix 优先 `tmux`，Windows 优先 `rmux`） |
| `SILIGOD_DB` | `--db` | `~/.local/share/siligod/siligod.db` | SQLite WAL 数据文件路径 |
| `SILIGOD_CLUSTER_SECRET` | `--cluster-secret` / `--secret` | `""` | Hub ↔ Node `/ws/node` 集群 HMAC 共享密钥 |
| `SILIGOD_HUB_URL` | `--hub`（`node`） | `""` | Hub WebSocket 地址（`ws://` 或 `wss://.../ws/node`） |
| `SILIGOD_NODE_ID` | `--id`（`node`） | 本机主机名 | 远端节点标识 |
| `SILIGOD_HOOK_SECRET` | `--hook-secret` | `""` | 本机 `/internal/hook` 可选 HMAC 密钥 |
| `SILIGOD_TLS_CERT` / `SILIGOD_TLS_KEY` | `--tls-cert` / `--tls-key` | `""` | 原生 HTTPS/WSS 证书与私钥（热重载） |
| `SILIGOD_PUSH_RELAY_URL` / `TOKEN` | — | `""` | 无状态 Push Relay 地址与 Bearer Token |
| `SILIGOD_APNS_KEY_PATH` / `KEY_ID` / `TEAM_ID` / `BUNDLE_ID` | — | `""` | 直连 Apple APNs `.p8` 凭据（勿与 Push Relay 同时开启） |
| `SILIGOD_LAUNCHERS_FILE` | `--launchers-file` | `~/.config/siligod/launchers.json` | 自定义 Agent 启动预设 JSON（热加载） |
| `SILIGOD_QUESTION_ANSWER_MODE` | `--question-answer-mode` | `native` | 交互式问题作答：`native` 或 `escape` |
| `SILIGOD_DEMO` | `--demo` | `false` | 开启内置演示模式 |
| `SILIGOD_EVENT_RETENTION` | — | `10000` | 增量回放保留的最近事件条数 |

### 自定义 Agent 启动预设（`launchers.json`）

```json
[
  { "id": "agy", "label": "Antigravity", "provider": "agy", "command": "agy" },
  { "id": "cl", "label": "Claude", "provider": "claude", "command": "cl", "description": "默认账号" },
  { "id": "co", "label": "Codex", "provider": "codex", "command": "co" },
  { "id": "pi", "label": "Pi", "provider": "pi", "command": "pi" }
]
```

---

## CLI 子命令一览

| 子命令 | 说明 |
| :--- | :--- |
| `siligod hub [flags]` | 启动中心 Hub（REST + WebSocket + SQLite WAL + 集群桥接） |
| `siligod node [flags]` | 启动远端工作节点并连接至 Hub |
| `siligod service <install\|uninstall\|start\|stop\|restart\|status> [--hub\|--node]` | 管理用户级后台服务（Linux `systemd --user` / macOS `launchd`） |
| `siligod setup [--provider all\|agy\|claude\|codex\|pi] [--uninstall]` | 安装或卸载隔离的 Agent Hook 配置 |
| `siligod send [files...] [--text "<msg>"] [flags]` | 从终端 Agent 窗格主动向 iOS 发送图片/文件/文本 |
| `siligod attach\|join [--name "<别名>"] [--task "<任务>"] [--pin]` | 主动将当前 Agent 窗格接入 SiliGo |
| `siligod rename "<新名称>" [--task "<任务>"]` | 原地重命名当前 Agent 会话 |
| `siligod detach\|leave` | 从 SiliGo 断开当前会话（不杀 `tmux` / `rmux` 进程） |
| `siligod version` | 打印版本、协议版本、Commit 与构建时间 |

---

## 相关文档与发布

- Agent 安装、集群、Tailscale ACL 与 DERP 提速指引：[`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md)
- 无状态 APNs Push Relay（Cloudflare Worker）：[`deploy/push-relay/README.md`](deploy/push-relay/README.md)
- 完整 REST / WebSocket / APNs 协议规范：[`PROTOCOL.md`](PROTOCOL.md)
- 自动构建与发布：[`.github/workflows/release.yml`](.github/workflows/release.yml)（推送 `main` 更新 `nightly`，推送 `v*` tag 自动发布 Linux/macOS `.tar.gz` 与 Windows `.zip` 及 `SHA256SUMS.txt`）

```bash
go test -race ./...
CGO_ENABLED=0 go test ./...
```
