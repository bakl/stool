package ui

// A running TUI and the CLI (driven by a GUI) share data.json. These tests
// play the CLI's part by editing the file directly, the way another stool
// process would, and check the TUI neither misses nor overwrites it.

import (
	"testing"

	"github.com/bakl/stool/internal/store"
)

// externalEdit loads data.json, applies fn and saves — another process's
// read-modify-write cycle.
func externalEdit(t *testing.T, fn func(s *store.Store)) {
	t.Helper()
	s, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	fn(s)
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
}

func onDisk(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func tick(m Model) Model {
	res, _ := m.Update(diskWatchTickMsg{})
	return res.(Model)
}

func TestTUIPicksUpExternalAddition(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	m.save()

	externalEdit(t, func(s *store.Store) {
		s.FindProject("p").AddDomain(store.Domain{Host: "b.com"}).Touch()
	})
	m = tick(m)

	if m.curProject.FindDomain("b.com") == nil {
		t.Fatal("domain added by another stool process not picked up")
	}
	found := false
	for _, r := range m.rows {
		if r.domain != nil && r.domain.Host == "b.com" {
			found = true
		}
	}
	if !found {
		t.Fatal("picked-up domain not shown in the list")
	}
}

func TestKeyPressPicksUpExternalChangeBeforeActing(t *testing.T) {
	// The user deletes a.com while another process just added b.com: the
	// TUI's save must not resurrect the old file content and drop b.com.
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	m.save()
	externalEdit(t, func(s *store.Store) {
		s.FindProject("p").AddDomain(store.Domain{Host: "b.com"}).Touch()
	})

	m = press(t, m, "d", "y") // delete the domain under the cursor (a.com)

	disk := onDisk(t).FindProject("p")
	if disk.FindDomain("b.com") == nil {
		t.Fatal("TUI save overwrote a domain added by another process")
	}
	if disk.FindDomain("a.com") != nil || m.curProject.FindDomain("a.com") != nil {
		t.Fatal("the TUI's own delete was lost")
	}
}

func TestSaveRacingExternalWriteMergesBoth(t *testing.T) {
	// An external write lands mid-action (after the key-press refresh,
	// before the save): the save must write the merge of both.
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	m.save()
	externalEdit(t, func(s *store.Store) {
		s.FindProject("p").AddDomain(store.Domain{Host: "b.com"}).Touch()
	})

	d := m.curProject.FindDomain("a.com")
	d.Comment = "edited in TUI"
	d.Touch()
	m.save()

	disk := onDisk(t).FindProject("p")
	if disk.FindDomain("b.com") == nil {
		t.Fatal("racing save dropped the external addition")
	}
	if got := disk.FindDomain("a.com"); got == nil || got.Comment != "edited in TUI" {
		t.Fatalf("racing save dropped the TUI's own edit: %+v", got)
	}
	// Memory catches up on the next refresh.
	m = tick(m)
	if m.curProject.FindDomain("b.com") == nil {
		t.Fatal("memory did not fold in the merged file")
	}
}

func TestExternalDeletionPropagates(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com"}, store.Domain{Host: "b.com"})
	m.save()
	externalEdit(t, func(s *store.Store) { s.FindProject("p").RemoveDomain("b.com") })

	m = tick(m)
	if m.curProject.FindDomain("b.com") != nil {
		t.Fatal("domain deleted by another process still in memory")
	}
	m.save()
	if onDisk(t).FindProject("p").FindDomain("b.com") != nil {
		t.Fatal("TUI resurrected a domain deleted by another process")
	}
}

func TestHeldDomainPointerSurvivesRefresh(t *testing.T) {
	// The domain card holds a pointer into the project's domain slice; a
	// merge that rebuilds the slice must re-point it, or the next edit made
	// through the card is silently lost.
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	m.save()
	m = press(t, m, "enter") // open the card for a.com
	if m.screen != screenDomainCard || m.cardDomain == nil {
		t.Fatalf("expected the domain card, got screen %v", m.screen)
	}
	externalEdit(t, func(s *store.Store) {
		s.FindProject("p").AddDomain(store.Domain{Host: "b.com"}).Touch()
	})
	m = tick(m)

	if m.cardDomain != m.curProject.FindDomain("a.com") {
		t.Fatal("card pointer not re-resolved after the merge")
	}
}

func TestOwnSaveIsNotSeenAsExternal(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	m.save()
	if _, changed := (&m).diskChanged(); changed {
		t.Fatal("the TUI's own write must not count as an external change")
	}
}
