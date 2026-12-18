package filepreview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fingergohappy/siligod/internal/protocol"
)

const (
	DefaultLimit           = 200
	MaxLimit               = 400
	MaxLineBytes           = 4096
	MaxExactCountSize      = 2 << 20    // 2 MiB
	TailWindowBytes        = 1 << 20    // 1 MiB for tail mode on >2MB files
	ImageReencodeThreshold = 400 * 1024 // 400 KiB
	MaxImagePayloadBytes   = 380 * 1024 // <= 380 KiB raw => <= ~507 KiB base64 (<= 512 KiB)
	MaxRawImageReadBytes   = 25 << 20   // 25 MiB safety cap
	MaxImageWidth          = 1440
	MaxCandidates          = 20
	SearchTimeout          = 200 * time.Millisecond
	MaxSearchDepth         = 12
)

// Request configures a read-only sliced file preview operation.
type Request struct {
	Path           string
	StartLine      int
	Limit          int
	HighlightStart int
	Mode           string // "slice" (default) | "tail"
}

var skipSearchDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"DerivedData":  true,
	".build":       true,
	"vendor":       true,
	"target":       true,
	"dist":         true,
	".next":        true,
	"build":        true,
	"Pods":         true,
	".cache":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
}

var imageExtMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

var knownBinaryExts = map[string]bool{
	".pdf": true, ".zip": true, ".gz": true, ".tar": true, ".tgz": true, ".xz": true, ".bz2": true, ".7z": true, ".rar": true,
	".dmg": true, ".ipa": true, ".apk": true, ".exe": true, ".dll": true, ".so": true, ".dylib": true, ".o": true, ".a": true,
	".wasm": true, ".sqlite": true, ".db": true, ".class": true, ".jar": true, ".pyc": true,
	".mp4": true, ".mov": true, ".mkv": true, ".avi": true, ".mp3": true, ".wav": true, ".flac": true, ".m4a": true,
	".ttf": true, ".otf": true, ".woff": true, ".woff2": true, ".ico": true, ".icns": true,
}

var extLanguage = map[string]string{
	".swift":    "swift",
	".go":       "go",
	".py":       "python",
	".pyw":      "python",
	".ts":       "typescript",
	".tsx":      "typescript",
	".mts":      "typescript",
	".cts":      "typescript",
	".js":       "javascript",
	".jsx":      "javascript",
	".mjs":      "javascript",
	".cjs":      "javascript",
	".rs":       "rust",
	".json":     "json",
	".jsonl":    "json",
	".yaml":     "yaml",
	".yml":      "yaml",
	".toml":     "toml",
	".sh":       "bash",
	".bash":     "bash",
	".zsh":      "bash",
	".sql":      "sql",
	".html":     "html",
	".htm":      "html",
	".css":      "css",
	".scss":     "css",
	".less":     "css",
	".c":        "c",
	".h":        "c",
	".cc":       "cpp",
	".cpp":      "cpp",
	".cxx":      "cpp",
	".hpp":      "cpp",
	".hh":       "cpp",
	".java":     "java",
	".kt":       "kotlin",
	".kts":      "kotlin",
	".rb":       "ruby",
	".xml":      "xml",
	".plist":    "xml",
	".svg":      "xml",
	".xcconfig": "text",
	".md":       "markdown",
	".markdown": "markdown",
}

