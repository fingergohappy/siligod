package agy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fingergohappy/siligod/internal/protocol"
	"github.com/fingergohappy/siligod/internal/provider"
)

var (
	agySig = provider.DetectSignature{
		ProviderID: protocol.ProviderAgy,
		Label:      "agy",
		Comm:       regexp.MustCompile(`(?i)^(?:agy|antigravity)$`),
		Args:       regexp.MustCompile(`(?i)(?:^|[/\s])(?:agy|antigravity)(?:\s|$)|antigravity-cli`),
	}
	agyEffortOrder    = []string{"low", "medium", "high", "xhigh", "max"}
	agyEffortSuffix   = regexp.MustCompile(`(?i)^(.+?)\s*\((low|medium|high|xhigh|max)\)$`)
	agyOrchestratorRe = regexp.MustCompile(`(?i)^orchestrator\s*\(([^)]+)\)$`)
	agyModelLineRe    = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]{2,})(?:\t+|\s{2,})(.+)$`)
	agyModelSetToRe  = regexp.MustCompile(`(?i)Model set to\s+(.+)$`)
	agyTranscriptMod = regexp.MustCompile(`"model"\s*:\s*"([^"]+)"`)
	agyAnsiRe        = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	slugCleanRe      = regexp.MustCompile(`[^a-z0-9]+`)
)

// Provider implements provider.AgentProvider for Google Antigravity (`agy`).
type Provider struct {
	mu           sync.Mutex
	catalogRaw   []rawAgyModel
	catalogFams  []provider.ModelFamilyOption
	catalogAt    time.Time
	catalogBusy  bool
	catalogCond  *sync.Cond
	catalogCache time.Duration
}

type rawAgyModel struct {
	ID    string
	Label string
}

// New creates an agy AgentProvider.
func New() *Provider {
	p := &Provider{catalogCache: 15 * time.Minute}
	p.catalogCond = sync.NewCond(&p.mu)
	return p
}

func (p *Provider) ID() protocol.ProviderID { return protocol.ProviderAgy }
func (p *Provider) DisplayName() string     { return "agy" }

func (p *Provider) Shortcuts() []provider.Shortcut {
	out := []provider.Shortcut{
		{ID: "esc", Label: "Esc", Description: "中断生成", Group: "primary", TmuxKeys: []string{"Escape"}, Aliases: []string{"esc", "escape", "stop"}},
		{ID: "alt_m", Label: "Alt+M", Description: "立即发送/切排队", Group: "primary", TmuxKeys: []string{"M-m"}, Aliases: []string{"alt-m", "alt+m", "m-m", "immediate", "send-now"}},
		{ID: "shift_tab", Label: "S-Tab", Description: "切模式", Group: "primary", TmuxKeys: []string{"BTab"}, Aliases: []string{"shift-tab", "shift+tab", "s-tab", "btab", "mode"}},
		{ID: "ctrl_c", Label: "Ctrl+C", Description: "强制中断", Group: "primary", TmuxKeys: []string{"C-c"}, Aliases: []string{"ctrl-c", "ctrl+c", "c-c"}},
	}
	return append(out, provider.CommonNavShortcuts...)
}

