package provider

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// CommonNavShortcuts are appended to every provider's shortcut list.
var CommonNavShortcuts = []Shortcut{
	{ID: "up", Label: "↑", Description: "上移选项", Group: "nav", TmuxKeys: []string{"Up"}, Aliases: []string{"up"}},
	{ID: "down", Label: "↓", Description: "下移选项", Group: "nav", TmuxKeys: []string{"Down"}, Aliases: []string{"down"}},
	{ID: "enter", Label: "↵", Description: "确认", Group: "nav", TmuxKeys: []string{"Enter"}, Aliases: []string{"enter", "return", "ret", "cr"}},
}

var (
	specialKeyMap = map[string][2]string{
		"esc":       {"Escape", "Esc"},
		"escape":    {"Escape", "Esc"},
		"enter":     {"Enter", "Enter"},
		"return":    {"Enter", "Enter"},
		"ret":       {"Enter", "Enter"},
		"cr":        {"Enter", "Enter"},
		"tab":       {"Tab", "Tab"},
		"shift-tab": {"BTab", "Shift+Tab"},
		"shift+tab": {"BTab", "Shift+Tab"},
		"s-tab":     {"BTab", "Shift+Tab"},
		"btab":      {"BTab", "Shift+Tab"},
		"space":     {"Space", "Space"},
		"bs":        {"BSpace", "Backspace"},
		"bspace":    {"BSpace", "Backspace"},
		"backspace": {"BSpace", "Backspace"},
		"del":       {"DC", "Delete"},
		"delete":    {"DC", "Delete"},
		"up":        {"Up", "↑"},
		"down":      {"Down", "↓"},
		"left":      {"Left", "←"},
		"right":     {"Right", "→"},
		"home":      {"Home", "Home"},
		"end":       {"End", "End"},
		"pgup":      {"PageUp", "PageUp"},
		"pageup":    {"PageUp", "PageUp"},
		"pgdn":      {"PageDown", "PageDown"},
		"pagedown":  {"PageDown", "PageDown"},
		"↑":         {"Up", "↑"},
		"↓":         {"Down", "↓"},
		"←":         {"Left", "←"},
		"→":         {"Right", "→"},
		"↵":         {"Enter", "Enter"},
	}
	fnKeyRe    = regexp.MustCompile(`^f([1-9]|1[0-2])$`)
	ctrlKeyRe  = regexp.MustCompile(`^(?:ctrl[+-]|c-|\^)([a-z0-9[\]\\/_@])$`)
	altKeyRe   = regexp.MustCompile(`^(?:alt[+-]|meta[+-]|m-)([a-z0-9.,])$`)
	singleAlRe = regexp.MustCompile(`^[a-z0-9]$`)
)

// ResolveKeySpec validates and maps a human key spec (e.g. "Esc", "Alt+M", "Ctrl+C") to tmux key names.
func ResolveKeySpec(rawSpec string, shortcuts []Shortcut) ([]string, string, error) {
	clean := strings.TrimSpace(rawSpec)
	if clean == "" {
		return nil, "", errors.New("key spec must not be empty")
	}
	lower := strings.ToLower(clean)
	for _, sc := range shortcuts {
		if strings.ToLower(sc.ID) == lower {
			return append([]string(nil), sc.TmuxKeys...), sc.Label, nil
		}
		for _, a := range sc.Aliases {
			if strings.ToLower(a) == lower {
				return append([]string(nil), sc.TmuxKeys...), sc.Label, nil
			}
		}
	}

	tokens := strings.Fields(clean)
	if len(tokens) > 6 {
		return nil, "", errors.New("at most 6 keys per request")
	}
	keys := make([]string, 0, len(tokens))
	displays := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		lt := strings.ToLower(tok)
		if mapped, ok := specialKeyMap[lt]; ok {
			keys = append(keys, mapped[0])
			displays = append(displays, mapped[1])
			continue
		}
		if m := fnKeyRe.FindStringSubmatch(lt); len(m) == 2 {
			k := "F" + m[1]
			keys = append(keys, k)
			displays = append(displays, k)
			continue
		}
		if m := ctrlKeyRe.FindStringSubmatch(lt); len(m) == 2 {
			keys = append(keys, "C-"+m[1])
			displays = append(displays, "Ctrl+"+strings.ToUpper(m[1]))
			continue
		}
		if m := altKeyRe.FindStringSubmatch(lt); len(m) == 2 {
			keys = append(keys, "M-"+m[1])
			displays = append(displays, "Alt+"+strings.ToUpper(m[1]))
			continue
		}
		if singleAlRe.MatchString(lt) {
			keys = append(keys, lt)
			displays = append(displays, lt)
			continue
		}
		return nil, "", fmt.Errorf("unsupported key token %q", tok)
	}
	return keys, strings.Join(displays, " "), nil
}
