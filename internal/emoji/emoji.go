// Package emoji tells emoji from other text by Unicode's own data, and
// replaces each emoji in a text with one rune: a whole sequence of code
// points that is drawn as one emoji -- a flag, a keycap, a person of a skin
// tone, a family joined by zero-width joiners -- as one.
//
// The data is Unicode's emoji-data.txt, of Unicode 17.0 (Unicode, Inc.;
// Unicode License V3, in NOTICE), embedded as it was published, and read
// the first time it is asked of. Its Extended_Pictographic property is
// what an emoji is here: the emoji Unicode has, and the code points it has
// set aside for emoji to come, so that an emoji added after 17.0 is known
// already; and not most enclosed letters and digits (Ⓐ, ❶), which are
// text. A few it has are drawn as letters (ℹ, Ⓜ, ™): which of those to
// read as text, unless an emoji is asked for, Replace leaves to its caller,
// who may judge by its Emoji_Presentation property (Presentation), also
// read from the file: whether it is shown as an emoji or as text by default.
//
// The test pins the file's SHA-256, and holds DEPENDENCIES.md to naming
// the same, so a changed copy fails until both are changed with it.
package emoji

import (
	_ "embed"
	"fmt"
	"iter"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed emoji-data.txt
var data string

// span is code points lo to hi, both included.
type span struct{ lo, hi rune }

// pictographic and presentation are data's Extended_Pictographic and
// Emoji_Presentation, in order, spans that touch joined. The data is fixed
// and tested, so a fault in reading it is a fault in the build: it panics.
var (
	pictographic = sync.OnceValue(func() []span { return mustParse("Extended_Pictographic") })
	presentation = sync.OnceValue(func() []span { return mustParse("Emoji_Presentation") })
)

func mustParse(property string) []span {
	spans, err := parse(data, property)
	if err != nil {
		panic("emoji: " + err.Error())
	}
	return spans
}

// parse reads the spans of property in a file of emoji-data.txt's format:
// lines of "<code point>[..<code point>] ; <property>", each code point in
// hex, comments from "#". It refuses a line it cannot read, a span of the
// property out of order or overlapping the one before, and a file with
// none.
func parse(text, property string) ([]span, error) {
	var spans []span
	for i, line := range strings.Split(text, "\n") {
		if c := strings.IndexByte(line, '#'); c >= 0 {
			line = line[:c]
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, ";")
		if len(fields) != 2 {
			return nil, fmt.Errorf("line %d: not <code points> ; <property>", i+1)
		}
		if strings.TrimSpace(fields[1]) != property {
			continue
		}
		lo, hi, ok := strings.Cut(strings.TrimSpace(fields[0]), "..")
		if !ok {
			hi = lo
		}
		a, errA := codePoint(lo)
		b, errB := codePoint(hi)
		if errA != nil || errB != nil || a > b {
			return nil, fmt.Errorf("line %d: not a span of code points: %q", i+1, strings.TrimSpace(fields[0]))
		}
		switch n := len(spans); {
		case n > 0 && a <= spans[n-1].hi:
			return nil, fmt.Errorf("line %d: U+%04X out of order", i+1, a)
		case n > 0 && a == spans[n-1].hi+1:
			spans[n-1].hi = b
		default:
			spans = append(spans, span{a, b})
		}
	}
	if len(spans) == 0 {
		return nil, fmt.Errorf("no %s", property)
	}
	return spans, nil
}

// codePoint reads a code point written in hex, four to six digits.
func codePoint(s string) (rune, error) {
	if len(s) < 4 || len(s) > 6 {
		return 0, fmt.Errorf("%q: not four to six hex digits", s)
	}
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil || n > utf8.MaxRune {
		return 0, fmt.Errorf("%q: not a code point", s)
	}
	return rune(n), nil
}

// Pictographs is each Extended_Pictographic code point, in order.
func Pictographs() iter.Seq[rune] {
	return func(yield func(rune) bool) {
		for _, s := range pictographic() {
			for r := s.lo; r <= s.hi; r++ {
				if !yield(r) {
					return
				}
			}
		}
	}
}

// Pictographic reports whether r is Extended_Pictographic.
func Pictographic(r rune) bool { return in(pictographic(), r) }

// Presentation reports whether r is Emoji_Presentation: shown as an emoji,
// in colour, unless a selector (U+FE0E) asks for text, where the others are
// shown as text unless one (U+FE0F) asks for an emoji.
func Presentation(r rune) bool { return in(presentation(), r) }

// in reports whether r is in spans.
func in(spans []span, r rune) bool {
	_, found := slices.BinarySearchFunc(spans, r, func(s span, r rune) int {
		switch {
		case s.hi < r:
			return -1
		case s.lo > r:
			return 1
		}
		return 0
	})
	return found
}

// Replace returns s with each emoji in it replaced by with, and all else as
// it was, bytes not of UTF-8 too. A pictograph for which text reports true
// is not an emoji here, and is left as it is with the selectors that follow
// it and the pictographs of text joined to it -- unless an emoji is asked
// for: U+FE0F directly after it, or a pictograph that is an emoji (not
// text, or text asked for in turn) joined to it -- not a flag or a keycap,
// which a joined sequence does not hold -- and it begins an emoji as any
// other. text is the
// caller's say of which pictographs it would rather read as the letters
// they are drawn as (ℹ, Ⓜ), and may be nil. An emoji is one of:
//
//   - a pictographic code point (Pictographic) that is not text, or is
//     text but asked for as an emoji, or a skin tone on its own, which is
//     drawn as a swatch of its colour, with the presentation
//     selectors (U+FE0E, U+FE0F), skin tones (U+1F3FB-1F3FF) and tags
//     (U+E0020-E007F, as of a region's flag) that follow it, and each
//     further one joined to it by a zero-width joiner (U+200D), with its
//     own: a family, a person at a task;
//   - two regional indicators (U+1F1E6-1F1FF), a country's flag, or one
//     alone;
//   - a keycap: a digit, "#" or "*", then perhaps U+FE0F, then U+20E3.
//
// A selector or joiner on its own is left as it is.
func Replace(s string, with rune, text func(rune) bool) string {
	var b strings.Builder
	for len(s) > 0 {
		n, isEmoji := length(s, text)
		if isEmoji {
			b.WriteRune(with)
			s = s[n:]
			continue
		}
		if n == 0 {
			_, n = utf8.DecodeRuneInString(s)
		}
		b.WriteString(s[:n])
		s = s[n:]
	}
	return b.String()
}

const joiner = "\u200d"

// length is the length in bytes of the emoji s begins with, with isEmoji
// true; or, if s begins with a pictograph of text no emoji is asked for of,
// the length of it and what goes with it as text (textRun), with isEmoji
// false; or 0 (Replace).
func length(s string, text func(rune) bool) (n int, isEmoji bool) {
	r, n := utf8.DecodeRuneInString(s)
	switch {
	case regional(r):
		if r, m := utf8.DecodeRuneInString(s[n:]); regional(r) {
			n += m
		}
		return n, true
	case '0' <= r && r <= '9' || r == '#' || r == '*':
		rest := strings.TrimPrefix(s[n:], "\ufe0f")
		if strings.HasPrefix(rest, "\u20e3") {
			return len(s) - len(rest) + len("\u20e3"), true
		}
		return 0, false
	case !Pictographic(r) && !skinTone(r):
		return 0, false
	case text != nil && text(r):
		if asked, k := textRun(s[n:], text); !asked {
			return n + k, false
		}
	}
	n += modifiers(s[n:])
	for strings.HasPrefix(s[n:], joiner) {
		r, m := utf8.DecodeRuneInString(s[n+len(joiner):])
		if !Pictographic(r) {
			break
		}
		n += len(joiner) + m
		n += modifiers(s[n:])
	}
	return n, true
}

// textRun reports, of s, what follows a pictograph text calls text,
// whether it asks for the pictograph to be an emoji: U+FE0F directly after
// it, as a selector works only on the code point before it; or, after the
// selectors, skin tones and tags it begins with, a joiner and a pictograph
// that is an emoji itself -- not text, or text asked for in turn. If it
// does not, n is the length in bytes of what of s goes with the pictograph
// as text: its selectors and the rest, and the pictographs of text joined
// to it, with theirs, none of which asks either (Replace keeps them whole,
// so that a chain of them is looked along once, not once from each).
func textRun(s string, text func(rune) bool) (asked bool, n int) {
	for {
		if strings.HasPrefix(s[n:], "\ufe0f") {
			return true, 0
		}
		m := n + modifiers(s[n:])
		rest, ok := strings.CutPrefix(s[m:], joiner)
		if !ok {
			return false, m
		}
		r, k := utf8.DecodeRuneInString(rest)
		switch {
		case !Pictographic(r):
			return false, m
		case !text(r):
			return true, 0
		}
		n = m + len(joiner) + k
	}
}

// skinTone reports whether r is one of the five skin tones (Emoji_Modifier).
func skinTone(r rune) bool { return '\U0001F3FB' <= r && r <= '\U0001F3FF' }

// regional reports whether r is a regional indicator, a letter of a flag.
func regional(r rune) bool { return '\U0001F1E6' <= r && r <= '\U0001F1FF' }

// modifiers is the length in bytes of the presentation selectors, skin
// tones and tags s begins with.
func modifiers(s string) int {
	n := 0
	for {
		r, m := utf8.DecodeRuneInString(s[n:])
		if r != '\ufe0e' && r != '\ufe0f' && !skinTone(r) && !('\U000E0020' <= r && r <= '\U000E007F') {
			return n
		}
		n += m
	}
}
