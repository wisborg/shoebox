//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

// A stopping signal ends what shoebox does, and a second SIGHUP -- as a
// closing terminal's shell sends after the terminal's -- is let pass rather
// than cut the stop short. The test watches SIGHUP itself too, to know when
// each has arrived; were watch to give SIGHUP back to the system after the
// first, as it does Ctrl-C and SIGTERM, that would undo the test's too
// (signal.Reset), and the second would end the test binary.
func TestWatch(t *testing.T) {
	seen := make(chan os.Signal, 4)
	signal.Notify(seen, syscall.SIGHUP)
	defer signal.Stop(seen)
	ctx, stop := watch(t.Context())
	defer stop()
	arrived := func() {
		t.Helper()
		select {
		case <-seen:
		case <-time.After(5 * time.Second):
			t.Fatal("SIGHUP did not arrive")
		}
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	arrived()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped by SIGHUP")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	arrived()
	stop()
	stop() // twice: no harm
}

// Under nohup, which starts shoebox with SIGHUP ignored, SIGHUP stays
// ignored: run in a process of its own, started by nohup, as that is the
// case, and an ignored signal cannot be had back in the process that
// ignored it.
func TestWatchUnderNohup(t *testing.T) {
	if os.Getenv("SHOEBOX_WATCH_NOHUP") == "1" {
		if !signal.Ignored(syscall.SIGHUP) {
			fmt.Println("SIGHUP not ignored at start")
			return
		}
		ctx, stop := watch(context.Background())
		defer stop()
		syscall.Kill(os.Getpid(), syscall.SIGHUP)
		select {
		case <-ctx.Done():
			fmt.Println("stopped by an ignored SIGHUP")
		case <-time.After(300 * time.Millisecond):
			if signal.Ignored(syscall.SIGHUP) {
				fmt.Println("still ignored")
			}
		}
		return
	}
	nohup, err := exec.LookPath("nohup")
	if err != nil {
		t.Skip(err)
	}
	cmd := exec.Command(nohup, os.Args[0], "-test.run=^TestWatchUnderNohup$")
	cmd.Env = append(os.Environ(), "SHOEBOX_WATCH_NOHUP=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "still ignored") {
		t.Errorf("%v:\n%s", err, out)
	}
}
