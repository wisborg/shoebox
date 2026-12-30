package caption

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/exif"
	"github.com/wisborg/shoebox/internal/iptc"
	"github.com/wisborg/shoebox/internal/metadata"
	"github.com/wisborg/shoebox/internal/store"
	"github.com/wisborg/shoebox/internal/xmp"
)

func alt(texts ...string) []xmp.LangText {
	var out []xmp.LangText
	for i := 0; i < len(texts); i += 2 {
		out = append(out, xmp.LangText{Lang: texts[i], Text: texts[i+1]})
	}
	return out
}

func TestChooseOfOne(t *testing.T) {
	camera := &exif.Metadata{Make: "NIKON", Model: "COOLPIX  P1"}
	long := strings.Repeat("a", 300)
	for name, c := range map[string]struct {
		m              metadata.Parsed
		title, caption string
	}{
		"nothing": {},
		"XMP first": {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "xt"), Description: alt("", "xc"), Headline: "xh"},
			IPTC: &iptc.Metadata{ObjectName: "it", Caption: "ic"}, Exif: &exif.Metadata{XPTitle: "et", ImageDescription: "ec"}}, "xt", "xc"},
		"each from where it is": {metadata.Parsed{XMP: &xmp.Metadata{Headline: "xh"}, IPTC: &iptc.Metadata{ObjectName: "it", Headline: "ih"},
			Exif: &exif.Metadata{XPTitle: "et", ImageDescription: "ec", XPComment: "ex"}}, "it", "ec"},
		"EXIF's":                      {metadata.Parsed{Exif: &exif.Metadata{XPTitle: "et", XPComment: "ex", UserComment: "settings"}}, "et", "ex"},
		"a headline, before IPTC's":   {metadata.Parsed{XMP: &xmp.Metadata{Headline: "xh"}, IPTC: &iptc.Metadata{Headline: "ih"}}, "xh", ""},
		"IPTC's headline":             {metadata.Parsed{IPTC: &iptc.Metadata{Headline: "ih"}}, "ih", ""},
		"not a comment":               {metadata.Parsed{Exif: &exif.Metadata{UserComment: "settings"}}, "", ""},
		"one that is blank":           {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "\u200b")}, IPTC: &iptc.Metadata{ObjectName: "it"}}, "it", ""},
		"the default language":        {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("da", "d", "X-Default", "x"), Description: alt("da", "d", "", "none")}}, "x", "none"},
		"the first language":          {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("da", "d", "de", "x")}}, "d", ""},
		"a title of lines":            {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "a\nb"), Description: alt("", "c\nd")}}, "a b", "c\nd"},
		"the same twice":              {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "Å b"), Description: alt("", "A\u030a\nb")}, IPTC: &iptc.Metadata{Caption: "ic"}}, "Å b", ""},
		"Windows' title everywhere":   {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "t"), Description: alt("", "t")}, IPTC: &iptc.Metadata{Caption: "old"}, Exif: &exif.Metadata{ImageDescription: "older", XPComment: "wc"}}, "t", "wc"},
		"and its comment":             {metadata.Parsed{Exif: &exif.Metadata{XPTitle: "t", ImageDescription: "t", XPComment: "t"}}, "t", ""},
		"a comment by a camera":       {metadata.Parsed{Exif: &exif.Metadata{XPTitle: "t", ImageDescription: "t", XPComment: "SONY DSC"}}, "t", ""},
		"the same everywhere":         {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "t"), Description: alt("", "t")}, Exif: &exif.Metadata{ImageDescription: "t"}}, "t", ""},
		"a camera's path":             {metadata.Parsed{Exif: &exif.Metadata{ImageDescription: `DCIM\100GOPRO\GOPR0001.JPG`, XPComment: "dcim/100MEDIA/DJI_0001.JPG"}}, "", ""},
		"a word like it":              {metadata.Parsed{Exif: &exif.Metadata{ImageDescription: "DCIM folders"}}, "", "DCIM folders"},
		"the same, too long":          {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", long), Description: alt("", long)}}, long[:199] + "…", long},
		"a camera's":                  {metadata.Parsed{Exif: &exif.Metadata{ImageDescription: "OLYMPUS DIGITAL CAMERA         "}}, "", ""},
		"a camera's, then a person's": {metadata.Parsed{XMP: &xmp.Metadata{Description: alt("", "SONY DSC")}, IPTC: &iptc.Metadata{Caption: "ic"}}, "", "ic"},
		"a title a program copied":    {metadata.Parsed{Exif: &exif.Metadata{XPTitle: "SONY DSC", ImageDescription: "SONY DSC"}}, "", ""},
		"a title that is its name":    {metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "Coolpix P1"), Description: alt("", "HDR")}}, "Coolpix P1", "HDR"},
	} {
		if got := choose(c.m, camera); got != (store.Texts{Title: c.title, Caption: c.caption}) {
			t.Errorf("%s: %+v, want %q, %q", name, got, c.title, c.caption)
		}
	}
	if got := choose(metadata.Parsed{XMP: &xmp.Metadata{Description: alt("", strings.Repeat("b", MaxCaption+1))}}, nil); len([]rune(got.Caption)) != MaxCaption {
		t.Errorf("a caption of %d", len([]rune(got.Caption)))
	}
}

