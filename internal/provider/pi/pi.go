package pi

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fingergohappy/siligod/internal/proc"
	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

const ExtensionMarker = "// siligod managed pi extension"

var (
	piSig = provider.DetectSignature{
		ProviderID: protocol.ProviderPi,
		Label:      "Pi",
		Comm:       regexp.MustCompile(`(?i)^pi(?:-(?:linux|darwin|macos|aarch64|x86_64|arm64|coding-agent).*)?$`),
		Args:       regexp.MustCompile(`(?i)@(?:earendil-works|mariozechner)/pi-coding-agent\b|(?:^|[/\s])pi-coding-agent(?:[/\s]|$)|^\S*(?:node|nodejs|bun|deno)\s+(?:--?\S+\s+)*(?:\S*/)?pi(?:\.[cm]?js)?(?:\s|$)`),
	}
	piRPCEentryRe     = regexp.MustCompile(`(?i)(?:^|[/\s])rpc-entry\.[cm]?js(?:\s|$)`)
	piNonInterFlagsRe = regexp.MustCompile(`(?i)(?:^|\s)(?:-p|--print|--list-models|--export|--help|-h|--version|-v|--mode(?:=|\s+)(?:json|rpc))\b`)
	piMgmtSubcmdRe    = regexp.MustCompile(`(?i)(?:(?:^|[/\s])pi(?:\.[cm]?js)?|pi-coding-agent/\S+|pi(?:-(?:linux|darwin|macos|aarch64|x86_64|arm64|coding-agent)\S*))\s+(?:install|remove|uninstall|update|list|auth|mcp)(?:\s|$)`)

	validPiThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
	piAnsiRe              = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	piColSplitRe          = regexp.MustCompile(`\t+|\s{2,}`)
	piThinkingToastRe     = regexp.MustCompile(`(?i)^(?:Default\s+)?Thinking level:\s*(off|minimal|low|medium|high|xhigh|max)$`)
	piModelToastRe        = regexp.MustCompile(`(?i)^Model:\s*(\S+)$`)
	piFooterReasonRe      = regexp.MustCompile(`(?i)(?:\(([a-z0-9._/-]+)\)\s+)?([a-z0-9][a-z0-9._:/-]*)\s*[•·]\s*(?:thinking\s+)?(off|minimal|low|medium|high|xhigh|max)(?:\s*→.*)?$`)
	piFooterNonReasonRe   = regexp.MustCompile(`(?i)\(([a-z0-9._/-]+)\)\s+([a-z0-9][a-z0-9._:/-]*)$`)
	piLeadingSlashRe      = regexp.MustCompile(`^[/\\]`)
	piPathSepRe           = regexp.MustCompile(`[/\\:]`)
)

// Provider implements provider.AgentProvider for Pi coding agent.
type Provider struct {
	mu           sync.Mutex
	catalogByDir map[string]piCatalogCacheEntry
	catalogTTL   time.Duration
}

type piCatalogCacheEntry struct {
	families []provider.ModelFamilyOption
	at       time.Time
}

// New creates a Pi AgentProvider.
func New() *Provider {
	return &Provider{
		catalogByDir: make(map[string]piCatalogCacheEntry),
		catalogTTL:   15 * time.Minute,
	}
}

func (p *Provider) ID() protocol.ProviderID { return protocol.ProviderPi }
func (p *Provider) DisplayName() string     { return "Pi" }

func (p *Provider) Shortcuts() []provider.Shortcut {
	out := []provider.Shortcut{
		{ID: "esc", Label: "Esc", Description: "中断生成", Group: "primary", TmuxKeys: []string{"Escape"}, Aliases: []string{"esc", "escape", "stop"}},
		{ID: "shift_tab", Label: "S-Tab", Description: "切思考强度", Group: "primary", TmuxKeys: []string{"BTab"}, Aliases: []string{"shift-tab", "shift+tab", "s-tab", "btab", "thinking"}},
		{ID: "ctrl_o", Label: "Ctrl+O", Description: "展开/折叠工具", Group: "primary", TmuxKeys: []string{"C-o"}, Aliases: []string{"ctrl-o", "ctrl+o", "c-o", "tools"}},
		{ID: "ctrl_c", Label: "Ctrl+C", Description: "清空/退出", Group: "primary", TmuxKeys: []string{"C-c"}, Aliases: []string{"ctrl-c", "ctrl+c", "c-c"}},
	}
	return append(out, provider.CommonNavShortcuts...)
}

