package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

var (
	codexSig = provider.DetectSignature{
		ProviderID: protocol.ProviderCodex,
		Label:      "Codex",
		Comm:       regexp.MustCompile(`(?i)^codex(?:-(?:linux|darwin|aarch64|x86_64|arm64|macos|cli).*)?$`),
		Args:       regexp.MustCompile(`(?i)(?:^|[/\s])codex(?:\.js)?(?:\s|$)|@openai/codex`),
	}
	validCodexEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"}
	defaultEfforts    = []string{"low", "medium", "high", "xhigh"}
	codexObserveEvs   = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PermissionRequest", "Stop", "Interrupt", "SessionEnd"}
	ourCodexHookRe    = regexp.MustCompile(`siligod(?:-hook\.sh|\s+hook)['"]?\s+--provider\s+codex(?:\s|$)`)
	codexAnsiRe       = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	codexChangedRe    = regexp.MustCompile(`(?i)Model changed to\s+([A-Za-z0-9][A-Za-z0-9 ._-]*?)(?:\s+\(?(none|minimal|low|medium|high|xhigh|max|ultra|persistent)\)?)?(?:\s+for this conversation\.?)?$`)
	codexGenericModRe = regexp.MustCompile(`(?i)^((?:gpt|o[134]|codex)[a-z0-9._-]*(?:\s+[a-z0-9._-]+){0,2}?)(?:\s+(none|minimal|low|medium|high|xhigh|max|ultra|persistent)|\s*/\s*(none|minimal|low|medium|high|xhigh|max|ultra|persistent)|\s*\((none|minimal|low|medium|high|xhigh|max|ultra|persistent)\))?$`)
)

// Provider implements provider.AgentProvider for OpenAI Codex CLI.
type Provider struct{}

// New creates a Codex AgentProvider.
func New() *Provider { return &Provider{} }

func (p *Provider) ID() protocol.ProviderID { return protocol.ProviderCodex }
func (p *Provider) DisplayName() string     { return "Codex" }

func (p *Provider) Shortcuts() []provider.Shortcut {
	out := []provider.Shortcut{
		{ID: "esc", Label: "Esc", Description: "中断生成", Group: "primary", TmuxKeys: []string{"Escape"}, Aliases: []string{"esc", "escape", "stop"}},
		{ID: "shift_tab", Label: "S-Tab", Description: "切 Plan/模式", Group: "primary", TmuxKeys: []string{"BTab"}, Aliases: []string{"shift-tab", "shift+tab", "s-tab", "btab", "mode", "plan"}},
		{ID: "ctrl_t", Label: "Ctrl+T", Description: "查看完整对话", Group: "primary", TmuxKeys: []string{"C-t"}, Aliases: []string{"ctrl-t", "ctrl+t", "c-t", "transcript"}},
		{ID: "ctrl_c", Label: "Ctrl+C", Description: "强制中断", Group: "primary", TmuxKeys: []string{"C-c"}, Aliases: []string{"ctrl-c", "ctrl+c", "c-c"}},
	}
	return append(out, provider.CommonNavShortcuts...)
}

func (p *Provider) BuiltinCommands() []protocol.SlashCommand {
	return []protocol.SlashCommand{
		{Cmd: "/compact", Description: "压缩上下文，释放窗口空间", Group: "builtin"},
		{Cmd: "/new", Description: "开启新对话，清空当前上下文", Group: "builtin"},
		{Cmd: "/clear", Description: "清空当前对话上下文", Group: "builtin"},
		{Cmd: "/model", Description: "切换模型与推理强度", Group: "builtin"},
		{Cmd: "/plan", Description: "切换到 Plan 规划模式", Group: "builtin"},
		{Cmd: "/review", Description: "审查当前代码变更并查找问题", Group: "builtin"},
		{Cmd: "/diff", Description: "查看当前 Git diff（含未跟踪文件）", Group: "builtin"},
		{Cmd: "/status", Description: "查看当前会话配置与 Token 用量", Group: "builtin"},
		{Cmd: "/permissions", Description: "调整 Codex 审批与权限模式", Group: "builtin"},
		{Cmd: "/approvals", Description: "调整命令执行审批策略", Group: "builtin"},
		{Cmd: "/resume", Description: "恢复历史会话", Group: "builtin"},
		{Cmd: "/fork", Description: "从当前对话分叉新会话", Group: "builtin"},
		{Cmd: "/ps", Description: "查看后台终端与任务状态", Group: "builtin"},
		{Cmd: "/fast", Description: "切换 Fast 极速档位", Group: "builtin"},
		{Cmd: "/mcp", Description: "查看与管理 MCP 服务器", Group: "builtin"},
		{Cmd: "/skills", Description: "查看已加载的 Skills 列表", Group: "builtin"},
		{Cmd: "/init", Description: "生成或初始化 AGENTS.md", Group: "builtin"},
		{Cmd: "/mention", Description: "引用指定文件或目录到上下文", Group: "builtin"},
		{Cmd: "/personality", Description: "切换回复风格与人格", Group: "builtin"},
		{Cmd: "/help", Description: "查看全部可用斜杠命令", Group: "builtin"},
	}
}

