package ui

// Adversarial, key-driven tests: they simulate real keyboard flows through
// Update and assert what a user would expect. A failing test here is a found
// bug, not a broken test.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/store"
)

func keyMsg(k string) tea.KeyMsg {
	switch k {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "space":
		return tea.KeyMsg{Type: tea.KeySpace}
	case "ctrl+o":
		return tea.KeyMsg{Type: tea.KeyCtrlO}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	}
}

// press feeds keys through the full Update dispatcher, so screen transitions
// (confirm dialogs, forms, pickers) are exercised exactly like real usage.
func press(t *testing.T, m Model, keys ...string) Model {
	t.Helper()
	for _, k := range keys {
		res, _ := m.Update(keyMsg(k))
		m = res.(Model)
	}
	return m
}

// newFlowModel builds a fully initialized model (via NewModel, same as main)
// with one project containing the given domains, entered and ready.
func newFlowModel(t *testing.T, domains ...store.Domain) Model {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	s := &store.Store{Projects: []store.Project{{Name: "p", Domains: domains}}}
	m := NewModel(s)
	_ = (&m).enterProject(&s.Projects[0])
	return m
}

// writeSSHConfig writes ~/.ssh/config under the current (temp) HOME.
func writeSSHConfig(t *testing.T, content string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// --- confirm dialog ----------------------------------------------------------

func TestConfirmNThenEnterMustNotDelete(t *testing.T) {
	// On a delete confirmation the answer defaults to "No". Pressing "n"
	// means NO — it must never flip the answer to Yes.
	m := newFlowModel(t, store.Domain{Host: "keep.com"})

	m = press(t, m, "d") // ask to delete keep.com
	if m.screen != screenConfirm {
		t.Fatalf("expected confirm screen, got %v", m.screen)
	}
	m = press(t, m, "n", "enter")

	if m.curProject.FindDomain("keep.com") == nil {
		t.Fatal(`pressing "n" then enter DELETED the domain — n must mean No`)
	}
}

func TestConfirmYThenEnterDeletes(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "gone.com"})
	m = press(t, m, "d", "y", "enter")
	if m.curProject.FindDomain("gone.com") != nil {
		t.Fatal(`"y" + enter must confirm the deletion`)
	}
	// Pressing y twice must still mean Yes (y is an answer, not a toggle).
	m2 := newFlowModel(t, store.Domain{Host: "gone2.com"})
	m2 = press(t, m2, "d", "y", "y", "enter")
	if m2.curProject.FindDomain("gone2.com") != nil {
		t.Fatal(`"y" pressed twice then enter must still delete`)
	}
}

// --- duplicates ---------------------------------------------------------------

func TestNoDuplicateProjectNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := NewModel(&store.Store{})

	create := func(m Model, name string) Model {
		m.screen = screenProjects
		m.projCursor = len(m.store.Projects) // "+ new project" row
		m.input.SetValue(name)
		return press(t, m, "enter")
	}
	m = create(m, "prod")
	m = create(m, "prod")

	if got := len(m.store.Projects); got != 1 {
		t.Fatalf("creating %q twice must not duplicate it: %d projects", "prod", got)
	}
}

func TestNoDuplicateDomainCaseInsensitive(t *testing.T) {
	// DNS names are case-insensitive: "A.com" is the same domain as "a.com".
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	m.pendingHost = "A.com"
	res, _ := m.addAsDomain()
	m = res.(Model)

	if got := len(m.curProject.Domains); got != 1 {
		t.Fatalf("A.com duplicated a.com: %d domains (%+v)", got, m.curProject.Domains)
	}
}

// --- deleting an ssh host that domains still point to -------------------------

func TestDeleteSSHHostClearsDomainReferences(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "auto.com", IP: "1.1.1.1"},
		store.Domain{Host: "pinned.com", IP: "2.2.2.2"},
	)
	writeSSHConfig(t, "Host h\n    HostName 1.1.1.1\n")
	m.curProject.Domains[0].SSHHostName = "h"
	m.curProject.Domains[1].SSHOverride = "h"

	// Delete host "h" from the SSH Hosts screen path (confirm action).
	res, _ := m.askConfirm(`Delete SSH host "h"?`, "deleteSSHHost", "h", screenSSHHosts)
	m = res.(Model)
	m = press(t, m, "y", "enter")

	// No domain may keep routing to a host that no longer exists — an ssh
	// session would die with "Could not resolve hostname h".
	for _, host := range []string{"auto.com", "pinned.com"} {
		d := m.curProject.FindDomain(host)
		if got := d.EffectiveSSHHost(); got == "h" {
			t.Errorf("%s still points at deleted ssh host %q", host, got)
		}
	}
}