// A title that is a copy of what a camera wrote is no title.
func TestCopiedTitle(t *testing.T) {
	e := &exif.Metadata{ImageDescription: "hdr"}
	if got := choose(metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", "hdr")}}, e); got != (store.Texts{}) {
		t.Errorf("%+v", got)
	}
}

func packet(title string) []byte {
	return []byte(`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" photoshop:Headline="` + title + `"/></rdf:RDF>`)
}

func meta(file, title string, sidecars ...store.Sidecar) store.Metadata {
	return store.Metadata{File: file, Sidecars: sidecars, Blocks: []store.Block{{Kind: "heif:xmp", N: 1, Data: packet(title)}}}
}

// Of the files and sidecars of a photo in one folder, which speaks.
func TestOf(t *testing.T) {
	at := func(n int) time.Time { return time.Unix(int64(n), 0) }
	side := func(n int, title string) Sidecar { return Sidecar{title, packet(title), at(n)} }
	for name, c := range map[string]struct {
		found       Found
		kind, title string
	}{
		"the file's":                   {Of(meta("f", "a"), "x", at(1), nil, nil, ""), store.FromFile, "a"},
		"the sidecar's":                {Of(meta("f", "a"), "x", at(9), []Sidecar{side(1, "s")}, nil, ""), store.FromSidecar, "s"},
		"one that says nothing":        {Of(meta("f", "a"), "x", at(9), []Sidecar{side(1, "")}, nil, ""), store.FromSidecar, ""},
		"one not read":                 {Of(meta("f", "a"), "x", at(9), nil, nil, "u"), store.Unread, ""},
		"one read of two":              {Of(meta("f", "a"), "x", at(9), []Sidecar{side(1, "")}, nil, "u"), store.FromSidecar, ""},
		"one no longer to be read":     {Of(meta("f", "a"), "x", at(9), []Sidecar{{"p", []byte("x"), at(1)}}, nil, "u"), store.Unread, ""},
		"the later of two":             {Of(meta("f", ""), "x", at(9), []Sidecar{side(2, "s"), side(1, "t")}, nil, ""), store.FromSidecar, "s"},
		"the last of two as late":      {Of(meta("f", ""), "x", at(9), []Sidecar{side(1, "s"), side(1, "t")}, nil, ""), store.FromSidecar, "t"},
		"the one of two that says any": {Of(meta("f", ""), "x", at(9), []Sidecar{side(1, "s"), side(2, "")}, nil, ""), store.FromSidecar, "s"},
		"the later file":               {Later(Of(meta("f", "a"), "x", at(2), nil, nil, ""), Of(meta("g", "b"), "x", at(1), nil, nil, "")), store.FromFile, "a"},
		"a file with a sidecar that says nothing, not its copy": {
			Later(Of(meta("f", "a"), "x", at(1), []Sidecar{side(1, "")}, nil, ""), Of(meta("g", "a"), "x", at(2), nil, nil, "")), store.FromSidecar, ""},
		"a file whose sidecar was not read, not its copy": {
			Later(Of(meta("f", "a"), "x", at(1), nil, nil, "u"), Of(meta("g", "a"), "x", at(2), nil, nil, "")), store.Unread, ""},
	} {
		if f := c.found; f.Kind != c.kind || f.Title != c.title || f.Folder != "x" || f.Kind == store.FromFile && f.Place != "" || f.Kind == store.Unread && f.Place != "u" {
			t.Errorf("%s: %+v, want %s %q", name, f.Reading, c.kind, c.title)
		}
	}
	// The places of those there are not gone; nor does one stored speak.
	kept := meta("f", "a", store.Sidecar{Place: "p", Data: packet("kept")})
	if f := Of(kept, "x", at(1), []Sidecar{side(1, "s"), {"r", []byte("x"), at(1)}}, [][]string{{"p", "P"}, {"S", "s"}, {"r"}}, ""); f.Title != "s" || !slices.Equal(f.gone, []string{"p", "P", "r"}) {
		t.Errorf("%+v", f)
	}
	// A sidecar's copy of what the file's camera wrote is the camera's: an
	// ImageDescription of "CAM", which is its Model too.
	tiff := "II*\x00\x08\x00\x00\x00" + "\x02\x00" + "\x0e\x01\x02\x00\x04\x00\x00\x00CAM\x00" + "\x10\x01\x02\x00\x04\x00\x00\x00CAM\x00" + "\x00\x00\x00\x00"
	m := store.Metadata{Blocks: []store.Block{{Kind: "jpeg:app1", Data: []byte("Exif\x00\x00" + tiff)}}}
	if f := Of(m, "x", at(1), []Sidecar{side(1, "s"), {"c", described("cam"), at(2)}}, nil, ""); f.Title != "s" {
		t.Errorf("a camera's name: %+v", f.Reading)
	}
}

