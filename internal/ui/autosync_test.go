package ui

// Auto-sync: a project with a SyncRemote must push its changes BY ITSELF
// while the app runs (background tick), not only on quit. These tests drive
// the tick machinery directly: dueProjectSyncCmds detects changed projects
// and produces sync commands; running the command yields gitSyncDoneMsg
// which folds the merged result back and remembers the synced state.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/store"
)

func initBareUI(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("bare init: %v %s", err, out)
	}
	return bare
}

func remoteProjectJSON(t *testing.T, bare string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", bare, "show", "main:project.json").CombinedOutput()
	if err != nil {
		t.Fatalf("reading remote project.json: %v %s", err, out)
	}
	return string(out)
}

func TestAutoSyncPushesDomainAddedMidSession(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	bare := initBareUI(t)

	// Project sync configured and published (what the UI's set-remote flow
	// does), snapshots seeded as after startup.
	p := m.curProject
	p.SyncRemote = bare
	if _, _, err := gitsync.SyncProject(p); err != nil {
		t.Fatal(err)
	}
	(&m).seedSyncSnapshots()

	// Nothing changed yet → the tick must produce no work.
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 0 {
		t.Fatalf("no changes, but got %d sync cmds", len(cmds))
	}

	// The user adds a domain mid-session…
	p.Domains = append(p.Domains, store.Domain{Host: "new.com"})
	m.store.Save()

	// …and the next tick must notice and sync WITHOUT quitting the app.
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 sync cmd after a change, got %d", len(cmds))
	}
	res, _ := m.Update(cmds[0]()) // run the sync, feed the result back
	m = res.(Model)

	if !strings.Contains(remoteProjectJSON(t, bare), "new.com") {
		t.Fatal("remote did not receive the domain added mid-session")
	}

	// Synced state remembered → the next tick is quiet again.
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 0 {
		t.Fatalf("already synced, but got %d sync cmds", len(cmds))
	}
}

func TestAutoSyncSkipsProjectsWithoutRemoteAndInflight(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	(&m).seedSyncSnapshots()

	// No SyncRemote anywhere → never any work.
	m.curProject.Domains = append(m.curProject.Domains, store.Domain{Host: "b.com"})
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 0 {
		t.Fatalf("project without remote must not sync, got %d cmds", len(cmds))
	}

	// With a remote and a change, but a sync already in flight → no
	// duplicate command until the first one reports back.
	bare := initBareUI(t)
	m.curProject.SyncRemote = bare
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	if dup := (&m).dueProjectSyncCmds(); len(dup) != 0 {
		t.Fatalf("in-flight project must not sync twice, got %d cmds", len(dup))
	}
	// Completing the sync clears the in-flight mark.
	res, _ := m.Update(cmds[0]())
	m = res.(Model)
	if m.syncInflight[m.curProject.Name] {
		t.Fatal("inflight mark must clear after the sync finishes")
	}
}

func TestHeartbeatPullsRemoteChangesWithoutLocalEdits(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)

	// Machine A publishes the project.
	t.Setenv("HOME", t.TempDir())
	pa := &store.Project{Name: "p", SyncRemote: bare, Domains: []store.Domain{{Host: "a.com"}}}
	if _, _, err := gitsync.SyncProject(pa); err != nil {
		t.Fatal(err)
	}

	// Machine B adopts it and sits IDLE (no local edits at all).
	homeB := t.TempDir()
	t.Setenv("HOME", homeB)
	sB := &store.Store{Projects: []store.Project{{Name: "p", SyncRemote: bare}}}
	merged, _, err := gitsync.SyncProject(&sB.Projects[0])
	if err != nil {
		t.Fatal(err)
	}
	sB.Projects[0] = *merged
	m := NewModel(sB)

	// A pushes domain6…
	homeA2 := t.TempDir()
	t.Setenv("HOME", homeA2)
	pa2 := &store.Project{Name: "p", SyncRemote: bare}
	if m2, _, err := gitsync.SyncProject(pa2); err != nil {
		t.Fatal(err)
	} else {
		*pa2 = *m2
		pa2.SyncRemote = bare
	}
	pa2.Domains = append(pa2.Domains, store.Domain{Host: "domain6.com"})
	if _, _, err := gitsync.SyncProject(pa2); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeB)

	// …B hasn't changed anything, so a plain change-check is quiet. But once
	// the heartbeat interval passes, the tick must PULL anyway — otherwise an
	// idle client never learns about other machines' pushes.
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 0 {
		t.Fatalf("no local changes and fresh heartbeat — expected quiet, got %d cmds", len(cmds))
	}
	m.lastProjSync["p"] = time.Now().Add(-2 * projectPullInterval)
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("heartbeat overdue — expected 1 pull cmd, got %d", len(cmds))
	}
	res, _ := m.Update(cmds[0]())
	m = res.(Model)

	if m.store.FindProject("p").FindDomain("domain6.com") == nil {
		t.Fatal("idle client did not receive the other machine's domain")
	}
	// Heartbeat updated → quiet again.
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 0 {
		t.Fatalf("just pulled — expected quiet, got %d cmds", len(cmds))
	}
}

