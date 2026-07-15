package cfgdir

import (
	"path/filepath"
	"testing"
)

func TestDefaultUnderHome(t *testing.T) {
	override = ""
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(home, ".config", "stool") {
		t.Fatalf("default dir wrong: %s", dir)
	}
}

func TestSetOverrides(t *testing.T) {
	t.Cleanup(func() { override = "" })
	custom := t.TempDir()
	if err := Set(custom); err != nil {
		t.Fatal(err)
	}
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if dir != custom {
		t.Fatalf("override not honored: %s != %s", dir, custom)
	}
}
