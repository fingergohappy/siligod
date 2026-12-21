package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/usage"
)

var (
	claudeSig = provider.DetectSignature{
		ProviderID: protocol.ProviderClaude,
		Label:      "Claude Code",
		Comm:       regexp.MustCompile(`(?i)^claude$`),
		Args:       regexp.MustCompile(`(?i)(?:^|[/\s])claude(?:\s|$)|@anthropic-ai/claude-code`),
	}
	claudeDirPattern  = regexp.MustCompile(`^\.claude-[^/]+$`)
	claudeEfforts     = []string{"low", "medium", "high", "xhigh", "max"}
	claudeHaikuEffort = []string{"low", "medium", "high"}
	claudeValidEffort = []string{"low", "medium", "high", "xhigh", "max", "auto"}
	claudeObserveEvs  = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "StopFailure", "SessionEnd"}
	ourClaudeHookRe   = regexp.MustCompile(`siligod(?:-hook\.sh|\s+hook)['"]?\s+--provider\s+claude(?:\s|$)`)
	claudeStatusSegRe = regexp.MustCompile(`(?i)^(?:Claude\s+)?([a-z][a-z0-9]*)(?:\s+\d+(?:\.\d+)*)?(?:\s*\([^)]*\))?(?:\s*/\s*(low|medium|high|xhigh|max|auto))?$`)
	claudeBannerRe    = regexp.MustCompile(`(?i)(?:Claude\s+)?([a-z][a-z0-9]*)(?:\s+\d+(?:\.\d+)*)?(?:\s*\([^)]*\))?\s+with\s+(low|medium|high|xhigh|max|auto)\s+effort`)
	claudeModelKeyRe  = regexp.MustCompile(`(?i)^claude-([a-z]+)-(\d+)(?:-(\d+))?`)
	claudeTransModRe  = regexp.MustCompile(`(?i)"model"\s*:\s*"(claude-[^"]+)"`)
	claudeAnsiRe      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// Provider implements provider.AgentProvider for Anthropic Claude Code.
type Provider struct{}

// New creates a Claude Code AgentProvider.
func New() *Provider { return &Provider{} }

func (p *Provider) ID() protocol.ProviderID { return protocol.ProviderClaude }
func (p *Provider) DisplayName() string     { return "Claude Code" }

func (p *Provider) Shortcuts() []provider.Shortcut {
	out := []provider.Shortcut{
		{ID: "esc", Label: "Esc", Description: "中断生成", Group: "primary", TmuxKeys: []string{"Escape"}, Aliases: []string{"esc", "escape", "stop"}},
		{ID: "shift_tab", Label: "S-Tab", Description: "切权限模式", Group: "primary", TmuxKeys: []string{"BTab"}, Aliases: []string{"shift-tab", "shift+tab", "s-tab", "btab", "mode"}},
		{ID: "ctrl_o", Label: "Ctrl+O", Description: "展开详情", Group: "primary", TmuxKeys: []string{"C-o"}, Aliases: []string{"ctrl-o", "ctrl+o", "c-o"}},
		{ID: "ctrl_c", Label: "Ctrl+C", Description: "强制中断", Group: "primary", TmuxKeys: []string{"C-c"}, Aliases: []string{"ctrl-c", "ctrl+c", "c-c"}},
	}
	return append(out, provider.CommonNavShortcuts...)
}

