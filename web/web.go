// Package web holds what Shoebox serves besides photos: its pages'
// templates and stylesheet, and Clack, pinned at a commit (clack/PIN,
// written by `go run ./tools/dev clack <commit>`).
package web

import "embed"

// Clack is the pinned build of Clack: clack.min.js and its source map.
//
//go:embed clack/clack.min.js clack/clack.min.js.map
var Clack embed.FS

// Templates are the pages' templates: layout.html, which every page is
// set in, and a file of each page's own.
//
//go:embed templates/*.html
var Templates embed.FS

// Static is Shoebox's own stylesheet.
//
//go:embed static/shoebox.css
var Static embed.FS