func (p *Provider) BuiltinCommands() []protocol.SlashCommand {
	return []protocol.SlashCommand{
		{Cmd: "/compact", Description: "压缩当前上下文，释放窗口空间", Group: "builtin"},
		{Cmd: "/new", Description: "开启新会话，清空当前上下文", Group: "builtin"},
		{Cmd: "/clear", Description: "清空当前对话上下文", Group: "builtin"},
		{Cmd: "/model", Description: "切换模型与服务商", Group: "builtin"},
		{Cmd: "/thinking", Description: "切换思考强度档位", Group: "builtin"},
		{Cmd: "/resume", Description: "打开历史会话选择器", Group: "builtin"},
		{Cmd: "/session", Description: "查看当前会话信息、Token 与费用统计", Group: "builtin"},
		{Cmd: "/name", Description: "为当前会话设置名称", Group: "builtin"},
		{Cmd: "/tree", Description: "浏览与切换会话分支树", Group: "builtin"},
		{Cmd: "/fork", Description: "从历史消息分叉出新会话", Group: "builtin"},
		{Cmd: "/clone", Description: "复制当前分支到新会话", Group: "builtin"},
		{Cmd: "/reload", Description: "热重载扩展、Skills、模板与配置", Group: "builtin"},
		{Cmd: "/settings", Description: "打开 Pi 设置菜单", Group: "builtin"},
		{Cmd: "/scoped-models", Description: "配置 Ctrl+P 轮换模型范围", Group: "builtin"},
		{Cmd: "/mcp", Description: "管理 MCP 服务器连接与状态", Group: "builtin"},
		{Cmd: "/export", Description: "导出当前会话为 HTML/Markdown", Group: "builtin"},
		{Cmd: "/copy", Description: "复制最后一条助手回复", Group: "builtin"},
		{Cmd: "/login", Description: "登录或刷新账号认证", Group: "builtin"},
		{Cmd: "/hotkeys", Description: "查看当前生效的快捷键列表", Group: "builtin"},
		{Cmd: "/help", Description: "查看全部可用命令", Group: "builtin"},
	}
}

// AgentDirFromEnv returns PI_CODING_AGENT_DIR or ~/.pi/agent.
func AgentDirFromEnv(env provider.EnvMap) string {
	home := provider.UserHome(env)
	if custom := strings.TrimSpace(provider.GetEnv(env, "PI_CODING_AGENT_DIR")); custom != "" {
		abs, err := filepath.Abs(provider.ExpandTilde(custom, home))
		if err == nil {
			return abs
		}
		return provider.ExpandTilde(custom, home)
	}
	return filepath.Join(home, ".pi", "agent")
}

// SessionsRoot returns the Pi sessions root obeying strict precedence:
// PI_CODING_AGENT_SESSION_DIR > settings.json sessionDir > <agentDir>/sessions.
func SessionsRoot(env provider.EnvMap) string {
	home := provider.UserHome(env)
	if custom := strings.TrimSpace(provider.GetEnv(env, "PI_CODING_AGENT_SESSION_DIR")); custom != "" {
		abs, err := filepath.Abs(provider.ExpandTilde(custom, home))
		if err == nil {
			return abs
		}
		return provider.ExpandTilde(custom, home)
	}
	agentDir := AgentDirFromEnv(env)
	if doc := provider.LoadJSONObject(filepath.Join(agentDir, "settings.json")); doc != nil {
		if sd, ok := doc["sessionDir"].(string); ok && strings.TrimSpace(sd) != "" {
			abs, err := filepath.Abs(provider.ExpandTilde(sd, home))
			if err == nil {
				return abs
			}
			return provider.ExpandTilde(sd, home)
		}
	}
	return filepath.Join(agentDir, "sessions")
}

