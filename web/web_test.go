package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"strings"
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

// What is embedded is exactly what the pin names, with the hashes it
// gives: the embed list here and the tools' list of pinned files cannot
// drift apart unnoticed. (The pin's own form is the tools' to check, in
// the gates; this reads only its hash lines.)
func TestTheEmbeddedFilesAreThePinnedOnes(t *testing.T) {
	pin, err := os.ReadFile("clack/PIN")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(string(pin), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == "sha256" {
			if want[f[2]] != "" {
				t.Fatalf("PIN names %s twice", f[2])
			}
			want[f[2]] = f[1]
		}
	}
	embedded, err := fs.ReadDir(Clack, "clack")
	if err != nil {
		t.Fatal(err)
	}
	if len(embedded) != len(want) {
		t.Errorf("%d files embedded, %d pinned", len(embedded), len(want))
	}
	for _, e := range embedded {
		data, err := fs.ReadFile(Clack, "clack/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != want[e.Name()] {
			t.Errorf("%s embedded with SHA-256 %s; the pin says %q", e.Name(), got, want[e.Name()])
		}
	}
}
