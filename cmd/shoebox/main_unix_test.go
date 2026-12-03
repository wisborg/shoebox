//go:build unix

package main

import (
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A named pipe given for the folder is looked at, not opened, which would
// wait for a writer for ever; and makes no Shoebox.
func TestImportOfAPipe(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := shoebox(t, "import", "-data", data, fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a folder") {
			t.Errorf("%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting on the pipe")
	}
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the data directory was made: %v", err)
	}
}

// -data ../data from a current directory reached through a link: the
// database and the photos in one place, the one the system takes it for.
func TestDataThroughALink(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "real", "sub"), 0o700)
	os.MkdirAll(filepath.Join(root, "home"), 0o700)
	link := filepath.Join(root, "home", "link")
	if err := os.Symlink(filepath.Join(root, "real", "sub"), link); err != nil {
		t.Skip(err)
	}
	folder := filepath.Join(root, "folder")
	os.Mkdir(folder, 0o700)
	writePhoto(t, filepath.Join(folder, "p.jpg"))
	t.Chdir(link)
	t.Setenv("PWD", link)
	// The folder too, given as the system takes it from here: real/other,
	// not home/other.
	other := filepath.Join(root, "real", "other")
	os.Mkdir(other, 0o700)
	writePhoto(t, filepath.Join(other, "q.jpg"))
	if _, _, err := shoebox(t, "import", "-data", "../data", folder); err != nil {
		t.Fatal(err)
	}
	if _, _, err := shoebox(t, "import", "-data", "../data", "../other"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"shoebox.db", "media"} {
		if _, err := os.Stat(filepath.Join(root, "real", "data", p)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "home", "data")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("made beside the link: %v", err)
	}
}

// A stopping signal ends what shoebox does; a second SIGTERM, as a closing
// terminal's shell sends after the terminal's, is let pass rather than cut
// the stop short; and one ignored as shoebox began (nohup's SIGHUP) stays
// ignored.
func TestWatch(t *testing.T) {
	ctx, stop := watch(t.Context())
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped by SIGTERM")
	}
	time.Sleep(50 * time.Millisecond)          // what follows the first done
	syscall.Kill(os.Getpid(), syscall.SIGTERM) // were it not caught, this test would end here
	time.Sleep(100 * time.Millisecond)
	stop()

	signal.Ignore(syscall.SIGHUP)
	defer signal.Reset(syscall.SIGHUP)
	ctx, stop = watch(t.Context())
	defer stop()
	syscall.Kill(os.Getpid(), syscall.SIGHUP)
	select {
	case <-ctx.Done():
		t.Error("an ignored SIGHUP was taken")
	case <-time.After(200 * time.Millisecond):
	}
	if !signal.Ignored(syscall.SIGHUP) {
		t.Error("SIGHUP no longer ignored")
	}
}
