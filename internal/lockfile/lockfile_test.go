package lockfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAcquireIsExclusive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	release, err := Acquire("data", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// A second holder (separate open file, as another process would have)
	// must not get the lock while the first one holds it.
	if _, err := Acquire("data", 100*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Fatalf("second acquire must time out with ErrLocked, got %v", err)
	}
	release()
	release2, err := Acquire("data", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("lock must be free after release: %v", err)
	}
	release2()
}

func TestDifferentNamesDoNotConflict(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a, err := Acquire("data", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer a()
	b, err := Acquire("sshconfig", 100*time.Millisecond)
	if err != nil {
		t.Fatalf("unrelated lock must not conflict: %v", err)
	}
	b()
}

func TestLockFilesLiveInLocksDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	release, err := Acquire("git/project-sync/web", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	entries, err := os.ReadDir(filepath.Join(home, ".config", "stool", ".locks"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || filepath.Ext(entries[0].Name()) != ".lock" {
		t.Fatalf("expected one flat .lock file, got %v", entries)
	}
}
