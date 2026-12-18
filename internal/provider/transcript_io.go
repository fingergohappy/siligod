package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	MaxTailBytes        = 4 << 20  // 4 MiB
	MaxHistoryTailBytes = 32 << 20 // 32 MiB streaming history window
	MaxIncrementalBytes = 8 << 20  // 8 MiB
	MaxSingleLineBytes  = 32 << 20 // 32 MiB
)

// StreamCursor tracks byte offset (and optional provider step index & mtime) into a specific transcript file.
type StreamCursor struct {
	File            string `json:"file"`
	Offset          int64  `json:"offset"`
	LastStepIndex   *int   `json:"lastStepIndex,omitempty"`
	ModTimeUnixNano int64  `json:"modTimeNs,omitempty"`
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Clone returns a deep copy of StreamCursor.
func (c StreamCursor) Clone() StreamCursor {
	return StreamCursor{
		File:            c.File,
		Offset:          c.Offset,
		LastStepIndex:   cloneIntPtr(c.LastStepIndex),
		ModTimeUnixNano: c.ModTimeUnixNano,
	}
}

// Equal reports whether c and other represent the exact same cursor state.
func (c *StreamCursor) Equal(other *StreamCursor) bool {
	if c == nil || other == nil {
		return c == other
	}
	if c.File != other.File || c.Offset != other.Offset || c.ModTimeUnixNano != other.ModTimeUnixNano {
		return false
	}
	if (c.LastStepIndex == nil) != (other.LastStepIndex == nil) {
		return false
	}
	if c.LastStepIndex != nil && *c.LastStepIndex != *other.LastStepIndex {
		return false
	}
	return true
}

// IncrementalReadResult is returned by ReadIncremental.
type IncrementalReadResult struct {
	Cursor          StreamCursor
	Lines           []string
	LineEndOffsets  []int64
	Fresh           bool
	Truncated       bool
	ModifiedInPlace bool
	ModTimeUnixNano int64
}

var (
	whitespaceRe  = regexp.MustCompile(`\s+`)
	stepIndexRe   = regexp.MustCompile(`"step_index"\s*:\s*(\d+)`)
	frontmatterRe = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---(?:\r?\n(.*))?`)
	indentRe      = regexp.MustCompile(`^[ \t]+`)
)

// ClipLine collapses whitespace and truncates safely by Unicode runes (never splitting UTF-8).
func ClipLine(s string, maxRunes int) string {
	clean := strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
	if maxRunes <= 0 {
		maxRunes = 80
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	return string(runes[:maxRunes-1]) + "…"
}

// ParseMaybeJSON unmarshals s if it looks like a JSON object or array, else returns raw.
func ParseMaybeJSON(raw any) any {
	s, ok := raw.(string)
	if !ok {
		return raw
	}
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return raw
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return raw
	}
	return parsed
}

// ReadTailLines reads the last maxLines non-empty lines from path (bounded by MaxTailBytes).
func ReadTailLines(path string, maxLines int) []string {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	size := info.Size()
	start := size - MaxTailBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return nil
	}
	lines := strings.Split(string(buf[:n]), "\n")
	if start > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	filtered := make([]string, 0, len(lines))
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			filtered = append(filtered, l)
		}
	}
	if maxLines > 0 && len(filtered) > maxLines {
		filtered = filtered[len(filtered)-maxLines:]
	}
	return filtered
}

// ReadCompleteTailLinesWithOffsets reads up to maxLines complete newline-terminated non-empty lines
// from the tail of path (bounded by MaxTailBytes) and returns them alongside each line's exact end
// byte offset (immediately after its '\n'), the base byte offset immediately before lines[0], and
// the file's mtime in Unix nanoseconds. Any partial trailing line without '\n' is excluded.
func ReadCompleteTailLinesWithOffsets(path string, maxLines int) (lines []string, endOffsets []int64, baseOffset int64, modTimeNs int64) {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return nil, nil, 0, 0
	}
	modTimeNs = info.ModTime().UnixNano()
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, modTimeNs
	}
	defer f.Close()

	size := info.Size()
	start := size - MaxTailBytes
	if start < 0 {
		start = 0
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return nil, nil, 0, modTimeNs
	}
	data := buf[:n]
	pos := 0
	if start > 0 {
		firstNL := bytes.IndexByte(data, '\n')
		if firstNL < 0 {
			return nil, nil, 0, modTimeNs
		}
		pos = firstNL + 1
	}
	baseOffset = start + int64(pos)
	for pos < len(data) {
		relNL := bytes.IndexByte(data[pos:], '\n')
		if relNL < 0 {
			break
		}
		lineBytes := bytes.TrimRight(data[pos:pos+relNL], "\r")
		nextPos := pos + relNL + 1
		if len(bytes.TrimSpace(lineBytes)) > 0 {
			lines = append(lines, string(lineBytes))
			endOffsets = append(endOffsets, start+int64(nextPos))
		}
		pos = nextPos
	}
	if maxLines > 0 && len(lines) > maxLines {
		cut := len(lines) - maxLines
		baseOffset = endOffsets[cut-1]
		lines = lines[cut:]
		endOffsets = endOffsets[cut:]
	}
	return lines, endOffsets, baseOffset, modTimeNs
}

// ReadCompleteTailLines reads up to maxLines complete newline-terminated non-empty lines from the
// tail of path (bounded by MaxTailBytes) and returns them alongside the byte offset immediately
// after the final newline.
func ReadCompleteTailLines(path string, maxLines int) ([]string, int64) {
	lines, endOffsets, _, _ := ReadCompleteTailLinesWithOffsets(path, maxLines)
	if len(endOffsets) == 0 {
		return lines, 0
	}
	return lines, endOffsets[len(endOffsets)-1]
}

// StreamTailLines streams non-empty lines from the last maxTailBytes of path using a constant
// 64 KiB buffer, allowing large multi-megabyte JSONL transcripts to be scanned without heap spikes.
func StreamTailLines(path string, maxTailBytes int64, fn func(line string)) {
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	if maxTailBytes <= 0 {
		maxTailBytes = MaxHistoryTailBytes
	}
	start := info.Size() - maxTailBytes
	if start < 0 {
		start = 0
	}
	if start > 0 {
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return
		}
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	if start > 0 {
		// Discard partial first line when seeking mid-file.
		_, _ = reader.ReadString('\n')
	}
	for {
		line, readErr := reader.ReadString('\n')
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			fn(trimmed)
		}
		if readErr != nil {
			break
		}
	}
}

// ReadIncremental reads complete newline-terminated JSONL lines appended after cursor.Offset.
func ReadIncremental(file string, cursor *StreamCursor, maxChunkBytes int64) *IncrementalReadResult {
	info, err := os.Stat(file)
	if err != nil {
		return nil
	}
	size := info.Size()
	mtimeNs := info.ModTime().UnixNano()
	// Transient O_TRUNC empty state while an agent rewrites the transcript in place:
	// preserve the existing cursor and wait for the next tick.
	if cursor != nil && cursor.File == file && cursor.Offset > 0 && size == 0 {
		return &IncrementalReadResult{
			Cursor:          cursor.Clone(),
			Fresh:           false,
			ModTimeUnixNano: mtimeNs,
		}
	}
	if cursor == nil || cursor.File != file {
		return &IncrementalReadResult{
			Cursor:          StreamCursor{File: file, Offset: size, ModTimeUnixNano: mtimeNs},
			Fresh:           true,
			ModTimeUnixNano: mtimeNs,
		}
	}
	if cursor.Offset > size {
		return &IncrementalReadResult{
			Cursor: StreamCursor{
				File:            file,
				Offset:          size,
				LastStepIndex:   cloneIntPtr(cursor.LastStepIndex),
				ModTimeUnixNano: mtimeNs,
			},
			Fresh:           true,
			Truncated:       true,
			ModTimeUnixNano: mtimeNs,
		}
	}
	if cursor.Offset == size {
		modInPlace := cursor.ModTimeUnixNano != 0 && mtimeNs != cursor.ModTimeUnixNano
		nextCur := cursor.Clone()
		nextCur.ModTimeUnixNano = mtimeNs
		return &IncrementalReadResult{
			Cursor:          nextCur,
			Fresh:           false,
			ModifiedInPlace: modInPlace,
			ModTimeUnixNano: mtimeNs,
		}
	}

	if maxChunkBytes <= 0 {
		maxChunkBytes = MaxIncrementalBytes
	}
	if maxChunkBytes < 1024 {
		maxChunkBytes = 1024
	}
	remaining := size - cursor.Offset
	readLen := remaining
	if readLen > maxChunkBytes {
		readLen = maxChunkBytes
	}

	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()

	buf := make([]byte, readLen)
	n, err := f.ReadAt(buf, cursor.Offset)
	if err != nil && err != io.EOF {
		return nil
	}
	data := buf[:n]
	lastNL := bytes.LastIndexByte(data, '\n')
	if lastNL < 0 && readLen < remaining && readLen < MaxSingleLineBytes {
		giantLen := remaining
		if giantLen > MaxSingleLineBytes {
			giantLen = MaxSingleLineBytes
		}
		buf2 := make([]byte, giantLen)
		n2, err2 := f.ReadAt(buf2, cursor.Offset)
		if err2 != nil && err2 != io.EOF {
			return nil
		}
		data = buf2[:n2]
		lastNL = bytes.LastIndexByte(data, '\n')
	}
	if lastNL < 0 {
		return &IncrementalReadResult{
			Cursor:          cursor.Clone(),
			Fresh:           false,
			ModTimeUnixNano: mtimeNs,
		}
	}

	consumed := int64(lastNL + 1)
	var lines []string
	var endOffsets []int64
	pos := 0
	for pos < len(data) {
		relNL := bytes.IndexByte(data[pos:], '\n')
		if relNL < 0 {
			break
		}
		lineBytes := bytes.TrimRight(data[pos:pos+relNL], "\r")
		nextPos := pos + relNL + 1
		if len(bytes.TrimSpace(lineBytes)) > 0 {
			lines = append(lines, string(lineBytes))
			endOffsets = append(endOffsets, cursor.Offset+int64(nextPos))
		}
		pos = nextPos
	}
	return &IncrementalReadResult{
		Cursor: StreamCursor{
			File:            file,
			Offset:          cursor.Offset + consumed,
			LastStepIndex:   cloneIntPtr(cursor.LastStepIndex),
			ModTimeUnixNano: mtimeNs,
		},
		Lines:           lines,
		LineEndOffsets:  endOffsets,
		Fresh:           false,
		ModTimeUnixNano: mtimeNs,
	}
}

// FindRecordsByStepIndex streams a transcript_full.jsonl file using bufio.Reader (no 64KB scanner cap)
// to back-lookup truncated agy records by step_index.
func FindRecordsByStepIndex(file string, wanted map[int]struct{}) map[int]map[string]any {
	found := make(map[int]map[string]any)
	if len(wanted) == 0 {
		return found
	}
	f, err := os.Open(file)
	if err != nil {
		return found
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	for len(found) < len(wanted) {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				prefix := trimmed
				if len(prefix) > 200 {
					prefix = prefix[:200]
				}
				if m := stepIndexRe.FindStringSubmatch(prefix); len(m) == 2 {
					if idx, convErr := strconv.Atoi(m[1]); convErr == nil {
						if _, need := wanted[idx]; need {
							var rec map[string]any
							if json.Unmarshal([]byte(trimmed), &rec) == nil {
								found[idx] = rec
							}
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	return found
}

// FrontmatterMeta holds extracted YAML frontmatter fields for skills/prompts discovery.
type FrontmatterMeta struct {
	Name          string
	Description   string
	FirstBodyLine string
}

// ExtractFrontmatter parses lightweight YAML frontmatter from a Markdown skill/command file.
func ExtractFrontmatter(filePath string) FrontmatterMeta {
	rawBytes, err := os.ReadFile(filePath)
	if err != nil {
		return FrontmatterMeta{}
	}
	raw := string(rawBytes)
	if len(raw) > 2500 {
		raw = string([]rune(raw)[:min(len([]rune(raw)), 2500)])
	}

	m := frontmatterRe.FindStringSubmatch(raw)
	bodyAfter := raw
	if len(m) >= 3 {
		bodyAfter = m[2]
	}

	var firstBody string
	for _, l := range strings.Split(strings.ReplaceAll(bodyAfter, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "#") {
			firstBody = ClipLine(t, 70)
			break
		}
	}

	if len(m) < 2 {
		return FrontmatterMeta{FirstBodyLine: firstBody}
	}

	fmBody := m[1]
	name := extractFrontmatterField(fmBody, "name")
	desc := extractFrontmatterField(fmBody, "description")
	if desc != "" {
		desc = ClipLine(desc, 70)
	}
	return FrontmatterMeta{
		Name:          name,
		Description:   desc,
		FirstBodyLine: firstBody,
	}
}

func extractFrontmatterField(body, field string) string {
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(field) + `:\s*(.*)$`)
	loc := re.FindStringSubmatchIndex(body)
	if loc == nil {
		return ""
	}
	val := strings.TrimSpace(body[loc[2]:loc[3]])
	if val == "|" || val == ">" || val == "|-" || val == ">-" {
		rest := strings.Split(strings.ReplaceAll(body[loc[1]:], "\r\n", "\n"), "\n")
		var collected []string
		for _, l := range rest {
			if strings.TrimSpace(l) == "" {
				continue
			}
			if !indentRe.MatchString(l) {
				break
			}
			collected = append(collected, strings.TrimSpace(l))
			if len(strings.Join(collected, " ")) >= 80 {
				break
			}
		}
		val = strings.Join(collected, " ")
	}
	val = strings.TrimSpace(val)
	if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
		val = val[1 : len(val)-1]
	}
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(val, " "))
}
