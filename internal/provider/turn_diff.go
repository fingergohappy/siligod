package provider

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/fingergohappy/siligod/internal/protocol"
)

const (
	MaxTurnDiffLinesPerFile = 120
	MaxTurnDiffFiles        = 12
)

// EditReplacement represents a single old->new text replacement in an edit tool call.
type EditReplacement struct {
	OldText string
	NewText string
}

// BuildEditDiffFile builds a compact DiffFile from one or more old->new text replacements.
func BuildEditDiffFile(path string, edits []EditReplacement) (protocol.DiffFile, bool) {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" || len(edits) == 0 {
		return protocol.DiffFile{}, false
	}

	df := protocol.DiffFile{
		Path:   cleanPath,
		Status: "modified",
		Hunks:  []protocol.DiffHunk{},
	}
	storedLines := 0

	for _, ed := range edits {
		oldLines := splitNormalizedLines(ed.OldText)
		newLines := splitNormalizedLines(ed.NewText)
		if len(oldLines) == 0 && len(newLines) == 0 {
			continue
		}
		hunk, add, del := computeReplacementHunk(oldLines, newLines)
		df.Additions += add
		df.Deletions += del
		if len(hunk.Lines) > 0 && storedLines < MaxTurnDiffLinesPerFile {
			rem := MaxTurnDiffLinesPerFile - storedLines
			if len(hunk.Lines) > rem {
				hunk.Lines = hunk.Lines[:rem]
			}
			df.Hunks = append(df.Hunks, hunk)
			storedLines += len(hunk.Lines)
		}
	}

	if df.Additions == 0 && df.Deletions == 0 && len(df.Hunks) == 0 {
		return protocol.DiffFile{}, false
	}
	return df, true
}

// BuildWriteDiffFile builds a compact DiffFile from a full-file write or append tool call.
func BuildWriteDiffFile(path, content string, isAppend bool) (protocol.DiffFile, bool) {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return protocol.DiffFile{}, false
	}
	lines := splitNormalizedLines(content)
	status := "added"
	if isAppend {
		status = "modified"
	}
	diffLines := make([]protocol.DiffLine, 0, min(len(lines), MaxTurnDiffLinesPerFile))
	for i, l := range lines {
		if i >= MaxTurnDiffLinesPerFile {
			break
		}
		nl := i + 1
		diffLines = append(diffLines, protocol.DiffLine{
			Kind:    "add",
			OldLine: nil,
			NewLine: &nl,
			Text:    "+" + l,
		})
	}
	hunks := []protocol.DiffHunk{}
	if len(diffLines) > 0 {
		hunks = append(hunks, protocol.DiffHunk{
			Header: fmt.Sprintf("@@ -0,0 +1,%d @@", len(lines)),
			Lines:  diffLines,
		})
	}
	return protocol.DiffFile{
		Path:      cleanPath,
		Status:    status,
		Additions: len(lines),
		Deletions: 0,
		Hunks:     hunks,
	}, true
}

var (
	unifiedDiffGitRe = regexp.MustCompile(`^diff --git a/(.+?) b/(.+)$`)
	unifiedHunkRe    = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
)

// ParseApplyPatch parses Codex apply_patch format (*** Begin Patch / *** Update File / *** Add File / *** Delete File)
// as well as standard unified diff format into compact DiffFile slices.
func ParseApplyPatch(patchText string) []protocol.DiffFile {
	raw := strings.ReplaceAll(strings.ReplaceAll(patchText, "\r\n", "\n"), "\r", "\n")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if strings.Contains(raw, "*** Update File:") || strings.Contains(raw, "*** Add File:") || strings.Contains(raw, "*** Delete File:") {
		return parseCodexApplyPatch(raw)
	}
	if strings.Contains(raw, "diff --git ") {
		return parseStandardUnifiedPatch(raw)
	}
	return nil
}

