package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBootstrapAndTimelineRoundTrip(t *testing.T) {
	isFinal := true
	oldLine := 18
	newLine := 18

	boot := BootstrapResponse{
		ProtocolVersion: 1,
		LatestSeq:       42,
		MinRetainedSeq:  1,
		Machines: []MachineNode{
			{
				ID:           "fedora",
				Name:         "fedora",
				Role:         "Hub · Linux",
				OS:           "linux",
				TailscaleIP:  "100.64.0.10",
				DNSName:      "fedora.example.ts.net",
				RTTMs:        12,
				Online:       true,
				IsHub:        true,
				SessionCount: 1,
			},
		},
		Sessions: []AgentSession{
			{
				ID:          "sess-agy",
				Title:       "siligod · M1",
				ShortTitle:  "siligod",
				TaskTitle:   "M1",
				Provider:    ProviderAgy,
				MachineID:   "fedora",
				Branch:      "main",
				PaneID:      "%12",
				PaneCoord:   "work:1.0 (%12)",
				Cwd:         "~/code/mycode/siligod",
				ModelID:     "gemini-4-neon",
				ModelLabel:  "Gemini 4 Neon",
				ModelShort:  "Neon",
				Effort:      "xhigh",
				CtxPct:      32,
				QuotaText:   "5h 86%",
				QuotaPct:    86,
				Status:      StatusRunning,
				Attached:    true,
				Pinned:      true,
				Preview:     "running go test",
				UnreadCount: 0,
				UpdatedAt:   "2026-12-17T05:10:00Z",
				QueuePaused: false,
				Queue:       []QueuedPrompt{},
			},
		},
		BarePanes:        []BarePane{},
		PendingApprovals: []PendingApproval{},
		PendingQuestions: []PendingQuestion{},
	}

	raw, err := json.Marshal(boot)
	if err != nil {
		t.Fatalf("marshal bootstrap: %v", err)
	}

	// Ensure camelCase keys and non-null empty arrays.
	s := string(raw)
	for _, want := range []string{
		`"protocolVersion":1`,
		`"latestSeq":42`,
		`"minRetainedSeq":1`,
		`"tailscaleIP":"100.64.0.10"`,
		`"attached":true`,
		`"queue":[]`,
		`"barePanes":[]`,
		`"pendingApprovals":[]`,
		`"pendingQuestions":[]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("expected JSON to contain %s, got %s", want, s)
		}
	}

	// Ensure no forbidden chat-room keys leak into the wire protocol.
	for _, forbidden := range []string{"roleId", "threadId", "mentionContent", "quickActions", "notifyMode", "collab"} {
		if strings.Contains(s, forbidden) {
			t.Errorf("forbidden key %q found in serialized JSON", forbidden)
		}
	}

	var decoded BootstrapResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal bootstrap: %v", err)
	}
	if decoded.LatestSeq != 42 || len(decoded.Sessions) != 1 || decoded.Sessions[0].Provider != ProviderAgy {
		t.Fatalf("unexpected decoded bootstrap: %+v", decoded)
	}

	items := []TimelineItem{
		{ID: "1", Type: TimelineUser, TS: "2026-12-17T05:00:00Z", Text: "hi", Origin: "iphone"},
		{ID: "2", Type: TimelineSteps, TS: "2026-12-17T05:00:01Z", Summary: "1 step", DurationMs: 500, Items: []StepItem{{Kind: "tool", Label: "read(a.go)", Status: "ok"}}},
		{ID: "3", Type: TimelineAssistant, TS: "2026-12-17T05:00:02Z", Markdown: "done", IsFinal: &isFinal, DiffSummary: &DiffSummary{Summary: "1 file", FileCount: 1, Additions: 3, Deletions: 1}},
		{ID: "4", Type: TimelineApproval, TS: "2026-12-17T05:00:03Z", Approval: &PendingApproval{PermID: "p1", SessionID: "sess-agy", Command: "git push", Status: ApprovalPending}},
		{ID: "5", Type: TimelineQuestion, TS: "2026-12-17T05:00:04Z", Question: &PendingQuestion{AskID: "a1", SessionID: "sess-agy", Title: "pick", Status: QuestionPending}},
		{ID: "6", Type: TimelineLive, TS: "2026-12-17T05:00:05Z", StepText: "testing", ToolName: "bash"},
	}
	tlRaw, err := json.Marshal(items)
	if err != nil {
		t.Fatalf("marshal timeline: %v", err)
	}
	var tlDecoded []TimelineItem
	if err := json.Unmarshal(tlRaw, &tlDecoded); err != nil {
		t.Fatalf("unmarshal timeline: %v", err)
	}
	if len(tlDecoded) != 6 || tlDecoded[2].DiffSummary == nil || tlDecoded[3].Approval == nil || tlDecoded[4].Question == nil {
		t.Fatalf("unexpected decoded timeline: %+v", tlDecoded)
	}

	diff := DiffFile{
		Path:      "main.go",
		Status:    "modified",
		Additions: 1,
		Deletions: 0,
		Hunks: []DiffHunk{
			{
				Header: "@@ -18,1 +18,2 @@",
				Lines:  []DiffLine{{Kind: "ctx", OldLine: &oldLine, NewLine: &newLine, Text: " line"}},
			},
		},
	}
	diffRaw, err := json.Marshal(diff)
	if err != nil {
		t.Fatalf("marshal diff: %v", err)
	}
	var diffDecoded DiffFile
	if err := json.Unmarshal(diffRaw, &diffDecoded); err != nil {
		t.Fatalf("unmarshal diff: %v", err)
	}
	if diffDecoded.Path != "main.go" || len(diffDecoded.Hunks) != 1 || *diffDecoded.Hunks[0].Lines[0].OldLine != 18 {
		t.Fatalf("unexpected decoded diff: %+v", diffDecoded)
	}

	ev := EventEnvelope{
		Seq:       10,
		TS:        "2026-12-17T05:10:00Z",
		Type:      EventSessionUpsert,
		SessionID: "sess-agy",
		Payload:   json.RawMessage(`{"ok":true}`),
	}
	evRaw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	var evDecoded EventEnvelope
	if err := json.Unmarshal(evRaw, &evDecoded); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	if evDecoded.Seq != 10 || evDecoded.Type != EventSessionUpsert {
		t.Fatalf("unexpected decoded event: %+v", evDecoded)
	}

	errResp := ErrorResponse{Error: ErrorBody{Code: ErrSessionNotFound, Message: "missing"}}
	errRaw, err := json.Marshal(errResp)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	if !strings.Contains(string(errRaw), `"code":"session_not_found"`) {
		t.Fatalf("unexpected error JSON: %s", string(errRaw))
	}
}

func TestSwiftCodableNonOptionalKeysPresent(t *testing.T) {
	checks := []struct {
		name string
		val  any
		keys []string
	}{
		{
			name: "MachineNode",
			val:  MachineNode{},
			keys: []string{`"dnsName":""`},
		},
		{
			name: "AgentSession",
			val:  AgentSession{},
			keys: []string{`"attached":false`, `"taskTitle":""`, `"paneId":""`, `"modelShort":""`, `"supportsSendNow":false`},
		},
		{
			name: "CommandsResponse",
			val:  CommandsResponse{},
			keys: []string{`"supportsSendNow":false`, `"sendNowLabel":""`},
		},
		{
			name: "SendNowResponse",
			val:  SendNowResponse{},
			keys: []string{`"ok":false`, `"mode":""`},
		},
		{
			name: "PendingApproval",
			val:  PendingApproval{},
			keys: []string{`"screenTail":""`},
		},
		{
			name: "PromptQuestionOption",
			val:  PromptQuestionOption{},
			keys: []string{`"description":""`},
		},
		{
			name: "PromptQuestion",
			val:  PromptQuestion{},
			keys: []string{`"header":""`},
		},
		{
			name: "ModelOption",
			val:  ModelOption{},
			keys: []string{`"shortLabel":""`, `"description":""`, `"defaultEffort":""`},
		},
		{
			name: "ModelCatalogResponse",
			val:  ModelCatalogResponse{},
			keys: []string{`"ctxTokens":""`},
		},
		{
			name: "TmuxPaneActionResponse",
			val:  TmuxPaneActionResponse{},
			keys: []string{`"screenTail":""`},
		},
		{
			name: "StepItem",
			val:  StepItem{Kind: "tool", Label: "bash", Status: "ok"},
			keys: []string{`"status":"ok"`},
		},
		{
			name: "Attachment",
			val:  Attachment{},
			keys: []string{`"name":""`, `"mimeType":""`, `"url":""`, `"localPath":""`, `"createdAt":""`},
		},
		{
			name: "TerminalFramePayload",
			val:  TerminalFramePayload{},
			keys: []string{`"data":""`, `"dataBase64":""`, `"snapshot":false`},
		},
	}

	for _, tc := range checks {
		raw, err := json.Marshal(tc.val)
		if err != nil {
			t.Fatalf("marshal %s: %v", tc.name, err)
		}
		s := string(raw)
		for _, want := range tc.keys {
			if !strings.Contains(s, want) {
				t.Errorf("%s JSON missing required Swift Codable key %s: %s", tc.name, want, s)
			}
		}
	}
}