func (p *Provider) BuiltinCommands() []protocol.SlashCommand {
	return []protocol.SlashCommand{
		{Cmd: "/compact", Description: "压缩上下文，释放窗口空间", Group: "builtin"},
		{Cmd: "/clear", Description: "清空当前会话，重开干净上下文", Group: "builtin"},
		{Cmd: "/new", Description: "开启新会话，清空上下文", Group: "builtin"},
		{Cmd: "/model", Description: "切换模型与推理档位", Group: "builtin"},
		{Cmd: "/effort", Description: "调整思考强度档位", Group: "builtin"},
		{Cmd: "/plan", Description: "切换规划模式", Group: "builtin"},
		{Cmd: "/btw", Description: "发起旁白追问，不打断主线", Group: "builtin"},
		{Cmd: "/context", Description: "查看当前上下文各部分占用", Group: "builtin"},
		{Cmd: "/cost", Description: "查看本会话 Token 消耗与费用", Group: "builtin"},
		{Cmd: "/review", Description: "审查当前代码变更", Group: "builtin"},
		{Cmd: "/diff", Description: "查看当前代码 Git Diff", Group: "builtin"},
		{Cmd: "/rewind", Description: "回退到上一个检查点", Group: "builtin"},
		{Cmd: "/usage", Description: "查看账号额度使用情况", Group: "builtin"},
		{Cmd: "/status", Description: "查看当前会话与配置状态", Group: "builtin"},
		{Cmd: "/mcp", Description: "查看与管理 MCP 服务器", Group: "builtin"},
		{Cmd: "/skills", Description: "查看已加载的 Skills 列表", Group: "builtin"},
		{Cmd: "/fast", Description: "切换 Fast 极速输出模式", Group: "builtin"},
		{Cmd: "/permissions", Description: "查看与调整工具权限策略", Group: "builtin"},
		{Cmd: "/memory", Description: "查看或管理记忆文件", Group: "builtin"},
		{Cmd: "/resume", Description: "恢复历史会话", Group: "builtin"},
		{Cmd: "/config", Description: "打开 Claude Code 设置", Group: "builtin"},
		{Cmd: "/init", Description: "生成或更新 CLAUDE.md", Group: "builtin"},
		{Cmd: "/export", Description: "导出当前会话记录", Group: "builtin"},
		{Cmd: "/doctor", Description: "诊断 Claude Code 运行环境", Group: "builtin"},
		{Cmd: "/help", Description: "查看全部可用斜杠命令", Group: "builtin"},
	}
}

// ConfigDirFromEnv returns CLAUDE_CONFIG_DIR or ~/.claude.
func ConfigDirFromEnv(env provider.EnvMap) string {
	home := provider.UserHome(env)
	if custom := strings.TrimSpace(provider.GetEnv(env, "CLAUDE_CONFIG_DIR")); custom != "" {
		abs, err := filepath.Abs(provider.ExpandTilde(custom, home))
		if err == nil {
			return abs
		}
		return provider.ExpandTilde(custom, home)
	}
	return filepath.Join(home, ".claude")
}

