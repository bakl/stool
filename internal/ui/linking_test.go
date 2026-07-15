package ui

// Tests for every way a domain gets linked to an ssh host: the "Create SSH
// host..." card flow, auto-linking when a new host's HostName matches a
// domain's IP, renaming a host, and password continuity across all of them
// (a password saved for an IP must keep working after an alias is created
// for that same IP — it's the same machine).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

func readSSHConfigFile(t *testing.T) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// --- Create SSH host... from the domain card -----------------------------------

func TestCreateHostFromCardLinksDomain(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1"})
	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)

	// The item only appears while the domain has an IP and no host.
	if !cardHasItem(m, "Create SSH host...") {
		t.Fatalf("expected Create SSH host... on the card: %v", m.cardItems)
	}
	m, _ = cardEnterOn(t, m, "Create SSH host...")
	if m.screen != screenSSHHostForm {
		t.Fatalf("expected the host form, got %v", m.screen)
	}
	// Alias/HostName/User/Port are prefilled from the domain — just save.
	m, _ = pressCmd(t, m, "enter")

	if got := d.EffectiveSSHHost(); got != "a.com" {
		t.Fatalf("domain not linked to the created host: %q", got)
	}
	if !strings.Contains(readSSHConfigFile(t), "Host a.com") {
		t.Fatal("host block not written to ~/.ssh/config")
	}
	// And it must resolve in the UI: the card's Create item is gone now.
	(&m).rebuildCardItems()
	if cardHasItem(m, "Create SSH host...") {
		t.Error("Create SSH host... must disappear once linked")
	}
}

func TestCreateHostFromCardKeepsSavedPassword(t *testing.T) {
	// The scenario a user actually lives: password saved while the domain
	// was a raw IP, then an ssh host is created for that same IP. Same
	// machine — the password must keep working, no re-entry, no vault prompt
	// mismatch.
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true, SSHUserAsked: true})
	if err := m.vault.Create("master"); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.Set("ip:1.1.1.1", "hunter2"); err != nil {
		t.Fatal(err)
	}

	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "Create SSH host...")
	m, _ = pressCmd(t, m, "enter") // save the prefilled form

	if d.EffectiveSSHHost() != "a.com" {
		t.Fatalf("not linked: %+v", d)
	}
	// Same machine → the password state survives the key change.
	if !d.SSHPasswordAuth || !d.SSHPasswordSaved {
		t.Errorf("password flags lost after creating a host for the same IP: %+v", d)
	}
	if pw, ok := m.vaultPassword(d); !ok || pw != "hunter2" {
		t.Errorf("saved password unreachable through the new alias: %q %v", pw, ok)
	}
	// End to end: connecting must auto-type, not fall back to a manual prompt.
	res, cmd := m.connectWithVault(d)
	m = res.(Model)
	if m.screen == screenMasterPassword {
		t.Error("vault already unlocked — must not prompt")
	}
	if cmd == nil {
		t.Error("expected an auto-type session command")
	}
}

func TestLinkPickerKeepsPasswordForSameAddressHost(t *testing.T) {
	// Same continuity through the "Link to SSH host..." picker: the chosen
	// host points at the domain's own IP → same machine → state survives.
	// (Contrast: TestLinkPickerPinResyncAndReset links to a DIFFERENT
	// address and the flags must clear there.)
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true})
	writeSSHConfig(t, "Host samebox\n    HostName 1.1.1.1\n")
	(&m).loadSSHHosts()

	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "Link to SSH host...")
	m, _ = pressCmd(t, m, "enter") // pick samebox

	if d.SSHOverride != "samebox" {
		t.Fatalf("pin not set: %+v", d)
	}
	if !d.SSHPasswordAuth || !d.SSHPasswordSaved {
		t.Errorf("linking to a host at the SAME address must keep password state: %+v", d)
	}
}

