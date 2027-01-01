// Package defaults contains the built-in outer loop instructions and settings.
package defaults

import "embed"

// Files contains the default grading rules and ingester skills folder.
//
//go:embed grading.md ingester
var Files embed.FS