// EncodeCwd matches Pi's SessionManager.getDefaultSessionDirPath (`--<path>--`).
func EncodeCwd(cwd string) string {
	resolved, err := filepath.Abs(cwd)
	if err != nil {
		resolved = cwd
	}
	stripped := piLeadingSlashRe.ReplaceAllString(resolved, "")
	return "--" + piPathSepRe.ReplaceAllString(stripped, "-") + "--"
}

// AgentDirFromTranscript walks up to 4 levels to find the parent of `sessions/`.
func AgentDirFromTranscript(transcriptPath string) string {
	if strings.TrimSpace(transcriptPath) == "" {
		return ""
	}
	abs, err := filepath.Abs(transcriptPath)
	if err != nil {
		abs = transcriptPath
	}
	cur := filepath.Dir(abs)
	for i := 0; i < 4; i++ {
		if filepath.Base(cur) == "sessions" {
			return filepath.Dir(cur)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
	return ""
}

func (p *Provider) DiscoverCommands(cwd, transcriptPath string, env provider.EnvMap) []protocol.SlashCommand {
	agentDir := AgentDirFromTranscript(transcriptPath)
	if agentDir == "" {
		agentDir = AgentDirFromEnv(env)
	}
	home := provider.UserHome(env)
	seen := make(map[string]struct{})
	var out []protocol.SlashCommand

	scanPrompts := func(root string) {
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".md") || e.IsDir() {
				continue
			}
			stem := strings.TrimSpace(strings.TrimSuffix(e.Name(), ".md"))
			if stem == "" || strings.EqualFold(stem, "readme") {
				continue
			}
			cmd := "/" + stem
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			meta := provider.ExtractFrontmatter(filepath.Join(root, e.Name()))
			desc := meta.Description
			if desc == "" {
				desc = meta.FirstBodyLine
			}
			if desc == "" {
				desc = "Pi Prompt 模板"
			}
			out = append(out, protocol.SlashCommand{Cmd: cmd, Description: desc, Group: "prompt"})
		}
	}

	scanSkills := func(root string) {
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			sf := filepath.Join(root, e.Name(), "SKILL.md")
			if !fileExists(sf) {
				continue
			}
			meta := provider.ExtractFrontmatter(sf)
			name := strings.TrimSpace(meta.Name)
			if name == "" {
				name = e.Name()
			}
			cmd := "/skill:" + name
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			desc := meta.Description
			if desc == "" {
				desc = "Pi Skill 快捷命令"
			}
			out = append(out, protocol.SlashCommand{Cmd: cmd, Description: desc, Group: "skill"})
		}
	}

	if strings.TrimSpace(cwd) != "" {
		scanPrompts(filepath.Join(cwd, ".pi", "prompts"))
		scanSkills(filepath.Join(cwd, ".pi", "skills"))
		scanSkills(filepath.Join(cwd, ".agents", "skills"))
	}
	scanPrompts(filepath.Join(agentDir, "prompts"))
	scanSkills(filepath.Join(agentDir, "skills"))
	scanSkills(filepath.Join(home, ".agents", "skills"))
	return out
}

func isNonInteractivePiArgs(args string) bool {
	if args == "" {
		return false
	}
	return piRPCEentryRe.MatchString(args) || piNonInterFlagsRe.MatchString(args) || piMgmtSubcmdRe.MatchString(args)
}

