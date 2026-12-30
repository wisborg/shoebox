// Package server serves Shoebox's pages: the home page of published albums,
// each album's index, each photo's page, and each album's slideshow, which
// is Clack (docs/plan.md, "Pages"). The first version's: published albums
// only, to anyone; on loopback, by the command (cmd/shoebox), until there
// are accounts and the hardening phase 5 asks for.
//
// Every page is complete without script: the slideshow's markup is the
// album's photos, which Clack takes over. Every response Shoebox makes
// carries a strict Content-Security-Policy -- Clack's own test page's -- so
// that no script, style or image comes from anywhere but Shoebox, and
// nothing inline runs. (Not those net/http makes itself, before any handler
// runs, of a request it will not take -- 400, 417, 431, 501, 505 among them
// -- plain text, which no browser runs anything of.)
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wisborg/shoebox/internal/library"
	"github.com/wisborg/shoebox/internal/store"
	"github.com/wisborg/shoebox/internal/text"
	"github.com/wisborg/shoebox/web"
)

// ContentSecurityPolicy is what every response is served under: Clack's own
// test page's (tools/internal/browsertest in Clack), so that Clack is used
// as it is tested. Scripts, styles and requests of Shoebox's own origin
// only; images too, and the data: and blob: URLs Clack paints its
// placeholders with; no inline script or style, no eval, no Trusted Types
// policy, so that no string can become markup.
const ContentSecurityPolicy = "default-src 'none'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data: blob:; " +
	"connect-src 'self'; " +
	"base-uri 'none'; " +
	"form-action 'none'; " +
	"frame-ancestors 'none'; " +
	"require-trusted-types-for 'script'; " +
	"trusted-types 'none'"

// Server serves a Shoebox: its database, and its photos' files.
type Server struct {
	st     *store.Store
	lib    *library.Library
	pages  map[string]*template.Template
	static map[string]asset
	log    *log.Logger
}

// asset is a file served from the binary: its bytes, type and ETag.
type asset struct {
	data []byte
	typ  string
	etag string
}

// New is a server of st and lib, logging what fails to logger.
func New(st *store.Store, lib *library.Library, logger *log.Logger) (*Server, error) {
	s := &Server{st: st, lib: lib, pages: map[string]*template.Template{}, static: map[string]asset{}, log: logger}
	for _, page := range []string{"home", "album", "photo", "slideshow", "error"} {
		t, err := template.New(page).Funcs(template.FuncMap{"add": func(a, b int) int { return a + b }}).
			ParseFS(web.Templates, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		s.pages[page] = t
	}
	for name, src := range map[string]struct {
		fsys fs.FS
		path string
		typ  string
	}{
		"/static/shoebox.css":            {web.Static, "static/shoebox.css", "text/css; charset=utf-8"},
		"/static/clack/clack.min.js":     {web.Clack, "clack/clack.min.js", "text/javascript; charset=utf-8"},
		"/static/clack/clack.min.js.map": {web.Clack, "clack/clack.min.js.map", "application/json"},
	} {
		data, err := fs.ReadFile(src.fsys, src.path)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		s.static[name] = asset{data, src.typ, `"` + hex.EncodeToString(sum[:16]) + `"`}
	}
	return s, nil
}

// Handler is the server's routes, each response with the headers every one
// carries (headers). GET alone (HEAD with it): nothing here changes
// anything, so there is nothing for a request from elsewhere to forge.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /albums/{album}", s.album)
	mux.HandleFunc("GET /albums/{album}/grid.css", s.grid)
	mux.HandleFunc("GET /albums/{album}/photos/{photo}", s.photo)
	mux.HandleFunc("GET /albums/{album}/photos/{photo}/photo.css", s.photoCSS)
	mux.HandleFunc("GET /albums/{album}/slideshow", s.slideshow)
	mux.HandleFunc("GET /albums/{album}/manifest.json", s.manifest)
	mux.HandleFunc("GET /media/{photo}/{file}", s.media)
	mux.HandleFunc("GET /static/", s.asset)
	// GET too: a request of another method answers 405, with what is
	// allowed, by the mux.
	mux.HandleFunc("GET /", s.notFound)
	return headers(loopback(mux))
}

