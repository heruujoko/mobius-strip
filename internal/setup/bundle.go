package setup

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/heruujoko/mobius-strip/plugins"
)

// quoteCmd returns a shell-safe representation of cmd when it contains whitespace
// or shell metacharacters.
func quoteCmd(cmd string) string {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return "mobius"
	}
	if strings.ContainsAny(trimmed, " \t'\"\\$&;|<>()*?[]{}!#") {
		// Use POSIX single quotes if no single quote inside, else double quotes with escaping.
		if !strings.Contains(trimmed, `"`) && !strings.Contains(trimmed, `\`) && !strings.Contains(trimmed, "$") && !strings.Contains(trimmed, "`") {
			return `"` + trimmed + `"`
		}
		escaped := strings.ReplaceAll(trimmed, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		escaped = strings.ReplaceAll(escaped, `$`, `\$`)
		escaped = strings.ReplaceAll(escaped, "`", "\\`")
		return `"` + escaped + `"`
	}
	return trimmed
}

// hookCommand builds the hook command string for the given mobius command, harness, and event.
func hookCommand(mobiusCmd, harness, event string) string {
	return fmt.Sprintf("%s hook --harness %s --event %s", quoteCmd(mobiusCmd), harness, event)
}

// MaterializePluginBundle extracts the embedded plugins/harness bundle into destDir,
// substituting "mobius hook " with "<mobiusCmd> hook " inside JSON hook manifests
// when mobiusCmd is not "mobius". Files are written atomically via temp file + rename.
func MaterializePluginBundle(destDir, mobiusCmd string) ([]string, error) {
	if strings.TrimSpace(destDir) == "" {
		return nil, fmt.Errorf("destination directory is required")
	}
	trimmedCmd := strings.TrimSpace(mobiusCmd)
	if trimmedCmd == "" {
		trimmedCmd = "mobius"
	}

	var written []string
	err := fs.WalkDir(plugins.HarnessFS, "harness", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(path, "harness/")
		if rel == path || rel == "" {
			return nil
		}
		data, err := plugins.HarnessFS.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read embedded %s: %w", path, err)
		}

		if trimmedCmd != "mobius" && strings.HasSuffix(rel, "hooks.json") {
			replacement := quoteCmd(trimmedCmd) + " hook "
			// Escape replacement for embedding inside a JSON string literal.
			jsonQuoted, err := json.Marshal(replacement)
			if err != nil {
				return fmt.Errorf("marshal replacement command: %w", err)
			}
			// json.Marshal wraps in outer quotes; strip them.
			jsonEscaped := string(jsonQuoted[1 : len(jsonQuoted)-1])
			data = []byte(strings.ReplaceAll(string(data), `"mobius hook `, `"`+jsonEscaped))
			if !json.Valid(data) {
				return fmt.Errorf("substituted %s is not valid JSON", rel)
			}
		}

		target := filepath.Join(destDir, filepath.FromSlash(rel))
		if err := writeFileAtomic(target, data, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", target, err)
		}
		written = append(written, target)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return written, nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".mobius-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}
	cleanup = false
	return nil
}
