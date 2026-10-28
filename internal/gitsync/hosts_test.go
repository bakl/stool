package gitsync

// Host sync: the ssh host definitions referenced by a project's domains
// travel inside project.json. Safety contract (the user's rules):
//   - hand-written ~/.ssh/config blocks are NEVER touched or deleted;
//     a name collision materializes the synced host under a derived alias
//     with a canonical marker instead;
//   - IdentityFile never syncs, and a local IdentityFile survives updates;
//   - a host that left the project deletes its MANAGED block only, and only
//     when no domain of any project still resolves to it.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

func writeSSHConfigFile(t *testing.T, content string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "config"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSSHConfigRaw(t *testing.T) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// --- merge (mirrors the domain 3-way semantics) --------------------------------

func hostsProj(aliases ...string) *store.Project {
	p := &store.Project{Name: "p"}
	for _, a := range aliases {
		p.Hosts = append(p.Hosts, store.SyncedHost{Alias: a, HostName: "1.1.1.1"})
	}
	return p
}

func TestMerge3HostsDeletionAndAddition(t *testing.T) {
	base := hostsProj("keep", "gone")
	local := hostsProj("keep", "gone")
	remote := hostsProj("keep", "new")

	got := MergeProjects3(base, local, remote)
	byAlias := map[string]bool{}
	for _, h := range got.Hosts {
		byAlias[h.Alias] = true
	}
	if byAlias["gone"] {
		t.Error("host deleted remotely must not be resurrected")
	}
	if !byAlias["keep"] || !byAlias["new"] {
		t.Errorf("merge lost hosts: %+v", got.Hosts)
	}
}

func TestMerge3HostsNewerEditWins(t *testing.T) {
	base := hostsProj("h")
	local := hostsProj("h")
	remote := hostsProj("h")
	local.Hosts[0].User = "old-local"
	local.Hosts[0].UpdatedAt = time.Now().Add(-time.Hour)
	remote.Hosts[0].User = "new-remote"
	remote.Hosts[0].UpdatedAt = time.Now()

	if got := MergeProjects3(base, local, remote); got.Hosts[0].User != "new-remote" {
		t.Fatalf("newer host edit must win: %+v", got.Hosts[0])
	}
}

// --- collect (export side) ------------------------------------------------------

func TestCollectProjectHostsExportsLinkedOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// The linked host is a stool-managed block (silent edits to managed
	// blocks are trusted); an unrelated block sits alongside it.
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{
		Alias: "linked", HostName: "1.1.1.1", User: "root", Port: "2222",
		IdentityFile: "~/.ssh/id_special", Comment: "prod box",
	}); err != nil {
		t.Fatal(err)
	}
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{Alias: "unrelated", HostName: "9.9.9.9"}); err != nil {
		t.Fatal(err)
	}

	p := &store.Project{Name: "p", Domains: []store.Domain{
		{Host: "a.com", SSHHostName: "linked"},
		{Host: "b.com"}, // no host
	}}
	CollectProjectHosts(p)

	if len(p.Hosts) != 1 {
		t.Fatalf("expected exactly the linked host, got %+v", p.Hosts)
	}
	h := p.Hosts[0]
	if h.Alias != "linked" || h.HostName != "1.1.1.1" || h.User != "root" || h.Port != "2222" || h.Comment != "prod box" {
		t.Fatalf("host fields wrong: %+v", h)
	}
	if h.UpdatedAt.IsZero() {
		t.Fatal("first export must stamp the host")
	}

	// Second collect with nothing changed must NOT restamp (ping-pong guard).
	stamp := h.UpdatedAt
	CollectProjectHosts(p)
	if !p.Hosts[0].UpdatedAt.Equal(stamp) {
		t.Fatal("unchanged host must keep its stamp")
	}

	// A real edit of the MANAGED block restamps and re-exports.
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{
		Alias: "linked", HostName: "1.1.1.1", User: "deploy",
	}); err != nil {
		t.Fatal(err)
	}
	CollectProjectHosts(p)
	if p.Hosts[0].User != "deploy" || !p.Hosts[0].UpdatedAt.After(stamp) {
		t.Fatalf("edited host must re-export with a fresh stamp: %+v", p.Hosts[0])
	}

	// The domain unlinked → the host leaves the list (deletion will travel).
	p.Domains[0].SSHHostName = ""
	CollectProjectHosts(p)
	if len(p.Hosts) != 0 {
		t.Fatalf("unreferenced host must leave the export list: %+v", p.Hosts)
	}
}

