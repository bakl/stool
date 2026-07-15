package ui

// End-to-end host sync between two machines through a bare repo: the host
// definitions a project's domains link to travel with the project, are
// materialized safely into ~/.ssh/config on the other side, and all the
// resolution plumbing (sessions, tools, grouping) uses the right local
// alias.

import (
	"strings"
	"testing"
	"time"

	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
)

func TestHostSyncTwoMachinesCleanB(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)

	// -- Machine A: host in ssh config, domain linked to it, project synced. --
	t.Setenv("HOME", t.TempDir())
	writeSSHConfig(t, "Host web1\n    HostName 1.1.1.1\n    User root\n    Port 2222\n")
	sA := &store.Store{Projects: []store.Project{{
		Name: "p", SyncRemote: bare,
		Domains: []store.Domain{{Host: "a.com", IP: "1.1.1.1", SSHHostName: "web1"}},
	}}}
	gitsync.CollectProjectHosts(&sA.Projects[0])
	if len(sA.Projects[0].Hosts) != 1 {
		t.Fatalf("A must export the linked host: %+v", sA.Projects[0].Hosts)
	}
	if _, _, err := gitsync.SyncProject(&sA.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// -- Machine B: clean, imports the project by URL (hosts: yes). --
	t.Setenv("HOME", t.TempDir())
	m := NewModel(&store.Store{})
	m = press(t, m, "ctrl+o")
	m = typeStr(t, m, bare)
	m = press(t, m, "enter") // → host-sync choice (default: yes)
	res, cmd := m.Update(keyMsg("enter"))
	m = res.(Model)
	res, _ = m.Update(cmd())
	m = res.(Model)

	// The host definition landed in ~/.ssh/config as a managed block.
	h, err := sshconfig.FindByAlias("web1")
	if err != nil || h == nil {
		t.Fatalf("host not materialized on B: %v", err)
	}
	if !h.Managed || h.HostName != "1.1.1.1" || h.User != "root" || h.Port != "2222" {
		t.Fatalf("materialized block wrong: %+v", h)
	}
	// And the domain resolves through it for sessions and tools.
	d := m.store.FindProject("p").FindDomain("a.com")
	if got := (&m).localSSHAlias(d.EffectiveSSHHost()); got != "web1" {
		t.Fatalf("clean machine must use the canonical alias, got %q", got)
	}
}

func TestHostSyncConflictUsesDerivedAliasEndToEnd(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)

	// Machine A publishes host "web1".
	t.Setenv("HOME", t.TempDir())
	writeSSHConfig(t, "Host web1\n    HostName 1.1.1.1\n    User root\n")
	sA := &store.Store{Projects: []store.Project{{
		Name: "Acme", SyncRemote: bare,
		Domains: []store.Domain{{Host: "a.com", IP: "1.1.1.1", SSHHostName: "web1"}},
	}}}
	gitsync.CollectProjectHosts(&sA.Projects[0])
	if _, _, err := gitsync.SyncProject(&sA.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// -- Machine B already has its OWN hand-written "web1". --
	t.Setenv("HOME", t.TempDir())
	writeSSHConfig(t, "Host web1\n    HostName 7.7.7.7\n    User me\n")
	sB := &store.Store{Projects: []store.Project{{Name: "Acme", SyncRemote: bare}}}
	merged, _, err := gitsync.SyncProject(&sB.Projects[0]) // bootstrap-adopts
	if err != nil {
		t.Fatal(err)
	}
	sB.Projects[0] = *merged
	sB.Projects[0].SyncRemote = bare
	m := NewModel(sB)
	p := m.store.FindProject("Acme")
	(&m).applySyncedHosts(p, nil)
	(&m).rematchSSHHosts(p)
	cmdEnter := (&m).enterProject(p)
	_ = cmdEnter

	// The manual block is untouched; the synced one lives under a derived name.
	ext, _ := sshconfig.FindByAlias("web1")
	if ext.HostName != "7.7.7.7" || ext.Managed {
		t.Fatalf("manual block must be intact: %+v", ext)
	}
	der, _ := sshconfig.FindByCanonical("web1")
	if der == nil || der.Alias != "web1-acme" || der.HostName != "1.1.1.1" {
		t.Fatalf("derived block wrong: %+v", der)
	}

	// Sessions and tools for the project's domain go through the DERIVED
	// alias — the project's own definition, not the same-named manual block.
	d := p.FindDomain("a.com")
	if got := (&m).localSSHAlias(d.EffectiveSSHHost()); got != "web1-acme" {
		t.Fatalf("project domain must resolve to the derived alias, got %q", got)
	}
	m.toolTargets = []*store.Domain{d}
	m.toolHostOverride = ""
	tool := writeTempTool(t, "echo {{host}}\n")
	tool.Target = tools.TargetRemote
	tool.Scope = tools.ScopeSingle
	units, err := m.buildToolUnits(tool)
	if err != nil {
		t.Fatal(err)
	}
	if units[0].Host != "web1-acme" {
		t.Fatalf("tool unit must target the derived alias: %+v", units[0])
	}

	// On the SSH hosts screen the domain groups under the derived block.
	(&m).loadSSHHosts()
	foundUnder := ""
	for _, r := range m.sshRows {
		if r.host != nil {
			for _, dn := range r.domains {
				if dn == "a.com" {
					foundUnder = r.host.Alias
				}
			}
		}
	}
	if foundUnder != "web1-acme" {
		t.Fatalf("domain must group under the derived block, got %q", foundUnder)
	}
}

