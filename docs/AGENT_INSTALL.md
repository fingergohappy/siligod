# siligod Agent 安装与部署指引

本文档面向 **Claude Code / Codex / agy / Pi** 等编码 Agent。用户把本文件交给你时，**先按第 1 节向用户确认关键选项**，再按确认结果执行安装、配置、验证和交付。

> 在线地址：`https://github.com/fingergohappy/siligod/blob/main/docs/AGENT_INSTALL.md`

---

## 第 0 步：执行约束

1. **先问后做**：未确认“单机/集群”、“是否用 Tailscale”、“用 `tmux` 还是 `rmux`”之前，不要擅自改动系统防火墙、ACL 或写入配置。
2. **保护密钥**：`SILIGOD_TOKEN`、`SILIGOD_CLUSTER_SECRET`、`SILIGOD_PUSH_RELAY_TOKEN` 只写入 `~/.config/siligod/env`（权限 `0600`），不要打印明文密码到公开输出或提交到 git。
3. **原子替换升级**：升级运行中的 `~/.local/bin/siligod` 时，先写临时文件再 `mv` 覆盖，最后重启用户服务。
4. **隔离托管**：只管理 `siligod` 自己的用户级服务（Linux `systemd --user` / macOS `launchd`），不要碰无关服务。

---

## 第 1 步：必须先向用户确认的问题

开始安装前，向用户简要提问并确认以下 4 项（如果用户已在对话中说明，跳过对应问题）：

1. **部署模式：单机模式还是多机集群模式？**
   - **单机模式**：只在一台机器安装 `siligod hub`，手机直连这台机器。
   - **集群模式**：选一台主控机运行 `siligod hub`，其他 Linux / macOS / Windows 机器运行 `siligod node`，通过同一个 `SILIGOD_CLUSTER_SECRET` 汇总到 Hub。
   - （若为集群）确认：**哪台是 Hub？哪些是 Node？各自的节点名称（`machineId` / `nodeId`）是什么？**
2. **网络方式：仅局域网，还是使用 Tailscale 远程连接？**
   - **仅局域网**：使用局域网 IP（如 `192.168.x.x`）。
   - **Tailscale**：出门 5G / 外部 Wi-Fi 都能加密直连，无需公网 IP 或路由器端口转发。
3. **（若使用 Tailscale）iPhone 端使用官方 Tailscale App，还是 Shadowrocket（小火箭）自带的 Tailscale？**
   - **官方 Tailscale App（推荐）**：支持最新协议、打洞直连与最新 DERP，延迟最低。
   - **Shadowrocket（小火箭）**：自带 Tailscale 版本偏低、协议较旧，容易卡顿；需要确认**是否已有或需要配置兼容旧版协议的自建 DERP 中继**，以及 Tailscale ACL 策略是否允许修改。
4. **终端复用器：使用 `tmux` 还是 `rmux`？**
   - **Linux / macOS**：推荐 `tmux`（也可使用 `rmux`）。
   - **原生 Windows**：必须使用 `rmux`（实验性，推荐改用 WSL2 + `tmux` + Linux 版 `siligod`）。

---

## 第 2 步：环境预检

在目标机器执行：

```bash
uname -s -m
command -v tmux && tmux -V || echo "tmux: not installed"
command -v rmux && rmux --version || echo "rmux: not installed"
command -v tailscale && tailscale ip -4 || echo "tailscale: not installed / not logged in"
ls -la ~/.local/bin/siligod ~/.config/siligod/env 2>/dev/null || true
```

若 `tmux` 和 `rmux` **都未安装**，按系统先装一个：
- **Ubuntu / Debian**：`sudo apt install -y tmux`
- **Fedora / RHEL**：`sudo dnf install -y tmux`
- **macOS**：`brew install tmux`
- **Windows（或想用 `rmux`）**：`cargo install rmux --locked`（仓库：<https://github.com/Helvesec/rmux>）

---

## 第 3 步：安装或升级 `siligod`

### 方式 A：预构建静态包（推荐，Linux / macOS）

```bash
# 最新正式版（自动校验 SHA256）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash

# 或指定版本（如 v0.2.0）
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.2.0

~/.local/bin/siligod version
```

### 方式 B：源码编译（内网 / 需要最新 `main` 提交时）

```bash
git clone https://github.com/fingergohappy/siligod.git
cd siligod
COMMIT=$(git rev-parse --short HEAD)
BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
CGO_ENABLED=0 go build \
  -trimpath \
  -ldflags="-s -w -X github.com/fingergohappy/siligod/internal/version.Version=0.2.0 -X github.com/fingergohappy/siligod/internal/version.Commit=${COMMIT} -X github.com/fingergohappy/siligod/internal/version.BuildTime=${BUILD_TIME}" \
  -o ~/.local/bin/siligod.new ./cmd/siligod
chmod +x ~/.local/bin/siligod.new
mv ~/.local/bin/siligod.new ~/.local/bin/siligod
~/.local/bin/siligod version
```

