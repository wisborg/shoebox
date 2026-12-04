package emoji

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// The embedded data is the file of Unicode 17.0, as published: a changed
// copy fails here until this sum and DEPENDENCIES.md, which must name the
// same, are changed with it.
func TestData(t *testing.T) {
	sum := sha256.Sum256([]byte(data))
	const want = "2cb2bb9455cda83e8481541ecf5b6dfda66a3bb89efa3fa7c5297eccf607b72b"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Errorf("emoji-data.txt: SHA-256 %s, want %s", got, want)
	}
	deps, err := os.ReadFile("../../DEPENDENCIES.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(deps), "`"+want+"`") {
		t.Errorf("DEPENDENCIES.md does not name the SHA-256 %s", want)
	}
	if !strings.Contains(data, "\n# Version: 17.0\n") {
		t.Error("emoji-data.txt: not of version 17.0")
	}
	spans := pictographic()
	for i, s := range spans {
		if s.lo > s.hi || i > 0 && s.lo <= spans[i-1].hi+1 {
			t.Errorf("span %d: U+%04X-%04X", i, s.lo, s.hi)
		}
	}
}

// What Unicode counts as Extended_Pictographic, and what it does not.
func TestPictographic(t *testing.T) {
	for _, c := range []struct {
		r    rune
		want bool
	}{
		{'\u00a9', true},      // the first: copyright
		{'\u00a8', false},     // before it
		{'\u00aa', false},     // after it
		{'\U0001FFFD', true},  // the last, set aside for emoji to come
		{'\U0001FFFE', false}, // after it
		{'\u2122', true},      // trade mark
		{'\u231a', true},      // watch
		{'\u23f8', true},      // pause
		{'\u25b6', true},      // play
		{'\u2b50', true},      // star
		{'\u2764', true},      // heart
		{'\U0001F004', true},  // mahjong tile
		{'\U0001F384', true},  // Christmas tree
		{'\U0001FA90', true},  // ringed planet
		{'\u2605', false},     // black star, text
		{'\u2460', false},     // circled digit one
		{'\u24b6', false},     // circled A
		{'\u2776', false},     // dingbat negative circled digit one
		{'\U0001F130', false}, // squared A
		{'\U0001F1E9', false}, // regional indicator D
		{'\U0001F3FB', false}, // skin tone
		{'\u20bf', false},     // bitcoin sign
		{'A', false},
		{'1', false},
		{'\ufffd', false}, // replacement character
	} {
		if got := Pictographic(c.r); got != c.want {
			t.Errorf("Pictographic(U+%04X) = %v, want %v", c.r, got, c.want)
		}
	}
}

// Each emoji, a sequence as one, is replaced by one rune; all else is kept,
// bytes not of UTF-8 too.
func TestReplace(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"Adam", "Adam"},
		{"\U0001F384 Zoo", "* Zoo"},
		{"Christmas \U0001F384", "Christmas *"},
		{"\U0001F384\U0001F385", "**"},                            // two, side by side
		{"\u2764\ufe0f", "*"},                                     // with emoji presentation
		{"\u00a9\ufe0e 2019", "* 2019"},                           // with text presentation
		{"\U0001F44D\U0001F3FD Yes", "* Yes"},                     // a skin tone
		{"\U0001F468\u200d\U0001F469\u200d\U0001F467 Us", "* Us"}, // a family
		{"\U0001F3C3\u200d\u2640\ufe0f Run", "* Run"},             // a person at a task
		{"\U0001F3F3\ufe0f\u200d\U0001F308", "*"},                 // a rainbow flag
		{"\U0001F1E9\U0001F1F0 Denmark", "* Denmark"},             // a country's flag
		{"\U0001F1E9\U0001F1F0\U0001F1E9", "**"},                  // a flag, and a letter alone
		{"\U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F", "*"}, // a region's flag
		{"1\ufe0f\u20e3 One", "* One"}, // a keycap
		{"#\u20e3", "*"},               // one not fully qualified
		{"1\ufe0f", "1\ufe0f"},         // a digit, not a keycap
		{"2019", "2019"},
		{"\U0001F384\u200d", "*\u200d"},              // a joiner joining nothing
		{"\U0001F384\u200dA", "*\u200dA"},            // nor a letter
		{"\ufe0f\u200d\ufe0e", "\ufe0f\u200d\ufe0e"}, // each alone, kept
		{"\U0001F3FD Brown", "* Brown"},              // a skin tone alone, a swatch
		{"\U0001F3FB\ufe0f\u200d", "*\u200d"},        // with its selector, joined to nothing
		{"\U0001F3FD\u200d\U0001F525", "*"},          // joined to an emoji
		{"\u24b6 \u2776 \u2460 \U0001F130 \u20bf", "\u24b6 \u2776 \u2460 \U0001F130 \u20bf"},
		{"\u23f8 \u231a \u25b6 \u2b50 \u2122", "* * * * *"},
		{"\xff\U0001F384\xfe", "\xff*\xfe"},
		{"\xf0\x9f\x8e", "\xf0\x9f\x8e"}, // an emoji cut short
	} {
		if got := Replace(c.in, '*', nil); got != c.want {
			t.Errorf("Replace(%+q) = %+q, want %+q", c.in, got, c.want)
		}
	}
}

