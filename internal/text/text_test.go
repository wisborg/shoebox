package text

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	for _, c := range []struct{ in, clean, line string }{
		{"", "", ""},
		{"  a b \n", "a b", "a b"},
		{"a\r\nb\rc\vd\fe\u0085f\u2028g\u2029h", "a\nb\nc\nd\ne\nf\ng\nh", "a b c d e f g h"},
		{"a \n\n\t b", "a \n\n\t b", "a b"},
		{"a\x00b\x1b[31mc\x7f\u009bd\uFFFEe\uFFFF", "ab[31mcde", "ab[31mcde"},
		{"\x01 a \x01", "a", "a"},
		{"\uFEFF \uFEFFa\uFEFFb", "a\uFEFFb", "a\uFEFFb"},
		{"\u200b\u2060 \u3164\u2800", "", ""},
		{"a\xffb", "a\uFFFDb", "a\uFFFDb"},
		// What shapes text is kept: a family, a flag of tags, marks.
		{"👨\u200d👩\u200d👧 🏴\U000E0067\U000E0062\U000E007F \u200fא", "👨\u200d👩\u200d👧 🏴\U000E0067\U000E0062\U000E007F \u200fא", "👨\u200d👩\u200d👧 🏴\U000E0067\U000E0062\U000E007F \u200fא"},
		{" \u0301a", "\u00A0\u0301a", "\u00A0\u0301a"},
		{" \u0301a\nb", "\u00A0\u0301a\nb", "\u00A0\u0301a b"},
	} {
		if got := Clean(c.in); got != c.clean {
			t.Errorf("Clean(%q) = %q, want %q", c.in, got, c.clean)
		}
		if got := Line(c.in); got != c.line {
			t.Errorf("Line(%q) = %q, want %q", c.in, got, c.line)
		}
	}
}

func TestShorten(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"abcd", 4, "abcd"},
		{"abcde", 4, "abc…"},
		{"ab cde", 4, "ab…"},
		{"ab🇩🇰cd", 4, "ab…"},
	} {
		if got := Shorten(c.in, c.n); got != c.want {
			t.Errorf("Shorten(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestSame(t *testing.T) {
	if !Same("Ålborg", "A\u030Alborg") || Same("Ålborg", "Alborg") {
		t.Error("accents")
	}
}

func TestIsolate(t *testing.T) {
	for in, want := range map[string]string{
		"a":                   "\u2068a\u2069",
		"\u202Ea":             "\u2068\u202Ea\u2069",
		"a\u2069b":            "\u2068ab\u2069",
		"\u2067a":             "\u2068\u2067a\u2069\u2069",
		"\u2066a\u2069b":      "\u2068\u2066a\u2069b\u2069",
		"\u2068a\u2069\u2069": "\u2068\u2068a\u2069\u2069",
	} {
		if got := Isolate(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func FuzzClean(f *testing.F) {
	f.Add(" a\r\n\u0301b\uFEFF")
	f.Fuzz(func(t *testing.T, s string) {
		c, l := Clean(s), Line(s)
		if Clean(c) != c || Line(l) != l {
			t.Errorf("%q: not the same cleaned again: %q, %q", s, c, l)
		}
		if !utf8.ValidString(c) || strings.ContainsAny(c, "\r\x00\v") || strings.ContainsAny(l, "\n\t") {
			t.Errorf("%q: %q, %q", s, c, l)
		}
	})
}
