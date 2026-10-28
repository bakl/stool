package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEffectiveSSHHostPrecedence(t *testing.T) {
	d := Domain{SSHHostName: "auto"}
	if got := d.EffectiveSSHHost(); got != "auto" {
		t.Errorf("auto-match: got %q", got)
	}
	d.SSHOverride = "pin"
	if got := d.EffectiveSSHHost(); got != "pin" {
		t.Errorf("override must win: got %q", got)
	}
	if !d.Pinned() {
		t.Error("Pinned should be true with an override")
	}
}

func TestSSHTarget(t *testing.T) {
	cases := []struct {
		name string
		d    Domain
		want string
	}{
		{"alias wins over ip", Domain{SSHHostName: "h", IP: "1.1.1.1"}, "h"},
		{"override wins over all", Domain{SSHOverride: "pin", SSHHostName: "h", IP: "1.1.1.1"}, "pin"},
		{"raw ip defaults to root", Domain{IP: "1.1.1.1"}, "root@1.1.1.1"},
		{"raw ip with user", Domain{IP: "1.1.1.1", SSHUser: "deploy"}, "deploy@1.1.1.1"},
		{"nothing known", Domain{Host: "a.com"}, ""},
	}
	for _, c := range cases {
		if got := c.d.SSHTarget(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestVaultKeyPrecedence(t *testing.T) {
	cases := []struct {
		name string
		d    Domain
		want string
	}{
		{"linked host", Domain{Host: "a.com", IP: "1.1.1.1", SSHHostName: "h"}, "host:h"},
		{"manual override", Domain{Host: "a.com", IP: "1.1.1.1", SSHOverride: "pin"}, "host:pin"},
		{"raw ip", Domain{Host: "a.com", IP: "1.1.1.1"}, "ip:1.1.1.1"},
		{"unresolved", Domain{Host: "a.com"}, "domain:a.com"},
	}
	for _, c := range cases {
		if got := c.d.VaultKey(); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	// The bug class this guards: linking a domain to a host MUST change its
	// VaultKey (the saved password stays behind under the old key).
	d := Domain{Host: "a.com", IP: "1.1.1.1"}
	before := d.VaultKey()
	d.SSHOverride = "pin"
	if d.VaultKey() == before {
		t.Error("VaultKey must change when a host link is added")
	}
}

func TestSaveLoadRoundtrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &Store{Projects: []Project{{
		Name: "p",
		Domains: []Domain{
			{Host: "a.com", IP: "1.1.1.1", SSHPasswordAuth: true, SSHPasswordSaved: true},
			{Host: "b.com", SSHOverride: "pin", Comment: "hi"},
		},
	}}}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projects) != 1 || len(got.Projects[0].Domains) != 2 {
		t.Fatalf("roundtrip lost data: %+v", got)
	}
	d := got.Projects[0].Domains[0]
	if !d.SSHPasswordAuth || !d.SSHPasswordSaved || d.IP != "1.1.1.1" {
		t.Errorf("domain fields lost: %+v", d)
	}
	if got.Projects[0].Domains[1].SSHOverride != "pin" {
		t.Errorf("override lost: %+v", got.Projects[0].Domains[1])
	}
}

func TestLoadMissingFileReturnsEmpty(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s, err := Load()
	if err != nil || s == nil {
		t.Fatalf("missing file should give empty store, got %v / %v", s, err)
	}
	if len(s.Projects) != 0 {
		t.Errorf("expected no projects, got %d", len(s.Projects))
	}
}

func TestRemoveProjectAndDomain(t *testing.T) {
	s := &Store{Projects: []Project{{Name: "a"}, {Name: "b"}, {Name: "c"}}}
	s.RemoveProject("b")
	if len(s.Projects) != 2 || s.Projects[0].Name != "a" || s.Projects[1].Name != "c" {
		t.Errorf("RemoveProject wrong: %+v", s.Projects)
	}

	p := &Project{Domains: []Domain{{Host: "x"}, {Host: "y"}}}
	p.RemoveDomain("x")
	if len(p.Domains) != 1 || p.Domains[0].Host != "y" {
		t.Errorf("RemoveDomain wrong: %+v", p.Domains)
	}
	if p.FindDomain("x") != nil {
		t.Error("removed domain still findable")
	}
}

func TestLoadDropsInlineCommentsFromHostRefs(t *testing.T) {
	// Older versions read "Host web # prod" as the name "web # prod" and
	// stored it in links and synced hosts. ssh calls that host "web".
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "stool")
	_ = os.MkdirAll(dir, 0o755)
	data := `{"projects":[{"name":"p",
	  "domains":[{"host":"a.com","sshHostName":"web # prod"},{"host":"b.com","sshOverride":"db #x"}],
	  "hosts":[{"alias":"web # prod","hostName":"1.1.1.1","updatedAt":"2026-01-01T00:00:00Z"},
	           {"alias":"web","hostName":"2.2.2.2","updatedAt":"2026-02-01T00:00:00Z"}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "data.json"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	p := &s.Projects[0]
	if p.Domains[0].SSHHostName != "web" || p.Domains[1].SSHOverride != "db" {
		t.Fatalf("links: %+v", p.Domains)
	}
	if len(p.Hosts) != 1 || p.Hosts[0].Alias != "web" || p.Hosts[0].HostName != "2.2.2.2" {
		t.Fatalf("synced hosts must collapse to the newest clean entry: %+v", p.Hosts)
	}
}
