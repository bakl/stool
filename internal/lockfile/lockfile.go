// Package lockfile provides cross-process exclusive locks (flock) so the
// TUI, the CLI and a GUI driving the CLI never interleave read-modify-write
// cycles on stool's data, ~/.ssh/config or a sync repo. Lock files live in
// <workdir>/.locks/ and are never deleted — an flock on an existing file is
// race-free, while unlink-on-release is not.
package lockfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bakl/stool/internal/cfgdir"
)

// ErrLocked is returned when the lock stayed held by someone else for the
// whole timeout.
var ErrLocked = errors.New("stool data is locked by another stool process")

const pollInterval = 25 * time.Millisecond

// Dir is where lock files are kept.
func Dir() (string, error) {
	base, err := cfgdir.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, ".locks"), nil
}

// Acquire takes the exclusive lock called name, waiting up to timeout.
// Every call opens its own file, so two holders inside one process exclude
// each other just like two processes do. The returned func releases it.
func Acquire(name string, timeout time.Duration) (func(), error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fileName(name))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, ErrLocked
		}
		time.Sleep(pollInterval)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// fileName flattens a lock name (which may look like a path) into one
// file name.
func fileName(name string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_")
	return r.Replace(strings.Trim(name, "/")) + ".lock"
}