func described(caption string) []byte {
	return []byte(`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"><rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/" dc:description="` + caption + `"/></rdf:RDF>`)
}

func open(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func addPhoto(t *testing.T, st *store.Store, files ...string) {
	t.Helper()
	for _, f := range files {
		if _, _, err := st.AddPhoto(t.Context(), store.Photo{ID: "p", Width: 4, Height: 3, PixelHash: "x", ThumbHash: []byte{1}, Space: "sRGB", Renditions: []store.Size{{Width: 4, Height: 3}}}, f); err != nil {
			t.Fatal(err)
		}
	}
}

// What folders say, one import after another, and what is shown then.
func TestRecord(t *testing.T) {
	type step struct {
		folder, kind, title string
		want                string
	}
	const file, side, unread = store.FromFile, store.FromSidecar, store.Unread
	for name, steps := range map[string][]step{
		"text taken out where it was":            {{"x", file, "a", "a"}, {"x", file, "", ""}},
		"a copy without":                         {{"x", file, "a", "a"}, {"y", file, "", "a"}},
		"a sidecar without, elsewhere":           {{"x", side, "a", "a"}, {"y", side, "", ""}},
		"which an import of the first leaves":    {{"x", side, "a", "a"}, {"y", side, "", ""}, {"x", side, "a", ""}},
		"until it says something new":            {{"x", side, "a", "a"}, {"y", side, "", ""}, {"x", side, "b", "b"}},
		"the last to change":                     {{"x", file, "a", "a"}, {"y", file, "b", "b"}, {"x", file, "a", "b"}, {"x", file, "c", "c"}, {"y", file, "b", "c"}},
		"back to the other's":                    {{"x", file, "a", "a"}, {"y", file, "b", "b"}, {"y", file, "", "a"}},
		"a sidecar gone":                         {{"x", side, "a", "a"}, {"x", file, "old", "a"}},
		"a sidecar gone that said nothing":       {{"x", side, "", ""}, {"x", file, "old", ""}},
		"a sidecar no longer read":               {{"x", side, "a", "a"}, {"x", unread, "", "a"}},
		"one not read, then gone, then read":     {{"x", unread, "", ""}, {"x", file, "old", ""}, {"x", side, "a", "a"}},
		"one not read, elsewhere":                {{"x", file, "a", "a"}, {"y", unread, "", "a"}},
		"one not read, new":                      {{"x", file, "a", "a"}, {"x", unread, "", ""}},
		"a sidecar that says the file's nothing": {{"y", file, "", ""}, {"x", file, "a", "a"}, {"y", side, "", ""}},
		"a sidecar that says what the file did":  {{"x", file, "a", "a"}, {"y", side, "", ""}, {"x", side, "a", ""}},
	} {
		st := open(t)
		addPhoto(t, st, "f")
		for i, s := range steps {
			place := "p"
			if s.kind == file {
				place = ""
			}
			d, err := Record(t.Context(), st, "p", Found{Reading: store.Reading{Folder: s.folder, Kind: s.kind, File: "f", Place: place, Texts: store.Texts{Title: s.title}}, gone: []string{"p"}}, nil)
			if err != nil || d.Title != s.want {
				t.Errorf("%s, %d: %q, %v; want %q", name, i, d.Title, err, s.want)
			}
		}
	}
}

// A reading of a sidecar beside a file of another name does not stand; nor
// is a text new for its accents being written another way.
func TestRecordOver(t *testing.T) {
	for name, c := range map[string]struct {
		was, now store.Reading
		gone     []string
		want     string
		changed  int
	}{
		"a sidecar gone":         {store.Reading{Kind: store.FromSidecar, Place: "p", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromFile}, []string{"o", "p"}, "a", 1},
		"of another name":        {store.Reading{Kind: store.FromSidecar, Place: "p", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromFile}, []string{"o"}, "", 2},
		"gone, one of nothing":   {store.Reading{Kind: store.FromSidecar, Place: "p", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromSidecar, Place: "q", Texts: store.Texts{Title: ""}}, []string{"p"}, "a", 1},
		"there, one of nothing":  {store.Reading{Kind: store.FromSidecar, Place: "p", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromSidecar, Place: "q", Texts: store.Texts{Title: ""}}, []string{"o"}, "", 2},
		"gone, one of something": {store.Reading{Kind: store.FromSidecar, Place: "p", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromSidecar, Place: "q", Texts: store.Texts{Title: "b"}}, []string{"p"}, "b", 2},
		"unread, another's":      {store.Reading{Kind: store.Unread, Place: "p"}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "b"}}, []string{"o"}, "b", 2},
		"accents another way":    {store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "\u00c5"}}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "A\u030a"}}, nil, "A\u030a", 1},
	} {
		for _, first := range []bool{false, true} {
			st := open(t)
			addPhoto(t, st, "f")
			if _, err := Record(t.Context(), st, "p", Found{Reading: c.was}, nil); err != nil {
				t.Fatal(err)
			}
			// Whichever of two files of the photo is found first.
			one, other := Found{Reading: c.now, gone: c.gone}, Found{Reading: store.Reading{Kind: c.now.Kind}, gone: []string{"x"}}
			if first {
				one, other = other, one
			}
			d, err := Record(t.Context(), st, "p", Later(one, other), nil)
			said, serr := st.SaidOf(t.Context(), "p")
			if err != nil || serr != nil || d.Title != c.want || said.Readings[0].Changed != c.changed || d.Changed != (c.changed == 2) {
				t.Errorf("%s: %+v, %+v, %v, %v", name, d, said, err, serr)
			}
		}
	}
}

