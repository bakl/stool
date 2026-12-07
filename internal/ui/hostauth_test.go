package ui

import (
	"testing"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/store"
)

// newFlowModelWithSSH is newFlowModel with ~/.ssh/config written before
// the project is entered (entering rematches links against it).
func newFlowModelWithSSH(t *testing.T, sshConfig string, domains ...store.Domain) Model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	writeSSHConfig(t, sshConfig)
	s := &store.Store{Projects: []store.Project{{Name: "p", Domains: domains}}}
	m := NewModel(s)
	_ = (&m).enterProject(&s.Projects[0])
	return m
}

// State set through the CLI for an ssh host (hostauth.json) must not
// outlive the TUI turning it off on a domain of that host.
func TestTUIToggleOffClearsHostLevelAuth(t *testing.T) {
	m := newFlowModelWithSSH(t, "Host web1\n    HostName 203.0.113.10\n",
		store.Domain{Host: "a.com", IP: "203.0.113.10", SSHHostName: "web1"})
	h, _ := core.HostByAlias(m.sshHosts, "web1")
	if err := core.SetMachineAuth(m.store, core.HostKeys(h), core.HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	d := m.curProject.FindDomain("a.com")
	if !d.SSHPasswordAuth {
		t.Fatal("setup: host-level auth must reach the domain")
	}

	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "Toggle password auth")
	if d.SSHPasswordAuth {
		t.Fatal("toggle did not turn auth off")
	}
	if auth, _ := core.MachineState(m.store, core.HostKeys(h)); auth {
		t.Fatal("the host still reports password auth after the TUI turned it off")
	}
}

// A host renamed through the CLI keeps its vault entry under the old name
// until the next write; the TUI must still find (and clear) it.
func TestTUIFindsPasswordSavedBeforeARename(t *testing.T) {
	m := newFlowModelWithSSH(t, "Host web2\n    HostName 203.0.113.10\n",
		store.Domain{Host: "a.com", IP: "203.0.113.10", SSHHostName: "web2",
			SSHPasswordAuth: true, SSHPasswordSaved: true})
	if err := secrets.New().Create("m"); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.Unlock("m"); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.Set("host:web1", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := core.RecordLegacyVaultKey("host:web1", "host:web2"); err != nil {
		t.Fatal(err)
	}
	d := m.curProject.FindDomain("a.com")
	if pw, ok := m.vaultPassword(d); !ok || pw != "pw" {
		t.Fatalf("password under the pre-rename name not found: %q %v", pw, ok)
	}

	m.secretDomain = d
	m.prevScreen = screenDomainCard
	res, _ := m.runVaultAction("clear")
	m = res.(Model)
	if _, ok := m.vault.Get("host:web1"); ok {
		t.Fatal("clear must remove the copy under the old name too")
	}
	if len(store.LoadHostAuth()) != 0 {
		t.Fatalf("hostauth left: %v", store.LoadHostAuth())
	}
}
