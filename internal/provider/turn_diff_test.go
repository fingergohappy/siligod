package provider_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/agy"
	"github.com/fingergohappy/siligod/internal/provider/claude"
	"github.com/fingergohappy/siligod/internal/provider/codex"
	"github.com/fingergohappy/siligod/internal/provider/pi"
)

func TestTurnDiffSummaryExtractionAcrossAllProviders(t *testing.T) {
	ctx := context.Background()

	t.Run("agy edit_file (compact quoted + full back-lookup) and write_file", func(t *testing.T) {
		dir := t.TempDir()
		cwd := filepath.Join(dir, "proj")
		compact := filepath.Join(dir, "transcript.jsonl")
		full := filepath.Join(dir, "transcript_full.jsonl")

		f1 := filepath.Join(cwd, "Views", "ChatStreamView.swift")
		f2 := filepath.Join(cwd, "Models", "NewModel.swift")

		compactData := `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>update views</USER_REQUEST>"}` + "\n" +
			`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","truncated_fields":["tool_calls"],"tool_calls":[{"name":"edit_file","args":{"Path":"\"` + f1 + `\"","Edits":"[{\"Target\":\"trunc..."}}]}` + "\n" +
			`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"write_file","args":{"Path":"\"` + f2 + `\"","Content":"\"struct NewModel {\\n    let id: String\\n}\\n\""}}]}` + "\n" +
			`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"All updated!"}` + "\n"

		fullData := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"edit_file","args":{"Path":"` + f1 + `","Edits":[{"Target":"let a = 1\nlet b = 2","Replacement":"let a = 1\nlet b = 20\nlet c = 30"}]}}]}` + "\n"

		_ = os.WriteFile(compact, []byte(compactData), 0o600)
		_ = os.WriteFile(full, []byte(fullData), 0o600)

		entries, _, err := agy.New().FetchHistory(ctx, provider.TranscriptRef{TranscriptPath: compact, Cwd: cwd}, 10, nil)
		if err != nil {
			t.Fatalf("agy FetchHistory: %v", err)
		}
		if len(entries) != 2 || entries[1].Role != "assistant" || entries[1].DiffSummary == nil {
			t.Fatalf("expected user + assistant with DiffSummary, got %+v", entries)
		}
		ds := entries[1].DiffSummary
		if ds.FileCount != 2 || ds.Summary != "ChatStreamView.swift 等 2 个文件" || ds.Additions != 5 || ds.Deletions != 1 {
			t.Fatalf("unexpected agy DiffSummary: %+v", ds)
		}
		if len(ds.Files) != 2 || ds.Files[0].Path != "Views/ChatStreamView.swift" || ds.Files[1].Path != "Models/NewModel.swift" {
			t.Fatalf("unexpected agy DiffSummary files: %+v", ds.Files)
		}
	})

	t.Run("claude Edit and Write", func(t *testing.T) {
		dir := t.TempDir()
		cwd := filepath.Join(dir, "repo")
		file := filepath.Join(dir, "claude.jsonl")
		target := filepath.Join(cwd, "main.go")

		data := `{"type":"user","timestamp":"2026-12-18T10:00:00Z","message":{"role":"user","content":"fix main"}}` + "\n" +
			`{"type":"assistant","timestamp":"2026-12-18T10:00:01Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","name":"Edit","input":{"file_path":"` + target + `","old_string":"fmt.Println(\"old\")","new_string":"fmt.Println(\"new\")\nfmt.Println(\"extra\")"}}]}}` + "\n" +
			`{"type":"assistant","timestamp":"2026-12-18T10:00:02Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Fixed main.go"}]}}` + "\n"
		_ = os.WriteFile(file, []byte(data), 0o600)

		entries, _, err := claude.New().FetchHistory(ctx, provider.TranscriptRef{TranscriptPath: file, Cwd: cwd}, 10, nil)
		if err != nil {
			t.Fatalf("claude FetchHistory: %v", err)
		}
		if len(entries) != 2 || entries[1].DiffSummary == nil {
			t.Fatalf("expected claude assistant DiffSummary, got %+v", entries)
		}
		ds := entries[1].DiffSummary
		if ds.FileCount != 1 || ds.Summary != "main.go" || ds.Additions != 2 || ds.Deletions != 1 || len(ds.Files) != 1 {
			t.Fatalf("unexpected claude DiffSummary: %+v", ds)
		}
	})

	t.Run("codex apply_patch", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "codex.jsonl")
		patch := "*** Begin Patch\n*** Update File: pkg/app.go\n@@\n line1\n-oldLine\n+newLine1\n+newLine2\n*** Add File: pkg/new.go\n+package pkg\n*** End Patch"
		data := `{"type":"event_msg","timestamp":"2026-12-18T10:00:00Z","payload":{"type":"user_message","message":"patch it"}}` + "\n" +
			`{"type":"response_item","timestamp":"2026-12-18T10:00:01Z","payload":{"type":"custom_tool_call","name":"apply_patch","input":"` + escapeJSONString(patch) + `"}}` + "\n" +
			`{"type":"response_item","timestamp":"2026-12-18T10:00:02Z","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Patched!"}]}}` + "\n"
		_ = os.WriteFile(file, []byte(data), 0o600)

		entries, _, err := codex.New().FetchHistory(ctx, provider.TranscriptRef{TranscriptPath: file}, 10, nil)
		if err != nil {
			t.Fatalf("codex FetchHistory: %v", err)
		}
		if len(entries) != 2 || entries[1].DiffSummary == nil {
			t.Fatalf("expected codex assistant DiffSummary, got %+v", entries)
		}
		ds := entries[1].DiffSummary
		if ds.FileCount != 2 || ds.Additions != 3 || ds.Deletions != 1 || ds.Summary != "app.go 等 2 个文件" {
			t.Fatalf("unexpected codex DiffSummary: %+v", ds)
		}
	})

	t.Run("pi edit and write", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "pi.jsonl")
		data := `{"type":"message","timestamp":"2026-12-18T10:00:00Z","message":{"role":"user","content":[{"type":"text","text":"edit pi"}]}}` + "\n" +
			`{"type":"message","timestamp":"2026-12-18T10:00:01Z","message":{"role":"assistant","stopReason":"toolUse","content":[{"type":"toolCall","name":"edit","arguments":{"path":"src/index.ts","oldText":"const x = 1","newText":"const x = 2"}}]}}` + "\n" +
			`{"type":"message","timestamp":"2026-12-18T10:00:02Z","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"Done editing."}]}}` + "\n"
		_ = os.WriteFile(file, []byte(data), 0o600)

		entries, _, err := pi.New().FetchHistory(ctx, provider.TranscriptRef{TranscriptPath: file}, 10, nil)
		if err != nil {
			t.Fatalf("pi FetchHistory: %v", err)
		}
		if len(entries) != 2 || entries[1].DiffSummary == nil {
			t.Fatalf("expected pi assistant DiffSummary, got %+v", entries)
		}
		ds := entries[1].DiffSummary
		if ds.FileCount != 1 || ds.Summary != "index.ts" || ds.Additions != 1 || ds.Deletions != 1 {
			t.Fatalf("unexpected pi DiffSummary: %+v", ds)
		}
	})
}

func escapeJSONString(s string) string {
	out := ""
	for _, r := range s {
		switch r {
		case '\\':
			out += `\\`
		case '"':
			out += `\"`
		case '\n':
			out += `\n`
		default:
			out += string(r)
		}
	}
	return out
}
