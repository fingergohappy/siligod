# SiliGo 前后端通信协议规范（Protocol v1）

> **协议版本**：`1`  
> **最后更新**：2026-12-17  
> **适用仓库**：
> - Go 守护进程后端：`github.com/fingergohappy/siligod`
> - 原生 iOS 客户端：`SiliGo (iOS)`
>
> 本文档为前后端**唯一契约真相源**。所有接口均面向结构化会话状态、时间线事件流、Git Diff 与按需终端流设计，完全独立于任何第三方聊天平台。

---

## 1. 总览与基本约定

- **传输协议**：HTTP/1.1 REST + WebSocket（RFC 6455）。
- **数据编码**：UTF-8 JSON（`Content-Type: application/json; charset=utf-8`）。
- **时间格式**：RFC 3339 UTC 字符串（例：`2026-12-17T05:10:00Z`）。
- **命名规范**：
  - **所有 JSON 对象字段严格使用 `camelCase`**（如 `latestSeq`、`sessionId`、`machineId`、`tailscaleIP`、`rttMs`、`ctxPct`、`quotaText`、`quotaPct`、`barePanes`、`pendingApprovals`、`pendingQuestions`），便于 Swift `Codable` 与 Go struct 无额外映射直接编解码。
  - **URL 查询参数使用 `snake_case`**（如 `after_seq`、`limit`、`before`、`device_id`、`lines`、`ansi`、`download`、`token`）。
  - 空数组在 JSON 中序列化为 `[]`，不得省略或返回 `null`。
  - **非可选字段保障**：`siligod` 对 Swift `Codable` 中的非可选字段（如 `attached`、`dnsName`、`taskTitle`、`paneId`、`modelShort`、`screenTail`、`description`、`header`、`shortLabel`、`defaultEffort`、`ctxTokens`、`status` 以及 `Attachment` 的 `name`/`mimeType`/`url`/`localPath`/`createdAt`）始终显式输出（空字符串为 `""`、布尔为 `true/false`，不省略 key）；仅明确标明可选/可空的字段（如 `resolvedAt`、`answers`、`diffSummary`、`queuedItem`、`attachments`、`badge`、`toolName`、`detail`、`trackedSessionId`、`width`、`height`）允许为 `null` 或省略。

---

## 2. 网络链路、TLS 证书与配对

SiliGo iOS 客户端为纯原生 `URLSession` / `URLSessionWebSocketTask` 客户端，**不内嵌任何 VPN/Tailscale SDK**，也**无需往 iOS 导入自签名证书**。

### 2.1 推荐部署模式（App Store 上架友好）

1. **Tailscale HTTPS（最推荐，零域名、零公网暴露、iOS 免导证书）**
   - 在 Tailscale 管理后台开启 MagicDNS 与 HTTPS Certificates。
   - **方式 A（`tailscale serve` 自动反代与续期）**：
     ```bash
     # siligod 仅监听回环 127.0.0.1:7392
     tailscale serve --bg --https=7392 http://127.0.0.1:7392
     ```
   - **方式 B（`siligod` 原生 TLS 热加载）**：
     ```bash
     tailscale cert --cert-file ~/.config/siligod/tls.crt --key-file ~/.config/siligod/tls.key <host>.<tailnet>.ts.net
     siligod hub --listen 100.64.0.10:7392 --tls-cert ~/.config/siligod/tls.crt --tls-key ~/.config/siligod/tls.key
     ```
     `siligod` 会监听证书文件修改时间并零停机热重载 TLS 证书。
   - 客户端地址：`https://<host>.<tailnet>.ts.net:7392`（WS 自动对应 `wss://.../v1/ws`）。
   - **iPhone Sing-box 分流提示**：在 Sing-box 的 DNS 规则中将 `.ts.net` 指向 Tailscale MagicDNS（`100.100.100.100`），或在 Sing-box `hosts` 中添加静态映射 `<host>.<tailnet>.ts.net -> <tailscaleIP>`。

2. **自有域名 / 反向代理**
   - 通过 Caddy / Nginx / Cloudflare Tunnel 终结正规 HTTPS/WSS 证书，反代至 `http://127.0.0.1:7392`。

3. **同局域网 Wi-Fi（本地开发 / 家庭内网）**
   - iOS 侧仅在 `Info.plist` 配置 `NSAllowsLocalNetworking = true`（不开启全局 `NSAllowsArbitraryLoads`），允许连接 `http://192.168.x.x:7392` / `.local`。

### 2.2 二维码配对 URI 格式

`siligod` 启动或执行配对命令时可生成如下 URI（编码为二维码供 iOS 扫码一键添加 Hub）：

```text
siligo://pair?url=https%3A%2F%2Fhub.example.ts.net%3A7392&token=<bearer-token>&name=fedora
```

| 参数 | 必填 | 说明 |
| :--- | :--- | :--- |
| `url` | 是 | URL 编码后的 Hub 根地址（不含尾部 `/`） |
| `token` | 是 | 客户端 Bearer Token |
| `name` | 否 | Hub 展示名称（缺省取 URL Host） |

---

## 3. 鉴权与统一错误体

### 3.1 鉴权规则

