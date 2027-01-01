package driver

import (
	"encoding/json"
	"errors"
	"strings"
)

// ClaudeResult is the normalized terminal result from a restricted outer run
// across Claude, Codex, or Agy.
type ClaudeResult struct {
	IsError          bool
	Subtype          string
	Text             string
	CostUSD          float64
	StructuredOutput json.RawMessage
}

// ParseClaudeResult extracts the last result message from a stream or a result line.
func ParseClaudeResult(output string) (ClaudeResult, error) {
	var result ClaudeResult
	found := false
	for _, line := range strings.Split(output, "\n") {
		var event struct {
			Type             string          `json:"type"`
			IsError          bool            `json:"is_error"`
			Subtype          string          `json:"subtype"`
			Text             string          `json:"result"`
			CostUSD          float64         `json:"total_cost_usd"`
			StructuredOutput json.RawMessage `json:"structured_output"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Type != "result" {
			continue
		}
		result = ClaudeResult{IsError: event.IsError, Subtype: event.Subtype, Text: event.Text, CostUSD: event.CostUSD, StructuredOutput: event.StructuredOutput}
		found = true
	}
	if !found {
		return ClaudeResult{}, errors.New("Claude result message missing or invalid; inspect the run and retry")
	}
	return result, nil
}

// ParseCodexResult extracts the final message or structured JSON from Codex's
// -o last-message file and falls back to Codex --json JSONL events.
func ParseCodexResult(lastMsg, output string) (ClaudeResult, error) {
	var (
		streamText string
		errText    string
		hasErr     bool
	)
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Error   *struct {
				Message string `json:"message"`
			} `json:"error"`
			Item *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(trimmed), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "error":
			hasErr = true
			if ev.Message != "" {
				errText = ev.Message
			}
		case "turn.failed":
			hasErr = true
			if ev.Error != nil && ev.Error.Message != "" {
				errText = ev.Error.Message
			}
		case "item.completed":
			if ev.Item != nil && ev.Item.Type == "agent_message" && strings.TrimSpace(ev.Item.Text) != "" {
				streamText = strings.TrimSpace(ev.Item.Text)
			}
		}
	}

	text := strings.TrimSpace(lastMsg)
	if text == "" {
		text = streamText
	}
	if hasErr && text == "" {
		return ClaudeResult{IsError: true, Subtype: "error", Text: errText}, nil
	}
	if text == "" {
		return ClaudeResult{}, errors.New("Codex result message missing or invalid; inspect the run and retry")
	}

	var structured json.RawMessage
	if (strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")) && json.Valid([]byte(text)) {
		structured = json.RawMessage(text)
	}
	return ClaudeResult{
		IsError:          hasErr,
		Subtype:          "success",
		Text:             text,
		StructuredOutput: structured,
	}, nil
}

// ParseAgyResult extracts the JSON response from `agy --output-format json`.
func ParseAgyResult(output string) (ClaudeResult, error) {
	type agyJSON struct {
		Status           string          `json:"status"`
		Response         string          `json:"response"`
		Error            string          `json:"error"`
		IsError          bool            `json:"is_error"`
		CostUSD          float64         `json:"cost_usd"`
		TotalCostUSD     float64         `json:"total_cost_usd"`
		StructuredOutput json.RawMessage `json:"structured_output"`
		DeniedActions    []any           `json:"denied_actions"`
	}

	parseObj := func(raw string) (agyJSON, bool) {
		var p agyJSON
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return agyJSON{}, false
		}
		if p.Status == "" && p.Response == "" && p.Error == "" && !p.IsError && len(p.StructuredOutput) == 0 && len(p.DeniedActions) == 0 {
			return agyJSON{}, false
		}
		return p, true
	}

	trimmed := strings.TrimSpace(output)
	p, ok := parseObj(trimmed)
	if !ok {
		lines := strings.Split(output, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(lines[i])
			if strings.HasPrefix(cand, "{") {
				if parsed, matched := parseObj(cand); matched {
					p, ok = parsed, true
					break
				}
			}
		}
	}
	if !ok {
		return ClaudeResult{}, errors.New("Agy result message missing or invalid; inspect the run and retry")
	}

	cost := p.TotalCostUSD
	if cost == 0 {
		cost = p.CostUSD
	}
	var structured json.RawMessage
	if len(p.StructuredOutput) > 0 && strings.TrimSpace(string(p.StructuredOutput)) != "null" {
		structured = p.StructuredOutput
	} else {
		respTrim := strings.TrimSpace(p.Response)
		if (strings.HasPrefix(respTrim, "{") || strings.HasPrefix(respTrim, "[")) && json.Valid([]byte(respTrim)) {
			structured = json.RawMessage(respTrim)
		}
	}

	isErr := p.IsError || (p.Status != "" && !strings.EqualFold(p.Status, "SUCCESS"))
	text := p.Response
	if text == "" {
		text = p.Error
	}
	if len(p.DeniedActions) > 0 && strings.TrimSpace(p.Response) == "" && len(structured) == 0 {
		isErr = true
		if text == "" {
			text = "tool call denied by outer guard"
		}
	}

	return ClaudeResult{
		IsError:          isErr,
		Subtype:          p.Status,
		Text:             text,
		CostUSD:          cost,
		StructuredOutput: structured,
	}, nil
}