// loopback refuses a request named for any host but this machine's own: an
// address of loopback, or localhost, with any port. Shoebox listens on
// loopback alone (cmd/shoebox), but that is not enough: a page on another
// site, its name made to resolve to 127.0.0.1 (DNS rebinding), could ask
// for Shoebox's pages as its own origin's, and read them. The name it asks
// by is its own, not one of these, so it is refused (421, Misdirected
// Request).
func loopback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !LoopbackHost(r.Host) {
			http.Error(w, "Shoebox answers only to this machine's own names.", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// LoopbackHost reports whether host, a request's Host (with or without its
// port), names this machine: "localhost", with its final dot or without, or
// a loopback address. Not the names under localhost (shoebox.localhost):
// some browsers resolve those to loopback themselves, but Safari asks the
// system's resolver, which a hostile network's could answer, and so a page
// of theirs be named for this machine.
func LoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	// ASCII's letter case alone: EqualFold would take "localhoſt" for it.
	if strings.ToLower(strings.TrimSuffix(host, ".")) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// headers sets what every response carries: the policy, no sniffing of
// types, no referrer sent elsewhere, no use of the visitor's devices, and
// no other origin's taking Shoebox's window or resources.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setHeaders(w.Header())
		next.ServeHTTP(w, r)
	})
}