func (p *Provider) BuiltinCommands() []protocol.SlashCommand {
	return []protocol.SlashCommand{
		{Cmd: "/browser", Description: "启动浏览器控制、网页搜索与 Web 交互", Group: "builtin"},
		{Cmd: "/compact", Description: "压缩上下文，释放窗口空间", Group: "builtin"},
		{Cmd: "/new", Description: "开启新对话，清空当前上下文", Group: "builtin"},
		{Cmd: "/plan", Description: "切换规划模式", Group: "builtin"},
		{Cmd: "/model", Description: "切换模型与思考强度", Group: "builtin"},
		{Cmd: "/resume", Description: "恢复历史对话", Group: "builtin"},
		{Cmd: "/btw", Description: "发起旁白追问，不打断主线", Group: "builtin"},
		{Cmd: "/boost", Description: "深度思考与严谨验证模式", Group: "builtin"},
		{Cmd: "/goal", Description: "长程自主目标模式", Group: "builtin"},
		{Cmd: "/grill-me", Description: "交互式访谈对齐方案细节", Group: "builtin"},
		{Cmd: "/learn", Description: "总结经验并持久化规则", Group: "builtin"},
		{Cmd: "/schedule", Description: "设置定时任务或提醒", Group: "builtin"},
		{Cmd: "/teamwork", Description: "启动多智能体协作", Group: "builtin"},
		{Cmd: "/swarm", Description: "启动多智能体并行协同", Group: "builtin"},
		{Cmd: "/artifact", Description: "查看或审阅生成的 Artifact", Group: "builtin"},
		{Cmd: "/rewind", Description: "回退对话到上一步", Group: "builtin"},
		{Cmd: "/status", Description: "查看当前会话与配额状态", Group: "builtin"},
		{Cmd: "/clear", Description: "清空当前屏幕输出", Group: "builtin"},
		{Cmd: "/mcp", Description: "查看与管理 MCP 服务器", Group: "builtin"},
		{Cmd: "/skills", Description: "查看已加载的 Skills 列表", Group: "builtin"},
		{Cmd: "/help", Description: "查看全部可用斜杠命令", Group: "builtin"},
	}
}

func (p *Provider) DiscoverCommands(cwd, _ string, env provider.EnvMap) []protocol.SlashCommand {
	seen := make(map[string]struct{})
	var out []protocol.SlashCommand
	scanDir := func(root string) {
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			skillFile := filepath.Join(root, e.Name(), "SKILL.md")
			if _, err := os.Stat(skillFile); err != nil {
				continue
			}
			cmd := "/" + e.Name()
			key := strings.ToLower(cmd)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			meta := provider.ExtractFrontmatter(skillFile)
			desc := meta.Description
			if desc == "" {
				desc = "Skill 快捷命令"
			}
			out = append(out, protocol.SlashCommand{Cmd: cmd, Description: desc, Group: "skill"})
		}
	}
	if strings.TrimSpace(cwd) != "" {
		scanDir(filepath.Join(cwd, ".gemini", "skills"))
	}
	scanDir(filepath.Join(provider.UserHome(env), ".gemini", "config", "skills"))
	return out
}

func (p *Provider) Detect(ctx provider.DetectContext) *provider.DetectResult {
	return provider.DetectForegroundAgent(ctx, agySig)
}

func (p *Provider) DismissQuestionEscCount(questionCount int) int {
	if questionCount < 1 {
		return 1
	}
	return questionCount
}

func readAgyQueuedMessagesMode(env provider.EnvMap) string {
	settingsPath := filepath.Join(provider.UserHome(env), ".gemini", "antigravity-cli", "settings.json")
	doc := provider.LoadJSONObject(settingsPath)
	if doc != nil {
		if v, ok := doc["queuedMessages"].(string); ok && v == "send-immediately" {
			return "send-immediately"
		}
	}
	return "queue"
}

func (p *Provider) FormatInput(text string, immediate bool, env provider.EnvMap) provider.FormattedInput {
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	keys := normalized
	if keys == "" {
		keys = text
	}
	heavy := strings.Contains(keys, "\n") || len([]rune(keys)) > 400
	delay := 150
	if heavy {
		delay = 300
	}
	out := provider.FormattedInput{
		Keys:         keys,
		Enter:        true,
		EnterDelayMs: delay,
	}
	if immediate && readAgyQueuedMessagesMode(env) != "send-immediately" {
		out.SubmitKeys = []string{"M-m"}
	}
	return out
}

func (p *Provider) SendNowCapability(env provider.EnvMap) provider.SendNowInfo {
	if readAgyQueuedMessagesMode(env) == "send-immediately" {
		return provider.SendNowInfo{
			SupportsTrigger: false,
			Label:           "立即发送",
		}
	}
	return provider.SendNowInfo{
		SupportsTrigger: true,
		TriggerKeys:     []string{"M-m"},
		Label:           "立即发送",
	}
}

