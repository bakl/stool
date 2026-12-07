package secrets

import (
	"errors"
	"os"
	"testing"
)

func TestCreateUnlockRoundtrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	s := New()
	if s.Unlocked() {
		t.Fatal("fresh store must start locked")
	}
	if err := s.Create("master"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("ip:1.1.1.1", "hunter2"); err != nil {
		t.Fatal(err)
	}

	// A separate handle (fresh process simulation) must decrypt the same data.
	s2 := New()
	if err := s2.Unlock("master"); err != nil {
		t.Fatalf("unlock with correct passphrase: %v", err)
	}
	pw, ok := s2.Get("ip:1.1.1.1")
	if !ok || pw != "hunter2" {
		t.Fatalf("Get = %q,%v; want hunter2,true", pw, ok)
	}

	// Delete persists too.
	if err := s2.Delete("ip:1.1.1.1"); err != nil {
		t.Fatal(err)
	}
	s3 := New()
	if err := s3.Unlock("master"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s3.Get("ip:1.1.1.1"); ok {
		t.Error("deleted entry survived a save/unlock cycle")
	}
}

func TestUnlockWrongPassphrase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := New()
	if err := s.Create("right"); err != nil {
		t.Fatal(err)
	}
	s2 := New()
	err := s2.Unlock("wrong")
	if !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("want ErrWrongPassphrase, got %v", err)
	}
	if s2.Unlocked() {
		t.Error("store must stay locked after a failed unlock")
	}
}

func TestLockedGuards(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := New()
	if _, ok := s.Get("k"); ok {
		t.Error("Get on locked store must miss")
	}
	if err := s.Set("k", "v"); err == nil {
		t.Error("Set on locked store must error")
	}
	if err := s.Delete("k"); err == nil {
		t.Error("Delete on locked store must error")
	}
}

func TestResetMovesFileAside(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := New()
	if err := s.Create("master"); err != nil {
		t.Fatal(err)
	}
	bak, err := Reset()
	if err != nil {
		t.Fatal(err)
	}
	if bak == "" {
		t.Fatal("expected a backup path")
	}
	if _, err := os.Stat(bak); err != nil {
		t.Errorf("backup file missing: %v", err)
	}
	exists, err := Exists()
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Error("vault file should be gone after Reset")
	}
	// Reset with no vault is a no-op, not an error.
	if bak2, err := Reset(); err != nil || bak2 != "" {
		t.Errorf("second Reset: got %q, %v", bak2, err)
	}
}

// Two handles on one vault (the TUI and a CLI call) must not overwrite
// each other's entries: every write folds in what is on disk now.
func TestWritesMergeWithOtherHandles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	a := New()
	if err := a.Create("m"); err != nil {
		t.Fatal(err)
	}
	b := New()
	if err := b.Unlock("m"); err != nil {
		t.Fatal(err)
	}
	if err := b.Set("host:b", "pb"); err != nil {
		t.Fatal(err)
	}
	if err := a.Set("host:a", "pa"); err != nil { // a's memory predates b's write
		t.Fatal(err)
	}
	if err := b.Delete("host:none"); err != nil {
		t.Fatal(err)
	}
	c := New()
	if err := c.Unlock("m"); err != nil {
		t.Fatal(err)
	}
	if pw, _ := c.Get("host:a"); pw != "pa" {
		t.Fatalf("host:a = %q", pw)
	}
	if pw, _ := c.Get("host:b"); pw != "pb" {
		t.Fatalf("host:b = %q (lost to a stale handle)", pw)
	}
}

func TestCreateRefusesAnExistingVault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := New().Create("one"); err != nil {
		t.Fatal(err)
	}
	if err := New().Create("two"); err != ErrExists {
		t.Fatalf("second create: %v", err)
	}
	if err := New().Unlock("one"); err != nil {
		t.Fatalf("first vault must be untouched: %v", err)
	}
}