func (p *Provider) Detect(ctx provider.DetectContext) *provider.DetectResult {
	if len(ctx.ProcessTree) == 0 {
		return provider.DetectForegroundAgent(ctx, piSig)
	}
	filtered := make([]proc.ProcNode, 0, len(ctx.ProcessTree))
	for _, n := range ctx.ProcessTree {
		looksLikePi := piSig.Comm.MatchString(n.Comm) || piSig.Args.MatchString(n.Args)
		if !looksLikePi || !isNonInteractivePiArgs(n.Args) {
			filtered = append(filtered, n)
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	c2 := ctx
	c2.ProcessTree = filtered
	return provider.DetectForegroundAgent(c2, piSig)
}

func (p *Provider) FormatInput(text string, _ bool, _ provider.EnvMap) provider.FormattedInput {
	normalized := strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), " \t\r\n")
	keys := normalized
	if keys == "" {
		keys = text
	}
	heavy := strings.Contains(keys, "\n") || len(keys) > 400
	delay := 150
	if heavy {
		delay = 400
	}
	return provider.FormattedInput{Keys: keys, Enter: true, EnterDelayMs: delay}
}

func (p *Provider) SendNowCapability(_ provider.EnvMap) provider.SendNowInfo {
	return provider.SendNowInfo{SupportsTrigger: false, Label: "立即发送"}
}

func (p *Provider) DismissQuestionEscCount(_ int) int { return 1 }

// ComputeSupportedThinkingLevels mirrors @earendil-works/pi-ai thinkingLevelMap semantics,
// distinguishing absent map keys from explicit JSON `null` (nil *string).
func ComputeSupportedThinkingLevels(reasoning bool, levelMap map[string]*string) []string {
	if !reasoning {
		return []string{}
	}
	if levelMap == nil {
		return slices.Clone(validPiThinkingLevels)
	}
	out := make([]string, 0, len(validPiThinkingLevels))
	for _, lvl := range validPiThinkingLevels {
		val, present := levelMap[lvl]
		if present && val == nil {
			continue // Explicit JSON null disables this level.
		}
		if lvl == "xhigh" || lvl == "max" {
			if present && val != nil {
				out = append(out, lvl)
			}
			continue
		}
		out = append(out, lvl)
	}
	return out
}

type rawPiModel struct {
	Provider string
	ModelID  string
	Context  string
	Thinking bool
}

// ParsePiListModelsOutput parses `pi --offline --list-models` tabular stdout.
func ParsePiListModelsOutput(raw string) []rawPiModel {
	clean := piAnsiRe.ReplaceAllString(raw, "")
	seen := make(map[string]struct{})
	var out []rawPiModel
	for _, line := range strings.Split(clean, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		cols := piColSplitRe.Split(trimmed, -1)
		if len(cols) < 2 {
			continue
		}
		prov := strings.TrimSpace(cols[0])
		mod := strings.TrimSpace(cols[1])
		if strings.EqualFold(prov, "provider") && strings.EqualFold(mod, "model") {
			continue
		}
		if strings.HasPrefix(prov, "-") || strings.Contains(prov, " ") {
			continue
		}
		key := strings.ToLower(prov) + "/" + strings.ToLower(mod)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		ctxStr := ""
		if len(cols) >= 3 {
			ctxStr = strings.TrimSpace(cols[2])
		}
		thinking := true
		if len(cols) >= 5 && strings.TrimSpace(cols[4]) != "" {
			low := strings.ToLower(strings.TrimSpace(cols[4]))
			thinking = low == "yes" || low == "true"
		}
		out = append(out, rawPiModel{Provider: prov, ModelID: mod, Context: ctxStr, Thinking: thinking})
	}
	return out
}

type piModelMeta struct {
	Name             string
	Reasoning        *bool
	ThinkingLevelMap map[string]*string
}

