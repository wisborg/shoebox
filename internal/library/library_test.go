package library

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/wisborg/shoebox/internal/media"
)

func TestNewID(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := NewID()
		if err := checkID(id); err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("%s twice", id)
		}
		seen[id] = true
	}
}

func TestCheckID(t *testing.T) {
	for _, bad := range []string{"", "abc", strings.Repeat("a", 25), strings.Repeat("a", 27), strings.Repeat("A", 26),
		strings.Repeat("a", 25) + "1", strings.Repeat("a", 25) + "8", strings.Repeat("a", 24) + "/a", "../" + strings.Repeat("a", 23)} {
		if checkID(bad) == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

func TestName(t *testing.T) {
	for _, c := range []struct {
		w, h int
		want string
	}{{320, 240, "320.jpg"}, {240, 320, "320.jpg"}, {1024, 1024, "1024.jpg"}} {
		if got := Name(c.w, c.h); got != c.want {
			t.Errorf("Name(%d, %d) = %s, want %s", c.w, c.h, got, c.want)
		}
	}
}

func open(t *testing.T) (*Library, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "media")
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, dir
}

func TestPutOpenRemove(t *testing.T) {
	l, dir := open(t)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("media: %v, %v", info, err)
	}
	id := NewID()
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("small")}, {Width: 480, Height: 640, JPEG: []byte("large")}}
	if err := l.Put(id, rs); err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		f, err := l.Open(id, r.Width, r.Height)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(f)
		f.Close()
		if string(b) != string(r.JPEG) {
			t.Errorf("%dx%d: %q", r.Width, r.Height, b)
		}
	}
	// Where the plan says: media/ab/cd/<id>/, each file its owner's alone,
	// and nothing left beside it.
	p := filepath.Join(dir, id[:2], id[2:4], id, "640.jpg")
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v, %v", p, info, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, id[:2], id[2:4])); len(entries) != 1 || entries[0].Name() != id {
		t.Errorf("beside the photo: %v", entries)
	}
	if _, err := l.Open(id, 1, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a size not made: %v", err)
	}
	if _, err := l.Open("../"+id[3:], 320, 240); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an id not made by NewID: %v", err)
	}

	if err := l.Remove(id); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Open(id, 320, 240); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after Remove: %v", err)
	}
}

// A photo whose renditions cannot all be written leaves nothing behind,
// and no directory of its own.
func TestPutFails(t *testing.T) {
	l, dir := open(t)
	id := NewID()
	// Two of one size: the second's file is there already.
	rs := []media.Rendition{{Width: 320, Height: 240, JPEG: []byte("a")}, {Width: 240, Height: 320, JPEG: []byte("b")}}
	if err := l.Put(id, rs); err == nil {
		t.Fatal("two renditions of one name were taken")
	}
	entries, err := os.ReadDir(filepath.Join(dir, id[:2], id[2:4]))
	if err != nil || len(entries) != 0 {
		t.Errorf("left: %v, %v", entries, err)
	}
	if err := l.Put("bad", rs); err == nil {
		t.Error("an id not made by NewID was taken")
	}
	if err := l.Remove("../.."); err == nil {
		t.Error("Remove took an id not made by NewID")
	}
}

// A sync that fails, before the rename or after it, leaves nothing of the
// photo behind.
func TestPutFailsToSync(t *testing.T) {
	defer func(f func(*os.Root, string) error) { syncDir = f }(syncDir)
	for _, failing := range []func(id string) string{
		func(id string) string { return path.Join(tmp, id) },
		func(id string) string { return path.Join(id[:2], id[2:4]) },
		func(id string) string { return id[:2] },
		func(string) string { return tmp },
		func(string) string { return "." },
	} {
		l, dir := open(t)
		id := NewID()
		syncDir = func(root *os.Root, name string) error {
			if name == failing(id) {
				return errors.New("no")
			}
			return nil
		}
		if err := l.Put(id, []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err == nil {
			t.Errorf("%s: a failed sync was not said", failing(id))
		}
		if entries, _ := os.ReadDir(filepath.Join(dir, id[:2], id[2:4])); len(entries) != 0 {
			t.Errorf("%s: left %v", failing(id), entries)
		}
		if entries, _ := os.ReadDir(filepath.Join(dir, tmp)); len(entries) > 1 || len(entries) == 1 && entries[0].Name() != lockName {
			t.Errorf("%s: left in %s: %v", failing(id), tmp, entries)
		}
	}
}

// locks reports whether locks can be had here, skipping the test if not.
func locks(t *testing.T) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := lockFile(f, true, true); err != nil {
		t.Skip("no locks here: swept by age alone:", err)
	}
}