func TestDeletePropagatesToIdleClient(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)

	// Machine A publishes a project with two domains.
	t.Setenv("HOME", t.TempDir())
	pa := &store.Project{Name: "p", SyncRemote: bare,
		Domains: []store.Domain{{Host: "keep.com"}, {Host: "domain6.com"}}}
	if _, _, err := gitsync.SyncProject(pa); err != nil {
		t.Fatal(err)
	}

	// Machine B adopts and idles.
	homeB := t.TempDir()
	t.Setenv("HOME", homeB)
	sB := &store.Store{Projects: []store.Project{{Name: "p", SyncRemote: bare}}}
	merged, _, err := gitsync.SyncProject(&sB.Projects[0])
	if err != nil {
		t.Fatal(err)
	}
	sB.Projects[0] = *merged
	m := NewModel(sB)

	// A deletes domain6 and pushes.
	t.Setenv("HOME", t.TempDir())
	pa2 := &store.Project{Name: "p", SyncRemote: bare}
	if m2, _, err := gitsync.SyncProject(pa2); err != nil {
		t.Fatal(err)
	} else {
		*pa2 = *m2
		pa2.SyncRemote = bare
	}
	pa2.Domains = []store.Domain{{Host: "keep.com"}}
	if _, _, err := gitsync.SyncProject(pa2); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", homeB)

	// B's heartbeat pull must REMOVE domain6, not resurrect it.
	m.lastProjSync["p"] = time.Now().Add(-2 * projectPullInterval)
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 heartbeat cmd, got %d", len(cmds))
	}
	res, _ := m.Update(cmds[0]())
	m = res.(Model)

	p := m.store.FindProject("p")
	if p.FindDomain("domain6.com") != nil {
		t.Fatal("deleted domain resurrected on the idle client")
	}
	if p.FindDomain("keep.com") == nil {
		t.Fatal("surviving domain lost")
	}
	// And B must NOT push the resurrection back: state matches the remote.
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 0 {
		t.Fatalf("nothing changed locally — expected quiet, got %d cmds (resurrection push?)", len(cmds))
	}
}

func TestSyncErrorIsVisibleToUser(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	// A remote that cannot exist → the background sync fails.
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	p := m.curProject
	p.SyncRemote = filepath.Join(t.TempDir(), "no-such-remote.git")
	(&m).seedSyncSnapshots()
	p.Domains = append(p.Domains, store.Domain{Host: "b.com"}) // trigger a sync

	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	res, _ := m.Update(cmds[0]()) // fails
	m = res.(Model)

	// The error must be REMEMBERED, not dropped because no screen was open.
	if m.syncLastErr[p.Name] == "" {
		t.Fatal("background sync error was dropped — user can never see it")
	}
	// The domains header must show the reason, not just "error".
	if view := m.viewDomains(); !strings.Contains(view, "sync error") {
		t.Errorf("header must show the sync error state:\n%s", view)
	}
	// Opening the project's git sync screen must show the full error.
	(&m).openGitSync(p.Name)
	if !strings.Contains(m.gitNote, "✗") {
		t.Errorf("git sync screen must surface the last error, gitNote=%q", m.gitNote)
	}
	// A later successful state clears it (simulate success delivery).
	res, _ = m.Update(gitSyncDoneMsg{scope: p.Name, summary: "ok", merged: p})
	m = res.(Model)
	if m.syncLastErr[p.Name] != "" {
		t.Error("successful sync must clear the remembered error")
	}
}