| 接口范围 | 鉴权方式 | 说明 |
| :--- | :--- | :--- |
| `GET /v1/health` | 无需鉴权 | 用于连通性探测与 RTT 测速，不返回敏感会话数据 |
| 其余所有 `/v1/*` REST | `Authorization: Bearer <token>` | 常量时间比对（`POST /v1/agent/send` 与 `POST /v1/sessions/{id}/attachments` 同此规则） |
| `GET /v1/media/{id}` | `Authorization: Bearer <token>`（推荐）或 `?token=` | 媒体图片/文件下载与内联预览，支持 `Range` 与 `?download=1` |
| `GET /v1/ws` | `Authorization: Bearer <token>`（推荐）+ `X-SiliGo-Device-ID: <deviceId>` | iOS 必须通过 `URLRequest` Header 传递 Token 与持久化 `deviceId`（与 `/v1/devices/apns` 一致，供多设备精准 APNs 分流）；服务端仅在 Header 缺失时允许 `?token=` / `?device_id=` 兜底 |
| `POST /internal/hook` | 仅限 Loopback (`127.0.0.1`/`::1`) + HMAC | Header：`X-SiliGo-Timestamp: <unix-sec>`、`X-SiliGo-Signature: sha256=<hex>`，签名原文为 `<ts>:<rawBody>`，允许 ±5 分钟时钟偏差 |
| `POST /internal/send` | 仅限 Loopback (`127.0.0.1`/`::1`) + HMAC 或 Bearer | 本机 Agent CLI（`siligod send`）主动推送图片/文件/文本；HMAC 签名原文为 `<ts>:<paneId>:<sessionId>` |
| `GET /ws/node` | 集群 HMAC 握手 | Header：`X-SiliGo-Node-ID`、`X-SiliGo-Timestamp`、`X-SiliGo-Signature: sha256=<hex>`，签名原文为 `<nodeId>:<ts>`，允许 ±5 分钟时钟偏差 |

### 3.2 统一错误响应

所有 4xx / 5xx 响应均返回：

```json
{
  "error": {
    "code": "session_not_found",
    "message": "session sess-xyz does not exist",
    "details": {}
  }
}
```

标准 `error.code` 枚举：
- `unauthorized`（401）
- `bad_request`（400）
- `session_not_found`（404）
- `machine_offline`（503）
- `queue_item_not_found`（404）
- `approval_not_found`（404）
- `question_not_found`（404）
- `conflict`（409）
- `media_not_found`（404）
- `payload_too_large`（413）
- `provider_error`（502）
- `internal_error`（500）

---

## 4. 核心 JSON 数据模型

### 4.1 枚举类型
- **`ProviderID`**：`"agy" | "claude" | "codex" | "pi"`
- **`SessionStatus`**：`"running" | "waiting" | "idle"`
- **`DeliveryMode`**：`"auto" | "queue" | "cut_in" | "interrupt"`

### 4.2 `MachineNode`
```json
{
  "id": "fedora",
  "name": "fedora",
  "role": "Hub · Linux",
  "os": "linux",
  "tailscaleIP": "100.64.0.10",
  "dnsName": "hub.example.ts.net",
  "rttMs": 12,
  "online": true,
  "isHub": true,
  "sessionCount": 2
}
```

### 4.3 `BarePane`（未运行 Agent 的普通终端窗口，供「主机」Tab 一键启动 Agent）
```json
{
  "id": "fedora:%21",
  "machineId": "fedora",
  "paneId": "%21",
  "paneCoord": "ops:0.2 (%21)",
  "proc": "zsh",
  "cwd": "~/deploy/sing-box"
}
```

### 4.4 `QueuedPrompt`
```json
{
  "id": "q1",
  "text": "跑通后顺便压测 500 条事件断线补拉内存",
  "createdAt": "2026-12-17T05:09:46Z"
}
```

### 4.5 `AgentSession`
```json
{
  "id": "sess-agy",
  "title": "silico · tmux -CC 重连",
  "shortTitle": "silico",
  "taskTitle": "tmux -CC 重连",
  "provider": "agy",
  "machineId": "fedora",
  "branch": "main",
  "paneId": "%12",
  "paneCoord": "work:1.0 (%12)",
  "cwd": "~/code/mycode/siligod",
  "modelId": "gemini-4-neon",
  "modelLabel": "Gemini 4 Neon",
  "modelShort": "Neon",
  "effort": "xhigh",
  "ctxPct": 32,
  "quotaText": "5h 86%",
  "quotaPct": 86,
  "status": "running",
  "attached": true,
  "pinned": true,
  "muted": false,
  "preview": "go test -race ./internal/hub/...",
  "unreadCount": 0,
  "updatedAt": "2026-12-17T05:10:00Z",
  "queuePaused": false,
  "queue": [
    {
      "id": "q1",
      "text": "跑通后顺便压测 500 条事件断线补拉内存",
      "createdAt": "2026-12-17T05:09:46Z"
    }
  ],
  "supportsSendNow": true
}
```
- `attached`：服务端持久化的「已连接 / 断开连接」接管开关（多设备共享）。
  - 本机 / Remote Node 自动发现的已有 tmux Agent 默认 `attached: false`（留在「连接」候选池，不主动推送、不挂实时监听）。
  - 由 iOS 主动 `POST /v1/sessions` 创建的新会话（以及 `--demo` 演示会话）默认 `attached: true`。
- `supportsSendNow`：服务端声明当前会话所属 Provider 是否支持**无文本的终端原生「立即发送」触发**（例如 `agy` 默认队列模式下为 `true`，表示运行中即使 `session.queue` 为空也可触发终端原生立即执行；`claude` / `codex` / `pi` 或已配置 `send-immediately` 的 `agy` 为 `false`）。当 `session.queue` 非空或请求携带 `text` 时，**所有 Provider** 均支持通过 `POST /v1/sessions/{id}/send-now` 立即插队发送。客户端不应硬编码 `provider == "agy"` 或 `Alt+M`。

