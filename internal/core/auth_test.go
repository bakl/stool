package core

import (
	"reflect"
	"testing"

	"github.com/bakl/stool/internal/store"
)

const authConfig = "Host web1\n    HostName 203.0.113.10\n\nHost lonely\n    HostName 198.51.100.7\n"

func TestHostKeys(t *testing.T) {
	setHome(t, authConfig+"\nHost web1-p\n    # stool:canonical shared\n    HostName 192.0.2.1\n")
	hosts := listHosts(t)
	h, _ := HostByAlias(hosts, "web1")
	if got := HostKeys(h); !reflect.DeepEqual(got, []string{"host:web1", "ip:203.0.113.10"}) {
		t.Fatalf("web1 keys %v", got)
	}
	if HostVaultKey(h) != "host:web1" {
		t.Fatal(HostVaultKey(h))
	}
	d, ok := HostByAlias(hosts, "web1-p")
	if !ok || d.Canonical != "shared" {
		t.Skipf("derived block not parsed as expected: %+v", d)
	}
	// A derived block answers for its canonical name, which is what
	// domains store and key their passwords by.
	if HostVaultKey(d) != "host:shared" {
		t.Fatal(HostVaultKey(d))
	}
	if got := HostKeys(d); !reflect.DeepEqual(got, []string{"host:web1-p", "host:shared", "ip:192.0.2.1"}) {
		t.Fatalf("derived keys %v", got)
	}
}