// InstallHook installs an isolated `"siligod"` hook entry into ~/.gemini/config/hooks.json.
func (p *Provider) InstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	target := filepath.Join(provider.UserHome(ctx.Env), ".gemini", "config", "hooks.json")
	_, existedErr := os.Stat(target)
	existed := existedErr == nil

	doc := provider.LoadJSONObject(target)
	if doc == nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "skipped", Note: "hooks.json is not valid JSON"}}
	}

	cmd := provider.FormatHookCommand(ctx.HookScriptPath, string(protocol.ProviderAgy))
	handler := map[string]any{"type": "command", "command": cmd, "timeout": 5}
	spec := map[string]any{
		"enabled":       true,
		"SessionStart":  []any{handler},
		"PreInvocation": []any{handler},
		"PostToolUse":   []any{map[string]any{"matcher": "*", "hooks": []any{handler}}},
		"Stop":          []any{handler},
	}

	oldRaw, _ := json.Marshal(doc["siligod"])
	newRaw, _ := json.Marshal(spec)
	if string(oldRaw) == string(newRaw) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "unchanged"}}
	}

	doc["siligod"] = spec
	if err := provider.BackupAndWriteJSON(target, doc); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "skipped", Note: err.Error()}}
	}
	action := "created"
	if existed {
		action = "updated"
	}
	return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: action}}
}

// UninstallHook removes only the `"siligod"` key from ~/.gemini/config/hooks.json.
func (p *Provider) UninstallHook(ctx provider.HookInstallContext) []provider.HookInstallReport {
	target := filepath.Join(provider.UserHome(ctx.Env), ".gemini", "config", "hooks.json")
	if _, err := os.Stat(target); os.IsNotExist(err) {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "unchanged"}}
	}
	doc := provider.LoadJSONObject(target)
	if doc == nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "skipped", Note: "hooks.json is not valid JSON"}}
	}
	if _, ok := doc["siligod"]; !ok {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "unchanged"}}
	}
	delete(doc, "siligod")
	if err := provider.BackupAndWriteJSON(target, doc); err != nil {
		return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "skipped", Note: err.Error()}}
	}
	return []provider.HookInstallReport{{ProviderID: protocol.ProviderAgy, Path: target, Action: "removed"}}
}

// ParseAgyModelsOutput parses `agy models` stdout into raw model entries.
func ParseAgyModelsOutput(raw string) []rawAgyModel {
	clean := agyAnsiRe.ReplaceAllString(raw, "")
	seen := make(map[string]struct{})
	var out []rawAgyModel
	for _, line := range strings.Split(clean, "\n") {
		if idx := strings.LastIndexByte(line, '\r'); idx >= 0 {
			line = line[idx+1:]
		}
		trimmed := strings.TrimSpace(line)
		m := agyModelLineRe.FindStringSubmatch(trimmed)
		if len(m) != 3 {
			continue
		}
		id, label := strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, rawAgyModel{ID: id, Label: label})
	}
	return out
}

// GroupAgyModels groups effort-suffixed models into families.
func GroupAgyModels(raw []rawAgyModel) []provider.ModelFamilyOption {
	type bucket struct {
		fam provider.ModelFamilyOption
	}
	var order []string
	buckets := make(map[string]*bucket)

	for _, item := range raw {
		if m := agyEffortSuffix.FindStringSubmatch(item.Label); len(m) == 3 {
			baseLabel := strings.TrimSpace(m[1])
			eff := strings.ToLower(m[2])
			key := strings.ToLower(baseLabel)
			b, ok := buckets[key]
			if !ok {
				slug := strings.Trim(slugCleanRe.ReplaceAllString(strings.ToLower(baseLabel), "-"), "-")
				if slug == "" {
					slug = item.ID
				}
				b = &bucket{
					fam: provider.ModelFamilyOption{
						ID:         slug,
						Label:      baseLabel,
						VariantIDs: make(map[string]string),
					},
				}
				buckets[key] = b
				order = append(order, key)
			}
			b.fam.VariantIDs[eff] = item.ID
			if !slices.Contains(b.fam.Efforts, eff) {
				b.fam.Efforts = append(b.fam.Efforts, eff)
			}
		} else {
			key := "standalone:" + item.ID
			order = append(order, key)
			buckets[key] = &bucket{
				fam: provider.ModelFamilyOption{
					ID:          item.ID,
					Label:       item.Label,
					Description: "固定推理预算",
					Efforts:     []string{},
					VariantIDs:  map[string]string{"default": item.ID},
				},
			}
		}
	}

	out := make([]provider.ModelFamilyOption, 0, len(order))
	for _, k := range order {
		fam := buckets[k].fam
		if len(fam.Efforts) > 0 {
			sort.Slice(fam.Efforts, func(i, j int) bool {
				return slices.Index(agyEffortOrder, fam.Efforts[i]) < slices.Index(agyEffortOrder, fam.Efforts[j])
			})
			switch {
			case slices.Contains(fam.Efforts, "high"):
				fam.DefaultEffort = "high"
			case slices.Contains(fam.Efforts, "medium"):
				fam.DefaultEffort = "medium"
			default:
				fam.DefaultEffort = fam.Efforts[0]
			}
			fam.Description = "档位：" + strings.Join(fam.Efforts, " / ")
		}
		out = append(out, fam)
	}
	return out
}

