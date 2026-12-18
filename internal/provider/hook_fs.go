package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var shellQuoteNeedRe = regexp.MustCompile(`[\s'"$` + "`" + `\\]`)

// LoadJSONObject reads a JSON object from path.
// Non-existent files return an empty map; corrupt or non-object JSON returns nil.
func LoadJSONObject(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}
		}
		return nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	obj, ok := out.(map[string]any)
	if !ok {
		return nil
	}
	return obj
}

// BackupAndWriteJSON backs up an existing file to <path>.bak-siligod-<stamp> and writes pretty 2-space JSON.
func BackupAndWriteJSON(path string, doc map[string]any) error {
	if _, err := os.Stat(path); err == nil {
		if orig, readErr := os.ReadFile(path); readErr == nil {
			stamp := time.Now().UTC().Format("20060102150405")
			_ = os.WriteFile(path+".bak-siligod-"+stamp, orig, 0o600)
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

// FormatHookCommand quotes hookScriptPath for POSIX shell if needed and appends `--provider <id>`.
func FormatHookCommand(hookScriptPath, providerID string) string {
	cmd := hookScriptPath
	if shellQuoteNeedRe.MatchString(cmd) {
		cmd = "'" + strings.ReplaceAll(cmd, "'", `'\''`) + "'"
	}
	return cmd + " --provider " + providerID
}