func TestCollectDoesNotPoisonFromExternalNamesake(t *testing.T) {
	// Machine B: the synced definition arrived from the remote, and B
	// happens to have its OWN hand-written block with the same name. The
	// collect must keep the synced definition intact — exporting the
	// stranger block would corrupt every machine on the next push.
	t.Setenv("HOME", t.TempDir())
	writeSSHConfigFile(t, "Host web1\n    HostName 7.7.7.7\n    User me\n")

	p := &store.Project{Name: "p",
		Domains: []store.Domain{{Host: "a.com", SSHOverride: "web1"}},
		Hosts:   []store.SyncedHost{{Alias: "web1", HostName: "1.1.1.1", User: "root", UpdatedAt: time.Now()}},
	}
	before := p.Hosts[0]
	CollectProjectHosts(p)
	if len(p.Hosts) != 1 || p.Hosts[0].HostName != "1.1.1.1" || p.Hosts[0].User != "root" {
		t.Fatalf("external namesake poisoned the synced definition: %+v", p.Hosts)
	}
	if !p.Hosts[0].UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatal("guard must not restamp the kept definition")
	}

	// An identical external block, however, is the originating machine's
	// own host — exporting it is fine (and keeps the stamp).
	writeSSHConfigFile(t, "Host web1\n    HostName 1.1.1.1\n    User root\n")
	CollectProjectHosts(p)
	if p.Hosts[0].HostName != "1.1.1.1" || !p.Hosts[0].UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("identical external block must export with the kept stamp: %+v", p.Hosts)
	}
}

func TestRecordHostEditUpdatesSyncedProjects(t *testing.T) {
	// A deliberate edit through stool's host form must reach the synced
	// definition even for an EXTERNAL block (that's the authoritative path
	// the poisoning guard defers to).
	s := &store.Store{Projects: []store.Project{
		{Name: "p", Hosts: []store.SyncedHost{{Alias: "web1", HostName: "1.1.1.1", User: "root"}}},
		{Name: "other"}, // no such host — untouched
	}}
	changed := RecordHostEdit(s, sshconfig.HostEntry{Alias: "web1", HostName: "1.1.1.1", User: "deploy"})
	if !changed {
		t.Fatal("edit must be recorded")
	}
	h := s.Projects[0].FindHost("web1")
	if h.User != "deploy" || h.UpdatedAt.IsZero() {
		t.Fatalf("synced definition not updated: %+v", h)
	}
	// Editing a DERIVED block records under its canonical name.
	changed = RecordHostEdit(s, sshconfig.HostEntry{
		Alias: "web1-p", Canonical: "web1", HostName: "1.1.1.1", User: "ops",
	})
	if !changed || s.Projects[0].FindHost("web1").User != "ops" {
		t.Fatalf("derived-block edit must land under the canonical name: %+v", s.Projects[0].Hosts)
	}
	// No-op edit → no change reported.
	if RecordHostEdit(s, sshconfig.HostEntry{Alias: "web1", HostName: "1.1.1.1", User: "ops"}) {
		t.Fatal("identical edit must report no change")
	}
}

func TestCollectExportsDerivedBlockUnderCanonicalName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// The local block is derived ("web1-p" for canonical "web1"); the export
	// must publish it under the CANONICAL name.
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{
		Alias: "web1-p", Canonical: "web1", HostName: "1.1.1.1", User: "root",
	}); err != nil {
		t.Fatal(err)
	}
	p := &store.Project{Name: "p", Domains: []store.Domain{{Host: "a.com", SSHOverride: "web1"}}}
	CollectProjectHosts(p)
	if len(p.Hosts) != 1 || p.Hosts[0].Alias != "web1" || p.Hosts[0].User != "root" {
		t.Fatalf("derived block must export under its canonical name: %+v", p.Hosts)
	}
}

