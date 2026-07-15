// Package cfgdir is the single source of truth for stool's working
// directory (config, projects, tools, vault, caches). By default it's
// ~/.config/stool; the -dir flag or STOOL_DIR env var can point it anywhere
// — useful for testing, portable setups, or keeping several separate
// datasets.
package cfgdir

import (
	"os"
	"path/filepath"
)

// override is set once at startup from the -dir flag / STOOL_DIR.
var override string

// Set points stool at a custom working directory. Call once, at startup,
// before anything reads the config.
func Set(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	override = abs
	return nil
}

// Dir returns stool's working directory.
func Dir() (string, error) {
	if override != "" {
		return override, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "stool"), nil
}
