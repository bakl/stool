// Package backup creates and restores tar.gz snapshots of stool's config
// directory (~/.config/stool) — data.json, the encrypted vault, tool
// scripts, caches — so the whole setup can be saved and moved between
// machines.
package backup

import (
	"github.com/bakl/stool/internal/cfgdir"

	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func configDir() (string, error) {
	return cfgdir.Dir()
}

// dir is where backup archives live (a subdir of the config dir, excluded
// from the archives themselves).
func dir() (string, error) {
	c, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(c, "backups"), nil
}

// Info describes one backup archive.
type Info struct {
	Path string
	Name string
	Size int64
	Time time.Time
}

// List returns existing backups, newest first.
func List() []Info {
	d, err := dir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(d)
	if err != nil {
		return nil
	}
	var out []Info
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, Info{Path: filepath.Join(d, e.Name()), Name: e.Name(), Size: fi.Size(), Time: fi.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

// Export writes a tar.gz of the config dir (excluding the backups subdir) and
// returns the archive path.
func Export() (string, error) {
	src, err := configDir()
	if err != nil {
		return "", err
	}
	d, err := dir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", err
	}
	out := filepath.Join(d, fmt.Sprintf("stool-%s.tar.gz", time.Now().Format("20060102-150405")))

	f, err := os.Create(out)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	defer gz.Close()
	tw := tar.NewWriter(gz)
	defer tw.Close()

	err = filepath.Walk(src, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		// Skip the backups dir itself and the git-sync repository metadata —
		// backups snapshot the data, not the sync machinery.
		if fi.IsDir() && (path == d || fi.Name() == ".git") {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		hdr, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.IsDir() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(tw, in)
		return err
	})
	if err != nil {
		os.Remove(out)
		return "", err
	}
	return out, nil
}

// Restore extracts archivePath over the config dir, overwriting existing
// files. Existing files not present in the archive are left untouched.
func Restore(archivePath string) error {
	dst, err := configDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		// Path-traversal guard: the cleaned target must stay within dst.
		target := filepath.Join(dst, filepath.Clean("/"+hdr.Name))
		if !strings.HasPrefix(target, filepath.Clean(dst)+string(os.PathSeparator)) && target != filepath.Clean(dst) {
			return fmt.Errorf("unsafe path in archive: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(hdr.Mode))
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		}
	}
	return nil
}
