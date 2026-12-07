package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostAuthRoundTripAndCleanup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STOOL_DIR", "")

	if got := LoadHostAuth(); len(got) != 0 {
		t.Fatalf("missing file must load empty, got %v", got)
	}
	err := UpdateHostAuth(func(h HostAuth) {
		h.Set("host:web1", MachineAuth{PasswordAuth: true})
		h.Set("ip:1.2.3.4", MachineAuth{}) // empty entries are not kept
	})
	if err != nil {
		t.Fatal(err)
	}
	got := LoadHostAuth()
	if !got["host:web1"].PasswordAuth || len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	dir, _ := ConfigDir()
	if _, err := os.Stat(filepath.Join(dir, "hostauth.json")); err != nil {
		t.Fatalf("hostauth.json not written: %v", err)
	}

	// Updates are read-modify-write: an earlier writer's entries survive.
	if err := UpdateHostAuth(func(h HostAuth) { h.Set("host:db", MachineAuth{PasswordSaved: true}) }); err != nil {
		t.Fatal(err)
	}
	got = LoadHostAuth()
	if !got["host:web1"].PasswordAuth || !got["host:db"].PasswordSaved {
		t.Fatalf("got %+v", got)
	}
}

func TestHostAuthState(t *testing.T) {
	h := HostAuth{
		"host:a": {PasswordAuth: true},
		"ip:1":   {PasswordSaved: true, VaultKeys: []string{"host:old"}},
	}
	auth, saved := h.State([]string{"host:a", "ip:1"})
	if !auth || !saved {
		t.Fatalf("auth=%v saved=%v", auth, saved)
	}
	if auth, saved := h.State([]string{"host:b"}); auth || saved {
		t.Fatal("unrelated keys must not report state")
	}
	if got := h.LegacyKeys([]string{"ip:1"}); len(got) != 1 || got[0] != "host:old" {
		t.Fatalf("legacy keys %v", got)
	}
}