// --- apply (import side) --------------------------------------------------------

func TestApplyCreatesManagedBlockOnCleanMachine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &store.Store{Projects: []store.Project{{Name: "p",
		Hosts: []store.SyncedHost{{Alias: "web1", HostName: "1.1.1.1", User: "root", Port: "22", Comment: "prod"}},
	}}}

	notes := ApplySyncedHosts(s, &s.Projects[0], nil)
	if len(notes) != 0 {
		t.Fatalf("clean apply must be silent: %v", notes)
	}
	h, _ := sshconfig.FindByAlias("web1")
	if h == nil || !h.Managed || h.HostName != "1.1.1.1" || h.User != "root" || h.Comment != "prod" {
		t.Fatalf("managed block not created properly: %+v", h)
	}

	// Idempotent: applying again changes nothing and adds no duplicates.
	before := readSSHConfigRaw(t)
	if notes := ApplySyncedHosts(s, &s.Projects[0], nil); len(notes) != 0 {
		t.Fatalf("re-apply must be silent: %v", notes)
	}
	if readSSHConfigRaw(t) != before {
		t.Fatal("re-apply must be a no-op")
	}
}

func TestApplyUpdatesManagedBlockPreservingIdentityFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// The managed block exists (stool-created) and the local user added an
	// IdentityFile to it; a synced update must keep that field.
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{
		Alias: "web1", HostName: "1.1.1.1", User: "root", IdentityFile: "~/.ssh/id_local",
	}); err != nil {
		t.Fatal(err)
	}
	s := &store.Store{Projects: []store.Project{{Name: "p",
		Hosts: []store.SyncedHost{{Alias: "web1", HostName: "2.2.2.2", User: "deploy"}},
	}}}
	if notes := ApplySyncedHosts(s, &s.Projects[0], nil); len(notes) != 0 {
		t.Fatalf("unexpected notes: %v", notes)
	}
	h, _ := sshconfig.FindByAlias("web1")
	if h.HostName != "2.2.2.2" || h.User != "deploy" {
		t.Fatalf("update not applied: %+v", h)
	}
	if h.IdentityFile != "~/.ssh/id_local" {
		t.Fatalf("local IdentityFile must survive a synced update: %+v", h)
	}
}

func TestApplyNeverTouchesExternalBlockUsesDerivedAlias(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Hand-written block with the same name, outside the managed section.
	writeSSHConfigFile(t, "Host web1\n    HostName 7.7.7.7\n    User me\n")

	s := &store.Store{Projects: []store.Project{{Name: "Acme",
		Hosts: []store.SyncedHost{{Alias: "web1", HostName: "1.1.1.1", User: "root"}},
	}}}
	notes := ApplySyncedHosts(s, &s.Projects[0], nil)
	if len(notes) == 0 {
		t.Fatal("a name collision must be reported")
	}

	// The manual block is intact.
	ext, _ := sshconfig.FindByAlias("web1")
	if ext.HostName != "7.7.7.7" || ext.User != "me" || ext.Managed {
		t.Fatalf("external block was touched: %+v", ext)
	}
	// The synced host landed under a derived alias with the canonical marker.
	der, _ := sshconfig.FindByCanonical("web1")
	if der == nil {
		t.Fatal("derived block with canonical marker not created")
	}
	if der.Alias != "web1-acme" || der.HostName != "1.1.1.1" || !der.Managed {
		t.Fatalf("derived block wrong: %+v", der)
	}

	// A canonical update flows into the DERIVED block, no new blocks.
	s.Projects[0].Hosts[0].User = "deploy"
	_ = ApplySyncedHosts(s, &s.Projects[0], nil)
	der2, _ := sshconfig.FindByCanonical("web1")
	if der2.User != "deploy" || der2.Alias != "web1-acme" {
		t.Fatalf("canonical update must land in the derived block: %+v", der2)
	}
	hosts, _ := sshconfig.ListHosts()
	if len(hosts) != 2 {
		t.Fatalf("expected exactly external+derived, got %+v", hosts)
	}
}

