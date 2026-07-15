package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExportRestoreRoundtrip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, ".config", "stool")
	if err := os.MkdirAll(filepath.Join(cfg, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "data.json"), []byte(`{"projects":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "tools", "x.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	arc, err := Export()
	if err != nil {
		t.Fatal(err)
	}
	if List(); len(List()) != 1 {
		t.Fatalf("expected 1 backup listed, got %d", len(List()))
	}

	// Mutate + delete, then restore.
	os.WriteFile(filepath.Join(cfg, "data.json"), []byte("CORRUPT"), 0o644)
	os.Remove(filepath.Join(cfg, "tools", "x.sh"))

	if err := Restore(arc); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(cfg, "data.json"))
	if err != nil || string(data) != `{"projects":[]}` {
		t.Fatalf("data.json not restored: %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(cfg, "tools", "x.sh")); err != nil {
		t.Fatalf("tools/x.sh not restored: %v", err)
	}
}
