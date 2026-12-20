# siligod Agent 安装与运维指引（给编码 Agent 阅读）

本文档专门面向 **Claude Code / Codex / agy / Pi** 等终端编码 Agent，帮助你在用户授权下，安全、完整地完成 **`siligod`** 的安装、配置、升级、服务托管、远端节点接入以及 **Tailscale / 小火箭（Shadowrocket）卡顿提速排查**。

> 你也可以把本文件链接直接发给用户或另一个 Agent 执行：
> `https://github.com/fingergohappy/siligod/blob/main/docs/AGENT_INSTALL.md`

---

## 0. 执行原则（必读）

1. **只安装当前角色需要的模式**：
   - 主控机（iOS 端直接连接的机器）运行 `siligod hub`。
   - 其他需要纳管的 Linux / macOS 机器运行 `siligod node`。
2. **保护密钥**：`SILIGOD_TOKEN`、`SILIGOD_CLUSTER_SECRET`、`SILIGOD_PUSH_RELAY_TOKEN` 写入 `~/.config/siligod/env`（权限 `0600`），不要把明文密码打印到公开日志或仓库中。
3. **原子替换升级**：如果 `~/.local/bin/siligod` 正在运行，先下载/编译到临时路径再 `mv` 覆盖，然后重启用户服务。
4. **不要触碰无关服务**：`siligod` 使用独立的用户级服务 `siligod.service`（Linux `systemd --user`）或 LaunchAgent（macOS `launchd`）。

---

## 1. 环境预检

在目标机器执行：

```bash
uname -s -m
command -v tmux && tmux -V || echo "tmux not installed"
command -v rmux && rmux --version || echo "rmux not installed"
command -v tailscale && tailscale ip -4 || echo "tailscale not installed / not logged in"
ls -la ~/.local/bin/siligod ~/.config/siligod/env 2>/dev/null || true
```

确认项：
- 系统支持 Linux / macOS（`amd64` / `arm64`）以及原生 Windows（`amd64`，实验性）。
- **必须安装 `tmux` 或 `rmux` 其中之一**（否则 `siligod` 无法接管/发现终端会话）：
  - **Linux / macOS**：优先用 `tmux`（`sudo apt install tmux` / `sudo dnf install tmux` / `brew install tmux`）；也可用 `rmux`。
  - **原生 Windows**：必须安装 `rmux`（`cargo install rmux --locked`，详见 <https://github.com/Helvesec/rmux>），或改用 **WSL2 + `tmux` + Linux 版 `siligod`**。
  - 若使用 `rmux`，可通过 `--mux rmux` 或在 `~/.config/siligod/env` 中设置 `SILIGOD_MUX=rmux` 显式指定（默认 `auto` 会在 Linux/macOS 优先找 `tmux`，在 Windows 优先找 `rmux`）。
- 如需跨网远程访问，确认已安装并登录 `tailscale`（获取本机 `100.x.x.x`）。

---

## 2. 安装或升级 `siligod`

### 方式 A：安装最新正式版（推荐）

```bash
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash
~/.local/bin/siligod version
```

安装指定版本（如 `v0.2.0`）：

```bash
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.2.0
```

安装滚动 `nightly` 版：

```bash
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version nightly
```

### 方式 B：源码编译安装（开发机 / 内网无法访问 GitHub Releases 时）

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

确保 `~/.local/bin` 在 `PATH` 中；若不在，提示用户加入 `~/.zshrc` 或 `~/.bashrc`。

---

## 3. 配置并启动主控 `siligod hub`

1. 创建 `~/.config/siligod/env`（若已存在，请先备份或只按需增量修改）：

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
SILIGOD_LISTEN=0.0.0.0:7392
SILIGOD_TOKEN=<请替换为强密码>
SILIGOD_MACHINE_ID=<本机标识，如 linux-hub>

