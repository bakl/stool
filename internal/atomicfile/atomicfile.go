// Package atomicfile writes files via a temp file + rename in the same
// directory, so a reader (ssh itself, another stool process, a GUI watching
// the file) never sees a half-written file.
package atomicfile

import (
	"os"
	"path/filepath"
)

// WriteFile replaces the file at path with data. A symlinked path (dotfile
// repos) is written through: the link target is replaced, the link stays.
// The existing file's permissions are kept; a new file gets perm, and
// missing parent directories are created with dirPerm.
func WriteFile(path string, data []byte, perm, dirPerm os.FileMode) error {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	if err := os.MkdirAll(filepath.Dir(target), dirPerm); err != nil {
		return err
	}
	if fi, err := os.Stat(target); err == nil {
		perm = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".stool-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, target)
}