func TestEveryUserMutationStampsUpdatedAt(t *testing.T) {
	// Every user-visible edit must bump UpdatedAt — an unstamped change ties
	// in the merge, loses to the other machine's copy and ping-pongs forever.

	// Toggle password auth from the card: the TOGGLED domain itself must be
	// stamped (not only its same-target siblings).
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1"})
	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "Toggle password auth")
	if !d.SSHPasswordAuth {
		t.Fatal("toggle did not flip the flag")
	}
	if d.UpdatedAt.IsZero() {
		t.Error("toggling password auth must stamp the toggled domain")
	}

	// The connect wizard: SSHUserAsked + password-auth choice must stamp.
	m2 := newFlowModel(t, store.Domain{Host: "c.com", IP: "3.3.3.3"})
	d2 := m2.curProject.FindDomain("c.com")
	res, _ := m2.startConnect(d2)
	m2 = res.(Model)
	m2, _ = pressCmd(t, m2, "enter") // stage 0: keep user
	m2, _ = pressCmd(t, m2, "enter") // stage 1: auth stays off → connect
	if !d2.SSHUserAsked {
		t.Fatal("wizard did not mark SSHUserAsked")
	}
	if d2.UpdatedAt.IsZero() {
		t.Error("the wizard's SSHUserAsked change must stamp the domain")
	}

	// normalizeSSHLink demotion must stamp (it changes the synced fields).
	t.Setenv("HOME", t.TempDir())
	writeSSHConfig(t, "Host h\n    HostName 5.5.5.5\n")
	d3 := &store.Domain{Host: "x.com", IP: "5.5.5.5", SSHOverride: "h"}
	if !normalizeSSHLink(d3) {
		t.Fatal("expected the redundant pin to demote")
	}
	if d3.UpdatedAt.IsZero() {
		t.Error("normalizeSSHLink must stamp the domain it rewrites")
	}
}

func TestDomainsHeaderShowsSyncState(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com"})

	// Not synced → no sync line.
	if view := m.viewDomains(); strings.Contains(view, "sync") {
		t.Errorf("unsynced project must not show a sync line:\n%s", view)
	}

	// Synced → header shows the sync state and the last-change time.
	m.curProject.SyncRemote = "git@example.com:x.git"
	m.curProject.Domains[0].UpdatedAt = time.Now().Add(-5 * time.Minute)
	(&m).seedSyncSnapshots()
	view := m.viewDomains()
	if !strings.Contains(view, "sync") {
		t.Fatalf("synced project must show sync info in the header:\n%s", view)
	}
	if !strings.Contains(view, "last change") {
		t.Errorf("header must show the last-change time:\n%s", view)
	}

	// Pending local changes → the state says so.
	m.curProject.Domains = append(m.curProject.Domains, store.Domain{Host: "b.com"})
	if view := m.viewDomains(); !strings.Contains(view, "pending") {
		t.Errorf("un-pushed changes must show as pending:\n%s", view)
	}

	// While a sync runs → say that.
	m.syncInflight[m.curProject.Name] = true
	if view := m.viewDomains(); !strings.Contains(view, "syncing") {
		t.Errorf("in-flight sync must show as syncing:\n%s", view)
	}
}

func TestSyncFoldMergesConcurrentLocalEdit(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	bare := initBareUI(t)
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	p := m.curProject
	p.SyncRemote = bare
	if _, _, err := gitsync.SyncProject(p); err != nil {
		t.Fatal(err)
	}
	(&m).seedSyncSnapshots()
	m.lastProjSync[p.Name] = time.Now()

	// A sync starts (snapshot taken)…
	p.Domains = append(p.Domains, store.Domain{Host: "in-flight.com"})
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	msg := cmds[0]() // sync runs with the snapshot

	// …and WHILE it runs the user adds another domain.
	p.Domains = append(p.Domains, store.Domain{Host: "concurrent.com"})

	res, _ := m.Update(msg)
	m = res.(Model)

	got := m.store.FindProject(p.Name)
	if got.FindDomain("concurrent.com") == nil {
		t.Fatal("folding the sync result destroyed a concurrent local edit")
	}
	if got.FindDomain("in-flight.com") == nil {
		t.Fatal("synced domain lost in the fold")
	}
	// The concurrent edit isn't on the remote yet → the next check must
	// schedule another push.
	if cmds := (&m).dueProjectSyncCmds(); len(cmds) != 1 {
		t.Fatalf("concurrent edit must trigger a follow-up sync, got %d cmds", len(cmds))
	}
}

