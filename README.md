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
its owner meant to show, so look at the title before publishing. Publishing an album shows
its photos' titles and captions too. Importing the folder again
adds what is new and makes nothing twice.

What each photo's file says of it -- when, where and with what it was taken, its caption and
keywords -- is kept in the database, with the `.xmp` file beside it if there is one (`IMG_1.xmp`
for `IMG_1.HEIC`, as Photos exports one). Of it, a photo's title and caption are shown, and
nothing else. If there is an `.xmp` file, they are taken from it alone. They are the photo's in
every album it is in: of several folders it was imported from, the one whose text changed last
gives them, and an import that changes what a published album shows says so. Photos
imported before Shoebox kept all this show none until their folder is imported again.

To change them, change them where you wrote them, export the photos over the ones you
imported, with the same settings, and import the folder again: a photo exported with other
settings, or edited, is another photo to Shoebox, and the one before stays in the album. Or set
them by hand, which stays whatever is imported, until `-reset`:

```
go run ./cmd/shoebox photo -title "Low tide" -caption "" <photo>
```

where `<photo>` is the address of its page, or its id, which
`go run ./cmd/shoebox album -photos <album>` lists for each of an album's photos, with its title
and caption, published or not; `""` is for none.

**Shoebox is not a backup.** It keeps what it makes of each photo, not the photo's file: keep
the originals where they are.

## Licence

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