# 可选：终端复用器后端（auto | tmux | rmux），默认 auto（Unix 优先 tmux，Windows 优先 rmux）
# SILIGOD_MUX=tmux
# SILIGOD_MUX_BIN=/path/to/rmux

# 可选：多机集群共享密钥（要接入 siligod node 时必填）
# SILIGOD_CLUSTER_SECRET=<随机生成的长密钥>

# 可选：无状态 Cloudflare Push Relay（锁屏审批推送 & 灵动岛）
# SILIGOD_PUSH_RELAY_URL=https://your-relay.workers.dev
# SILIGOD_PUSH_RELAY_TOKEN=<Relay Bearer Token>
EOF
chmod 600 ~/.config/siligod/env
```

2. 若 Linux 开启了防火墙，仅在 `tailscale0` 接口放行 `7392/tcp`：

```bash
# Ubuntu / Debian (ufw)
sudo ufw allow in on tailscale0 to any port 7392 proto tcp

# Fedora / RHEL (firewalld)
sudo firewall-cmd --zone=trusted --add-interface=tailscale0 --permanent
sudo firewall-cmd --reload
```

3. 安装并启动开机自启用户服务：

```bash
siligod service install --hub
siligod service status --hub
```

4. 验证服务健康检查：

```bash
curl -sS http://127.0.0.1:7392/v1/health
```

如果返回 HTTP 200 JSON，即可告知用户在 **SiliGo iOS** 中填写：
- **服务器地址**：`<Tailscale IPv4>` 或局域网 IP（可省略 `http://` 与 `:7392`）
- **访问密码**：`SILIGOD_TOKEN`

---

## 4. 接入远端工作节点 `siligod node`

在另一台 Linux 或 macOS 机器上按第 2 步装好 `siligod` 后，创建 `~/.config/siligod/env`（使用与 Hub **完全相同**的 `SILIGOD_CLUSTER_SECRET`）：

```bash
mkdir -p ~/.config/siligod && chmod 700 ~/.config/siligod
cat > ~/.config/siligod/env <<'EOF'
SILIGOD_HUB_URL=ws://<HUB_TAILSCALE_IP>:7392/ws/node
SILIGOD_NODE_ID=<远端节点名，如 mac-mini>
SILIGOD_CLUSTER_SECRET=<与 Hub 相同的集群密钥>
EOF
chmod 600 ~/.config/siligod/env

siligod service install --node
siligod service status --node
```

升级已有的 `siligod node` 或 `siligod hub` 后，务必重启服务：

```bash
# Hub 机器
siligod service restart --hub

# Node 机器
siligod service restart --node
```

> 升级提示：从 `v0.2.0` 起，Hub 和 Node 之间支持 `bootId` 重启检测（防 tmux pane ID 复用继承旧元数据）以及结构化 `quotas`（`5h`/`7d` + `resetIn`）。建议 **Hub 与所有远端 Node 同步升级到 `v0.2.0` 及以上**。

---

## 5. 可选：安装隔离的 Agent Hook

如果需要更即时的审批/状态事件回调，可为本机安装的 Agent 安装隔离 Hook：

```bash
siligod setup --provider all
```

---

## 6. 连接卡顿优化与提速指南（小火箭 / 旧版 Tailscale）

### 为什么会卡？

如果用户在 iPhone 上使用 **Shadowrocket（小火箭）自带的 Tailscale 功能** 连接 `siligod`，可能会出现：
- 首次连接慢、刷新列表转圈；
- 实时终端流卡顿、掉帧、断线重连频繁；
- 实际延迟高达几百毫秒甚至上秒。

**常见原因**：
1. **小火箭自带的 Tailscale 客户端版本偏低**：使用的协议较旧，无法与最新版的官方 DERP 中继或部分打洞特性良好兼容。
2. **没有打洞直连，被迫走高延迟的官方海外 DERP 中继**（尤其是跨运营商 / 移动网络场景）。

### 提速方案（按推荐优先级）

