package ui

// The TUI shares data.json with other stool processes — chiefly the CLI,
// driven by a GUI front-end. Every save goes through m.save, which takes the
// data lock and merges instead of overwriting when the file changed behind
// our back; a periodic tick (and every key press) folds outside changes
// into memory so they show up and become the base of the next edit.

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/store"
)

// diskState remembers data.json as this TUI last wrote or read it. Shared
// by pointer: Model is copied by value on every Update.
type diskState struct {
	hash [sha256.Size]byte
}

const diskWatchInterval = 2 * time.Second

type diskWatchTickMsg struct{}

func diskWatchTick() tea.Cmd {
	return tea.Tick(diskWatchInterval, func(time.Time) tea.Msg { return diskWatchTickMsg{} })
}

// readDisk returns data.json's raw content and parsed form; ok is false
// when it is missing or unreadable (nothing to merge then).
func readDisk() (raw []byte, s *store.Store, ok bool) {
	path, err := store.Path()
	if err != nil {
		return nil, nil, false
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		return nil, nil, false
	}
	var parsed store.Store
	if json.Unmarshal(raw, &parsed) != nil {
		return nil, nil, false
	}
	return raw, &parsed, true
}

// diskChanged reports whether data.json differs from what this TUI last
// wrote or read, returning the file's current content when it does.
func (m *Model) diskChanged() (*diskSnapshot, bool) {
	m.ensureDiskState()
	raw, s, ok := readDisk()
	if !ok || sha256.Sum256(raw) == m.disk.hash {
		return nil, false
	}
	return &diskSnapshot{raw: raw, store: s}, true
}

type diskSnapshot struct {
	raw   []byte
	store *store.Store
}

// save writes the store under the data lock. If another process wrote
// data.json since we last looked (mid-way through the current action), it
// writes the merge of both instead, leaving memory alone — domain pointers
// held by the running action must stay valid; the next refresh folds the
// merged file into memory.
func (m *Model) save() {
	if release, err := store.Lock(store.LockTimeout); err == nil {
		defer release()
	}
	if snap, changed := m.diskChanged(); changed {
		merged := copyStore(m.store)
		core.MergeStores(m.baselineProjects, merged, snap.store)
		_ = merged.Save()
		return
	}
	_ = m.store.Save()
	m.recordDisk()
}

// ensureDiskState initializes the tracking state for models built without
// NewModel (tests construct bare Models).
func (m *Model) ensureDiskState() {
	if m.disk == nil {
		m.disk = &diskState{}
	}
	if m.baselineProjects == nil {
		m.baselineProjects = map[string]string{}
	}
}

// recordDisk marks the current memory as what data.json holds.
func (m *Model) recordDisk() {
	m.ensureDiskState()
	if raw, _, ok := readDisk(); ok {
		m.disk.hash = sha256.Sum256(raw)
	}
	setBaseline(m.baselineProjects, m.store)
}

// refreshFromDisk folds outside changes to data.json into memory. Call it
// only where no action holds domain pointers (top of Update).
func (m *Model) refreshFromDisk() {
	if snap, changed := m.diskChanged(); changed {
		m.mergeStoreFromDisk(snap.store, snap.raw)
	}
}

// adoptDisk records data.json as the state this model was built from, if
// it really is (main loads the store just before building the model).
func (m *Model) adoptDisk() {
	raw, s, ok := readDisk()
	if ok && storeFingerprint(s) == storeFingerprint(m.store) {
		m.disk.hash = sha256.Sum256(raw)
	}
}

// Save writes the store, merging with changes other stool processes made
// meanwhile. For main, after the program exits.
func (m *Model) Save() { m.save() }

// RefreshFromDisk folds in changes other stool processes made. For main,
// after the program exits and before the final sync.
func (m *Model) RefreshFromDisk() { m.refreshFromDisk() }

// setBaseline records every project of s as the merge base.
func setBaseline(base map[string]string, s *store.Store) {
	for k := range base {
		delete(base, k)
	}
	for i := range s.Projects {
		base[s.Projects[i].Name] = projectFingerprint(&s.Projects[i])
	}
}

func storeFingerprint(s *store.Store) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func copyStore(s *store.Store) *store.Store {
	var c store.Store
	_ = json.Unmarshal([]byte(storeFingerprint(s)), &c)
	return &c
}

// reresolvePointers re-points every held project/domain pointer after the
// store's slices were rebuilt by a merge (they would otherwise keep
// pointing into the old arrays, and edits through them would be lost).
func (m *Model) reresolvePointers() {
	if m.curProject != nil {
		m.curProject = m.store.FindProject(m.curProject.Name)
		if m.curProject == nil {
			m.screen = screenProjects
			m.projCursor = 0
		}
	}
	find := func(d *store.Domain) *store.Domain {
		if d == nil || m.curProject == nil {
			return nil
		}
		return m.curProject.FindDomain(d.Host)
	}
	m.cardDomain = find(m.cardDomain)
	m.connectDomain = find(m.connectDomain)
	m.secretDomain = find(m.secretDomain)
	m.formForDomain = find(m.formForDomain)
	var targets []*store.Domain
	for _, d := range m.toolTargets {
		if nd := find(d); nd != nil {
			targets = append(targets, nd)
		}
	}
	m.toolTargets = targets
	if m.cardDomain == nil && m.screen == screenDomainCard {
		m.screen = screenDomains
	}
	if m.curProject != nil {
		m.rebuildRows()
	}
	if m.projCursor > len(m.store.Projects) {
		m.projCursor = len(m.store.Projects)
	}
}
