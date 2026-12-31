package termtext

import (
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func TestLine(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"plain", "Fix login é 日本", "Fix login é 日本"},
		{"colour", "a\x1b[31mred\x1b[0m b", "ared b"},
		{"cursor and clear", "\x1b[2J\x1b[1;1Hx", "x"},
		{"C1 CSI", "a\u009b31mb", "ab"},
		{"raw C1 byte", "a\x9bb", "ab"},
		{"clipboard with BEL", "a\x1b]52;c;ZXZpbA==\x07b", "ab"},
		{"link with ST", "\x1b]8;;http://evil\x1b\\click\x1b]8;;\x1b\\", "click"},
		{"C1 OSC and ST", "a\u009d0;title\u009cb", "ab"},
		{"DCS, APC, PM and SOS", "a\x1bPq#0\x1b\\b\x1b_G\x1b\\c\x1b^x\x1b\\d\x1bXy\x1b\\e", "abcde"},
		{"unfinished OSC keeps text", "a\x1b]0;visible", "a0;visible"},
		{"unfinished CSI", "a\x1b[12", "a"},
		{"nested", "\x1b\x1b[31m[31mx", "[31mx"},
		{"split by a sequence", "\x1b[\x1b[0m31mx", "31mx"},
		{"charset and reset", "\x1b(0a\x1bcb", "ab"},
		{"lone escape at the end", "a\x1b", "a"},
		{"escape before a wide character", "\x1b日", "日"},
		{"controls", "a\x00\x07\x08\x0b\x7f\u0085b", "ab"},
		{"line breaks", "a\nb\r\nc\rd\u2028e", "a b c d e"},
		{"tab", "a\tb", "a b"},
		{"invalid UTF-8", "a\xff\xc3b", "ab"},
		{"escape split by an invalid byte", "\x1b\xff[31mx", "x"},
		{"bidi", "a\u061c\u200e\u200f\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069b", "ab"},
		{"zero width", "a\u200b\u200c\u200d\u2060\ufeff\u00ad\u034f\u3164\u115fb", "ab"},
		{"tags and selectors", "a\U000e0041\U000e007f\U000e0100\ufe01b", "ab"},
		{"unusual spaces", "a\u00a0b\u3000c\u2800d", "a b c d"},
		{"joined emoji", "x 👨\u200d👩\u200d👧 ❤\ufe0f\u200d🔥 y", "x 👨\u200d👩\u200d👧 ❤\ufe0f\u200d🔥 y"},
		{"skin tone", "👩🏽\u200d💻", "👩🏽\u200d💻"},
		{"joiner chain", "👨\u200d\u200d\u200dx", "👨x"},
		{"mark pile", "a" + strings.Repeat("\u0301", 50) + "b", "a" + strings.Repeat("\u0301", 4) + "b"},
	} {
		if got := Line(tc.in); got != tc.want {
			t.Errorf("%s: Line(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestTextKeepsLines(t *testing.T) {
	if got, want := Text("a\r\nb\rc\n\n\td\x1b[31m\ne"), "a\nb\nc\n\n    d\ne"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestManyUnfinishedSequencesAreFast(t *testing.T) {
	start := time.Now()
	Text(strings.Repeat("\x1b]", 500_000))
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func FuzzClean(f *testing.F) {
	f.Add("a\x1b[31mb\x1b]52;c;x\x07\u202e\u009b1m")
	f.Fuzz(func(t *testing.T, s string) {
		if got := Line(s); strings.Contains(got, "\n") {
			t.Fatalf("line break in %q", got)
		}
		got := Text(s)
		if !utf8.ValidString(got) {
			t.Fatalf("invalid UTF-8 in %q", got)
		}
		for _, r := range got {
			if r != '\n' && unicode.IsControl(r) || r != '\u200d' && unicode.Is(unicode.Cf, r) {
				t.Fatalf("%U left in %q", r, got)
			}
		}
	})
}
