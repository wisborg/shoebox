# Shoebox

A self-hosted photo album: Go, server-rendered pages, Clack for slideshows and indexes.
**`docs/plan.md` is the design this is being built to** — read it before planning or
implementing anything. Clack (`../clack`) has its own plan; this one holds what the two share:
the principles, the dependency policy and the review process.

## Building and testing

There is no Node and no npm here, deliberately. Everything goes through one Go program:

```
go run ./tools/dev gates                 # everything a branch must pass
go run ./tools/dev clack <commit>        # pin Clack, built at that commit of ../clack
go run ./tools/dev clack -verify         # build the pinned commit again, and compare
```

The gates build the pinned commit of Clack again and compare it with the pin, so they need
Clack's repository: beside Shoebox (`../clack`), or named with `-clack <dir>`. Without one
beside Shoebox the gate is skipped, and a skipped gate fails the run; a `-clack` naming one
that is not there is a failure.

Every command ends with one `dev <command>: ok|FAILED (exit N)` line and exits with that
status, so **never append your own `echo "$?"`**.

- Two modules: the server at the root (what its `go.mod` requires is what the binary links),
  and the tools in `tools/` with a `go.mod` of their own. `go.work` joins them for
  development; a release is built with `GOWORK=off`.
- The Go toolchain is pinned by `toolchain` in both `go.mod` files and `go.work`; `go` fetches
  it. Do not lower it to silence govulncheck — raise it.
- Clack is served from `web/clack/`, a build of a named commit (`web/clack/PIN`, with each
  file's SHA-256). It is never edited by hand: pin again. The gates check the hashes.
- Session output goes in the gitignored `.scratch/`.
- Shoebox itself is `go run ./cmd/shoebox` (`import`, `albums`, `album`, `serve`; `-data`,
  `./data` by default: it holds what is made of real photos). `.gitignore` refuses its
  database and its renditions wherever they are made, and `/data/` at the root whole.

## Photos and privacy

- **No real photo, and nothing with real coordinates, ever enters a commit**, a fixture, a
  test or a doc. Tests generate their images. `.gitignore` refuses every photo, video and
  sidecar format as a second line of defence; an exception is added there with a reason,
  after review.
- `shoebox-samples/` holds the user's own photos for trying things by hand. Do not open,
  view, describe or copy them, or print anything read from them (dimensions and pass/fail
  are fine; times, places, devices and captions are not).
- Where, when and with what a photo was taken is personal data. Nothing Shoebox serves gives
  any of it away by accident: not in image bytes, file names, URLs or page source. (A photo
  that fits 3840 pixels is served at its own size, which gives its pixel size away: decided
  with the user, docs/plan.md, the media pipeline's step 5.)

## Dependencies

Every dependency is in `DEPENDENCIES.md` with its reason and licence, and in `NOTICE` if
anything of it is distributed. Adding one is a decision to raise with the user first, not a
convenience. Runtime dependencies (the root `go.mod`) are held to a stricter bar than tools.
The gates (`notices`) hold `NOTICE` to the licences of every module the binary links, at the
version it links, on macOS, Linux and Windows, and `DEPENDENCIES.md`'s server table to naming
each.

## Git

Create a topic branch before the first edit; do not move `main` without the user's go-ahead;
do not push. `main` takes fast-forward merges only. Commit messages explain *why*: an
imperative subject, then paragraphs on what was wrong, what was considered and rejected, and
what a reader might otherwise mistakenly "fix".
