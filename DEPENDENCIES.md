# Dependencies

Each entry says what it is for, why it is not ours, who maintains it, its licence, and how the
copy we use is checked. A change to any of them — a new entry, a version, a pin — is reviewed
as code (`docs/plan.md`, "Reviews"). Runtime dependencies, which the `shoebox` binary links,
are kept apart from the tools' (`docs/plan.md`, "Dependencies").

## The server (`go.mod`)

| module | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `go.mod` | building the server | — | the Go team | BSD-3-Clause | the Go checksum database |

Nothing else yet.

## Served to the browser

| what | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Clack (`web/clack/`), built at the commit named in `web/clack/PIN` by `go run ./tools/dev clack <commit>` | slideshows, and later the album index | it is ours: `github.com/wisborg/clack` | us | Apache-2.0; it carries the MIT notice of the ThumbHash reference implementation it follows (`NOTICE`) | the gates: each file's SHA-256 against the pin, and the pinned commit built again and compared, where Clack is checked out beside Shoebox |

## The tools (`tools/go.mod`)

| module | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `tools/go.mod` | building and running the tools | — | the Go team | BSD-3-Clause | the Go checksum database |
| `golang.org/x/vuln` (govulncheck), as a `tool` | the vulnerability gate | — | the Go team | BSD-3-Clause | `go.sum` |
| `golang.org/x/mod`, `x/sync`, `x/sys`, `x/telemetry`, `x/tools` | govulncheck's own | — | the Go team | BSD-3-Clause | `go.sum` |
| `github.com/google/go-cmp`, `go-cmdtest`, `renameio` | sums only, for the tests of `x/tools` packages govulncheck uses: `go mod tidy` records them, and nothing here builds them | — | Google | BSD-3-Clause, Apache-2.0, Apache-2.0 | `go.sum` |
| `golang.org/x/tools/go/expect`, `golang.org/x/tools/go/packages/packagestest` | sums only, likewise: modules split out of `x/tools`, now deprecated | — | the Go team | BSD-3-Clause | `go.sum` |

`x/telemetry`, through govulncheck, counts its own use in files on this machine: Go's telemetry
mode is "local" by default, so each gates run adds to a counter under the user's configuration
directory (`go telemetry` shows the mode). Nothing leaves the machine unless it is turned on
(`go telemetry on`); `go telemetry off` stops the counting too. The counters hold program
names and versions, nothing of Shoebox or of any photo.

## Run by the tools, from Clack

`go run ./tools/dev clack` builds Clack at a commit, in Clack's own module, and so fetches and
runs what Clack's build uses: `github.com/evanw/esbuild` (MIT, Evan Wallace), checked by Clack's
`go.sum`. Its record is Clack's `DEPENDENCIES.md`. Nothing of it reaches Shoebox but the
built files, pinned by hash.

## Programs used from the system

| program | for | maintained by | licence | checked by |
|---|---|---|---|---|
| git | the gofmt gate's list of files; `dev clack` reading a Clack commit (`rev-parse`, `ls-tree`, `cat-file`) | the Git project | GPL-2.0 | — (the system's own; run without the caller's `GIT_*` variables, and reading blobs raw, so no config or attribute changes what is built) |