// Of a photo whose file p could not be read.
func TestRecordUnread(t *testing.T) {
	unread := map[string]bool{"p": true}
	for name, c := range map[string]struct {
		was, now store.Reading
		want     string
	}{
		"a copy":                  {store.Reading{Kind: store.FromSidecar, Path: "p", Place: "p.xmp", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "copy"}}, "a"},
		"a copy, of one of none":  {store.Reading{Kind: store.FromSidecar, Path: "p", Place: "p.xmp"}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "copy"}}, ""},
		"a copy, of one not read": {store.Reading{Kind: store.Unread, Path: "p", Place: "p.xmp"}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "copy"}}, ""},
		"with a sidecar":          {store.Reading{Kind: store.FromSidecar, Path: "p", Place: "p.xmp", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromSidecar, Place: "q"}, ""},
		"with one not read":       {store.Reading{Kind: store.FromSidecar, Path: "p", Place: "p.xmp", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.Unread, Place: "q"}, "a"},
		"another file":            {store.Reading{Kind: store.FromSidecar, Path: "o", Place: "p.xmp", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "copy"}}, "copy"},
		"of a file":               {store.Reading{Kind: store.FromFile, Path: "p", Texts: store.Texts{Title: "a"}}, store.Reading{Kind: store.FromFile, Texts: store.Texts{Title: "copy"}}, "copy"},
	} {
		st := open(t)
		addPhoto(t, st, "f")
		if _, err := Record(t.Context(), st, "p", Found{Reading: c.was}, nil); err != nil {
			t.Fatal(err)
		}
		for i := range 2 { // and again
			if d, err := Record(t.Context(), st, "p", Found{Reading: c.now}, unread); err != nil || d.Title != c.want {
				t.Errorf("%s, %d: %q, %v; want %q", name, i, d.Title, err, c.want)
			}
		}
	}
}

