-- What a photo's files say of it: the metadata each holds, as it holds it,
-- so that what is shown can be chosen again when Shoebox learns to choose
-- better, without the files (docs/plan.md, "The media pipeline", step 2).
-- None of it is ever served as it is: it says where, when and with what a
-- photo was taken, and EXIF can hold a camera's serial number and a picture
-- of the photo before it was cropped.

-- Which gathering of its file's own metadata a source's is (metadata.Version);
-- 0 for none yet, as of every file imported before this.
ALTER TABLE sources ADD COLUMN metadata_version INTEGER NOT NULL DEFAULT 0 CHECK (metadata_version >= 0);

-- A file's own metadata, in blocks as it holds them: a JPEG's segments, a
-- PNG's chunks, a HEIC's items. Every one it may be in is kept, whether or
-- not Shoebox can read it yet, as what is not kept is lost with the file.
-- kind is which it is (metadata.Block), and n its place among all the
-- file has, by which some are read together. By file, not by photo: two files
-- of the same pixels may say different things of them.
CREATE TABLE metadata (
	file_hash TEXT NOT NULL REFERENCES sources (file_hash) ON DELETE CASCADE,
	n         INTEGER NOT NULL CHECK (n >= 0),
	kind      TEXT NOT NULL CHECK (kind <> ''),
	data      BLOB NOT NULL,
	PRIMARY KEY (file_hash, n)
);

-- The XMP files beside a file (its sidecars), which are not of its bytes,
-- and may change while they do not. One for each place one was found, as the
-- same bytes may be in two folders, or twice in one, each with a sidecar of
-- its own: kept as one, each would take the other's place at every import.
-- place is a hash of its path, not the path (sources). changed orders a
-- file's sidecars by when each was last new or other than before: the
-- highest is the latest.
CREATE TABLE sidecars (
	file_hash TEXT NOT NULL REFERENCES sources (file_hash) ON DELETE CASCADE,
	place     TEXT NOT NULL,
	changed   INTEGER NOT NULL,
	data      BLOB NOT NULL,
	PRIMARY KEY (file_hash, place),
	UNIQUE (file_hash, changed)
);
