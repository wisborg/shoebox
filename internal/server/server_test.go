package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/importer"
	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/store"
	"github.com/wisborg/shoebox/web"
)

// fixture is a Shoebox of two albums: a published one, whose title would be
// markup if it were not escaped, of three photos (the second also in the
// other album), and an unpublished one, of that photo and one of its own.
type fixture struct {
	srv                *httptest.Server
	st                 *store.Store
	pub, hidden        string   // album ids
	pubPhotos          []string // in order
	onlyHidden, shared string   // photo ids
	logged             *bytes.Buffer
}

const pubTitle = `Trip <script>alert("x")</script> & co`

func jpegOf(t *testing.T, w, h, seed int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{byte(x + seed*50), byte(y * 3), byte(seed * 70), 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func setUp(t *testing.T) *fixture {
	t.Helper()
	ctx := t.Context()
	data := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(data, "shoebox.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	lib, err := library.Open(filepath.Join(data, "media"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	folder := func(name string, photos map[string][]byte) string {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for n, b := range photos {
			if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		sum, err := importer.Folder(ctx, st, lib, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return sum.Album.ID
	}
	shared := jpegOf(t, 30, 40, 2)
	f := &fixture{st: st, logged: &bytes.Buffer{}}
	f.pub = folder("pub", map[string][]byte{"a.jpg": jpegOf(t, 60, 40, 1), "b.jpg": shared, "c.jpg": jpegOf(t, 50, 50, 3)})
	f.hidden = folder("hidden", map[string][]byte{"a.jpg": shared, "b.jpg": jpegOf(t, 40, 40, 4)})
	if err := st.SetTitle(ctx, f.pub, pubTitle); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPublished(ctx, f.pub, true); err != nil {
		t.Fatal(err)
	}
	f.pubPhotos, _ = st.AlbumPhotos(ctx, f.pub)
	hidden, _ := st.AlbumPhotos(ctx, f.hidden)
	f.shared, f.onlyHidden = hidden[0], hidden[1]
	if f.pubPhotos[1] != f.shared {
		t.Fatalf("the shared photo is not the second: %v, %v", f.pubPhotos, hidden)
	}
	s, err := New(st, lib, log.New(f.logged, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewServer(s.Handler())
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(f.srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

// Every response, found or not, carries the policy and the other headers.
func TestHeaders(t *testing.T) {
	f := setUp(t)
	for _, path := range []string{"/", "/albums/" + f.pub, "/albums/nope", "/media/" + f.onlyHidden + "/40.jpg", "/static/shoebox.css", "/nope"} {
		resp, _ := f.get(t, path)
		for name, want := range map[string]string{
			"Content-Security-Policy":      ContentSecurityPolicy,
			"X-Content-Type-Options":       "nosniff",
			"Referrer-Policy":              "same-origin",
			"Cross-Origin-Opener-Policy":   "same-origin",
			"Cross-Origin-Resource-Policy": "same-origin",
		} {
			if got := resp.Header.Get(name); got != want {
				t.Errorf("%s: %s = %q", path, name, got)
			}
		}
		if !strings.Contains(resp.Header.Get("Permissions-Policy"), "geolocation=()") {
			t.Errorf("%s: Permissions-Policy %q", path, resp.Header.Get("Permissions-Policy"))
		}
	}
	if !strings.Contains(ContentSecurityPolicy, "script-src 'self';") || strings.Contains(ContentSecurityPolicy, "unsafe") {
		t.Errorf("policy %q", ContentSecurityPolicy)
	}
}

// The home page lists the published albums alone, their titles escaped.
func TestHome(t *testing.T) {
	f := setUp(t)
	resp, body := f.get(t, "/")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(body, `href="/albums/`+f.pub+`"`) || strings.Contains(body, f.hidden) {
		t.Errorf("albums listed wrong:\n%s", body)
	}
	if strings.Contains(body, "<script>") || !strings.Contains(body, "Trip &lt;script&gt;") {
		t.Errorf("title not escaped:\n%s", body)
	}
	if !strings.Contains(body, "3 photos") || !strings.Contains(body, "/media/"+f.pubPhotos[0]+"/") {
		t.Errorf("count or cover missing:\n%s", body)
	}
}

func TestHomeOfNone(t *testing.T) {
	f := setUp(t)
	f.st.SetPublished(t.Context(), f.pub, false)
	resp, body := f.get(t, "/")
	if resp.StatusCode != 200 || !strings.Contains(body, "No albums are published yet.") || strings.Contains(body, "/albums/") {
		t.Errorf("%d:\n%s", resp.StatusCode, body)
	}
}

// What is not published answers as what is not there: alike.
func TestNotPublished(t *testing.T) {
	f := setUp(t)
	_, nothing := f.get(t, "/albums/nope")
	for _, path := range []string{
		"/albums/" + f.hidden, "/albums/" + f.hidden + "/grid.css", "/albums/" + f.hidden + "/slideshow",
		"/albums/" + f.hidden + "/manifest.json", "/albums/" + f.hidden + "/photos/" + f.onlyHidden,
		"/albums/" + f.pub + "/photos/" + f.onlyHidden, // a photo not in this album
		"/media/" + f.onlyHidden + "/40.jpg",           // a photo in no published album
		"/media/" + f.pubPhotos[0] + "/41.jpg",         // a rendition it has not
		"/media/nope/40.jpg", "/static/nope", "/nope",
	} {
		resp, body := f.get(t, path)
		if resp.StatusCode != 404 || body != nothing {
			t.Errorf("%s: %d\n%s", path, resp.StatusCode, body)
		}
	}
	if f.logged.Len() != 0 {
		t.Errorf("logged: %s", f.logged)
	}
}

func TestAlbum(t *testing.T) {
	f := setUp(t)
	resp, body := f.get(t, "/albums/"+f.pub)
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	// Each photo a tile, in order, linking to its page, sized before it
	// arrives, its srcset its renditions.
	tiles := regexp.MustCompile(`<a class="tile" id="t\d+" href="/albums/`+f.pub+`/photos/([a-z2-7]+)"><img src="[^"]+" srcset="([^"]+)" sizes="min\(calc\(100vw - 2rem\), ([\d.]+)rem\)" width="(\d+)" height="(\d+)" alt="([^"]*)" loading="lazy"></a>`).FindAllStringSubmatch(body, -1)
	if len(tiles) != 3 {
		t.Fatalf("%d tiles:\n%s", len(tiles), body)
	}
	for i, m := range tiles {
		if m[1] != f.pubPhotos[i] {
			t.Errorf("tile %d is %s, want %s", i, m[1], f.pubPhotos[i])
		}
		if !strings.Contains(m[2], "/media/"+m[1]+"/") || !strings.HasPrefix(m[6], "Photo ") {
			t.Errorf("tile %d: %v", i, m)
		}
	}
	// The second, 30 by 40, is 11.25rem wide in a row 15rem high: fetched
	// for twice that, as it may grow to fill its row.
	if tiles[1][3] != "22.50" || tiles[1][4] != "30" || tiles[1][5] != "40" {
		t.Errorf("tile 2: %v", tiles[1])
	}
	if !strings.Contains(body, `<link rel="stylesheet" href="/albums/`+f.pub+`/grid.css">`) || !strings.Contains(body, "/slideshow") {
		t.Errorf("no grid stylesheet or slideshow link:\n%s", body)
	}
	if strings.Contains(body, "<script>") {
		t.Errorf("title not escaped")
	}
}

func TestGrid(t *testing.T) {
	f := setUp(t)
	resp, body := f.get(t, "/albums/"+f.pub+"/grid.css")
	want := ".grid{--row:15rem}\n" +
		"#t1{flex-grow:1.5000;flex-basis:calc(1.5000 * var(--row));max-width:calc(3.0000 * var(--row))}\n" +
		"#t2{flex-grow:0.7500;flex-basis:calc(0.7500 * var(--row));max-width:calc(1.5000 * var(--row))}\n" +
		"#t3{flex-grow:1.0000;flex-basis:calc(1.0000 * var(--row));max-width:calc(2.0000 * var(--row))}\n"
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/css; charset=utf-8" || body != want {
		t.Errorf("%d %s:\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	// Its tiles are those its rules name.
	_, page := f.get(t, "/albums/"+f.pub)
	for i, id := range f.pubPhotos {
		if !strings.Contains(page, fmt.Sprintf(`<a class="tile" id="t%d" href="/albums/%s/photos/%s">`, i+1, f.pub, id)) {
			t.Errorf("no tile t%d for %s", i+1, id)
		}
	}
}

// grid.css and the manifest, made anew each time, are sent again only if
// they changed.
func TestRevalidated(t *testing.T) {
	f := setUp(t)
	for _, path := range []string{"/albums/" + f.pub + "/grid.css", "/albums/" + f.pub + "/manifest.json"} {
		resp, _ := f.get(t, path)
		etag := resp.Header.Get("ETag")
		if etag == "" || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %v", path, resp.Header)
			continue
		}
		req, _ := http.NewRequest("GET", f.srv.URL+path, nil)
		req.Header.Set("If-None-Match", etag)
		again, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		again.Body.Close()
		if again.StatusCode != http.StatusNotModified {
			t.Errorf("%s again: %d", path, again.StatusCode)
		}
	}
}

// A photo so thin its renditions share a width: one of each width, the
// larger, in its srcset and its sources.
func TestRenditionsOfOneWidth(t *testing.T) {
	p := store.Shown{ID: "p", Width: 3, Height: 1500, Renditions: []store.Size{{Width: 1, Height: 320}, {Width: 1, Height: 640}, {Width: 2, Height: 1280}, {Width: 3, Height: 1500}}}
	got := renditions(p)
	if !slices.Equal(got, []store.Size{{Width: 1, Height: 640}, {Width: 2, Height: 1280}, {Width: 3, Height: 1500}}) {
		t.Errorf("%v", got)
	}
	if v := view(p, 1, 1); strings.Count(v.Srcset, " 1w") != 1 || !strings.Contains(v.Srcset, "/640.jpg 1w") {
		t.Errorf("srcset %q", v.Srcset)
	}
}

func TestPhotoPage(t *testing.T) {
	f := setUp(t)
	for i, id := range f.pubPhotos {
		resp, body := f.get(t, "/albums/"+f.pub+"/photos/"+id)
		if resp.StatusCode != 200 {
			t.Fatalf("%d: %d", i, resp.StatusCode)
		}
		prev := strings.Contains(body, `rel="prev"`)
		next := strings.Contains(body, `rel="next"`)
		if prev != (i > 0) || next != (i < 2) {
			t.Errorf("photo %d: prev %v, next %v", i, prev, next)
		}
		if i > 0 && !strings.Contains(body, `rel="prev" href="/albums/`+f.pub+`/photos/`+f.pubPhotos[i-1]+`"`) {
			t.Errorf("photo %d: previous is not %s", i, f.pubPhotos[i-1])
		}
		// Arrows, each named by text a screen reader reads (and a page
		// without its style shows), its icon hidden from it; and the count.
		named := strings.Contains(body, `<span class="unseen">Previous photo</span></a>`) == prev &&
			strings.Contains(body, `<span class="unseen">Next photo</span></a>`) == next
		// Each on its side, pointing its way; its icon drawn by its own
		// attributes, small and stroked, without the stylesheet too.
		const icon = `<svg viewBox="0 0 24 24" width="24" height="24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">`
		if i > 0 && !strings.Contains(body, `<a class="step prev" rel="prev" href="/albums/`+f.pub+`/photos/`+f.pubPhotos[i-1]+`">`+icon+`<path d="M15 5l-7 7 7 7"/></svg>`) {
			t.Errorf("photo %d: no previous arrow, on its side, pointing back", i)
		}
		if i < 2 && !strings.Contains(body, `<a class="step next" rel="next" href="/albums/`+f.pub+`/photos/`+f.pubPhotos[i+1]+`">`+icon+`<path d="M9 5l7 7-7 7"/></svg>`) {
			t.Errorf("photo %d: no next arrow to %s, on its side, pointing on", i, f.pubPhotos[i+1])
		}
		if icons, want := strings.Count(body, icon), btoi(prev)+btoi(next); !named || icons != want {
			t.Errorf("photo %d: arrows named %v, %d icons, want %d", i, named, icons, want)
		}
		if want := fmt.Sprintf(`<span class="count">%d of 3</span>`, i+1); !strings.Contains(body, want) {
			t.Errorf("photo %d: no %s", i, want)
		}
		// Its sizes end at the size it is served at (its largest
		// rendition), not its own, which is not given away.
		shown, err := f.st.AlbumShown(t.Context(), f.pub)
		if err != nil || len(shown) != 3 {
			t.Fatal(shown, err)
		}
		if !strings.Contains(body, "/media/"+id+"/") || !strings.Contains(body, `sizes="(min-width: 40rem) min(calc(100vw - 9rem), calc((100vh - 10rem) * `) ||
			!strings.Contains(body, fmt.Sprintf(`), %dpx)"`, served(shown[i]).Width)) {
			t.Errorf("photo %d:\n%s", i, body)
		}
		// Its own title and heading, its place in its album.
		if want := fmt.Sprintf("Photo %d of 3, %s", i+1, template.HTMLEscapeString(pubTitle)); !strings.Contains(body, `<h1 class="unseen">`+want+`</h1>`) {
			t.Errorf("photo %d: no heading %q", i, want)
		}
		if want := fmt.Sprintf("<title>Photo %d of 3 · ", i+1); !strings.Contains(body, want) {
			t.Errorf("photo %d: no title %q", i, want)
		}
	}
}

// A photo's title and caption are shown on its page, as text; its title, or
// else its caption, on one line, names it in the grid, the page's title and
// the slideshow; and one with neither is as it was.
func TestCaptions(t *testing.T) {
	f := setUp(t)
	ctx := t.Context()
	say := func(i int, title, caption string) {
		if _, err := f.st.Describe(ctx, f.pubPhotos[i], 1, func(*store.Said, func() ([]store.Metadata, error)) (store.Texts, error) {
			return store.Texts{Title: title, Caption: caption}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("long ", 100)
	say(0, "A <b>title</b>", "Two\nlines & \"more\"")
	say(1, "", "A caption\nalone "+long)
	const fsi, pdi = "\u2068", "\u2069"
	_, page := f.get(t, "/albums/"+f.pub+"/photos/"+f.pubPhotos[0])
	_, alone := f.get(t, "/albums/"+f.pub+"/photos/"+f.pubPhotos[1])
	_, none := f.get(t, "/albums/"+f.pub+"/photos/"+f.pubPhotos[2])
	_, album := f.get(t, "/albums/"+f.pub)
	_, show := f.get(t, "/albums/"+f.pub+"/slideshow")
	_, manifest := f.get(t, "/albums/"+f.pub+"/manifest.json")
	for _, c := range []struct{ name, body, want string }{
		{"title", page, `<figcaption><p class="title" dir="auto">A &lt;b&gt;title&lt;/b&gt;</p><p class="caption" dir="auto">Two` + "\n" + `lines &amp; &#34;more&#34;</p></figcaption>`},
		{"page title", page, "<title>" + fsi + "A &lt;b&gt;title&lt;/b&gt;" + pdi + " · Trip"},
		{"page alt", page, `alt="Photo 1 of 3"`},
		{"caption alone", alone, `<figcaption><p class="caption" dir="auto">A caption` + "\n" + `alone long`},
		{"its page's title", alone, "<title>" + fsi + "A caption alone long long"},
		{"none's title", none, "<title>Photo 3 of 3 · "},
		{"grid", album, `alt="` + fsi + `A &lt;b&gt;title&lt;/b&gt;` + pdi + `"`},
		{"grid of none", album, `alt="Photo 3 of 3"`},
		{"slideshow", show, `<figcaption dir="auto">A &lt;b&gt;title&lt;/b&gt;</figcaption></figure>`},
	} {
		if !strings.Contains(c.body, c.want) {
			t.Errorf("%s: no %q in\n%s", c.name, c.want, c.body)
		}
	}
	if strings.Contains(none, "<figcaption") || strings.Count(show, "<figcaption") != 2 || strings.Contains(show+manifest+album, "more") {
		t.Error("a caption where there is none, or a longer one than is shown")
	}
	var m struct {
		Slides []struct {
			Alt         string
			Description *struct{ Title string }
		}
	}
	if err := json.Unmarshal([]byte(manifest), &m); err != nil || len(m.Slides) != 3 {
		t.Fatal(err, manifest)
	}
	if d := m.Slides[0].Description; d == nil || d.Title != fsi+"A <b>title</b>"+pdi || m.Slides[0].Alt != "Photo 1 of 3" {
		t.Errorf("slide 1: %+v", m.Slides[0])
	}
	if d := m.Slides[1].Description; d == nil || !strings.HasPrefix(d.Title, fsi+"A caption alone long") || utf8.RuneCountInString(d.Title) > 202 || !strings.HasSuffix(d.Title, "…"+pdi) {
		t.Errorf("slide 2: %+v", d)
	}
	if m.Slides[2].Description != nil {
		t.Errorf("slide 3: %+v", m.Slides[2].Description)
	}
	// One that begins more isolates than it ends has each ended, or, past
	// what a manifest's title may hold, all left out.
	for _, c := range []struct{ title, want string }{
		{"a\u2067b", fsi + "a\u2067b" + pdi + pdi},
		{strings.Repeat("\u2067", 199) + "b", fsi + "b" + pdi},
	} {
		if got := manifestTitle(c.title); got != c.want {
			t.Errorf("%q: %q, want %q", c.title, got, c.want)
		}
	}
}

// The slideshow is Clack's, on the album's manifest, its markup the photos
// for a browser without script.
func TestSlideshow(t *testing.T) {
	f := setUp(t)
	resp, body := f.get(t, "/albums/"+f.pub+"/slideshow")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	for _, want := range []string{
		`<script type="module" src="/static/clack/clack.min.js"></script>`,
		`<clack-show src="/albums/` + f.pub + `/manifest.json" label="Trip &lt;script&gt;`,
		`<figure id="` + f.pubPhotos[2] + `">`,
		`<h1 class="unseen">Slideshow of Trip &lt;script&gt;`,
		`<title>Slideshow · Trip &lt;script&gt;`,
		`› <a href="/albums/` + f.pub + `">Trip &lt;script&gt;`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
}

func TestManifest(t *testing.T) {
	f := setUp(t)
	resp, body := f.get(t, "/albums/"+f.pub+"/manifest.json")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var m struct {
		Format, Title, Lang string
		Slides              []struct {
			ID, Alt, Page string
			Width, Height int
			Sources       []struct {
				URL           string
				Width, Height int
				Type          string
			}
			Placeholder struct{ ThumbHash string }
		}
	}
	dec := json.NewDecoder(strings.NewReader(body))
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.Format != "clack-manifest/1" || m.Title != pubTitle || m.Lang != "en" || len(m.Slides) != 3 ||
		!strings.Contains(body, `"title":"Trip <script>`) {
		t.Fatalf("%+v", m)
	}
	for i, sl := range m.Slides {
		p, _ := f.st.Photo(t.Context(), f.pubPhotos[i])
		if sl.ID != p.ID || sl.Width != p.Width || sl.Height != p.Height || sl.Page != "/albums/"+f.pub+"/photos/"+p.ID || sl.Alt != fmt.Sprintf("Photo %d of 3", i+1) {
			t.Errorf("slide %d: %+v", i, sl)
		}
		if len(sl.Sources) != len(p.Renditions) {
			t.Errorf("slide %d: %d sources", i, len(sl.Sources))
		}
		for j, src := range sl.Sources {
			r := p.Renditions[j]
			if src.URL != mediaURL(p.ID, r.Width, r.Height) || src.Width != r.Width || src.Height != r.Height || src.Type != "image/jpeg" {
				t.Errorf("slide %d source %d: %+v", i, j, src)
			}
		}
		if th, err := base64.StdEncoding.DecodeString(sl.Placeholder.ThumbHash); err != nil || !bytes.Equal(th, p.ThumbHash) {
			t.Errorf("slide %d thumbhash: %v", i, err)
		}
	}
}

// A photo's rendition: as stored, as a JPEG, cached for good; to anyone,
// as the photo is in a published album, though it is in another too.
func TestMedia(t *testing.T) {
	f := setUp(t)
	p, _ := f.st.Photo(t.Context(), f.shared)
	r := p.Renditions[0]
	resp, body := f.get(t, mediaURL(p.ID, r.Width, r.Height))
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/jpeg" ||
		resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	if cfg, err := jpeg.DecodeConfig(strings.NewReader(body)); err != nil || cfg.Width != r.Width || cfg.Height != r.Height {
		t.Errorf("%+v, %v", cfg, err)
	}
	// Taken out of its published album: no longer served.
	f.st.SetPublished(t.Context(), f.pub, false)
	if resp, _ := f.get(t, mediaURL(p.ID, r.Width, r.Height)); resp.StatusCode != 404 {
		t.Errorf("unpublished: %d", resp.StatusCode)
	}
}

// Shoebox's own files, revalidated by their ETags.
func TestStatic(t *testing.T) {
	f := setUp(t)
	for path, typ := range map[string]string{
		"/static/shoebox.css":            "text/css; charset=utf-8",
		"/static/clack/clack.min.js":     "text/javascript; charset=utf-8",
		"/static/clack/clack.min.js.map": "application/json",
	} {
		resp, body := f.get(t, path)
		etag := resp.Header.Get("ETag")
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != typ || etag == "" || body == "" || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %v", path, resp.StatusCode, resp.Header)
			continue
		}
		req, _ := http.NewRequest("GET", f.srv.URL+path, nil)
		req.Header.Set("If-None-Match", etag)
		again, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		again.Body.Close()
		if again.StatusCode != http.StatusNotModified {
			t.Errorf("%s again: %d", path, again.StatusCode)
		}
	}
}

// Nothing but GET (and HEAD): nothing here changes anything. Another
// method is answered 405, with what is allowed.
func TestOnlyGet(t *testing.T) {
	f := setUp(t)
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		for _, path := range []string{"/albums/" + f.pub, "/nope"} {
			req, _ := http.NewRequest(method, f.srv.URL+path, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(resp.Header.Get("Allow"), "GET") ||
				resp.Header.Get("Content-Security-Policy") != ContentSecurityPolicy {
				t.Errorf("%s %s: %d, Allow %q", method, path, resp.StatusCode, resp.Header.Get("Allow"))
			}
		}
	}
	req, _ := http.NewRequest("HEAD", f.srv.URL+"/albums/"+f.pub, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 200 {
		t.Errorf("HEAD: %v, %v", resp, err)
	}
}

// What fails on Shoebox's side is logged, and the page says nothing of why.
func TestFailed(t *testing.T) {
	f := setUp(t)
	f.st.Close()
	resp, body := f.get(t, "/")
	if resp.StatusCode != 500 || strings.Contains(body, "sql") || !strings.Contains(f.logged.String(), `GET "/"`) {
		t.Errorf("%d, logged %q:\n%s", resp.StatusCode, f.logged, body)
	}
	if !slices.Contains([]string{"text/html; charset=utf-8"}, resp.Header.Get("Content-Type")) {
		t.Errorf("type %s", resp.Header.Get("Content-Type"))
	}
}

// A file name of the media route is a rendition's name, or nothing: one
// with slashes in it, encoded so that the mux does not clean them away,
// reaches the handler as itself, and is not one.
func TestMediaFileName(t *testing.T) {
	f := setUp(t)
	_, nothing := f.get(t, "/nope")
	for _, file := range []string{"..%2F..%2Fshoebox.db", "%2E%2E%2Fx", "40.jpg%00"} {
		resp, body := f.get(t, "/media/"+f.pubPhotos[0]+"/"+file)
		if resp.StatusCode != 404 || body != nothing {
			t.Errorf("%s: %d", file, resp.StatusCode)
		}
	}
}

// A request named for another host than this machine is refused: a page
// of another site, its name made to resolve to 127.0.0.1, cannot read
// Shoebox as its own origin's.
func TestHostsOfThisMachine(t *testing.T) {
	f := setUp(t)
	for host, want := range map[string]int{
		"evil.example":           421,
		"evil.example:8080":      421,
		"127.0.0.1.evil.example": 421,
		"localhost.evil.example": 421,
		"10.0.0.1:8080":          421,
		"localhost":              200,
		"LOCALHOST:8080":         200,
		"127.0.0.1:8080":         200,
		"127.1.2.3":              200,
		"[::1]:8080":             200,
		"[::1]":                  200,
		"localhost.":             200,
		"localhost.:8080":        200,
		"shoebox.localhost:8080": 421, // which Safari asks a resolver for
		"evillocalhost":          421,
		"localho\u017ft:8080":    421, // a long s, which Unicode folds to s
		"localhost..evil":        421,
	} {
		req, _ := http.NewRequest("GET", f.srv.URL+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", host, resp.StatusCode, want)
		}
		if want == 421 && strings.Contains(string(body), "/albums/") {
			t.Errorf("%s: albums told:\n%s", host, body)
		}
		if resp.Header.Get("Content-Security-Policy") != ContentSecurityPolicy {
			t.Errorf("%s: refused without the policy", host)
		}
	}
}

// An album of more photos than a manifest may hold: its slideshow of the
// first so many, and saying so; its manifest of as many.
func TestSlideshowOfMany(t *testing.T) {
	defer func(n int) { maxSlides = n }(maxSlides)
	maxSlides = 2
	f := setUp(t)
	_, body := f.get(t, "/albums/"+f.pub+"/slideshow")
	if strings.Count(body, "<figure id=") != 2 || !strings.Contains(body, "The first 2 of the album&#39;s 3 photos.") {
		t.Errorf("%s", body)
	}
	_, body = f.get(t, "/albums/"+f.pub+"/manifest.json")
	var m struct{ Slides []struct{ Alt string } }
	if err := json.Unmarshal([]byte(body), &m); err != nil || len(m.Slides) != 2 || m.Slides[1].Alt != "Photo 2 of 3" {
		t.Errorf("%+v, %v", m, err)
	}
}

func TestSizes(t *testing.T) {
	for _, c := range []struct {
		w, h                int
		cover, tile, onPage string
	}{
		{300, 200, "calc(min(100vw - 2rem, 41.5rem) * 1.0000)", "min(calc(100vw - 2rem), 45.00rem)", "(min-width: 40rem) min(calc(100vw - 9rem), calc((100vh - 10rem) * 1.5000), 300px), min(calc(100vw - 2rem), calc((100vh - 10rem) * 1.5000), 300px)"},
		// A panorama, cropped to 3:2 as a cover: fetched twice as wide.
		{3000, 1000, "calc(min(100vw - 2rem, 41.5rem) * 2.0000)", "min(calc(100vw - 2rem), 90.00rem)", "(min-width: 40rem) min(calc(100vw - 9rem), calc((100vh - 10rem) * 3.0000), 3000px), min(calc(100vw - 2rem), calc((100vh - 10rem) * 3.0000), 3000px)"},
	} {
		v := view(store.Shown{ID: "p", Width: c.w, Height: c.h, Renditions: []store.Size{{Width: c.w, Height: c.h}}}, 1, 1)
		if v.CoverSizes != c.cover || v.TileSizes != c.tile || v.PageSizes != c.onPage {
			t.Errorf("%dx%d: %q %q %q", c.w, c.h, v.CoverSizes, v.TileSizes, v.PageSizes)
		}
	}
}

// Stopping, with a connection open and no request on it -- as a browser
// keeps one -- is stopping, not failing.
func TestRunStops(t *testing.T) {
	defer func(d time.Duration) { grace = d }(grace)
	grace = 100 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	accepted := make(chan struct{}, 1)
	srv := &http.Server{Handler: http.NotFoundHandler(), ConnState: func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			accepted <- struct{}{}
		}
	}}
	go func() { done <- Run(ctx, srv, ln) }()
	idle, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	select { // the server holds it, with no request on it
	case <-accepted:
	case err := <-done:
		t.Fatalf("Run returned before stopping: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the connection was never taken")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("stopped with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
}

// A photo larger than what is served of it is given as what is served: its
// own pixels can say what camera took it.
func TestServedSize(t *testing.T) {
	p := store.Shown{ID: "p", Width: 6000, Height: 4000, Renditions: []store.Size{{Width: 320, Height: 213}, {Width: 3840, Height: 2560}}}
	v := view(p, 1, 1)
	if v.Width != 3840 || v.Height != 2560 || !strings.HasSuffix(v.PageSizes, ", 3840px)") || strings.Contains(v.PageSizes+v.Srcset, "6000") {
		t.Errorf("%+v", v)
	}
}

// A photo's page's stylesheet: its photo's width, the least of the page's,
// its own, and the window's height's for its shape.
func TestPhotoCSS(t *testing.T) {
	f := setUp(t)
	id := f.pubPhotos[1] // 30 by 40
	resp, body := f.get(t, "/albums/"+f.pub+"/photos/"+id+"/photo.css")
	want := ".photo img{width:min(100%, 30px, calc((100vh - 10rem) * 0.7500))}\n" +
		".photo img{width:min(100%, 30px, calc((100svh - 10rem) * 0.7500))}\n"
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/css; charset=utf-8" || body != want {
		t.Errorf("%d:\n%s", resp.StatusCode, body)
	}
	_, page := f.get(t, "/albums/"+f.pub+"/photos/"+id)
	if !strings.Contains(page, `<link rel="stylesheet" href="/albums/`+f.pub+`/photos/`+id+`/photo.css">`) {
		t.Errorf("not linked:\n%s", page)
	}
	for _, path := range []string{"/albums/" + f.hidden + "/photos/" + f.onlyHidden + "/photo.css", "/albums/" + f.pub + "/photos/" + f.onlyHidden + "/photo.css"} {
		if resp, _ := f.get(t, path); resp.StatusCode != 404 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}

// Stopping, a handler still running when the grace is up: Run returns only
// when it is done, so that what it uses can be closed after.
func TestRunWaitsForHandlers(t *testing.T) {
	defer func(d time.Duration) { grace = d }(grace)
	grace = 50 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	started, release := make(chan struct{}), make(chan struct{})
	var finished bool
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		time.Sleep(50 * time.Millisecond)
		finished = true
	})}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, srv, ln) }()
	go http.Get("http://" + ln.Addr().String() + "/")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never began")
	}
	cancel()
	select {
	case err := <-done:
		t.Fatalf("returned with a handler running: %v", err)
	case <-time.After(300 * time.Millisecond): // past the grace
	}
	close(release)
	select {
	case err := <-done:
		if err != nil || !finished {
			t.Errorf("%v, finished %v", err, finished)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
}

// A photo larger than its largest rendition: its slide gives the
// rendition's size, not its own.
func TestManifestServedSize(t *testing.T) {
	f := setUp(t)
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "wide")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "w.jpg"), jpegOf(t, 4000, 40, 5), 0o600); err != nil {
		t.Fatal(err)
	}
	lib, err := library.Open(filepath.Join(t.TempDir(), "media"))
	if err != nil {
		t.Fatal(err)
	}
	defer lib.Close()
	sum, err := importer.Folder(ctx, f.st, lib, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetPublished(ctx, sum.Album.ID, true); err != nil {
		t.Fatal(err)
	}
	_, body := f.get(t, "/albums/"+sum.Album.ID+"/manifest.json")
	var m struct{ Slides []struct{ Width, Height int } }
	if err := json.Unmarshal([]byte(body), &m); err != nil || len(m.Slides) != 1 || m.Slides[0].Width != 3840 || m.Slides[0].Height != 38 {
		t.Errorf("%+v, %v", m, err)
	}
	if strings.Contains(body, "4000") {
		t.Errorf("its own size given:\n%s", body)
	}
}

// Stopping: a request then is refused, with the headers every response
// carries.
func TestStoppingRefuses(t *testing.T) {
	h := &handlers{next: http.NotFoundHandler()}
	h.stop()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Content-Security-Policy") != ContentSecurityPolicy ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
}

// failing is a listener whose Accept fails, once told to, as a listener can
// of itself.
type failing struct {
	net.Listener
	fail chan struct{}
}

func (f *failing) Accept() (net.Conn, error) {
	type got struct {
		c   net.Conn
		err error
	}
	ch := make(chan got, 1)
	go func() { c, err := f.Listener.Accept(); ch <- got{c, err} }()
	select {
	case g := <-ch:
		return g.c, g.err
	case <-f.fail:
		// One accepted after, nobody's: closed.
		go func() {
			if g := <-ch; g.c != nil {
				g.c.Close()
			}
		}()
		return nil, errors.New("the listener failed")
	}
}

// The listener failing of itself, a request under way that would run for
// ever: Run closes its connection, so that the request ends, and returns.
func TestRunWhenTheListenerFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &failing{Listener: ln, fail: make(chan struct{})}
	started := make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done() // until its connection is closed
	})}
	done := make(chan error, 1)
	go func() { done <- Run(t.Context(), srv, f) }()
	go http.Get("http://" + ln.Addr().String() + "/")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never began")
	}
	close(f.fail)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "the listener failed") {
			t.Errorf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

// The names of this machine, by bytes as they arrive (a client would make
// a name of letters past ASCII punycode before sending it).
func TestLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LocalHost:80": true, "localhost.": true, "[::1]": true, "127.0.0.1:1": true,
		"localho\u017ft": false, "localho\u017ft:8080": false, "evil.example": false, ".localhost": false,
	} {
		if got := LoopbackHost(host); got != want {
			t.Errorf("LoopbackHost(%q) = %v", host, got)
		}
	}
}

// btoi is 1 for true, 0 for false.
func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PageSizes assumes the photo page's layout: the window less main's 1rem
// each side, and from 40rem up the photo's 3.5rem more each side for the
// arrows -- 9rem. Should the stylesheet change them, this fails, not the
// sizes go stale in silence.
func TestPageSizesFollowTheSheet(t *testing.T) {
	sheet, err := fs.ReadFile(web.Static, "static/shoebox.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"main { padding: 1rem; }", "@media (min-width: 40rem) { .photo { padding-inline: 3.5rem; } }"} {
		if !strings.Contains(string(sheet), rule) {
			t.Errorf("shoebox.css has no %q, which PageSizes assumes", rule)
		}
	}
}