func TestSet(t *testing.T) {
	st := open(t)
	ctx := t.Context()
	addPhoto(t, st, "f")
	record := func(title, caption string) store.Texts {
		t.Helper()
		d, err := Record(ctx, st, "p", Found{Reading: store.Reading{Folder: "x", Kind: store.FromFile, File: "f", Texts: store.Texts{Title: title, Caption: caption}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d.Texts
	}
	is := func(got store.Texts, title, caption string) {
		t.Helper()
		if got != (store.Texts{Title: title, Caption: caption}) {
			t.Errorf("%+v, want %q, %q", got, title, caption)
		}
	}
	p := func(s string) *string { return &s }
	set := func(title, caption *string, reset bool) store.Texts {
		t.Helper()
		d, err := Set(ctx, st, "p", title, caption, reset)
		if err != nil {
			t.Fatal(err)
		}
		return d.Texts
	}
	is(record("t", "c"), "t", "c")
	is(set(p(" a\nb "), nil, false), "a b", "c")
	is(set(nil, p(""), false), "a b", "")
	is(record("t2", "c2"), "a b", "") // whatever is imported
	is(set(nil, p("d\r\ne"), false), "a b", "d\ne")
	is(set(nil, nil, true), "t2", "c2")
	is(set(p(strings.Repeat("a", MaxTitle)), p("x"), true), strings.Repeat("a", MaxTitle), "x")
	for _, c := range [][2]*string{{p(strings.Repeat("a", MaxTitle+1)), nil}, {nil, p(strings.Repeat("a", MaxCaption+1))}, {p("a\xff"), nil}} {
		if _, err := Set(ctx, st, "p", c[0], c[1], false); err == nil {
			t.Error("set what cannot be shown")
		}
	}
	if _, err := Set(ctx, st, "none", p("a"), nil, false); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("of no photo: %v", err)
	}
}

// Texts made another way are made again of what is stored, each reading's
// of what it was made of.
func TestRemake(t *testing.T) {
	st := open(t)
	ctx := t.Context()
	addPhoto(t, st, "f", "g")
	for _, f := range []string{"f", "g"} {
		m := meta(f, "of "+f)
		m.Version = 1
		if err := st.SetMetadata(ctx, f, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, place := range []string{"1", "2"} {
		if _, err := st.SetSidecar(ctx, "f", place, packet("side "+place)); err != nil {
			t.Fatal(err)
		}
	}
	old := store.Texts{Title: "old"}
	was := []store.Reading{
		{Folder: "a", Kind: store.FromFile, File: "f", Changed: 1, Texts: old},
		{Folder: "b", Kind: store.FromSidecar, File: "f", Place: "1", Changed: 2, Texts: old},
		{Folder: "c", Kind: store.FromSidecar, File: "f", Place: "gone", Changed: 3, Texts: old},
		{Folder: "d", Kind: store.Unread, File: "g", Changed: 4},
		{Folder: "e", Kind: store.FromFile, File: "gone", Changed: 5, Texts: old},
	}
	if _, err := st.Describe(ctx, "p", Version-1, func(s *store.Said, _ func() ([]store.Metadata, error)) (store.Texts, error) {
		s.Readings = was
		return old, nil
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := Remake(ctx, st, "p"); err != nil {
			t.Fatal(err)
		}
		said, err := st.SaidOf(ctx, "p")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for i, r := range said.Readings {
			got = append(got, r.Title)
			if r.Changed != i+1 {
				t.Errorf("%+v is new", r)
			}
		}
		if want := []string{"of f", "side 1", "old", "", "old"}; !slices.Equal(got, want) || said.Version != Version {
			t.Errorf("%q, %d; want %q", got, said.Version, want)
		}
	}
}

// Exactly what a camera writes, in the place it writes it, or a copy of it.
func TestCameras(t *testing.T) {
	is := func(description, brand, model string) *exif.Metadata {
		return &exif.Metadata{ImageDescription: description, Make: brand, Model: model}
	}
	for _, c := range []struct {
		caption string
		file    *exif.Metadata
		want    bool
	}{
		{"SONY DSC", nil, true},
		{"hdr", nil, false},
		{"hdr", is("hdr  ", "", ""), true},
		{"HDR", is("HDR", "", ""), false},
		{"HDR", is("hdr", "", ""), false},
		{"Apple", is("Apple", "Apple", "iPhone"), false},
		{"Coolpix  P1", is("COOLPIX P1", "NIKON", "COOLPIX P1"), true},
		{"Nikon Coolpix P1", is("NIKON COOLPIX P1", "NIKON", "COOLPIX P1"), true},
		{"COOLPIX P1", is("other", "NIKON", "COOLPIX P1"), false}, // a title may be: TestNames
		{"My Coolpix", is("My Coolpix", "NIKON", "COOLPIX P1"), false},
	} {
		if got := cameras(c.caption, c.file); got != c.want {
			t.Errorf("%q of %+v: %v", c.caption, c.file, got)
		}
	}
}

// A caption that names the camera is hidden, wherever it is from, and not a
// title that is no copy of the ImageDescription.
func TestNames(t *testing.T) {
	e := &exif.Metadata{Make: "NIKON", Model: "COOLPIX P1"}
	for c, want := range map[string]store.Texts{
		"NIKON  Coolpix P1": {Title: "NIKON Coolpix P1"},
		"COOLPIX P1":        {Title: "COOLPIX P1"},
		"NIKON":             {Title: "x", Caption: "NIKON"},
		"P1":                {Title: "x", Caption: "P1"},
	} {
		title := "x"
		if want.Caption == "" {
			title = want.Title
		}
		if got := choose(metadata.Parsed{XMP: &xmp.Metadata{Title: alt("", title), Description: alt("", c)}}, e); got != want {
			t.Errorf("%q: %+v, want %+v", c, got, want)
		}
	}
	if got := choose(metadata.Parsed{IPTC: &iptc.Metadata{Caption: "nikon coolpix p1"}}, e); got != (store.Texts{}) {
		t.Errorf("%+v", got)
	}
	if names("", &exif.Metadata{}) {
		t.Error("nothing names a camera of no name")
	}
}