// HomeDirFromEnv returns CODEX_HOME or ~/.codex.
func HomeDirFromEnv(env provider.EnvMap) string {
	home := provider.UserHome(env)
	if custom := strings.TrimSpace(provider.GetEnv(env, "CODEX_HOME")); custom != "" {
		abs, err := filepath.Abs(provider.ExpandTilde(custom, home))
		if err == nil {
			return abs
		}
		return provider.ExpandTilde(custom, home)
	}
	return filepath.Join(home, ".codex")
}

// HomeFromTranscript walks up from a rollout path to find its parent CODEX_HOME directory.
func HomeFromTranscript(transcriptPath string) string {
	if strings.TrimSpace(transcriptPath) == "" {
		return ""
	}
	abs, err := filepath.Abs(transcriptPath)
	if err != nil {
		abs = transcriptPath
	}
	cur := filepath.Dir(abs)
	for i := 0; i < 6; i++ {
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
	codexHome := HomeFromTranscript(transcriptPath)
	if codexHome == "" {
		codexHome = HomeDirFromEnv(env)
	}
	home := provider.UserHome(env)
	seen := make(map[string]struct{})
	var out []protocol.SlashCommand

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
			cmd := "$" + e.Name()
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			meta := provider.ExtractFrontmatter(sf)
			desc := meta.Description
			if desc == "" {
				desc = "Codex Skill 快捷命令"
			}
			out = append(out, protocol.SlashCommand{Cmd: cmd, Description: desc, Group: "skill"})
		}
	}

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
			cmd := "/prompts:" + stem
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			meta := provider.ExtractFrontmatter(filepath.Join(root, e.Name()))
			desc := meta.Description
			if desc == "" {
				desc = "Codex 自定义 Prompt"
			}
			out = append(out, protocol.SlashCommand{Cmd: cmd, Description: desc, Group: "prompt"})
		}
	}

	if strings.TrimSpace(cwd) != "" {
		scanSkills(filepath.Join(cwd, ".codex", "skills"))
		scanSkills(filepath.Join(cwd, ".agents", "skills"))
	}
	scanSkills(filepath.Join(codexHome, "skills"))
	scanSkills(filepath.Join(home, ".agents", "skills"))
	scanPrompts(filepath.Join(codexHome, "prompts"))
	return out
}

func (p *Provider) Detect(ctx provider.DetectContext) *provider.DetectResult {
	return provider.DetectForegroundAgent(ctx, codexSig)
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

func stripOurCodexHooks(hooks map[string]any) map[string]any {
	next := make(map[string]any)
	for event, rawGroups := range hooks {
		groups, ok := rawGroups.([]any)
		if !ok {
			next[event] = rawGroups
			continue
		}
		kept := make([]any, 0, len(groups))
		for _, g := range groups {
			gObj, ok := g.(map[string]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			hList, ok := gObj["hooks"].([]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			rest := make([]any, 0, len(hList))
			for _, h := range hList {
				if hObj, ok := h.(map[string]any); ok {
					if cmd, ok := hObj["command"].(string); ok && ourCodexHookRe.MatchString(cmd) {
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
				kept = append(kept, cloned)
			}
		}
		if len(kept) > 0 {
			next[event] = kept
		}
	}
	return next
}

func (p *Provider) InstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	target := filepath.Join(HomeDirFromEnv(ctx.Env), "hooks.json")
	existed := fileExists(target)
	doc := provider.LoadJSONObject(target)
	if doc == nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "skipped", Note: "invalid JSON"}}
	}
	current := map[string]any{}
	if rawHooks, ok := doc["hooks"]; ok && rawHooks != nil {
		hMap, ok := rawHooks.(map[string]any)
		if !ok {
			return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "skipped", Note: "hooks is not an object"}}
		}
		current = hMap
	}

	cmd := provider.FormatHookCommand(ctx.HookScriptPath, string(protocol.ProviderCodex))
	next := stripOurCodexHooks(current)
	for _, ev := range codexObserveEvs {
		matcher := ""
		if ev == "PreToolUse" {
			matcher = "request_user_input|request_user_input_async"
		}
		group := map[string]any{
			"matcher": matcher,
			"hooks":   []any{map[string]any{"type": "command", "command": cmd, "timeout": 5}},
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
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "unchanged"}}
	}
	doc["hooks"] = next
	if err := provider.BackupAndWriteJSON(target, doc); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "skipped", Note: err.Error()}}
	}
	act := "created"
	if existed {
		act = "updated"
	}
	return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: act}}
}

