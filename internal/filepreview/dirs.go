package filepreview

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/fingergohappy/siligod/internal/protocol"
)

const (
	MaxDirEntries    = 250
	subdirProbeBatch = 64
)

// ErrEmptyDirPath is returned when CreateDir receives an empty path.
var ErrEmptyDirPath = errors.New("path is required")

func resolveDirHome() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Clean(home)
}

func expandDirPath(raw, home string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "~" {
		if home != "" {
			return home
		}
		return "/"
	}
	if strings.HasPrefix(trimmed, "~/") {
		if home != "" {
			return filepath.Clean(filepath.Join(home, trimmed[2:]))
		}
		return filepath.Clean(trimmed)
	}
	if !filepath.IsAbs(trimmed) {
		if home != "" {
			return filepath.Clean(filepath.Join(home, trimmed))
		}
		if abs, err := filepath.Abs(trimmed); err == nil {
			return filepath.Clean(abs)
		}
	}
	return filepath.Clean(trimmed)
}

func formatDisplayPath(fullPath, homePath string) string {
	if homePath != "" {
		if fullPath == homePath {
			return "~"
		}
		prefix := homePath + string(os.PathSeparator)
		if strings.HasPrefix(fullPath, prefix) {
			return "~/" + filepath.ToSlash(strings.TrimPrefix(fullPath, prefix))
		}
	}
	return fullPath
}

func parentDirPath(cleanPath string) string {
	p := filepath.Dir(cleanPath)
	if p == cleanPath {
		return ""
	}
	return p
}

func isDirEntryDirectory(parentDir string, de os.DirEntry) bool {
	if de.IsDir() {
		return true
	}
	if de.Type()&os.ModeSymlink != 0 || de.Type() == 0 {
		if st, err := os.Stat(filepath.Join(parentDir, de.Name())); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

func probeHasSubdirs(dirPath string, showHidden bool) bool {
	f, err := os.Open(dirPath)
	if err != nil {
		// Unreadable/permission-denied directories default to true per spec.
		return true
	}
	defer f.Close()

	children, readErr := f.ReadDir(subdirProbeBatch)
	for _, ch := range children {
		name := ch.Name()
		if name == "." || name == ".." {
			continue
		}
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if isDirEntryDirectory(dirPath, ch) {
			return true
		}
	}
	if len(children) == subdirProbeBatch && readErr == nil {
		return true
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return true
	}
	return false
}

// ListDirs lists one level of child directories under rawPath (defaulting to ~ when empty).
// Non-existent or non-directory targets return Exists=false and an empty non-nil Entries slice.
func ListDirs(rawPath string, showHidden bool) protocol.MachineDirsResponse {
	homePath := resolveDirHome()
	target := expandDirPath(rawPath, homePath)

	resp := protocol.MachineDirsResponse{
		Path:        target,
		DisplayPath: formatDisplayPath(target, homePath),
		ParentPath:  parentDirPath(target),
		HomePath:    homePath,
		Exists:      false,
		Entries:     []protocol.MachineDirEntry{},
	}

	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return resp
	}
	resp.Exists = true

	dirents, err := os.ReadDir(target)
	if err != nil {
		return resp
	}

	entries := make([]protocol.MachineDirEntry, 0, min(len(dirents), MaxDirEntries))
	for _, de := range dirents {
		name := de.Name()
		if name == "." || name == ".." {
			continue
		}
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if !isDirEntryDirectory(target, de) {
			continue
		}
		entryPath := filepath.Join(target, name)
		_, gitErr := os.Stat(filepath.Join(entryPath, ".git"))
		entries = append(entries, protocol.MachineDirEntry{
			Name:        name,
			Path:        entryPath,
			DisplayPath: formatDisplayPath(entryPath, homePath),
			IsGitRepo:   gitErr == nil,
			HasSubdirs:  probeHasSubdirs(entryPath, showHidden),
		})
	}

	slices.SortFunc(entries, func(a, b protocol.MachineDirEntry) int {
		if a.IsGitRepo != b.IsGitRepo {
			if a.IsGitRepo {
				return -1
			}
			return 1
		}
		la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name)
		if la != lb {
			return strings.Compare(la, lb)
		}
		return strings.Compare(a.Name, b.Name)
	})

	if len(entries) > MaxDirEntries {
		entries = entries[:MaxDirEntries]
	}
	resp.Entries = entries
	return resp
}

// CreateDir creates rawPath (expanding ~) with os.MkdirAll(..., 0o755).
func CreateDir(rawPath string) (protocol.CreateDirResponse, error) {
	if strings.TrimSpace(rawPath) == "" {
		return protocol.CreateDirResponse{}, ErrEmptyDirPath
	}
	homePath := resolveDirHome()
	target := expandDirPath(rawPath, homePath)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return protocol.CreateDirResponse{}, err
	}
	return protocol.CreateDirResponse{
		OK:          true,
		Path:        target,
		DisplayPath: formatDisplayPath(target, homePath),
	}, nil
}