func readPiModelsMeta(agentDir string) map[string]piModelMeta {
	meta := make(map[string]piModelMeta)
	mergeFile := func(path string, isModelsJSON bool) {
		doc := provider.LoadJSONObject(path)
		if doc == nil {
			return
		}
		var provMap map[string]any
		if isModelsJSON {
			provMap, _ = doc["providers"].(map[string]any)
		} else {
			provMap = doc
		}
		for provName, rawProv := range provMap {
			pObj, ok := rawProv.(map[string]any)
			if !ok {
				continue
			}
			if arr, ok := pObj["models"].([]any); ok {
				for _, item := range arr {
					mObj, ok := item.(map[string]any)
					if !ok {
						continue
					}
					id := strField(mObj, "id")
					if id == "" {
						continue
					}
					key := strings.ToLower(provName + "/" + id)
					cur := meta[key]
					if n := strField(mObj, "name"); n != "" {
						cur.Name = n
					}
					if b, ok := mObj["reasoning"].(bool); ok {
						cur.Reasoning = &b
					}
					if tm := parseThinkingMap(mObj["thinkingLevelMap"]); tm != nil {
						if cur.ThinkingLevelMap == nil {
							cur.ThinkingLevelMap = make(map[string]*string)
						}
						for k, v := range tm {
							cur.ThinkingLevelMap[k] = v
						}
					}
					meta[key] = cur
				}
			}
		}
	}
	mergeFile(filepath.Join(agentDir, "models-store.json"), false)
	mergeFile(filepath.Join(agentDir, "models.json"), true)
	return meta
}

func parseThinkingMap(raw any) map[string]*string {
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]*string)
	for k, v := range obj {
		lk := strings.ToLower(strings.TrimSpace(k))
		if !slices.Contains(validPiThinkingLevels, lk) {
			continue
		}
		if v == nil {
			out[lk] = nil
		} else if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			cp := strings.TrimSpace(s)
			out[lk] = &cp
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (p *Provider) fetchCatalog(ctx context.Context, env provider.EnvMap, agentDir string) []provider.ModelFamilyOption {
	p.mu.Lock()
	if entry, ok := p.catalogByDir[agentDir]; ok && time.Since(entry.at) < p.catalogTTL && len(entry.families) > 0 {
		fams := entry.families
		p.mu.Unlock()
		return fams
	}
	p.mu.Unlock()

	runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "pi", "--offline", "--list-models")
	cmd.Env = append(os.Environ(), "PI_CODING_AGENT_DIR="+agentDir)
	out, err := cmd.Output()

	var families []provider.ModelFamilyOption
	if err == nil {
		parsed := ParsePiListModelsOutput(string(out))
		metaMap := readPiModelsMeta(agentDir)
		dupCount := make(map[string]int)
		for _, item := range parsed {
			dupCount[strings.ToLower(item.ModelID)]++
		}
		for _, item := range parsed {
			fullID := item.Provider + "/" + item.ModelID
			m := metaMap[strings.ToLower(fullID)]
			reasoning := item.Thinking
			if m.Reasoning != nil {
				reasoning = *m.Reasoning
			}
			efforts := ComputeSupportedThinkingLevels(reasoning, m.ThinkingLevelMap)
			defEff := ""
			if len(efforts) > 0 {
				if slices.Contains(efforts, "high") {
					defEff = "high"
				} else if slices.Contains(efforts, "medium") {
					defEff = "medium"
				} else {
					defEff = efforts[0]
				}
			}
			lbl := m.Name
			if lbl == "" {
				if dupCount[strings.ToLower(item.ModelID)] > 1 {
					lbl = fmt.Sprintf("%s (%s)", item.ModelID, item.Provider)
				} else {
					lbl = item.ModelID
				}
			}
			descParts := []string{item.Provider}
			if item.Context != "" {
				descParts = append(descParts, item.Context)
			}
			if len(efforts) == 0 {
				descParts = append(descParts, "非思考模型")
			}
			families = append(families, provider.ModelFamilyOption{
				ID:            fullID,
				Label:         lbl,
				Description:   provider.ClipLine(strings.Join(descParts, " · "), 100),
				Efforts:       efforts,
				DefaultEffort: defEff,
			})
		}
	}

	if len(families) > 0 {
		p.mu.Lock()
		p.catalogByDir[agentDir] = piCatalogCacheEntry{families: families, at: time.Now()}
		p.mu.Unlock()
		return families
	}

	p.mu.Lock()
	stale := p.catalogByDir[agentDir].families
	p.mu.Unlock()
	if len(stale) > 0 {
		return stale
	}

	// Fallback to settings.json defaultProvider/defaultModel.
	if doc := provider.LoadJSONObject(filepath.Join(agentDir, "settings.json")); doc != nil {
		dp := strField(doc, "defaultProvider")
		dm := strField(doc, "defaultModel")
		if dp != "" && dm != "" {
			return []provider.ModelFamilyOption{{
				ID:            dp + "/" + dm,
				Label:         dm,
				Description:   dp + " · settings.json 默认模型",
				Efforts:       slices.Clone(validPiThinkingLevels),
				DefaultEffort: orDefault(strField(doc, "defaultThinkingLevel"), "medium"),
			}}
		}
	}
	return nil
}

