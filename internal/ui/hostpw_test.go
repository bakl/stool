package ui

import (
	"strings"
	"testing"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/secrets"
)

const lonelyConfig = "Host lonely\n    HostName 198.51.100.7\n    User root\n\nHost other\n    HostName 192.0.2.8\n"

// onHost opens the SSH hosts tab with the cursor on alias.
func onHost(t *testing.T, m Model, alias string) Model {
	t.Helper()
	m = press(t, m, "tab")
	if m.screen != screenSSHHosts {
		t.Fatalf("tab did not open the ssh hosts list (screen %v)", m.screen)
	}
	m = press(t, m, "/")
	m = typeStr(t, m, alias)
	m = press(t, m, "enter")
	if h := m.curSSHRowHost(); h == nil || h.Alias != alias {
		t.Fatalf("cursor not on %q: %+v", alias, h)
	}
	return m
}

func hostState(t *testing.T, m Model, alias string) (auth, saved bool) {
	t.Helper()
	h, ok := core.HostByAlias(m.sshHosts, alias)
	if !ok {
		t.Fatalf("no host %q", alias)
	}
	return core.MachineState(m.store, core.HostKeys(h))
}

func TestHostsListTogglesPasswordAuth(t *testing.T) {
	m := onHost(t, newFlowModelWithSSH(t, lonelyConfig), "lonely")
	m = press(t, m, "p")
	if auth, _ := hostState(t, m, "lonely"); !auth {
		t.Fatal("p must force password auth for the host")
	}
	if a, _ := hostState(t, m, "other"); a {
		t.Fatal("another host changed")
	}
	if !strings.Contains(m.View(), "password") {
		t.Fatalf("the row must show the host uses a password:\n%s", m.View())
	}
	m = press(t, m, "p")
	if auth, _ := hostState(t, m, "lonely"); auth {
		t.Fatal("p again must turn it off")
	}
}

func TestHostsListSavesAndClearsAPassword(t *testing.T) {
	m := onHost(t, newFlowModelWithSSH(t, lonelyConfig), "lonely")
	m = press(t, m, "s")
	if m.screen != screenMasterPassword || !m.vaultCreating {
		t.Fatalf("s must start the vault setup, screen %v", m.screen)
	}
	m = typeStr(t, m, "master")
	m = press(t, m, "enter")
	m = typeStr(t, m, "master")
	m = press(t, m, "enter")
	if m.screen != screenSavePassword {
		t.Fatalf("expected the password field, screen %v (err %q)", m.screen, m.vaultErr)
	}
	m = typeStr(t, m, "s3cret")
	m = press(t, m, "enter")
	if m.screen != screenSSHHosts {
		t.Fatalf("must return to the hosts list, screen %v", m.screen)
	}
	v := secrets.New()
	if err := v.Unlock("master"); err != nil {
		t.Fatal(err)
	}
	if pw, _ := v.Get("host:lonely"); pw != "s3cret" {
		t.Fatalf("saved %q", pw)
	}
	if auth, saved := hostState(t, m, "lonely"); !auth || !saved {
		t.Fatalf("auth=%v saved=%v after saving", auth, saved)
	}

	m = press(t, m, "x")
	if m.screen != screenConfirm {
		t.Fatalf("x must ask first, screen %v", m.screen)
	}
	m = press(t, m, "y")
	if m.screen != screenSSHHosts {
		t.Fatalf("must return to the hosts list, screen %v", m.screen)
	}
	v = secrets.New()
	_ = v.Unlock("master")
	if _, ok := v.Get("host:lonely"); ok {
		t.Fatal("password not removed")
	}
	if _, saved := hostState(t, m, "lonely"); saved {
		t.Fatal("still reported saved")
	}
}

// The reported bug: "o" on a domain-less host ignored its password state,
// so ssh offered every key and the server dropped it ("Too many
// authentication failures") before any password prompt.
func TestOpenSessionOnHostUsesItsPassword(t *testing.T) {
	m := newFlowModelWithSSH(t, lonelyConfig)
	h, _ := core.HostByAlias(m.sshHosts, "lonely")
	if err := core.SetMachineAuth(m.store, core.HostKeys(h), core.HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	d := m.hostAsDomain(h)
	if !d.SSHPasswordAuth || d.VaultKey() != "host:lonely" {
		t.Fatalf("session target must carry the host's password auth: %+v", d)
	}

	v := secrets.New()
	if err := v.Create("master"); err != nil {
		t.Fatal(err)
	}
	if err := v.Set("host:lonely", "pw"); err != nil {
		t.Fatal(err)
	}
	if err := core.SetMachineSaved(m.store, core.HostKeys(h), core.HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	m = onHost(t, m, "lonely")
	m, _ = pressCmd(t, m, "o")
	if m.screen != screenMasterPassword || m.vaultThen != "connect" {
		t.Fatalf("o with a saved password must unlock the vault to type it, screen %v then %q", m.screen, m.vaultThen)
	}
}