func parseCodexApplyPatch(raw string) []protocol.DiffFile {
	lines := strings.Split(raw, "\n")
	var out []protocol.DiffFile
	var cur *protocol.DiffFile
	var curHunk *protocol.DiffHunk
	storedLines := 0
	oldLine, newLine := 1, 1

	flushHunk := func() {
		if cur != nil && curHunk != nil && len(curHunk.Lines) > 0 {
			cur.Hunks = append(cur.Hunks, *curHunk)
		}
		curHunk = nil
	}
	flushFile := func() {
		flushHunk()
		if cur != nil && cur.Path != "" {
			out = append(out, *cur)
		}
		cur = nil
		storedLines = 0
	}
	ensureHunk := func(header string) {
		if curHunk == nil {
			if header == "" {
				header = "@@ -1 +1 @@"
			}
			curHunk = &protocol.DiffHunk{Header: header, Lines: []protocol.DiffLine{}}
		}
	}

	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "*** Begin Patch"), strings.HasPrefix(line, "*** End Patch"):
			if strings.HasPrefix(line, "*** End Patch") {
				flushFile()
			}
			continue
		case strings.HasPrefix(line, "*** Update File:"):
			flushFile()
			cur = &protocol.DiffFile{
				Path:   strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:")),
				Status: "modified",
				Hunks:  []protocol.DiffHunk{},
			}
			oldLine, newLine = 1, 1
			continue
		case strings.HasPrefix(line, "*** Add File:"):
			flushFile()
			cur = &protocol.DiffFile{
				Path:   strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:")),
				Status: "added",
				Hunks:  []protocol.DiffHunk{},
			}
			oldLine, newLine = 0, 1
			continue
		case strings.HasPrefix(line, "*** Delete File:"):
			flushFile()
			cur = &protocol.DiffFile{
				Path:   strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:")),
				Status: "deleted",
				Hunks:  []protocol.DiffHunk{},
			}
			oldLine, newLine = 1, 0
			continue
		case strings.HasPrefix(line, "*** Move to:"):
			if cur != nil {
				cur.Status = "renamed"
				if dst := strings.TrimSpace(strings.TrimPrefix(line, "*** Move to:")); dst != "" {
					cur.Path = dst
				}
			}
			continue
		case strings.HasPrefix(line, "*** End of File"):
			continue
		}

		if cur == nil {
			continue
		}
		if strings.HasPrefix(line, "@@") {
			flushHunk()
			curHunk = &protocol.DiffHunk{Header: line, Lines: []protocol.DiffLine{}}
			continue
		}
		if line == "" {
			continue
		}

		switch line[0] {
		case '+':
			nl := newLine
			newLine++
			cur.Additions++
			if storedLines < MaxTurnDiffLinesPerFile {
				ensureHunk("@@ -1 +1 @@")
				curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{Kind: "add", NewLine: &nl, Text: line})
				storedLines++
			}
		case '-':
			ol := oldLine
			oldLine++
			cur.Deletions++
			if storedLines < MaxTurnDiffLinesPerFile {
				ensureHunk("@@ -1 +1 @@")
				curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{Kind: "del", OldLine: &ol, Text: line})
				storedLines++
			}
		case ' ':
			ol, nl := oldLine, newLine
			oldLine++
			newLine++
			if storedLines < MaxTurnDiffLinesPerFile {
				ensureHunk("@@ -1 +1 @@")
				curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{Kind: "ctx", OldLine: &ol, NewLine: &nl, Text: line})
				storedLines++
			}
		}
	}
	flushFile()
	return out
}

func parseStandardUnifiedPatch(raw string) []protocol.DiffFile {
	lines := strings.Split(raw, "\n")
	var out []protocol.DiffFile
	var cur *protocol.DiffFile
	var curHunk *protocol.DiffHunk
	storedLines := 0
	oldLine, newLine := 1, 1

	flushHunk := func() {
		if cur != nil && curHunk != nil && len(curHunk.Lines) > 0 {
			cur.Hunks = append(cur.Hunks, *curHunk)
		}
		curHunk = nil
	}
	flushFile := func() {
		flushHunk()
		if cur != nil && cur.Path != "" {
			out = append(out, *cur)
		}
		cur = nil
		storedLines = 0
	}

	for _, line := range lines {
		if m := unifiedDiffGitRe.FindStringSubmatch(line); len(m) == 3 {
			flushFile()
			cur = &protocol.DiffFile{Path: m[2], Status: "modified", Hunks: []protocol.DiffHunk{}}
			continue
		}
		if cur == nil {
			continue
		}
		if curHunk == nil {
			switch {
			case strings.HasPrefix(line, "new file mode "):
				cur.Status = "added"
				continue
			case strings.HasPrefix(line, "deleted file mode "):
				cur.Status = "deleted"
				continue
			case strings.HasPrefix(line, "rename to "):
				cur.Status = "renamed"
				cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "rename to "))
				continue
			}
		}
		if m := unifiedHunkRe.FindStringSubmatch(line); len(m) >= 4 {
			flushHunk()
			oldLine, _ = strconv.Atoi(m[1])
			newLine, _ = strconv.Atoi(m[3])
			curHunk = &protocol.DiffHunk{Header: line, Lines: []protocol.DiffLine{}}
			continue
		}
		if curHunk == nil || line == "" {
			continue
		}
		switch line[0] {
		case '+':
			nl := newLine
			newLine++
			cur.Additions++
			if storedLines < MaxTurnDiffLinesPerFile {
				curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{Kind: "add", NewLine: &nl, Text: line})
				storedLines++
			}
		case '-':
			ol := oldLine
			oldLine++
			cur.Deletions++
			if storedLines < MaxTurnDiffLinesPerFile {
				curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{Kind: "del", OldLine: &ol, Text: line})
				storedLines++
			}
		case ' ':
			ol, nl := oldLine, newLine
			oldLine++
			newLine++
			if storedLines < MaxTurnDiffLinesPerFile {
				curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{Kind: "ctx", OldLine: &ol, NewLine: &nl, Text: line})
				storedLines++
			}
		}
	}
	flushFile()
	return out
}

func splitNormalizedLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	return strings.Split(norm, "\n")
}

func computeReplacementHunk(oldLines, newLines []string) (protocol.DiffHunk, int, int) {
	// Trim common prefix & suffix, retaining up to 2 context lines on each edge.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldRem := len(oldLines) - prefix
	newRem := len(newLines) - prefix
	suffix := 0
	for suffix < oldRem && suffix < newRem && oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}

	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]
	if len(oldMid) == 0 && len(newMid) == 0 {
		return protocol.DiffHunk{}, 0, 0
	}

	ctxBefore := min(prefix, 2)
	ctxAfter := min(suffix, 2)
	oldStart := prefix - ctxBefore + 1
	newStart := prefix - ctxBefore + 1
	oldCount := ctxBefore + len(oldMid) + ctxAfter
	newCount := ctxBefore + len(newMid) + ctxAfter

	diffLines := make([]protocol.DiffLine, 0, oldCount+newCount)
	ol, nl := oldStart, newStart

	for i := prefix - ctxBefore; i < prefix; i++ {
		o, n := ol, nl
		ol++
		nl++
		diffLines = append(diffLines, protocol.DiffLine{Kind: "ctx", OldLine: &o, NewLine: &n, Text: " " + oldLines[i]})
	}

	add, del := 0, 0
	if len(oldMid)*len(newMid) <= 40000 {
		ops := lcsDiffLines(oldMid, newMid)
		for _, op := range ops {
			switch op.kind {
			case "ctx":
				o, n := ol, nl
				ol++
				nl++
				diffLines = append(diffLines, protocol.DiffLine{Kind: "ctx", OldLine: &o, NewLine: &n, Text: " " + op.text})
			case "del":
				o := ol
				ol++
				del++
				diffLines = append(diffLines, protocol.DiffLine{Kind: "del", OldLine: &o, Text: "-" + op.text})
			case "add":
				n := nl
				nl++
				add++
				diffLines = append(diffLines, protocol.DiffLine{Kind: "add", NewLine: &n, Text: "+" + op.text})
			}
		}
	} else {
		for _, l := range oldMid {
			o := ol
			ol++
			del++
			diffLines = append(diffLines, protocol.DiffLine{Kind: "del", OldLine: &o, Text: "-" + l})
		}
		for _, l := range newMid {
			n := nl
			nl++
			add++
			diffLines = append(diffLines, protocol.DiffLine{Kind: "add", NewLine: &n, Text: "+" + l})
		}
	}

	sufStart := len(oldLines) - suffix
	for i := sufStart; i < sufStart+ctxAfter; i++ {
		o, n := ol, nl
		ol++
		nl++
		diffLines = append(diffLines, protocol.DiffLine{Kind: "ctx", OldLine: &o, NewLine: &n, Text: " " + oldLines[i]})
	}

	header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
	return protocol.DiffHunk{Header: header, Lines: diffLines}, add, del
}

type diffOp struct {
	kind string
	text string
}

func lcsDiffLines(a, b []string) []diffOp {
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	ops := make([]diffOp, 0, m+n)
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			ops = append(ops, diffOp{kind: "ctx", text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffOp{kind: "del", text: a[i]})
			i++
		} else {
			ops = append(ops, diffOp{kind: "add", text: b[j]})
			j++
		}
	}
	for ; i < m; i++ {
		ops = append(ops, diffOp{kind: "del", text: a[i]})
	}
	for ; j < n; j++ {
		ops = append(ops, diffOp{kind: "add", text: b[j]})
	}
	return ops
}

// TurnDiffAccumulator collects and merges file edit diffs across a single agent turn.
type TurnDiffAccumulator struct {
	order []string
	byKey map[string]*protocol.DiffFile
	lines map[string]int
}

func NewTurnDiffAccumulator() *TurnDiffAccumulator {
	return &TurnDiffAccumulator{
		byKey: make(map[string]*protocol.DiffFile),
		lines: make(map[string]int),
	}
}

func (a *TurnDiffAccumulator) Reset() {
	a.order = nil
	clear(a.byKey)
	clear(a.lines)
}