// parse reads the format, joins spans that touch, and refuses what it
// cannot read.
func TestParse(t *testing.T) {
	spans, err := parse("# a comment\n\n0023 ; Emoji # hash\n00A9 ; Extended_Pictographic # c\n00AA..00AB;Extended_Pictographic\n203C ; Extended_Pictographic\n1F000..1F0FF ; Extended_Pictographic\r\n", "Extended_Pictographic")
	if err != nil {
		t.Fatal(err)
	}
	if want := []span{{0xa9, 0xab}, {0x203c, 0x203c}, {0x1f000, 0x1f0ff}}; len(spans) != len(want) || spans[0] != want[0] || spans[1] != want[1] || spans[2] != want[2] {
		t.Errorf("%x, want %x", spans, want)
	}
	for _, bad := range []string{
		"",
		"0023 ; Emoji\n",
		"00A9 ; Extended_Pictographic_Not\n", // another property, not this one
		"00A9 Extended_Pictographic\n",
		"00A9 ; Extended_Pictographic ; more\n",
		"A9 ; Extended_Pictographic\n",
		"0000A9 ; Extended_Pictographic\n00AA0000 ; Extended_Pictographic\n",
		"110000 ; Extended_Pictographic\n",
		"00G9 ; Extended_Pictographic\n",
		"-0A9 ; Extended_Pictographic\n",
		"00AB..00A9 ; Extended_Pictographic\n",
		"00A9.. ; Extended_Pictographic\n",
		"00B0 ; Extended_Pictographic\n00A9 ; Extended_Pictographic\n",
		"00A9..00B0 ; Extended_Pictographic\n00B0 ; Extended_Pictographic\n",
	} {
		if _, err := parse(bad, "Extended_Pictographic"); err == nil {
			t.Errorf("parse(%q): no error", bad)
		}
	}
}

