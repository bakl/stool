package gitsync

// Three-way merge semantics for concurrently edited projects. The base is
// what both sides last agreed on; with it, deletions are distinguishable
// from additions — a union-style merge would resurrect every deleted domain.

import (
	"testing"
	"time"

	"github.com/bakl/stool/internal/store"
)

func proj(hosts ...string) *store.Project {
	p := &store.Project{Name: "p"}
	for _, h := range hosts {
		p.Domains = append(p.Domains, store.Domain{Host: h})
	}
	return p
}

func hostsOf(p *store.Project) []string {
	var out []string
	for _, d := range p.Domains {
		out = append(out, d.Host)
	}
	return out
}

func assertHosts(t *testing.T, p *store.Project, want ...string) {
	t.Helper()
	got := hostsOf(p)
	if len(got) != len(want) {
		t.Fatalf("hosts = %v, want %v", got, want)
	}
	seen := map[string]bool{}
	for _, h := range got {
		seen[h] = true
	}
	for _, h := range want {
		if !seen[h] {
			t.Fatalf("hosts = %v, want %v", got, want)
		}
	}
}

func TestMerge3RemoteDeletionPropagates(t *testing.T) {
	// The other machine deleted "gone.com"; we didn't touch it → it must
	// stay deleted, not be resurrected from our copy.
	base := proj("keep.com", "gone.com")
	local := proj("keep.com", "gone.com")
	remote := proj("keep.com")
	assertHosts(t, MergeProjects3(base, local, remote), "keep.com")
}

func TestMerge3LocalDeletionSticks(t *testing.T) {
	// We deleted "gone.com"; the remote still has it (hasn't seen our push
	// yet) → our deletion wins, ready to be pushed.
	base := proj("keep.com", "gone.com")
	local := proj("keep.com")
	remote := proj("keep.com", "gone.com")
	assertHosts(t, MergeProjects3(base, local, remote), "keep.com")
}

func TestMerge3AdditionsFromBothSidesSurvive(t *testing.T) {
	base := proj("a.com")
	local := proj("a.com", "local-new.com")
	remote := proj("a.com", "remote-new.com")
	assertHosts(t, MergeProjects3(base, local, remote),
		"a.com", "local-new.com", "remote-new.com")
}

func TestMerge3ConcurrentEditNewerWins(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	now := time.Now()

	base := proj("a.com")
	local := proj("a.com")
	remote := proj("a.com")
	local.Domains[0].Comment = "old local"
	local.Domains[0].UpdatedAt = old
	remote.Domains[0].Comment = "new remote"
	remote.Domains[0].UpdatedAt = now

	got := MergeProjects3(base, local, remote)
	if got.Domains[0].Comment != "new remote" {
		t.Fatalf("newer edit must win, got %q", got.Domains[0].Comment)
	}

	// And the other way round: newer local edit beats older remote state.
	local.Domains[0].Comment = "new local"
	local.Domains[0].UpdatedAt = now.Add(time.Minute)
	got = MergeProjects3(base, local, remote)
	if got.Domains[0].Comment != "new local" {
		t.Fatalf("newer local edit must win, got %q", got.Domains[0].Comment)
	}
}

func TestMerge3ProbeDoesNotBeatUserEdit(t *testing.T) {
	// Machine A edits the comment; machine B merely re-checked TLS a bit
	// LATER. A probe is not a user edit: the comment must still propagate —
	// and B's fresher TLS data must survive alongside it.
	t0 := time.Now().Add(-time.Hour)
	t1 := time.Now().Add(-30 * time.Minute) // A's comment edit
	t2 := time.Now().Add(-10 * time.Minute) // B's TLS probe (after the edit)
	valid := true

	base := proj("a.com")
	base.Domains[0].LastChecked = t0

	local := proj("a.com") // B: no edits, fresh probe
	local.Domains[0].LastChecked = t2
	local.Domains[0].TLSValid = &valid

	remote := proj("a.com") // A: the comment edit
	remote.Domains[0].Comment = "hello from A"
	remote.Domains[0].UpdatedAt = t1
	remote.Domains[0].LastChecked = t0

	got := MergeProjects3(base, local, remote)
	d := got.Domains[0]
	if d.Comment != "hello from A" {
		t.Fatalf("a TLS probe must not suppress a real edit: comment=%q", d.Comment)
	}
	if d.TLSValid == nil || !*d.TLSValid || !d.LastChecked.Equal(t2) {
		t.Errorf("fresher probe data must survive the merge: %+v", d)
	}
}

func TestMerge3NoBaseFallsBackToUnion(t *testing.T) {
	// Without a base (first contact) deletions are indistinguishable from
	// additions — union is the only safe choice.
	local := proj("a.com", "b.com")
	remote := proj("a.com", "c.com")
	assertHosts(t, MergeProjects3(nil, local, remote), "a.com", "b.com", "c.com")
}
