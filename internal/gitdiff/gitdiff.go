package gitdiff

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fingergohappy/siligod/internal/protocol"
)

const maxUntrackedBytes = 256 * 1024

var (
	diffGitRe = regexp.MustCompile(`^diff --git a/(.+?) b/(.+)$`)
	hunkRe    = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
)

// ReadBranchFast reads the active git branch directly from .git/HEAD (supporting both
// normal repos and git worktrees where .git is a gitdir pointer file) with zero subprocesses.
func ReadBranchFast(cwd string) string {
	dir := expandHome(cwd)
	if dir == "" {
		return ""
	}
	cur := dir
	for i := 0; i < 16; i++ {
		gitPath := filepath.Join(cur, ".git")
		info, err := os.Stat(gitPath)
		if err == nil {
			gitDir := gitPath
			if !info.IsDir() {
				raw, err := os.ReadFile(gitPath)
				if err != nil {
					return ""
				}
				line := strings.TrimSpace(string(raw))
				if strings.HasPrefix(line, "gitdir:") {
					target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
					if !filepath.IsAbs(target) {
						target = filepath.Join(cur, target)
					}
					gitDir = target
				}
			}
			headRaw, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
			if err != nil {
				return ""
			}
			head := strings.TrimSpace(string(headRaw))
			if strings.HasPrefix(head, "ref: refs/heads/") {
				return strings.TrimPrefix(head, "ref: refs/heads/")
			}
			if strings.HasPrefix(head, "ref:") {
				return strings.TrimSpace(strings.TrimPrefix(head, "ref:"))
			}
			if len(head) >= 7 {
				return head[:7]
			}
			return head
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

// Compute inspects a git working directory and returns branch, structured DiffFile[], and totals.
// If cwd is not inside a git repository, returns empty files with nil error.
func Compute(ctx context.Context, cwd string) (branch string, files []protocol.DiffFile, additions int, deletions int, err error) {
	_, branch, files, additions, deletions, err = ComputeRepo(ctx, cwd)
	return branch, files, additions, deletions, err
}

// ComputeRepo inspects a working directory, reporting whether it is inside a git work tree
// alongside branch, structured DiffFile[], and totals.
func ComputeRepo(ctx context.Context, cwd string) (isGitRepo bool, branch string, files []protocol.DiffFile, additions int, deletions int, err error) {
	files = []protocol.DiffFile{}
	dir := expandHome(cwd)
	if dir == "" {
		return false, "", files, 0, 0, nil
	}

	// Check if inside a git work tree.
	if out, gitErr := runGit(ctx, dir, "rev-parse", "--is-inside-work-tree"); gitErr != nil || strings.TrimSpace(out) != "true" {
		return false, "", files, 0, 0, nil
	}
	isGitRepo = true

	if bOut, bErr := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
		branch = strings.TrimSpace(bOut)
	}
	if branch == "" {
		branch = "HEAD"
	}

	// Prefer diff against HEAD (captures staged + unstaged); fall back to plain `git diff` on unborn repo.
	diffOut, diffErr := runGit(ctx, dir, "diff", "--no-color", "--unified=3", "HEAD")
	if diffErr != nil {
		diffOut, _ = runGit(ctx, dir, "diff", "--no-color", "--unified=3")
	}
	files = ParseUnifiedDiff(diffOut)

	seen := make(map[string]struct{}, len(files))
	for _, f := range files {
		seen[f.Path] = struct{}{}
	}

	// Include untracked non-binary text files as synthetic "added" hunks.
	if statusOut, stErr := runGit(ctx, dir, "status", "--porcelain=v1", "-uall"); stErr == nil {
		for _, line := range strings.Split(statusOut, "\n") {
			if len(line) < 4 || !strings.HasPrefix(line, "?? ") {
				continue
			}
			relPath := strings.TrimSpace(line[3:])
			relPath = strings.Trim(relPath, `"`)
			if relPath == "" {
				continue
			}
			if _, dup := seen[relPath]; dup {
				continue
			}
			if df, ok := buildUntrackedDiffFile(dir, relPath); ok {
				files = append(files, df)
				seen[relPath] = struct{}{}
			}
		}
	}

	for _, f := range files {
		additions += f.Additions
		deletions += f.Deletions
	}
	return isGitRepo, branch, files, additions, deletions, nil
}

// ParseUnifiedDiff parses standard `git diff --no-color --unified=3` output into structured DiffFile slices.
func ParseUnifiedDiff(raw string) []protocol.DiffFile {
	files := []protocol.DiffFile{}
	if strings.TrimSpace(raw) == "" {
		return files
	}

	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var cur *protocol.DiffFile
	var curHunk *protocol.DiffHunk
	oldLine, newLine := 0, 0

	flushHunk := func() {
		if cur != nil && curHunk != nil {
			cur.Hunks = append(cur.Hunks, *curHunk)
			curHunk = nil
		}
	}
	flushFile := func() {
		flushHunk()
		if cur != nil {
			files = append(files, *cur)
			cur = nil
		}
	}

	for _, line := range lines {
		if m := diffGitRe.FindStringSubmatch(line); len(m) == 3 {
			flushFile()
			cur = &protocol.DiffFile{
				Path:   m[2],
				Status: "modified",
				Hunks:  []protocol.DiffHunk{},
			}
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
			case strings.HasPrefix(line, "Binary files "):
				continue
			}
		}

		if m := hunkRe.FindStringSubmatch(line); len(m) >= 4 {
			flushHunk()
			oldLine, _ = strconv.Atoi(m[1])
			newLine, _ = strconv.Atoi(m[3])
			curHunk = &protocol.DiffHunk{
				Header: line,
				Lines:  []protocol.DiffLine{},
			}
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
			curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{
				Kind:    "add",
				OldLine: nil,
				NewLine: &nl,
				Text:    line,
			})
		case '-':
			ol := oldLine
			oldLine++
			cur.Deletions++
			curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{
				Kind:    "del",
				OldLine: &ol,
				NewLine: nil,
				Text:    line,
			})
		case ' ':
			ol, nl := oldLine, newLine
			oldLine++
			newLine++
			curHunk.Lines = append(curHunk.Lines, protocol.DiffLine{
				Kind:    "ctx",
				OldLine: &ol,
				NewLine: &nl,
				Text:    line,
			})
		case '\\':
			// "\ No newline at end of file" — skip cleanly.
		}
	}

	flushFile()
	return files
}

func buildUntrackedDiffFile(repoDir, relPath string) (protocol.DiffFile, bool) {
	full := filepath.Join(repoDir, relPath)
	info, err := os.Stat(full)
	if err != nil || info.IsDir() || info.Size() > maxUntrackedBytes {
		return protocol.DiffFile{}, false
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return protocol.DiffFile{}, false
	}
	// Skip binary files.
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return protocol.DiffFile{}, false
	}
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	rawLines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(raw) == 0 {
		rawLines = nil
	}
	diffLines := make([]protocol.DiffLine, 0, len(rawLines))
	for i, l := range rawLines {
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
			Header: fmt.Sprintf("@@ -0,0 +1,%d @@", len(diffLines)),
			Lines:  diffLines,
		})
	}
	return protocol.DiffFile{
		Path:      relPath,
		Status:    "added",
		Additions: len(diffLines),
		Deletions: 0,
		Hunks:     hunks,
	}, true
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(runCtx, "git", fullArgs...)
	out, err := cmd.Output()
	return string(out), err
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
