# Dependencies

Each entry says what it is for, why it is not ours, who maintains it, its licence, and how the
copy we use is checked. A change to any of them — a new entry, a version, a pin — is reviewed
as code (`docs/plan.md`, "Reviews"). Runtime dependencies, which the `shoebox` binary links,
are kept apart from the tools' (`docs/plan.md`, "Dependencies").

## The server (`go.mod`)

| module | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `go.mod` | building the server | — | the Go team | BSD-3-Clause | the Go checksum database |
| `modernc.org/sqlite` v1.62.0 | the database (`internal/store`): SQLite, through `database/sql` | a database is not ours to write (docs/plan.md, "Decision 3"). Chosen over `mattn/go-sqlite3` (cgo: a C toolchain to build, and no plain cross-compiling, where all else here is pure Go) and `ncruces/go-sqlite3` (SQLite run as WebAssembly: sandboxed, but fewer users), as the plan recommends; still to be settled by a benchmark and a look at each project's health (phase 2). SQLite's own C, translated to Go by machine: what runs is SQLite's code, among the best-tested there is, but its translation is one principal maintainer's work, and very large | Jan Mercl; SQLite by its authors | BSD-3-Clause; SQLite public domain (`NOTICE`) | `go.sum`. v1.62.0, not the newest (v1.64.0, out the day this was added): a release some weeks old has had others run it first. It is reached only through `database/sql`, so trying another driver is a change of import and DSN |
| `modernc.org/libc` v1.80.1 | the C library the translated SQLite calls | the driver's | Jan Mercl | BSD-3-Clause, with the notices of Go, musl, go-netdb and nixpkgs it follows (`NOTICE`) | `go.sum` |
| `modernc.org/mathutil`, `modernc.org/memory` | libc's | the driver's | Jan Mercl | BSD-3-Clause (`NOTICE`) | `go.sum` |
| `github.com/dustin/go-humanize`, `github.com/google/uuid`, `github.com/remyoudompheng/bigfft`, and on macOS and Windows `github.com/mattn/go-isatty` and `github.com/ncruces/go-strftime` | libc's and mathutil's | the driver's | their authors | MIT, BSD-3-Clause, BSD-3-Clause, MIT, MIT (`NOTICE`) | `go.sum` |
| `golang.org/x/sys` | libc's and memory's system calls | the driver's | the Go team | BSD-3-Clause (`NOTICE`) | `go.sum` |
| `golang.org/x/text` v0.44.0 (`collate`, `language`, `unicode/norm`) | a photo's title and caption told alike however their accents are written (`internal/text`: `norm`, which `collate` needs anyway); albums ordered by title as Unicode orders text (`internal/store`): Å with A, Æ as "ae", letters before their case | Unicode's collation algorithm and CLDR's tables are large, and the standard library has neither; SQLite orders by code point past ASCII. CLDR's root order, not a language's, and numbers by their value: decided with the user, 2026-12-04. Its tables are of Unicode 6.2 and CLDR 23 (2013): what Unicode has added since, most emoji among it, it ranks by code point after every letter, while what Unicode had it ranks before, so emoji, wherever they are in a title, are compared as one symbol it knows (before digits and letters), told by Unicode's own data (below), less the seven pictographs shown as text and drawn as Latin letters, which it already ranks with them (ℹ, Ⓜ, ™, 🅰), unless an emoji is asked for; the few letters, symbols and currency signs added since that are not emoji are ranked after every letter | the Go team | BSD-3-Clause, and its PATENTS grant (`NOTICE`) | `go.sum`. v0.44.0, some weeks old when added |

The modules the driver's and x/text's own `go.mod` files require besides these (their
tests', their code generators': x/text's raised `golang.org/x/sync` to v0.25.0 when it was
added) are in the module graph, and `go mod verify` checks them, but no package of theirs is
built into `shoebox`: `go list -deps ./cmd/shoebox` shows what is, for each `GOOS`.

## Code that follows another's

| what | for | follows | licence | kept in step by |
|---|---|---|---|---|
| `internal/thumbhash`, the ThumbHash encoder and decoder, built into the binary | each photo's placeholder, made at import | ThumbHash's reference implementation (Evan Wallace), the format's only definition; a copy of Clack's `tools/internal/thumbhash`, ours | ours, Apache-2.0; it carries the reference implementation's MIT notice (`NOTICE`) | `testdata/thumbhash.json`, a copy of Clack's shared fixture, which its tests must reproduce byte for byte: so what Shoebox makes is what Clack's decoder is tested on. The gates (`thumbhash`) hold the code, past its package comment, and the fixture to Clack's at the pinned commit, so a pin moved to a Clack whose encoder changed fails until they are copied again |

## Data

| what | for | from | licence | checked by |
|---|---|---|---|---|
| `internal/emoji/emoji-data.txt`, Unicode 17.0's emoji data, embedded in the binary | which characters are emoji (`Extended_Pictographic`), and which of them are shown as emoji by default (`Emoji_Presentation`; the others are shown as text), so that album titles with emoji sort together (`internal/store`): neither x/text nor Go's `unicode` has either property, and a guess by blocks of code points was wrong both ways (decided with the user, 2026-12-04) | `https://www.unicode.org/Public/17.0.0/ucd/emoji/emoji-data.txt`, as published (Unicode, Inc.) | Unicode License V3 (`NOTICE`) | its SHA-256, `2cb2bb9455cda83e8481541ecf5b6dfda66a3bb89efa3fa7c5297eccf607b72b`, held by `internal/emoji`'s test, which fails on any other copy. A newer Unicode's file is taken by replacing it and that sum together |