// ResolveConfigDirs discovers all active Claude config directories (~/.claude, CLAUDE_CONFIG_DIR, ~/.claude-*).
func ResolveConfigDirs(env provider.EnvMap) []string {
	home := provider.UserHome(env)
	seen := make(map[string]struct{})
	var out []string
	add := func(dir string) {
		abs, err := filepath.Abs(dir)
		if err == nil {
			dir = abs
		}
		id := dir
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			id = real
		}
		if _, dup := seen[id]; dup {
			return
		}
		seen[id] = struct{}{}
		out = append(out, dir)
	}

	if override := strings.TrimSpace(provider.GetEnv(env, "SILIGOD_CLAUDE_DIRS")); override != "" {
		for _, part := range strings.FieldsFunc(override, func(r rune) bool { return r == ':' || r == ',' }) {
			if p := strings.TrimSpace(part); p != "" {
				add(provider.ExpandTilde(p, home))
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	add(filepath.Join(home, ".claude"))
	if custom := strings.TrimSpace(provider.GetEnv(env, "CLAUDE_CONFIG_DIR")); custom != "" {
		add(provider.ExpandTilde(custom, home))
	}
	if entries, err := os.ReadDir(home); err == nil {
		var names []string
		for _, e := range entries {
			if claudeDirPattern.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			full := filepath.Join(home, name)
			info, err := os.Stat(full)
			if err != nil || !info.IsDir() {
				continue
			}
			if fileExists(filepath.Join(full, "settings.json")) || fileExists(filepath.Join(full, ".claude.json")) {
				add(full)
			}
		}
	}
	return out
}

// ConfigDirFromTranscript walks up from a transcript path to find its parent config directory.
func ConfigDirFromTranscript(transcriptPath string) string {
	if strings.TrimSpace(transcriptPath) == "" {
		return ""
	}
	abs, err := filepath.Abs(transcriptPath)
	if err != nil {
		abs = transcriptPath
	}
	cur := filepath.Dir(abs)
	for i := 0; i < 6; i++ {
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		if filepath.Base(parent) == "projects" {
			return filepath.Dir(parent)
		}
		cur = parent
	}
	return ""
}

func (p *Provider) DiscoverCommands(cwd, transcriptPath string, env provider.EnvMap) []protocol.SlashCommand {
	cfgDir := ConfigDirFromTranscript(transcriptPath)
	if cfgDir == "" {
		cfgDir = ConfigDirFromEnv(env)
	}
	seen := make(map[string]struct{})
	var out []protocol.SlashCommand

	var scanCmds func(root string, prefix []string, depth int)
	scanCmds = func(root string, prefix []string, depth int) {
		if depth > 3 {
			return
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			full := filepath.Join(root, e.Name())
			if e.IsDir() {
				scanCmds(full, append(slices.Clone(prefix), e.Name()), depth+1)
				continue
			}
			if !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			stem := strings.TrimSuffix(e.Name(), ".md")
			if strings.EqualFold(stem, "readme") {
				continue
			}
			cmd := "/" + strings.Join(append(slices.Clone(prefix), stem), ":")
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			meta := provider.ExtractFrontmatter(full)
			desc := meta.Description
			if desc == "" {
				desc = "自定义命令"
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
			cmd := "/" + e.Name()
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			meta := provider.ExtractFrontmatter(sf)
			desc := meta.Description
			if desc == "" {
				desc = "Skill 快捷命令"
			}
			out = append(out, protocol.SlashCommand{Cmd: cmd, Description: desc, Group: "skill"})
		}
	}

	if strings.TrimSpace(cwd) != "" {
		scanCmds(filepath.Join(cwd, ".claude", "commands"), nil, 0)
		scanSkills(filepath.Join(cwd, ".claude", "skills"))
	}
	scanCmds(filepath.Join(cfgDir, "commands"), nil, 0)
	scanSkills(filepath.Join(cfgDir, "skills"))
	return out
}

func (p *Provider) Detect(ctx provider.DetectContext) *provider.DetectResult {
	return provider.DetectForegroundAgent(ctx, claudeSig)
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
func (p *Provider) WarmModelCatalog(_ provider.EnvMap) {}

func stripOurClaudeHooks(hooks map[string]any) map[string]any {
	next := make(map[string]any)
	for event, rawGroups := range hooks {
		groups, ok := rawGroups.([]any)
		if !ok {
			next[event] = rawGroups
			continue
		}
		keptGroups := make([]any, 0, len(groups))
		for _, g := range groups {
			gObj, ok := g.(map[string]any)
			if !ok {
				keptGroups = append(keptGroups, g)
				continue
			}
			hList, ok := gObj["hooks"].([]any)
			if !ok {
				keptGroups = append(keptGroups, g)
				continue
			}
			rest := make([]any, 0, len(hList))
			for _, h := range hList {
				if hObj, ok := h.(map[string]any); ok {
					if cmd, ok := hObj["command"].(string); ok && ourClaudeHookRe.MatchString(cmd) {
						continue
					}
				}
				rest = append(rest, h)
			}
			if len(rest) > 0 {
				cloned := make(map[string]any, len(gObj))
				for k, v := range gObj {
					cloned[k] = v
				}
				cloned["hooks"] = rest
				keptGroups = append(keptGroups, cloned)
			}
		}
		if len(keptGroups) > 0 {
			next[event] = keptGroups
		}
	}
	return next
}

func (p *Provider) InstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	dirs := ResolveConfigDirs(ctx.Env)
	cmd := provider.FormatHookCommand(ctx.HookScriptPath, string(protocol.ProviderClaude))
	reports := make([]provider.HookInstallReport, 0, len(dirs))

	for _, dir := range dirs {
		target := filepath.Join(dir, "settings.json")
		existed := fileExists(target)
		doc := provider.LoadJSONObject(target)
		if doc == nil {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "skipped", Note: "invalid JSON"})
			continue
		}
		current := map[string]any{}
		if rawHooks, ok := doc["hooks"]; ok && rawHooks != nil {
			hMap, ok := rawHooks.(map[string]any)
			if !ok {
				reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "skipped", Note: "hooks is not an object"})
				continue
			}
			current = hMap
		}

		next := stripOurClaudeHooks(current)
		for _, ev := range claudeObserveEvs {
			group := map[string]any{
				"hooks": []any{map[string]any{"type": "command", "command": cmd, "timeout": 5}},
			}
			if ev == "PreToolUse" {
				group["matcher"] = "AskUserQuestion"
			}
			var existing []any
			if curList, ok := next[ev].([]any); ok {
				existing = curList
			}
			next[ev] = append(existing, group)
		}

		beforeRaw, _ := json.Marshal(current)
		afterRaw, _ := json.Marshal(next)
		if string(beforeRaw) == string(afterRaw) {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "unchanged"})
			continue
		}
		doc["hooks"] = next
		if err := provider.BackupAndWriteJSON(target, doc); err != nil {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "skipped", Note: err.Error()})
			continue
		}
		act := "created"
		if existed {
			act = "updated"
		}
		reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: act})
	}
	return reports
}

