//go:build unix

package media

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestProcessRefusesWhatIsNotAFile(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "photo.jpg")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Process(t.Context(), fifo); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO taken")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO read, and waited on")
	}
}
