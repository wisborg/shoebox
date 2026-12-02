package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/wisborg/shoebox/internal/importer"
	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/store"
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
		os.Mkdir(dir, 0o700)
		for n, b := range photos {
			os.WriteFile(filepath.Join(dir, n), b, 0o600)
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
		"/media/" + f.pubPhotos[0] + "/../../shoebox.db",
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
	tiles := regexp.MustCompile(`<a class="tile" href="/albums/`+f.pub+`/photos/([a-z2-7]+)"><img src="[^"]+" srcset="([^"]+)" sizes="(\d+)px" width="(\d+)" height="(\d+)" alt="([^"]*)" loading="lazy"></a>`).FindAllStringSubmatch(body, -1)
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
	// The second, 30 by 40, is drawn 180 wide in a row 240 high.
	if tiles[1][3] != "180" || tiles[1][4] != "30" || tiles[1][5] != "40" {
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
	want := ".tile:nth-child(1){flex-grow:1.5000;flex-basis:calc(1.5000 * var(--row))}\n" +
		".tile:nth-child(2){flex-grow:0.7500;flex-basis:calc(0.7500 * var(--row))}\n" +
		".tile:nth-child(3){flex-grow:1.0000;flex-basis:calc(1.0000 * var(--row))}\n"
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/css; charset=utf-8" || body != want {
		t.Errorf("%d %s:\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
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
		if !strings.Contains(body, "/media/"+id+"/") || !strings.Contains(body, `sizes="min(calc(100vw - 2rem), calc((100vh - 10rem) * `) {
			t.Errorf("photo %d:\n%s", i, body)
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
	if m.Format != "clack-manifest/1" || m.Title != pubTitle || m.Lang != "en" || len(m.Slides) != 3 {
		t.Fatalf("%+v", m)
	}
	for i, sl := range m.Slides {
		p, _ := f.st.Photo(t.Context(), f.pubPhotos[i])
		if sl.ID != p.ID || sl.Width != p.Width || sl.Height != p.Height || sl.Page != "/albums/"+f.pub+"/photos/"+p.ID || sl.Alt == "" {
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

// Nothing but GET (and HEAD): nothing here changes anything.
func TestOnlyGet(t *testing.T) {
	f := setUp(t)
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		req, _ := http.NewRequest(method, f.srv.URL+"/albums/"+f.pub, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Errorf("%s: %d", method, resp.StatusCode)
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
	if resp.StatusCode != 500 || strings.Contains(body, "sql") || !strings.Contains(f.logged.String(), "GET /") {
		t.Errorf("%d, logged %q:\n%s", resp.StatusCode, f.logged, body)
	}
	if !slices.Contains([]string{"text/html; charset=utf-8"}, resp.Header.Get("Content-Type")) {
		t.Errorf("type %s", resp.Header.Get("Content-Type"))
	}
}
