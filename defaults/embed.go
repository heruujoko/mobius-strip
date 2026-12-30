// Package defaults contains the built-in outer loop instructions and settings.
package defaults

import "embed"

// Files contains the default grading rules and ingester folders.
//
//go:embed grading.md ingesters
var Files embed.FS