func (p *Provider) WarmModelCatalog(env provider.EnvMap) {
	go func() {
		_, _ = p.InspectModelState(context.Background(), "", "", "", env)
	}()
}

func (p *Provider) InspectModelState(ctx context.Context, _, screenTail, transcriptPath string, env provider.EnvMap) (provider.ModelStateSnapshot, error) {
	agentDir := AgentDirFromTranscript(transcriptPath)
	if agentDir == "" {
		agentDir = AgentDirFromEnv(env)
	}
	families := p.fetchCatalog(ctx, env, agentDir)
	snap := provider.ModelStateSnapshot{
		Models:              families,
		AvailableEfforts:    slices.Clone(validPiThinkingLevels),
		SupportsModelSwitch: len(families) > 0,
	}

	clean := piAnsiRe.ReplaceAllString(screenTail, "")
	lines := strings.Split(clean, "\n")
	var foundProv, foundMod, foundEff string
	checked := 0
	for i := len(lines) - 1; i >= 0 && checked < 16; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		checked++
		if foundEff == "" {
			if m := piThinkingToastRe.FindStringSubmatch(l); len(m) == 2 {
				foundEff = strings.ToLower(m[1])
			}
		}
		if foundMod == "" {
			if m := piModelToastRe.FindStringSubmatch(l); len(m) == 2 {
				tok := m[1]
				if idx := strings.IndexByte(tok, '/'); idx > 0 {
					foundProv, foundMod = tok[:idx], tok[idx+1:]
				} else {
					foundMod = tok
				}
			} else if m := piFooterReasonRe.FindStringSubmatch(l); len(m) == 4 && !strings.EqualFold(m[2], "no-model") {
				foundProv, foundMod = m[1], m[2]
				if foundEff == "" {
					foundEff = strings.ToLower(m[3])
				}
			} else if strings.Contains(l, "%/") {
				if m := piFooterNonReasonRe.FindStringSubmatch(l); len(m) == 3 && !strings.EqualFold(m[2], "no-model") {
					foundProv, foundMod = m[1], m[2]
				}
			}
		}
		if foundMod != "" && foundEff != "" {
			break
		}
	}

	if foundMod != "" {
		if foundProv != "" {
			snap.CurrentModelID = foundProv + "/" + foundMod
		} else {
			snap.CurrentModelID = foundMod
		}
	}
	snap.CurrentEffort = foundEff

	for _, f := range families {
		bareID := f.ID
		if idx := strings.IndexByte(bareID, '/'); idx > 0 {
			bareID = bareID[idx+1:]
		}
		if strings.EqualFold(f.ID, snap.CurrentModelID) || strings.EqualFold(bareID, foundMod) || strings.EqualFold(f.Label, foundMod) {
			snap.CurrentFamilyID = f.ID
			snap.CurrentModelID = f.ID
			snap.CurrentModelLabel = f.Label
			snap.AvailableEfforts = f.Efforts
			break
		}
	}
	if snap.CurrentModelLabel == "" {
		snap.CurrentModelLabel = snap.CurrentModelID
	}
	snap.SupportsEffortSwitch = len(snap.AvailableEfforts) > 0
	return snap, nil
}