#### 方案一（最推荐）：改用官方 Tailscale iOS App
- 在 App Store 安装最新版官方 **Tailscale** 客户端并登录同一账号。
- 优点：支持最新 Tailscale 协议、更好的 NAT 打洞直连能力、以及最新的 DERP 协议，开箱即可获得最低延迟。

#### 方案二：必须用小火箭时，走中继服务器上搭建的「兼容旧版协议」DERP
如果用户因代理分流等原因必须继续使用 Shadowrocket（小火箭）内置的 Tailscale：
- 需要在自己可控的**低延迟中继服务器**（如国内/就近 VPS）上搭建一个**兼容旧版 Tailscale 协议的 DERP 服务器**（而不是仅依赖新版官方 DERP）。
- 然后在 Tailscale Admin Console → **Access Controls (ACL)** 的 `derpMap` 中配置该自定义 DERP 节点（示例占位，请替换为实际自建服务器地址与端口）：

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

- 如需避免与小火箭同时抢占 VPN，可只保留一个 Tailscale 入口，确认路由表和 DNS 正常指向 `100.64.0.0/10`。
- 若中继服务器已由运维/老大提前搭好兼容旧版协议的 DERP，只需确认客户端已下发该 `derpMap` 并实际命中对应 Region 即可。

### 如何验证当前是否卡在 DERP（排查命令）

在 Hub 或 Node 机器上执行：

```bash
# 查看各节点连接方式（direct 表示直连，relay "xxx" 表示走了中继）
tailscale status

# 实测到目标机器/手机的真实 RTT 与是否直连
tailscale ping -c 5 <对端Tailscale_IP>

# 查看本机到各 DERP 区域的延迟排行
tailscale netcheck
```

判读标准：
- **`direct`** 且 RTT 几十毫秒内：最优状态，无需调整。
- **`via DERP(<官方海外区域>)`** 且 RTT > 150–300ms：说明被迫走了高延迟中继；按上面的「方案一（换官方 Tailscale App）」或「方案二（启用就近的旧协议兼容自建 DERP）」优化后，重新 `tailscale ping` 确认是否降到低延迟。

---

## 7. 常见故障速查

| 现象 | 排查与处理 |
| :--- | :--- |
| 手机连不上 `siligod hub` | 查 `siligod service status --hub`、`curl http://127.0.0.1:7392/v1/health`、`SILIGOD_LISTEN` 是否为 `0.0.0.0:7392`、防火墙是否放行 `tailscale0:7392` |
| 远端 `node` 离线 / 没有上报 `quotas` | 在远端执行 `siligod version` 确认是否为 `v0.2.0+`，检查 `SILIGOD_HUB_URL` 与 `SILIGOD_CLUSTER_SECRET` 是否与 Hub 一致，执行 `siligod service restart --node` |
| 升级后 `/v1/bootstrap` 仍看得到旧会话 | 确认 Hub 已重启并运行新版；Hub 会按 `boot_id` 和在线状态过滤/清理过期会话 |
| 手机端打开终端流很卡 | 按第 6 节检查 `tailscale status` / `tailscale ping`，优先切官方 Tailscale 或启用兼容旧协议的就近 DERP 中继 |
| 服务日志排查 | Linux：`journalctl --user -u siligod -n 50 --no-pager`；macOS：查看 LaunchAgent 对应日志路径 |

---

## 8. 交付确认清单

向用户汇报完成前，请逐项确认：
- [ ] `siligod version` 显示预期版本（推荐 `v0.2.0` 及以上）
- [ ] `siligod service status --hub`（或 `--node`）处于运行中
- [ ] Hub 本机 `curl -sS http://127.0.0.1:7392/v1/health` 返回正常 JSON
- [ ] 若涉及远端节点，Hub 的 `/v1/bootstrap` 中该节点 `online: true`
- [ ] 若用户反馈卡顿，已给出 `tailscale status` / `tailscale ping` 实测结果与提速建议（官方 Tailscale 或兼容旧协议的自建 DERP）