func (p *Provider) UninstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	target := filepath.Join(HomeDirFromEnv(ctx.Env), "hooks.json")
	if !fileExists(target) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "unchanged"}}
	}
	doc := provider.LoadJSONObject(target)
	if doc == nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "skipped", Note: "invalid JSON"}}
	}
	current, ok := doc["hooks"].(map[string]any)
	if !ok {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "unchanged"}}
	}
	next := stripOurCodexHooks(current)
	beforeRaw, _ := json.Marshal(current)
	afterRaw, _ := json.Marshal(next)
	if string(beforeRaw) == string(afterRaw) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "unchanged"}}
	}
	if len(next) > 0 {
		doc["hooks"] = next
	} else {
		delete(doc, "hooks")
	}
	if err := provider.BackupAndWriteJSON(target, doc); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "skipped", Note: err.Error()}}
	}
	return []provider.HookInstallReport{{ProviderID: protocol.ProviderCodex, Path: target, Action: "removed"}}
}

// ReadConfigDefaults parses top-level `model` and `model_reasoning_effort` from config.toml without RE2 backreferences.
func ReadConfigDefaults(codexHome string) (model, effort string) {
	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			break // Top-level keys only.
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:eq])
		val := strings.TrimSpace(trimmed[eq+1:])
		if idx := strings.Index(val, " #"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		switch key {
		case "model":
			model = strings.TrimSpace(val)
		case "model_reasoning_effort":
			low := strings.ToLower(strings.TrimSpace(val))
			if slices.Contains(validCodexEfforts, low) {
				effort = low
			}
		}
	}
	return model, effort
}

func listCodexModelFamilies(codexHome string, defModel, defEffort string) []provider.ModelFamilyOption {
	raw, err := os.ReadFile(filepath.Join(codexHome, "models_cache.json"))
	if err == nil {
		var parsed struct {
			Models []struct {
				Slug                  string `json:"slug"`
				DisplayName           string `json:"display_name"`
				Description           string `json:"description"`
				Visibility            string `json:"visibility"`
				Priority              *int   `json:"priority"`
				DefaultReasoningLevel string `json:"default_reasoning_level"`
				SupportedLevels       []any  `json:"supported_reasoning_levels"`
			} `json:"models"`
		}
		if json.Unmarshal(raw, &parsed) == nil && len(parsed.Models) > 0 {
			type entry struct {
				priority int
				fam      provider.ModelFamilyOption
			}
			var visible []entry
			var all []entry
			seen := make(map[string]struct{})
			for _, m := range parsed.Models {
				slug := strings.TrimSpace(m.Slug)
				if slug == "" {
					continue
				}
				lk := strings.ToLower(slug)
				if _, dup := seen[lk]; dup {
					continue
				}
				seen[lk] = struct{}{}

				var efforts []string
				for _, rl := range m.SupportedLevels {
					var e string
					switch v := rl.(type) {
					case string:
						e = strings.ToLower(strings.TrimSpace(v))
					case map[string]any:
						if s, ok := v["effort"].(string); ok {
							e = strings.ToLower(strings.TrimSpace(s))
						}
					}
					if e != "" && slices.Contains(validCodexEfforts, e) && !slices.Contains(efforts, e) {
						efforts = append(efforts, e)
					}
				}
				if len(efforts) == 0 {
					efforts = slices.Clone(defaultEfforts)
				}
				defEff := strings.ToLower(strings.TrimSpace(m.DefaultReasoningLevel))
				if !slices.Contains(efforts, defEff) {
					if slices.Contains(efforts, "medium") {
						defEff = "medium"
					} else if slices.Contains(efforts, "high") {
						defEff = "high"
					} else {
						defEff = efforts[0]
					}
				}
				lbl := strings.TrimSpace(m.DisplayName)
				if lbl == "" {
					lbl = slug
				}
				desc := provider.ClipLine(m.Description, 100)
				if desc == "" {
					desc = provider.ClipLine("档位："+strings.Join(efforts, " / "), 100)
				}
				prio := 999
				if m.Priority != nil {
					prio = *m.Priority
				}
				e := entry{
					priority: prio,
					fam: provider.ModelFamilyOption{
						ID:            slug,
						Label:         lbl,
						Description:   desc,
						Efforts:       efforts,
						DefaultEffort: defEff,
					},
				}
				all = append(all, e)
				if m.Visibility == "list" {
					visible = append(visible, e)
				}
			}
			chosen := visible
			if len(chosen) == 0 {
				chosen = all
			}
			sort.SliceStable(chosen, func(i, j int) bool { return chosen[i].priority < chosen[j].priority })
			out := make([]provider.ModelFamilyOption, len(chosen))
			for i, c := range chosen {
				out[i] = c.fam
			}
			if len(out) > 0 {
				return out
			}
		}
	}

	if defModel != "" {
		eff := defEffort
		if eff == "" {
			eff = "medium"
		}
		return []provider.ModelFamilyOption{{
			ID:            defModel,
			Label:         defModel,
			Description:   "来自 config.toml 默认模型",
			Efforts:       slices.Clone(defaultEfforts),
			DefaultEffort: eff,
		}}
	}
	return nil
}