// setHeaders sets headers' headers on h: for a response made outside the
// handler they wrap (Run's, as it stops).
func setHeaders(h http.Header) {
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// photoView is a photo as a page shows it.
type photoView struct {
	ID            string
	Width, Height int
	// Src is its smallest rendition (as a browser without srcset takes it),
	// Srcset every one.
	Src, Srcset string
	// The widths it is drawn at, for its srcset's sizes, each the most it
	// can be, as one fetched too small is drawn soft. CoverSizes: as an
	// album's cover, a card of up to two columns' width (shoebox.css's
	// .albums), cropped to 3:2, so wider by as much as a photo wider than
	// that is cropped. TileSizes: as a tile of an album's grid, of a row's
	// height (--row, 15rem) and the photo's shape, grown, at the most, to
	// twice that to fill its row. PageSizes: on its own page, as wide as the
	// window less its margins -- and, on a window 40rem wide or more, less
	// the room kept for the arrows beside it (shoebox.css's .photo) -- or as
	// its height allows, or as the photo is (shoebox.css's .photo img: never
	// drawn larger than it is).
	CoverSizes, TileSizes, PageSizes string
	Alt                              string
	// Its title and caption, "" for none, and Label, what it is called where
	// there is room for a line: its title, or its caption if it has none.
	Title, Caption, Label string
}

// Name is what the photo is called in text with no markup: its label, its
// direction kept to itself, or else its Alt, its place in its album.
func (v photoView) Name() string {
	if v.Label == "" {
		return v.Alt
	}
	return text.Isolate(v.Label)
}

// maxLabel is the most characters of a label: a caption may be pages long,
// and a clack-manifest/1's title is at most 300.
const maxLabel = 200

// manifestTitle is a label as a slide's title in a manifest: its direction
// kept to itself (Clack puts it on the page as it is), in the 300 characters
// a title may have, as one longer has Clack refuse the whole manifest. A
// label with so many isolates left open that ending each would be too much
// has none.
func manifestTitle(label string) string {
	t := text.Isolate(label)
	if utf8.RuneCountInString(t) > 300 {
		t = text.Isolate(strings.Map(func(r rune) rune {
			if '\u2066' <= r && r <= '\u2069' {
				return -1
			}
			return r
		}, label))
	}
	return t
}

// mediaURL is the URL of the photo id's rendition of w by h.
func mediaURL(id string, w, h int) string {
	return "/media/" + id + "/" + library.Name(w, h)
}

// rowRem is the height, in rem, an album's grid's rows are laid out at:
// --row, which grid.css sets from it.
const rowRem = 15

// renditions are p's renditions, but one of a width another has too, of
// which the larger is kept: a photo many hundred times as tall as it is wide
// has renditions of one width, as each is rounded on its own, and a srcset,
// or a manifest's sources, of two of one width is no srcset (Clack refuses
// such a manifest whole).
func renditions(p store.Shown) []store.Size {
	var out []store.Size
	for _, r := range p.Renditions {
		if n := len(out); n > 0 && out[n-1].Width == r.Width {
			out[n-1] = r
			continue
		}
		out = append(out, r)
	}
	return out
}

// served is the size of p's largest rendition: the size a page and a
// manifest give, not the photo's own. Its shape is the photo's, but not its
// pixels, which can say what camera took it (CLAUDE.md: what a photo was
// taken with is not given away, not in page source); and nothing larger is
// served anyway. A photo that fits the ladder's largest square has a
// rendition at its own size, whose pixels give its size away whatever a page
// says: decided so, rather than serve it smaller than it is (docs/plan.md,
// The media pipeline, step 5).
func served(p store.Shown) store.Size {
	if len(p.Renditions) == 0 {
		return store.Size{Width: 1, Height: 1} // none is recorded without one
	}
	return p.Renditions[len(p.Renditions)-1]
}

// view is p as a page shows it, the n'th of total in its album.
func view(p store.Shown, n, total int) photoView {
	size := served(p)
	v := photoView{ID: p.ID, Width: size.Width, Height: size.Height}
	rs := renditions(p)
	var set []string
	for _, r := range rs {
		set = append(set, mediaURL(p.ID, r.Width, r.Height)+" "+strconv.Itoa(r.Width)+"w")
	}
	if len(rs) > 0 {
		v.Src = mediaURL(p.ID, rs[0].Width, rs[0].Height)
	}
	v.Srcset = strings.Join(set, ", ")
	ratio := float64(size.Width) / float64(size.Height)
	v.CoverSizes = fmt.Sprintf("calc(min(100vw - 2rem, 41.5rem) * %.4f)", max(1, ratio/1.5))
	v.TileSizes = fmt.Sprintf("min(calc(100vw - 2rem), %.2frem)", 2*rowRem*ratio)
	page := func(margins string) string {
		return fmt.Sprintf("min(calc(100vw - %s), calc((100vh - 10rem) * %.4f), %dpx)", margins, ratio, size.Width)
	}
	v.PageSizes = "(min-width: 40rem) " + page("9rem") + ", " + page("2rem")
	v.Title, v.Caption = p.Title, p.Caption
	if v.Label = p.Title; v.Label == "" {
		v.Label = text.Line(p.Caption)
	}
	v.Label = text.Shorten(v.Label, maxLabel)
	// Its place in its album, so that a screen reader says which photo it
	// is; not its caption, which it reads beside it, but where there is none
	// beside it (Name). Not the album's title: the page says that, as does a
	// manifest, once.
	v.Alt = fmt.Sprintf("Photo %d of %d", n, total)
	return v
}

// count is n photos, in words.
func count(n int) string {
	if n == 1 {
		return "1 photo"
	}
	return strconv.Itoa(n) + " photos"
}

// render writes the page named page with data, as HTML, or a server error
// if it cannot be made. Pages are written whole or not at all: rendered
// into a buffer first, so that one that fails part-way is not half sent.
func (s *Server) render(w http.ResponseWriter, status int, page string, data any) {
	var b bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&b, "layout", data); err != nil {
		s.log.Printf("page %s: %v", page, err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// failed answers a request that went wrong on Shoebox's side: logged, and
// said without saying why, which is the operator's to know.
func (s *Server) failed(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Printf("%s %q: %v", r.Method, r.URL.Path, err) // quoted: a path is the visitor's to choose
	s.render(w, http.StatusInternalServerError, "error", map[string]string{
		"Title": "Something went wrong", "Message": "The page could not be made. Try again in a moment.",
	})
}

// notFound answers a request for what is not there, or not published:
// alike, so that what is not published cannot be told from what is not.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	s.render(w, http.StatusNotFound, "error", map[string]string{
		"Title": "Not found", "Message": "There is nothing here.",
	})
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	albums, err := s.st.PublishedAlbums(r.Context())
	if err != nil {
		s.failed(w, r, err)
		return
	}
	type card struct {
		ID, Title, Count string
		Cover            *photoView
	}
	var cards []card
	for _, a := range albums {
		c := card{ID: a.ID, Title: a.Title, Count: count(a.Photos)}
		if a.Cover != nil {
			v := view(*a.Cover, 1, a.Photos)
			c.Cover = &v
		}
		cards = append(cards, c)
	}
	s.render(w, http.StatusOK, "home", map[string]any{"Title": "", "Albums": cards})
}