func TestHostEditPropagatesAndDeletionRemovesManagedBlock(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)

	// A publishes host; B materializes it. The block is stool-managed
	// (created through stool), so silent edits to it are trusted exports.
	homeA := t.TempDir()
	t.Setenv("HOME", homeA)
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{
		Alias: "web1", HostName: "1.1.1.1", User: "root",
	}); err != nil {
		t.Fatal(err)
	}
	sA := &store.Store{Projects: []store.Project{{
		Name: "p", SyncRemote: bare,
		Domains: []store.Domain{{Host: "a.com", SSHHostName: "web1"}},
	}}}
	gitsync.CollectProjectHosts(&sA.Projects[0])
	if _, _, err := gitsync.SyncProject(&sA.Projects[0]); err != nil {
		t.Fatal(err)
	}

	homeB := t.TempDir()
	t.Setenv("HOME", homeB)
	sB := &store.Store{Projects: []store.Project{{Name: "p", SyncRemote: bare}}}
	merged, _, err := gitsync.SyncProject(&sB.Projects[0])
	if err != nil {
		t.Fatal(err)
	}
	sB.Projects[0] = *merged
	sB.Projects[0].SyncRemote = bare
	m := NewModel(sB)
	pB := m.store.FindProject("p")
	(&m).applySyncedHosts(pB, nil)
	if h, _ := sshconfig.FindByAlias("web1"); h == nil || h.User != "root" {
		t.Fatalf("B must materialize the host: %+v", h)
	}

	// -- A edits the host (new User) and re-syncs. --
	t.Setenv("HOME", homeA)
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{
		Alias: "web1", HostName: "1.1.1.1", User: "deploy",
	}); err != nil {
		t.Fatal(err)
	}
	gitsync.CollectProjectHosts(&sA.Projects[0])
	if mg, _, err := gitsync.SyncProject(&sA.Projects[0]); err != nil {
		t.Fatal(err)
	} else {
		remote := sA.Projects[0].SyncRemote
		sA.Projects[0] = *mg
		sA.Projects[0].SyncRemote = remote
	}

	// -- B pulls via heartbeat; the edit reaches its config block. --
	t.Setenv("HOME", homeB)
	m.lastProjSync["p"] = time.Now().Add(-2 * projectPullInterval)
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected heartbeat cmd, got %d", len(cmds))
	}
	res, _ := m.Update(cmds[0]())
	m = res.(Model)
	if h, _ := sshconfig.FindByAlias("web1"); h == nil || h.User != "deploy" {
		t.Fatalf("host edit did not reach B's config: %+v", h)
	}

	// -- A unlinks the domain (host leaves the project) and re-syncs. --
	t.Setenv("HOME", homeA)
	sA.Projects[0].Domains[0].SSHHostName = ""
	sA.Projects[0].Domains[0].Touch()
	gitsync.CollectProjectHosts(&sA.Projects[0])
	if len(sA.Projects[0].Hosts) != 0 {
		t.Fatalf("unlinked host must leave A's export: %+v", sA.Projects[0].Hosts)
	}
	if _, _, err := gitsync.SyncProject(&sA.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// -- B pulls: the managed block is removed (nothing references it). --
	t.Setenv("HOME", homeB)
	m.lastProjSync["p"] = time.Now().Add(-2 * projectPullInterval)
	cmds = (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected heartbeat cmd, got %d", len(cmds))
	}
	res, _ = m.Update(cmds[0]())
	m = res.(Model)
	if h, _ := sshconfig.FindByAlias("web1"); h != nil {
		t.Fatalf("managed block must be deleted once the host leaves the project: %+v", h)
	}
}