// BuildSwitchModelCommand returns `/model <provider/id>` and NEVER appends `:thinking`.
func (p *Provider) BuildSwitchModelCommand(family provider.ModelFamilyOption, _ string) string {
	id := strings.TrimSpace(family.ID)
	if id == "" {
		return ""
	}
	return "/model " + id
}

func (p *Provider) BuildSwitchEffortCommand(effort string) string {
	clean := strings.ToLower(strings.TrimSpace(effort))
	if slices.Contains(validPiThinkingLevels, clean) {
		return "/thinking " + clean
	}
	return ""
}

// InstallHook installs the managed HMAC extension at <piAgentDir>/extensions/siligod.ts.
func (p *Provider) InstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	target := filepath.Join(AgentDirFromEnv(ctx.Env), "extensions", "siligod.ts")
	rendered := renderPiExtensionSource()
	if raw, err := os.ReadFile(target); err == nil {
		if string(raw) == rendered {
			return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "unchanged"}}
		}
		if !strings.Contains(string(raw), ExtensionMarker) {
			return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: "file not managed by siligod"}}
		}
		if err := os.WriteFile(target, []byte(rendered), 0o644); err != nil {
			return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: err.Error()}}
		}
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "updated", Note: "运行中的 Pi 可执行 /reload 立即生效"}}
	} else if !os.IsNotExist(err) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: err.Error()}}
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: err.Error()}}
	}
	if err := os.WriteFile(target, []byte(rendered), 0o644); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: err.Error()}}
	}
	return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "created", Note: "运行中的 Pi 可执行 /reload 立即生效"}}
}

// UninstallHook removes <piAgentDir>/extensions/siligod.ts only if it carries ExtensionMarker.
func (p *Provider) UninstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	target := filepath.Join(AgentDirFromEnv(ctx.Env), "extensions", "siligod.ts")
	raw, err := os.ReadFile(target)
	if os.IsNotExist(err) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "unchanged"}}
	}
	if err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: err.Error()}}
	}
	if !strings.Contains(string(raw), ExtensionMarker) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: "file not managed by siligod"}}
	}
	if err := os.Remove(target); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "skipped", Note: err.Error()}}
	}
	return []provider.HookInstallReport{{ProviderID: protocol.ProviderPi, Path: target, Action: "removed"}}
}

