-- The first version's tables: albums of photos, each imported from a folder,
-- and what each photo was made into. Kept to SQL that PostgreSQL takes too,
-- but for BLOB (BYTEA there), so that its migrations are a translation, not a
-- redesign (docs/plan.md, "Decision 3").

-- An album. Its id is opaque and random, and is what its URLs carry. source
-- is the folder it was imported from, by which importing the folder again
-- finds it: it is never served, as a folder's name can say more than its
-- owner meant to show, and its path more again. An album is imported
-- unpublished, and shown to no one until it is published, so that its title
-- (its folder's name, at first) is reviewed before anyone sees it.
CREATE TABLE albums (
	id        TEXT PRIMARY KEY,
	title     TEXT NOT NULL,
	source    TEXT UNIQUE,
	published INTEGER NOT NULL DEFAULT 0 CHECK (published IN (0, 1))
);

-- A photo: what Shoebox keeps of it (media.Result). pixel_hash is of its
-- pixels as decoded, so that the same photo from two files is one photo.
-- profile is the colour profile its renditions carry, written anew; NULL for
-- sRGB. as_stored is whether that profile describes the photo's values as its
-- file stores them (media.Result.AsStored): what the stripper will need.
CREATE TABLE photos (
	id         TEXT PRIMARY KEY,
	width      INTEGER NOT NULL CHECK (width > 0),
	height     INTEGER NOT NULL CHECK (height > 0),
	pixel_hash TEXT NOT NULL UNIQUE,
	thumbhash  BLOB NOT NULL,
	space      TEXT NOT NULL,
	profile    BLOB,
	as_stored  INTEGER NOT NULL CHECK (as_stored IN (0, 1))
);

-- A photo's renditions, by their sizes: each is a file in the photo's
-- directory, named by its longer side (library.Name).
CREATE TABLE renditions (
	photo_id TEXT NOT NULL REFERENCES photos (id) ON DELETE CASCADE,
	width    INTEGER NOT NULL CHECK (width > 0),
	height   INTEGER NOT NULL CHECK (height > 0),
	PRIMARY KEY (photo_id, width, height)
);

-- The files a photo was imported from, by the SHA-256 of their bytes: a file
-- imported again is known without being decoded. Neither a file's name nor
-- its path is kept, as either can say when or where a photo was taken.
CREATE TABLE sources (
	file_hash TEXT PRIMARY KEY,
	photo_id  TEXT NOT NULL REFERENCES photos (id) ON DELETE CASCADE
);

-- A photo's files, for deleting it.
CREATE INDEX sources_photo ON sources (photo_id);

-- Which photos an album holds, in order. A photo may be in several albums.
CREATE TABLE album_photos (
	album_id TEXT NOT NULL REFERENCES albums (id) ON DELETE CASCADE,
	photo_id TEXT NOT NULL REFERENCES photos (id) ON DELETE CASCADE,
	position INTEGER NOT NULL,
	PRIMARY KEY (album_id, photo_id),
	UNIQUE (album_id, position)
);

-- A photo's albums, for the photo's own page and for deleting it.
CREATE INDEX album_photos_photo ON album_photos (photo_id);
