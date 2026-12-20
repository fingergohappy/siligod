# siligod

[English](README.md) | **简体中文**

[![Release](https://img.shields.io/github/v/release/fingergohappy/siligod?include_prereleases&style=flat-square)](https://github.com/fingergohappy/siligod/releases)
[![Build & Release](https://img.shields.io/github/actions/workflow/status/fingergohappy/siligod/release.yml?style=flat-square&label=build%20%26%20release)](https://github.com/fingergohappy/siligod/actions/workflows/release.yml)
[![Zero CGO](https://img.shields.io/badge/CGO-0%20(%E9%9D%99%E6%80%81%E5%8D%95%E4%BA%8C%E8%BF%9B%E5%88%B6)-00ADD8?style=flat-square)](go.mod)
[![Platforms](https://img.shields.io/badge/platforms-Linux%20%7C%20macOS%20%7C%20Windows%20(rmux)-555555?style=flat-square)](https://github.com/fingergohappy/siligod/releases)

**`siligod`** 是原生 **SiliGo** iOS 客户端的轻量级、零 CGO Go 后台守护进程。单一静态二进制同时支持 **中心主控（`siligod hub`）** 与 **远端工作节点（`siligod node`）** 双角色，用于在 Linux 与 macOS 多台机器上自动发现、实时监听、汇总并操控 `tmux` 中运行中的 **agy**、**Claude Code**、**Codex**、**Pi** 编码 Agent 会话。

---

## 系统架构

```text
┌─────────────────────────────────────────────────────────────────────────┐
│  SiliGo iOS 客户端（iPhone / iPad）                                       │
│  REST 控制面 + WebSocket 实时事件/终端流 + APNs 锁屏审批 / 灵动岛         │
└───────────────────────────────▲─────────────────────────────────────────┘
                                │ 局域网 / Tailscale（直接输 IP + 密码 / TLS）
┌───────────────────────────────┴─────────────────────────────────────────┐
│  siligod hub（Linux / macOS — 零 CGO 单二进制 + SQLite WAL）             │
│   • 自动发现本机 tmux 会话（agy / claude / codex / pi）                   │
│   • 对话时间线监听、结构化 Git Diff、智能队列自动出队                     │
│   • 按需订阅 tmux -CC 真终端实时流（多端引用计数扇出 + 自适应缩放）       │
│   • 多端在线感知与离线推送分流（APNs / Push Relay / Bark）                │
└───────────▲─────────────────────────────────────────▲───────────────────┘
            │ HMAC 鉴权长连接（/ws/node）               │ HTTPS POST /v1/notify
┌───────────┴─────────────────────────┐   ┌───────────┴───────────────────┐
│  siligod node（远端 Linux / macOS）  │   │  可选无状态 Push Relay        │
│   • 桥接远端 tmux 与四家 Agent       │   │  （deploy/push-relay CF Worker）│
│   • 本机 Git Diff 与媒体收件箱       │   └───────────────────────────────┘
└─────────────────────────────────────┘
```

---

## 核心特性

- **100% 原生 Harness 直连**：不重写 Agent 循环、不套壳无头 API，直接接管 `tmux` 里运行中的真实 **agy**、**Claude Code**、**Codex**、**Pi** 会话；完整保留原生 MCP、Skills、Hooks、子代理、上下文与额度信息，桌面终端与手机端无缝接力。
- **零 CGO 单文件静态二进制**：严格 `CGO_ENABLED=0`，使用纯 Go SQLite WAL（`modernc.org/sqlite`），开箱支持 Linux 与 macOS（`amd64` / `arm64`），单文件约 15–20 MB，无外部运行时依赖。
- **实时事件流与真终端镜像**：全局单调递增 `seq` 增量补拉（`GET /v1/ws?after_seq=...`）保证断线不丢消息；按需开启 `tmux -CC` 实时终端流，多端共享引用计数并支持动态 `terminal.resize`。
- **智能发送队列与跨 Provider 立即发送**：支持 `auto`、`queue`、`cut_in`、`interrupt` 四种投递策略，回合结束自动出队（带并发锁与同回合防重入去重），支持暂停/恢复与统一语义接口 `POST /v1/sessions/{id}/send-now`。
- **多机集群（单二进制双角色）**：主控跑 `siligod hub`，其余 Linux / macOS 机器跑 `siligod node`，通过 HMAC-SHA256 鉴权 WebSocket（±5 分钟防重放）聚合所有机器上的会话与原始 `tmux` 窗格。
- **锁屏审批、APNs 推送与灵动岛**：基于 `deviceId` 多端在线感知（前台在线设备自动跳过 APNs，仅离线/锁屏设备收推送），支持 `SILIGO_APPROVAL` 锁屏快捷审批、ActivityKit 灵动岛远程更新与 `410` 失效 Token 自动清理；兼容直连 `.p8` APNs、无状态 Cloudflare Worker Push Relay（`deploy/push-relay/`）与 Bark 兜底。
- **双向图片/文件传输与 Agent CLI**：iOS 发图自动跨机落盘并把路径注入对应 pane；任意终端 Agent 可通过 `siligod send <文件> --text "..."` 主动把图片/文件发到手机。
- **开箱即用的系统服务管理**：内置 `siligod service install|start|stop|restart|status`，自动管理 Linux `systemd --user`（内置 Fedora `systemd-oomd` 防误杀配置）与 macOS `launchd` LaunchAgent。

---

## 前置依赖：需要 `tmux` 或 `rmux`

`siligod` 通过终端复用器接管真实运行中的 Agent 会话，启动前请先安装以下**任意一个**：

- **`tmux`**（**Linux / macOS** 推荐）：
  - Ubuntu / Debian：`sudo apt install tmux`
  - Fedora / RHEL：`sudo dnf install tmux`
  - macOS：`brew install tmux`
- **`rmux`**（基于 Rust 的 `tmux` 兼容复用器 — **原生 Windows 必需**，同样支持 Linux / macOS）：
  - 通过 Cargo 安装：`cargo install rmux --locked`
  - 仓库地址：<https://github.com/Helvesec/rmux>

通过 `--mux` 或环境变量 `SILIGOD_MUX` 选择后端（可选 `auto` / `tmux` / `rmux`，或用 `SILIGOD_MUX_BIN` 指定二进制路径）：
- 默认为 `auto`：Linux/macOS 优先找 `tmux`，Windows 优先找 `rmux`。
- 已实测兼容 `rmux v0.11.0`（`list-panes`、`send-keys`、`capture-pane`、`resize-window` 及 `-CC` 控制模式实时输出流）。

> **Windows 提示**：现已支持交叉编译原生 `siligod.exe` 并搭配 `rmux` 使用；目前 Windows 端进程树/环境变量探测与系统服务托管仍为最小占位，如需开箱即用的完整自动发现体验，仍推荐 **WSL2 + `tmux` + Linux 版 `siligod`**。

---

## 一键安装

### Linux & macOS（GitHub Release 预构建静态包，推荐）

```bash
# 一键安装最新正式版到 ~/.local/bin/siligod（自动校验 SHA256）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash
```

更多安装选项：

```bash
# 安装指定版本
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.2.0

# 安装 main 分支最新自动构建版（nightly）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version nightly

# 安装到自定义目录（如 /usr/local/bin）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --dir /usr/local/bin

# 安装二进制并顺手注册开机自启用户服务（--service hub 或 --service node）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --service hub
```

### 通过 Go 安装

```bash
CGO_ENABLED=0 go install github.com/fingergohappy/siligod/cmd/siligod@latest
```

### 本地源码编译

```bash
git clone https://github.com/fingergohappy/siligod.git
cd siligod
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/siligod ./cmd/siligod
siligod version
```

---

## 快速开始

### 1. 启动主控 Hub

```bash
siligod hub \
  --listen 0.0.0.0:7392 \
  --token <你的访问密码> \
  --machine-id my-linux
```

打开 iPhone / iPad 上的 **SiliGo**，直接填写两项即可连接：
- **服务器地址**：服务器局域网或 Tailscale IP（如 `192.168.1.10` 或 `100.64.0.10`，可省略 `http://` 与默认端口 `:7392`）
- **访问密码**：`<你的访问密码>`

在终端验证健康检查：

```bash
curl -s http://127.0.0.1:7392/v1/health
```

> 暂未运行真实 `tmux` Agent 时，可追加 `--demo` 参数启动内置演示数据体验完整界面。

> 想直接让编码 Agent（Claude Code / Codex / agy / Pi）帮你一键安装、配置服务和排查？把 [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md) 交给它即可。

### 2. 配置为后台常驻服务（可选）

创建环境变量文件 `~/.config/siligod/env`（权限 `0600`）：

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
SILIGOD_LISTEN=0.0.0.0:7392
SILIGOD_TOKEN=请替换为你的强密码
SILIGOD_MACHINE_ID=my-hub
# 可选：多机集群共享密钥
# SILIGOD_CLUSTER_SECRET=请替换为随机集群密钥
# 可选：无状态 Cloudflare Worker Push Relay（用于 APNs 与灵动岛推送）
# SILIGOD_PUSH_RELAY_URL=https://your-relay.workers.dev
# SILIGOD_PUSH_RELAY_TOKEN=请替换为Relay鉴权Token
EOF
chmod 600 ~/.config/siligod/env

siligod service install --hub
siligod service status --hub
```

### 3. 接入更多机器（`siligod node`）

在其他 Linux / macOS 机器上安装 `siligod` 后，使用与 Hub 相同的 `--cluster-secret` 启动节点：

```bash
siligod node \
  --hub ws://<Hub地址>:7392/ws/node \
  --id mac-mini \
  --secret <集群密钥>
```

---

## Tailscale 远程连接指南

如果希望在出门使用 5G 流量或外部 Wi-Fi 时远程连接家/公司的 `siligod hub`，且无需配置公网 IP 或路由器端口转发，推荐使用 [Tailscale](https://tailscale.com/) 组建加密内网。

### 1. 服务端与手机端安装并登录同一账号

在运行 `siligod hub` 的机器和 iPhone / iPad 上安装 Tailscale，并登录**同一个 Tailscale 账号**：

- **Linux（Ubuntu / Debian / Fedora）**：
  ```bash
  curl -fsSL https://tailscale.com/install.sh | sh
  sudo tailscale up
  ```
- **macOS**：在 Mac App Store 安装 Tailscale，或执行 `brew install --cask tailscale` 后登录。
- **iPhone / iPad**：在 App Store 安装 **Tailscale** 并登录。

### 2. 获取 Hub 所在机器的 Tailscale IP

在运行 `siligod hub` 的机器终端执行：

```bash
tailscale ip -4
# 示例输出：100.64.0.10
```

### 3. 安全启动 `siligod hub`

按需任选以下一种监听方式：

- **方式 A：局域网 + Tailscale 双通（使用 `systemd --user` / `launchd` 开机自启时推荐）**
  监听 `0.0.0.0:7392`（或在 `~/.config/siligod/env` 中设置 `SILIGOD_LISTEN=0.0.0.0:7392`），可避免开机自启时 `tailscale0` 网卡尚未就绪导致绑定失败：
  ```bash
  siligod hub \
    --listen 0.0.0.0:7392 \
    --token <你的访问密码> \
    --machine-id my-linux
  ```
  如果 Linux 宿主机开启了防火墙，请放行 `tailscale0` 接口上的 `7392` 端口：
  ```bash
  # Ubuntu / Debian (ufw)
  sudo ufw allow in on tailscale0 to any port 7392 proto tcp

  # Fedora / RHEL (firewalld)
  sudo firewall-cmd --zone=trusted --add-interface=tailscale0 --permanent
  sudo firewall-cmd --reload
  ```
- **方式 B：仅限 Tailscale 访问（对局域网与公网完全不可见）**
  直接绑定到你的 Tailscale IPv4 地址：
  ```bash
  siligod hub \
    --listen 100.64.0.10:7392 \
    --token <你的访问密码> \
    --machine-id my-linux
  ```
  > 提示：若配置了开机自启用户服务，更推荐“方式 A + 防火墙仅放行 `tailscale0`”，避免系统重启时因 `tailscale0` 尚未启动而绑定失败。

### 4. 在 SiliGo iOS 上远程连接

1. 在 iPhone / iPad 上打开 **Tailscale** 开关（5G 或任意外部 Wi-Fi 均可）。
2. 打开 **SiliGo**，填写两项即可直连：
   - **服务器地址**：`100.64.0.10`（会自动补全 `http://` 与默认端口 `:7392`）
   - **访问密码**：`<你的访问密码>`

> 即使填写 `http://`，经由 Tailscale 传输的全部流量也已经过 WireGuard 端到端加密。

### 5. 连接卡顿优化与提速（小火箭 / 旧版 Tailscale）

如果你在 iPhone 上通过 **Shadowrocket（小火箭）自带的 Tailscale** 连接 `siligod` 时感觉明显卡顿、列表加载慢或真终端掉帧：

- **原因**：小火箭自带的 Tailscale 客户端版本太低，协议较旧，兼容性与打洞能力不如新版官方客户端，容易被迫绕行高延迟的官方海外 DERP 中继。
- **如何提升速度**：
  1. **最推荐：改用官方 Tailscale iOS App**：在 App Store 安装最新版官方 Tailscale 并登录同一账号，可直接使用最新协议、更稳定的打洞直连与 DERP 中继，延迟最低。
  2. **若必须使用小火箭：使用兼容旧版协议的自建 DERP 中继**：在中继服务器上搭建兼容旧版 Tailscale 协议的 DERP 服务，并在 Tailscale 控制台 ACL 的 `derpMap` 中配置该就近节点，让旧版客户端走低延迟中继而不是远端官方节点。
- **排查当前路径与延迟**：
  ```bash
  tailscale status
  tailscale ping -c 5 <对端Tailscale_IP>
  tailscale netcheck
  ```
  理想状态是 `direct`（直连）或命中就近的自建 `relay` 区域。完整安装、升级、`derpMap` 示例与排错步骤见 [`docs/AGENT_INSTALL.md`](docs/AGENT_INSTALL.md)。

### 6. 进阶可选：MagicDNS HTTPS 与跨网多机集群

- **通过 `tailscale serve` 开启 MagicDNS HTTPS**：
  在 Tailscale 控制台开启 **MagicDNS** 与 **HTTPS Certificates** 后，保持 `siligod hub` 仅监听本机 `127.0.0.1:7392`，再执行：
  ```bash
  tailscale serve --bg --https=7392 http://127.0.0.1:7392
  ```
  随后在 SiliGo 服务器地址中填写 `https://<machine>.<tailnet>.ts.net:7392` 即可。

- **跨网络接入更多机器（`siligod node`）**：
  同一 Tailscale 网络下的其他 Linux / macOS 机器可直接通过 Hub 的 Tailscale IP 加入集群：
  ```bash
  siligod node \
    --hub ws://100.64.0.10:7392/ws/node \
    --id mac-mini \
    --secret <集群密钥>
  ```

---

## 配置速查表

所有配置均支持通过环境变量（`~/.config/siligod/env`）或命令行参数传入（命令行参数优先级高于环境变量）：

| 环境变量 | 命令行参数 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `SILIGOD_LISTEN` | `--listen` | `127.0.0.1:7392` | Hub 监听地址（局域网 / Tailscale 建议 `0.0.0.0:7392`） |
| `SILIGOD_TOKEN` | `--token` | `""` | 客户端访问密码（Bearer Token） |
| `SILIGOD_MACHINE_ID` | `--machine-id` | 本机主机名 | SiliGo 中显示的主机标识 |
| `SILIGOD_DB` | `--db` | `~/.local/share/siligod/siligod.db` | SQLite WAL 数据文件路径 |
| `SILIGOD_PUBLIC_URL` | `--public-url` | `""` | 可选公网或 Tailscale 访问地址 |
| `SILIGOD_CLUSTER_SECRET` | `--cluster-secret` / `--secret` | `""` | Hub ↔ Node `/ws/node` 集群 HMAC 共享密钥 |
| `SILIGOD_HOOK_SECRET` | `--hook-secret` | `""` | 本机 `/internal/hook` 可选 HMAC 密钥 |
| `SILIGOD_TLS_CERT` / `SILIGOD_TLS_KEY` | `--tls-cert` / `--tls-key` | `""` | 原生 HTTPS/WSS 证书与私钥（支持零停机热重载） |
| `SILIGOD_PUSH_RELAY_URL` | — | `""` | 无状态 Push Relay 服务地址（如 Cloudflare Worker） |
| `SILIGOD_PUSH_RELAY_TOKEN` | — | `""` | Push Relay `POST /v1/notify` 鉴权 Token |
| `SILIGOD_APNS_KEY_PATH` / `KEY_ID` / `TEAM_ID` / `BUNDLE_ID` | — | `""` | 直连 Apple APNs `.p8` 凭据（勿与 Push Relay 同时开启以免重复推送） |
| `SILIGOD_DEMO` | `--demo` | `false` | 开启内置演示模式 |
| `SILIGOD_EVENT_RETENTION` | — | `10000` | 增量回放保留的最近事件条数 |
| `SILIGOD_HUB_URL` | `--hub`（`node`） | `""` | Hub WebSocket 地址（`ws://` 或 `wss://.../ws/node`） |
| `SILIGOD_NODE_ID` | `--id`（`node`） | 本机主机名 | 远端节点标识 |
| `SILIGOD_LAUNCHERS_FILE` | `--launchers-file` | `~/.config/siligod/launchers.json` | 自定义 Agent 启动预设 JSON 文件（热加载免重启） |
| `SILIGOD_QUESTION_ANSWER_MODE` | `--question-answer-mode` | `native` | 交互式问题卡片作答策略：`native`（优先原生 TUI 按键选中提交，异常自动回退 `escape`）或 `escape`（`Esc` 关弹窗后文本注入） |
| `SILIGOD_MUX` / `SILIGOD_MUX_BIN` | `--mux` | `auto` | 终端复用器后端：`auto`、`tmux`、`rmux` 或二进制路径（`auto` 在 Linux/macOS 优先 `tmux`，Windows 优先 `rmux`） |

### 自定义 Agent 启动预设（`launchers.json`）

如果你在终端配置了多个启动别名或账号（如 `cl`、`cl-work`、`co`），可创建 `~/.config/siligod/launchers.json`（修改后实时生效，无需重启 `siligod`）：

```json
[
  { "id": "agy", "label": "Antigravity", "provider": "agy", "command": "agy" },
  { "id": "cl", "label": "Claude", "provider": "claude", "command": "cl", "description": "默认账号" },
  { "id": "cl-work", "label": "Claude Work", "provider": "claude", "command": "cl-work", "description": "工作账号" },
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
| `siligod service <install\|uninstall\|start\|stop\|restart\|status> [--hub\|--node]` | 管理隔离的 `systemd --user`（Linux）或 `launchd`（macOS）后台服务 |
| `siligod setup [--provider all\|agy\|claude\|codex\|pi] [--uninstall]` | 安装或卸载隔离的 Agent Hook 配置 |
| `siligod send [files...] [--text "<msg>"] [flags]` | 从终端 Agent 窗格主动向 iOS 发送图片/文件/文本（默认自动连接该会话） |
| `siligod attach\|join [--name "<别名>"] [--task "<任务>"] [--pin]` | 主动将当前 Agent 窗格接入 SiliGo 工作台 |
| `siligod rename "<新名称>" [--task "<任务>"]` | 原地重命名当前 Agent 会话 |
| `siligod detach\|leave` | 从 SiliGo 断开当前会话（不杀 `tmux` 进程） |
| `siligod version` | 打印版本、协议版本、Commit 与构建时间 |

---

## 可选：无状态 APNs Push Relay

如希望在不向每台服务器分发 Apple `.p8` 私钥的前提下使用锁屏审批推送与灵动岛远程更新，可部署仓库内置的 Cloudflare Worker：[`deploy/push-relay/README.md`](deploy/push-relay/README.md)。

---

## 开发与自动发布

```bash
# 运行完整单测（含竞态检测与零 CGO 验证）
go test -race ./...
CGO_ENABLED=0 go test ./...

# 本地交叉编译全平台静态二进制
CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/siligod-linux-amd64 ./cmd/siligod
CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/siligod-linux-arm64 ./cmd/siligod
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/siligod-darwin-arm64 ./cmd/siligod
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/siligod-darwin-amd64 ./cmd/siligod
```

- 每次推送到 `main` 分支，GitHub Actions（[`.github/workflows/release.yml`](.github/workflows/release.yml)）会自动跑完测试、交叉编译 4 平台静态包并更新滚动 `nightly` 预发布；
- 推送版本标签（如 `git tag -a v0.1.0 -m "Release v0.1.0" && git push origin v0.1.0`）会自动构建并发布正式 GitHub Release（附带 4 平台 `.tar.gz`、`SHA256SUMS.txt` 与 `install.sh`）。

完整前后端 REST / WebSocket / APNs 协议规范请参阅 [`PROTOCOL.md`](PROTOCOL.md)。
