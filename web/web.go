// Package web holds what Shoebox serves besides photos: Clack, pinned at a
// commit (clack/PIN, written by `go run ./tools/dev clack <commit>`).
package web

import "embed"

// Clack is the pinned build of Clack: clack.min.js and its source map.
//
//go:embed clack/clack.min.js clack/clack.min.js.map
var Clack embed.FS
