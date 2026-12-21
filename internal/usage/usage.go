package usage

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Polarity indicates whether a percentage in a status bar represents used or remaining quota/context.
type Polarity string

const (
	PolarityUsed      Polarity = "used"
	PolarityRemaining Polarity = "remaining"
)

// ParseOptions provides optional soft polarity hints (e.g. from Claude statusLine script sniffing).
type ParseOptions struct {
	QuotaPolarity Polarity
	CtxPolarity   Polarity
}

// WindowSnapshot holds normalized remaining percentage and optional reset countdown for a quota window.
type WindowSnapshot struct {
	RemainingPct int
	ResetIn      string
}

// Snapshot holds normalized usage metrics parsed from a terminal status bar.
// ContextUsedPct is always normalized to "used %"; FiveHour / Weekly are always normalized to "remaining %".
type Snapshot struct {
	ContextUsedPct *int
	ContextTokens  string
	FiveHour       *WindowSnapshot
	Weekly         *WindowSnapshot
}

type colorClass string

const (
	colorNone   colorClass = ""
	colorGreen  colorClass = "green"
	colorRed    colorClass = "red"
	colorYellow colorClass = "yellow"
	colorOther  colorClass = "other"
)

type parsedLine struct {
	plain  string
	colors []colorClass
}

type parsedWindowMatch struct {
	prefix           string
	pct              int
	resetIn          string
	explicitPolarity Polarity
	color            colorClass
}

var (
	ansiRe       = regexp.MustCompile(`(?:\x1b\[|\x9b)[0-9;?]*[ -/]*[@-~]`)
	usedWordRe   = regexp.MustCompile(`(?i)^(?:used|usage|已用|用)$`)
	remWordRe    = regexp.MustCompile(`(?i)^(?:left|rem|remaining|avail|available|剩|剩余)$`)
	barCharsRe   = regexp.MustCompile(`[█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]`)
	sgrDigitsRe  = regexp.MustCompile(`^[0-9;]*$`)
	modelBullet  = regexp.MustCompile(`●\s*([^│|]+)`)
	quotaTokenRe = regexp.MustCompile(`(?i)(?:^|\s)(?:quota\s*:)?\s*(?:[a-z0-9]+[-_])?(?:5h|weekly|week|7d)\b`)
	geminiModRe  = regexp.MustCompile(`(?i)\bgemini\b`)
	thirdPartyRe = regexp.MustCompile(`(?i)\b(?:claude|sonnet|opus|fable|haiku|gpt(?:[- ]?\d[\w.-]*)?|chatgpt|openai|anthropic|o[134](?:[- ]?(?:mini|pro))?|deepseek|kimi|qwen|glm|3p)\b`)

	// RE2-compatible (no lookbehind/lookahead) status bar matchers.
	ctxMatchRe = regexp.MustCompile(
		`(?i)(?:^|[^a-z0-9_-])(?:ctx|context)[\s:█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]*(?:(used|usage|已用|用|left|rem|remaining|avail|available|剩余|剩)[\s:█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]*)?(\d{1,3})%(?:\s*(?:(used|usage|left|rem|remaining|avail|available)|(已用|用|剩余|剩)|\(([^)]+)\)))?(?:\s*(?:(used|usage|left|rem|remaining|avail|available)|(已用|用|剩余|剩)|\(([^)]+)\)))?`,
	)
	piCtxPctWindowRe = regexp.MustCompile(
		`(?:^|[^a-zA-Z0-9_./])(\d{1,3}(?:\.\d+)?)%/(\d+(?:\.\d+)?[kKM])(?:\s*\(auto\))?(?:$|[^a-zA-Z0-9_])`,
	)
	fiveHourMatchRe = regexp.MustCompile(
		`(?i)(?:^|[^a-z0-9_-])(?:([a-z0-9]+)[-_])?5h[\s:█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]*(?:(used|usage|已用|用|left|rem|remaining|avail|available|剩余|剩)[\s:█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]*)?(\d{1,3})%(?:\s*(?:(used|usage|left|rem|remaining|avail|available)|(已用|用|剩余|剩)|\(([^)]+)\)|/\s*([0-9a-zA-Z<>]+)))?(?:\s*(?:(used|usage|left|rem|remaining|avail|available)|(已用|用|剩余|剩)|\(([^)]+)\)|/\s*([0-9a-zA-Z<>]+)))?`,
	)
	weeklyMatchRe = regexp.MustCompile(
		`(?i)(?:^|[^a-z0-9_-])(?:([a-z0-9]+)[-_])?(?:weekly|week|7d)[\s:█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]*(?:(used|usage|已用|用|left|rem|remaining|avail|available|剩余|剩)[\s:█▓▒░⣿⣾⣽⣻⢿⡿⣟⣯]*)?(\d{1,3})%(?:\s*(?:(used|usage|left|rem|remaining|avail|available)|(已用|用|剩余|剩)|\(([^)]+)\)|/\s*([0-9a-zA-Z<>]+)))?(?:\s*(?:(used|usage|left|rem|remaining|avail|available)|(已用|用|剩余|剩)|\(([^)]+)\)|/\s*([0-9a-zA-Z<>]+)))?`,
	)
)