// A pictograph text says is text is left, with the selectors after it and
// the pictographs of text joined to it; one asked for as an emoji -- by
// U+FE0F directly after it, or by an emoji (not text, or text asked for in
// turn) joined to it -- is an emoji as any other, as are others joined to
// one.
func TestReplaceText(t *testing.T) {
	m := func(r rune) bool { return r == '\u24c2' }
	for _, c := range []struct{ in, want string }{
		{"\u24c2 Metro", "\u24c2 Metro"},
		{"\u24c2\ufe0e Metro", "\u24c2\ufe0e Metro"},
		{"\u24c2\ufe0f Metro", "* Metro"},
		{"\u24c2\u200d\U0001F525 Metro", "* Metro"},
		{"\U0001F525\u200d\u24c2 Metro", "* Metro"},
		{"\u24c2\u200dA", "\u24c2\u200dA"},
		{"\u24c2\u200d", "\u24c2\u200d"},
		{"\u24c2\U0001F525", "\u24c2*"},                                                       // side by side, not joined
		{"\u24c2\ufe0e\u200d\U0001F525 Metro", "* Metro"},                                     // a selector before the joiner
		{"\U0001F525\u200d\u24c2\ufe0e Metro", "* Metro"},                                     // and the other way about
		{"\u24c2\U0001F3FD\ufe0f Metro", "\u24c2\U0001F3FD\ufe0f Metro"},                      // U+FE0F not directly after it
		{"\u24c2\ufe0e\ufe0f Metro", "\u24c2\ufe0e\ufe0f Metro"},                              // nor here
		{"\u24c2\U000E0041\ufe0f", "\u24c2\U000E0041\ufe0f"},                                  // nor here
		{"\u24c2\u200d\u00a9 Metro", "* Metro"},                                               // \u00a9 is no text to this caller
		{"\u24c2\u200d\u24c2 Metro", "\u24c2\u200d\u24c2 Metro"},                              // two of text joined
		{"\u24c2\u200d\u24c2\ufe0f Metro", "* Metro"},                                         // the second asked for
		{"\u24c2\u200d\u24c2\u200d\U0001F525", "*"},                                           // a third an emoji
		{"\u24c2\u200d\u24c2\u200d\u24c2 x \U0001F525", "\u24c2\u200d\u24c2\u200d\u24c2 x *"}, // a chain of text, kept
		{"\u24c2\u200d\U0001F1E9\U0001F1F0", "\u24c2\u200d*"},                                 // a flag joined asks nothing
		{"\u24c2\U0001F3FD", "\u24c2\U0001F3FD"},                                              // after a pictograph of text, its own
		{"\U0001F384 \u24c2", "* \u24c2"},
	} {
		if got := Replace(c.in, '*', m); got != c.want {
			t.Errorf("Replace(%+q) = %+q, want %+q", c.in, got, c.want)
		}
	}
}

// Pictographs is each pictograph, in order, and can stop: 2,848 of them,
// as the file is counted apart from this package.
func TestPictographs(t *testing.T) {
	var n int
	last := rune(-1)
	for r := range Pictographs() {
		if !Pictographic(r) || r <= last {
			t.Fatalf("U+%04X after U+%04X", r, last)
		}
		last, n = r, n+1
	}
	if n != 2848 || last != '\U0001FFFD' {
		t.Errorf("%d pictographs, the last U+%04X", n, last)
	}
	for range Pictographs() {
		break
	}
}

// What Unicode shows as an emoji by default, and what as text.
func TestPresentation(t *testing.T) {
	for _, c := range []struct {
		r    rune
		want bool
	}{
		{'\u231a', true},      // the first: watch
		{'\u2319', false},     // before it
		{'\U0001F18E', true},  // AB
		{'\U0001F195', true},  // NEW
		{'\U0001F22F', true},  // squared finger
		{'\U0001F525', true},  // fire
		{'\U0001FAF8', true},  // the last: rightwards pushing hand
		{'\U0001FAF9', false}, // after it
		{'\u2139', false},     // information
		{'\u24c2', false},     // circled M
		{'\u2122', false},     // trade mark
		{'\U0001F170', false}, // squared A
		{'\u3297', false},     // circled ideograph congratulation
		{'\u00a9', false},     // copyright
		{'A', false},
	} {
		if got := Presentation(c.r); got != c.want {
			t.Errorf("Presentation(U+%04X) = %v, want %v", c.r, got, c.want)
		}
	}
	if _, err := parse("00A9 ; Extended_Pictographic\n", "Emoji_Presentation"); err == nil {
		t.Error("a file with no Emoji_Presentation: no error")
	}
}

// A long chain of pictographs of text joined is looked along once: text is
// asked of each link a bounded number of times, not once for each link
// before it.
func TestReplaceTextChain(t *testing.T) {
	var calls int
	m := func(r rune) bool { calls++; return r == '\u24c2' }
	const links = 2000
	chain := strings.Repeat("\u24c2\u200d", links)
	if got := Replace(chain, '*', m); got != chain {
		t.Error("the chain was not kept")
	}
	if calls > 2*links {
		t.Errorf("text asked %d times of %d links", calls, links)
	}
}
