// Package text makes text that came with a photo, or was typed, fit to be
// shown (docs/plan.md, "metadata text as read"). It is text still, not
// markup: whatever shows it escapes it as its place asks.
package text

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Blank reports whether r draws nothing: a space; a character of format
// (Cf: U+200B and the like); one Unicode says to show as nothing where it
// is not understood (Other_Default_Ignorable_Code_Point: the Hangul
// fillers, U+034F, U+180B-180F...) or a variation selector; or U+2800, the
// braille pattern of no dots.
func Blank(r rune) bool {
	return unicode.IsSpace(r) || unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) || r == '\u2800'
}

// Clean is s as it is to be shown, of as many lines as it has: "" if there
// is nothing in it to see. Each way of ending a line is a line feed (Word's
// soft line break is a VT); a control character but a tab, and what is no
// character (U+FFFE, U+FFFF), is dropped, as it shows nothing or cannot be
// written in XML; and so are a byte-order mark it begins with and
// White_Space at either end. What shapes the text is kept: joiners,
// direction marks, a flag's tags. A combining mark left first is given a
// space to stand on, as the one it had was trimmed.
func Clean(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n':
			return r
		case r == '\v' || r == '\f' || r == '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029':
			return '\n'
		case unicode.IsControl(r) || r == '\uFFFE' || r == '\uFFFF':
			return -1
		}
		return r
	}, s)
	s = strings.TrimLeftFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	if strings.IndexFunc(s, func(r rune) bool { return !Blank(r) }) < 0 {
		return ""
	}
	return based(s)
}

// based is s with a space for the combining mark it begins with, if it
// begins with one, to stand on: a no-break space, as Unicode has it.
func based(s string) string {
	if r, _ := utf8.DecodeRuneInString(s); unicode.Is(unicode.M, r) {
		return "\u00A0" + s
	}
	return s
}

// Line is s cleaned (Clean), on one line: each run of line feeds, tabs and
// spaces beside them one space.
func Line(s string) string {
	s = Clean(s)
	if !strings.ContainsAny(s, "\t\n") {
		return s
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '\t' || r == '\n' })
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return based(strings.Join(out, " "))
}

// Shorten is s of at most n characters: if it has more, cut where one ends
// (Cut), and ended with an ellipsis.
func Shorten(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return strings.TrimRightFunc(string(Cut(rs, n-1)), unicode.IsSpace) + "…"
}

// Same reports whether two texts are one, however their accents are
// written: a Mac's tools write a letter and its accent apart.
func Same(a, b string) bool { return norm.NFC.String(a) == norm.NFC.String(b) }

// The isolates: the text between one of the first three and U+2069 has its
// own direction, and none on what is around it.
const (
	lri = '\u2066'
	rli = '\u2067'
	fsi = '\u2068'
	pdi = '\u2069'
)

// Isolate is the line s with its direction kept from what it is put
// beside, where there is no markup to do it: a page's title, an alt. One it
// ends without having begun is dropped, as it would end this one, and one it
// begins and does not end is ended.
func Isolate(s string) string {
	var b strings.Builder
	b.WriteRune(fsi)
	depth := 1
	for _, r := range s {
		switch r {
		case lri, rli, fsi:
			depth++
		case pdi:
			if depth == 1 {
				continue
			}
			depth--
		}
		b.WriteRune(r)
	}
	for range depth {
		b.WriteRune(pdi)
	}
	return b.String()
}

// zwj is the zero-width joiner, which joins emoji into one.
const zwj = '\u200d'

// Cut is rs cut to at most n runes, and short of that where a cut would
// split what is seen as one character: never before a combining mark, a
// joiner, a variation selector, an emoji's skin tone or tag, or a Hangul
// syllable's vowel or final (as a Mac's file names hold them, decomposed);
// never after a joiner; never between the two halves of a flag. Not the
// whole of Unicode's rules for where characters end (UAX #29), which the
// standard library has not, but each way a folder's name is likely to be
// cut badly.
func Cut(rs []rune, n int) []rune {
	if len(rs) <= n {
		return rs
	}
	i := n
	for i > 0 && !boundary(rs[:i], rs[i]) {
		i--
	}
	return rs[:i]
}

// boundary reports whether a character ends between before and next.
func boundary(before []rune, next rune) bool {
	last := before[len(before)-1]
	switch {
	case unicode.In(next, unicode.Mn, unicode.Me, unicode.Mc), next == zwj, last == zwj,
		'\U0001F3FB' <= next && next <= '\U0001F3FF', // skin tones
		'\U000E0020' <= next && next <= '\U000E007F', // tags
		'\u1160' <= next && next <= '\u11FF',         // Hangul vowels and finals
		'\uD7B0' <= next && next <= '\uD7FF':
		return false
	case regional(last) && regional(next):
		// Flags are pairs: next is the second half of one if an odd number
		// of halves run up to it.
		k := 0
		for j := len(before) - 1; j >= 0 && regional(before[j]); j-- {
			k++
		}
		return k%2 == 0
	}
	return true
}

// regional reports whether r is a regional indicator, half of a flag.
func regional(r rune) bool { return '\U0001F1E6' <= r && r <= '\U0001F1FF' }