func TestGlobalPullDoneMergesDiskIntoStore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := &store.Store{Projects: []store.Project{{Name: "X", Domains: []store.Domain{{Host: "a.com"}}}}}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	m := NewModel(s)

	// The background global pull rewrote data.json (remote had more), while
	// the user meanwhile added a domain in memory.
	disk := &store.Store{Projects: []store.Project{
		{Name: "X", Domains: []store.Domain{{Host: "a.com"}, {Host: "b.com"}}},
		{Name: "Y", Domains: []store.Domain{{Host: "y.com"}}},
	}}
	if err := disk.Save(); err != nil {
		t.Fatal(err)
	}
	m.store.Projects[0].Domains = append(m.store.Projects[0].Domains, store.Domain{Host: "typed-meanwhile.com"})

	res, _ := m.Update(globalPullDoneMsg{})
	m = res.(Model)

	x := m.store.FindProject("X")
	for _, want := range []string{"a.com", "b.com", "typed-meanwhile.com"} {
		if x.FindDomain(want) == nil {
			t.Errorf("project X lost %s after the background pull merge: %+v", want, x.Domains)
		}
	}
	if m.store.FindProject("Y") == nil {
		t.Error("project pulled from the remote is missing after the merge")
	}
}

func TestImportProjectViaUI(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	// Someone publishes a project…
	bare := initBareUI(t)
	t.Setenv("HOME", t.TempDir())
	seed := &store.Store{Projects: []store.Project{{
		Name: "Shared", SyncRemote: bare,
		Domains: []store.Domain{{Host: "s.com"}},
	}}}
	if err := seed.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitsync.SyncProject(&seed.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// …and on this machine the whole flow is: ctrl+o → paste URL → enter →
	// choose host sync → enter — including on a completely fresh install.
	t.Setenv("HOME", t.TempDir())
	m := NewModel(&store.Store{})
	m = press(t, m, "ctrl+o")
	if m.screen != screenImportProject {
		t.Fatalf("expected import screen, got %v", m.screen)
	}
	m = typeStr(t, m, bare)
	m = press(t, m, "enter") // → host-sync choice (default: yes)
	res, cmd := m.Update(keyMsg("enter"))
	m = res.(Model)
	if cmd == nil {
		t.Fatal("enter must start the import")
	}
	res, _ = m.Update(cmd()) // run the import, feed the result back
	m = res.(Model)

	p := m.store.FindProject("Shared")
	if p == nil || len(p.Domains) != 1 || p.SyncRemote != bare {
		t.Fatalf("imported project wrong: %+v", p)
	}
	if m.screen != screenDomains || m.curProject == nil || m.curProject.Name != "Shared" {
		t.Errorf("import should open the project, got screen %v", m.screen)
	}

	// Importing the same project again must be rejected, not duplicated.
	(&m).openImportProject()
	m = typeStr(t, m, bare)
	m = press(t, m, "enter") // → host-sync choice
	res, cmd = m.Update(keyMsg("enter"))
	m = res.(Model)
	res, _ = m.Update(cmd())
	m = res.(Model)
	if m.importErr == "" {
		t.Error("duplicate import must show an error")
	}
	count := 0
	for _, pr := range m.store.Projects {
		if pr.Name == "Shared" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate import created %d copies", count)
	}
}

func TestAutoSyncMergesRemoteChangesIntoStore(t *testing.T) {
	if !gitsync.Available() {
		t.Skip("git not installed")
	}
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	myHome, _ := os.UserHomeDir()
	bare := initBareUI(t)
	p := m.curProject
	p.SyncRemote = bare
	if _, _, err := gitsync.SyncProject(p); err != nil {
		t.Fatal(err)
	}
	(&m).seedSyncSnapshots()

	// Another machine pushes an extra domain (simulated via a second home).
	otherHome := t.TempDir()
	t.Setenv("HOME", otherHome)
	other := &store.Project{Name: "p", SyncRemote: bare, Domains: []store.Domain{{Host: "a.com"}}}
	if _, _, err := gitsync.SyncProject(other); err != nil { // bootstrap-adopts
		t.Fatal(err)
	}
	other.Domains = append(other.Domains, store.Domain{Host: "from-other.com"})
	if _, _, err := gitsync.SyncProject(other); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", myHome)

	// Local change too → tick syncs → merged result must contain BOTH.
	p.Domains = append(p.Domains, store.Domain{Host: "local.com"})
	cmds := (&m).dueProjectSyncCmds()
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	res, _ := m.Update(cmds[0]())
	m = res.(Model)

	got := m.store.FindProject("p")
	if got.FindDomain("from-other.com") == nil {
		t.Errorf("remote machine's domain not merged into the store: %+v", got.Domains)
	}
	if got.FindDomain("local.com") == nil {
		t.Errorf("local domain lost in the merge: %+v", got.Domains)
	}
}
