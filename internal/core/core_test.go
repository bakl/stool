package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

func setHome(t *testing.T, sshConfig string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if sshConfig == "" {
		return
	}
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(sshConfig), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSSHConfig(t *testing.T) string {
	t.Helper()
	path, _ := sshconfig.Path()
	b, _ := os.ReadFile(path)
	return string(b)
}

func listHosts(t *testing.T) []sshconfig.HostEntry {
	t.Helper()
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		t.Fatal(err)
	}
	return hosts
}

func TestNormalizeHost(t *testing.T) {
	if got := NormalizeHost("  Example.COM. "); got != "example.com" {
		t.Fatalf("got %q", got)
	}
}

func TestAddDomainIsIdempotent(t *testing.T) {
	p := &store.Project{Name: "p"}
	d, created := AddDomain(p, "A.com.")
	if !created || d.Host != "a.com" || d.UpdatedAt.IsZero() {
		t.Fatalf("first add: created=%v %+v", created, d)
	}
	if _, created := AddDomain(p, "a.com"); created || len(p.Domains) != 1 {
		t.Fatal("re-adding the same (normalized) name must not duplicate it")
	}
}

func TestSaveHostRenameRepointsAndKeepsBlockInPlace(t *testing.T) {
	setHome(t, "Host old\n    HostName 1.1.1.1\n    ProxyJump b\n\nHost other\n    HostName 2.2.2.2\n")
	s := &store.Store{Projects: []store.Project{
		{Name: "a", Domains: []store.Domain{{Host: "x.com", SSHHostName: "old"}}},
		{Name: "b", Domains: []store.Domain{{Host: "y.com", SSHOverride: "old"}}},
	}}
	res, err := SaveHost(s, sshconfig.HostEntry{Alias: "new", HostName: "1.1.1.1"}, "old", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Diff, "-Host old") || !strings.Contains(res.Diff, "+Host new") {
		t.Fatalf("diff:\n%s", res.Diff)
	}
	if got := readSSHConfig(t); !strings.HasPrefix(got, "Host new\n    HostName 1.1.1.1\n    ProxyJump b\n") {
		t.Fatalf("rename must edit in place:\n%s", got)
	}
	if s.Projects[0].Domains[0].SSHHostName != "new" || s.Projects[1].Domains[0].SSHOverride != "new" {
		t.Fatalf("links not repointed: %+v", s.Projects)
	}
}

func TestSaveHostRenameOntoExistingFails(t *testing.T) {
	setHome(t, "Host old\n    HostName 1.1.1.1\n\nHost other\n    HostName 2.2.2.2\n")
	s := &store.Store{Projects: []store.Project{{Name: "a", Domains: []store.Domain{{Host: "x.com", SSHHostName: "old"}}}}}
	before := readSSHConfig(t)
	_, err := SaveHost(s, sshconfig.HostEntry{Alias: "other", HostName: "1.1.1.1"}, "old", nil, false)
	if !errors.Is(err, sshconfig.ErrHostExists) {
		t.Fatalf("want ErrHostExists, got %v", err)
	}
	if readSSHConfig(t) != before || s.Projects[0].Domains[0].SSHHostName != "old" {
		t.Fatal("a failed rename must change nothing")
	}
}