// published is the album named by the request's {album}, and its photos,
// if it is published; ok is false, and the request answered, if not.
func (s *Server) published(w http.ResponseWriter, r *http.Request) (store.Album, []store.Shown, bool) {
	a, err := s.st.Album(r.Context(), r.PathValue("album"))
	if errors.Is(err, store.ErrNotFound) || err == nil && !a.Published {
		s.notFound(w, r)
		return store.Album{}, nil, false
	}
	if err != nil {
		s.failed(w, r, err)
		return store.Album{}, nil, false
	}
	photos, err := s.st.AlbumShown(r.Context(), a.ID)
	if err != nil {
		s.failed(w, r, err)
		return store.Album{}, nil, false
	}
	return a, photos, true
}

// maxSlides is the most photos a slideshow holds: a clack-manifest/1's
// most (Clack's schema), past which Clack refuses a manifest whole. An
// album of more shows its first so many in its slideshow, and says so. A
// variable for tests.
var maxSlides = 20000

// views are photos as an album's page shows them.
func views(photos []store.Shown) []photoView {
	out := make([]photoView, len(photos))
	for i, p := range photos {
		out[i] = view(p, i+1, len(photos))
	}
	return out
}

func (s *Server) album(w http.ResponseWriter, r *http.Request) {
	a, photos, ok := s.published(w, r)
	if !ok {
		return
	}
	s.render(w, http.StatusOK, "album", map[string]any{
		"ID": a.ID, "Title": a.Title, "Count": count(len(photos)), "Photos": views(photos),
	})
}

// grid is an album's grid's stylesheet: a rule for each tile, which grows
// in proportion to its photo's width to its height, so that a row fills the
// width at one height whatever its photos' shapes (shoebox.css), and at most
// to twice its share of a row, the most its srcset's sizes ask for (a tile
// left alone on a row by a panorama after it would grow to the whole row's
// width, and be drawn soft). Each rule is the tile's by its id, which a
// browser matches at once, not by its place among the album's thousands. A
// stylesheet, not style attributes, which the policy refuses.
func (s *Server) grid(w http.ResponseWriter, r *http.Request) {
	_, photos, ok := s.published(w, r)
	if !ok {
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, ".grid{--row:%drem}\n", rowRem)
	for i, p := range photos {
		size := served(p)
		ratio := float64(size.Width) / float64(size.Height)
		fmt.Fprintf(&b, "#t%d{flex-grow:%.4f;flex-basis:calc(%.4f * var(--row));max-width:calc(%.4f * var(--row))}\n", i+1, ratio, ratio, 2*ratio)
	}
	s.serve(w, r, "text/css; charset=utf-8", []byte(b.String()))
}

// serve answers r with data, of the type typ, revalidated by its ETag each
// time it is asked for again: made anew, but sent only if it changed.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, typ string, data []byte) {
	sum := sha256.Sum256(data)
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// placed is the photo named by the request's {photo} in the album named by
// its {album}, and its place there, if the album is published and holds it;
// ok is false, and the request answered, if not. By its place, not by
// reading the album.
func (s *Server) placed(w http.ResponseWriter, r *http.Request) (store.Album, store.Place, bool) {
	a, err := s.st.Album(r.Context(), r.PathValue("album"))
	if errors.Is(err, store.ErrNotFound) || err == nil && !a.Published {
		s.notFound(w, r)
		return store.Album{}, store.Place{}, false
	}
	if err != nil {
		s.failed(w, r, err)
		return store.Album{}, store.Place{}, false
	}
	pl, err := s.st.PhotoIn(r.Context(), a.ID, r.PathValue("photo"))
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return store.Album{}, store.Place{}, false
	}
	if err != nil {
		s.failed(w, r, err)
		return store.Album{}, store.Place{}, false
	}
	return a, pl, true
}