// left is a directory in media/.tmp/, as a Put stopped part-way leaves
// one, made age ago.
func left(t *testing.T, dir string, age time.Duration) string {
	t.Helper()
	d := filepath.Join(dir, tmp, NewID())
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "320.jpg"), []byte("x"), 0o600)
	when := time.Now().Add(-age)
	os.Chtimes(d, when, when)
	return d
}

func there(t *testing.T, d string) bool {
	t.Helper()
	_, err := os.Stat(d)
	return err == nil
}

// What a Put stopped part-way left is removed by the next Open, if it is
// more than an hour old, and no one has the library open: not this process,
// whose Puts may be under way, nor another.
func TestOpenSweeps(t *testing.T) {
	first, dir := open(t)
	old, recent := left(t, dir, 2*stale), left(t, dir, stale/2)
	// This process has it open: nothing swept.
	second, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !there(t, old) || !there(t, recent) {
		t.Fatal("swept while this process has the library open")
	}
	if first.lock != second.lock {
		t.Error("two locks of one directory in one process")
	}
	// The lock is let go of with the last of them, not the first.
	second.Close()
	if len(holding.locks) != 1 || first.lock.opened != 1 {
		t.Errorf("after one closed: %d held, opened %d", len(holding.locks), first.lock.opened)
	}
	held := first.lock
	first.Close()
	if len(holding.locks) != 0 || held.f.Fd() != ^uintptr(0) {
		t.Errorf("after both closed: %d held, file open: %v", len(holding.locks), held.f.Fd() != ^uintptr(0))
	}
	// The lock file, however old, is not swept.
	lockPath := filepath.Join(dir, tmp, lockName)
	when := time.Now().Add(-2 * stale)
	os.Chtimes(lockPath, when, when)
	// No one has it open: the old swept, the recent kept.
	third, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	third.Close()
	if there(t, old) || !there(t, recent) {
		t.Errorf("old there: %v, recent there: %v", there(t, old), there(t, recent))
	}
	if !there(t, filepath.Join(dir, tmp, lockName)) {
		t.Error("the lock file was swept")
	}
}

// Where no lock can be had, what is old is swept by its age alone, so that
// it is not left for good.
func TestOpenSweepsWithoutLocks(t *testing.T) {
	defer func(f func(*os.File, bool, bool) error) { locking = f }(locking)
	locking = func(*os.File, bool, bool) error { return errors.ErrUnsupported }
	first, dir := open(t)
	first.Close()
	old, recent := left(t, dir, 2*stale), left(t, dir, stale/2)
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if there(t, old) || !there(t, recent) {
		t.Errorf("old there: %v, recent there: %v", there(t, old), there(t, recent))
	}
}