// Read resolves req.Path relative to cwd and returns a safe, bounded FilePreviewResponse.
func Read(ctx context.Context, cwd string, req Request) protocol.FilePreviewResponse {
	cleanCwd := expandHome(cwd)
	rawPath := strings.TrimSpace(req.Path)
	rawPath = strings.TrimPrefix(rawPath, "file://")
	rawPath = expandHome(rawPath)

	limit := req.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "tail" {
		mode = "slice"
	}

	if rawPath == "" {
		return protocol.FilePreviewResponse{
			Path:        "",
			DisplayPath: "",
			FileName:    "",
			Kind:        "not_found",
		}
	}

	// Resolve path: absolute, relative with separator, or bare filename bounded search under cwd.
	var resolved string
	switch {
	case filepath.IsAbs(rawPath):
		resolved = filepath.Clean(rawPath)
	case strings.ContainsAny(rawPath, "/\\"):
		if cleanCwd != "" {
			resolved = filepath.Clean(filepath.Join(cleanCwd, rawPath))
		} else {
			resolved = filepath.Clean(rawPath)
		}
	default:
		if cleanCwd != "" {
			matches := findBareFilename(ctx, cleanCwd, rawPath)
			switch len(matches) {
			case 0:
				return protocol.FilePreviewResponse{
					Path:        rawPath,
					DisplayPath: rawPath,
					FileName:    rawPath,
					Kind:        "not_found",
				}
			case 1:
				resolved = matches[0]
			default:
				cands := make([]string, 0, len(matches))
				for _, m := range matches {
					cands = append(cands, relativeDisplayPath(cleanCwd, m))
				}
				return protocol.FilePreviewResponse{
					Path:        rawPath,
					DisplayPath: rawPath,
					FileName:    rawPath,
					Kind:        "ambiguous",
					Candidates:  cands,
				}
			}
		} else {
			resolved = filepath.Clean(rawPath)
		}
	}

	fileName := filepath.Base(resolved)
	displayPath := relativeDisplayPath(cleanCwd, resolved)

	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() {
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "not_found",
		}
	}

	f, err := os.Open(resolved)
	if err != nil {
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "not_found",
		}
	}
	defer f.Close()

	size := info.Size()
	sniffLen := int64(512)
	if size < sniffLen {
		sniffLen = size
	}
	sniff := make([]byte, sniffLen)
	if sniffLen > 0 {
		n, _ := io.ReadFull(f, sniff)
		sniff = sniff[:n]
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	mimeType := "text/plain; charset=utf-8"
	if len(sniff) > 0 {
		mimeType = http.DetectContentType(sniff)
	}

	// 1. Image files.
	if fallbackMIME, isImg := imageExtMIME[ext]; isImg {
		if !strings.HasPrefix(mimeType, "image/") {
			mimeType = fallbackMIME
		}
		return readImagePreview(resolved, displayPath, fileName, mimeType, size)
	}

	// 2. Non-image binary files.
	if isBinaryFile(sniff, ext, mimeType) {
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "binary",
			MimeType:    mimeType,
			Size:        size,
		}
	}

	// 3. Markdown or plain text / source code.
	kind := "text"
	lang := detectLanguage(resolved)
	if ext == ".md" || ext == ".markdown" {
		kind = "markdown"
		lang = "markdown"
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "not_found",
		}
	}

	resp := protocol.FilePreviewResponse{
		Path:        resolved,
		DisplayPath: displayPath,
		FileName:    fileName,
		Kind:        kind,
		Language:    lang,
		MimeType:    mimeType,
		Size:        size,
	}

	if mode == "tail" {
		fillTailSlice(f, size, limit, &resp)
		return resp
	}

	startLine := req.StartLine
	if startLine <= 0 && req.HighlightStart > 0 {
		startLine = req.HighlightStart - 30
		if startLine < 1 {
			startLine = 1
		}
	}
	if startLine <= 0 {
		startLine = 1
	}
	fillLineSlice(f, size, startLine, limit, &resp)
	return resp
}

