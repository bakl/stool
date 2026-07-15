package gitsync

// Two-level sync: the whole config (~/.config/stool) and individual
// projects can each have their own remote, at the same time. A project's
// remote is recorded in the project itself (SyncRemote, synced globally), so
// a second machine picks it up automatically. Project repos live under
// project-sync/ inside the config dir and are ignored by the global repo.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bakl/stool/internal/store"
)

func initBare(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("bare init: %v %s", err, out)
	}
	return bare
}

func TestProjectSyncTwoMachines(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	bareP := initBare(t)

	// -- Machine A: a project with data and a project-level remote. --
	homeA := newHome(t, "")
	sA := &store.Store{Projects: []store.Project{{
		Name:       "Web",
		SyncRemote: bareP,
		Domains:    []store.Domain{{Host: "a.com", IP: "1.1.1.1"}},
	}}}
	if err := sA.Save(); err != nil {
		t.Fatal(err)
	}
	merged, _, err := SyncProject(&sA.Projects[0])
	if err != nil {
		t.Fatalf("project sync on A: %v", err)
	}
	if merged.Name != "Web" || len(merged.Domains) != 1 {
		t.Fatalf("merged project wrong: %+v", merged)
	}

	// -- Machine B: same project configured with the same remote → remote
	// already has data → adopt it. --
	newHome(t, "")
	sB := &store.Store{Projects: []store.Project{{Name: "Web", SyncRemote: bareP}}}
	if err := sB.Save(); err != nil {
		t.Fatal(err)
	}
	pb := &sB.Projects[0]
	hasData, branch, err := ProjectRemoteHasData(pb)
	if err != nil {
		t.Fatal(err)
	}
	if !hasData {
		t.Fatal("remote must report existing project data")
	}
	adopted, err := AdoptProject(pb.Name, branch)
	if err != nil {
		t.Fatal(err)
	}
	if len(adopted.Domains) != 1 || adopted.Domains[0].Host != "a.com" {
		t.Fatalf("adopted project wrong: %+v", adopted)
	}
	sB.Projects[0] = *adopted
	sB.Projects[0].SyncRemote = bareP

	// -- B adds a domain and syncs; A picks it up on its next sync. --
	sB.Projects[0].Domains = append(sB.Projects[0].Domains, store.Domain{Host: "b.com"})
	if _, _, err := SyncProject(&sB.Projects[0]); err != nil {
		t.Fatalf("project sync on B: %v", err)
	}

	t.Setenv("HOME", homeA)
	merged, _, err = SyncProject(&sA.Projects[0])
	if err != nil {
		t.Fatalf("second sync on A: %v", err)
	}
	if len(merged.Domains) != 2 {
		t.Fatalf("A did not receive B's domain: %+v", merged.Domains)
	}
}

func TestBothLevelsConfiguredSimultaneously(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	bareG := initBare(t)
	bareP := initBare(t)

	newHome(t, "")
	s := &store.Store{Projects: []store.Project{{
		Name: "Web", SyncRemote: bareP,
		Domains: []store.Domain{{Host: "a.com"}},
	}}}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	// Configure BOTH levels and sync both.
	if err := SetRemote(bareG); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(); err != nil {
		t.Fatalf("global sync: %v", err)
	}
	if _, _, err := SyncProject(&s.Projects[0]); err != nil {
		t.Fatalf("project sync: %v", err)
	}
	if _, err := Sync(); err != nil { // global again, after project repo exists
		t.Fatalf("global re-sync with project repo present: %v", err)
	}

	// The global repo must NOT track the nested project repos.
	home, _ := os.UserHomeDir()
	cfg := filepath.Join(home, ".config", "stool")
	out, err := exec.Command("git", "-C", cfg, "ls-files").CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "project-sync/") {
		t.Fatalf("global repo must ignore project-sync/:\n%s", out)
	}
	// But data.json (containing the project, incl. SyncRemote) IS tracked.
	if !strings.Contains(string(out), "data.json") {
		t.Fatalf("global repo must track data.json:\n%s", out)
	}
}

func TestConcurrentSyncsAreSerialized(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	// Two syncs of the same project racing used to interleave their git
	// pulls and die with "fatal: Cannot rebase onto multiple branches"
	// (both write the shared FETCH_HEAD). They must serialize.
	bare := initBare(t)
	newHome(t, "")
	p := &store.Project{Name: "p", SyncRemote: bare,
		Domains: []store.Domain{{Host: "a.com"}}}
	if _, _, err := SyncProject(p); err != nil {
		t.Fatal(err)
	}

	const n = 4
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			cp := *p
			cp.Domains = append([]store.Domain(nil), p.Domains...)
			cp.Domains = append(cp.Domains, store.Domain{Host: fmt.Sprintf("d%d.com", i)})
			_, _, err := SyncProject(&cp)
			errs <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Errorf("concurrent sync %d failed: %v", i, err)
		}
	}
}

func TestImportProjectFromRemote(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	bareP := initBare(t)

	// Someone publishes a project and shares the URL…
	newHome(t, "")
	seed := &store.Store{Projects: []store.Project{{
		Name: "Shared", SyncRemote: bareP,
		Domains: []store.Domain{{Host: "a.com"}, {Host: "b.com"}},
	}}}
	if err := seed.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SyncProject(&seed.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// …and on a fresh machine the URL alone is enough to import it.
	newHome(t, "")
	p, err := ImportProject(bareP)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Shared" || len(p.Domains) != 2 {
		t.Fatalf("imported project wrong: %+v", p)
	}
	if p.SyncRemote != bareP {
		t.Fatalf("import must configure SyncRemote, got %q", p.SyncRemote)
	}
	// The imported project keeps syncing through the normal machinery.
	p.Domains = append(p.Domains, store.Domain{Host: "c.com"})
	merged, _, err := SyncProject(p)
	if err != nil {
		t.Fatalf("sync after import: %v", err)
	}
	if len(merged.Domains) != 3 {
		t.Fatalf("post-import sync lost data: %+v", merged.Domains)
	}

	// An empty remote must fail with a clear error.
	if _, err := ImportProject(initBare(t)); err == nil {
		t.Fatal("importing from an empty remote must error")
	}
}

func TestStartupSyncProjectsPullsUpdates(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	bareP := initBare(t)

	// Seed the remote from a throwaway home.
	newHome(t, "")
	seed := &store.Store{Projects: []store.Project{{
		Name: "Web", SyncRemote: bareP,
		Domains: []store.Domain{{Host: "a.com"}, {Host: "b.com"}},
	}}}
	if err := seed.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SyncProject(&seed.Projects[0]); err != nil {
		t.Fatal(err)
	}

	// A machine with a STALE copy of the project: startup sync updates it.
	newHome(t, "")
	s := &store.Store{Projects: []store.Project{{
		Name: "Web", SyncRemote: bareP,
		Domains: []store.Domain{{Host: "a.com"}},
	}}}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	changed, notes := SyncProjects(s)
	if len(notes) != 0 {
		t.Fatalf("unexpected notes: %v", notes)
	}
	if !changed {
		t.Fatal("startup sync must report the store changed")
	}
	if got := len(s.FindProject("Web").Domains); got != 2 {
		t.Fatalf("stale project not updated: %d domains", got)
	}

	// No SyncRemote → untouched, no repo created.
	s2 := &store.Store{Projects: []store.Project{{Name: "Local"}}}
	if changed, _ := SyncProjects(s2); changed {
		t.Fatal("projects without SyncRemote must be left alone")
	}
}
