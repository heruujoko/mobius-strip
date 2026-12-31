// Package termtext makes text from outside safe to print on a terminal. Issue
// text could otherwise move the cursor, set the clipboard or disguise itself.
package termtext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxMarks limits combining marks on one character. Longer stacks are drawn
// over the lines above and below.
const maxMarks = 4

// Line cleans a text that belongs on one line.
func Line(s string) string { return clean(s, false) }

// Text cleans a text that may have several lines.
func Text(s string) string { return clean(s, true) }

func clean(s string, multiline bool) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = stripSequences(s)
	var b strings.Builder
	b.Grow(len(s))
	var prev rune // last rune kept
	marks := 0
	for i, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029':
			r = ' '
			if multiline {
				r = '\n'
			}
		case r == '\t':
			if multiline {
				b.WriteString("   ") // code in issues is often indented with tabs
			}
			r = ' '
		case r == '\u200d':
			next, _ := utf8.DecodeRuneInString(s[i+len("\u200d"):])
			if !emojiPart(prev) || !emojiPart(next) {
				continue
			}
		case r == '\ufe0e' || r == '\ufe0f':
			// These choose between the text and emoji form of a symbol.
			if prev == 0 || prev == ' ' || prev == '\n' || invisible(prev) {
				continue
			}
		case unicode.IsControl(r) || invisible(r):
			continue
		case unicode.Is(unicode.Zs, r) || r == '\u2800': // U+2800 is an empty braille cell
			r = ' '
		}
		if unicode.In(r, unicode.Mn, unicode.Me) {
			if marks++; marks > maxMarks {
				continue
			}
		} else {
			marks = 0
		}
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

// invisible reports characters that draw nothing: bidirectional controls, zero
// width characters, tags, fillers and variation selectors.
func invisible(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// emojiPart reports characters that can stand next to a joiner in an emoji.
func emojiPart(r rune) bool {
	return r >= 0x1f000 && r <= 0x1faff || r >= 0x2190 && r <= 0x2bff || r == '\ufe0f'
}

// stripSequences removes whole escape sequences, so that their parameters do
// not stay behind as text. Leftover control characters are removed later.
func stripSequences(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r == 0x1b || r >= 0x80 && r <= 0x9f }) {
		return s
	}
	in := []rune(s)
	out := make([]rune, 0, len(in))
	// Past this index no string terminator follows. It keeps a text with many
	// unfinished sequences from being searched again for each of them.
	noEnd := len(in)
	for i := 0; i < len(in); i++ {
		kind := in[i]
		if kind == 0x1b {
			if i+1 == len(in) {
				break
			}
			i++
			kind = in[i]
			if kind >= 0x40 && kind <= 0x5f {
				kind += 0x40 // ESC [ is the 7-bit form of U+009B, and so on
			} else {
				for i < len(in) && in[i] >= 0x20 && in[i] <= 0x2f {
					i++
				}
				if i < len(in) && (in[i] < 0x30 || in[i] > 0x7e) {
					i-- // not a sequence: only the ESC goes
				}
				continue
			}
		}
		switch kind {
		case 0x9b: // CSI: parameters, then one final character
			for i+1 < len(in) && in[i+1] >= 0x20 && in[i+1] <= 0x3f {
				i++
			}
			if i+1 < len(in) && in[i+1] >= 0x40 && in[i+1] <= 0x7e {
				i++
			}
		case 0x90, 0x98, 0x9d, 0x9e, 0x9f: // DCS, SOS, OSC, PM, APC: until a terminator
			// Without a terminator the text stays, so nothing is hidden.
			if i >= noEnd {
				continue
			}
			if end := stringEnd(in, i+1); end >= 0 {
				i = end
			} else {
				noEnd = i
			}
		default:
			if kind < 0x80 || kind > 0x9f {
				out = append(out, kind)
			}
		}
	}
	return string(out)
}

// stringEnd returns the index of the last rune of the next BEL or ST.
func stringEnd(in []rune, from int) int {
	for i := from; i < len(in); i++ {
		if in[i] == 0x07 || in[i] == 0x9c || in[i] == '\\' && in[i-1] == 0x1b {
			return i
		}
	}
	return -1
}