func TestSaveHostDryRunChangesNothing(t *testing.T) {
	setHome(t, "Host old\n    HostName 1.1.1.1\n")
	s := &store.Store{Projects: []store.Project{{Name: "a", Domains: []store.Domain{{Host: "x.com", SSHHostName: "old"}}}}}
	before := readSSHConfig(t)
	res, err := SaveHost(s, sshconfig.HostEntry{Alias: "new", HostName: "1.1.1.1"}, "old", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Diff == "" || res.Applied {
		t.Fatalf("dry run must return the diff unapplied: %+v", res)
	}
	if readSSHConfig(t) != before || s.Projects[0].Domains[0].SSHHostName != "old" {
		t.Fatal("dry run must change nothing")
	}
}

func TestSaveHostAutoLinksMatchingDomains(t *testing.T) {
	setHome(t, "")
	s := &store.Store{Projects: []store.Project{
		{Name: "a", Domains: []store.Domain{{Host: "x.com", IP: "3.3.3.3"}, {Host: "y.com", IP: "4.4.4.4"}}},
		{Name: "b", Domains: []store.Domain{{Host: "z.com", IP: "3.3.3.3", SSHHostName: "keep"}}},
	}}
	_, err := SaveHost(s, sshconfig.HostEntry{Alias: "h3", HostName: "3.3.3.3"}, "", []*store.Project{&s.Projects[0], &s.Projects[1]}, false)
	if err != nil {
		t.Fatal(err)
	}
	if s.Projects[0].Domains[0].SSHHostName != "h3" {
		t.Fatal("unlinked domain with the host's IP must be linked")
	}
	if s.Projects[0].Domains[1].SSHHostName != "" {
		t.Fatal("other IP must stay unlinked")
	}
	if s.Projects[1].Domains[0].SSHHostName != "keep" {
		t.Fatal("an existing link must not be replaced")
	}
}

func TestSaveHostRecordsEditIntoSyncedProjects(t *testing.T) {
	setHome(t, "Host web\n    HostName 1.1.1.1\n")
	s := &store.Store{Projects: []store.Project{{Name: "a", Hosts: []store.SyncedHost{{Alias: "web", HostName: "1.1.1.1"}}}}}
	if _, err := SaveHost(s, sshconfig.HostEntry{Alias: "web", HostName: "9.9.9.9"}, "web", nil, false); err != nil {
		t.Fatal(err)
	}
	if h := s.Projects[0].FindHost("web"); h.HostName != "9.9.9.9" || h.UpdatedAt.IsZero() {
		t.Fatalf("synced definition not updated: %+v", h)
	}
}

func TestDeleteHostUnlinksDomains(t *testing.T) {
	setHome(t, "Host web\n    HostName 1.1.1.1\n\nHost db\n    HostName 2.2.2.2\n")
	s := &store.Store{Projects: []store.Project{
		{Name: "a", Domains: []store.Domain{{Host: "x.com", SSHHostName: "web"}, {Host: "y.com", SSHOverride: "web"}, {Host: "z.com", SSHHostName: "db"}}},
	}}
	res, err := DeleteHost(s, "web", false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readSSHConfig(t), "Host web") {
		t.Fatal("block not deleted")
	}
	ds := s.Projects[0].Domains
	if ds[0].EffectiveSSHHost() != "" || ds[1].EffectiveSSHHost() != "" || ds[2].SSHHostName != "db" {
		t.Fatalf("wrong unlinking: %+v", ds)
	}
	if strings.Join(res.Unlinked, ",") != "a/x.com,a/y.com" {
		t.Fatalf("unlinked ids: %v", res.Unlinked)
	}
}

func TestLinkDomainStoresCanonicalName(t *testing.T) {
	// Picking a derived synced block links to its CANONICAL name — a
	// machine-local derived alias must never leak into synced data.
	setHome(t, "Host web\n    HostName 9.9.9.9\n\nHost web-a\n    # stool:canonical web\n    HostName 1.1.1.1\n")
	s := &store.Store{Projects: []store.Project{{Name: "a", Domains: []store.Domain{{Host: "x.com"}}}}}
	d := &s.Projects[0].Domains[0]
	if err := LinkDomain(s, listHosts(t), d, "web-a"); err != nil {
		t.Fatal(err)
	}
	if d.SSHOverride != "web" {
		t.Fatalf("override = %q, want canonical %q", d.SSHOverride, "web")
	}
	if err := LinkDomain(s, listHosts(t), d, "nope"); !errors.Is(err, sshconfig.ErrHostNotFound) {
		t.Fatalf("unknown alias: %v", err)
	}
}

func TestLocalSSHAliasPrefersDerivedBlockForSyncedHost(t *testing.T) {
	setHome(t, "Host web\n    HostName 9.9.9.9\n\nHost web-a\n    # stool:canonical web\n    HostName 1.1.1.1\n")
	hosts := listHosts(t)
	synced := &store.Project{Name: "a", Hosts: []store.SyncedHost{{Alias: "web"}}}
	plain := &store.Project{Name: "b"}
	if got := LocalSSHAlias(synced, hosts, "web"); got != "web-a" {
		t.Fatalf("synced project must use the derived block, got %q", got)
	}
	if got := LocalSSHAlias(plain, hosts, "web"); got != "web" {
		t.Fatalf("unsynced project must use the hand-written block, got %q", got)
	}
}

func TestSSHCommand(t *testing.T) {
	setHome(t, "Host web\n    HostName 1.1.1.1\n")
	hosts := listHosts(t)
	p := &store.Project{Name: "a"}
	cases := []struct {
		d    store.Domain
		want string
	}{
		{store.Domain{Host: "x.com", SSHHostName: "web"}, "ssh web"},
		{store.Domain{Host: "x.com", IP: "5.5.5.5"}, "ssh root@5.5.5.5"},
		{store.Domain{Host: "x.com", IP: "5.5.5.5", SSHUser: "deploy", SSHPasswordAuth: true},
			"ssh -o PreferredAuthentications=password -o PubkeyAuthentication=no deploy@5.5.5.5"},
		{store.Domain{Host: "x.com"}, ""},
	}
	for _, c := range cases {
		if got := strings.Join(SSHCommand(p, hosts, &c.d), " "); got != c.want {
			t.Errorf("%+v: got %q want %q", c.d, got, c.want)
		}
	}
}