func TestClearPasswordAlsoClearsEquivalentIPKey(t *testing.T) {
	// Password saved under ip:, domain later linked to an alias for that ip.
	// Clear from the card must kill BOTH keys — otherwise the ip-fallback
	// resurrects the "cleared" password on the next connect.
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true})
	writeSSHConfig(t, "Host samebox\n    HostName 1.1.1.1\n")
	(&m).loadSSHHosts()
	if err := m.vault.Create("master"); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.Set("ip:1.1.1.1", "pw"); err != nil {
		t.Fatal(err)
	}
	d := m.curProject.FindDomain("a.com")
	d.SSHOverride = "samebox"

	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "Clear saved password")
	m, _ = pressCmd(t, m, "y") // confirm

	if _, ok := m.vaultPassword(d); ok {
		t.Fatal("cleared password resurrected via the equivalent ip: key")
	}
	if d.SSHPasswordSaved {
		t.Error("saved flag must be off after clear")
	}
}

// --- auto-link when a new host's HostName matches a domain IP -------------------

func TestNewHostAutoLinksMatchingDomains(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "match.com", IP: "1.1.1.1"},
		store.Domain{Host: "other.com", IP: "2.2.2.2"},
		store.Domain{Host: "taken.com", IP: "1.1.1.1"},
	)
	taken := m.curProject.FindDomain("taken.com")
	taken.SSHHostName = "existing" // already linked — must not be re-linked

	// SSH Hosts screen → n → fill Host + HostName → save.
	m.screen = screenSSHHosts
	m.loadSSHHosts()
	m, _ = pressCmd(t, m, "n")
	if m.screen != screenSSHHostForm {
		t.Fatalf("expected form, got %v", m.screen)
	}
	m = typeStr(t, m, "srv")       // Host (focus starts here)
	m, _ = pressCmd(t, m, "tab")   // → HostName
	m = typeStr(t, m, "1.1.1.1")   //
	m, _ = pressCmd(t, m, "enter") // save

	if got := m.curProject.FindDomain("match.com").EffectiveSSHHost(); got != "srv" {
		t.Errorf("matching domain not auto-linked: %q", got)
	}
	if got := m.curProject.FindDomain("other.com").EffectiveSSHHost(); got != "" {
		t.Errorf("non-matching domain wrongly linked: %q", got)
	}
	if got := taken.EffectiveSSHHost(); got != "existing" {
		t.Errorf("already-linked domain must keep its link: %q", got)
	}
}

// --- rename ---------------------------------------------------------------------

func TestFormRenameRepointsDomainsAndRewritesConfig(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "auto.com", IP: "1.1.1.1"},
		store.Domain{Host: "pinned.com", IP: "1.1.1.1"},
	)
	writeSSHConfig(t, "Host old\n    HostName 1.1.1.1\n    User root\n")
	m.curProject.Domains[0].SSHHostName = "old"
	m.curProject.Domains[1].SSHOverride = "old"

	// Open the edit form for "old" and rename the alias to "new".
	m.screen = screenSSHHosts
	m.loadSSHHosts()
	m.formEditing = "old"
	(&m).initSSHHostForm(sshconfigHostByAlias(t, m, "old"))
	m.screen = screenSSHHostForm
	m.formFields[0].SetValue("new")
	m, _ = pressCmd(t, m, "enter")

	conf := readSSHConfigFile(t)
	if strings.Contains(conf, "Host old") {
		t.Errorf("old block must be removed on rename:\n%s", conf)
	}
	if !strings.Contains(conf, "Host new") {
		t.Errorf("new block missing:\n%s", conf)
	}
	if got := m.curProject.FindDomain("auto.com").EffectiveSSHHost(); got != "new" {
		t.Errorf("auto-matched domain not repointed: %q", got)
	}
	if got := m.curProject.FindDomain("pinned.com").EffectiveSSHHost(); got != "new" {
		t.Errorf("pinned domain not repointed: %q", got)
	}
}

// sshconfigHostByAlias fetches a parsed host entry for the form, failing the
// test if it's missing.
func sshconfigHostByAlias(t *testing.T, m Model, alias string) sshconfig.HostEntry {
	t.Helper()
	for _, e := range m.sshHosts {
		if e.Alias == alias {
			return e
		}
	}
	t.Fatalf("host %q not loaded", alias)
	return sshconfig.HostEntry{}
}