func TestSSHRowsShowDomainsWithDanglingAlias(t *testing.T) {
	// A domain linked to an alias that's gone from ~/.ssh/config (edited
	// externally) must still be reachable on the SSH Hosts screen via its
	// IP — otherwise it silently disappears from every group.
	m := newFlowModel(t, store.Domain{Host: "lost.com", IP: "9.9.9.9"})
	m.curProject.Domains[0].SSHOverride = "ghost" // alias not in (empty) config
	m.sshHosts = nil
	m.rebuildSSHRows()

	found := false
	for _, r := range m.sshRows {
		for _, d := range r.domains {
			if d == "lost.com" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("domain with dangling ssh alias is invisible on the SSH Hosts screen: %+v", m.sshRows)
	}
}

// --- key smoke: no panics, cursors stay in range ------------------------------

func domainsInvariants(t *testing.T, m Model, ctx string) {
	t.Helper()
	if m.domCursor < 0 || m.domCursor > len(m.rows) {
		t.Fatalf("%s: domCursor %d out of range [0,%d]", ctx, m.domCursor, len(m.rows))
	}
	if m.sshCursor < 0 || m.sshCursor > len(m.sshRows)+1 {
		t.Fatalf("%s: sshCursor %d out of range", ctx, m.sshCursor)
	}
	if m.toolCursor < 0 {
		t.Fatalf("%s: toolCursor %d negative", ctx, m.toolCursor)
	}
}

func TestDomainsScreenKeySmoke(t *testing.T) {
	seqs := [][]string{
		// filter with no matches, navigate inside it, exit both ways
		{"/", "z", "z", "z", "up", "down", "enter", "esc"},
		{"/", "z", "esc"},
		// plain navigation + selection + grouping/sorting on the way
		{"down", "down", "space", "up", "space", "g", "g", "g", "s", "s", "s"},
		// filter to one, select it, clear filter
		{"/", "b", "e", "t", "a", "enter", "space", "esc"},
		// header-adjacent: jump to top, try to act on whatever is there
		{"up", "up", "up", "up", "space", "enter", "esc"},
		// tab to ssh hosts and back
		{"tab", "up", "down", "tab"},
		// tool picker round trip (no tools installed)
		{"space", "r", "/", "z", "esc", "l", "enter", "esc", "esc", "esc"},
	}
	for i, seq := range seqs {
		m := newFlowModel(t,
			store.Domain{Host: "alpha.com", IP: "1.1.1.1", SSHHostName: "hostA"},
			store.Domain{Host: "beta.com", IP: "2.2.2.2"},
			store.Domain{Host: "gamma.com"},
		)
		// Re-add the ssh link dropped by rematch (no real config in HOME).
		m.curProject.Domains[0].SSHHostName = "hostA"
		m.rebuildRows()
		for _, k := range seq {
			res, _ := m.Update(keyMsg(k))
			m = res.(Model)
			domainsInvariants(t, m, fmt.Sprintf("seq %d after %q", i, k))
		}
	}
}

func TestEmptyProjectKeySmoke(t *testing.T) {
	m := newFlowModel(t) // zero domains
	keys := []string{"/", "z", "enter", "esc", "up", "down", "space", "r", "R", "g", "s", "esc"}
	for _, k := range keys {
		res, _ := m.Update(keyMsg(k))
		m = res.(Model)
		domainsInvariants(t, m, fmt.Sprintf("empty project after %q", k))
	}
}

func TestSSHHostsScreenKeySmoke(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "a.com", IP: "1.1.1.1"},
		store.Domain{Host: "raw.com", IP: "9.9.9.9"},
	)
	writeSSHConfig(t, "Host h1\n    HostName 1.1.1.1\n\nHost h2\n    HostName 5.5.5.5\n")
	(&m).rematchSSHHosts(m.curProject) // pick up the config written after enterProject
	m.screen = screenSSHHosts
	m.loadSSHHosts()

	keys := []string{
		"down", "down", "down", "down", "up", // walk across groups + "+ new host"
		"/", "h", "2", "enter", // filter to h2
		"esc",      // clear filter
		"c", "esc", // comment form round trip
		"enter", "esc", // edit form round trip
		"d", "esc", // delete confirm, cancel
		"down", "down", "down", "down", "enter", "esc", // "+ new host" form
		"tab", // back to domains
	}
	for _, k := range keys {
		res, _ := m.Update(keyMsg(k))
		m = res.(Model)
		domainsInvariants(t, m, fmt.Sprintf("ssh smoke after %q", k))
	}
}

func TestSSHCursorClampedAfterHostDelete(t *testing.T) {
	m := newFlowModel(t)
	writeSSHConfig(t, "Host h1\n    HostName 1.1.1.1\n\nHost h2\n    HostName 2.2.2.2\n")
	m.screen = screenSSHHosts
	m.loadSSHHosts()

	// Cursor onto the LAST host row, then delete it.
	m.sshCursor = len(m.sshRows) - 1
	if m.sshRows[m.sshCursor].isHeader {
		t.Fatal("test setup: last row is a header?")
	}
	alias := m.sshRows[m.sshCursor].host.Alias
	res, _ := m.askConfirm("del", "deleteSSHHost", alias, screenSSHHosts)
	m = res.(Model)
	m = press(t, m, "y", "enter")

	if m.sshCursor > len(m.sshRows) {
		t.Fatalf("sshCursor %d beyond rows %d after delete", m.sshCursor, len(m.sshRows))
	}
}

// --- filter + input-row interplay ---------------------------------------------

func TestUnmatchedFilterLandsOnInputRowSafely(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com"})
	// Filter that hides everything, then enter → the only row left is the
	// add-domain input row; typing must go into the input, not trigger
	// shortcuts like d(elete).
	m = press(t, m, "/", "z", "z", "enter")
	if m.screen != screenDomains {
		t.Fatalf("expected to stay on domains, got %v", m.screen)
	}
	m = press(t, m, "d")
	if m.screen == screenConfirm {
		t.Fatal(`"d" on the input row opened a delete confirm`)
	}
	if m.input.Value() != "d" {
		t.Errorf("typed rune must land in the input, got %q", m.input.Value())
	}
}
