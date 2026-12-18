package provider

import (
	"fmt"
	"strings"

	"github.com/fingergohappy/siligod/internal/protocol"
)

// ParseAskQuestions extracts structured PromptQuestion slices from ask_question / AskUserQuestion / request_user_input payloads.
func ParseAskQuestions(rawInput any) []protocol.PromptQuestion {
	parsed := ParseMaybeJSON(rawInput)
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil
	}
	qsVal := ParseMaybeJSON(obj["questions"])
	rawQs, ok := qsVal.([]any)
	if !ok {
		if single, isObj := qsVal.(map[string]any); isObj {
			rawQs = []any{single}
			ok = true
		}
	}
	if !ok || len(rawQs) == 0 {
		return nil
	}

	out := make([]protocol.PromptQuestion, 0, len(rawQs))
	for qi, item := range rawQs {
		qObj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		qText := strVal(qObj["question"])
		if qText == "" {
			qText = strVal(qObj["title"])
		}
		if qText == "" {
			continue
		}
		rawOpts, ok := ParseMaybeJSON(qObj["options"]).([]any)
		if !ok || len(rawOpts) == 0 {
			continue
		}
		opts := make([]protocol.PromptQuestionOption, 0, len(rawOpts))
		for oi, ro := range rawOpts {
			switch v := ro.(type) {
			case string:
				lbl := strings.TrimSpace(v)
				if lbl != "" {
					opts = append(opts, protocol.PromptQuestionOption{
						ID:    fmt.Sprintf("opt-%d", oi+1),
						Label: lbl,
					})
				}
			case map[string]any:
				lbl := strVal(v["label"])
				if lbl == "" {
					continue
				}
				optID := strVal(v["id"])
				if optID == "" {
					optID = fmt.Sprintf("opt-%d", oi+1)
				}
				opts = append(opts, protocol.PromptQuestionOption{
					ID:          optID,
					Label:       lbl,
					Description: strVal(v["description"]),
				})
			}
		}
		if len(opts) == 0 {
			continue
		}

		qid := strVal(qObj["id"])
		if qid == "" {
			qid = fmt.Sprintf("q%d", qi+1)
		}
		multi := false
		if b, ok := qObj["multiSelect"].(bool); ok {
			multi = b
		} else if b, ok := qObj["is_multi_select"].(bool); ok {
			multi = b
		}

		out = append(out, protocol.PromptQuestion{
			ID:          qid,
			Header:      strVal(qObj["header"]),
			Question:    qText,
			MultiSelect: multi,
			Options:     opts,
		})
	}
	return out
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}