### 4.6 `PendingApproval`
```json
{
  "permId": "perm-01",
  "sessionId": "sess-claude",
  "command": "git push --force-with-lease origin feat/apns",
  "summary": "请求授权执行 git push --force-with-lease",
  "screenTail": "Claude Code wants to run:\n  git push --force-with-lease origin feat/apns",
  "status": "pending",
  "createdAt": "2026-12-17T05:09:00Z",
  "resolvedAt": null
}
```
- `status`：`"pending" | "approved" | "denied" | "resolved_terminal"`

### 4.7 `PendingQuestion`
```json
{
  "askId": "ask-01",
  "sessionId": "sess-pi",
  "title": "需要确认实现方案",
  "questions": [
    {
      "id": "q1",
      "header": "轮换策略",
      "question": "Refresh Token 轮换策略",
      "multiSelect": false,
      "options": [
        { "id": "strict", "label": "严格单次轮换", "description": "每次刷新立即作废旧令牌" },
        { "id": "grace", "label": "30 秒宽限窗口", "description": "兼容弱网并发重发" }
      ]
    }
  ],
  "status": "pending",
  "answers": null,
  "createdAt": "2026-12-17T05:08:00Z",
  "resolvedAt": null
}
```
- `status`：`"pending" | "submitted" | "resolved_terminal" | "cancelled"`
- `answers`：`Record<string, { selectedIds: string[], customText?: string }>`

### 4.8 `TimelineItem`（按 `type` 区分的 6 种联合类型）

公共字段：`id`（string）、`type`（string）、`ts`（RFC 3339 UTC）。

1. **`user`**
```json
{
  "id": "tl-1",
  "type": "user",
  "ts": "2026-12-17T05:08:00Z",
  "text": "查一下 tmux -CC 断流重连漏事件的问题",
  "origin": "terminal"
}
```
- `origin`：`"iphone" | "terminal" | "queue" | "system"`
- `attachments`：可选 `Attachment[]`（当用户从 iOS 上传图片/文件时携带）

2. **`steps`**
```json
{
  "id": "tl-2",
  "type": "steps",
  "ts": "2026-12-17T05:08:12Z",
  "summary": "已完成 3 个步骤 · 6.8s",
  "durationMs": 6800,
  "items": [
    { "kind": "thinking", "label": "对比内存缓冲与 SQLite 回溯窗口", "status": "ok" },
    { "kind": "tool", "label": "read(internal/mux/tmux.go)", "status": "ok", "badge": "ok" },
    { "kind": "tool", "label": "edit(internal/hub/replay.go)", "status": "ok", "badge": "+14 -2" }
  ]
}
```
- `items[].id`：可选字符串（条目唯一 ID）。
- `items[].kind`：`"thinking" | "tool" | "tool_result"`
- `items[].status`：必填，`"running" | "ok" | "error"`
- `items[].badge`、`items[].detail`：可选字符串。

3. **`assistant`**
```json
{
  "id": "tl-3",
  "type": "assistant",
  "ts": "2026-12-17T05:08:25Z",
  "markdown": "问题已定位并在 `internal/hub/replay.go` 补齐冷数据回溯查询。",
  "isFinal": true,
  "diffSummary": {
    "summary": "internal/mux/tmux.go 等 2 个文件",
    "fileCount": 2,
    "additions": 48,
    "deletions": 11
  },
  "attachments": [
    {
      "id": "att-1797525000-1",
      "kind": "image",
      "name": "after.png",
      "mimeType": "image/png",
      "size": 184320,
      "url": "/v1/media/att-1797525000-1",
      "localPath": "/tmp/media/outbox/att-1797525000-1/after.png",
      "width": 1280,
      "height": 720,
      "createdAt": "2026-12-17T08:50:00Z"
    }
  ]
}
```
- `attachments`：可选 `Attachment[]`（当 Agent 通过 `siligod send` 主动发送图片/文件时携带）

4. **`approval`**
```json
{
  "id": "tl-4",
  "type": "approval",
  "ts": "2026-12-17T05:09:00Z",
  "approval": { "...": "PendingApproval 对象" }
}
```

5. **`question`**
```json
{
  "id": "tl-5",
  "type": "question",
  "ts": "2026-12-17T05:08:00Z",
  "question": { "...": "PendingQuestion 对象" }
}
```

6. **`live`**
```json
{
  "id": "tl-6",
  "type": "live",
  "ts": "2026-12-17T05:10:00Z",
  "stepText": "正在执行 go test -race ./internal/hub/...",
  "toolName": "bash",
  "startedAt": "2026-12-17T05:09:46Z"
}
```

### 4.9 `DiffFile`
```json
{
  "path": "internal/hub/replay.go",
  "status": "modified",
  "additions": 14,
  "deletions": 2,
  "hunks": [
    {
      "header": "@@ -18,6 +18,12 @@ func (h *Hub) ReplaySince(afterSeq int64)",
      "lines": [
        { "kind": "ctx", "oldLine": 18, "newLine": 18, "text": "  if afterSeq < 0 {" },
        { "kind": "del", "oldLine": 19, "newLine": null, "text": "-   return nil" },
        { "kind": "add", "oldLine": null, "newLine": 19, "text": "+   return h.store.QuerySince(afterSeq)" }
      ]
    }
  ]
}
```
- `status`：`"added" | "modified" | "deleted" | "renamed"`
- `lines[].kind`：`"ctx" | "add" | "del"`

