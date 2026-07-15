package tools

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNewToolNameCannotEscapeToolsDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	for _, name := range []string{"../../evil", "../evil", "a/../../b"} {
		path, err := New(name, ScopeSingle, TargetLocal)
		if err != nil {
			continue // rejecting is the correct outcome
		}
		dir, _ := Dir()
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			t.Errorf("tool name %q escaped the tools dir: %s", name, path)
		}
	}
}