func TestImportDomainsOnlySkipsHostsAndTogglePersists(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)

	// A publishes a project WITH a host.
	t.Setenv("HOME", t.TempDir())
	writeSSHConfig(t, "Host web1\n    HostName 1.1.1.1\n    User root\n")
	sA := &store.Store{Projects: []store.Project{{
		Name: "p", SyncRemote: bare,
		Domains: []store.Domain{{Host: "a.com", SSHHostName: "web1"}},
	}}}
	gitsync.CollectProjectHosts(&sA.Projects[0])
	if _, _, err := gitsync.SyncProject(&sA.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// B imports choosing "no — only domains".
	t.Setenv("HOME", t.TempDir())
	m := NewModel(&store.Store{})
	m = press(t, m, "ctrl+o")
	m = typeStr(t, m, bare)
	m = press(t, m, "enter") // → host-sync choice
	m = press(t, m, "n")     // toggle to "only domains"
	res, cmd := m.Update(keyMsg("enter"))
	m = res.(Model)
	res, _ = m.Update(cmd())
	m = res.(Model)

	// The project arrived with its domains…
	p := m.store.FindProject("p")
	if p == nil || p.FindDomain("a.com") == nil {
		t.Fatalf("project/domains must import: %+v", p)
	}
	// …the domain's link to the canonical host SURVIVES even though no
	// local block exists (rematch must not treat it as stale — that unlink
	// would sync back and destroy the link on every machine).
	if got := p.FindDomain("a.com").EffectiveSSHHost(); got != "web1" {
		t.Fatalf("canonical link must survive without a local block, got %q", got)
	}
	if p.FindHost("web1") == nil {
		t.Fatal("received host definitions must be preserved while disabled")
	}
	// …but ~/.ssh/config was never touched, and the choice persisted.
	if h, _ := sshconfig.FindByAlias("web1"); h != nil {
		t.Fatalf("hosts disabled — ssh config must stay untouched: %+v", h)
	}
	if store.LoadPrefs().HostSyncEnabled("p") {
		t.Fatal("the import-time choice must persist in local prefs")
	}

	// The git sync screen shows and toggles the preference.
	(&m).openGitSync("p")
	view := m.viewGitSync()
	if !strings.Contains(view, "Host sync: off") {
		t.Fatalf("screen must show host sync off:\n%s", view)
	}
	m = press(t, m, "h") // toggle back on
	if !store.LoadPrefs().HostSyncEnabled("p") {
		t.Fatal("toggling must persist")
	}
	if view := m.viewGitSync(); !strings.Contains(view, "Host sync: on") {
		t.Fatalf("screen must show host sync on:\n%s", view)
	}

	// With the pref re-enabled, the next sync materializes the host.
	m.lastProjSync["p"] = time.Now().Add(-2 * projectPullInterval)
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 sync cmd, got %d", len(cmds))
	}
	res, _ = m.Update(cmds[0]())
	m = res.(Model)
	if h, _ := sshconfig.FindByAlias("web1"); h == nil {
		t.Fatalf("re-enabled host sync must materialize the host on the next cycle (lastErr=%q hosts=%+v)",
			m.syncLastErr["p"], m.store.FindProject("p").Hosts)
	}
	_ = res
}

func TestLinkPickerStoresCanonicalForDerivedBlock(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1"})
	// A derived synced block + its hand-written namesake.
	writeSSHConfig(t, strings.Join([]string{
		"Host web1",
		"    HostName 7.7.7.7",
		"# >>> stool managed >>>",
		"Host web1-p",
		"    # stool:canonical web1",
		"    HostName 1.1.1.1",
		"# <<< stool managed <<<",
	}, "\n"))
	(&m).loadSSHHosts()

	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "Link to SSH host...")
	// Navigate to the derived block (m.sshHosts order: web1, web1-p).
	m, _ = pressCmd(t, m, "down", "enter")

	if d.SSHOverride != "web1" {
		t.Fatalf("picking a derived block must store its CANONICAL name, got %q", d.SSHOverride)
	}
}