// StripANSI removes ANSI escape sequences from s.
func StripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

func clampPct(n float64) int {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	r := int(math.Round(n))
	if r < 0 {
		return 0
	}
	if r > 100 {
		return 100
	}
	return r
}

func parsePolarityWord(raw string) Polarity {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return ""
	}
	if usedWordRe.MatchString(clean) {
		return PolarityUsed
	}
	if remWordRe.MatchString(clean) {
		return PolarityRemaining
	}
	return ""
}

func classifyRGB(r, g, b int) colorClass {
	if g >= 110 && g-r >= 40 && g-b >= 20 {
		return colorGreen
	}
	if r >= 150 && r-g >= 55 && r-b >= 40 {
		return colorRed
	}
	if r >= 160 && g >= 130 && b < 110 && absInt(r-g) < 70 {
		return colorYellow
	}
	return colorOther
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func classifyXterm256(n int) colorClass {
	if n == 2 || n == 10 {
		return colorGreen
	}
	if n == 1 || n == 9 {
		return colorRed
	}
	if n == 3 || n == 11 {
		return colorYellow
	}
	if n >= 16 && n <= 231 {
		idx := n - 16
		levels := []int{0, 95, 135, 175, 215, 255}
		return classifyRGB(levels[idx/36], levels[(idx%36)/6], levels[idx%6])
	}
	return colorOther
}

func applySGR(codes []int, cur colorClass) colorClass {
	if len(codes) == 0 {
		return colorNone
	}
	color := cur
	for i := 0; i < len(codes); i++ {
		c := codes[i]
		switch {
		case c == 0 || c == 39:
			color = colorNone
		case c == 32 || c == 92:
			color = colorGreen
		case c == 31 || c == 91:
			color = colorRed
		case c == 33 || c == 93:
			color = colorYellow
		case (c >= 30 && c <= 37) || (c >= 90 && c <= 97):
			color = colorOther
		case c == 38:
			if i+2 < len(codes) && codes[i+1] == 5 {
				color = classifyXterm256(codes[i+2])
				i += 2
			} else if i+4 < len(codes) && codes[i+1] == 2 {
				color = classifyRGB(codes[i+2], codes[i+3], codes[i+4])
				i += 4
			}
		}
	}
	return color
}

func stripANSIWithColors(raw string) parsedLine {
	var plain strings.Builder
	colors := make([]colorClass, 0, len(raw))
	cur := colorNone
	last := 0

	locs := ansiRe.FindAllStringIndex(raw, -1)
	for _, loc := range locs {
		if loc[0] > last {
			chunk := raw[last:loc[0]]
			plain.WriteString(chunk)
			for i := 0; i < len(chunk); i++ {
				colors = append(colors, cur)
			}
		}
		seq := raw[loc[0]:loc[1]]
		if strings.HasSuffix(seq, "m") {
			var body string
			if strings.HasPrefix(seq, "\x1b[") {
				body = seq[2 : len(seq)-1]
			} else if strings.HasPrefix(seq, "\x9b") {
				body = seq[1 : len(seq)-1]
			}
			if sgrDigitsRe.MatchString(body) {
				if body == "" {
					cur = applySGR([]int{0}, cur)
				} else {
					parts := strings.Split(body, ";")
					codes := make([]int, 0, len(parts))
					for _, p := range parts {
						if p == "" {
							codes = append(codes, 0)
						} else if n, err := strconv.Atoi(p); err == nil {
							codes = append(codes, n)
						}
					}
					cur = applySGR(codes, cur)
				}
			}
		}
		last = loc[1]
	}
	if last < len(raw) {
		chunk := raw[last:]
		plain.WriteString(chunk)
		for i := 0; i < len(chunk); i++ {
			colors = append(colors, cur)
		}
	}

	full := plain.String()
	trimmedLeft := strings.TrimLeft(full, " \t\r")
	leadBytes := len(full) - len(trimmedLeft)
	trimmed := strings.TrimRight(trimmedLeft, " \t\r")
	endBytes := leadBytes + len(trimmed)
	if endBytes > len(colors) {
		endBytes = len(colors)
	}
	if leadBytes > endBytes {
		leadBytes = endBytes
	}
	return parsedLine{
		plain:  trimmed,
		colors: colors[leadBytes:endBytes],
	}
}

func inferPolarityFromColor(pct int, c colorClass) Polarity {
	switch c {
	case colorGreen:
		if pct <= 35 {
			return PolarityUsed
		}
		if pct >= 65 {
			return PolarityRemaining
		}
	case colorRed:
		if pct >= 65 {
			return PolarityUsed
		}
		if pct <= 35 {
			return PolarityRemaining
		}
	}
	return ""
}

func pickColorForMatch(line parsedLine, matchStart int, matchText, pctDigits string) colorClass {
	token := pctDigits + "%"
	if rel := strings.Index(matchText, token); rel >= 0 {
		idx := matchStart + rel
		if idx >= 0 && idx < len(line.colors) {
			c := line.colors[idx]
			if c == colorGreen || c == colorRed || c == colorYellow {
				return c
			}
		}
	}
	for i := 0; i < len(matchText); {
		r := rune(matchText[i])
		if r >= 0x80 {
			// Check multibyte bar characters.
			loc := barCharsRe.FindStringIndex(matchText[i:])
			if loc != nil && loc[0] == 0 {
				idx := matchStart + i
				if idx >= 0 && idx < len(line.colors) {
					c := line.colors[idx]
					if c == colorGreen || c == colorRed || c == colorYellow {
						return c
					}
				}
				i += loc[1]
				continue
			}
		}
		i++
	}
	return colorNone
}

func firstPolarity(words ...string) Polarity {
	for _, w := range words {
		if p := parsePolarityWord(w); p != "" {
			return p
		}
	}
	return ""
}

func collectWindowMatches(re *regexp.Regexp, line parsedLine) []parsedWindowMatch {
	var results []parsedWindowMatch
	all := re.FindAllStringSubmatchIndex(line.plain, -1)
	for _, idx := range all {
		sub := func(group int) string {
			s, e := idx[group*2], idx[group*2+1]
			if s < 0 || e < 0 {
				return ""
			}
			return line.plain[s:e]
		}
		pctStr := sub(3)
		if pctStr == "" {
			continue
		}
		pct, err := strconv.Atoi(pctStr)
		if err != nil || pct < 0 || pct > 100 {
			continue
		}
		explicit := firstPolarity(sub(2), sub(4), sub(5), sub(8), sub(9))
		resetIn := ""
		for _, tok := range []struct {
			val     string
			isParen bool
		}{
			{sub(6), true},
			{sub(7), false},
			{sub(10), true},
			{sub(11), false},
		} {
			clean := strings.TrimSpace(tok.val)
			if clean == "" {
				continue
			}
			if tok.isParen {
				if p := parsePolarityWord(clean); p != "" {
					if explicit == "" {
						explicit = p
					}
					continue
				}
			}
			if resetIn == "" {
				resetIn = clean
			}
		}
		mText := line.plain[idx[0]:idx[1]]
		c := pickColorForMatch(line, idx[0], mText, pctStr)
		results = append(results, parsedWindowMatch{
			prefix:           strings.ToLower(sub(1)),
			pct:              clampPct(float64(pct)),
			resetIn:          resetIn,
			explicitPolarity: explicit,
			color:            c,
		})
	}
	return results
}

func pickWindowMatch(matches []parsedWindowMatch, preferredGroup string) *parsedWindowMatch {
	if len(matches) == 0 {
		return nil
	}
	if len(matches) == 1 {
		m := matches[0]
		return &m
	}
	for i := range matches {
		if matches[i].prefix == preferredGroup {
			m := matches[i]
			return &m
		}
	}
	if preferredGroup == "3p" {
		for i := range matches {
			if matches[i].prefix != "" && matches[i].prefix != "gemini" {
				m := matches[i]
				return &m
			}
		}
	} else {
		for i := range matches {
			if strings.HasPrefix(matches[i].prefix, "gemini") {
				m := matches[i]
				return &m
			}
		}
	}
	for i := range matches {
		if matches[i].prefix == "" {
			m := matches[i]
			return &m
		}
	}
	m := matches[0]
	return &m
}

func detectPreferredQuotaGroup(candidates []parsedLine, isClaude bool) string {
	for _, line := range candidates {
		p := line.plain
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(p)), "quota:") {
			continue
		}
		if !strings.ContainsAny(p, "|│·") && !strings.Contains(strings.ToLower(p), "ctx") && !strings.Contains(strings.ToLower(p), "context") {
			continue
		}
		if m := modelBullet.FindStringSubmatch(p); len(m) > 1 {
			seg := strings.TrimSpace(m[1])
			if thirdPartyRe.MatchString(seg) {
				return "3p"
			}
			if geminiModRe.MatchString(seg) {
				return "gemini"
			}
		}
		for _, seg := range splitSegmentsPlain(p) {
			if seg == "" || quotaTokenRe.MatchString(seg) {
				continue
			}
			if thirdPartyRe.MatchString(seg) {
				return "3p"
			}
			if geminiModRe.MatchString(seg) {
				return "gemini"
			}
		}
	}
	if isClaude {
		return "3p"
	}
	return "gemini"
}

