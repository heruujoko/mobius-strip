package plugins

import "embed"

// HarnessFS embeds the canonical dual-manifest harness plugin bundle
// (including dot-directories such as .claude-plugin/plugin.json).
//
//go:embed all:harness
var HarnessFS embed.FS
