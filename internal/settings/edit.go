package settings

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2/unstable"
)

type fieldEdit struct {
	displayKey string
	table      []string
	leaf       string
	valueTOML  string
}

func (f fieldEdit) fullPath() []string {
	out := make([]string, 0, len(f.table)+1)
	out = append(out, f.table...)
	out = append(out, f.leaf)
	return out
}

func (f fieldEdit) tableName() string {
	return strings.Join(f.table, ".")
}

type byteSpan struct {
	start int
	end   int
}

type byteEdit struct {
	start int
	end   int
	text  string
}

type tableSection struct {
	headerEnd int
	lastKVEnd int
	hasKV     bool
}

// editTOML changes only the requested value ranges, or inserts missing keys
// into their table, keeping comments, order and formatting untouched.
func editTOML(src []byte, path string, edits []fieldEdit) ([]byte, error) {
	if len(src) == 0 {
		return buildNewTOML(edits), nil
	}

	var p unstable.Parser
	p.Reset(src)

	var currentTable []string
	firstTableStart := -1
	rootInsertPos := 0
	hasRootKV := false
	sections := map[string]*tableSection{}
	dottedEnd := map[string]int{}
	found := make([]*byteSpan, len(edits))

	for p.NextExpression() {
		expr := p.Expression()
		switch expr.Kind {
		case unstable.Table:
			kp, firstKey, lastKey := nodeKeys(expr)
			if firstKey == nil || !validSpan(src, firstKey.start, lastKey.end) {
				return nil, fmt.Errorf("cannot edit %s: unsupported TOML layout; fix the file and retry", path)
			}
			if firstTableStart < 0 {
				firstTableStart = lineStart(src, firstKey.start)
			}
			name := strings.Join(kp, ".")
			if _, dup := sections[name]; dup {
				return nil, fmt.Errorf("cannot edit %s: table [%s] appears more than once; fix the file and retry", path, name)
			}
			for _, ed := range edits {
				if len(ed.table) > 0 && slices.Equal(kp, ed.table) {
					sections[name] = &tableSection{headerEnd: lineEnd(src, lastKey.end)}
					break
				}
			}
			currentTable = kp

		case unstable.ArrayTable:
			kp, firstKey, _ := nodeKeys(expr)
			if firstKey != nil && firstTableStart < 0 && firstKey.start >= 0 && firstKey.start <= len(src) {
				firstTableStart = lineStart(src, firstKey.start)
			}
			for _, ed := range edits {
				full := ed.fullPath()
				if isPrefix(kp, full) || isPrefix(full, kp) {
					return nil, fmt.Errorf("cannot edit %s in %s: [[%s]] is an array table; change it to a [%s] table section and retry", ed.displayKey, path, strings.Join(kp, "."), ed.tableName())
				}
			}
			currentTable = kp

		case unstable.KeyValue:
			kp, _, lastKey := nodeKeys(expr)
			val := expr.Value()
			if val == nil || !val.Valid() || lastKey == nil {
				return nil, fmt.Errorf("cannot edit %s: invalid key-value layout; fix the file and retry", path)
			}
			exprStart := int(expr.Raw.Offset)
			exprEnd := exprStart + int(expr.Raw.Length)
			if !validSpan(src, exprStart, exprEnd) {
				return nil, fmt.Errorf("cannot edit %s: unsupported TOML value layout; fix the file and retry", path)
			}
			valStart, ok := findValueStart(src, lastKey.end, exprEnd)
			if !ok {
				return nil, fmt.Errorf("cannot edit %s: unsupported TOML key-value layout; fix the file and retry", path)
			}
			valEnd := exprEnd
			kvEnd := lineEnd(src, valEnd)
			if len(currentTable) == 0 {
				rootInsertPos = kvEnd
				hasRootKV = true
			} else if sec, ok := sections[strings.Join(currentTable, ".")]; ok {
				sec.lastKVEnd = kvEnd
				sec.hasKV = true
			}
			effPath := make([]string, 0, len(currentTable)+len(kp))
			effPath = append(effPath, currentTable...)
			effPath = append(effPath, kp...)

			for i, ed := range edits {
				full := ed.fullPath()
				switch {
				case slices.Equal(effPath, full):
					if found[i] != nil {
						return nil, fmt.Errorf("cannot edit %s in %s: key appears more than once; fix the file and retry", ed.displayKey, path)
					}
					if val.Kind == unstable.InlineTable {
						return nil, fmt.Errorf("cannot edit %s in %s: value is an inline table; fix the file and retry", ed.displayKey, path)
					}
					span := byteSpan{start: valStart, end: valEnd}
					found[i] = &span
				case isPrefix(effPath, full):
					if val.Kind == unstable.InlineTable {
						return nil, fmt.Errorf("cannot edit %s in %s: [%s] is an inline table; change it to a [%s] table section and retry", ed.displayKey, path, strings.Join(effPath, "."), ed.tableName())
					}
					return nil, fmt.Errorf("cannot edit %s in %s: %s is not a table; fix the file and retry", ed.displayKey, path, strings.Join(effPath, "."))
				case isPrefix(full, effPath):
					return nil, fmt.Errorf("cannot edit %s in %s: key has nested subkeys; fix the file and retry", ed.displayKey, path)
				case len(currentTable) == 0 && len(ed.table) > 0 && len(kp) > len(ed.table) && slices.Equal(kp[:len(ed.table)], ed.table):
					dottedEnd[ed.tableName()] = kvEnd
				}
			}
		}
	}
	if err := p.Error(); err != nil {
		return nil, fmt.Errorf("cannot parse %s; fix the TOML and retry", path)
	}

	eol := detectEOL(src)
	var ops []byteEdit
	var rootLines []string
	tableLines := map[string][]string{}
	dottedLines := map[string][]string{}
	newTableOrder := []string{}
	newTableLines := map[string][]string{}

	for i, ed := range edits {
		if found[i] != nil {
			ops = append(ops, byteEdit{start: found[i].start, end: found[i].end, text: ed.valueTOML})
			continue
		}
		if len(ed.table) == 0 {
			rootLines = append(rootLines, ed.leaf+" = "+ed.valueTOML)
			continue
		}
		tname := ed.tableName()
		if _, ok := sections[tname]; ok {
			tableLines[tname] = append(tableLines[tname], ed.leaf+" = "+ed.valueTOML)
			continue
		}
		if _, ok := dottedEnd[tname]; ok {
			dottedLines[tname] = append(dottedLines[tname], tname+"."+ed.leaf+" = "+ed.valueTOML)
			continue
		}
		if _, ok := newTableLines[tname]; !ok {
			newTableOrder = append(newTableOrder, tname)
		}
		newTableLines[tname] = append(newTableLines[tname], ed.leaf+" = "+ed.valueTOML)
	}

	// Group insertions that land at the exact same offset so their order stays deterministic.
	insertAt := map[int]string{}
	addInsert := func(pos int, text string) {
		insertAt[pos] += text
	}

	if len(rootLines) > 0 {
		pos := len(src)
		if hasRootKV {
			pos = rootInsertPos
		} else if firstTableStart >= 0 {
			pos = firstTableStart
		}
		addInsert(pos, formatInsertLines(src, pos, rootLines, eol))
	}
	for tname, lines := range tableLines {
		sec := sections[tname]
		pos := sec.headerEnd
		if sec.hasKV {
			pos = sec.lastKVEnd
		}
		addInsert(pos, formatInsertLines(src, pos, lines, eol))
	}
	for tname, lines := range dottedLines {
		pos := dottedEnd[tname]
		addInsert(pos, formatInsertLines(src, pos, lines, eol))
	}
	if len(newTableOrder) > 0 {
		pos := len(src)
		var b strings.Builder
		prefix := eol + eol
		switch {
		case bytes.HasSuffix(src, []byte("\n\n")), bytes.HasSuffix(src, []byte("\r\n\r\n")):
			prefix = ""
		case src[len(src)-1] == '\n':
			prefix = eol
		case insertAt[pos] != "":
			// Existing insert at EOF already starts with eol if needed.
			prefix = eol + eol
		}
		for i, tname := range newTableOrder {
			if i == 0 {
				b.WriteString(prefix)
			} else {
				b.WriteString(eol)
			}
			b.WriteString("[")
			b.WriteString(tname)
			b.WriteString("]")
			b.WriteString(eol)
			for _, line := range newTableLines[tname] {
				b.WriteString(line)
				b.WriteString(eol)
			}
		}
		addInsert(pos, b.String())
	}
	for pos, text := range insertAt {
		ops = append(ops, byteEdit{start: pos, end: pos, text: text})
	}

	sort.Slice(ops, func(i, j int) bool {
		if ops[i].start != ops[j].start {
			return ops[i].start > ops[j].start
		}
		return ops[i].end > ops[j].end
	})
	for i := 1; i < len(ops); i++ {
		if ops[i].end > ops[i-1].start {
			return nil, fmt.Errorf("cannot edit %s: overlapping edits detected; fix the file and retry", path)
		}
	}

	out := slices.Clone(src)
	for _, op := range ops {
		out = append(out[:op.start], append([]byte(op.text), out[op.end:]...)...)
	}
	return out, nil
}