// A lock that fails otherwise than because another holds it (EIO on a
// network mount) is not waited on for ever: taken for none, and the sweep
// is by age alone.
func TestOpenWhenLocksFail(t *testing.T) {
	defer func(f func(*os.File, bool, bool) error) { locking = f }(locking)
	locking = func(*os.File, bool, bool) error { return syscall.EIO }
	first, dir := open(t)
	first.Close()
	old, recent := left(t, dir, 2*stale), left(t, dir, stale/2)
	done := make(chan error, 1)
	go func() {
		l, err := Open(t.Context(), dir)
		if err == nil {
			l.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting on a lock that fails")
	}
	if there(t, old) || !there(t, recent) {
		t.Errorf("old there: %v, recent there: %v", there(t, old), there(t, recent))
	}
}

// A lock file that cannot be opened: no lock, no sweep, and the library
// still opens.
func TestOpenWithoutALockFile(t *testing.T) {
	first, dir := open(t)
	first.Close()
	lockPath := filepath.Join(dir, tmp, lockName)
	os.Remove(lockPath)
	os.Mkdir(lockPath, 0o700) // a directory, which O_RDWR cannot open
	old := left(t, dir, 2*stale)
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if l.lock != nil || !there(t, old) {
		t.Errorf("lock %v, old there: %v", l.lock, there(t, old))
	}
	if err := l.Put(NewID(), []media.Rendition{{Width: 4, Height: 3, JPEG: []byte("x")}}); err != nil {
		t.Errorf("Put: %v", err)
	}
}

// Another process has the library open: nothing swept, however old.
func TestOpenSweepsNotAnothersPut(t *testing.T) {
	locks(t)
	first, dir := open(t)
	first.Close() // this process's, which would keep it from sweeping alone
	cmd := exec.Command(os.Args[0], "-test.run=^TestHoldLibrary$")
	cmd.Env = append(os.Environ(), "SHOEBOX_HOLD_LIBRARY="+dir)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "open\n" {
		t.Fatalf("the other process: %q, %v", line, err)
	}
	old := left(t, dir, 2*stale)
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if !there(t, old) {
		t.Error("another process's Put was swept")
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	// It has closed it: swept now.
	if l, err = Open(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if there(t, old) {
		t.Error("not swept once no one had it open")
	}
}

// TestHoldLibrary is the other process of TestOpenSweepsNotAnothersPut: it
// opens the library, says so, and holds it open until its input closes.
func TestHoldLibrary(t *testing.T) {
	dir := os.Getenv("SHOEBOX_HOLD_LIBRARY")
	if dir == "" {
		t.Skip("run by TestOpenSweepsNotAnothersPut")
	}
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fmt.Println("open")
	io.Copy(io.Discard, os.Stdin)
}

// While another sweeps -- holding the lock exclusively -- Open waits, and
// stops waiting when its ctx is done.
func TestOpenWaitsForAnothersSweep(t *testing.T) {
	locks(t)
	l, dir := open(t)
	l.Close()
	f, err := os.OpenFile(filepath.Join(dir, tmp, lockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := lockFile(f, true, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := Open(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("while another sweeps: %v", err)
	}
	// Its sweep done, Open goes on.
	f.Close()
	if l, err = Open(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	l.Close()
}

// media/, made, is there whatever is in it: Open makes it, and makes what it
// is in.
func TestOpenMakes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data", "media")
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("%v, %v", info, err)
	}
	// Again, there already.
	if l, err = Open(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	l.Close()
}

// Opened at once from several goroutines: one lock, shared, let go of with
// the last.
func TestOpenTogether(t *testing.T) {
	first, dir := open(t)
	first.Close()
	libs := make([]*Library, 8)
	errs := make([]error, len(libs))
	var wg sync.WaitGroup
	for i := range libs {
		wg.Go(func() { libs[i], errs[i] = Open(t.Context(), dir) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	for _, l := range libs[1:] {
		if l.lock != libs[0].lock {
			t.Fatal("two locks of one directory in one process")
		}
	}
	if libs[0].lock.opened != len(libs) {
		t.Errorf("opened %d, want %d", libs[0].lock.opened, len(libs))
	}
	for _, l := range libs {
		l.Close()
	}
	holding.Lock()
	n := len(holding.locks)
	holding.Unlock()
	if n != 0 {
		t.Errorf("%d locks held after all closed", n)
	}
}

// Busy, then failing otherwise: the wait ends, without a lock.
func TestOpenWhenTheWaitFails(t *testing.T) {
	defer func(f func(*os.File, bool, bool) error) { locking = f }(locking)
	locking = func(_ *os.File, exclusive, _ bool) error {
		if exclusive {
			return syscall.EWOULDBLOCK
		}
		return syscall.EIO
	}
	first, dir := open(t)
	first.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("still waiting: %v", err)
	}
	l.Close()
}

// holdOthers takes the lock file of the library in dir exclusively, as
// another's sweep would, and returns what lets go of it.
func holdOthers(t *testing.T, dir string) func() {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, tmp, lockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockFile(f, true, true); err != nil {
		f.Close()
		t.Fatal(err)
	}
	return func() { f.Close() }
}

// heldByAnother reports whether the lock file of the library in dir is held,
// as another process would find it: a fresh file of it cannot be locked
// exclusively.
func heldByAnother(t *testing.T, dir string) bool {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, tmp, lockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = lockFile(f, true, true)
	return busy(err)
}

// registered waits for n locks to be registered in this process.
func registered(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		holding.Lock()
		got := len(holding.locks)
		holding.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d locks registered, want %d", got, n)
		}
	}
}

// A second library of the directory in this process waits for the first
// to have its lock, rather than going on as if it had.
func TestOpenWaitsForTheFirst(t *testing.T) {
	locks(t)
	l, dir := open(t)
	l.Close()
	let := holdOthers(t, dir)
	defer let()
	opened := make(chan *Library, 2)
	open := func() {
		l, err := Open(t.Context(), dir)
		if err != nil {
			t.Error(err)
		}
		opened <- l
	}
	registered(t, 0)
	go open()
	registered(t, 1) // the first, waiting
	go open()
	select {
	case <-opened:
		t.Fatal("opened while another sweeps")
	case <-time.After(200 * time.Millisecond):
	}
	let() // the sweep done
	var libs []*Library
	for range 2 {
		if l := <-opened; l != nil {
			libs = append(libs, l)
		}
	}
	if len(libs) != 2 || libs[0].lock != libs[1].lock || libs[0].lock.opened != 2 {
		t.Errorf("not one lock, shared: %d opened", len(libs))
	}
	for _, l := range libs {
		l.Close()
	}
}

// The first gives up waiting (its ctx done): the second does not take its
// unlocked file for a lock, but takes one itself.
func TestOpenAfterTheFirstGivesUp(t *testing.T) {
	locks(t)
	l, dir := open(t)
	l.Close()
	let := holdOthers(t, dir)
	defer let()
	registered(t, 0)
	ctx, cancel := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	go func() {
		_, err := Open(ctx, dir)
		firstDone <- err
	}()
	registered(t, 1)
	second := make(chan *Library, 1)
	go func() {
		l, err := Open(t.Context(), dir)
		if err != nil {
			t.Error(err)
		}
		second <- l
	}()
	// The second waiting on the first's lock.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		holding.Lock()
		waiting := len(holding.locks) == 1 && holding.locks[0].opened == 2
		holding.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second never waited on the first")
		}
	}
	cancel()
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the first: %v", err)
	}
	let()
	l2 := <-second
	if l2 == nil {
		t.FailNow()
	}
	defer l2.Close()
	if !heldByAnother(t, dir) {
		t.Error("the second holds no lock")
	}
}

// Another holds the lock for longer than lockWait: the library goes on
// without one.
func TestOpenGoesOnWithoutTheLock(t *testing.T) {
	locks(t)
	defer func(d time.Duration) { lockWait = d }(lockWait)
	lockWait = 100 * time.Millisecond
	l, dir := open(t)
	l.Close()
	let := holdOthers(t, dir)
	defer let()
	old, recent := left(t, dir, 2*stale), left(t, dir, stale/2)
	start := time.Now()
	l, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if d := time.Since(start); d < lockWait || d > 5*time.Second {
		t.Errorf("waited %v", d)
	}
	// Gone on without the lock: swept by age alone, as where there are none.
	if there(t, old) || !there(t, recent) {
		t.Errorf("old there: %v, recent there: %v", there(t, old), there(t, recent))
	}
	if !l.lock.unlocked {
		t.Error("not marked as without its lock")
	}
	// The other done, the next library of it in this process takes the lock.
	let()
	l2, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if l2.lock != l.lock || l.lock.unlocked || !heldByAnother(t, dir) {
		t.Errorf("not locked once it could be: same %v, unlocked %v", l2.lock == l.lock, l.lock.unlocked)
	}
}

// A first that panics, as a server's handler might and recover, leaves no
// one waiting on it for ever.
func TestOpenAfterAPanic(t *testing.T) {
	defer func(f func(*os.File, bool, bool) error) { locking = f }(locking)
	first, dir := open(t)
	first.Close()
	locking = func(*os.File, bool, bool) error { panic("no") }
	func() {
		defer func() { recover() }()
		Open(t.Context(), dir)
	}()
	locking = lockFile
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	l, err := Open(ctx, dir)
	if err != nil {
		t.Fatalf("after a panic: %v", err)
	}
	l.Close()
	registered(t, 0)
}

// The step from exclusive to shared, which flock does not do as one, finds
// another took it between: waited for. Failing otherwise: the lock let go of.
func TestOpenStepsDown(t *testing.T) {
	defer func(f func(*os.File, bool, bool) error, u func(*os.File) error, b func(error) bool) {
		locking, unlocking, busying = f, u, b
	}(locking, unlocking, busying)
	// As a system with locks answers, wherever the test runs.
	busying = func(err error) bool { return errors.Is(err, syscall.EWOULDBLOCK) }
	first, dir := open(t)
	first.Close()
	for _, c := range []struct {
		name     string
		down     []error // what each shared try answers
		unlocked bool
	}{
		{"busy, then had", []error{syscall.EWOULDBLOCK, syscall.EWOULDBLOCK, nil}, false},
		{"failing", []error{syscall.EIO}, true},
	} {
		tries, unlocked := 0, false
		locking = func(_ *os.File, exclusive, _ bool) error {
			if exclusive {
				return nil
			}
			err := c.down[min(tries, len(c.down)-1)]
			tries++
			return err
		}
		unlocking = func(*os.File) error { unlocked = true; return nil }
		l, err := Open(t.Context(), dir)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		l.Close()
		if tries != len(c.down) || unlocked != c.unlocked {
			t.Errorf("%s: %d tries, unlocked %v", c.name, tries, unlocked)
		}
	}
}