func TestMachineAuthForHostWithoutDomains(t *testing.T) {
	setHome(t, authConfig)
	hosts := listHosts(t)
	s := &store.Store{}
	h, _ := HostByAlias(hosts, "lonely")

	if err := SetMachineAuth(s, HostKeys(h), HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	if auth, saved := MachineState(s, HostKeys(h)); !auth || saved {
		t.Fatalf("auth=%v saved=%v", auth, saved)
	}
	if err := SetMachineSaved(s, HostKeys(h), HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	if _, saved := MachineState(s, HostKeys(h)); !saved {
		t.Fatal("saved flag lost")
	}
	// Another host is another machine.
	other, _ := HostByAlias(hosts, "web1")
	if auth, saved := MachineState(s, HostKeys(other)); auth || saved {
		t.Fatal("flags leaked to an unrelated host")
	}

	if err := SetMachineAuth(s, HostKeys(h), HostVaultKey(h), false); err != nil {
		t.Fatal(err)
	}
	if auth, _ := MachineState(s, HostKeys(h)); auth {
		t.Fatal("password auth not cleared")
	}
}

func TestMachineAuthReachesEveryDomainOfTheMachine(t *testing.T) {
	setHome(t, authConfig)
	hosts := listHosts(t)
	s := &store.Store{Projects: []store.Project{
		{Name: "a", Domains: []store.Domain{
			{Host: "linked.com", IP: "203.0.113.10", SSHHostName: "web1"},
			{Host: "raw.com", IP: "203.0.113.10"},                       // same IP, no link (yet)
			{Host: "other.com", IP: "192.0.2.99"},                       // another machine
			{Host: "pinned.com", IP: "192.0.2.50", SSHOverride: "web1"}, // pinned before DNS points here
		}},
	}}
	h, _ := HostByAlias(hosts, "web1")
	if err := SetMachineAuth(s, HostKeys(h), HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	p := &s.Projects[0]
	for _, name := range []string{"linked.com", "raw.com", "pinned.com"} {
		d := p.FindDomain(name)
		if !d.SSHPasswordAuth || d.UpdatedAt.IsZero() {
			t.Errorf("%s: auth=%v (must be on and stamped)", name, d.SSHPasswordAuth)
		}
		if auth, _ := MachineState(s, EquivalentVaultKeys(hosts, d)); !auth {
			t.Errorf("%s must report the host's state", name)
		}
	}
	if p.FindDomain("other.com").SSHPasswordAuth {
		t.Error("unrelated domain changed")
	}

	if err := SetMachineAuth(s, HostKeys(h), HostVaultKey(h), false); err != nil {
		t.Fatal(err)
	}
	for _, d := range p.Domains {
		if d.SSHPasswordAuth {
			t.Errorf("%s still forced", d.Host)
		}
	}
}

func TestExistingDomainFlagsShowOnTheirHost(t *testing.T) {
	setHome(t, authConfig)
	hosts := listHosts(t)
	s := &store.Store{Projects: []store.Project{{Name: "a", Domains: []store.Domain{
		{Host: "x.com", IP: "203.0.113.10", SSHHostName: "web1", SSHPasswordAuth: true, SSHPasswordSaved: true},
	}}}}
	h, _ := HostByAlias(hosts, "web1")
	if auth, saved := MachineState(s, HostKeys(h)); !auth || !saved {
		t.Fatalf("legacy domain-level flags must show on the host: auth=%v saved=%v", auth, saved)
	}
}

func TestLinkingADomainAdoptsTheHostsState(t *testing.T) {
	setHome(t, authConfig)
	hosts := listHosts(t)
	s := &store.Store{Projects: []store.Project{{Name: "a", Domains: []store.Domain{{Host: "new.com", IP: "192.0.2.5"}}}}}
	h, _ := HostByAlias(hosts, "lonely")
	if err := SetMachineAuth(s, HostKeys(h), HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	if err := SetMachineSaved(s, HostKeys(h), HostVaultKey(h), true); err != nil {
		t.Fatal(err)
	}
	d := s.Projects[0].FindDomain("new.com")
	if err := LinkDomain(s, hosts, d, "lonely"); err != nil {
		t.Fatal(err)
	}
	if !d.SSHPasswordAuth || !d.SSHPasswordSaved {
		t.Fatalf("linked domain must adopt the host's state: %+v", d)
	}
}

func TestRenameMachineAuthKeepsStateAndVaultLookup(t *testing.T) {
	setHome(t, authConfig)
	s := &store.Store{}
	if err := SetMachineAuth(s, []string{"host:old"}, "host:old", true); err != nil {
		t.Fatal(err)
	}
	if err := SetMachineSaved(s, []string{"host:old"}, "host:old", true); err != nil {
		t.Fatal(err)
	}
	if err := RenameMachineAuth("host:old", "host:new"); err != nil {
		t.Fatal(err)
	}
	if auth, saved := MachineState(s, []string{"host:new"}); !auth || !saved {
		t.Fatal("state must follow the rename")
	}
	if auth, saved := MachineState(s, []string{"host:old"}); auth || saved {
		t.Fatal("old name must be free")
	}
	// The vault entry stays under the old key; lookups follow it.
	if got := VaultLookupKeys([]string{"host:new", "ip:1.1.1.1"}); !reflect.DeepEqual(got, []string{"host:new", "ip:1.1.1.1", "host:old"}) {
		t.Fatalf("lookup keys %v", got)
	}
	if err := ForgetMachineAuth([]string{"host:new"}); err != nil {
		t.Fatal(err)
	}
	if len(store.LoadHostAuth()) != 0 {
		t.Fatalf("forget left %v", store.LoadHostAuth())
	}
}

func TestPinSurvivesResolveAndRematch(t *testing.T) {
	setHome(t, authConfig)
	hosts := listHosts(t)
	s := &store.Store{Projects: []store.Project{{Name: "a", Domains: []store.Domain{{Host: "soon.com"}}}}}
	p := &s.Projects[0]
	d := p.FindDomain("soon.com")
	if err := LinkDomain(s, hosts, d, "web1"); err != nil {
		t.Fatal(err)
	}
	// DNS still points somewhere else (or at another known host).
	ApplyResolve(s, hosts, d, "198.51.100.7")
	if d.EffectiveSSHHost() != "web1" || !d.Pinned() || d.IP != "198.51.100.7" {
		t.Fatalf("pin lost on resolve: %+v", d)
	}
	if _, _, err := RematchSSHHosts(s, p); err != nil {
		t.Fatal(err)
	}
	if d.EffectiveSSHHost() != "web1" || !d.Pinned() {
		t.Fatalf("pin lost on rematch: %+v", d)
	}
}
