package ui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"

	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
)

// --- resyncDomainAuthState -------------------------------------------------

func TestResyncClearsFlagsOnNewTarget(t *testing.T) {
	// The reported bug: password saved while the domain was a raw IP; after
	// linking it to an ssh host, the flags must not claim the *host* has a
	// saved password.
	m := &Model{store: &store.Store{Projects: []store.Project{{
		Name: "p",
		Domains: []store.Domain{
			{Host: "a.com", IP: "1.1.1.1", SSHPasswordAuth: true, SSHPasswordSaved: true},
		},
	}}}}
	d := &m.store.Projects[0].Domains[0]

	oldKey := d.VaultKey()
	d.SSHOverride = "somehost" // link → VaultKey changes to host:somehost
	m.resyncDomainAuthState(d, oldKey)

	if d.SSHPasswordAuth || d.SSHPasswordSaved {
		t.Errorf("flags must clear for a fresh target: auth=%v saved=%v",
			d.SSHPasswordAuth, d.SSHPasswordSaved)
	}
}

func TestResyncAdoptsSharedTargetState(t *testing.T) {
	// Linking to a host that OTHER domains already use with a saved password
	// must adopt their state.
	m := &Model{store: &store.Store{Projects: []store.Project{{
		Name: "p",
		Domains: []store.Domain{
			{Host: "old.com", SSHOverride: "h", SSHPasswordAuth: true, SSHPasswordSaved: true},
			{Host: "new.com", IP: "9.9.9.9"},
		},
	}}}}
	d := &m.store.Projects[0].Domains[1]

	oldKey := d.VaultKey()
	d.SSHOverride = "h"
	m.resyncDomainAuthState(d, oldKey)

	if !d.SSHPasswordAuth || !d.SSHPasswordSaved {
		t.Errorf("must adopt shared-target state: auth=%v saved=%v",
			d.SSHPasswordAuth, d.SSHPasswordSaved)
	}
}

func TestResyncUnlinkRestoresIPState(t *testing.T) {
	// Unlink back to the raw IP: another domain on the same IP still has the
	// password state, so it must come back.
	m := &Model{store: &store.Store{Projects: []store.Project{{
		Name: "p",
		Domains: []store.Domain{
			{Host: "twin.com", IP: "1.1.1.1", SSHPasswordAuth: true, SSHPasswordSaved: true},
			{Host: "a.com", IP: "1.1.1.1", SSHOverride: "h"},
		},
	}}}}
	d := &m.store.Projects[0].Domains[1]

	oldKey := d.VaultKey()
	d.SSHOverride = "" // reset link → VaultKey back to ip:1.1.1.1
	m.resyncDomainAuthState(d, oldKey)

	if !d.SSHPasswordAuth || !d.SSHPasswordSaved {
		t.Errorf("must re-adopt IP state from twin: auth=%v saved=%v",
			d.SSHPasswordAuth, d.SSHPasswordSaved)
	}
}

// --- markPasswordSaved / markPasswordAuth ------------------------------------

func TestMarkPasswordFlagsPropagateAcrossProjects(t *testing.T) {
	m := &Model{store: &store.Store{Projects: []store.Project{
		{Name: "p1", Domains: []store.Domain{
			{Host: "a.com", IP: "1.1.1.1"},
			{Host: "other.com", IP: "2.2.2.2"},
		}},
		{Name: "p2", Domains: []store.Domain{
			{Host: "b.com", IP: "1.1.1.1"},
		}},
	}}}

	m.markPasswordSaved("ip:1.1.1.1", true)
	m.markPasswordAuth("ip:1.1.1.1", true)

	p1, p2 := m.store.Projects[0].Domains, m.store.Projects[1].Domains
	if !p1[0].SSHPasswordSaved || !p1[0].SSHPasswordAuth {
		t.Error("same-project sibling not updated")
	}
	if !p2[0].SSHPasswordSaved || !p2[0].SSHPasswordAuth {
		t.Error("cross-project sibling not updated")
	}
	if p1[1].SSHPasswordSaved || p1[1].SSHPasswordAuth {
		t.Error("unrelated domain must stay untouched")
	}
}

// --- normalizeSSHLink --------------------------------------------------------