func TestApplyDerivedAliasCollisionGetsSuffix(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Both the canonical name AND the natural derived name are taken by
	// hand-written blocks.
	writeSSHConfigFile(t, strings.Join([]string{
		"Host web1",
		"    HostName 7.7.7.7",
		"Host web1-acme",
		"    HostName 8.8.8.8",
	}, "\n"))

	s := &store.Store{Projects: []store.Project{{Name: "Acme",
		Hosts: []store.SyncedHost{{Alias: "web1", HostName: "1.1.1.1"}},
	}}}
	_ = ApplySyncedHosts(s, &s.Projects[0], nil)
	der, _ := sshconfig.FindByCanonical("web1")
	if der == nil || der.Alias != "web1-acme-2" {
		t.Fatalf("collision must fall back to a suffixed alias: %+v", der)
	}
}

func TestApplyDeletionRemovesManagedOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// One managed (created by a previous apply), one hand-written.
	s := &store.Store{Projects: []store.Project{{Name: "p",
		Hosts: []store.SyncedHost{{Alias: "gone-managed", HostName: "1.1.1.1"}},
	}}}
	_ = ApplySyncedHosts(s, &s.Projects[0], nil)
	writeSSHConfigFile(t, readSSHConfigRaw(t)+"\nHost gone-external\n    HostName 9.9.9.9\n")

	// Both hosts leave the project.
	s.Projects[0].Hosts = nil
	_ = ApplySyncedHosts(s, &s.Projects[0], []string{"gone-managed", "gone-external"})

	if h, _ := sshconfig.FindByAlias("gone-managed"); h != nil {
		t.Fatalf("managed block must be deleted when its host leaves the project: %+v", h)
	}
	if h, _ := sshconfig.FindByAlias("gone-external"); h == nil {
		t.Fatal("hand-written block must NEVER be deleted by sync")
	}
}

func TestSyncProjectsRespectsHostSyncPref(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	bare := initBare(t)

	// Machine A publishes a project WITH a host.
	newHome(t, "")
	if err := sshconfig.UpsertHost(sshconfig.HostEntry{Alias: "web1", HostName: "1.1.1.1", User: "root"}); err != nil {
		t.Fatal(err)
	}
	sA := &store.Store{Projects: []store.Project{{
		Name: "p", SyncRemote: bare,
		Domains: []store.Domain{{Host: "a.com", SSHHostName: "web1"}},
	}}}
	if _, notes := SyncProjects(sA); len(notes) != 0 {
		t.Fatalf("A sync notes: %v", notes)
	}

	// Machine B disabled host sync for this project → domains arrive, but
	// ~/.ssh/config is never touched.
	homeB := newHome(t, "")
	prefs := store.LoadPrefs()
	prefs.SetHostSync("p", false)
	if err := prefs.Save(); err != nil {
		t.Fatal(err)
	}
	sB := &store.Store{Projects: []store.Project{{Name: "p", SyncRemote: bare}}}
	if _, notes := SyncProjects(sB); len(notes) != 0 {
		t.Fatalf("B sync notes: %v", notes)
	}
	pB := sB.FindProject("p")
	if pB.FindDomain("a.com") == nil {
		t.Fatal("domains must sync regardless of the host pref")
	}
	if h, _ := sshconfig.FindByAlias("web1"); h != nil {
		t.Fatalf("host sync disabled — ~/.ssh/config must stay untouched: %+v", h)
	}
	// The received definitions are PRESERVED in the data (not dropped), so
	// B's next push must not delete them from the remote.
	if pB.FindHost("web1") == nil {
		t.Fatal("received host definitions must be preserved, not dropped")
	}
	if _, notes := SyncProjects(sB); len(notes) != 0 {
		t.Fatalf("B re-sync notes: %v", notes)
	}

	// A still sees its host on the remote after B's pushes.
	_ = homeB
	t.Setenv("HOME", newHome(t, ""))
	sC := &store.Store{Projects: []store.Project{{Name: "p", SyncRemote: bare}}}
	if _, notes := SyncProjects(sC); len(notes) != 0 {
		t.Fatalf("C sync notes: %v", notes)
	}
	if sC.FindProject("p").FindHost("web1") == nil {
		t.Fatal("B's disabled machine must not have deleted the host from the remote")
	}
	if h, _ := sshconfig.FindByAlias("web1"); h == nil {
		t.Fatal("a machine with host sync enabled must materialize the host")
	}
}