func fillLineSlice(f *os.File, size int64, startLine, limit int, resp *protocol.FilePreviewResponse) {
	reader := bufio.NewReaderSize(f, 32*1024)
	endTarget := startLine + limit - 1
	collected := make([]string, 0, min(limit, 64))
	lineNo := 0
	hasMoreAfter := false
	truncatedAny := false
	stoppedEarly := false

	for {
		line, trunc, eof, err := readBoundedLine(reader, MaxLineBytes)
		if err != nil {
			break
		}
		if eof && line == "" {
			break
		}
		lineNo++
		if lineNo >= startLine && lineNo <= endTarget {
			if trunc {
				truncatedAny = true
			}
			collected = append(collected, line)
		} else if lineNo == endTarget+1 {
			hasMoreAfter = true
			if size > MaxExactCountSize {
				stoppedEarly = true
				break
			}
		}
		if eof {
			break
		}
	}

	resp.StartLine = startLine
	if len(collected) > 0 {
		resp.EndLine = startLine + len(collected) - 1
	} else {
		resp.EndLine = 0
	}
	resp.HasMoreBefore = startLine > 1 && len(collected) > 0
	resp.HasMoreAfter = hasMoreAfter
	resp.TruncatedLines = truncatedAny
	resp.Content = strings.Join(collected, "\n")
	if size > MaxExactCountSize || stoppedEarly {
		resp.TotalLines = -1
	} else {
		resp.TotalLines = lineNo
	}
}

func fillTailSlice(f *os.File, size int64, limit int, resp *protocol.FilePreviewResponse) {
	if size == 0 {
		resp.StartLine = 1
		resp.EndLine = 0
		resp.TotalLines = 0
		return
	}

	seekPos := int64(0)
	if size > MaxExactCountSize {
		seekPos = size - TailWindowBytes
		if seekPos < 0 {
			seekPos = 0
		}
		if seekPos > 0 {
			_, _ = f.Seek(seekPos, io.SeekStart)
		}
	}

	reader := bufio.NewReaderSize(f, 32*1024)
	if seekPos > 0 {
		// Discard partial first line after mid-file seek.
		_, _, _, _ = readBoundedLine(reader, MaxLineBytes)
	}

	ring := make([]string, 0, limit)
	truncRing := make([]bool, 0, limit)
	seen := 0
	for {
		line, trunc, eof, err := readBoundedLine(reader, MaxLineBytes)
		if err != nil {
			break
		}
		if eof && line == "" {
			break
		}
		seen++
		if len(ring) < limit {
			ring = append(ring, line)
			truncRing = append(truncRing, trunc)
		} else {
			idx := (seen - 1) % limit
			ring[idx] = line
			truncRing[idx] = trunc
		}
		if eof {
			break
		}
	}

	// Linearize ring buffer in chronological order.
	ordered := make([]string, 0, len(ring))
	truncatedAny := false
	if seen <= limit {
		ordered = ring
		for _, tr := range truncRing {
			if tr {
				truncatedAny = true
				break
			}
		}
	} else {
		startIdx := seen % limit
		for i := 0; i < limit; i++ {
			idx := (startIdx + i) % limit
			ordered = append(ordered, ring[idx])
			if truncRing[idx] {
				truncatedAny = true
			}
		}
	}

	resp.TruncatedLines = truncatedAny
	resp.Content = strings.Join(ordered, "\n")
	resp.HasMoreAfter = false
	if size > MaxExactCountSize {
		resp.TotalLines = -1
		resp.StartLine = 1
		resp.EndLine = len(ordered)
		resp.HasMoreBefore = seekPos > 0 || seen > limit
	} else {
		resp.TotalLines = seen
		if len(ordered) == 0 {
			resp.StartLine = 1
			resp.EndLine = 0
			resp.HasMoreBefore = false
		} else {
			resp.StartLine = seen - len(ordered) + 1
			resp.EndLine = seen
			resp.HasMoreBefore = resp.StartLine > 1
		}
	}
}