## Served to the browser

| what | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Clack (`web/clack/`), built at the commit named in `web/clack/PIN` by `go run ./tools/dev clack <commit>` | slideshows, and later the album index | it is ours: `github.com/wisborg/clack` | us | Apache-2.0; it carries the MIT notice of the ThumbHash reference implementation it follows (`NOTICE`) | the gates: each file's SHA-256 against the pin, and the pinned commit built again and compared, from Clack's repository beside Shoebox or the one named with `-clack`; every object of the commit is hashed against its SHA-1 id as it is read (as strong as those ids: git's own SHA-1 collision detection is not repeated) |

## The tools (`tools/go.mod`)

| module | for | why not ours | maintained by | licence | checked by |
|---|---|---|---|---|---|
| Go toolchain, pinned by `toolchain` in `tools/go.mod` | building and running the tools | — | the Go team | BSD-3-Clause | the Go checksum database |
| `golang.org/x/vuln` (govulncheck), as a `tool` | the vulnerability gate | — | the Go team | BSD-3-Clause | `go.sum` |
| `golang.org/x/mod`, `x/sync`, `x/sys`, `x/telemetry`, `x/tools` | govulncheck's own | — | the Go team | BSD-3-Clause | `go.sum` |
| `github.com/google/go-cmp`, `go-cmdtest`, `renameio` | sums only, for the tests of `x/tools` packages govulncheck uses: `go mod tidy` records them, and nothing here builds them | — | Google | BSD-3-Clause, Apache-2.0, Apache-2.0 | `go.sum` |
| `golang.org/x/tools/go/expect`, `golang.org/x/tools/go/packages/packagestest` | sums only, likewise: modules split out of `x/tools`, now deprecated | — | the Go team | BSD-3-Clause | `go.sum` |

Go's telemetry (`x/telemetry`) counts in files on this machine: its mode is "local" by
default (`go telemetry` shows it), so each gates run adds to counters under the user's
configuration directory — the go command's own, for every `go vet`, `go test` and `go mod` the
gates run, and govulncheck's, of how it was run and, should it crash, where. Nothing leaves the
machine unless telemetry is turned on (`go telemetry on`); `go telemetry off` stops the
counting too. The counters hold program names, versions, flags and stack locations, nothing of
Shoebox or of any photo.

## Run by the tools, from Clack

`go run ./tools/dev clack` builds Clack at a commit, in Clack's own module, and so fetches and
runs what Clack's build uses: `github.com/evanw/esbuild` (MIT, Evan Wallace), checked by Clack's
`go.sum`. Its record is Clack's `DEPENDENCIES.md`. Nothing of it reaches Shoebox but the
built files, pinned by hash.

## Programs used from the system

Called by the tools, and by the server's import (`sips`).

| program | for | maintained by | licence | checked by |
|---|---|---|---|---|
| sips (macOS's, at `/usr/bin/sips`) | `shoebox import` on a Mac: decoding into a PNG, converted to macOS's Display P3 profile where its own is not one Go reads by, every photo whose colour or coding Go cannot read itself -- a HEIC; a JPEG or PNG Go cannot decode, damaged outside its image data (a stray marker in a JPEG's header, a PNG chunk failing its CRC) or coded as it does not take -- one whose image data is damaged or cut short, and a HEIC cut short, are refused (Go decodes a JPEG's or PNG's image data first wherever it can, whatever is to be done with its colour, and of a PNG damaged outside its image checks that its image chunks inflate to every row; a JPEG it cannot decode must end after its image data; one lacking only its end -- a JPEG of one scan its end-of-image marker, a PNG its IEND -- is taken), as sips fills what it cannot read with grey or black, and says nothing; whatever sips gives back as nothing but black is refused too; a PNG whose cICP is of high dynamic range (PQ, HLG), which sips converts -- any other cICP Go does not read is refused, as sips passes it over; a CMYK JPEG, one coded as Go does not decode (12 bits a channel, arithmetic coding, or a coding it refuses only as it decodes), or one whose segments are not as the format says; a profile of lookup tables, or that cannot be read or put together; a PNG whose gAMA or cHRM give a space Shoebox does not know (a gamma past all reason, primaries with no gamma) (`internal/media`) | Apple | part of macOS | — (the system's own). HEVC is a patent-pooled codec, and the system's decoder is licensed; writing or bundling one is not (docs/plan.md, "HEIC, and Apple Photos"). A photo sent to it for its coding alone (damaged, or coded as Go does not decode), whose colour Go reads from its own bytes, is read in that colour, with sips's pixels: sips does not keep every colour it is given. Converted, what it gives is of 8 bits a channel, whatever the source's depth (`-m` writes no more); kept as it is, of the source's depth. What it gives is read by our own PNG reader, under the same limits of pixels as any photo, and its sizes are asked for before it decodes; its PNG may be larger than a photo's file (`MaxBytes`), up to what the most pixels at 16 bits a channel come to (about 961 MB). Neither its output's profile nor Apple's Display P3 profile is served: renditions carry a profile written anew from the colour alone (`internal/icc`). Elsewhere than macOS, such photos are refused with the reason |
| git | the gofmt gate's list of files; `dev clack` reading a Clack commit (`rev-parse`, `cat-file`) | the Git project | GPL-2.0 | — (the system's own, with the user's config as usual: `safe.directory`, a global excludes file). What it gives is not trusted: the commit, its trees and their blobs are each hashed against their SHA-1 ids, and replace refs are not followed, so neither config, attributes nor a damaged or borrowed object store changes what is built; and it runs without the caller's `GIT_*` variables, which could aim it at another repository |