func (p *Provider) UninstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	dirs := ResolveConfigDirs(ctx.Env)
	reports := make([]provider.HookInstallReport, 0, len(dirs))
	for _, dir := range dirs {
		target := filepath.Join(dir, "settings.json")
		if !fileExists(target) {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "unchanged"})
			continue
		}
		doc := provider.LoadJSONObject(target)
		if doc == nil {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "skipped", Note: "invalid JSON"})
			continue
		}
		current, ok := doc["hooks"].(map[string]any)
		if !ok {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "unchanged"})
			continue
		}
		next := stripOurClaudeHooks(current)
		beforeRaw, _ := json.Marshal(current)
		afterRaw, _ := json.Marshal(next)
		if string(beforeRaw) == string(afterRaw) {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "unchanged"})
			continue
		}
		if len(next) > 0 {
			doc["hooks"] = next
		} else {
			delete(doc, "hooks")
		}
		if err := provider.BackupAndWriteJSON(target, doc); err != nil {
			reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "skipped", Note: err.Error()})
			continue
		}
		reports = append(reports, provider.HookInstallReport{ProviderID: protocol.ProviderClaude, Path: target, Action: "removed"})
	}
	return reports
}

type claudeModelCatalogFile struct {
	FetchedAt int64 `json:"fetchedAt"`
	Catalog   struct {
		Config struct {
			Models []claudeCatalogModel `json:"models"`
		} `json:"config"`
	} `json:"catalog"`
}

type claudeCatalogModel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ShortName   string `json:"short_name"`
	Section     string `json:"section"`
	Disabled    *bool  `json:"disabled"`
	Deprecated  *bool  `json:"deprecated"`
	Description string `json:"description"`
	Runtime     struct {
		EffortLevels  []string `json:"effort_levels"`
		DefaultEffort string   `json:"default_effort"`
		Family        string   `json:"family"`
	} `json:"runtime"`
}

func loadClaudeCatalogModels(cfgDir string) []claudeCatalogModel {
	if strings.TrimSpace(cfgDir) == "" {
		return nil
	}
	dir := filepath.Join(cfgDir, "cache", "model-catalog")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type candidate struct {
		fetchedAt int64
		modUnix   int64
		models    []claudeCatalogModel
	}
	var best *candidate
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, "-cc.json") || strings.HasSuffix(name, ".badges.json") {
			continue
		}
		full := filepath.Join(dir, name)
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var doc claudeModelCatalogFile
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		var modUnix int64
		if info, ierr := e.Info(); ierr == nil {
			modUnix = info.ModTime().UnixNano()
		}
		cand := &candidate{
			fetchedAt: doc.FetchedAt,
			modUnix:   modUnix,
			models:    doc.Catalog.Config.Models,
		}
		if best == nil ||
			cand.fetchedAt > best.fetchedAt ||
			(cand.fetchedAt == best.fetchedAt && cand.modUnix > best.modUnix) {
			best = cand
		}
	}
	if best == nil {
		return nil
	}
	out := make([]claudeCatalogModel, 0, len(best.models))
	for _, m := range best.models {
		if m.Section != "main" {
			continue
		}
		if m.Disabled != nil && *m.Disabled {
			continue
		}
		if m.Deprecated != nil && *m.Deprecated {
			continue
		}
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		out = append(out, m)
	}
	return out
}