func (p *Provider) fetchCatalog(ctx context.Context, env provider.EnvMap) ([]rawAgyModel, []provider.ModelFamilyOption) {
	p.mu.Lock()
	if time.Since(p.catalogAt) < p.catalogCache && len(p.catalogFams) > 0 {
		raw, fams := p.catalogRaw, p.catalogFams
		p.mu.Unlock()
		return raw, fams
	}
	if p.catalogBusy {
		for p.catalogBusy {
			p.catalogCond.Wait()
		}
		raw, fams := p.catalogRaw, p.catalogFams
		p.mu.Unlock()
		return raw, fams
	}
	p.catalogBusy = true
	p.mu.Unlock()

	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "agy", "models")
	if env != nil {
		var envSlice []string
		for k, v := range env {
			envSlice = append(envSlice, k+"="+v)
		}
		cmd.Env = append(os.Environ(), envSlice...)
	}
	out, err := cmd.Output()

	p.mu.Lock()
	p.catalogBusy = false
	if err == nil {
		parsed := ParseAgyModelsOutput(string(out))
		if len(parsed) > 0 {
			p.catalogRaw = parsed
			p.catalogFams = GroupAgyModels(parsed)
			p.catalogAt = time.Now()
		}
	}
	raw, fams := p.catalogRaw, p.catalogFams
	p.catalogCond.Broadcast()
	p.mu.Unlock()
	return raw, fams
}

func (p *Provider) WarmModelCatalog(env provider.EnvMap) {
	go func() {
		_, _ = p.fetchCatalog(context.Background(), env)
	}()
}

func (p *Provider) InspectModelState(ctx context.Context, _, screenTail, transcriptPath string, env provider.EnvMap) (provider.ModelStateSnapshot, error) {
	raw, fams := p.fetchCatalog(ctx, env)
	snap := provider.ModelStateSnapshot{
		Models:              fams,
		AvailableEfforts:    []string{"low", "medium", "high"},
		SupportsModelSwitch: len(fams) > 0,
	}

	query := detectModelFromScreenWithCatalog(screenTail, raw)
	if query == "" && transcriptPath != "" {
		query = readLastModelFromTranscript(transcriptPath)
	}
	if query == "" {
		doc := provider.LoadJSONObject(filepath.Join(provider.UserHome(env), ".gemini", "antigravity-cli", "settings.json"))
		if m, ok := doc["model"].(string); ok {
			query = strings.TrimSpace(m)
		}
	}

	if query != "" {
		matchAgyQuery(query, raw, fams, &snap)
	}
	snap.SupportsEffortSwitch = len(snap.AvailableEfforts) > 0
	return snap, nil
}

func detectModelFromScreen(screen string) string {
	return detectModelFromScreenWithCatalog(screen, nil)
}

