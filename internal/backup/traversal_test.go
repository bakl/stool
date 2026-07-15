package backup

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// writeArchive builds a tar.gz with the given entry names (all regular files
// with tiny content) and returns its path.
func writeArchive(t *testing.T, names ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "evil.tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		body := []byte("x")
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRestoreNeutralizesPathTraversal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	arc := writeArchive(t, "../evil.txt", "/abs.txt", "../../outside.txt")
	if err := Restore(arc); err != nil {
		t.Fatalf("restore should neutralize, not fail: %v", err)
	}

	// Nothing may land outside ~/.config/stool.
	for _, escaped := range []string{
		filepath.Join(home, ".config", "evil.txt"),
		filepath.Join(home, "evil.txt"),
		filepath.Join(home, "outside.txt"),
		filepath.Join(home, ".config", "outside.txt"),
		"/abs.txt",
	} {
		if _, err := os.Stat(escaped); err == nil {
			t.Errorf("path traversal escaped the config dir: %s exists", escaped)
		}
	}
}