func buildNewTOML(edits []fieldEdit) []byte {
	var rootLines []string
	tableOrder := []string{}
	tableLines := map[string][]string{}
	for _, ed := range edits {
		if len(ed.table) == 0 {
			rootLines = append(rootLines, ed.leaf+" = "+ed.valueTOML)
			continue
		}
		tname := ed.tableName()
		if _, ok := tableLines[tname]; !ok {
			tableOrder = append(tableOrder, tname)
		}
		tableLines[tname] = append(tableLines[tname], ed.leaf+" = "+ed.valueTOML)
	}
	var b strings.Builder
	for _, line := range rootLines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for i, tname := range tableOrder {
		if len(rootLines) > 0 || i > 0 {
			b.WriteByte('\n')
		}
		b.WriteByte('[')
		b.WriteString(tname)
		b.WriteString("]\n")
		for _, line := range tableLines[tname] {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return []byte(b.String())
}

func formatInsertLines(src []byte, pos int, lines []string, eol string) string {
	if pos == len(src) && len(src) > 0 && src[len(src)-1] != '\n' {
		return eol + strings.Join(lines, eol)
	}
	return strings.Join(lines, eol) + eol
}

func nodeKeys(n *unstable.Node) ([]string, *byteSpan, *byteSpan) {
	var parts []string
	var first, last *byteSpan
	it := n.Key()
	for it.Next() {
		k := it.Node()
		parts = append(parts, string(k.Data))
		sp := byteSpan{start: int(k.Raw.Offset), end: int(k.Raw.Offset + k.Raw.Length)}
		if first == nil {
			f := sp
			first = &f
		}
		l := sp
		last = &l
	}
	return parts, first, last
}

// findValueStart locates the start of the value in a KeyValue expression.
// go-toml's unstable parser omits Raw on Array nodes, so we derive the span
// from the last key and the enclosing KeyValue expression.
func findValueStart(src []byte, afterKey, limit int) (int, bool) {
	i := afterKey
	for i < limit && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i >= limit || src[i] != '=' {
		return 0, false
	}
	i++
	for i < limit && (src[i] == ' ' || src[i] == '\t') {
		i++
	}
	if i >= limit {
		return 0, false
	}
	return i, true
}

func isPrefix(prefix, path []string) bool {
	return len(prefix) < len(path) && slices.Equal(prefix, path[:len(prefix)])
}

func validSpan(src []byte, start, end int) bool {
	return start >= 0 && end >= start && end <= len(src)
}

func lineStart(src []byte, pos int) int {
	for i := pos - 1; i >= 0; i-- {
		if src[i] == '\n' {
			return i + 1
		}
	}
	return 0
}

func lineEnd(src []byte, pos int) int {
	for i := pos; i < len(src); i++ {
		if src[i] == '\n' {
			return i + 1
		}
	}
	return len(src)
}

func detectEOL(src []byte) string {
	if bytes.Contains(src, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}