func renderPiExtensionSource() string {
	return ExtensionMarker + `
import { createHmac } from "node:crypto";
import { mkdirSync, readFileSync, unlinkSync, writeFileSync } from "node:fs";
import { request } from "node:http";
import { homedir } from "node:os";
import { join } from "node:path";

const QUESTION_TOOLS = new Set(["ask_user_question", "AskUserQuestion", "ask_question", "ask_user"]);

function siligodHome(): string {
  if (process.env.SILIGOD_HOME?.trim()) return process.env.SILIGOD_HOME.trim();
  const xdg = process.env.XDG_CONFIG_HOME?.trim() || join(homedir(), ".config");
  return join(xdg, "siligod");
}

function readConfig() {
  const host = process.env.SILIGOD_HOOK_HOST?.trim() || "127.0.0.1";
  const port = Number(process.env.SILIGOD_HOOK_PORT || "7392");
  const secret = process.env.SILIGOD_HOOK_SECRET?.trim() || "";
  return { host, port, secret };
}

function readSelfProcStart(): string | undefined {
  if (process.platform !== "linux") return undefined;
  try {
    const raw = readFileSync("/proc/self/stat", "utf8");
    const rp = raw.lastIndexOf(")");
    if (rp < 0) return undefined;
    return raw.slice(rp + 2).trim().split(/\s+/)[19];
  } catch {
    return undefined;
  }
}

function writePidPointer(ctx: any) {
  try {
    const dir = join(siligodHome(), "pi-sessions");
    mkdirSync(dir, { recursive: true });
    const sessionId = ctx?.sessionManager?.getSessionId?.() || process.env.PI_SESSION_ID;
    const transcriptPath = ctx?.sessionManager?.getSessionFile?.() || process.env.PI_SESSION_FILE;
    writeFileSync(
      join(dir, String(process.pid) + ".json"),
      JSON.stringify({
        pid: process.pid,
        paneId: process.env.TMUX_PANE,
        sessionId,
        transcriptPath,
        cwd: ctx?.cwd || process.cwd(),
        procStart: readSelfProcStart(),
        updatedAt: new Date().toISOString(),
      }),
      "utf8",
    );
  } catch {}
}

function removePidPointer() {
  try {
    unlinkSync(join(siligodHome(), "pi-sessions", String(process.pid) + ".json"));
  } catch {}
}

function postHook(payload: Record<string, unknown>, timeoutMs = 2500): Promise<void> {
  const cfg = readConfig();
  if (!cfg.secret) return Promise.resolve();
  const body = JSON.stringify(payload);
  const ts = String(Math.floor(Date.now() / 1000));
  const sig = "sha256=" + createHmac("sha256", cfg.secret).update(ts + ":" + body).digest("hex");
  return new Promise((resolve) => {
    const req = request(
      {
        host: cfg.host,
        port: cfg.port,
        path: "/internal/hook",
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Content-Length": Buffer.byteLength(body),
          "X-SiliGo-Timestamp": ts,
          "X-SiliGo-Signature": sig,
          "X-SiliGo-Provider": "pi",
        },
        timeout: timeoutMs,
      },
      (res) => {
        res.resume();
        res.on("end", resolve);
      },
    );
    req.on("error", () => resolve());
    req.on("timeout", () => {
      req.destroy();
      resolve();
    });
    req.end(body);
  });
}

function isInteractiveTui(ctx: any): boolean {
  if (typeof ctx?.mode === "string") return ctx.mode === "tui";
  if (typeof ctx?.hasUI === "boolean") return ctx.hasUI;
  return true;
}

export default function siligodPiExtension(pi: any) {
  const basePayload = (ctx: any, extra: Record<string, unknown>) => ({
    provider: "pi",
    paneId: process.env.TMUX_PANE,
    session_id: ctx?.sessionManager?.getSessionId?.() || process.env.PI_SESSION_ID,
    transcript_path: ctx?.sessionManager?.getSessionFile?.() || process.env.PI_SESSION_FILE,
    cwd: ctx?.cwd || process.cwd(),
    ...extra,
  });

  pi.on("session_start", (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx)) return;
    writePidPointer(ctx);
    void postHook(basePayload(ctx, { hook_event_name: "session_start", reason: event?.reason }));
  });
  pi.on("before_agent_start", (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx) || event?.messageType === "custom") return;
    writePidPointer(ctx);
    void postHook(basePayload(ctx, { hook_event_name: "user_prompt" }));
  });
  pi.on("tool_call", (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx) || !QUESTION_TOOLS.has(event?.toolName)) return;
    void postHook(basePayload(ctx, { hook_event_name: "tool_call", tool_name: event.toolName, tool_input: event.input }));
  });
  pi.on("tool_execution_end", (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx) || event?.parentToolCallId) return;
    void postHook(basePayload(ctx, { hook_event_name: "tool_execution_end", tool_name: event?.toolName, is_error: event?.isError === true }));
  });
  pi.on("agent_settled", (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx)) return;
    void postHook(basePayload(ctx, { hook_event_name: "agent_settled", aborted: event?.aborted === true }));
  });
  pi.on("ui_prompt_start", (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx)) return;
    void postHook(basePayload(ctx, { hook_event_name: "ui_prompt_start", kind: event?.kind, title: event?.title }));
  });
  pi.on("session_shutdown", async (event: any, ctx: any) => {
    if (!isInteractiveTui(ctx)) return;
    if (!event?.reason || event.reason === "quit") removePidPointer();
    await postHook(basePayload(ctx, { hook_event_name: "session_shutdown", reason: event?.reason }), 1500);
  });
}
`
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