### 4.10 `ModelCatalogResponse` & `SlashCommand`
```json
{
  "sessionId": "sess-agy",
  "provider": "agy",
  "currentModelId": "gemini-4-neon",
  "currentModelLabel": "Gemini 4 Neon",
  "currentEffort": "xhigh",
  "ctxPct": 32,
  "ctxTokens": "320k / 1M",
  "quotaText": "5h 86%",
  "quotaPct": 86,
  "supportsModelSwitch": true,
  "supportsEffortSwitch": true,
  "models": [
    {
      "id": "gemini-4-neon",
      "label": "Gemini 4 Neon",
      "shortLabel": "Neon",
      "description": "旗舰推理模型 · 1M",
      "efforts": ["low", "medium", "high", "xhigh"],
      "defaultEffort": "high"
    }
  ]
}
```
```json
{
  "cmd": "/compact",
  "description": "压缩上下文窗口",
  "group": "builtin"
}
```
- `SlashCommand.group`：`"builtin" | "skill" | "prompt" | "user"`

### 4.11 `Attachment`（图片 / 文件附件）
```json
{
  "id": "att-1797525000-1",
  "kind": "image",
  "name": "before.png",
  "mimeType": "image/png",
  "size": 184320,
  "url": "/v1/media/att-1797525000-1",
  "localPath": "/home/user/.local/share/siligod/media/inbox/sess-agy/att-1797525000-1_before.png",
  "width": 1280,
  "height": 720,
  "createdAt": "2026-12-17T08:50:00Z"
}
```
- `kind`：`"image" | "file"`（`mimeType` 以 `image/` 开头时为 `"image"`，PNG/JPEG/GIF 自动填充可选 `width`、`height`）。
- `url`：相对路径 `/v1/media/{id}`，iOS 拼接 `hubURL + url` 并携带 Bearer Token（或 `?token=`）拉取；支持 `?download=1` 强制附件下载。

---

## 5. REST 控制面接口清单

### 5.1 健康检查与快照同步

| Method & Path | 请求参数 / Body | 响应 Body |
| :--- | :--- | :--- |
| `GET /v1/health` | 无（免鉴权） | `{ "ok": true, "version": "0.1.0-dev", "protocolVersion": 1, "latestSeq": 42 }` |
| `GET /v1/bootstrap` | 无 | `{ "protocolVersion": 1, "latestSeq": 42, "minRetainedSeq": 1, "machines": MachineNode[], "sessions": AgentSession[], "barePanes": BarePane[], "pendingApprovals": PendingApproval[], "pendingQuestions": PendingQuestion[] }` |
| `GET /v1/events?after_seq=<n>&limit=<m>` | `after_seq`（默认 `0`）、`limit`（默认 `200`，最大 `1000`） | `{ "events": EventEnvelope[], "latestSeq": 42, "minRetainedSeq": 1, "hasMore": false, "resyncRequired": false }` |

> **`resyncRequired` 判定规则**：当事件表发生过清理且 `minRetainedSeq > 1`，如果客户端传入 `after_seq > 0` 且 `after_seq < minRetainedSeq - 1`，服务端返回 `resyncRequired: true` 且 `events: []`，客户端应立即调用 `GET /v1/bootstrap` 全量同步。

### 5.2 会话管理与时间线

| Method & Path | 请求 Body | 响应 Body |
| :--- | :--- | :--- |
| `GET /v1/sessions/{id}/timeline?before=<itemId>&limit=<m>` | `before`（可选锚点 ID）、`limit`（默认 `50`） | `{ "sessionId": "...", "items": TimelineItem[], "hasMore": false }` |
| `POST /v1/sessions` | `{ "machineId": "fedora", "provider": "claude", "cwd": "~/code/app", "paneId": "%21", "initialPrompt": "...", "title": "..." }`（传入已有空 Shell 的 `paneId` 时 `cwd` 可省略，服务端自动从 `barePanes` 继承路径与坐标；创建并绑定成功后默认 `attached: true`，保留用户传入的 `title`） | `201 Created` `{ "session": AgentSession }` |
| `PATCH /v1/sessions/{id}` | `{ "attached": true, "title": "silico · Go 单测补齐", "shortTitle": "silico", "taskTitle": "Go 单测补齐", "pinned": true, "muted": false, "unreadCount": 0 }`（全部字段可选，支持单次组合提交） | `{ "session": AgentSession }` |
| `DELETE /v1/sessions/{id}` | 无 | `{ "ok": true, "sessionId": "..." }` |

> **`attached` / `muted` / 杀进程语义区分**：
> - **连接并命名（一次请求）**：`PATCH { "attached": true, "title": "...", "shortTitle": "...", "taskTitle": "...", "pinned": ... }`，持久化并广播 `session.upsert`。
> - **断开连接（不杀进程）**：`PATCH { "attached": false, "unreadCount": 0 }`，仅从工作台移出、清零未读数、立刻停止 Transcript Watcher / Hook 追踪与 APNs 推送，**不 kill 远端 tmux pane**；随时可再 `PATCH { "attached": true }` 重新接管。
> - **静音**：`PATCH { "muted": true }`，保持已连接并继续接收时间线更新，仅抑制 APNs 推送。
> - **杀掉 tmux 进程**：由客户端明确调用 §5.6 的 `DELETE /v1/machines/{machineId}/tmux/panes/{paneId}`（或 `DELETE /v1/sessions/{id}`）。

### 5.3 指令下发与队列控制

