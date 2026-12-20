package usage

import "testing"

func TestParseAgyStatusLine(t *testing.T) {
	screen := "● Gemini 4 Neon (XHigh) │ ctx ███░░░░░ 32% (330k/1M) │ 5h ████████ 97% (2h33m) │ week █████░░░ 68% (5d15h)"
	got := ParseFromScreen(screen, "agy", ParseOptions{})
	if got == nil || got.ContextUsedPct == nil || *got.ContextUsedPct != 32 || got.ContextTokens != "330k/1M" {
		t.Fatalf("unexpected ctx: %+v", got)
	}
	if got.FiveHour == nil || got.FiveHour.RemainingPct != 97 || got.FiveHour.ResetIn != "2h33m" {
		t.Fatalf("unexpected 5h: %+v", got.FiveHour)
	}
	if got.Weekly == nil || got.Weekly.RemainingPct != 68 || got.Weekly.ResetIn != "5d15h" {
		t.Fatalf("unexpected weekly: %+v", got.Weekly)
	}
	qText, qPct := FormatQuotaText(got)
	if qText != "5h 97%" || qPct != 97 {
		t.Fatalf("FormatQuotaText = (%q, %d)", qText, qPct)
	}
}

func TestParseClaudePolarityAndANSIColor(t *testing.T) {
	// Green 12% on Claude 5h means 12% USED -> 88% remaining.
	screen := "Claude Opus 5.5 | ctx 24% used | \x1b[32m5h 12%\x1b[0m | 7d 20%"
	got := ParseFromScreen(screen, "claude", ParseOptions{})
	if got == nil || got.ContextUsedPct == nil || *got.ContextUsedPct != 24 {
		t.Fatalf("unexpected ctx: %+v", got)
	}
	if got.FiveHour == nil || got.FiveHour.RemainingPct != 88 {
		t.Fatalf("expected 5h remaining 88 (inferred used from green 12%%), got %+v", got.FiveHour)
	}
	if got.Weekly == nil || got.Weekly.RemainingPct != 80 {
		t.Fatalf("expected weekly remaining 80 (inherited sibling used polarity), got %+v", got.Weekly)
	}
}

func TestParsePiCtxAvoidsQuotaWindowAndCH(t *testing.T) {
	// Should parse 32.1%/1.0M as ctx 32%, and NOT collide with 5h 97%/45m or CH 80%.
	screen := "CH 80% · 32.1%/1.0M (auto) · 5h 97%/45m (xixiapi) gpt-6.3-astra • high"
	got := ParseFromScreen(screen, "pi", ParseOptions{})
	if got == nil || got.ContextUsedPct == nil || *got.ContextUsedPct != 32 || got.ContextTokens != "1.0M" {
		t.Fatalf("unexpected pi ctx: %+v", got)
	}
	if got.FiveHour == nil || got.FiveHour.RemainingPct != 97 || got.FiveHour.ResetIn != "45m" {
		t.Fatalf("unexpected pi 5h: %+v", got.FiveHour)
	}
}

func TestParseMultiQuotaGroupDisambiguation(t *testing.T) {
	screen := "● Claude Opus 5.5 │ ctx 40%\nQuota: gemini-5h 90% │ 3p-5h 55%"
	got := ParseFromScreen(screen, "agy", ParseOptions{})
	if got == nil || got.FiveHour == nil || got.FiveHour.RemainingPct != 55 {
		t.Fatalf("expected 3p-5h (55%%) for Claude model, got %+v", got)
	}
}

func TestFormatQuotaWindows(t *testing.T) {
	t.Run("both 5h and 7d with resetIn", func(t *testing.T) {
		snap := &Snapshot{
			FiveHour: &WindowSnapshot{RemainingPct: 86, ResetIn: "3h26m"},
			Weekly:   &WindowSnapshot{RemainingPct: 72, ResetIn: "1d5h"},
		}
		got := FormatQuotaWindows(snap)
		if len(got) != 2 {
			t.Fatalf("expected 2 windows, got %+v", got)
		}
		if got[0].Window != "5h" || got[0].RemainingPct != 86 || got[0].ResetIn != "3h26m" {
			t.Fatalf("unexpected 5h window: %+v", got[0])
		}
		if got[1].Window != "7d" || got[1].RemainingPct != 72 || got[1].ResetIn != "1d5h" {
			t.Fatalf("unexpected 7d window: %+v", got[1])
		}
	})

	t.Run("only 7d without 5h", func(t *testing.T) {
		snap := &Snapshot{
			Weekly: &WindowSnapshot{RemainingPct: 64, ResetIn: "2d3h"},
		}
		got := FormatQuotaWindows(snap)
		if len(got) != 1 {
			t.Fatalf("expected 1 window, got %+v", got)
		}
		if got[0].Window != "7d" || got[0].RemainingPct != 64 || got[0].ResetIn != "2d3h" {
			t.Fatalf("unexpected 7d window: %+v", got[0])
		}
		qText, qPct := FormatQuotaText(snap)
		if qText != "7d 64%" || qPct != 64 {
			t.Fatalf("FormatQuotaText = (%q, %d)", qText, qPct)
		}
	})

	t.Run("no quotas returns empty non-nil slice", func(t *testing.T) {
		if got := FormatQuotaWindows(nil); got == nil || len(got) != 0 {
			t.Fatalf("expected empty non-nil slice for nil snapshot, got %#v", got)
		}
		if got := FormatQuotaWindows(&Snapshot{}); got == nil || len(got) != 0 {
			t.Fatalf("expected empty non-nil slice for empty snapshot, got %#v", got)
		}
	})
}