func TestApplyDeletionGuardedByOtherReferences(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &store.Store{Projects: []store.Project{
		{Name: "p", Hosts: []store.SyncedHost{{Alias: "shared", HostName: "1.1.1.1"}}},
		{Name: "other", Domains: []store.Domain{{Host: "o.com", SSHOverride: "shared"}}},
	}}
	_ = ApplySyncedHosts(s, &s.Projects[0], nil)

	// The host leaves project p, but project "other" still points at it.
	s.Projects[0].Hosts = nil
	_ = ApplySyncedHosts(s, &s.Projects[0], []string{"shared"})
	if h, _ := sshconfig.FindByAlias("shared"); h == nil {
		t.Fatal("a block still referenced by another project's domain must survive")
	}
}

// --- repair of derived blocks older versions named after a comment ----------

func TestApplyRepairsDerivedBlockNamedLikeItsSource(t *testing.T) {
	// Older stool read "Host x # timeweb" as the name "x # timeweb" and, on
	// sync, derived "Host x # timeweb-acme" for it — which ssh reads as a
	// second "x". Apply must re-create it under a real derived name and
	// leave the hand-written block alone.
	t.Setenv("HOME", t.TempDir())
	handWritten := "Host x # timeweb\nHostName 9.9.9.9\nUser root\n"
	writeSSHConfigFile(t, handWritten+"\n# >>> stool managed >>>\nHost x # timeweb-acme\n    # stool:canonical x # timeweb\n    HostName 9.9.9.9\n    User root\n    IdentityFile ~/.ssh/acme\n# <<< stool managed <<<\n")
	s := &store.Store{Projects: []store.Project{{Name: "acme",
		Domains: []store.Domain{{Host: "a.com", SSHHostName: "x # timeweb"}},
		Hosts:   []store.SyncedHost{{Alias: "x # timeweb", HostName: "9.9.9.9", User: "root"}},
	}}}
	s.Projects[0].NormalizeHostRefs() // as Load / readProjectFile do
	p := &s.Projects[0]

	notes := ApplySyncedHosts(s, p, nil)

	got := readSSHConfigRaw(t)
	if !strings.HasPrefix(got, handWritten) {
		t.Fatalf("hand-written block touched:\n%s", got)
	}
	hosts, _ := sshconfig.ListHosts()
	var derived []sshconfig.HostEntry
	for _, h := range hosts {
		if h.Canonical != "" {
			derived = append(derived, h)
		}
	}
	if len(hosts) != 2 || len(derived) != 1 || derived[0].Alias != "x-acme" || derived[0].Canonical != "x" {
		t.Fatalf("want one hand-written x + derived x-acme, got %+v\n%s", hosts, got)
	}
	if derived[0].IdentityFile != "~/.ssh/acme" {
		t.Fatal("the derived block's local IdentityFile must survive the repair")
	}
	if len(notes) == 0 {
		t.Fatal("the repair must be reported")
	}

	// Idempotent: a second apply changes nothing.
	before := readSSHConfigRaw(t)
	ApplySyncedHosts(s, p, nil)
	if readSSHConfigRaw(t) != before {
		t.Fatalf("second apply changed the config:\n%s", readSSHConfigRaw(t))
	}
}