| Method & Path | 请求 Body | 响应 Body |
| :--- | :--- | :--- |
| `POST /v1/sessions/{id}/prompt` | `{ "text": "...", "delivery": "auto \| queue \| cut_in \| interrupt", "origin": "iphone" }` | `{ "session": AgentSession, "queuedItem": QueuedPrompt \| null, "deliveryApplied": "sent \| queued \| cut_in \| interrupted" }` |
| `POST /v1/sessions/{id}/send-now` | Body 可选（可为空或 `{}`）：`{ "text"?: "...", "queueItemId"?: "q1", "origin"?: "iphone" }` | `{ "ok": true, "mode": "cut_in_text \| cut_in_queue \| native_trigger", "session": AgentSession, "item": TimelineItem \| null, "consumedQueueItemId"?: "q1" }` |
| `POST /v1/sessions/{id}/queue` | `{ "action": "pause \| resume \| clear" }` | `{ "session": AgentSession }` |
| `POST /v1/sessions/{id}/queue/{qid}` | `{ "action": "promote \| cut_in \| interrupt" }` | `{ "session": AgentSession }` |
| `DELETE /v1/sessions/{id}/queue/{qid}` | 无 | `{ "session": AgentSession }` |

#### `POST /v1/sessions/{id}/send-now` 跨 Provider 统一语义说明
客户端统一调用此语义接口触发「立即发送」，不再硬编码 `Alt+M` 或判断 `provider == "agy"`。后端按以下优先级自动适配：
1. **传了 `text`（`mode: "cut_in_text"`）**：所有 Provider 均支持；按当前 Provider 的 `FormatInput(text, immediate=true)` 立即插队注入，并记录回声去重与时间线。
2. **未传 `text`，但传了 `queueItemId` 或服务端 `session.queue` 非空（`mode: "cut_in_queue"`）**：所有 Provider 均支持；弹出指定项或队首 `queue[0]` 并立即插队注入，响应返回 `consumedQueueItemId`。
3. **未传 `text` 且 `session.queue` 为空（`mode: "native_trigger"`）**：仅当 `supportsSendNow == true` 时触发目标 Provider 的终端原生立即执行动作（本机与 Remote Node 均支持）；若不支持返回 `409 conflict`。

| Provider | 带文本 `cut_in`（`/prompt`、`/attachments`、`/send-now`） | 无文本 + 队列空 `native_trigger` | `supportsSendNow` |
| :--- | :--- | :--- | :--- |
| `agy`（默认 `queue` 模式） | 粘贴文本 + 发送 `M-m`（Alt+M） | 发送 `M-m`（Alt+M） | `true` |
| `agy`（`queuedMessages="send-immediately"`） | 粘贴文本 + `Enter` | 无需触发（`409 conflict`） | `false` |
| `claude` / `codex` / `pi` | 粘贴文本 + `Enter`（TUI 原生即时插入/转向） | 仅支持消费 `session.queue`，队列空返回 `409 conflict` | `false` |

> **客户端显隐建议**：运行中进度条的「立即发送」按钮当 `session.supportsSendNow || !session.queue.isEmpty` 时展示，文案统一使用「立即发送」（或服务端 `commands.sendNowLabel`）。

### 5.4 审批、问答、模型、命令、按键与 Diff

| Method & Path | 请求 Body | 响应 Body |
| :--- | :--- | :--- |
| `POST /v1/sessions/{id}/approve` | `{ "permId": "perm-01", "decision": "allow \| deny" }`（App 与锁屏 APNs 共用；多端重复提交返回 `409 conflict` 不重复注入按键） | `{ "approval": PendingApproval, "session": AgentSession }` |
| `POST /v1/sessions/{id}/answer` | `{ "askId": "ask-01", "answers": { "q1": { "selectedIds": ["strict"], "customText": "" } }, "cancel": false }`（多端重复提交返回 `409 conflict`） | `{ "question": PendingQuestion, "session": AgentSession }` |
| `GET /v1/sessions/{id}/models` | 无 | `ModelCatalogResponse` |
| `POST /v1/sessions/{id}/model` | `{ "modelId": "gemini-4-neon", "effort": "xhigh" }` | `{ "session": AgentSession, "catalog": ModelCatalogResponse }` |
| `GET /v1/sessions/{id}/commands` | 无 | `{ "sessionId": "...", "provider": "agy", "commands": SlashCommand[], "keys": ["Esc", "Tab", ...], "supportsSendNow": true, "sendNowLabel": "立即发送" }` |
| `POST /v1/sessions/{id}/keys` | `{ "keys": ["Esc"], "text": "" }` | `{ "ok": true }` |
| `GET /v1/sessions/{id}/diff` | 无 | `{ "sessionId": "...", "branch": "main", "files": DiffFile[], "additions": 48, "deletions": 11 }` |

### 5.5 设备推送注册与内部/集群入口

| Method & Path | 请求 Body / 说明 | 响应 Body |
| :--- | :--- | :--- |
| `POST /v1/devices/apns` | `{ "deviceId": "...", "apnsToken": "...", "environment": "sandbox \| production", "liveActivityToken": "...", "sessionId": "...", "barkUrl": "..." }` | `{ "ok": true, "deviceId": "...", "updatedAt": "..." }` |
| `POST /internal/hook` | 本机 Agent Hook 回调（仅 loopback，HMAC 验签） | `{ "ok": true }` |
| `GET /ws/node` | Hub ⇄ Remote Node 集群长连接（HMAC 握手鉴权） | WebSocket Upgrade |

### 5.6 原始 tmux 管理接口（支持 Hub 本机与任意在线 Remote Node）

> **URL 编码提示（重要）**：tmux `paneId` 形如 `%12`，作为 URL Path 参数传递时**必须**将 `%` 百分比编码为 `%25`（例如 `/v1/machines/fedora/tmux/panes/%2512/run`），否则 `%12` 会被 HTTP 路由解码为控制字符导致匹配失败。

