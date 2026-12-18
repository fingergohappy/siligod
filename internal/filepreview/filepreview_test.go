package filepreview

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilePreviewSliceHighlightTailAndLimits(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src := filepath.Join(dir, "Views", "ChatStreamView.swift")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for i := 1; i <= 120; i++ {
		sb.WriteString(fmt.Sprintf("let line%d = %d\n", i, i))
	}
	if err := os.WriteFile(src, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. highlightStart auto-centering (max(1, 50-30) = 20) + limit clamping.
	r := Read(ctx, dir, Request{Path: "Views/ChatStreamView.swift", HighlightStart: 50, Limit: 25})
	if r.Kind != "text" || r.Language != "swift" || r.DisplayPath != "Views/ChatStreamView.swift" {
		t.Fatalf("unexpected meta: %+v", r)
	}
	if r.TotalLines != 120 || r.StartLine != 20 || r.EndLine != 44 || !r.HasMoreBefore || !r.HasMoreAfter {
		t.Fatalf("unexpected slice bounds: total=%d start=%d end=%d before=%v after=%v",
			r.TotalLines, r.StartLine, r.EndLine, r.HasMoreBefore, r.HasMoreAfter)
	}
	if !strings.HasPrefix(r.Content, "let line20 = 20\n") || !strings.HasSuffix(r.Content, "let line44 = 44") {
		t.Fatalf("unexpected content bounds: %q", r.Content)
	}

	// 2. mode="tail" reads last N lines with exact totalLines.
	rt := Read(ctx, dir, Request{Path: src, Limit: 10, Mode: "tail"})
	if rt.TotalLines != 120 || rt.StartLine != 111 || rt.EndLine != 120 || !rt.HasMoreBefore || rt.HasMoreAfter {
		t.Fatalf("unexpected tail bounds: %+v", rt)
	}
	if !strings.HasPrefix(rt.Content, "let line111 = 111\n") || !strings.HasSuffix(rt.Content, "let line120 = 120") {
		t.Fatalf("unexpected tail content: %q", rt.Content)
	}

	// 3. Oversized line > 4096 bytes sets truncatedLines=true.
	longFile := filepath.Join(dir, "long.go")
	longLine := "package main // " + strings.Repeat("a", 5000) + "\nfunc main() {}\n"
	_ = os.WriteFile(longFile, []byte(longLine), 0o600)
	rl := Read(ctx, dir, Request{Path: longFile, StartLine: 1, Limit: 10})
	if !rl.TruncatedLines || rl.Language != "go" || rl.TotalLines != 2 {
		t.Fatalf("expected truncatedLines=true, lang=go, total=2; got %+v", rl)
	}
	first := strings.SplitN(rl.Content, "\n", 2)[0]
	if len(first) > MaxLineBytes {
		t.Fatalf("expected first line <= %d bytes, got %d", MaxLineBytes, len(first))
	}

	// 4. Large file > 2MB skips full line count (totalLines=-1) and sets hasMoreAfter=true.
	bigFile := filepath.Join(dir, "big.log")
	chunk := strings.Repeat("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde\n", 40000) // ~2.56 MB
	_ = os.WriteFile(bigFile, []byte(chunk), 0o600)
	rb := Read(ctx, dir, Request{Path: bigFile, StartLine: 1, Limit: 50})
	if rb.TotalLines != -1 || !rb.HasMoreAfter || rb.EndLine != 50 {
		t.Fatalf("expected totalLines=-1, hasMoreAfter=true, endLine=50 for >2MB file; got total=%d after=%v end=%d",
			rb.TotalLines, rb.HasMoreAfter, rb.EndLine)
	}
}

func TestFilePreviewMarkdownBinaryImageAndDisambiguation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// 1. Markdown detection.
	mdPath := filepath.Join(dir, "README.md")
	_ = os.WriteFile(mdPath, []byte("# Title\n\nHello\n"), 0o600)
	rmd := Read(ctx, dir, Request{Path: "README.md"})
	if rmd.Kind != "markdown" || rmd.Language != "markdown" || rmd.TotalLines != 3 {
		t.Fatalf("expected markdown kind, got %+v", rmd)
	}

	// 2. Binary file detection (NUL byte).
	binPath := filepath.Join(dir, "blob.dat")
	_ = os.WriteFile(binPath, []byte{0x7f, 'E', 'L', 'F', 0x00, 0x01, 0x02}, 0o600)
	rbin := Read(ctx, dir, Request{Path: binPath})
	if rbin.Kind != "binary" || rbin.Content != "" || rbin.Size != 7 {
		t.Fatalf("expected binary kind with empty content, got %+v", rbin)
	}

	// 3. Small PNG image (<400KB) returns raw base64.
	smallImgPath := filepath.Join(dir, "small.png")
	smallImg := image.NewRGBA(image.Rect(0, 0, 16, 16))
	var smallBuf bytes.Buffer
	_ = png.Encode(&smallBuf, smallImg)
	_ = os.WriteFile(smallImgPath, smallBuf.Bytes(), 0o600)
	rImgSmall := Read(ctx, dir, Request{Path: smallImgPath})
	if rImgSmall.Kind != "image" || rImgSmall.ImageBase64 == nil || *rImgSmall.ImageBase64 == "" {
		t.Fatalf("expected image with base64, got %+v", rImgSmall)
	}

	// 4. Large noisy PNG (>400KB, wider than 1440px) is resized to <=1440px JPEG and base64 <= 512KB.
	bigImgPath := filepath.Join(dir, "big.png")
	bigImg := image.NewRGBA(image.Rect(0, 0, 1800, 900))
	var seed uint32 = 0x12345678
	for y := 0; y < 900; y++ {
		for x := 0; x < 1800; x++ {
			seed = seed*1664525 + 1013904223
			bigImg.SetRGBA(x, y, color.RGBA{
				R: uint8(seed >> 24),
				G: uint8(seed >> 16),
				B: uint8(seed >> 8),
				A: 255,
			})
		}
	}
	var bigBuf bytes.Buffer
	_ = png.Encode(&bigBuf, bigImg)
	if bigBuf.Len() <= ImageReencodeThreshold {
		t.Fatalf("test setup error: expected big PNG > %d bytes, got %d", ImageReencodeThreshold, bigBuf.Len())
	}
	_ = os.WriteFile(bigImgPath, bigBuf.Bytes(), 0o600)
	rImgBig := Read(ctx, dir, Request{Path: bigImgPath})
	if rImgBig.Kind != "image" || rImgBig.MimeType != "image/jpeg" || rImgBig.ImageBase64 == nil {
		t.Fatalf("expected re-encoded JPEG image, got kind=%s mime=%s hasB64=%v", rImgBig.Kind, rImgBig.MimeType, rImgBig.ImageBase64 != nil)
	}
	if len(*rImgBig.ImageBase64) > 512*1024 {
		t.Fatalf("expected base64 <= 512KB, got %d bytes", len(*rImgBig.ImageBase64))
	}
	decoded, err := base64.StdEncoding.DecodeString(*rImgBig.ImageBase64)
	if err != nil {
		t.Fatalf("decode imageBase64: %v", err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(decoded))
	if err != nil {
		t.Fatalf("decode JPEG config: %v", err)
	}
	if cfg.Width > MaxImageWidth {
		t.Fatalf("expected resized width <= %d, got %d", MaxImageWidth, cfg.Width)
	}

	// 5. Bare filename search: unique match, ambiguous match, and skipping node_modules/.git.
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "a"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "pkg", "b"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "node_modules", "ignored"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a", "Unique.swift"), []byte("struct Unique {}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "node_modules", "ignored", "Unique.swift"), []byte("ignored\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "a", "Dup.go"), []byte("package a\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "pkg", "b", "Dup.go"), []byte("package b\n"), 0o600)

	rUnique := Read(ctx, dir, Request{Path: "Unique.swift"})
	if rUnique.Kind != "text" || rUnique.DisplayPath != "pkg/a/Unique.swift" {
		t.Fatalf("expected unique match pkg/a/Unique.swift (skipping node_modules), got %+v", rUnique)
	}
	rAmb := Read(ctx, dir, Request{Path: "Dup.go"})
	if rAmb.Kind != "ambiguous" || len(rAmb.Candidates) != 2 {
		t.Fatalf("expected ambiguous with 2 candidates, got %+v", rAmb)
	}
	rMiss := Read(ctx, dir, Request{Path: "NoSuchFile.rs"})
	if rMiss.Kind != "not_found" {
		t.Fatalf("expected not_found, got %+v", rMiss)
	}
}
