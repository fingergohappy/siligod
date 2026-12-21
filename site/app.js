(() => {
  const i18n = {
    en: {
      "nav.demo": "Live Demo",
      "nav.features": "Features",
      "nav.arch": "Architecture",
      "nav.quickstart": "Quick Start",
      "nav.pricing": "Pricing",
      "nav.appstore": "App Store",
      "hero.badge": "Native iOS + Zero-CGO Go Daemon",
      "hero.title": "Your coding agents,<br />always in your pocket.",
      "hero.sub": "Native SwiftUI iOS workbench + zero-CGO Go daemon for <strong>agy</strong>, <strong>Claude Code</strong>, <strong>Codex</strong> &amp; <strong>Pi</strong> over LAN or Tailscale. Zero cloud relay. 100% native harness.",
      "hero.cta.appstore": "Download on App Store",
      "hero.cta.github": "GitHub · siligod",
      "hero.cta.install": "Quick Install →",
      "hero.providers": "Native support:",
      "hero.stat1": "Single static Go binary",
      "hero.stat2": "Linux · macOS · Windows",
      "hero.stat3": "One-time Pro · No sub",
      "tab.images": "Images",
      "tab.gallery": "Gallery",
      "tab.approval": "Approval & Push",
      "tab.quotas": "Quotas",
      "tab.diff": "Code Diff",
      "tab.sidebar": "Multi-Host",
      "tab.terminal": "Terminal",
      "flow.eyebrow": "LIVE WORKFLOW",
      "flow.title": "Send from iPhone. Watch tmux get to work.",
      "flow.sub": "Real-time bidirectional sync over LAN or Tailscale — zero copy-paste, zero SSH typing.",
      "flow.tab.prompt": "Prompt → tmux Work",
      "flow.tab.approve": "Remote Approval",
      "flow.tab.media": "Send Image Back",
      "flow.replay": "↻ Replay",
      "flow.cap.phone": "SiliGo iOS App",
      "flow.cap.term": "Live CLI Coding Agent inside tmux",
      "flow.lane.fwd": "iPhone → tmux",
      "flow.lane.back": "tmux → iPhone",
      "flow.step1": "1. Compose on iPhone",
      "flow.step2": "2. Relay via siligod",
      "flow.step3": "3. Agent runs in tmux",
      "flow.step4": "4. Live sync back",
      "features.eyebrow": "FEATURES",
      "features.title": "Built for real terminal workflows",
      "features.sub": "Not a thin API chat wrapper. SiliGo attaches directly to the real CLI sessions already running on your machines.",
      "f1.title": "100% Native Harness",
      "f1.desc": "Attaches directly to live <strong>agy</strong>, <strong>Claude Code</strong>, <strong>Codex</strong>, and <strong>Pi</strong> panes inside tmux or rmux — preserving every MCP server, skill, hook, subagent, and transcript.",
      "f2.title": "Multi-Host Cluster",
      "f2.desc": "One binary acts as <code>hub</code> or <code>node</code> over HMAC-authenticated WebSockets. Control Linux servers, Mac minis, MacBooks, and Windows (<code>rmux</code>) from one unified glass sidebar.",
      "f3.title": "Bidirectional Media & Voice",
      "f3.desc": "Attach screenshots or files right from iOS, dictate prompts by voice, push renders back from any pane with <code>siligod send</code>, and swipe/pinch-zoom in a full-screen multi-image gallery.",
      "f4.title": "Approvals, Push & Dynamic Island",
      "f4.desc": "Approve or deny risky commands from chat or lock-screen notifications, catch cross-machine banners with one tap, and track live tool steps via ActivityKit Dynamic Island.",
      "f5.title": "Live Quotas, Context & Diffs",
      "f5.desc": "Monitor active model, context window %, structured <code>5h</code>/<code>7d</code> quota windows, and inspect syntax-highlighted per-turn and repository Git diffs natively on iPhone.",
      "f6.title": "Live VT100 Terminal Mirror",
      "f6.desc": "Flip to a real on-demand <code>tmux -CC</code> terminal stream anytime with dynamic resizing, landscape toggle, and provider-tuned quick keys (<code>Esc</code>, <code>S-Tab</code>, <code>Alt+M</code>, <code>Ctrl+C</code>).",
      "arch.eyebrow": "ARCHITECTURE",
      "arch.title": "Zero third-party cloud. Your network, your keys.",
      "arch.sub": "Traffic flows directly between your iPhone and your self-hosted Go daemon over LAN or Tailscale WireGuard encryption.",
      "arch.ios": "Native SwiftUI client · REST control plane + WebSocket event & terminal stream + Dynamic Island.",
      "arch.link1": "LAN / Tailscale<br />WireGuard + Password",
      "arch.hub": "Single zero-CGO Go binary · SQLite WAL event log · transcript watcher · Git diff · quotas · media store.",
      "arch.link2": "HMAC WS<br />/ws/node",
      "arch.node": "Linux · macOS · Windows (rmux) tmux bridge with OS boot-ID stale session cleanup.",
      "arch.opt": "Optional",
      "arch.relay": "Stateless Cloudflare Worker relay, direct <code>.p8</code> APNs, or Bark notifications.",
      "arch.trust1": "Self-hosted · Prompts never leave your tailnet",
      "arch.trust2": "Monotonic seq replay · Automatic resync on reconnect",
      "arch.trust3": "Zero CGO · Pure-Go SQLite WAL · Single binary",
      "qs.eyebrow": "QUICK START",
      "qs.title": "Up and running in 60 seconds",
      "qs.sub": "Install <code>siligod</code> on your dev box with one command, or let your coding agent set up the whole cluster automatically.",
      "qs.tab.hub": "Install Hub",
      "qs.tab.node": "Join Node",
      "qs.tab.agent": "AI Agent Setup",
      "qs.tab.cli": "CLI Media & Attach",
      "qs.copy": "Copy",
      "qs.copied": "Copied!",
      "qs.prereq": "Requires",
      "qs.or": "or",
      "qs.guide": "Read the full Agent Install & Tailscale guide →",
      "price.eyebrow": "PRICING",
      "price.title": "Simple, indie pricing. No subscription.",
      "price.sub": "Start free with every feature unlocked. Upgrade once when you want to connect more than two agents across machines.",
      "p1.tier": "Free",
      "p1.desc": "Everything included to try SiliGo in your real workflow.",
      "p1.l1": "Up to 2 active agents simultaneously",
      "p1.l2": "Voice dictation, image & file transfer",
      "p1.l3": "Remote approvals, push & Dynamic Island",
      "p1.l4": "Code diffs, live quotas & terminal mirror",
      "p1.cta": "Download Free",
      "p2.badge": "One-Time Unlock",
      "p2.once": "once",
      "p2.desc": "Pay once, keep forever. Built for multi-machine power users.",
      "p2.l1": "Unlimited active agents simultaneously",
      "p2.l2": "Unlimited Linux, macOS & Windows hosts",
      "p2.l3": "All future SiliGo iOS updates included",
      "p2.l4": "Zero subscriptions, zero cloud fees",
      "p2.cta": "Get on App Store",
      "p3.tier": "siligod Daemon",
      "p3.price": "Open",
      "p3.desc": "Self-hosted Go backend powering your Hub and Worker Nodes.",
      "p3.l1": "Zero-CGO static binary (amd64 / arm64)",
      "p3.l2": "Pure-Go SQLite WAL event replay",
      "p3.l3": "Full documented REST & WS protocol",
      "p3.l4": "Optional Cloudflare Worker Push Relay",
      "p3.cta": "View Source",
      "footer.tag": "Native iOS workbench + zero-CGO Go daemon for coding agents.",
      "footer.releases": "Releases",
    },
    zh: {
      "nav.demo": "联动演示",
      "nav.features": "功能亮点",
      "nav.arch": "架构",
      "nav.quickstart": "快速开始",
      "nav.pricing": "定价",
      "nav.appstore": "App Store",
      "hero.badge": "原生 iOS + 零 CGO Go 守护进程",
      "hero.title": "你的 AI 编程 Agent，<br />随时装进口袋。",
      "hero.sub": "原生 SwiftUI iOS 工作台 + 零 CGO Go 守护进程，通过局域网或 Tailscale 直连多台主机上的 <strong>agy</strong>、<strong>Claude Code</strong>、<strong>Codex</strong> 与 <strong>Pi</strong>。零第三方云中转，100% 原生 Harness。",
      "hero.cta.appstore": "前往 App Store 下载",
      "hero.cta.github": "GitHub · siligod",
      "hero.cta.install": "快速安装 →",
      "hero.providers": "原生支持：",
      "hero.stat1": "单文件 Go 静态二进制",
      "hero.stat2": "Linux · macOS · Windows",
      "hero.stat3": "Pro 一次性买断 · 无订阅",
      "tab.images": "收发图片",
      "tab.gallery": "大图画廊",
      "tab.approval": "审批与推送",
      "tab.quotas": "实时额度",
      "tab.diff": "代码 Diff",
      "tab.sidebar": "多机侧栏",
      "tab.terminal": "实时终端",
      "flow.eyebrow": "实时联动演示",
      "flow.title": "手机发出指令，电脑 tmux 立刻开干。",
      "flow.sub": "经由局域网或 Tailscale 实时双向同步——不用复制粘贴，不用手敲 SSH。",
      "flow.tab.prompt": "手机发消息 → tmux 执行",
      "flow.tab.approve": "手机一键审批命令",
      "flow.tab.media": "终端传图回手机",
      "flow.replay": "↻ 重播",
      "flow.cap.phone": "SiliGo iOS 客户端",
      "flow.cap.term": "tmux 里真实运行的 CLI 编程 Agent",
      "flow.lane.fwd": "iPhone → tmux",
      "flow.lane.back": "tmux → iPhone",
      "flow.step1": "1. 手机输入发送",
      "flow.step2": "2. siligod 实时中转",
      "flow.step3": "3. tmux 内立刻执行",
      "flow.step4": "4. 结果实时回传手机",
      "features.eyebrow": "功能亮点",
      "features.title": "为真实终端工作流而生",
      "features.sub": "不是套壳 API 聊天器，而是直接附着在你机器上正在运行的真实 CLI 会话。",
      "f1.title": "100% 原生 Harness",
      "f1.desc": "直接接管 tmux / rmux 里运行的 <strong>agy</strong>、<strong>Claude Code</strong>、<strong>Codex</strong> 与 <strong>Pi</strong> 会话，完整保留 MCP、Skills、Hooks、子代理与原生上下文。",
      "f2.title": "多主机集群协作",
      "f2.desc": "同一二进制既能做 <code>hub</code> 也能做 <code>node</code>，通过 HMAC 鉴权 WebSocket 统一调度 Linux 服务器、Mac mini、MacBook 与 Windows（<code>rmux</code>）。",
      "f3.title": "双向图片文件与语音",
      "f3.desc": "手机端随时传截图/文件、语音听写输入，Agent 侧用 <code>siligod send</code> 主动推回渲染图，支持全屏多图左右切换与双指缩放。",
      "f4.title": "远程审批、推送与灵动岛",
      "f4.desc": "对话内或锁屏通知一键允许/拒绝敏感命令，跨主机横幅一点直达，ActivityKit 灵动岛实时展示工具步与耗时。",
      "f5.title": "实时额度、上下文与 Diff",
      "f5.desc": "随时查看当前模型、上下文占比、结构化 <code>5h</code>/<code>7d</code> 额度窗口，以及原生语法高亮的本轮与仓库 Git Diff。",
      "f6.title": "实时 VT100 终端镜像",
      "f6.desc": "按需开启 <code>tmux -CC</code> 实时终端流，支持自适应缩放、横屏切换及针对不同 Agent 定制的快捷按键（<code>Esc</code>、<code>S-Tab</code>、<code>Alt+M</code>、<code>Ctrl+C</code>）。",
      "arch.eyebrow": "系统架构",
      "arch.title": "零第三方云端，你的网络你做主。",
      "arch.sub": "手机与自托管 Go 守护进程之间经由局域网或 Tailscale WireGuard 加密直连，数据不经任何第三方云中转。",
      "arch.ios": "原生 SwiftUI 客户端 · REST 控制面 + WebSocket 事件与终端流 + 灵动岛。",
      "arch.link1": "局域网 / Tailscale<br />WireGuard + 密码",
      "arch.hub": "单文件零 CGO Go 二进制 · SQLite WAL 事件日志 · 会话监听 · Diff · 额度 · 媒体存储。",
      "arch.link2": "HMAC WS<br />/ws/node",
      "arch.node": "Linux · macOS · Windows (rmux) 桥接节点，支持 OS boot-ID 自动清理重启前陈旧会话。",
      "arch.opt": "可选",
      "arch.relay": "无状态 Cloudflare Worker 推送中继、直连 <code>.p8</code> APNs 或 Bark。",
      "arch.trust1": "完全自托管 · 指令不出你的私有网络",
      "arch.trust2": "单调 seq 增量回放 · 断线自动重同步",
      "arch.trust3": "零 CGO · 纯 Go SQLite WAL · 单文件部署",
      "qs.eyebrow": "快速开始",
      "qs.title": "60 秒跑通你的多机工作台",
      "qs.sub": "一条命令安装 <code>siligod</code>，或直接把安装指南交给你的 AI 编程 Agent 自动配置。",
      "qs.tab.hub": "安装 Hub",
      "qs.tab.node": "接入 Node",
      "qs.tab.agent": "让 AI 帮你装",
      "qs.tab.cli": "CLI 传图与接入",
      "qs.copy": "复制",
      "qs.copied": "已复制！",
      "qs.prereq": "前置依赖：",
      "qs.or": "或",
      "qs.guide": "查看完整 Agent 安装与 Tailscale 指南 →",
      "price.eyebrow": "定价",
      "price.title": "纯粹的独立开发定价，无订阅。",
      "price.sub": "免费版功能全开；需要同时连接超过 2 个 Agent 时一次性买断即可。",
      "p1.tier": "免费版",
      "p1.desc": "功能完整开放，直接在你的真实工作流里体验。",
      "p1.l1": "最多同时连接 2 个活跃 Agent",
      "p1.l2": "语音听写、双向收发图片与文件",
      "p1.l3": "远程审批、跨机推送与灵动岛",
      "p1.l4": "代码 Diff、实时额度与终端镜像",
      "p1.cta": "免费下载",
      "p2.badge": "永久买断",
      "p2.once": "一次性",
      "p2.desc": "一次付费永久使用，专为多机多 Agent 用户打造。",
      "p2.l1": "不限同时连接的活跃 Agent 数量",
      "p2.l2": "不限 Linux / macOS / Windows 主机数",
      "p2.l3": "包含 SiliGo iOS 后续所有功能更新",
      "p2.l4": "零订阅费、零云端月费",
      "p2.cta": "前往 App Store",
      "p3.tier": "siligod 后端",
      "p3.price": "开源",
      "p3.desc": "自托管 Go 守护进程，驱动你的 Hub 与 Worker 节点。",
      "p3.l1": "零 CGO 静态二进制（amd64 / arm64）",
      "p3.l2": "纯 Go SQLite WAL 事件回放",
      "p3.l3": "完整公开的 REST 与 WS 协议文档",
      "p3.l4": "可选 Cloudflare Worker 推送中继",
      "p3.cta": "查看源码",
      "footer.tag": "原生 iOS 工作台 + 零 CGO Go 守护进程。",
      "footer.releases": "发行版",
    }
  };

  const captions = {
    en: [
      "Send a reference screenshot and get live multi-image replies straight from siligod send.",
      "Full-screen gallery with smooth horizontal swipe, pinch-to-zoom, and save/share.",
      "Approve risky commands in one tap and catch cross-machine push banners instantly.",
      "Live model badge, context window usage, and structured 5h / weekly quota meters.",
      "Syntax-highlighted turn & repo Git diffs with quick file switching and quoting.",
      "Floating glass sidebar organizing live sessions across fedora, mbp, and mini.",
      "On-demand VT100 terminal mirror with live ANSI colors and provider quick keys."
    ],
    zh: [
      "手机端发送参考截图，并通过 siligod send 实时接收双图渲染回复。",
      "全屏多图画廊，支持流畅左右切换、双指缩放与保存分享。",
      "一键审批敏感命令，跨主机 frosted-glass 推送横幅即时提醒。",
      "实时查看当前模型、上下文窗口占比与 5h / 周额度余量。",
      "原生语法高亮的本轮与仓库 Git Diff，支持快速切文件与引用。",
      "毛玻璃侧边栏统一管理 fedora、mbp、mini 三台主机上的在线会话。",
      "按需开启的 VT100 实时终端镜像，完整还原 ANSI 色彩与快捷按键。"
    ]
  };

  const codeSnippets = {
    hub: {
      raw: `# 1. Install siligod binary + auto-starting Hub service
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --service hub

# 2. Check status & connect from SiliGo iOS over LAN / Tailscale
siligod service status --hub`,
      html: `<span class="code-comment"># 1. Install siligod binary + auto-starting Hub service</span>
<span class="code-cmd">curl -fsSL</span> <span class="code-url">https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh</span> | bash -s -- --service hub

<span class="code-comment"># 2. Check status &amp; connect from SiliGo iOS over LAN / Tailscale</span>
<span class="code-cmd">siligod service status</span> --hub`
    },
    node: {
      raw: `# Install worker node on any Linux, macOS, or Windows (WSL2 / rmux) host
curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --service node

# Or run directly against your Hub's WebSocket endpoint
siligod node --hub ws://100.64.0.10:7392/ws/node --id mbp --secret "$SILIGOD_CLUSTER_SECRET"`,
      html: `<span class="code-comment"># Install worker node on any Linux, macOS, or Windows (WSL2 / rmux) host</span>
<span class="code-cmd">curl -fsSL</span> <span class="code-url">https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh</span> | bash -s -- --service node

<span class="code-comment"># Or run directly against your Hub's WebSocket endpoint</span>
<span class="code-cmd">siligod node</span> --hub <span class="code-url">ws://100.64.0.10:7392/ws/node</span> --id mbp --secret "$SILIGOD_CLUSTER_SECRET"`
    },
    agent: {
      raw: `# Hand this prompt to Claude Code, Codex, agy, or Pi:
Read https://raw.githubusercontent.com/fingergohappy/siligod/main/docs/AGENT_INSTALL.md
and set up siligod for me. Ask me first about single-host vs cluster,
Tailscale usage, ACL/DERP preferences, and tmux vs rmux.`,
      html: `<span class="code-comment"># Hand this prompt to Claude Code, Codex, agy, or Pi:</span>
Read <span class="code-url">https://raw.githubusercontent.com/fingergohappy/siligod/main/docs/AGENT_INSTALL.md</span>
and set up siligod for me. Ask me first about single-host vs cluster,
Tailscale usage, ACL/DERP preferences, and tmux vs rmux.`
    },
    cli: {
      raw: `# Connect current tmux pane to SiliGo with a friendly alias
siligod attach --name "SiliGo iOS" --task "Gallery polish" --pin

# Push images or files from the agent pane straight to your iPhone
siligod send logo-light.png logo-dark.png --text "Updated renders ready to review"`,
      html: `<span class="code-comment"># Connect current tmux pane to SiliGo with a friendly alias</span>
<span class="code-cmd">siligod attach</span> --name "SiliGo iOS" --task "Gallery polish" --pin

<span class="code-comment"># Push images or files from the agent pane straight to your iPhone</span>
<span class="code-cmd">siligod send</span> logo-light.png logo-dark.png --text "Updated renders ready to review"`
    }
  };

  let currentLang = localStorage.getItem("siligo-lang") === "zh" ? "zh" : "en";
  let currentTheme = localStorage.getItem("siligo-theme") || "light";
  let currentSlide = 0;
  let currentCode = "hub";
  let timer = null;

  const slides = Array.from(document.querySelectorAll(".slide"));
  const tabs = Array.from(document.querySelectorAll(".screen-tab"));
  const captionEl = document.getElementById("slideCaption");
  const showcaseEl = document.getElementById("showcase");
  const langToggle = document.getElementById("langToggle");
  const themeToggle = document.getElementById("themeToggle");
  const codePanel = document.getElementById("codePanel");
  const codeTabs = Array.from(document.querySelectorAll(".code-tab"));
  const copyBtn = document.getElementById("copyCodeBtn");

  function applyTheme(theme) {
    currentTheme = theme === "dark" ? "dark" : "light";
    document.documentElement.setAttribute("data-theme", currentTheme);
    localStorage.setItem("siligo-theme", currentTheme);
  }

  function applyLang(lang) {
    currentLang = lang === "zh" ? "zh" : "en";
    document.documentElement.lang = currentLang === "zh" ? "zh-CN" : "en";
    localStorage.setItem("siligo-lang", currentLang);
    langToggle.textContent = currentLang === "zh" ? "EN" : "中文";
    document.querySelectorAll("[data-i18n]").forEach((el) => {
      const key = el.getAttribute("data-i18n");
      const val = i18n[currentLang][key];
      if (val !== undefined) el.innerHTML = val;
    });
    updateCaption();
  }

  function updateCaption() {
    captionEl.textContent = captions[currentLang][currentSlide] || "";
  }

  function showSlide(index) {
    currentSlide = (index + slides.length) % slides.length;
    slides.forEach((s, i) => s.classList.toggle("active", i === currentSlide));
    tabs.forEach((t, i) => {
      const active = i === currentSlide;
      t.classList.toggle("active", active);
      t.setAttribute("aria-selected", String(active));
    });
    updateCaption();
  }

  function startAutoAdvance() {
    stopAutoAdvance();
    timer = setInterval(() => showSlide(currentSlide + 1), 4500);
  }

  function stopAutoAdvance() {
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
  }

  function setCodeTab(key) {
    currentCode = key;
    codeTabs.forEach((t) => {
      const active = t.getAttribute("data-code") === key;
      t.classList.toggle("active", active);
      t.setAttribute("aria-selected", String(active));
    });
    codePanel.innerHTML = codeSnippets[key].html;
  }

  // Wire events
  langToggle.addEventListener("click", () => applyLang(currentLang === "en" ? "zh" : "en"));
  themeToggle.addEventListener("click", () => applyTheme(currentTheme === "light" ? "dark" : "light"));

  tabs.forEach((tab) => {
    tab.addEventListener("click", () => {
      showSlide(Number(tab.getAttribute("data-index")));
      startAutoAdvance();
    });
  });

  document.getElementById("prevSlide").addEventListener("click", () => {
    showSlide(currentSlide - 1);
    startAutoAdvance();
  });

  document.getElementById("nextSlide").addEventListener("click", () => {
    showSlide(currentSlide + 1);
    startAutoAdvance();
  });

  showcaseEl.addEventListener("mouseenter", stopAutoAdvance);
  showcaseEl.addEventListener("mouseleave", startAutoAdvance);

  document.querySelector(".iphone-frame").addEventListener("keydown", (e) => {
    if (e.key === "ArrowLeft") { showSlide(currentSlide - 1); startAutoAdvance(); }
    if (e.key === "ArrowRight") { showSlide(currentSlide + 1); startAutoAdvance(); }
  });

  codeTabs.forEach((tab) => {
    tab.addEventListener("click", () => setCodeTab(tab.getAttribute("data-code")));
  });

  copyBtn.addEventListener("click", async () => {
    const raw = codeSnippets[currentCode].raw;
    try {
      await navigator.clipboard.writeText(raw);
    } catch {
      const ta = document.createElement("textarea");
      ta.value = raw;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      ta.remove();
    }
    copyBtn.classList.add("copied");
    copyBtn.textContent = i18n[currentLang]["qs.copied"];
    setTimeout(() => {
      copyBtn.classList.remove("copied");
      copyBtn.textContent = i18n[currentLang]["qs.copy"];
    }, 1800);
  });

  // Init
  applyTheme(currentTheme);
  applyLang(currentLang);
  setCodeTab(currentCode);
  showSlide(0);
  startAutoAdvance();

  // Interactive Phone (real SiliGo UI) ↔ Desktop tmux (real CLI Coding Agent TUI)
  const flowStage = document.getElementById("flowStage");
  const flowChat = document.getElementById("flowChat");
  const flowComposer = document.getElementById("flowComposer");
  const flowSendBtn = document.getElementById("flowSendBtn");
  const flowPhoneDot = document.getElementById("flowPhoneDot");
  const flowPhoneProviderIcon = document.getElementById("flowPhoneProviderIcon");
  const flowPhoneTitle = document.getElementById("flowPhoneTitle");
  const flowPhoneMeta = document.getElementById("flowPhoneMeta");
  const flowPhoneToast = document.getElementById("flowPhoneToast");
  let toastTimer = null;
  function showFlowToast(msg) {
    if (!flowPhoneToast) return;
    flowPhoneToast.textContent = msg;
    flowPhoneToast.classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => flowPhoneToast.classList.remove("show"), 2000);
  }
  const flowTermState = document.getElementById("flowTermState");
  const flowTermTitle = document.getElementById("flowTermTitle");
  const flowTermAgentIcon = document.getElementById("flowTermAgentIcon");
  const flowTermAgentName = document.getElementById("flowTermAgentName");
  const flowTermAgentModel = document.getElementById("flowTermAgentModel");
  const flowTermBody = document.getElementById("flowTermBody");
  const flowAgentInputWrap = document.getElementById("flowAgentInputWrap");
  const flowAgentInput = document.getElementById("flowAgentInput");
  const flowAgentTelemetryModel = document.getElementById("flowAgentTelemetryModel");
  const flowAgentTelemetryCtx = document.getElementById("flowAgentTelemetryCtx");
  const flowAgentTelemetryState = document.getElementById("flowAgentTelemetryState");
  const flowTmuxWins = document.getElementById("flowTmuxWins");
  const flowBridgeLabel = document.getElementById("flowBridgeLabel");
  const flowHubNode = document.getElementById("flowHubNode");
  const laneFwd = document.getElementById("laneFwd");
  const laneBack = document.getElementById("laneBack");
  const flowTabs = Array.from(document.querySelectorAll(".flow-tab"));
  const flowSteps = Array.from(document.querySelectorAll("#flowStepBar li"));
  const flowReplayBtn = document.getElementById("flowReplayBtn");

  const flowOrder = ["prompt", "approve", "media"];
  let currentFlow = "prompt";
  let flowGen = 0;
  let flowStarted = false;
  let flowManualLock = false;

  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const cancelled = (gen) => gen !== flowGen;

  function setStatus(mode, text, telMode, telText) {
    flowPhoneDot.className = `mini-live-dot ${mode}`;
    flowTermState.className = `status-badge ${mode}`;
    flowTermState.textContent = text;
    flowAgentTelemetryState.className = telMode || "tel-ok";
    flowAgentTelemetryState.textContent = telText || text;
  }

  function applyAgentChrome(agent) {
    if (agent === "claude") {
      flowPhoneProviderIcon.src = "assets/providers/claude.png";
      flowPhoneTitle.textContent = "night-watch";
      flowPhoneMeta.textContent = "mbp · Opus 4.6 · 41% ▾";
      flowTermTitle.textContent = "mbp — tmux: work:claude (%1)";
      flowTermAgentIcon.src = "assets/providers/claude.png";
      flowTermAgentName.textContent = "Claude Code";
      flowTermAgentModel.textContent = "Opus 4.6";
      flowAgentTelemetryModel.textContent = "Opus 4.6";
      flowAgentTelemetryCtx.textContent = "ctx ███░░░ 41%";
      flowTmuxWins.innerHTML = `[work] <span class="tmux-win">0:agy</span> <strong class="tmux-win active">1:claude*</strong> <span class="tmux-win">2:codex</span> <span class="tmux-win">3:pi</span>`;
    } else {
      flowPhoneProviderIcon.src = "assets/providers/agy.png";
      flowPhoneTitle.textContent = "SiliGo iOS";
      flowPhoneMeta.textContent = "mini · Orchestrator (Neon) · 54% ▾";
      flowTermTitle.textContent = "mini — tmux: work:agy (%4)";
      flowTermAgentIcon.src = "assets/providers/agy.png";
      flowTermAgentName.textContent = "agy CLI";
      flowTermAgentModel.textContent = "Orchestrator (Neon)";
      flowAgentTelemetryModel.textContent = "Orchestrator (Neon)";
      flowAgentTelemetryCtx.textContent = "ctx ████░░ 54%";
      flowTmuxWins.innerHTML = `[work] <strong class="tmux-win active">0:agy*</strong> <span class="tmux-win">1:claude</span> <span class="tmux-win">2:codex</span> <span class="tmux-win">3:pi</span>`;
    }
  }

  function setFlowStep(activeIdx) {
    flowSteps.forEach((li, i) => {
      li.classList.toggle("active", i === activeIdx);
      li.classList.toggle("done", i < activeIdx);
    });
  }

  function pulseLane(dir, label) {
    flowBridgeLabel.textContent = label;
    flowHubNode.classList.add("pulse");
    const lane = dir === "fwd" ? laneFwd : laneBack;
    const cls = dir === "fwd" ? "active-fwd" : "active-back";
    lane.classList.remove(cls);
    void lane.offsetWidth;
    lane.classList.add(cls);
    setTimeout(() => {
      flowHubNode.classList.remove("pulse");
    }, 850);
  }

  function addTermLine(html) {
    const div = document.createElement("div");
    div.className = "term-line";
    div.innerHTML = html;
    flowTermBody.appendChild(div);
    flowTermBody.scrollTop = flowTermBody.scrollHeight;
    return div;
  }

  function appendUserBubble(text) {
    const origin = document.createElement("div");
    origin.className = "chat-origin-tag";
    origin.textContent = "... iPhone";
    flowChat.appendChild(origin);
    const uBubble = document.createElement("div");
    uBubble.className = "chat-bubble user";
    uBubble.textContent = text;
    flowChat.appendChild(uBubble);
    flowChat.scrollTop = flowChat.scrollHeight;
  }

  function showLiveProgress(text, zh) {
    removeLiveProgress();
    const card = document.createElement("div");
    card.className = "chat-live-card";
    card.id = "flowLiveCard";
    card.innerHTML = `<div class="chat-live-left">
      <span class="mini-spinner"></span>
      <div class="chat-live-text">
        <strong>${zh ? "AI 正在处理中…" : "AI is working…"}</strong>
        <span id="flowLiveStep">${text}</span>
      </div>
    </div>
    <span class="mini-stop-pill">■ ${zh ? "停止" : "Stop"}</span>`;
    flowChat.appendChild(card);
    flowChat.scrollTop = flowChat.scrollHeight;
  }

  function updateLiveStep(text) {
    const el = document.getElementById("flowLiveStep");
    if (el) el.textContent = text;
  }

  function removeLiveProgress() {
    const el = document.getElementById("flowLiveCard");
    if (el) el.remove();
  }

  function appendAgentCard(provider, label, bodyHtml, zh) {
    const icon = provider === "claude" ? "assets/providers/claude.png" : "assets/providers/agy.png";
    const card = document.createElement("div");
    card.className = "chat-agent-card";
    card.innerHTML = `<div class="chat-agent-head">
      <span><img src="${icon}" alt="${label}" width="12" height="12" />${label}</span>
      <span>9:41</span>
    </div>
    <div>${bodyHtml}</div>
    <div class="chat-agent-actions">
      <span><svg viewBox="0 0 16 16" width="9" height="9" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.5" y="5.5" width="8" height="8" rx="1.6"/><path d="M10.5 5.5V3.9a1.4 1.4 0 0 0-1.4-1.4H3.9a1.4 1.4 0 0 0-1.4 1.4v5.2a1.4 1.4 0 0 0 1.4 1.4h1.6"/></svg>${zh ? "复制" : "Copy"}</span>
      <span><svg viewBox="0 0 16 16" width="9" height="9" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M2.5 3.5h11v7.5h-6l-3 2.5v-2.5h-2z"/></svg>${zh ? "追问" : "Follow Up"}</span>
      <span><svg viewBox="0 0 16 16" width="9" height="9" fill="none" stroke="currentColor" stroke-width="1.5"><path d="m5.5 5-3 3 3 3M10.5 5l3 3-3 3"/></svg>Raw</span>
      <span><svg viewBox="0 0 16 16" width="9" height="9" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M8 2.5v7.5M5 5.5 8 2.5l3 3M3 9.5v3a1.5 1.5 0 0 0 1.5 1.5h7A1.5 1.5 0 0 0 13 12.5v-3"/></svg>${zh ? "分享" : "Share"}</span>
    </div>`;
    flowChat.appendChild(card);
    flowChat.scrollTop = flowChat.scrollHeight;
  }

  async function typeComposer(gen, text) {
    flowSendBtn.classList.add("ready");
    let out = "";
    for (const ch of text) {
      if (cancelled(gen)) return false;
      out += ch;
      flowComposer.textContent = out;
      await sleep(34);
    }
    return true;
  }

  function resetComposer() {
    flowComposer.innerHTML = `<span class="placeholder">${currentLang === "zh" ? "输入指令或 /命令…" : "Message or /command…"}</span>`;
    flowSendBtn.classList.remove("ready", "firing");
  }

  function setActiveFlowTab(key) {
    flowTabs.forEach((t) => {
      const active = t.getAttribute("data-flow") === key;
      t.classList.toggle("active", active);
      t.setAttribute("aria-selected", String(active));
    });
  }

  async function runFlowScenario(key, autoLoop = true) {
    const gen = ++flowGen;
    currentFlow = key;
    setActiveFlowTab(key);
    flowChat.innerHTML = "";
    if (flowPhoneToast) flowPhoneToast.classList.remove("show");
    flowTermBody.innerHTML = "";
    flowAgentInput.textContent = "";
    flowAgentInputWrap.classList.remove("injected");
    resetComposer();
    flowBridgeLabel.textContent = "Tailscale · 14ms";
    setFlowStep(-1);

    const zh = currentLang === "zh";

    if (key === "prompt") {
      applyAgentChrome("agy");
      setStatus("idle", "idle", "tel-ok", "ready");
      addTermLine(`<span class="term-dim">╭─ agy v1.4 · Antigravity Coding Agent</span>`);
      addTermLine(`<span class="term-dim">╰─ Connected: 3 MCP servers · Ready for prompt</span>`);
      await sleep(480);
      if (cancelled(gen)) return;

      // Phase 1: Compose inside SiliGo iOS
      setFlowStep(0);
      const promptText = zh ? "修一下 WS 重连竞态并跑测试" : "Fix WS reconnect race & run tests";
      const ok = await typeComposer(gen, promptText);
      if (!ok || cancelled(gen)) return;
      await sleep(300);
      flowSendBtn.classList.add("firing");
      await sleep(220);
      if (cancelled(gen)) return;
      appendUserBubble(promptText);
      resetComposer();

      // Phase 2: Relay over Tailscale -> tmux send-keys injects into agy prompt box!
      setFlowStep(1);
      pulseLane("fwd", "tmux send-keys %4");
      await sleep(740);
      if (cancelled(gen)) return;
      flowAgentInputWrap.classList.add("injected");
      flowAgentInput.textContent = promptText;
      await sleep(420);
      if (cancelled(gen)) return;
      flowAgentInputWrap.classList.remove("injected");
      flowAgentInput.textContent = "";

      // Phase 3: Real agy agent executes tool calls while iPhone shows LiveProgressRow!
      setFlowStep(2);
      setStatus("running", "running", "tel-run", "⠋ Thinking…");
      addTermLine(`<span class="term-cyan">❯ ${promptText}</span>`);
      showLiveProgress(zh ? "正在读取 SiliGoStore.swift…" : "Reading SiliGoStore.swift…", zh);
      await sleep(560);
      if (cancelled(gen)) return;

      addTermLine(`<span class="term-blue">● Read</span> <span class="term-dim">(SiliGo/Services/SiliGoStore.swift)</span>`);
      updateLiveStep(zh ? "正在修补退避锁…" : "Patching reconnect backoff lock…");
      await sleep(600);
      if (cancelled(gen)) return;

      addTermLine(`<span class="term-ok">● Edit</span> <span class="term-dim">(SiliGoStore.swift)</span> <span class="term-ok">+14</span> <span class="term-warn">-4</span>`);
      updateLiveStep(zh ? "运行 swift test…" : "Running swift test…");
      await sleep(620);
      if (cancelled(gen)) return;

      addTermLine(`<span class="term-cyan">● Bash</span> <span class="term-dim">(swift test --filter ReconnectTests)</span>`);
      addTermLine(`<span class="term-ok">  ✔ 24/24 tests passed in 0.42s</span>`);
      await sleep(520);
      if (cancelled(gen)) return;

      // Phase 4: Sync result back to SiliGo iOS
      setFlowStep(3);
      pulseLane("back", "WS timeline.append");
      await sleep(760);
      if (cancelled(gen)) return;
      removeLiveProgress();
      appendAgentCard(
        "agy",
        "agy",
        (zh
          ? "已修复 WS 重连竞态并补齐退避锁，测试全部通过。"
          : "Fixed the WS reconnect race with a backoff lock. All tests pass.")
          + `<div class="chat-diff-pill">+14 -4 · 24/24 passed</div>`,
        zh
      );
      setStatus("idle", "idle", "tel-ok", "ready");
      flowBridgeLabel.textContent = "Synced · seq #48,190";
    } else if (key === "approve") {
      applyAgentChrome("claude");
      setStatus("running", "running", "tel-run", "⠋ working…");
      addTermLine(`<span class="term-dim">● Read(CHANGELOG.md)</span>`);
      addTermLine(`<span class="term-ok">● Bash(swift test) → 24/24 passed</span>`);
      await sleep(460);
      if (cancelled(gen)) return;

      // Phase 1: Claude Code TUI halts at permission dialog
      setFlowStep(0);
      setStatus("waiting", "waiting", "tel-warn", "⚠ awaiting approval");
      const tuiBox = addTermLine(
        `<div class="term-tui-box" id="flowTuiBox">
          <span class="term-warn">╭─ ⚠ Allow Bash tool?</span><br />
          <span class="term-cmd">│ $ git push --force-with-lease origin feat/gallery</span><br />
          <span class="term-dim">╰─ [1] Allow once   [2] Deny   (waiting on iPhone…)</span>
        </div>`
      );
      await sleep(600);
      if (cancelled(gen)) return;

      // Phase 2: Push approval.requested to SiliGo iOS
      setFlowStep(1);
      pulseLane("back", "approval.requested");
      await sleep(760);
      if (cancelled(gen)) return;

      // Phase 3: Tap Allow in SiliGo InlineApprovalCard
      setFlowStep(2);
      const card = document.createElement("div");
      card.className = "chat-approval-card";
      card.innerHTML = `<div class="appr-head">
          <div class="appr-head-left"><span class="appr-icon">!</span><span>${zh ? "请求授权执行命令" : "Push verified updates to remote branch"}</span></div>
          <span class="appr-status-pill" id="flowApprPill" style="display:none">${zh ? "已允许" : "Approved"}</span>
        </div>
        <code class="chat-approval-cmd">git push --force-with-lease origin feat/gallery</code>
        <div class="chat-approval-btns" id="flowApprBtns"><span>${zh ? "拒绝" : "Deny"}</span><span class="btn-allow" id="flowAllowBtn">${zh ? "允许执行" : "Allow"}</span></div>`;
      flowChat.appendChild(card);
      flowChat.scrollTop = flowChat.scrollHeight;
      await sleep(1050);
      if (cancelled(gen)) return;
      const allowBtn = document.getElementById("flowAllowBtn");
      if (allowBtn) allowBtn.classList.add("pressing");
      await sleep(260);
      if (cancelled(gen)) return;
      card.classList.add("approved");
      const iconEl = card.querySelector(".appr-icon");
      if (iconEl) iconEl.textContent = "✓";
      const pillEl = document.getElementById("flowApprPill");
      if (pillEl) pillEl.style.display = "inline-block";
      const btnsEl = document.getElementById("flowApprBtns");
      if (btnsEl) btnsEl.remove();
      showFlowToast(zh ? "已允许执行命令" : "Command allowed");

      // Phase 4: Send Allow back to Claude Code TUI in tmux
      setFlowStep(3);
      pulseLane("fwd", "POST /approve → allow");
      await sleep(760);
      if (cancelled(gen)) return;
      const box = tuiBox.querySelector("#flowTuiBox");
      if (box) {
        box.classList.add("resolved");
        box.innerHTML = `<span class="term-ok">╭─ ✓ Approved from SiliGo iOS ([1] Allow once)</span><br />
          <span class="term-cmd">│ $ git push --force-with-lease origin feat/gallery</span><br />
          <span class="term-ok">╰─ feat/gallery → origin/feat/gallery</span>`;
      }
      setStatus("idle", "idle", "tel-ok", "ready");
      flowBridgeLabel.textContent = "Synced · approved";
    } else if (key === "media") {
      applyAgentChrome("agy");
      setStatus("running", "running", "tel-run", "⠋ exporting…");
      addTermLine(`<span class="term-cyan">❯ ${zh ? "导出浅色和深色图标发我看看" : "Export light & dark icons and send both"}</span>`);
      addTermLine(`<span class="term-dim">● Write(logo-light.png, logo-dark.png)</span>`);
      await sleep(480);
      if (cancelled(gen)) return;

      // Phase 1: agy runs siligod send CLI
      setFlowStep(0);
      addTermLine(`<span class="term-cyan">● Bash</span> <span class="term-cmd">(siligod send logo-light.png logo-dark.png)</span>`);
      await sleep(580);
      if (cancelled(gen)) return;

      // Phase 2: Upload & push back via Hub
      setFlowStep(1);
      pulseLane("back", "POST /v1/agent/send");
      await sleep(760);
      if (cancelled(gen)) return;

      // Phase 3: Terminal prints delivery confirmation
      setFlowStep(2);
      addTermLine(`<span class="term-ok">  ✓ uploaded 2 images (470 KB) → sess-mini-4</span>`);
      addTermLine(`<span class="term-ok">  ✓ broadcasted timeline.append</span>`);
      await sleep(380);
      if (cancelled(gen)) return;

      // Phase 4: SiliGo iOS displays real light & dark render cards
      setFlowStep(3);
      appendAgentCard(
        "agy",
        "agy",
        `${zh ? "双主题渲染图已生成，点击可全屏左右切换预览。" : "Both renders are ready. Tap to swipe & zoom full screen."}`
          + `<div class="chat-media-row">
               <div class="chat-media-thumb light-card"><img src="assets/logo-light.png" alt="Light render" /><em>1/2</em></div>
               <div class="chat-media-thumb"><img src="assets/logo-dark.png" alt="Dark render" /><em>2/2</em></div>
             </div>`,
        zh
      );
      setStatus("idle", "idle", "tel-ok", "ready");
      flowBridgeLabel.textContent = "Delivered · 2 images";
    }

    if (!autoLoop || flowManualLock) return;
    await sleep(2600);
    if (cancelled(gen) || flowManualLock) return;
    const nextIdx = (flowOrder.indexOf(key) + 1) % flowOrder.length;
    runFlowScenario(flowOrder[nextIdx], true);
  }

  flowTabs.forEach((tab) => {
    tab.addEventListener("click", () => {
      flowManualLock = true;
      runFlowScenario(tab.getAttribute("data-flow"), false);
    });
  });

  flowReplayBtn.addEventListener("click", () => {
    flowManualLock = true;
    runFlowScenario(currentFlow, false);
  });

  // Restart active scenario text cleanly when language toggles
  langToggle.addEventListener("click", () => {
    if (flowStarted) {
      runFlowScenario(currentFlow, !flowManualLock);
    }
  });

  // Auto-start when scrolled into view
  if ("IntersectionObserver" in window && flowStage) {
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting) && !flowStarted) {
        flowStarted = true;
        runFlowScenario("prompt", true);
        io.disconnect();
      }
    }, { threshold: 0.25 });
    io.observe(flowStage);
  } else {
    flowStarted = true;
    runFlowScenario("prompt", true);
  }
})();