func TestNormalizeSSHLink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	conf := "Host myhost\n    HostName 1.2.3.4\n\nHost otherhost\n    HostName 9.9.9.9\n"
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	// Redundant override: the domain's IP now equals the pinned host's
	// address, so auto-match would pick the same host → demote to auto.
	d := &store.Domain{Host: "a.com", IP: "1.2.3.4", SSHOverride: "myhost"}
	if !normalizeSSHLink(d) {
		t.Fatal("redundant override should normalize")
	}
	if d.SSHOverride != "" || d.SSHHostName != "myhost" {
		t.Errorf("expected demotion to auto-match, got override=%q auto=%q",
			d.SSHOverride, d.SSHHostName)
	}
	if d.EffectiveSSHHost() != "myhost" {
		t.Error("EffectiveSSHHost must not change during normalization")
	}

	// Genuine pin (different host than auto-match would pick) must survive.
	d2 := &store.Domain{Host: "b.com", IP: "1.2.3.4", SSHOverride: "otherhost"}
	if normalizeSSHLink(d2) {
		t.Error("genuine pin must not normalize")
	}
	if d2.SSHOverride != "otherhost" {
		t.Errorf("pin lost: %q", d2.SSHOverride)
	}

	// No override → no-op.
	d3 := &store.Domain{Host: "c.com", IP: "1.2.3.4"}
	if normalizeSSHLink(d3) {
		t.Error("no-override domain must not report a change")
	}
}

// --- connectWithVault gating ------------------------------------------------

func TestConnectWithVaultRespectsAuthToggle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	base := Model{vault: secrets.New(), store: &store.Store{}}

	// Forced auth OFF + password saved: must NOT prompt for the master
	// password — go straight to a plain ssh session.
	d := &store.Domain{Host: "a.com", IP: "1.1.1.1", SSHPasswordSaved: true}
	res, cmd := base.connectWithVault(d)
	if got := res.(Model).screen; got == screenMasterPassword {
		t.Fatal("auth off: must not prompt for master password")
	}
	if cmd == nil {
		t.Fatal("auth off: expected an ssh session command")
	}

	// Forced auth ON + password saved + locked vault: must prompt.
	d2 := &store.Domain{Host: "a.com", IP: "1.1.1.1", SSHPasswordSaved: true, SSHPasswordAuth: true}
	res2, _ := base.connectWithVault(d2)
	if got := res2.(Model).screen; got != screenMasterPassword {
		t.Fatalf("auth on + saved: expected master-password screen, got %v", got)
	}

	// Forced auth ON but NO saved password: plain ssh (ssh prompts itself),
	// no vault involvement.
	d3 := &store.Domain{Host: "a.com", IP: "1.1.1.1", SSHPasswordAuth: true}
	res3, _ := base.connectWithVault(d3)
	if got := res3.(Model).screen; got == screenMasterPassword {
		t.Fatal("auth on without saved password: must not prompt for master password")
	}
}

// --- filter helpers -----------------------------------------------------------

func TestMatchesFilter(t *testing.T) {
	m := Model{filter: textinput.New()}

	if !m.matchesFilter("anything") {
		t.Error("empty filter must match everything")
	}
	m.filter.SetValue("  DoCk ")
	if !m.matchesFilter("install-docker", "x") {
		t.Error("case-insensitive substring must match")
	}
	if m.matchesFilter("nginx", "certbot") {
		t.Error("non-matching fields must not match")
	}
}

func TestFilteredTools(t *testing.T) {
	m := Model{filter: textinput.New(), toolList: []tools.Tool{
		{Name: "install-docker"}, {Name: "install-nginx"}, {Name: "htop"},
	}}
	if got := m.filteredTools(); len(got) != 3 {
		t.Fatalf("no filter: want all 3, got %d", len(got))
	}
	m.filter.SetValue("install")
	if got := m.filteredTools(); len(got) != 2 {
		t.Fatalf("want 2 installs, got %d", len(got))
	}
	m.filter.SetValue("zzz")
	if got := m.filteredTools(); len(got) != 0 {
		t.Fatalf("want none, got %d", len(got))
	}
}

// --- group header host address -------------------------------------------------

func TestGroupHostIPPrefersConfiguredHostName(t *testing.T) {
	m := &Model{sshHosts: []sshconfig.HostEntry{{Alias: "h", HostName: "5.5.5.5"}}}
	ds := []*store.Domain{{Host: "a.com", IP: "1.1.1.1"}}

	// The host's real address wins over the (possibly manually linked)
	// domain's resolved IP.
	if got := m.groupHostIP("h", ds); got != "5.5.5.5" {
		t.Errorf("want host's own address 5.5.5.5, got %q", got)
	}
	// Unknown alias falls back to a domain IP.
	if got := m.groupHostIP("missing", ds); got != "1.1.1.1" {
		t.Errorf("fallback: want 1.1.1.1, got %q", got)
	}
}
