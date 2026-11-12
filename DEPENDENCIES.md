# Dependencies

Each entry says what it is for, why it is not ours, who maintains it, its licence, and how the
copy we use is checked. A change to any of them — a new entry, a version, a pin — is reviewed
as code (`docs/plan.md`, "Reviews"). Runtime dependencies, which the `shoebox` binary links,
are kept apart from the tools' (`docs/plan.md`, "Dependencies").

## The server (`go.mod`)

| module | for | why not ours | maintained by | licence |
|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `go.mod` | building the server | — | the Go team | BSD-3-Clause |

Nothing else yet.

## Served to the browser

| what | for | from | how the copy is checked |
|---|---|---|---|
| Clack (`web/clack/`) | slideshows, and later the album index | ours: `github.com/wisborg/clack`, built at the commit named in `web/clack/PIN` by `go run ./tools/dev clack <commit>` | the SHA-256 of each file is in the pin, and the gates check them. Apache-2.0; it carries the MIT notice of the ThumbHash reference implementation it follows (`NOTICE`). |

## The tools (`tools/go.mod`)

| module | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `tools/go.mod` | building and running the tools | — | the Go team | BSD-3-Clause | the Go checksum database |
| `golang.org/x/vuln` (govulncheck), as a `tool` | the vulnerability gate | — | the Go team | BSD-3-Clause | `go.sum` |
| `golang.org/x/mod`, `x/sync`, `x/sys`, `x/telemetry`, `x/tools` | govulncheck's own | — | the Go team | BSD-3-Clause | `go.sum` |
| `github.com/google/go-cmp`, `go-cmdtest`, `renameio` | sums only, for the tests of `x/tools` packages govulncheck uses: `go mod tidy` records them, and nothing here builds them | — | Google | BSD-3-Clause, Apache-2.0, Apache-2.0 | `go.sum` |
| `golang.org/x/tools/go/expect`, `golang.org/x/tools/go/packages/packagestest` | sums only, likewise: modules split out of `x/tools`, now deprecated | — | the Go team | BSD-3-Clause | `go.sum` |

`x/telemetry` records nothing unless Go telemetry is turned on (`go telemetry on`); it is off
by default.

## Run by the tools, from Clack

`go run ./tools/dev clack` builds Clack at a commit, in Clack's own module, and so fetches and
runs what Clack's build uses: `github.com/evanw/esbuild` (MIT, Evan Wallace), checked by Clack's
`go.sum`. Its record is Clack's `DEPENDENCIES.md`. Nothing of it reaches Shoebox but the
built files, pinned by hash.