> 集群模式下，**Hub 与所有远端 Node 建议同步保持同一版本（推荐 `v0.2.0` 及以上）**，以确保 `bootId` 重启检测和结构化 `quotas`（`5h` / `7d`）全部生效。

---

## 第 4 步：配置并启动服务

### A. 主控机（`siligod hub`）

创建 `~/.config/siligod/env`（若已存在请增量修改，不要直接覆盖丢失原有密钥）：

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
# 局域网 / Tailscale 通用监听地址（避免开机自启时 tailscale0 未就绪绑定失败）
SILIGOD_LISTEN=0.0.0.0:7392
SILIGOD_TOKEN=<请替换为强密码>
SILIGOD_MACHINE_ID=<主控机名，如 linux-hub>

# 终端复用器：auto | tmux | rmux（默认 auto：Unix 优先 tmux，Windows 优先 rmux）
# SILIGOD_MUX=tmux
# SILIGOD_MUX_BIN=/path/to/rmux

# 集群模式必填：随机生成的长密钥（所有 Node 必须与此完全一致）
# SILIGOD_CLUSTER_SECRET=<随机集群密钥>

# 可选：无状态 Cloudflare Push Relay（锁屏审批推送 & 灵动岛）
# SILIGOD_PUSH_RELAY_URL=https://your-relay.workers.dev
# SILIGOD_PUSH_RELAY_TOKEN=<Relay Bearer Token>
EOF
chmod 600 ~/.config/siligod/env
```

安装并启动用户服务：

```bash
siligod service install --hub
siligod service status --hub
curl -sS http://127.0.0.1:7392/v1/health
```

### B. 远端工作节点（仅集群模式：`siligod node`）

在每台远端机器上创建 `~/.config/siligod/env`：

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
# 局域网填 Hub 局域网 IP；Tailscale 填 Hub 的 100.x.x.x
SILIGOD_HUB_URL=ws://<HUB_IP>:7392/ws/node
SILIGOD_NODE_ID=<远端节点名，如 mac-mini>
SILIGOD_CLUSTER_SECRET=<与 Hub 完全相同的集群密钥>

# 若远端使用 rmux（例如 Windows），显式指定或保持 auto
# SILIGOD_MUX=rmux
EOF
chmod 600 ~/.config/siligod/env

siligod service install --node
siligod service status --node
```

升级已有二进制后重启服务：

```bash
siligod service restart --hub   # 主控机
siligod service restart --node  # 远端节点
```

---

## 第 5 步：Tailscale、ACL 策略与中继（DERP）配置

仅当用户在第 1 步确认**使用 Tailscale** 时执行本节。

### 5.1 安装并登录 Tailscale

在 Hub 机、所有 Node 机、以及 iPhone 上安装 Tailscale 并登录同一账号：
- **Linux**：`curl -fsSL https://tailscale.com/install.sh | sh && sudo tailscale up`
- **macOS**：App Store 安装或 `brew install --cask tailscale`
- **iOS**：App Store 安装 **Tailscale**（优先推荐官方 App）

获取 Hub 的 Tailscale IPv4：

```bash
tailscale ip -4
# 示例：100.64.0.10
```

### 5.2 宿主机防火墙放行 `tailscale0:7392`

保持 `SILIGOD_LISTEN=0.0.0.0:7392`，只在 `tailscale0` 接口放行 `7392/tcp`：

```bash
# Ubuntu / Debian (ufw)
sudo ufw allow in on tailscale0 to any port 7392 proto tcp

# Fedora / RHEL (firewalld)
sudo firewall-cmd --zone=trusted --add-interface=tailscale0 --permanent
sudo firewall-cmd --reload
```

> 如需 MagicDNS HTTPS：在 Tailscale 控制台开启 MagicDNS + HTTPS Certificates，让 Hub 仅监听 `127.0.0.1:7392`，再运行 `tailscale serve --bg --https=7392 http://127.0.0.1:7392`。

### 5.3 Tailscale ACL 访问策略配置

进入 Tailscale Admin Console → **Access Controls**。默认全通策略即可工作；如需**最小权限**只允许手机/节点访问 `siligod` 的 `7392` 端口，可参考以下策略（按需替换 tag/用户组）：