// photoCSS is a photo's page's stylesheet: its photo's width, as wide as
// the page allows, as the photo is (never drawn larger than it is), or as
// the window's height allows for its shape, whichever is least, its height
// following from its shape (shoebox.css). So its box has its size before it
// arrives, and fits it at any window's shape: a narrow window narrows it,
// and its height with it. A stylesheet, as the policy refuses style
// attributes. svh where it is known: the window's height with a phone's
// toolbars shown.
func (s *Server) photoCSS(w http.ResponseWriter, r *http.Request) {
	_, pl, ok := s.placed(w, r)
	if !ok {
		return
	}
	size := served(pl.Photo)
	ratio := float64(size.Width) / float64(size.Height)
	var b strings.Builder
	for _, vh := range []string{"vh", "svh"} {
		fmt.Fprintf(&b, ".photo img{width:min(100%%, %dpx, calc((100%s - 10rem) * %.4f))}\n", size.Width, vh, ratio)
	}
	s.serve(w, r, "text/css; charset=utf-8", []byte(b.String()))
}

func (s *Server) photo(w http.ResponseWriter, r *http.Request) {
	a, pl, ok := s.placed(w, r)
	if !ok {
		return
	}
	v := view(pl.Photo, pl.Position, pl.Total)
	// Previous and Next are "" at either end, which the page takes for none.
	s.render(w, http.StatusOK, "photo", map[string]any{
		"Title": v.Name() + " · " + a.Title, "Album": a,
		"Photo": v, "Position": pl.Position, "Total": pl.Total,
		"Previous": pl.Previous, "Next": pl.Next,
	})
}

func (s *Server) slideshow(w http.ResponseWriter, r *http.Request) {
	a, photos, ok := s.published(w, r)
	if !ok {
		return
	}
	vs := views(photos)
	data := map[string]any{"ID": a.ID, "Title": "Slideshow · " + a.Title, "Album": a.Title, "Photos": vs}
	if len(vs) > maxSlides {
		data["Photos"], data["Of"] = vs[:maxSlides], fmt.Sprintf("The first %d of the album's %d photos.", maxSlides, len(vs))
	}
	s.render(w, http.StatusOK, "slideshow", data)
}

