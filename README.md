# Shoebox

A self-hosted photo album: albums within albums, photo indexes and slideshows, users and
groups, passkey and password sign-in, and four kinds of album visibility — public, unlisted,
password-protected, and restricted to chosen users and groups.

Photo metadata — where and when a photo was taken, and with what — is stripped from every image
Shoebox serves and kept beside it, so who may see it is a setting rather than an accident.

Named after where most people's photos actually lived for decades. Its slideshows are
[Clack](https://github.com/wisborg/clack).

## Status

Being built: a first version that imports folders of photos and serves them on your own
machine is under way. **[docs/plan.md](docs/plan.md) is the design this is being built to**,
with the reasoning behind each decision and the alternatives that were rejected.

## Trying it

Importing a folder of photos, JPEG, PNG or HEIC (HEIC on a Mac, which decodes it), as an
album, into `./data`:

```
go run ./cmd/shoebox import ~/Pictures/Rome
go run ./cmd/shoebox albums
go run ./cmd/shoebox album -title "Rome, 2019" -publish <album>
go run ./cmd/shoebox serve
```

`serve` shows the published albums at http://127.0.0.1:8080/: each album's photos, each
photo's own page, and a slideshow. It serves this machine alone (a loopback address) until
Shoebox has accounts.

An album is imported unpublished, titled after its folder: a folder's name can say more than
its owner meant to show, so look at the title before publishing. Importing the folder again
adds what is new and makes nothing twice.

What each photo's file says of it -- when, where and with what it was taken, its caption and
keywords -- is kept in the database, with the `.xmp` file beside it if there is one (`IMG_1.xmp`
for `IMG_1.HEIC`, as Photos exports one). None of it is shown yet. For photos imported before
Shoebox kept it, import their folder again.

**Shoebox is not a backup.** It keeps what it makes of each photo, not the photo's file: keep
the originals where they are.

## Licence

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