type lineSegment struct {
	text  string
	start int
}

func splitSegmentsPlain(p string) []string {
	raw := splitLineSegments(parsedLine{plain: p})
	out := make([]string, len(raw))
	for i, s := range raw {
		out[i] = s.text
	}
	return out
}

func splitLineSegments(line parsedLine) []lineSegment {
	var segs []lineSegment
	p := line.plain
	start := 0
	for i, r := range p {
		if r == '|' || r == '│' || r == '·' {
			chunk := p[start:i]
			trimmedLeft := strings.TrimLeft(chunk, " \t")
			lead := len(chunk) - len(trimmedLeft)
			txt := strings.TrimRight(trimmedLeft, " \t")
			if txt != "" {
				segs = append(segs, lineSegment{text: txt, start: start + lead})
			}
			start = i + len(string(r))
		}
	}
	if start < len(p) {
		chunk := p[start:]
		trimmedLeft := strings.TrimLeft(chunk, " \t")
		lead := len(chunk) - len(trimmedLeft)
		txt := strings.TrimRight(trimmedLeft, " \t")
		if txt != "" {
			segs = append(segs, lineSegment{text: txt, start: start + lead})
		}
	}
	return segs
}

// ParseFromScreen parses context usage and 5h/weekly quota snapshots from a captured terminal tail.
func ParseFromScreen(screenTail, providerID string, opts ParseOptions) *Snapshot {
	if strings.TrimSpace(screenTail) == "" {
		return nil
	}
	rawLines := strings.Split(strings.ReplaceAll(screenTail, "\r\n", "\n"), "\n")
	parsed := make([]parsedLine, 0, len(rawLines))
	for _, l := range rawLines {
		pl := stripANSIWithColors(l)
		if pl.plain != "" {
			parsed = append(parsed, pl)
		}
	}
	if len(parsed) == 0 {
		return nil
	}

	prov := strings.ToLower(strings.TrimSpace(providerID))
	isClaude := prov == "claude"
	isAgy := prov == "agy"

	start := len(parsed) - 8
	if start < 0 {
		start = 0
	}
	candidates := make([]parsedLine, 0, len(parsed)-start)
	for i := len(parsed) - 1; i >= start; i-- {
		candidates = append(candidates, parsed[i])
	}

	preferredGroup := detectPreferredQuotaGroup(candidates, isClaude)

	var ctxUsed *int
	var ctxTokens string
	var fiveHourMatch *parsedWindowMatch
	var weeklyMatch *parsedWindowMatch

	for _, line := range candidates {
		if ctxUsed == nil {
			segs := splitLineSegments(line)
			targets := make([]lineSegment, 0, len(segs)+1)
			if len(segs) > 1 {
				targets = append(targets, segs...)
			}
			targets = append(targets, lineSegment{text: line.plain, start: 0})

			for _, seg := range targets {
				idx := ctxMatchRe.FindStringSubmatchIndex(seg.text)
				if idx == nil {
					continue
				}
				sub := func(g int) string {
					s, e := idx[g*2], idx[g*2+1]
					if s < 0 || e < 0 {
						return ""
					}
					return seg.text[s:e]
				}
				pctStr := sub(2)
				pct, err := strconv.Atoi(pctStr)
				if err != nil || pct < 0 || pct > 100 {
					continue
				}
				explicit := firstPolarity(sub(1), sub(3), sub(4), sub(6), sub(7))
				tokens := ""
				for _, paren := range []string{sub(5), sub(8)} {
					clean := strings.TrimSpace(paren)
					if clean == "" {
						continue
					}
					if p := parsePolarityWord(clean); p != "" {
						if explicit == "" {
							explicit = p
						}
					} else if tokens == "" {
						tokens = clean
					}
				}
				hasBar := barCharsRe.MatchString(seg.text)
				c := pickColorForMatch(line, seg.start+idx[0], seg.text[idx[0]:idx[1]], pctStr)
				pol := explicit
				if pol == "" && (tokens != "" || hasBar) {
					pol = PolarityUsed
				}
				if pol == "" && !isAgy {
					pol = inferPolarityFromColor(pct, c)
				}
				if pol == "" && !isAgy {
					pol = opts.CtxPolarity
				}
				if pol == "" {
					if isClaude {
						pol = PolarityRemaining
					} else {
						pol = PolarityUsed
					}
				}
				val := clampPct(float64(pct))
				if pol == PolarityRemaining {
					val = clampPct(float64(100 - pct))
				}
				ctxUsed = &val
				ctxTokens = tokens
				break
			}

			if ctxUsed == nil {
				if m := piCtxPctWindowRe.FindStringSubmatch(line.plain); len(m) >= 3 {
					if pct, err := strconv.ParseFloat(m[1], 64); err == nil && pct >= 0 && pct <= 100 {
						val := clampPct(pct)
						ctxUsed = &val
						ctxTokens = m[2]
					}
				}
			}
		}

		if fiveHourMatch == nil {
			fiveHourMatch = pickWindowMatch(collectWindowMatches(fiveHourMatchRe, line), preferredGroup)
		}
		if weeklyMatch == nil {
			weeklyMatch = pickWindowMatch(collectWindowMatches(weeklyMatchRe, line), preferredGroup)
		}
		if ctxUsed != nil && fiveHourMatch != nil && weeklyMatch != nil {
			break
		}
	}

	var fiveConf, weekConf Polarity
	if fiveHourMatch != nil {
		fiveConf = fiveHourMatch.explicitPolarity
		if fiveConf == "" && !isAgy {
			fiveConf = inferPolarityFromColor(fiveHourMatch.pct, fiveHourMatch.color)
		}
	}
	if weeklyMatch != nil {
		weekConf = weeklyMatch.explicitPolarity
		if weekConf == "" && !isAgy {
			weekConf = inferPolarityFromColor(weeklyMatch.pct, weeklyMatch.color)
		}
	}

	finalize := func(m *parsedWindowMatch, own, sibling Polarity) *WindowSnapshot {
		if m == nil {
			return nil
		}
		pol := own
		if pol == "" {
			pol = sibling
		}
		if pol == "" && !isAgy {
			pol = opts.QuotaPolarity
		}
		if pol == "" {
			pol = PolarityRemaining
		}
		rem := m.pct
		if pol == PolarityUsed {
			rem = clampPct(float64(100 - m.pct))
		}
		return &WindowSnapshot{RemainingPct: rem, ResetIn: m.resetIn}
	}

	fiveHour := finalize(fiveHourMatch, fiveConf, weekConf)
	weekly := finalize(weeklyMatch, weekConf, fiveConf)

	if ctxUsed == nil && fiveHour == nil && weekly == nil {
		return nil
	}
	return &Snapshot{
		ContextUsedPct: ctxUsed,
		ContextTokens:  ctxTokens,
		FiveHour:       fiveHour,
		Weekly:         weekly,
	}
}