```json
{
  "tagOwners": {
    "tag:siligo-hub": ["autogroup:admin"],
    "tag:siligo-node": ["autogroup:admin"]
  },
  "acls": [
    // 允许管理员设备（含 iPhone）访问 Hub 的 7392 端口
    {
      "action": "accept",
      "src": ["autogroup:admin"],
      "dst": ["tag:siligo-hub:7392"]
    },
    // 集群模式：允许远端 Node 连接 Hub 的 /ws/node（7392）
    {
      "action": "accept",
      "src": ["tag:siligo-node"],
      "dst": ["tag:siligo-hub:7392"]
    }
  ]
}
```

### 5.4 卡顿优化与自建中继（DERP）配置

如果用户在手机上使用 **Shadowrocket（小火箭）自带的 Tailscale** 出现连接慢、列表转圈或真终端掉帧：

- **根因**：小火箭内置的 Tailscale 客户端版本偏低，协议较旧，兼容性与打洞能力弱于官方最新版，容易被迫绕行高延迟的官方海外 DERP 中继。
- **方案一（最推荐）**：改用 App Store 的**官方 Tailscale iOS App**，协议最新、打洞率更高、延迟最低。
- **方案二（必须使用小火箭时）**：在中继服务器上搭建**兼容旧版 Tailscale 协议的 DERP 服务器**（注意使用低延迟就近服务器），并在 Tailscale Admin Console → **Access Controls** 的 `derpMap` 中加入该节点：

```json
{
  "derpMap": {
    "OmitDefaultRegions": false,
    "Regions": {
      "900": {
        "RegionID": 900,
        "RegionCode": "custom-legacy",
        "RegionName": "Custom Legacy DERP",
        "Nodes": [
          {
            "Name": "900a",
            "RegionID": 900,
            "HostName": "<你的中继服务器域名或IP>",
            "DERPPort": 443,
            "STUNPort": 3478
          }
        ]
      }
    }
  }
}
```

- 如需避免抢占 VPN，请只保留一个 Tailscale 入口，确保 `100.64.0.0/10` 路由正常。
- 若使用 `OmitDefaultRegions: true`，仅在确认自建 DERP 稳定且所有节点都能连通时开启；一般推荐保持 `false` 作为兜底。

### 5.5 实测链路与延迟

在 Hub 或 Node 机器上执行：

```bash
# 查看是直连 (direct) 还是走中继 (relay "xxx")
tailscale status

# 实测到手机/对端节点的 RTT
tailscale ping -c 5 <对端Tailscale_IP>

# 查看各 DERP 区域延迟排行
tailscale netcheck
```

- 命中 **`direct`** 或**就近自建 `relay`** 且 RTT 较低（通常几十毫秒）：正常。
- 命中 **官方海外 DERP** 且 RTT > 150–300ms：提示用户切换官方 Tailscale App，或检查是否已下发并命中兼容旧协议的自建 DERP 节点。

---

## 第 6 步：常见故障排查

| 现象 | 排查与处理 |
| :--- | :--- |
| 手机连不上 Hub | 查 `siligod service status --hub`、`curl http://127.0.0.1:7392/v1/health`、`SILIGOD_LISTEN` 是否为 `0.0.0.0:7392`、防火墙是否放行 `tailscale0:7392` |
| 找不到任何会话 | 查是否安装了 `tmux` 或 `rmux`，且 Agent 会话确实运行在对应复用器内；必要时设置 `SILIGOD_MUX=tmux` 或 `rmux` |
| 远端 `node` 离线 / 不上报 `quotas` | 查远端 `siligod version`（需 `v0.2.0+`）、`SILIGOD_HUB_URL` 与 `SILIGOD_CLUSTER_SECRET` 是否与 Hub 一致、是否执行了 `siligod service restart --node` |
| 终端流卡顿、掉帧 | 按第 5.5 节跑 `tailscale status` / `tailscale ping` / `tailscale netcheck`，按第 5.4 节切换官方 Tailscale 或启用兼容旧协议的自建 DERP |
| 查看服务日志 | Linux：`journalctl --user -u siligod -n 50 --no-pager`；macOS：检查 LaunchAgent 对应日志 |

---

## 第 7 步：交付确认清单

向用户汇报结果前确认：
- [ ] 已明确记录部署模式（单机 / 集群）、复用器（`tmux` / `rmux`）、网络方式（局域网 / Tailscale）
- [ ] `siligod version` 符合预期（推荐 `v0.2.0+`）
- [ ] `siligod service status --hub`（及集群下各 `--node`）为运行中
- [ ] Hub 本机 `curl -sS http://127.0.0.1:7392/v1/health` 返回正常 JSON
- [ ] 集群模式下各远端节点在 Hub 的 `/v1/bootstrap` 中显示 `online: true`
- [ ] Tailscale 场景已附上 `tailscale status` / `tailscale ping` 实测结果（以及必要的 ACL / 自建 DERP 提示）
- [ ] 已告知用户在 SiliGo iOS 中填写的服务器地址（提示不要把密码写入公开记录）
