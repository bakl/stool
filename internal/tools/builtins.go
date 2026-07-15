package tools

import (
	"embed"
	"os"
	"path/filepath"
)

//go:embed builtins/*.sh
var builtinFS embed.FS

// SeedBuiltins writes the bundled starter tools into ~/.config/stool/tools/
// on startup, but never overwrites a file that already exists — so the user's
// own edits (or deletions) are preserved across upgrades. This is how the
// `go install`-ed binary ships ready-made tools: they're embedded in the
// binary and materialized on first run.
func SeedBuiltins() error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := builtinFS.ReadDir("builtins")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		dst := filepath.Join(dir, e.Name())
		if _, err := os.Stat(dst); err == nil {
			continue // already present — don't clobber user edits
		}
		data, err := builtinFS.ReadFile("builtins/" + e.Name())
		if err != nil {
			continue
		}
		_ = os.WriteFile(dst, data, 0o755)
	}
	return nil
}