func (p *Provider) InspectModelState(_ context.Context, _, screenTail, transcriptPath string, env provider.EnvMap) (provider.ModelStateSnapshot, error) {
	codexHome := HomeFromTranscript(transcriptPath)
	if codexHome == "" {
		codexHome = HomeDirFromEnv(env)
	}
	defModel, defEffort := ReadConfigDefaults(codexHome)
	families := listCodexModelFamilies(codexHome, defModel, defEffort)

	snap := provider.ModelStateSnapshot{
		Models:              families,
		AvailableEfforts:    slices.Clone(defaultEfforts),
		SupportsModelSwitch: len(families) > 0,
	}

	// Screen detection.
	clean := codexAnsiRe.ReplaceAllString(screenTail, "")
	lines := strings.Split(clean, "\n")
	checked := 0
	for i := len(lines) - 1; i >= 0 && checked < 16; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		checked++
		if m := codexChangedRe.FindStringSubmatch(l); len(m) >= 2 {
			snap.CurrentModelID = strings.TrimSpace(m[1])
			if len(m) >= 3 && m[2] != "" {
				snap.CurrentEffort = strings.ToLower(m[2])
			}
			break
		}
		segs := strings.FieldsFunc(l, func(r rune) bool { return r == '·' || r == '|' || r == '│' })
		for _, seg := range segs {
			seg = strings.TrimSpace(seg)
			if m := codexGenericModRe.FindStringSubmatch(seg); len(m) >= 2 {
				snap.CurrentModelID = strings.TrimSpace(m[1])
				for _, g := range m[2:] {
					if g != "" {
						snap.CurrentEffort = strings.ToLower(g)
						break
					}
				}
				break
			}
		}
		if snap.CurrentModelID != "" {
			break
		}
	}

	if snap.CurrentModelID == "" {
		snap.CurrentModelID = defModel
	}
	if snap.CurrentEffort == "" {
		snap.CurrentEffort = defEffort
	}

	for _, f := range families {
		if strings.EqualFold(f.ID, snap.CurrentModelID) || strings.EqualFold(f.Label, snap.CurrentModelID) {
			snap.CurrentFamilyID = f.ID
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

func (p *Provider) BuildSwitchModelCommand(family provider.ModelFamilyOption, effort string) string {
	slug := strings.TrimSpace(family.ID)
	if slug == "" {
		return ""
	}
	eff := strings.ToLower(strings.TrimSpace(effort))
	if eff != "" && slices.Contains(validCodexEfforts, eff) && slices.Contains(family.Efforts, eff) {
		return "/model " + slug + " --reasoning=" + eff
	}
	return "/model " + slug
}

func (p *Provider) BuildSwitchEffortCommand(effort string) string {
	clean := strings.ToLower(strings.TrimSpace(effort))
	if slices.Contains(validCodexEfforts, clean) {
		return "/model --reasoning=" + clean
	}
	return ""
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