func detectModelFromScreenWithCatalog(screen string, raw []rawAgyModel) string {
	clean := agyAnsiRe.ReplaceAllString(screen, "")
	lines := strings.Split(clean, "\n")
	checked := 0
	for i := len(lines) - 1; i >= 0 && checked < 16; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		checked++
		if m := agyModelSetToRe.FindStringSubmatch(line); len(m) == 2 {
			return strings.TrimSpace(m[1])
		}
		head := strings.TrimSpace(strings.Split(strings.ReplaceAll(line, "│", "|"), "|")[0])
		head = strings.TrimPrefix(head, "●")
		head = strings.TrimSpace(head)
		if agyEffortSuffix.MatchString(head) || agyOrchestratorRe.MatchString(head) {
			return head
		}
		if head != "" {
			for _, r := range raw {
				if strings.EqualFold(r.Label, head) {
					return r.Label
				}
			}
		}
	}
	return ""
}

func readLastModelFromTranscript(path string) string {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	size := info.Size()
	start := size - 65536
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	n, _ := f.ReadAt(buf, start)
	matches := agyTranscriptMod.FindAllStringSubmatch(string(buf[:n]), -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.TrimSpace(matches[len(matches)-1][1])
}

func matchAgyQuery(query string, raw []rawAgyModel, fams []provider.ModelFamilyOption, snap *provider.ModelStateSnapshot) {
	ql := strings.ToLower(strings.TrimSpace(query))
	for _, r := range raw {
		if strings.ToLower(r.ID) == ql || strings.ToLower(r.Label) == ql {
			snap.CurrentModelID = r.ID
			snap.CurrentModelLabel = r.Label
			if m := agyEffortSuffix.FindStringSubmatch(r.Label); len(m) == 3 {
				base := strings.ToLower(strings.TrimSpace(m[1]))
				snap.CurrentEffort = strings.ToLower(m[2])
				for _, f := range fams {
					if strings.ToLower(f.Label) == base {
						snap.CurrentFamilyID = f.ID
						snap.AvailableEfforts = f.Efforts
						return
					}
				}
			}
			for _, f := range fams {
				if f.ID == r.ID || strings.EqualFold(f.Label, r.Label) {
					snap.CurrentFamilyID = f.ID
					snap.AvailableEfforts = f.Efforts
					return
				}
			}
			return
		}
	}
	if m := agyEffortSuffix.FindStringSubmatch(query); len(m) == 3 {
		base := strings.TrimSpace(m[1])
		eff := strings.ToLower(m[2])
		snap.CurrentModelLabel = base
		snap.CurrentEffort = eff
		for _, f := range fams {
			if strings.EqualFold(f.Label, base) {
				snap.CurrentFamilyID = f.ID
				snap.CurrentModelID = f.VariantIDs[eff]
				snap.AvailableEfforts = f.Efforts
				return
			}
		}
		return
	}
	if m := agyOrchestratorRe.FindStringSubmatch(query); len(m) == 2 {
		variant := strings.ToLower(strings.TrimSpace(m[1]))
		snap.CurrentModelLabel = strings.TrimSpace(query)
		snap.CurrentEffort = ""
		snap.AvailableEfforts = []string{}
		switch variant {
		case "neon":
			snap.CurrentModelID = "gemini-pro-orchestrator-neon"
			snap.CurrentFamilyID = "gemini-pro-orchestrator-neon"
		case "carbon":
			snap.CurrentModelID = "gemini-pro-orchestrator"
			snap.CurrentFamilyID = "gemini-pro-orchestrator"
		}
	}
}

func (p *Provider) BuildSwitchModelCommand(family provider.ModelFamilyOption, effort string) string {
	if len(family.Efforts) == 0 {
		id := family.VariantIDs["default"]
		if id == "" {
			id = family.ID
		}
		if id == "" {
			return ""
		}
		return "/model " + id
	}
	chosen := strings.ToLower(strings.TrimSpace(effort))
	if family.VariantIDs[chosen] == "" {
		if family.VariantIDs[family.DefaultEffort] != "" {
			chosen = family.DefaultEffort
		} else {
			chosen = family.Efforts[0]
		}
	}
	id := family.VariantIDs[chosen]
	if id == "" {
		id = family.ID
	}
	return "/model " + id
}

func (p *Provider) BuildSwitchEffortCommand(effort string) string {
	clean := strings.ToLower(strings.TrimSpace(effort))
	if slices.Contains(agyEffortOrder, clean) {
		return "/effort " + clean
	}
	return ""
}
