package web

import (
	"bytes"
	"io/fs"
	"testing"
)

// The pinned build is what is embedded, and it carries Clack's own
// licence line and the notices of what it follows, as served.
func TestClackIsEmbeddedWithItsNotices(t *testing.T) {
	js, err := fs.ReadFile(Clack, "clack/clack.min.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/*! Clack | Apache-2.0 | https://github.com/wisborg/clack */", "Copyright (c) 2023 Evan Wallace"} {
		if !bytes.Contains(js, []byte(want)) {
			t.Errorf("clack.min.js lacks %q", want)
		}
	}
	if _, err := fs.Stat(Clack, "clack/clack.min.js.map"); err != nil {
		t.Error(err)
	}
}
