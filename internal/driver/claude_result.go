package driver

import (
	"encoding/json"
	"errors"
	"strings"
)

// ClaudeResult is the final result message from a Claude stream.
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