| Method & Path | 请求 Body / Query | 响应 Body |
| :--- | :--- | :--- |
| `GET /v1/machines/{machineId}/tmux/panes` | 无 | `{ "machineId": "...", "panes": TmuxPaneView[] }` |
| `POST /v1/machines/{machineId}/tmux/sessions` | `{ "name": "dev", "windowName": "api", "cwd": "~/code/app", "command": "zsh", "waitMs": 800 }` | `201 Created` `{ "pane": TmuxPaneView, "screenTail": "..." }` |
| `POST /v1/machines/{machineId}/tmux/windows` | `{ "session": "dev", "windowName": "tests", "cwd": "~/code/app", "command": "go test ./...", "waitMs": 800 }` | `201 Created` `{ "pane": TmuxPaneView, "screenTail": "..." }` |
| `POST /v1/machines/{machineId}/tmux/panes/{paneId}/run` | `{ "command": "git status", "waitMs": 800, "captureLines": 45 }` | `{ "pane": TmuxPaneView, "screenTail": "..." }` |
| `POST /v1/machines/{machineId}/tmux/panes/{paneId}/keys` | `{ "keys": ["Ctrl+C"], "text": "" }` | `{ "ok": true }` |
| `GET /v1/machines/{machineId}/tmux/panes/{paneId}/screen?lines=45&ansi=0` | `lines`（默认 `45`）、`ansi`（`0 \| 1`） | `{ "machineId": "...", "paneId": "%12", "text": "...", "ansi": false }` |
| `DELETE /v1/machines/{machineId}/tmux/panes/{paneId}` | 无 | `{ "ok": true, "target": "%12" }` |
| `DELETE /v1/machines/{machineId}/tmux/sessions/{name}` | 无 | `{ "ok": true, "target": "dev" }` |

`TmuxPaneView` 结构：
```json
{
  "id": "fedora:%12",
  "machineId": "fedora",
  "paneId": "%12",
  "session": "work",
  "window": 1,
  "windowName": "dev",
  "index": 0,
  "fg": "zsh",
  "pid": 4321,
  "tty": "/dev/pts/3",
  "cwd": "~/code/mycode/siligod",
  "paneCoord": "work:1.0 (%12)",
  "trackedSessionId": "sess-agy"
}
```

### 5.7 双向媒体附件与 Agent 主动推送接口（图片 / 文件）

> **大小与数量限制**：单次最多 **10 个文件**、单文件最大 **20 MiB**、整包请求最大 **64 MiB**（超限返回 `413 payload_too_large`）。

| Method & Path | 方向 & 请求格式 | 响应 Body |
| :--- | :--- | :--- |
| `POST /v1/sessions/{id}/attachments` | **iOS → Agent**（`multipart/form-data`）：`file`（可重复，1..10 个）、`text`（可选说明文字）、`delivery`（`auto \| queue \| cut_in \| interrupt`）、`origin`（默认 `iphone`）、`inject`（默认 `true`） | `201 Created` `{ "session": AgentSession, "item": TimelineItem \| null, "attachments": Attachment[], "queuedItem": QueuedPrompt \| null, "deliveryApplied": "sent \| queued \| cut_in \| interrupted \| uploaded_only" }` |
| `GET /v1/media/{id}` | **iOS 下载 / 预览**：Header `Authorization: Bearer <token>` 或 `?token=<token>`，可选 `?download=1` | 原始二进制流（带 `Content-Type`、`Content-Disposition`、`Cache-Control`、`Range` 支持） |
| `POST /v1/agent/send` | **Agent → iOS**（Bearer 鉴权，本机或 Remote Node 均可）：`multipart/form-data`（`file` 0..10 个、`paneId`/`machineId`/`sessionId`、`text`、`notify` 默认 `true`、`autoAttach` 默认 `true`、可选 `name`/`title`/`taskTitle`）或 `application/json` | `201 Created` `{ "ok": true, "sessionId": "...", "session": AgentSession, "item": TimelineItem, "attachments": Attachment[] }` |
| `POST /internal/send` | **Agent → iOS**（仅 Loopback，支持 HMAC 或 Bearer）：字段同 `/v1/agent/send` | `201 Created` `{ "ok": true, "sessionId": "...", "session": AgentSession, "item": TimelineItem, "attachments": Attachment[] }` |
| `POST /v1/agent/session` | **Agent 主动连接 / 改名 / 断开**（Bearer 鉴权）：`{ "action": "attach \| join \| rename \| detach \| leave", "paneId": "%12", "machineId": "...", "name": "...", "taskTitle": "...", "title": "...", "pinned": true }` | `200 OK` `{ "ok": true, "session": AgentSession }` |
| `POST /internal/session` | **Agent 主动连接 / 改名 / 断开**（仅 Loopback，支持 HMAC 或 Bearer）：字段同 `/v1/agent/session` | `200 OK` `{ "ok": true, "session": AgentSession }` |

- **iOS → Agent 注入约定**：Hub 保存文件到目标机器的 `media/inbox/<sessionId>/`（若为 Remote Node 会通过集群 RPC `saveInboxFile` 同步落盘到远端机器），向 tmux 注入 `图片在: <localPath>` / `文件在: <localPath>` + 可选文字说明，自动登记回声去重，并在时间线追加带 `attachments` 的 `user` 条目。
- **Agent 主动连接与推送约定（自动拉起 iOS 窗口）**：
  - 当未连接（`attached: false`）的 Agent 执行 `siligod send` 时，服务端默认 `autoAttach: true` 自动将其设为 `attached: true`、启动实时监听、回填历史并广播 `session.upsert` + `timeline.append`，iOS 左侧「已连接」栏会**自动出现该会话窗口**（离线时同步触发 APNs）。
  - Agent 也可以直接通过 CLI 主动加入、改名或断开（不杀 tmux）：
    ```bash
    # 主动连接到 iOS「已连接」工作台（自动读取 $TMUX_PANE；join 为 attach 别名）
    siligod attach --name "易宝排查" --task "跟进 #902" --pin
    siligod join --name "易宝排查"

    # 发送图片 / 文件 / 文字（未连接时默认自动连接并弹出窗口，--no-attach 可禁用）
    siligod send /abs/path/before.png /abs/path/after.png --text "前后对比截图" --name "报表助手"
    siligod send /abs/path/report.pdf --text "压测报告" --silent

    # 原地改名 / 主动断开（不杀 tmux；leave 为 detach 别名）
    siligod rename "易宝回归"
    siligod detach
    ```