func parseClaudeModelKey(key string) (family string, major, minor int, label string, ok bool) {
	m := claudeModelKeyRe.FindStringSubmatch(strings.TrimSpace(key))
	if len(m) < 3 {
		return "", 0, 0, "", false
	}
	family = strings.ToLower(m[1])
	major, _ = strconv.Atoi(m[2])
	hasMinor := len(m) >= 4 && m[3] != ""
	if hasMinor {
		minor, _ = strconv.Atoi(m[3])
	}
	tier := strings.ToUpper(family[:1]) + family[1:]
	if hasMinor {
		label = "Claude " + tier + " " + m[2] + "." + m[3]
	} else {
		label = "Claude " + tier + " " + m[2]
	}
	return family, major, minor, label, true
}

func prettifyModelKey(key string) string {
	_, _, _, label, ok := parseClaudeModelKey(key)
	if !ok {
		return ""
	}
	return label
}

func buildFamiliesFromCatalog(models []claudeCatalogModel) []provider.ModelFamilyOption {
	if len(models) == 0 {
		return nil
	}
	famCount := make(map[string]int, len(models))
	for _, m := range models {
		fam := strings.ToLower(strings.TrimSpace(m.Runtime.Family))
		if fam != "" {
			famCount[fam]++
		}
	}
	out := make([]provider.ModelFamilyOption, 0, len(models)+1)
	for _, m := range models {
		fam := strings.ToLower(strings.TrimSpace(m.Runtime.Family))
		id := strings.TrimSpace(m.ID)
		if fam != "" && famCount[fam] == 1 {
			id = fam
		}
		name := strings.TrimSpace(m.Name)
		if name == "" {
			name = prettifyModelKey(m.ID)
		}
		if name == "" {
			name = m.ID
		}
		label := name
		if !strings.HasPrefix(strings.ToLower(label), "claude ") {
			label = "Claude " + label
		}
		short := strings.TrimSpace(m.ShortName)
		if short == "" {
			short = name
		}
		desc := strings.TrimSpace(m.Description)
		if desc != "" {
			desc = desc + "（/model " + id + "）"
		} else {
			desc = "/model " + id
		}
		efforts := claudeEfforts
		if len(m.Runtime.EffortLevels) > 0 {
			efforts = slices.Clone(m.Runtime.EffortLevels)
		}
		defEff := strings.ToLower(strings.TrimSpace(m.Runtime.DefaultEffort))
		if defEff == "" {
			defEff = "high"
		}
		out = append(out, provider.ModelFamilyOption{
			ID:            id,
			Label:         label,
			ShortLabel:    short,
			Description:   desc,
			Efforts:       efforts,
			DefaultEffort: defEff,
		})
	}
	out = append(out, provider.ModelFamilyOption{
		ID:            "default",
		Label:         "Default（账号默认）",
		ShortLabel:    "Default",
		Description:   "恢复账号默认模型（/model default）",
		Efforts:       claudeEfforts,
		DefaultEffort: "high",
	})
	return out
}

