// Package settings validates and applies targeted edits to mobius.toml and
// ingester.toml files without disturbing comments, key order or secrets.
package settings

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/heruujoko/mobius-strip/internal/config"
	"github.com/heruujoko/mobius-strip/internal/ingester"
	"github.com/heruujoko/mobius-strip/internal/termtext"
	"github.com/pelletier/go-toml/v2"
)

// Options customizes Set. Tests use BeforeReplace to simulate a concurrent edit.
type Options struct {
	BeforeReplace func(path string)
}

// Assignment is one KEY=VALUE pair from the command line.
type Assignment struct {
	Key   string
	Value string
}

type invalidError struct{ err error }

func (e invalidError) Error() string { return e.err.Error() }
func (e invalidError) Unwrap() error { return e.err }

func invalidf(format string, args ...any) error {
	return invalidError{fmt.Errorf(format, args...)}
}

// ErrorKind returns "invalid" for bad keys, values or configuration, and
// "other" for everything else.
func ErrorKind(err error) string {
	var inv invalidError
	if errors.As(err, &inv) {
		return "invalid"
	}
	return "other"
}

var (
	validDigits = regexp.MustCompile(`^[0-9]+$`)
	validModel  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,127}$`)
	validRepo   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}/[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
)

type parsedAssignment struct {
	key          string
	ingesterName string // empty for mobius.toml
	table        []string
	leaf         string
	boolVal      bool
	intVal       int
	strVal       string
	listVal      []string
	tomlValue    string
}

func (p parsedAssignment) targetKey() string {
	if p.ingesterName == "" {
		return "mobius"
	}
	return "ingester:" + p.ingesterName
}

// Set validates and applies assignments to a single settings file under home.
func Set(home string, assignments []Assignment, opts Options) error {
	parsed, err := parseAssignments(assignments)
	if err != nil {
		return err
	}
	ingesterName := parsed[0].ingesterName
	path := filepath.Join(home, ".mobius", "mobius.toml")
	if ingesterName != "" {
		path = filepath.Join(home, ".mobius", "ingesters", ingesterName, "ingester.toml")
	}

	realPath, oldBytes, oldInfo, existed, err := readTarget(path)
	if err != nil {
		return err
	}

	// Check the existing file before editing so broken TOML fails cleanly
	// without modifying disk. Valid TOML that fails ingester validation (such
	// as enabled = true with repos = []) is allowed here so it can be repaired;
	// validateIngester still requires the new content to load cleanly.
	if ingesterName == "" {
		if _, err := parseMobiusSafe(oldBytes, existed, realPath); err != nil {
			return err
		}
	} else {
		if err := checkIngesterSafe(ingesterName, oldBytes, existed, realPath); err != nil {
			return err
		}
	}

	edits := make([]fieldEdit, 0, len(parsed))
	for _, p := range parsed {
		edits = append(edits, fieldEdit{
			displayKey: p.key,
			table:      p.table,
			leaf:       p.leaf,
			valueTOML:  p.tomlValue,
		})
	}
	newBytes, err := editTOML(oldBytes, realPath, edits)
	if err != nil {
		return err
	}

	if ingesterName == "" {
		if err := validateMobius(realPath, oldBytes, existed, newBytes, parsed); err != nil {
			return err
		}
	} else {
		if err := validateIngester(home, ingesterName, realPath, oldBytes, existed, newBytes, parsed); err != nil {
			return err
		}
	}

	if existed && bytes.Equal(oldBytes, newBytes) {
		return nil
	}
	if opts.BeforeReplace != nil {
		opts.BeforeReplace(realPath)
	}
	return writeAtomic(realPath, newBytes, oldBytes, oldInfo, existed)
}

func parseAssignments(assignments []Assignment) ([]parsedAssignment, error) {
	if len(assignments) == 0 {
		return nil, invalidf("no settings given; pass at least one KEY=VALUE")
	}
	parsed := make([]parsedAssignment, 0, len(assignments))
	seen := map[string]bool{}
	target := ""
	for _, a := range assignments {
		if seen[a.Key] {
			return nil, invalidf("setting %q appears more than once; pass each key once", termtext.Line(a.Key))
		}
		p, err := parseOne(a)
		if err != nil {
			return nil, err
		}
		if target == "" {
			target = p.targetKey()
		} else if p.targetKey() != target {
			return nil, invalidf("cannot change settings in two files at once; run a separate command for each file")
		}
		seen[p.key] = true
		parsed = append(parsed, p)
	}
	return parsed, nil
}

func parseOne(a Assignment) (parsedAssignment, error) {
	switch a.Key {
	case "outer.auto_signal_inner":
		b, err := parseBool(a.Key, a.Value)
		if err != nil {
			return parsedAssignment{}, err
		}
		return parsedAssignment{key: a.Key, table: []string{"outer"}, leaf: "auto_signal_inner", boolVal: b, tomlValue: strconv.FormatBool(b)}, nil
	case "outer.run_timeout":
		if err := validateDuration(a.Key, a.Value, 10*time.Second, 30*time.Minute); err != nil {
			return parsedAssignment{}, err
		}
		return parsedAssignment{key: a.Key, table: []string{"outer"}, leaf: "run_timeout", strVal: a.Value, tomlValue: strconv.Quote(a.Value)}, nil
	case "outer.max_runs_per_hour":
		n, err := parsePositiveInt(a.Key, a.Value)
		if err != nil {
			return parsedAssignment{}, err
		}
		return parsedAssignment{key: a.Key, table: []string{"outer"}, leaf: "max_runs_per_hour", intVal: n, tomlValue: strconv.Itoa(n)}, nil
	case "outer.grading_model":
		if !validModel.MatchString(a.Value) {
			return parsedAssignment{}, invalidf("%s must be a valid model name and must not start with '-'", a.Key)
		}
		return parsedAssignment{key: a.Key, table: []string{"outer"}, leaf: "grading_model", strVal: a.Value, tomlValue: strconv.Quote(a.Value)}, nil
	}

	if rest, ok := strings.CutPrefix(a.Key, "ingester."); ok {
		name, field, ok := strings.Cut(rest, ".")
		if !ok || !ingester.ValidName(name) {
			return parsedAssignment{}, invalidf("unknown or invalid setting %q; use ingester.NAME.<field> with a valid ingester name", termtext.Line(a.Key))
		}
		switch field {
		case "enabled":
			b, err := parseBool(a.Key, a.Value)
			if err != nil {
				return parsedAssignment{}, err
			}
			return parsedAssignment{key: a.Key, ingesterName: name, leaf: "enabled", boolVal: b, tomlValue: strconv.FormatBool(b)}, nil
		case "schedule":
			if err := validateDuration(a.Key, a.Value, time.Minute, 0); err != nil {
				return parsedAssignment{}, err
			}
			return parsedAssignment{key: a.Key, ingesterName: name, leaf: "schedule", strVal: a.Value, tomlValue: strconv.Quote(a.Value)}, nil
		case "model":
			if !validModel.MatchString(a.Value) {
				return parsedAssignment{}, invalidf("%s must be a valid model name and must not start with '-'", a.Key)
			}
			return parsedAssignment{key: a.Key, ingesterName: name, leaf: "model", strVal: a.Value, tomlValue: strconv.Quote(a.Value)}, nil
		case "settings.repos":
			repos, err := parseRepos(a.Key, a.Value)
			if err != nil {
				return parsedAssignment{}, err
			}
			return parsedAssignment{key: a.Key, ingesterName: name, table: []string{"settings"}, leaf: "repos", listVal: repos, tomlValue: formatStringList(repos)}, nil
		}
	}

	return parsedAssignment{}, invalidf("setting %q is unknown or read-only; run \"mobius settings --help\" for allowed keys", termtext.Line(a.Key))
}

func parseBool(key, val string) (bool, error) {
	switch val {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, invalidf("%s must be true or false", key)
	}
}

func parsePositiveInt(key, val string) (int, error) {
	if !validDigits.MatchString(val) {
		return 0, invalidf("%s must be a whole number of at least 1", key)
	}
	n, err := strconv.Atoi(val)
	if err != nil || n < 1 {
		return 0, invalidf("%s must be a whole number of at least 1", key)
	}
	return n, nil
}

func validateDuration(key, val string, min, max time.Duration) error {
	if val != strings.TrimSpace(val) || val == "" {
		return invalidf("%s must be a valid duration such as 5m", key)
	}
	d, err := time.ParseDuration(val)
	if err != nil {
		return invalidf("%s must be a valid duration such as 5m", key)
	}
	if d < min {
		if max > 0 {
			return invalidf("%s must be between %s and %s", key, min, max)
		}
		return invalidf("%s must be at least %s", key, min)
	}
	if max > 0 && d > max {
		return invalidf("%s must be between %s and %s", key, min, max)
	}
	return nil
}

func parseRepos(key, val string) ([]string, error) {
	if val == "" {
		return []string{}, nil
	}
	parts := strings.Split(val, ",")
	repos := make([]string, 0, len(parts))
	for _, part := range parts {
		repo := strings.Trim(part, " \t")
		if !validRepo.MatchString(repo) {
			return nil, invalidf("%s must be a comma-separated list of owner/repo entries (or empty)", key)
		}
		repos = append(repos, repo)
	}
	return repos, nil
}

func formatStringList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func parseMobiusSafe(data []byte, existed bool, path string) (config.Config, error) {
	if !existed {
		return config.Default(), nil
	}
	cfg, err := config.Parse(bytes.NewReader(data))
	if err != nil {
		return config.Config{}, invalidError{sanitizeTOMLError(err, path, true)}
	}
	return cfg, nil
}

func validateMobius(path string, oldBytes []byte, oldExisted bool, newBytes []byte, parsed []parsedAssignment) error {
	oldCfg, err := parseMobiusSafe(oldBytes, oldExisted, path)
	if err != nil {
		return err
	}
	newCfg, err := parseMobiusSafe(newBytes, true, path)
	if err != nil {
		return err
	}
	expected := oldCfg
	for _, p := range parsed {
		switch p.key {
		case "outer.auto_signal_inner":
			expected.Outer.AutoSignalInner = p.boolVal
		case "outer.run_timeout":
			expected.Outer.RunTimeout = p.strVal
		case "outer.max_runs_per_hour":
			expected.Outer.MaxRunsPerHour = p.intVal
		case "outer.grading_model":
			expected.Outer.GradingModel = p.strVal
		}
	}
	if !reflect.DeepEqual(newCfg, expected) {
		return fmt.Errorf("refused to write %s: edit would change unexpected settings", path)
	}
	return nil
}

func checkIngesterSafe(name string, data []byte, existed bool, path string) error {
	if _, err := ingester.DecodeBytes(name, data, existed); err != nil {
		return invalidError{sanitizeTOMLError(err, path, false)}
	}
	return nil
}

func validateIngester(home, name, path string, oldBytes []byte, oldExisted bool, newBytes []byte, parsed []parsedAssignment) error {
	oldCfg, err := ingester.DecodeBytes(name, oldBytes, oldExisted)
	if err != nil {
		return invalidError{sanitizeTOMLError(err, path, false)}
	}
	newCfg, err := ingester.DecodeBytes(name, newBytes, true)
	if err != nil {
		return invalidError{sanitizeTOMLError(err, path, false)}
	}
	newIn := ingester.LoadBytes(home, name, newBytes, true)
	if newIn.Err != nil {
		return invalidError{sanitizeTOMLError(newIn.Err, path, false)}
	}
	expected := oldCfg
	if oldCfg.Settings != nil {
		expected.Settings = make(map[string]any, len(oldCfg.Settings))
		for k, v := range oldCfg.Settings {
			expected.Settings[k] = v
		}
	}
	for _, p := range parsed {
		switch p.leaf {
		case "enabled":
			expected.Enabled = p.boolVal
		case "schedule":
			expected.Schedule = p.strVal
		case "model":
			expected.Model = p.strVal
		case "repos":
			if expected.Settings == nil {
				expected.Settings = map[string]any{}
			}
			vals := make([]any, len(p.listVal))
			for i, s := range p.listVal {
				vals[i] = s
			}
			expected.Settings["repos"] = vals
		}
	}
	if !reflect.DeepEqual(newCfg, expected) {
		return fmt.Errorf("refused to write %s: edit would change unexpected settings", path)
	}
	return nil
}

// sanitizeTOMLError strips raw TOML lines and dynamic arsenal names so errors
// cannot expose secrets such as daemon.api_token.
func sanitizeTOMLError(err error, path string, hideArsenal bool) error {
	var strict *toml.StrictMissingError
	if errors.As(err, &strict) && len(strict.Errors) > 0 {
		e := strict.Errors[0]
		line, _ := e.Position()
		name := termtext.Line(strings.Join(e.Key(), "."))
		if len(name) > 100 {
			name = name[:100]
		}
		return fmt.Errorf("unknown setting %q on line %d in %s; fix the file and retry", name, line, path)
	}
	var decode *toml.DecodeError
	if errors.As(err, &decode) {
		line, _ := decode.Position()
		return fmt.Errorf("invalid TOML on line %d in %s; fix the file and retry", line, path)
	}
	if hideArsenal && strings.HasPrefix(err.Error(), "arsenal.") {
		return fmt.Errorf("invalid arsenal configuration in %s; fix the file and retry", path)
	}
	return errors.New(termtext.Line(err.Error()))
}

func readTarget(path string) (realPath string, data []byte, info os.FileInfo, existed bool, err error) {
	linfo, lerr := os.Lstat(path)
	if errors.Is(lerr, fs.ErrNotExist) {
		return path, nil, nil, false, nil
	}
	if lerr != nil {
		return "", nil, nil, false, fmt.Errorf("inspect %s; check permissions: %w", path, lerr)
	}
	realPath = path
	if linfo.Mode()&os.ModeSymlink != 0 {
		realPath, err = filepath.EvalSymlinks(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return "", nil, nil, false, fmt.Errorf("symbolic link %s points to a missing file; fix or remove the link", path)
			}
			return "", nil, nil, false, fmt.Errorf("follow symbolic link %s; check permissions: %w", path, err)
		}
	}
	info, err = os.Stat(realPath)
	if err != nil {
		return "", nil, nil, false, fmt.Errorf("inspect %s; check permissions: %w", realPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", nil, nil, false, fmt.Errorf("%s is not a regular file; move it away and retry", realPath)
	}
	data, err = os.ReadFile(realPath)
	if err != nil {
		return "", nil, nil, false, fmt.Errorf("read %s; check permissions: %w", realPath, err)
	}
	return realPath, data, info, true, nil
}

func writeAtomic(realPath string, newBytes, oldBytes []byte, oldInfo os.FileInfo, existed bool) error {
	dir := filepath.Dir(realPath)
	mode := os.FileMode(0o600)
	if existed {
		mode = oldInfo.Mode().Perm()
	} else {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create folder %s; check permissions: %w", dir, err)
		}
	}
	tmp, err := os.CreateTemp(dir, ".mobius-settings-*.tmp")
	if err != nil {
		return fmt.Errorf("write %s; check permissions of %s: %w", realPath, dir, err)
	}
	defer os.Remove(tmp.Name())

	_, err = tmp.Write(newBytes)
	if chmodErr := tmp.Chmod(mode); err == nil {
		err = chmodErr
	}
	if syncErr := tmp.Sync(); err == nil {
		err = syncErr
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write %s; check disk space and permissions: %w", realPath, err)
	}

	if !existed {
		// Hard-link creation fails atomically if the file appeared meanwhile.
		if err := os.Link(tmp.Name(), realPath); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("%s changed while editing; retry", realPath)
			}
			return fmt.Errorf("save %s; check permissions of %s: %w", realPath, dir, err)
		}
		return nil
	}

	curInfo, err := os.Lstat(realPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s changed while editing; retry", realPath)
		}
		return fmt.Errorf("check %s before saving: %w", realPath, err)
	}
	if !os.SameFile(oldInfo, curInfo) {
		return fmt.Errorf("%s changed while editing; retry", realPath)
	}
	curBytes, err := os.ReadFile(realPath)
	if err != nil {
		return fmt.Errorf("check %s before saving: %w", realPath, err)
	}
	if !bytes.Equal(curBytes, oldBytes) {
		return fmt.Errorf("%s changed while editing; retry", realPath)
	}
	if err := os.Rename(tmp.Name(), realPath); err != nil {
		return fmt.Errorf("save %s; check permissions of %s: %w", realPath, dir, err)
	}
	return nil
}
