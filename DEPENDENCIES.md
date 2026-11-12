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

| module | for | why not ours | maintained by | licence |
|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `tools/go.mod` | building and running the tools | — | the Go team | BSD-3-Clause |
| `golang.org/x/vuln` (govulncheck), as a `tool` | the vulnerability gate | — | the Go team | BSD-3-Clause |

govulncheck brings `golang.org/x/mod`, `x/sync`, `x/sys`, `x/telemetry` and `x/tools`, all
from the Go team. `x/telemetry` records nothing unless Go telemetry is turned on (`go
telemetry on`); it is off by default. All are checked by the Go checksum database through
`go.sum`.