func buildFamiliesFromSettings(settings map[string]any) []provider.ModelFamilyOption {
	type bestVer struct {
		major int
		minor int
		label string
	}
	best := map[string]bestVer{
		"opus":   {label: "Claude Opus"},
		"sonnet": {label: "Claude Sonnet"},
		"haiku":  {label: "Claude Haiku"},
	}
	if ms, ok := settings["modelSettings"].(map[string]any); ok {
		for k := range ms {
			fam, maj, min, lbl, ok := parseClaudeModelKey(k)
			if !ok {
				continue
			}
			cur, exists := best[fam]
			if !exists || maj > cur.major || (maj == cur.major && min > cur.minor) || (maj == cur.major && min == cur.minor && lbl < cur.label) {
				best[fam] = bestVer{major: maj, minor: min, label: lbl}
			}
		}
	}

	preferred := []string{"opus", "fable", "sonnet", "haiku"}
	seen := make(map[string]bool, len(best))
	order := make([]string, 0, len(best))
	for _, fam := range preferred {
		if _, ok := best[fam]; ok {
			order = append(order, fam)
			seen[fam] = true
		}
	}
	var extras []string
	for fam := range best {
		if !seen[fam] {
			extras = append(extras, fam)
		}
	}
	sort.Strings(extras)
	order = append(order, extras...)

	out := make([]provider.ModelFamilyOption, 0, len(order)+1)
	for _, fam := range order {
		efforts := claudeEfforts
		defEff := "high"
		desc := "/model " + fam
		switch fam {
		case "opus":
			desc = "深度架构与复杂推理（/model opus）"
		case "fable":
			desc = "高难度挑战任务（/model fable）"
		case "sonnet":
			desc = "均衡速度与质量（/model sonnet）"
		case "haiku":
			efforts = claudeHaikuEffort
			defEff = "medium"
			desc = "轻量极速（/model haiku）"
		}
		short := strings.ToUpper(fam[:1]) + fam[1:]
		out = append(out, provider.ModelFamilyOption{
			ID:            fam,
			Label:         best[fam].label,
			ShortLabel:    short,
			Description:   desc,
			Efforts:       efforts,
			DefaultEffort: defEff,
		})
	}
	out = append(out, provider.ModelFamilyOption{
		ID:            "default",
		Label:         "Default（账号默认）",
		ShortLabel:    "Default",
		Description:   "恢复账号默认模型（/model default）",
		Efforts:       claudeEfforts,
		DefaultEffort: "high",
	})
	return out
}

func matchKnownClaudeFamily(token string, families []provider.ModelFamilyOption) string {
	lt := strings.ToLower(strings.TrimSpace(token))
	if lt == "" {
		return ""
	}
	for _, f := range families {
		if f.ID == "default" {
			continue
		}
		if strings.EqualFold(f.ID, lt) || strings.EqualFold(f.ShortLabel, lt) {
			return f.ID
		}
		if strings.HasPrefix(strings.ToLower(f.ID), "claude-"+lt+"-") {
			return f.ID
		}
	}
	return ""
}