func (a *TurnDiffAccumulator) Add(files []protocol.DiffFile) {
	for _, f := range files {
		key := strings.TrimSpace(f.Path)
		if key == "" {
			continue
		}
		existing, ok := a.byKey[key]
		if !ok {
			cp := protocol.DiffFile{
				Path:      key,
				Status:    f.Status,
				Additions: f.Additions,
				Deletions: f.Deletions,
				Hunks:     []protocol.DiffHunk{},
			}
			if cp.Status == "" {
				cp.Status = "modified"
			}
			stored := 0
			for _, h := range f.Hunks {
				if stored >= MaxTurnDiffLinesPerFile {
					break
				}
				rem := MaxTurnDiffLinesPerFile - stored
				hl := h.Lines
				if len(hl) > rem {
					hl = hl[:rem]
				}
				cp.Hunks = append(cp.Hunks, protocol.DiffHunk{
					Header: h.Header,
					Lines:  append([]protocol.DiffLine(nil), hl...),
				})
				stored += len(hl)
			}
			a.order = append(a.order, key)
			a.byKey[key] = &cp
			a.lines[key] = stored
			continue
		}

		existing.Additions += f.Additions
		existing.Deletions += f.Deletions
		if f.Status == "deleted" {
			existing.Status = "deleted"
		}
		stored := a.lines[key]
		for _, h := range f.Hunks {
			if stored >= MaxTurnDiffLinesPerFile {
				break
			}
			rem := MaxTurnDiffLinesPerFile - stored
			hl := h.Lines
			if len(hl) > rem {
				hl = hl[:rem]
			}
			existing.Hunks = append(existing.Hunks, protocol.DiffHunk{
				Header: h.Header,
				Lines:  append([]protocol.DiffLine(nil), hl...),
			})
			stored += len(hl)
		}
		a.lines[key] = stored
	}
}

func (a *TurnDiffAccumulator) Build(cwd string) *protocol.DiffSummary {
	if len(a.order) == 0 {
		return nil
	}
	cleanCwd := strings.TrimSpace(cwd)
	totalAdd, totalDel := 0, 0
	files := make([]protocol.DiffFile, 0, min(len(a.order), MaxTurnDiffFiles))
	for i, key := range a.order {
		df := a.byKey[key]
		totalAdd += df.Additions
		totalDel += df.Deletions
		if i < MaxTurnDiffFiles {
			cp := *df
			cp.Path = normalizeDiffPath(cleanCwd, df.Path)
			files = append(files, cp)
		}
	}
	firstBase := filepath.Base(files[0].Path)
	summary := firstBase
	if len(a.order) > 1 {
		summary = fmt.Sprintf("%s 等 %d 个文件", firstBase, len(a.order))
	}
	return &protocol.DiffSummary{
		Summary:   summary,
		FileCount: len(a.order),
		Additions: totalAdd,
		Deletions: totalDel,
		Files:     files,
	}
}

func normalizeDiffPath(cwd, raw string) string {
	p := strings.TrimSpace(raw)
	if cwd != "" && filepath.IsAbs(p) {
		if rel, err := filepath.Rel(cwd, p); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(p)
}

// HistoryTurnCollector filters transcript ChatEntries for FetchHistory while attaching
// per-turn DiffSummary (computed from edit/write/patch tool calls) to each final assistant reply.
type HistoryTurnCollector struct {
	cwd                  string
	includeIntermediate  bool
	acc                  *TurnDiffAccumulator
	out                  []ChatEntry
}

func NewHistoryTurnCollector(cwd string, includeIntermediateAssistant bool) *HistoryTurnCollector {
	return &HistoryTurnCollector{
		cwd:                 cwd,
		includeIntermediate: includeIntermediateAssistant,
		acc:                 NewTurnDiffAccumulator(),
	}
}

func (c *HistoryTurnCollector) Push(e ChatEntry) {
	switch e.Role {
	case "user":
		c.acc.Reset()
		c.out = append(c.out, e)
	case "tool":
		if len(e.ToolDiffs) > 0 {
			c.acc.Add(e.ToolDiffs)
		}
	case "assistant":
		isFinal := e.IsFinal == nil || *e.IsFinal
		if isFinal {
			if e.DiffSummary == nil {
				e.DiffSummary = c.acc.Build(c.cwd)
			}
			c.acc.Reset()
			c.out = append(c.out, e)
		} else if c.includeIntermediate {
			c.out = append(c.out, e)
		}
	}
}

func (c *HistoryTurnCollector) Results(limit int) []ChatEntry {
	if limit > 0 && len(c.out) > limit {
		return c.out[len(c.out)-limit:]
	}
	return c.out
}