---

## 6. WebSocket 实时事件流（`GET /v1/ws?after_seq=<n>&device_id=<id>`）

### 6.1 下行事件信封（Server → Client）

```json
{
  "seq": 4821,
  "ts": "2026-12-17T05:10:00Z",
  "type": "session.upsert",
  "sessionId": "sess-agy",
  "payload": {}
}
```

#### 持久化事件（`seq >= 1`，写入 SQLite 并支持断线回放）
| `type` | `payload` 结构 |
| :--- | :--- |
| `session.upsert` | `{ "session": AgentSession }` |
| `session.remove` | `{ "sessionId": "..." }` |
| `machine.upsert` | `{ "machine": MachineNode }` |
| `timeline.append` | `{ "item": TimelineItem }` |
| `turn.delta` | `{ "itemId": "...", "delta": "...", "done": false }` |
| `tool.step` | `{ "itemId": "...", "stepText": "...", "toolName": "...", "status": "running \| ok \| error" }` |
| `approval.requested` | `{ "approval": PendingApproval }` |
| `approval.resolved` | `{ "approval": PendingApproval }` |
| `question.requested` | `{ "question": PendingQuestion }` |
| `question.resolved` | `{ "question": PendingQuestion }` |

#### 临时帧（`seq: 0`，不落盘、不占用回放窗口）
| `type` | `payload` 结构 |
| :--- | :--- |
| `terminal.frame` | `{ "data": "...ANSI/UTF-8...", "dataBase64": "<base64 原始 PTY 字节>", "seqNo": 1, "cols": 120, "rows": 40, "snapshot": true }`（仅对已订阅该会话的连接推送；真终端模拟器如 SwiftTerm 应优先解码 `dataBase64` 以避免多字节 UTF-8 跨帧截断） |
| `resync.required` | `{ "afterSeq": 10, "minRetainedSeq": 500, "latestSeq": 1200 }`（客户端收到后应重新请求 `GET /v1/bootstrap`） |
| `pong` | `{ "latestSeq": 4821 }` |

> **VT100 真终端流契约**：
> - 每次订阅（包含首订阅、多端并发订阅、断线重连）都会立即收到一帧 `snapshot: true` 的完整可见屏快照（`dataBase64` 解码后包含 `\x1b[0m\x1b[2J\x1b[H` + 完整 ANSI 彩色行 CRLF + `\x1b[row;colH` 精确光标定位），随后实时推送 `tmux -C` 增量 PTY 原始字节流（`snapshot: false`），每帧均携带目标 tmux pane 真实 `cols` / `rows`。
> - 真实 tmux 模式下服务端不再做假回显，由 `tmux -C` 直接回传真实 PTY 输出；离线 `--demo` 模式下自动回显输入字节。

### 6.2 上行控制消息（Client → Server）

```json
{ "type": "session.focus", "sessionId": "sess-agy" }
{ "type": "terminal.subscribe", "sessionId": "sess-agy", "cols": 80, "rows": 24 }
{ "type": "terminal.unsubscribe", "sessionId": "sess-agy" }
{ "type": "terminal.input", "sessionId": "sess-agy", "dataBase64": "bHMgLWxhDQ==" }
{ "type": "terminal.input", "sessionId": "sess-agy", "keys": ["Esc"] }
{ "type": "terminal.resize", "sessionId": "sess-agy", "cols": 60, "rows": 32 }
{ "type": "ping" }
```
- **`terminal.input`**：
  - 真终端键盘输入（如 `SwiftTerm` 的 `send(source:data:)`）请直接传 **`dataBase64`**（原始字节 Base64），后端通过 `tmux send-keys -H` 原样注入 PTY，**不额外追加回车**；
  - 快捷按键栏仍可传 `keys`（如 `["Esc"]`、`["Ctrl+C"]`、`["S-Tab"]`）。
- **`terminal.resize`**（可选）：显式调整远端 tmux pane 尺寸并立刻回推一帧 `snapshot: true` 同步新画面。**默认请勿在打开终端页时自动发送**，以免把桌面端宽屏 tmux 窗口挤碎，仅在用户主动切换「适配手机宽度」时触发。

### 6.3 多客户端并发、断线重连与 APNs 精准分流

1. **客户端标识（`deviceId`）**：每台 iOS 设备（iPhone / iPad）在 Keychain 中持久化唯一 `deviceId`，同时用于 `POST /v1/devices/apns` 和 `GET /v1/ws`（Header `X-SiliGo-Device-ID` 或 query `device_id`）。
2. **冷启动与重连**：冷启调 `GET /v1/bootstrap` 拿 `latestSeq` → 建连 `GET /v1/ws?after_seq=<latestSeq>`；切后台恢复时带上次 `lastSeq` 重连（超窗口收到 `resync.required` 时重新 `bootstrap`）。
3. **多设备 APNs 精准分流**：
   - Hub 维护每台 `deviceId` 的活跃 WS 连接与当前 `session.focus`。
   - 高价值事件（待审批 / 待选择 / 任务完成 / 报错）触发时：若会话 `attached: false` 或 `muted: true` 则跳过全部 APNs；否则当前有活跃 WS 的 `deviceId` 跳过 APNs（已通过 WS 实时接收或弹应用内横幅），**仅向离线/锁屏的 `deviceId` 推 APNs**。任一设备切换 `attached` 时，Hub 通过 `session.upsert` 广播同步给所有在线设备。