// manifest is an album's slides, as Clack reads them (clack-manifest/1,
// Clack's docs/manifest.md): each photo's renditions, its size, its
// placeholder and its label, which Clack shows as its caption; and nothing
// of where, when or with what it was taken, nor its keywords.
func (s *Server) manifest(w http.ResponseWriter, r *http.Request) {
	a, photos, ok := s.published(w, r)
	if !ok {
		return
	}
	type source struct {
		URL    string `json:"url"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Type   string `json:"type"`
	}
	type placeholder struct {
		ThumbHash string `json:"thumbhash"`
	}
	type description struct {
		Title string `json:"title"`
	}
	type slide struct {
		ID          string       `json:"id"`
		Alt         string       `json:"alt"`
		Width       int          `json:"width"`
		Height      int          `json:"height"`
		Sources     []source     `json:"sources"`
		Page        string       `json:"page"`
		Placeholder *placeholder `json:"placeholder,omitempty"`
		Description *description `json:"description,omitempty"`
	}
	m := struct {
		Format string  `json:"format"`
		Title  string  `json:"title"`
		Lang   string  `json:"lang"`
		Slides []slide `json:"slides"`
	}{Format: "clack-manifest/1", Title: a.Title, Lang: "en", Slides: []slide{}}
	for i, p := range photos[:min(len(photos), maxSlides)] {
		v := view(p, i+1, len(photos))
		sl := slide{ID: p.ID, Alt: v.Alt, Width: v.Width, Height: v.Height, Page: "/albums/" + a.ID + "/photos/" + p.ID}
		for _, rd := range renditions(p) {
			sl.Sources = append(sl.Sources, source{mediaURL(p.ID, rd.Width, rd.Height), rd.Width, rd.Height, "image/jpeg"})
		}
		if len(p.ThumbHash) > 0 {
			sl.Placeholder = &placeholder{base64.StdEncoding.EncodeToString(p.ThumbHash)}
		}
		if v.Label != "" {
			sl.Description = &description{manifestTitle(v.Label)}
		}
		m.Slides = append(m.Slides, sl)
	}
	// Not escaping <, > and &, which a manifest has no need of (it is not
	// HTML), and which would make a title of them six times its length.
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		s.failed(w, r, err)
		return
	}
	s.serve(w, r, "application/json", b.Bytes())
}

// media serves a photo's rendition, if the photo is in a published album:
// by its id and the file name of one of its renditions, nothing else. Its
// files never change once made (a photo made again has a new id), so they
// are cached for good.
func (s *Server) media(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, file := r.PathValue("photo"), r.PathValue("file")
	p, err := s.st.Photo(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return
	}
	if err != nil {
		s.failed(w, r, err)
		return
	}
	ok, err := s.st.PhotoPublished(ctx, id)
	if err != nil {
		s.failed(w, r, err)
		return
	}
	i := slices.IndexFunc(p.Renditions, func(rd store.Size) bool { return library.Name(rd.Width, rd.Height) == file })
	if !ok || i < 0 {
		s.notFound(w, r)
		return
	}
	rd := p.Renditions[i]
	f, err := s.lib.Open(id, rd.Width, rd.Height)
	if err != nil {
		s.failed(w, r, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	// Cached for good, as public images are (docs/plan.md, Access): an album
	// unpublished is no longer served, but what a browser has kept of it, it
	// keeps (album -unpublish says so).
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, "", time.Time{}, f)
}

// asset serves a file of Shoebox's own (Static, and Clack), revalidated by
// its ETag each time, so that a new build is seen at once.
func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.static[r.URL.Path]
	if !ok {
		s.notFound(w, r)
		return
	}
	w.Header().Set("Content-Type", a.typ)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", a.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(a.data))
}

// Run serves srv on ln until ctx is done, then shuts it down, letting
// requests under way finish for a few seconds (grace), then closing what is
// left; and returns only when no handler is running, so that what they use
// (the store, the library) can be closed after it.
func Run(ctx context.Context, srv *http.Server, ln net.Listener) error {
	var h handlers
	h.next = srv.Handler
	if h.next == nil {
		h.next = http.DefaultServeMux
	}
	srv.Handler = &h
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		// The listener failed of itself: its connections are closed too, as
		// a handler writing to one no one reads from would hold stop for
		// ever (there is no write timeout).
		srv.Close()
		h.stop()
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	// Its time up -- a connection open with no request on it, as a
	// browser keeps one, counts as busy until then -- what is left is
	// closed: stopping when asked to is no failure. Close does not wait for
	// handlers still running; stop does.
	if srv.Shutdown(shut) != nil {
		srv.Close()
	}
	h.stop()
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handlers counts the handlers running, so that Run can wait for them.
// Not a sync.WaitGroup: one may begin just as the server stops, and a
// WaitGroup's Wait may not begin while it might.
type handlers struct {
	next    http.Handler
	mu      sync.Mutex
	idle    *sync.Cond
	running int
	stopped bool
}

func (h *handlers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.stopped {
		h.mu.Unlock()
		setHeaders(w.Header())
		http.Error(w, "Shoebox is stopping.", http.StatusServiceUnavailable)
		return
	}
	h.running++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.running--; h.running == 0 && h.idle != nil {
			h.idle.Broadcast()
		}
		h.mu.Unlock()
	}()
	h.next.ServeHTTP(w, r)
}

// stop refuses handlers from now on, and waits for those running.
func (h *handlers) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
	if h.idle == nil {
		h.idle = sync.NewCond(&h.mu)
	}
	for h.running > 0 {
		h.idle.Wait()
	}
}

// grace is how long requests under way have to finish as the server stops.
// A variable for tests.
var grace = 5 * time.Second
