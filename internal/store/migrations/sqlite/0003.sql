-- A photo's title and caption as they are shown, '' for none: those set by
-- hand, or else those of one of its readings (package caption), kept as
-- making them reads all that is stored of its files. caption_version is
-- which way of making them made them (caption.Version), 0 for none yet.
-- set_title and set_caption are those set by hand, NULL for not set: ''
-- is one taken away by hand.
ALTER TABLE photos ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE photos ADD COLUMN caption TEXT NOT NULL DEFAULT '';
ALTER TABLE photos ADD COLUMN caption_version INTEGER NOT NULL DEFAULT 0 CHECK (caption_version >= 0);
ALTER TABLE photos ADD COLUMN set_title TEXT;
ALTER TABLE photos ADD COLUMN set_caption TEXT;

-- What each folder a photo was imported from said of it when last it was
-- imported: one reading for each, in place of the one before. folder is the
-- folder's path, hashed, as a path can say when or where a photo was taken.
-- The higher changed, the later what it says was new, among the photo's.
-- kind is where it is from, for making it again: 'sidecar', the one at place
-- beside the file; 'file', the file's own; or 'unread', nothing, as the
-- file's only sidecar, at place, could not be read. path is the
-- file's, hashed too, to tell when it is there but cannot be read, and only
-- a copy of the photo is found. A photo imported before
-- there were readings has none, and shows no text, until a folder of it is
-- imported again: which folder said what of it was not stored, nor when.
CREATE TABLE readings (
	photo_id  TEXT NOT NULL REFERENCES photos (id) ON DELETE CASCADE,
	folder    TEXT NOT NULL,
	changed   INTEGER NOT NULL,
	kind      TEXT NOT NULL CHECK (kind IN ('sidecar', 'file', 'unread')),
	file_hash TEXT NOT NULL,
	path      TEXT NOT NULL,
	place     TEXT NOT NULL,
	title     TEXT NOT NULL,
	caption   TEXT NOT NULL,
	PRIMARY KEY (photo_id, folder)
);