// readBoundedLine reads one line from r, keeping at most maxBytes bytes (valid UTF-8)
// and discarding any remaining bytes on the same line until '\n' or EOF.
func readBoundedLine(r *bufio.Reader, maxBytes int) (line string, truncated bool, eof bool, err error) {
	var buf []byte
	for {
		frag, rerr := r.ReadSlice('\n')
		if len(frag) > 0 {
			hasNL := frag[len(frag)-1] == '\n'
			content := frag
			if hasNL {
				content = content[:len(content)-1]
			}
			if !truncated {
				rem := maxBytes - len(buf)
				if len(content) <= rem {
					buf = append(buf, content...)
				} else {
					if rem > 0 {
						buf = append(buf, content[:rem]...)
					}
					truncated = true
				}
			}
			if hasNL {
				break
			}
		}
		if rerr == bufio.ErrBufferFull {
			continue
		}
		if rerr == io.EOF {
			eof = true
			break
		}
		if rerr != nil {
			return "", false, false, rerr
		}
		break
	}
	buf = bytes.TrimRight(buf, "\r")
	if truncated {
		for len(buf) > 0 && !utf8.Valid(buf) {
			buf = buf[:len(buf)-1]
		}
	}
	return string(buf), truncated, eof, nil
}

func readImagePreview(resolved, displayPath, fileName, mimeType string, size int64) protocol.FilePreviewResponse {
	if size > MaxRawImageReadBytes {
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "binary",
			MimeType:    mimeType,
			Size:        size,
		}
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "not_found",
		}
	}
	if len(raw) <= ImageReencodeThreshold {
		b64 := base64.StdEncoding.EncodeToString(raw)
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "image",
			MimeType:    mimeType,
			Size:        size,
			ImageBase64: &b64,
		}
	}

	// Image > 400 KiB: decode, resize to max width 1440px, and re-encode as JPEG <= 512 KiB base64.
	img, _, decErr := image.Decode(bytes.NewReader(raw))
	if decErr != nil {
		// e.g. WebP > 400 KiB without decoder: if still within base64 budget return raw, else binary.
		if len(raw) <= MaxImagePayloadBytes {
			b64 := base64.StdEncoding.EncodeToString(raw)
			return protocol.FilePreviewResponse{
				Path:        resolved,
				DisplayPath: displayPath,
				FileName:    fileName,
				Kind:        "image",
				MimeType:    mimeType,
				Size:        size,
				ImageBase64: &b64,
			}
		}
		return protocol.FilePreviewResponse{
			Path:        resolved,
			DisplayPath: displayPath,
			FileName:    fileName,
			Kind:        "binary",
			MimeType:    mimeType,
			Size:        size,
		}
	}

	encoded := compressImageToJPEG(img, MaxImageWidth, MaxImagePayloadBytes)
	b64 := base64.StdEncoding.EncodeToString(encoded)
	return protocol.FilePreviewResponse{
		Path:        resolved,
		DisplayPath: displayPath,
		FileName:    fileName,
		Kind:        "image",
		MimeType:    "image/jpeg",
		Size:        size,
		ImageBase64: &b64,
	}
}

func compressImageToJPEG(src image.Image, maxWidth, maxBytes int) []byte {
	widths := []int{maxWidth, 1024, 768}
	qualities := []int{82, 70, 55}
	var last []byte
	for _, w := range widths {
		scaled := resizeImageBilinear(src, w)
		for _, q := range qualities {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: q}); err == nil {
				last = out.Bytes()
				if len(last) <= maxBytes {
					return last
				}
			}
		}
	}
	return last
}

