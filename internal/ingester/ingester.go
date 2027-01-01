// Package ingester seeds and loads the outer-loop ingester skills folder.
package ingester

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/defaults"
	"github.com/pelletier/go-toml/v2"
)

// ValidHarnesses lists the supported outer-loop harnesses in display order.
var ValidHarnesses = []string{"claude", "codex", "agy"}

var (
	validName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	validModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,127}$`)
	sourceLine = regexp.MustCompile(`^[-*]\s+\[([ xX])\]\s+\[([^\]]+)\]\(([^)]+)\)(?:\s+(?:—|--|-)\s+.*)?\s*$`)
)

// SettingsFile is the decoded contents of ~/.mobius/ingester/setting.toml
// merged onto built-in defaults, without semantic validation.
type SettingsFile struct {
	Harness  string `toml:"harness"`
	Model    string `toml:"model"`
	Schedule string `toml:"schedule"`
}

// Config holds the validated shared ingester settings.
type Config struct {
	Dir                string
	Harness            string
	Model              string
	Schedule           time.Duration
	SettingsOverridden bool
	AgentsOverridden   bool
}

// Ingester represents one source entry declared in AGENTS.md and its skill file.
type Ingester struct {
	Name            string
	File            string
	Enabled         bool
	AllowedCommands []string
	MCPServers      []string
	AllowedTools    []string
	Skill           string
	SkillOverridden bool
	Err             error
}

// HasUsableTools reports whether the ingester declares at least one non-empty
// allowed command or MCP server.
func (in Ingester) HasUsableTools() bool {
	for _, cmd := range in.AllowedCommands {
		if strings.TrimSpace(cmd) != "" {
			return true
		}
	}
	for _, srv := range in.MCPServers {
		if strings.TrimSpace(srv) != "" {
			return true
		}
	}
	return false
}

// Dir returns the path to the ingester skills folder under home.
func Dir(home string) string {
	return filepath.Join(home, ".mobius", "ingester")
}

// ValidName reports whether name is a safe ingester name.
func ValidName(name string) bool { return validName.MatchString(name) }

// ValidHarness reports whether h is a supported outer-loop harness.
func ValidHarness(h string) bool { return slices.Contains(ValidHarnesses, h) }

// ValidModel reports whether m is a safe, valid model identifier.
func ValidModel(m string) bool { return validModel.MatchString(m) }

// EnsureSeeded materializes embedded defaults/ingester/* into
// <home>/.mobius/ingester/ (0700 dir, 0600 files) only when that directory does
// not yet exist. Once present, user edits and intentional deletions are preserved.
func EnsureSeeded(home string) error {
	dir := Dir(home)
	if _, err := os.Lstat(dir); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect ingester directory %s: %w", dir, err)
	}

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", parent, err)
	}
	tmp, err := os.MkdirTemp(parent, ".ingester-seed-*")
	if err != nil {
		return fmt.Errorf("create staging directory in %s: %w", parent, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmp)
		}
	}()
	if err := os.Chmod(tmp, 0o700); err != nil {
		return fmt.Errorf("protect %s: %w", tmp, err)
	}

	entries, err := fs.ReadDir(defaults.Files, "ingester")
	if err != nil {
		return fmt.Errorf("read built-in ingester defaults: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := defaults.Files.ReadFile("ingester/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read built-in %s: %w", entry.Name(), err)
		}
		dst := filepath.Join(tmp, entry.Name())
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
		if err := os.Chmod(dst, 0o600); err != nil {
			return fmt.Errorf("protect %s: %w", dst, err)
		}
	}

	if err := os.Rename(tmp, dir); err != nil {
		if _, statErr := os.Lstat(dir); statErr == nil {
			return nil
		}
		return fmt.Errorf("install ingester directory %s: %w", dir, err)
	}
	cleanup = false
	return nil
}

// DecodeSettingsBytes decodes built-in defaults and optional setting.toml bytes
// without running semantic validation.
func DecodeSettingsBytes(data []byte, hasConfig bool) (SettingsFile, error) {
	cfg := SettingsFile{
		Harness:  "claude",
		Model:    "sonnet",
		Schedule: "15m",
	}
	if b, err := defaults.Files.ReadFile("ingester/setting.toml"); err == nil {
		if err := decodeSettings(b, &cfg); err != nil {
			return SettingsFile{}, fmt.Errorf("decode built-in ingester settings: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return SettingsFile{}, fmt.Errorf("read built-in ingester settings: %w", err)
	}
	if hasConfig {
		if err := decodeSettings(data, &cfg); err != nil {
			return SettingsFile{}, err
		}
	}
	return cfg, nil
}

// LoadSettingsBytes decodes and semantically validates candidate setting.toml bytes.
func LoadSettingsBytes(home string, data []byte, hasConfig bool) (Config, error) {
	dir := Dir(home)
	path := filepath.Join(dir, "setting.toml")
	sf, err := DecodeSettingsBytes(data, hasConfig)
	if err != nil {
		return Config{}, fmt.Errorf("invalid settings in %s; correct the TOML: %w", path, err)
	}
	if !ValidHarness(sf.Harness) {
		return Config{}, fmt.Errorf("invalid harness %q in %s; use one of %s", sf.Harness, path, strings.Join(ValidHarnesses, ", "))
	}
	if !ValidModel(sf.Model) {
		return Config{}, fmt.Errorf("invalid model %q in %s; provide a valid model name not starting with '-'", sf.Model, path)
	}
	d, err := time.ParseDuration(sf.Schedule)
	if err != nil || d < time.Minute {
		return Config{}, fmt.Errorf("invalid schedule %q in %s; set schedule to at least 1m", sf.Schedule, path)
	}
	return Config{
		Dir:                dir,
		Harness:            sf.Harness,
		Model:              sf.Model,
		Schedule:           d,
		SettingsOverridden: hasConfig,
	}, nil
}

// Load reads shared settings, AGENTS.md, and source skills without writing to disk.
// If <home>/.mobius/ingester does not exist, embedded defaults are read.
// Individual skill file errors stay on the corresponding Ingester.Err.
func Load(home string) (Config, []Ingester, error) {
	dir := Dir(home)
	info, statErr := os.Stat(dir)
	diskExists := false
	if statErr == nil {
		if !info.IsDir() {
			return Config{}, nil, fmt.Errorf("%s is not a directory; move it away and retry", dir)
		}
		diskExists = true
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return Config{}, nil, fmt.Errorf("inspect ingester directory %s: %w", dir, statErr)
	}

	var (
		cfg        Config
		err        error
		agentsData []byte
		agentsPath string
	)

	if !diskExists {
		cfg, err = LoadSettingsBytes(home, nil, false)
		if err != nil {
			return Config{}, nil, err
		}
		agentsPath = "defaults/ingester/AGENTS.md"
		agentsData, err = defaults.Files.ReadFile("ingester/AGENTS.md")
		if err != nil {
			return Config{}, nil, fmt.Errorf("read built-in AGENTS.md: %w", err)
		}
	} else {
		settingPath := filepath.Join(dir, "setting.toml")
		settingBytes, readErr := os.ReadFile(settingPath)
		if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
			return Config{}, nil, fmt.Errorf("read %s: %w", settingPath, readErr)
		}
		cfg, err = LoadSettingsBytes(home, settingBytes, readErr == nil)
		if err != nil {
			return Config{}, nil, err
		}

		agentsPath = filepath.Join(dir, "AGENTS.md")
		agentsData, err = os.ReadFile(agentsPath)
		if err != nil {
			return Config{}, nil, fmt.Errorf("read %s: %w", agentsPath, err)
		}
		cfg.AgentsOverridden = true
	}

	entries, err := parseAgentsSources(agentsPath, agentsData)
	if err != nil {
		return cfg, nil, err
	}

	list := make([]Ingester, 0, len(entries))
	for _, entry := range entries {
		in := Ingester{
			Name:    entry.name,
			File:    entry.file,
			Enabled: entry.enabled,
		}
		var (
			raw      []byte
			readErr  error
			fileHint string
		)
		if !diskExists {
			fileHint = entry.file
			raw, readErr = defaults.Files.ReadFile("ingester/" + entry.file)
		} else {
			fullPath := filepath.Join(dir, entry.file)
			fileHint = entry.file
			raw, readErr = os.ReadFile(fullPath)
			if readErr == nil {
				in.SkillOverridden = true
			}
		}
		if readErr != nil {
			in.Err = fmt.Errorf("read skill file %s: %w", filepath.Join(dir, entry.file), readErr)
			list = append(list, in)
			continue
		}

		fm, body, fmErr := parseFrontmatter(fileHint, string(raw))
		if fmErr != nil {
			in.Err = fmErr
			list = append(list, in)
			continue
		}
		in.AllowedCommands = fm.allowedCommands
		in.MCPServers = fm.mcpServers
		in.AllowedTools = fm.allowedTools
		in.Skill = body

		if in.Enabled && !in.HasUsableTools() {
			in.Err = fmt.Errorf("enabled ingester %q needs at least one allowed_commands or mcp_servers entry; edit %s", in.Name, filepath.Join(dir, entry.file))
		}
		list = append(list, in)
	}
	return cfg, list, nil
}

func decodeSettings(data []byte, cfg *SettingsFile) error {
	dec := toml.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(cfg)
}

type sourceEntry struct {
	name    string
	file    string
	enabled bool
}

func parseAgentsSources(path string, data []byte) ([]sourceEntry, error) {
	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(content, "\n")

	var (
		entries      []sourceEntry
		seen         = map[string]bool{}
		foundSources bool
		inSources    bool
		inFence      bool
		inComment    bool
		fenceChar    byte
		fenceLen     int
	)

	for idx, raw := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(raw)

		if !inComment {
			if fc, fl, ok := matchFence(trimmed); ok {
				if !inFence {
					inFence = true
					fenceChar = fc
					fenceLen = fl
				} else if fc == fenceChar && fl >= fenceLen && strings.TrimSpace(trimmed[fl:]) == "" {
					inFence = false
				}
				continue
			}
		}
		if inFence {
			continue
		}

		cleaned, nextInComment := stripHTMLComments(raw, inComment)
		inComment = nextInComment
		trimmed = strings.TrimSpace(cleaned)
		if trimmed == "" {
			continue
		}

		if isSourcesHeading(trimmed) {
			foundSources = true
			inSources = true
			continue
		}
		if inSources && isTopOrSectionHeading(trimmed) {
			inSources = false
			continue
		}
		if !inSources {
			continue
		}
		if strings.HasPrefix(trimmed, "- [") || strings.HasPrefix(trimmed, "* [") {
			m := sourceLine.FindStringSubmatch(trimmed)
			if m == nil {
				return nil, fmt.Errorf("%s:%d: malformed source entry; expected \"- [ ] [name](file.md)\" or \"- [x] [name](file.md)\"", path, lineNum)
			}
			enabled := strings.EqualFold(m[1], "x")
			name := strings.TrimSpace(m[2])
			file := strings.TrimSpace(m[3])

			if !ValidName(name) {
				return nil, fmt.Errorf("%s:%d: invalid ingester name %q; use lowercase letters, digits, and hyphens", path, lineNum, name)
			}
			if seen[name] {
				return nil, fmt.Errorf("%s:%d: duplicate ingester name %q", path, lineNum, name)
			}
			if err := validateSkillFilename(file); err != nil {
				return nil, fmt.Errorf("%s:%d: %v", path, lineNum, err)
			}
			seen[name] = true
			entries = append(entries, sourceEntry{
				name:    name,
				file:    file,
				enabled: enabled,
			})
		}
	}

	if !foundSources {
		return nil, fmt.Errorf("%s: missing \"## Sources\" section", path)
	}
	return entries, nil
}

func stripHTMLComments(line string, inComment bool) (string, bool) {
	var b strings.Builder
	rest := line
	for len(rest) > 0 {
		if inComment {
			end := strings.Index(rest, "-->")
			if end < 0 {
				return b.String(), true
			}
			rest = rest[end+3:]
			inComment = false
			continue
		}
		start := strings.Index(rest, "<!--")
		if start < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:start])
		rest = rest[start+4:]
		inComment = true
	}
	return b.String(), inComment
}

func matchFence(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func isSourcesHeading(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "##") {
		return false
	}
	if len(trimmed) > 2 && trimmed[2] == '#' {
		return false
	}
	rest := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(trimmed[2:]), "##"))
	return rest == "Sources"
}

func isTopOrSectionHeading(trimmed string) bool {
	if strings.HasPrefix(trimmed, "# ") || trimmed == "#" {
		return true
	}
	if strings.HasPrefix(trimmed, "## ") || trimmed == "##" {
		return true
	}
	return false
}

func validateSkillFilename(file string) error {
	if file == "" {
		return errors.New("skill filename must not be empty")
	}
	if strings.ContainsAny(file, `/\`) || strings.Contains(file, "..") || filepath.Base(file) != file {
		return fmt.Errorf("invalid skill filename %q; must be a plain filename inside the ingester folder", file)
	}
	if strings.EqualFold(file, "AGENTS.md") {
		return errors.New("skill filename cannot be AGENTS.md")
	}
	if !strings.HasSuffix(file, ".md") || file == ".md" {
		return fmt.Errorf("invalid skill filename %q; must end with .md", file)
	}
	return nil
}

type frontmatter struct {
	allowedCommands []string
	mcpServers      []string
	allowedTools    []string
}

func parseFrontmatter(fileLabel, content string) (frontmatter, string, error) {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return frontmatter{}, strings.TrimSpace(norm), nil
	}

	endIdx := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return frontmatter{}, "", fmt.Errorf("%s:1: unclosed YAML frontmatter (missing closing ---)", fileLabel)
	}

	var (
		fm         frontmatter
		seenKeys   = map[string]bool{}
		activeKey  string
		activeList *[]string
	)

	setTarget := func(key string) (*[]string, bool) {
		switch key {
		case "allowed_commands":
			return &fm.allowedCommands, true
		case "mcp_servers":
			return &fm.mcpServers, true
		case "allowed_tools":
			return &fm.allowedTools, true
		default:
			return nil, false
		}
	}

	for i := 1; i < endIdx; i++ {
		lineNum := i + 1
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// Block list item?
		if strings.HasPrefix(trimmed, "-") && (len(trimmed) == 1 || trimmed[1] == ' ' || trimmed[1] == '\t') {
			if activeList == nil {
				return frontmatter{}, "", fmt.Errorf("%s:%d: unexpected list item outside a key", fileLabel, lineNum)
			}
			itemRaw := strings.TrimSpace(trimmed[1:])
			val, err := parseYAMLScalar(itemRaw)
			if err != nil {
				return frontmatter{}, "", fmt.Errorf("%s:%d: invalid %s item: %w", fileLabel, lineNum, activeKey, err)
			}
			*activeList = append(*activeList, val)
			continue
		}

		colon := strings.IndexByte(trimmed, ':')
		if colon < 0 {
			return frontmatter{}, "", fmt.Errorf("%s:%d: invalid frontmatter line", fileLabel, lineNum)
		}
		key := strings.TrimSpace(trimmed[:colon])
		target, ok := setTarget(key)
		if !ok {
			return frontmatter{}, "", fmt.Errorf("%s:%d: unknown frontmatter key %q", fileLabel, lineNum, key)
		}
		if seenKeys[key] {
			return frontmatter{}, "", fmt.Errorf("%s:%d: duplicate frontmatter key %q", fileLabel, lineNum, key)
		}
		seenKeys[key] = true

		rest := stripYAMLComment(strings.TrimSpace(trimmed[colon+1:]))
		if rest == "" {
			activeKey = key
			activeList = target
			continue
		}
		activeKey = ""
		activeList = nil

		items, err := parseYAMLInlineList(rest)
		if err != nil {
			return frontmatter{}, "", fmt.Errorf("%s:%d: invalid %s list: %w", fileLabel, lineNum, key, err)
		}
		*target = items
	}

	body := strings.TrimSpace(strings.Join(lines[endIdx+1:], "\n"))
	return fm, body, nil
}

func stripYAMLComment(s string) string {
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if quote == '"' && !escaped && c == '\\' {
				escaped = true
				continue
			}
			if !escaped && c == quote {
				if quote == '\'' && i+1 < len(s) && s[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			}
			escaped = false
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func parseYAMLInlineList(s string) ([]string, error) {
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil, errors.New("expected a YAML list (inline [...] or block - items)")
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return []string{}, nil
	}
	var (
		parts   []string
		start   int
		quote   byte
		escaped bool
	)
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if quote != 0 {
			if quote == '"' && !escaped && c == '\\' {
				escaped = true
				continue
			}
			if !escaped && c == quote {
				if quote == '\'' && i+1 < len(inner) && inner[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			}
			escaped = false
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case ',':
			parts = append(parts, strings.TrimSpace(inner[start:i]))
			start = i + 1
		}
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote in list")
	}
	parts = append(parts, strings.TrimSpace(inner[start:]))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			return nil, errors.New("empty list element")
		}
		val, err := parseYAMLScalar(p)
		if err != nil {
			return nil, err
		}
		out = append(out, val)
	}
	return out, nil
}

func parseYAMLScalar(raw string) (string, error) {
	s := stripYAMLComment(raw)
	if s == "" {
		return "", errors.New("empty value")
	}
	if s[0] == '"' {
		if len(s) < 2 || s[len(s)-1] != '"' {
			return "", errors.New("unclosed double-quoted string")
		}
		var b strings.Builder
		for i := 1; i < len(s)-1; i++ {
			c := s[i]
			if c == '\\' {
				i++
				if i >= len(s)-1 {
					return "", errors.New("incomplete escape sequence")
				}
				switch s[i] {
				case '"', '\\', '/':
					b.WriteByte(s[i])
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte('\\')
					b.WriteByte(s[i])
				}
				continue
			}
			b.WriteByte(c)
		}
		return b.String(), nil
	}
	if s[0] == '\'' {
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return "", errors.New("unclosed single-quoted string")
		}
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	return s, nil
}

// LoadGrading returns the built-in grading rules or the complete user override.
func LoadGrading(home string) (string, bool, error) {
	path := filepath.Join(home, ".mobius", "grading.md")
	data, err := os.ReadFile(path)
	if err == nil {
		return string(data), true, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", false, fmt.Errorf("read grading rules %s: %w", path, err)
	}
	data, err = defaults.Files.ReadFile("grading.md")
	if err != nil {
		return "", false, fmt.Errorf("read built-in grading rules: %w", err)
	}
	return string(data), false, nil
}