// FormatQuotaText produces compact iOS quotaText and quotaPct fields (e.g., "5h 86%", 86).
func FormatQuotaText(s *Snapshot) (string, int) {
	if s == nil {
		return "", 0
	}
	if s.FiveHour != nil {
		return fmt.Sprintf("5h %d%%", s.FiveHour.RemainingPct), s.FiveHour.RemainingPct
	}
	if s.Weekly != nil {
		return fmt.Sprintf("7d %d%%", s.Weekly.RemainingPct), s.Weekly.RemainingPct
	}
	return "", 0
}

// QuotaWindow represents one normalized remaining-quota window ("5h" or "7d").
type QuotaWindow struct {
	Window       string
	RemainingPct int
	ResetIn      string
}

// FormatQuotaWindows returns structured quota windows in deterministic order ("5h" then "7d").
// Returns a non-nil empty slice when no windows are present.
func FormatQuotaWindows(s *Snapshot) []QuotaWindow {
	out := []QuotaWindow{}
	if s == nil {
		return out
	}
	if s.FiveHour != nil {
		out = append(out, QuotaWindow{
			Window:       "5h",
			RemainingPct: s.FiveHour.RemainingPct,
			ResetIn:      s.FiveHour.ResetIn,
		})
	}
	if s.Weekly != nil {
		out = append(out, QuotaWindow{
			Window:       "7d",
			RemainingPct: s.Weekly.RemainingPct,
			ResetIn:      s.Weekly.ResetIn,
		})
	}
	return out
}