4. **终端流引用计数**：多台设备同时订阅同一会话终端时，Hub 仅维护一条 `tmux -C` 流并扇出；任一设备取消订阅或断开不中断其他设备，**引用计数归 0 时立即关闭 `tmux -C`**。
5. **多端并发幂等**：多台设备先后点击同一待审批/多选题，仅首次操作生效并向终端注入按键，后续重复提交返回 `409 Conflict`。

---

## 7. APNs 锁屏审批与 ActivityKit 灵动岛契约

### 7.1 通知分类（`UNNotificationCategory`）
- `SILIGO_APPROVAL`：附带快捷操作 `APPROVE_ALLOW`（允许执行）、`APPROVE_DENY`（拒绝），点击后在后台调用 `POST /v1/sessions/{id}/approve`。
- `SILIGO_QUESTION`：待回答多选题提醒。
- `SILIGO_TURN_DONE`：任务完成提醒。
- `SILIGO_ERROR`：运行异常提醒。

### 7.2 APNs 自定义 `userInfo`

> **锁屏标题优先规则**：`aps.alert.title` 优先使用会话的自定义名称（`taskTitle` > `title` > `shortTitle` > `provider`），拼装主机名展示，例如 `Go 单测补齐 · fedora`、`Go 单测补齐 · fedora · 需要授权`。

```json
{
  "aps": {
    "alert": { "title": "Claude Code · mbp", "body": "请求授权执行 git push --force-with-lease" },
    "category": "SILIGO_APPROVAL",
    "sound": "default",
    "interruption-level": "time-sensitive"
  },
  "siligo": {
    "event": "approval.requested",
    "sessionId": "sess-claude",
    "permId": "perm-01",
    "machineId": "mbp",
    "provider": "claude",
    "seq": 4822
  }
}
```

### 7.3 ActivityKit 灵动岛 `content-state`
```json
{
  "status": "running",
  "stepText": "正在执行 go test -race ./internal/hub/...",
  "ctxPct": 32,
  "elapsedSec": 14,
  "pendingAction": null
}
```

> **推送架构说明**：后端 `internal/push` 抽象统一 `Notifier` 接口，支持「自用直连 APNs（`.p8` JWT）」、「公开发布无状态 Push Relay 转发」与「Bark HTTP 可选兜底」三种实现。

---

## 8. 协议变更记录（v1）

- **双向媒体附件与 Agent CLI（`siligod send`）**：
  - `TimelineItem`（`user` / `assistant`）新增可选 `attachments?: Attachment[]`；新增 `4.11 Attachment` 模型与 `media_not_found`（404）/ `payload_too_large`（413）错误码。
  - 新增 **iOS → Agent** `POST /v1/sessions/{id}/attachments`（multipart 上传、自动落盘本机或 Remote Node `inbox` 并注入路径）、**下载/预览** `GET /v1/media/{id}`（支持 `Range` 与 `?token=`/`?download=1`）、**Agent → iOS** `POST /v1/agent/send` & `POST /internal/send`（默认 `autoAttach: true` 自动把未连接会话拉进 iOS「已连接」栏）、**Agent 会话控制** `POST /v1/agent/session` & `POST /internal/session` 及 `siligod send` / `attach(join)` / `rename` / `detach(leave)` CLI。
- **会话接管开关与自定义命名（`attached` / `title` / `shortTitle`）**：
  - `AgentSession` 新增非可选布尔字段 `attached`；`PATCH /v1/sessions/{id}` 支持单次组合提交 `attached`、`title`、`shortTitle`、`taskTitle`、`pinned`、`muted`、`unreadCount`。
  - 自动发现的 tmux Agent 默认 `attached: false`；`POST /v1/sessions`（含在已有空 Shell `paneId` 启动，此时 `cwd` 可省略）与 `--demo` 默认 `attached: true`；断开（`attached: false`）停推停追踪且**不杀 tmux pane**，多端通过 `session.upsert` 实时同步。
  - APNs `aps.alert.title` 优先展示会话自定义名称（如 `Go 单测补齐 · fedora`）。
- **多客户端并发与 APNs 精准分流**：
  - `GET /v1/ws` 新增 `X-SiliGo-Device-ID` Header（及 `?device_id=` 兜底），与 `POST /v1/devices/apns` 共用持久化 `deviceId`。
  - 上行 WS 新增 `{ "type": "session.focus", "sessionId": "..." }`；在线设备跳过 APNs，仅离线/锁屏设备接收 APNs。
  - `PATCH /v1/sessions/{id}` 支持 `muted` 字段；`POST /v1/sessions/{id}/approve` 与 `/answer` 支持多端幂等，重复提交返回 `409 conflict`。
  - 多端订阅同一会话终端共享一条引用计数 `tmux -C` 流，全部退订/断开时自动关闭。
- **原始 tmux 管理接口（§5.6）**：
  - 新增 8 个 `/v1/machines/{machineId}/tmux/...` REST 接口，统一支持 Hub 本机与在线 Remote Node；明确 `paneId` 在 URL Path 中的 `%25` 编码规范。
- **Swift `Codable` 严格解码兼容**：
  - 后端移除非可选字符串字段的 `omitempty`，确保空值输出 `""` 而非省略 key。