func (p *Provider) InspectModelState(_ context.Context, _, screenTail, transcriptPath string, env provider.EnvMap) (provider.ModelStateSnapshot, error) {
	cfgDir := ConfigDirFromTranscript(transcriptPath)
	if cfgDir == "" {
		cfgDir = ConfigDirFromEnv(env)
	}
	settings := provider.LoadJSONObject(filepath.Join(cfgDir, "settings.json"))

	families := buildFamiliesFromCatalog(loadClaudeCatalogModels(cfgDir))
	if len(families) == 0 {
		families = buildFamiliesFromSettings(settings)
	}

	snap := provider.ModelStateSnapshot{
		Models:               families,
		AvailableEfforts:     claudeEfforts,
		SupportsModelSwitch:  true,
		SupportsEffortSwitch: true,
	}

	// 1. Inspect bottom 14 screen lines.
	clean := claudeAnsiRe.ReplaceAllString(screenTail, "")
	lines := strings.Split(clean, "\n")
	checked := 0
	for i := len(lines) - 1; i >= 0 && checked < 14; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		checked++
		if m := claudeBannerRe.FindStringSubmatch(l); len(m) == 3 {
			if famID := matchKnownClaudeFamily(m[1], families); famID != "" {
				snap.CurrentFamilyID = famID
				snap.CurrentEffort = strings.ToLower(m[2])
				break
			}
		}
		for _, seg := range strings.Split(strings.ReplaceAll(l, "│", "|"), "|") {
			seg = strings.TrimSpace(seg)
			if m := claudeStatusSegRe.FindStringSubmatch(seg); len(m) == 3 {
				if famID := matchKnownClaudeFamily(m[1], families); famID != "" {
					snap.CurrentFamilyID = famID
					snap.CurrentModelLabel = strings.TrimSpace(strings.Split(seg, "/")[0])
					if m[2] != "" {
						snap.CurrentEffort = strings.ToLower(m[2])
					}
					break
				}
			}
		}
		if snap.CurrentFamilyID != "" {
			break
		}
	}

	// 2. Fallback to transcript tail & settings.json.
	if snap.CurrentFamilyID == "" && transcriptPath != "" {
		if info, err := os.Stat(transcriptPath); err == nil && info.Size() > 0 {
			if f, err := os.Open(transcriptPath); err == nil {
				start := info.Size() - 65536
				if start < 0 {
					start = 0
				}
				buf := make([]byte, info.Size()-start)
				n, _ := f.ReadAt(buf, start)
				_ = f.Close()
				if ms := claudeTransModRe.FindAllStringSubmatch(string(buf[:n]), -1); len(ms) > 0 {
					snap.CurrentModelID = ms[len(ms)-1][1]
				}
			}
		}
	}
	if snap.CurrentFamilyID == "" && snap.CurrentModelID == "" {
		if m, ok := settings["model"].(string); ok {
			snap.CurrentModelID = strings.TrimSpace(m)
		}
	}
	if snap.CurrentFamilyID == "" && snap.CurrentModelID != "" {
		if fam, _, _, _, ok := parseClaudeModelKey(snap.CurrentModelID); ok {
			snap.CurrentFamilyID = matchKnownClaudeFamily(fam, families)
		}
		if snap.CurrentFamilyID == "" {
			lm := strings.ToLower(snap.CurrentModelID)
			for _, f := range families {
				if f.ID == "default" {
					continue
				}
				if lm == strings.ToLower(f.ID) || strings.Contains(lm, strings.ToLower(f.ID)) {
					snap.CurrentFamilyID = f.ID
					break
				}
			}
		}
	}

	for _, f := range families {
		if f.ID == snap.CurrentFamilyID {
			if snap.CurrentModelLabel == "" {
				snap.CurrentModelLabel = f.Label
			}
			snap.AvailableEfforts = f.Efforts
			break
		}
	}
	if snap.CurrentEffort == "" {
		if e, ok := settings["effortLevel"].(string); ok && slices.Contains(claudeValidEffort, strings.ToLower(e)) {
			snap.CurrentEffort = strings.ToLower(e)
		}
	}
	return snap, nil
}

func (p *Provider) BuildSwitchModelCommand(family provider.ModelFamilyOption, _ string) string {
	id := strings.TrimSpace(family.ID)
	if id == "" {
		return ""
	}
	return "/model " + id
}

func (p *Provider) BuildSwitchEffortCommand(effort string) string {
	clean := strings.ToLower(strings.TrimSpace(effort))
	if slices.Contains(claudeValidEffort, clean) {
		return "/effort " + clean
	}
	return ""
}

// DetectStatusLinePolarity sniffs Claude settings.json statusLine script polarity hints for usage.ParseFromScreen.
func DetectStatusLinePolarity(transcriptPath string, env provider.EnvMap) usage.ParseOptions {
	cfgDir := ConfigDirFromTranscript(transcriptPath)
	if cfgDir == "" {
		cfgDir = ConfigDirFromEnv(env)
	}
	settings := provider.LoadJSONObject(filepath.Join(cfgDir, "settings.json"))
	if settings == nil {
		return usage.ParseOptions{}
	}
	var cmdStr string
	switch v := settings["statusLine"].(type) {
	case string:
		cmdStr = v
	case map[string]any:
		cmdStr, _ = v["command"].(string)
	}
	if strings.TrimSpace(cmdStr) == "" {
		return usage.ParseOptions{}
	}
	return usage.ParseOptions{QuotaPolarity: usage.PolarityUsed, CtxPolarity: usage.PolarityUsed}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
