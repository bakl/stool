package sshconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The canonical marker maps a locally derived alias (created when a synced
// host's name collides with a hand-written block) back to the repo-wide
// canonical name. It lives inside the host block itself, so the mapping
// needs no extra files and survives backups.

func TestCanonicalMarkerRoundtrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	if err := UpsertHost(HostEntry{
		Alias: "web1-proj", Canonical: "web1",
		HostName: "1.2.3.4", User: "root", Port: "22",
	}); err != nil {
		t.Fatal(err)
	}

	// Parses back.
	h, err := FindByAlias("web1-proj")
	if err != nil || h == nil {
		t.Fatalf("host not found: %v", err)
	}
	if h.Canonical != "web1" {
		t.Fatalf("canonical not parsed: %+v", h)
	}
	if !h.Managed {
		t.Fatal("derived host must land in the managed section")
	}

	// Lookup by canonical name.
	byCanon, err := FindByCanonical("web1")
	if err != nil || byCanon == nil || byCanon.Alias != "web1-proj" {
		t.Fatalf("FindByCanonical failed: %+v %v", byCanon, err)
	}

	// The marker is written as a stool-namespaced comment in the file.
	home, _ := os.UserHomeDir()
	raw, _ := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	if !strings.Contains(string(raw), "# stool:canonical web1") {
		t.Fatalf("marker missing from config:\n%s", raw)
	}

	// Updating the block preserves the marker.
	h.User = "deploy"
	if err := UpsertHost(*h); err != nil {
		t.Fatal(err)
	}
	h2, _ := FindByAlias("web1-proj")
	if h2.Canonical != "web1" || h2.User != "deploy" {
		t.Fatalf("update lost the marker: %+v", h2)
	}
}

func TestCanonicalEmptyForNormalHosts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := UpsertHost(HostEntry{Alias: "plain", HostName: "5.5.5.5"}); err != nil {
		t.Fatal(err)
	}
	h, _ := FindByAlias("plain")
	if h.Canonical != "" {
		t.Fatalf("plain host must have no canonical: %+v", h)
	}
	if got, _ := FindByCanonical("plain"); got != nil {
		t.Fatalf("FindByCanonical must not match plain aliases: %+v", got)
	}
}