// resizeImageBilinear proportionally downscales src so width <= maxWidth using pure-Go bilinear interpolation.
func resizeImageBilinear(src image.Image, maxWidth int) image.Image {
	b := src.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()
	if srcW <= 0 || srcH <= 0 || srcW <= maxWidth {
		return src
	}
	dstW := maxWidth
	dstH := int(float64(srcH) * float64(dstW) / float64(srcW))
	if dstH < 1 {
		dstH = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW-1) / float64(max(dstW-1, 1))
	yRatio := float64(srcH-1) / float64(max(dstH-1, 1))

	for y := 0; y < dstH; y++ {
		sy := float64(y) * yRatio
		y0 := int(sy)
		y1 := min(y0+1, srcH-1)
		wy := sy - float64(y0)
		for x := 0; x < dstW; x++ {
			sx := float64(x) * xRatio
			x0 := int(sx)
			x1 := min(x0+1, srcW-1)
			wx := sx - float64(x0)

			r00, g00, b00, _ := src.At(b.Min.X+x0, b.Min.Y+y0).RGBA()
			r10, g10, b10, _ := src.At(b.Min.X+x1, b.Min.Y+y0).RGBA()
			r01, g01, b01, _ := src.At(b.Min.X+x0, b.Min.Y+y1).RGBA()
			r11, g11, b11, _ := src.At(b.Min.X+x1, b.Min.Y+y1).RGBA()

			interp := func(c00, c10, c01, c11 uint32) uint8 {
				top := float64(c00)*(1-wx) + float64(c10)*wx
				bot := float64(c01)*(1-wx) + float64(c11)*wx
				v := (top*(1-wy) + bot*wy) / 257.0
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v + 0.5)
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: interp(r00, r10, r01, r11),
				G: interp(g00, g10, g01, g11),
				B: interp(b00, b10, b01, b11),
				A: 255,
			})
		}
	}
	return dst
}

func isBinaryFile(sniff []byte, ext, mimeType string) bool {
	if bytes.IndexByte(sniff, 0) >= 0 {
		return true
	}
	if knownBinaryExts[ext] {
		return true
	}
	if len(sniff) == 0 {
		return false
	}
	if _, knownText := extLanguage[ext]; knownText {
		return false
	}
	if strings.HasPrefix(mimeType, "application/octet-stream") {
		nonPrintable := 0
		for _, b := range sniff {
			if b < 0x09 || (b > 0x0d && b < 0x20) {
				nonPrintable++
			}
		}
		if nonPrintable*10 > len(sniff)*3 {
			return true
		}
	}
	return false
}

func detectLanguage(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if lang, ok := extLanguage[ext]; ok {
		return lang
	}
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "makefile", "gnumakefile":
		return "bash"
	case "dockerfile":
		return "text"
	}
	return "text"
}

func findBareFilename(ctx context.Context, root, targetName string) []string {
	searchCtx, cancel := context.WithTimeout(ctx, SearchTimeout)
	defer cancel()

	var matches []string
	rootClean := filepath.Clean(root)
	_ = filepath.WalkDir(rootClean, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if searchCtx.Err() != nil {
			return fs.SkipAll
		}
		if p != rootClean {
			rel, rerr := filepath.Rel(rootClean, p)
			if rerr == nil {
				depth := strings.Count(rel, string(filepath.Separator)) + 1
				if d.IsDir() {
					if skipSearchDirs[d.Name()] || depth > MaxSearchDepth {
						return filepath.SkipDir
					}
					return nil
				}
				if depth > MaxSearchDepth+1 {
					return nil
				}
			}
		}
		if !d.IsDir() && d.Name() == targetName {
			matches = append(matches, p)
			if len(matches) >= MaxCandidates {
				return fs.SkipAll
			}
		}
		return nil
	})

	sort.Slice(matches, func(i, j int) bool {
		ri := relativeDisplayPath(rootClean, matches[i])
		rj := relativeDisplayPath(rootClean, matches[j])
		if len(ri) != len(rj) {
			return len(ri) < len(rj)
		}
		return ri < rj
	})
	if len(matches) > MaxCandidates {
		matches = matches[:MaxCandidates]
	}
	return matches
}

func relativeDisplayPath(cwd, full string) string {
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, full); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return full
}

func expandHome(p string) string {
	clean := strings.TrimSpace(p)
	if clean == "~" {
		h, _ := os.UserHomeDir()
		return h
	}
	if strings.HasPrefix(clean, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, clean[2:])
	}
	return clean
}
