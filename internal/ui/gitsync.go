package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

// The git sync screen works at two levels, selected by m.gitScope:
// "" = the whole config (~/.config/stool), otherwise the name of one
// project synced to its own remote. Both can be configured at once — the
// global repo ignores the per-project repos.

// Async results: sync operations hit the network, so they run as tea.Cmds
// and report back instead of freezing the UI.

type gitSyncDoneMsg struct {
	scope   string // "" = global
	summary string
	merged  *store.Project // project scope: merged result to fold into the store
	err     error
}

type gitRemoteDoneMsg struct {
	scope   string
	hasData bool
	branch  string
	err     error
}

func gitSyncCmd() tea.Cmd {
	return func() tea.Msg {
		summary, err := gitsync.Sync()
		return gitSyncDoneMsg{summary: summary, err: err}
	}
}

// gitProjectSyncCmd snapshots the project (deep copy) so the goroutine
// never reads store memory being used by the UI. Host definitions are
// refreshed from ~/.ssh/config right before the snapshot, so local host
// edits travel with the same sync.
func (m *Model) gitProjectSyncCmd(p *store.Project) tea.Cmd {
	if m.prefs.HostSyncEnabled(p.Name) {
		gitsync.CollectProjectHosts(p)
	}
	snapshot := *p
	snapshot.Domains = append([]store.Domain(nil), p.Domains...)
	snapshot.Hosts = append([]store.SyncedHost(nil), p.Hosts...)
	return func() tea.Msg {
		merged, summary, err := gitsync.SyncProject(&snapshot)
		return gitSyncDoneMsg{scope: p.Name, summary: summary, merged: merged, err: err}
	}
}

// ---- background auto-sync ----
//
// A project with a SyncRemote must sync BY ITSELF while the app runs, not
// only on start/quit. A periodic tick compares each synced project against
// its last-synced fingerprint and launches sync commands for the changed
// ones; results come back through the same gitSyncDoneMsg as manual syncs.

type autoSyncTickMsg struct{}

const (
	autoSyncInterval = 10 * time.Second
	// projectPullInterval is the heartbeat: even with no local changes, a
	// synced project pulls this often so an idle client still receives what
	// other machines push.
	projectPullInterval = 60 * time.Second
)

func autoSyncTick() tea.Cmd {
	return tea.Tick(autoSyncInterval, func(time.Time) tea.Msg { return autoSyncTickMsg{} })
}

// ---- background startup pull (the UI must come up instantly) ----

type globalPullDoneMsg struct{ note string }

func globalStartupPullCmd() tea.Cmd {
	return func() tea.Msg {
		return globalPullDoneMsg{note: gitsync.StartupPull()}
	}
}

// onGlobalPullDone merges whatever the background pull brought into the
// LIVE store (the user may have already been typing), then kicks off the
// per-project syncs — the pull may have delivered new SyncRemote configs
// from another machine.
func (m Model) onGlobalPullDone(msg globalPullDoneMsg) (tea.Model, tea.Cmd) {
	if msg.note != "" && m.screen == screenGitSync {
		m.gitNote = "✗ " + msg.note
	}
	if disk, err := store.Load(); err == nil {
		(&m).mergeStoreFromDisk(disk)
	}
	cmds := (&m).syncAllProjectsCmds()
	return m, tea.Batch(cmds...)
}

// mergeStoreFromDisk folds a freshly pulled data.json into the in-memory
// store without losing edits made while the pull was running. Each project
// is three-way merged with the session baseline as the ancestor, so
// deletions made on other machines propagate (a union would resurrect
// them), and projects deleted remotely disappear unless they were edited
// here meanwhile.
func (m *Model) mergeStoreFromDisk(disk *store.Store) {
	changed := false

	// Projects present on disk: merge or append.
	for i := range disk.Projects {
		dp := &disk.Projects[i]
		base := parseFingerprint(m.baselineProjects[dp.Name])
		if mem := m.store.FindProject(dp.Name); mem != nil {
			merged := gitsync.MergeProjects3(base, mem, dp)
			if projectFingerprint(merged) != projectFingerprint(mem) {
				*mem = *merged
				changed = true
			}
		} else if base == nil {
			// Unknown here and absent from the baseline → added remotely.
			m.store.Projects = append(m.store.Projects, *dp)
			changed = true
		}
		// else: it was here at startup and the user deleted it during the
		// session — the local deletion wins and will push on quit.
	}

	// Projects we have that the pulled data lacks: deleted remotely, unless
	// they're local additions or were edited here since startup.
	kept := m.store.Projects[:0]
	for i := range m.store.Projects {
		p := &m.store.Projects[i]
		if disk.FindProject(p.Name) != nil {
			kept = append(kept, *p)
			continue
		}
		baseFP, hadAtStart := m.baselineProjects[p.Name]
		if !hadAtStart || projectFingerprint(p) != baseFP {
			kept = append(kept, *p) // local addition or locally edited — keep
			continue
		}
		changed = true // unchanged since startup + gone from remote → drop
	}
	m.store.Projects = kept

	// The merged state is the new common ancestor.
	for i := range m.store.Projects {
		p := &m.store.Projects[i]
		m.baselineProjects[p.Name] = projectFingerprint(p)
	}

	if changed {
		m.store.Save()
	}
	// The Projects slice may have been reallocated — every held pointer must
	// be re-resolved by name.
	if m.curProject != nil {
		m.curProject = m.store.FindProject(m.curProject.Name)
		if m.curProject == nil {
			m.screen = screenProjects
			m.projCursor = 0
		} else if changed {
			m.rebuildRows()
		}
	}
	if m.cardDomain != nil && m.curProject != nil {
		m.cardDomain = m.curProject.FindDomain(m.cardDomain.Host)
		if m.cardDomain == nil && m.screen == screenDomainCard {
			m.screen = screenDomains
		}
	}
	if m.projCursor > len(m.store.Projects) {
		m.projCursor = len(m.store.Projects)
	}
}

// syncAllProjectsCmds force-syncs every project with a remote (used right
// after the startup pull), regardless of fingerprints.
func (m *Model) syncAllProjectsCmds() []tea.Cmd {
	var cmds []tea.Cmd
	for i := range m.store.Projects {
		p := &m.store.Projects[i]
		if p.SyncRemote == "" || m.syncInflight[p.Name] {
			continue
		}
		m.syncInflight[p.Name] = true
		cmds = append(cmds, m.gitProjectSyncCmd(p))
	}
	return cmds
}

// projectFingerprint is the serialized form used to detect "changed since
// last sync". It is the FULL project JSON, so it doubles as the merge base
// (see parseFingerprint).
func projectFingerprint(p *store.Project) string {
	b, _ := json.Marshal(p)
	return string(b)
}

// parseFingerprint turns a stored fingerprint back into a project, for use
// as the three-way merge base. Nil when there is no usable base.
func parseFingerprint(fp string) *store.Project {
	if fp == "" {
		return nil
	}
	var p store.Project
	if json.Unmarshal([]byte(fp), &p) != nil {
		return nil
	}
	return &p
}

// seedSyncSnapshots records the current state of every synced project as
// the baseline, and stamps the heartbeat clock. Host definitions are
// collected first so the baseline matches what a sync would export.
func (m *Model) seedSyncSnapshots() {
	for i := range m.store.Projects {
		p := &m.store.Projects[i]
		if p.SyncRemote != "" {
			if m.prefs.HostSyncEnabled(p.Name) {
				gitsync.CollectProjectHosts(p)
			}
			m.syncSnapshots[p.Name] = projectFingerprint(p)
			m.lastProjSync[p.Name] = time.Now()
		}
	}
}

// dueProjectSyncCmds returns sync commands for every synced project that
// either changed locally since its last sync OR hasn't talked to its remote
// within the heartbeat interval (a pure pull from the idle side). Backoff
// after a failure keeps a dead remote from being hammered every tick.
func (m *Model) dueProjectSyncCmds() []tea.Cmd {
	if time.Now().Before(m.syncBackoff) {
		return nil
	}
	var cmds []tea.Cmd
	for i := range m.store.Projects {
		p := &m.store.Projects[i]
		if p.SyncRemote == "" || m.syncInflight[p.Name] {
			continue
		}
		// Refresh the host export first: an edit made to ~/.ssh/config (via
		// the host form) must count as a project change and trigger a sync.
		if m.prefs.HostSyncEnabled(p.Name) {
			gitsync.CollectProjectHosts(p)
		}
		changed := projectFingerprint(p) != m.syncSnapshots[p.Name]
		heartbeat := time.Since(m.lastProjSync[p.Name]) > projectPullInterval
		if !changed && !heartbeat {
			continue
		}
		m.syncInflight[p.Name] = true
		cmds = append(cmds, m.gitProjectSyncCmd(p))
	}
	return cmds
}

func (m Model) onAutoSyncTick() (tea.Model, tea.Cmd) {
	cmds := (&m).dueProjectSyncCmds()
	return m, tea.Batch(append(cmds, autoSyncTick())...)
}

// ---- import a shared project ----

type gitImportDoneMsg struct {
	project *store.Project
	err     error
}

func gitImportCmd(url string) tea.Cmd {
	return func() tea.Msg {
		p, err := gitsync.ImportProject(url)
		return gitImportDoneMsg{project: p, err: err}
	}
}

func gitSetRemoteCmd(url string) tea.Cmd {
	return func() tea.Msg {
		if err := gitsync.SetRemote(url); err != nil {
			return gitRemoteDoneMsg{err: err}
		}
		hasData, branch, err := gitsync.RemoteHasData()
		return gitRemoteDoneMsg{hasData: hasData, branch: branch, err: err}
	}
}

func gitSetProjectRemoteCmd(p *store.Project) tea.Cmd {
	snapshot := *p
	return func() tea.Msg {
		hasData, branch, err := gitsync.ProjectRemoteHasData(&snapshot)
		return gitRemoteDoneMsg{scope: p.Name, hasData: hasData, branch: branch, err: err}
	}
}

// gitScopeProject resolves the project for the current scope (nil = global).
func (m Model) gitScopeProject() *store.Project {
	if m.gitScope == "" {
		return nil
	}
	return m.store.FindProject(m.gitScope)
}

func (m *Model) refreshGitStatus() {
	if p := m.gitScopeProject(); p != nil {
		if r, err := gitsync.ProjectRepo(p.Name); err == nil {
			m.gitStatus = r.Status()
			if m.gitStatus.Remote == "" {
				m.gitStatus.Remote = p.SyncRemote
			}
			return
		}
	}
	m.gitStatus = gitsync.GetStatus()
}

// openGitSync opens the screen for the given scope ("" = whole config).
func (m *Model) openGitSync(scope string) {
	m.gitScope = scope
	m.refreshGitStatus()
	m.gitCursor = 0
	m.gitEditing = false
	m.gitNote = ""
	// Surface the last background failure right away — this screen is where
	// the header's "sync error (ctrl+g for details)" points.
	if e := m.syncLastErr[scope]; e != "" {
		m.gitNote = "✗ last sync error: " + e
	}
	m.screen = screenGitSync
}

func (m Model) updateGitSync(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.gitEditing {
		switch msg.String() {
		case "esc":
			m.gitEditing = false
			return m, nil
		case "enter":
			url := strings.TrimSpace(m.gitInput.Value())
			if url == "" {
				m.gitEditing = false
				return m, nil
			}
			m.gitEditing = false
			m.gitBusy = true
			m.gitNote = "setting remote…"
			if p := m.gitScopeProject(); p != nil {
				p.SyncRemote = url
				m.store.Save()
				return m, gitSetProjectRemoteCmd(p)
			}
			return m, gitSetRemoteCmd(url)
		}
		var cmd tea.Cmd
		m.gitInput, cmd = m.gitInput.Update(msg)
		return m, cmd
	}

	maxCursor := 1
	if m.gitScope != "" {
		maxCursor = 2 // project scope adds the host-sync toggle
	}
	switch msg.String() {
	case "esc":
		if m.gitScope == "" {
			m.screen = screenProjects
		} else {
			m.screen = screenDomains
		}
	case "up", "k":
		if m.gitCursor > 0 {
			m.gitCursor--
		}
	case "down", "j":
		if m.gitCursor < maxCursor {
			m.gitCursor++
		}
	case "s":
		return m.startGitSync()
	case "r":
		return m.startGitRemoteEdit()
	case "h":
		return m.toggleHostSync()
	case "enter":
		switch m.gitCursor {
		case 0:
			return m.startGitSync()
		case 1:
			return m.startGitRemoteEdit()
		default:
			return m.toggleHostSync()
		}
	}
	return m, nil
}

// toggleHostSync flips the machine-local "sync ssh hosts for this project"
// preference (project scope only).
func (m Model) toggleHostSync() (tea.Model, tea.Cmd) {
	if m.gitScope == "" {
		return m, nil
	}
	enabled := !m.prefs.HostSyncEnabled(m.gitScope)
	m.prefs.SetHostSync(m.gitScope, enabled)
	if err := m.prefs.Save(); err != nil {
		m.gitNote = "✗ saving preference: " + err.Error()
		return m, nil
	}
	if enabled {
		m.gitNote = "✓ host sync enabled — ssh hosts will sync with the next cycle"
	} else {
		m.gitNote = "✓ host sync disabled — only domains sync; ~/.ssh/config stays untouched"
	}
	return m, nil
}

func (m Model) startGitSync() (tea.Model, tea.Cmd) {
	if m.gitBusy {
		return m, nil
	}
	if !m.gitStatus.GitInstalled {
		m.gitNote = "✗ git is not installed"
		return m, nil
	}
	if p := m.gitScopeProject(); p != nil {
		if p.SyncRemote == "" {
			m.gitNote = "✗ set a remote for this project first (r)"
			return m, nil
		}
		if m.syncInflight[p.Name] {
			m.gitNote = "already syncing…"
			return m, nil
		}
		// Mark in flight so the background tick can't start a second sync
		// of the same repo while this one runs.
		m.syncInflight[p.Name] = true
		m.gitBusy = true
		m.gitNote = "syncing project…"
		return m, (&m).gitProjectSyncCmd(p)
	}
	m.gitBusy = true
	m.gitNote = "syncing…"
	return m, gitSyncCmd()
}

func (m Model) startGitRemoteEdit() (tea.Model, tea.Cmd) {
	if m.gitBusy {
		return m, nil
	}
	ti := textinput.New()
	ti.Placeholder = "git@github.com:you/stool-data.git"
	ti.SetValue(m.gitStatus.Remote)
	ti.Focus()
	ti.CursorEnd()
	m.gitInput = ti
	m.gitEditing = true
	return m, nil
}

func (m Model) onGitSyncDone(msg gitSyncDoneMsg) (tea.Model, tea.Cmd) {
	m.gitBusy = false
	if msg.scope != "" {
		delete(m.syncInflight, msg.scope)
	}
	if msg.err != nil {
		// Remember WHY it failed — the header shows a short reason and the
		// git sync screen the full text — and append it to sync.log for
		// diagnosis. Then back off so a dead remote isn't retried every
		// tick; the next window (or a manual sync) tries again.
		m.syncLastErr[msg.scope] = msg.err.Error()
		logSyncError(msg.scope, msg.err)
		m.syncBackoff = time.Now().Add(2 * time.Minute)
		if m.screen == screenGitSync {
			m.refreshGitStatus()
			m.gitNote = "✗ " + msg.err.Error()
		}
		return m, nil
	}
	delete(m.syncLastErr, msg.scope)
	// Project scope: fold the sync result back into the store. The fold
	// three-way-MERGES with the live project (base = the last synced state)
	// rather than replacing it: edits made while the sync ran survive, and
	// deletions arriving from the remote actually delete instead of being
	// resurrected by a naive union.
	if msg.scope != "" && msg.merged != nil {
		if p := m.store.FindProject(msg.scope); p != nil {
			oldHosts := append([]store.SyncedHost(nil), p.Hosts...)
			*p = *gitsync.MergeProjects3(parseFingerprint(m.syncSnapshots[msg.scope]), p, msg.merged)
			m.store.Save()
			m.syncSnapshots[msg.scope] = projectFingerprint(msg.merged)
			m.lastProjSync[msg.scope] = time.Now()

			// Materialize the synced host definitions into ~/.ssh/config
			// (and drop managed blocks whose hosts left the project).
			m.applySyncedHosts(p, gitsync.HostsRemoved(oldHosts, p.Hosts))

			if m.curProject != nil && m.curProject.Name == msg.scope {
				(&m).rematchSSHHosts(m.curProject) // pick up new/changed blocks
				m.rebuildRows()
			}
		}
	}
	if m.screen == screenGitSync {
		m.refreshGitStatus()
		m.gitNote = "✓ " + msg.summary
	}
	return m, nil
}

// onGitImportDone lands a project imported from a shared URL in the store.
func (m Model) onGitImportDone(msg gitImportDoneMsg) (tea.Model, tea.Cmd) {
	m.gitBusy = false
	if msg.err != nil {
		m.importErr = msg.err.Error()
		return m, nil
	}
	p := msg.project
	if existing := m.store.FindProject(p.Name); existing != nil {
		m.importErr = fmt.Sprintf("project %q already exists", p.Name)
		return m, nil
	}
	m.store.Projects = append(m.store.Projects, *p)
	m.store.Save()
	added := m.store.FindProject(p.Name)
	m.syncSnapshots[p.Name] = projectFingerprint(added)
	// Record the import-time host-sync choice (machine-local), THEN
	// materialize — applySyncedHosts respects the preference.
	if !m.importHosts {
		m.prefs.SetHostSync(p.Name, false)
		_ = m.prefs.Save()
	}
	m.applySyncedHosts(added, nil)
	m.importErr = ""
	// Open the imported project right away.
	cmd := (&m).enterProject(added)
	return m, cmd
}

func (m Model) onGitRemoteDone(msg gitRemoteDoneMsg) (tea.Model, tea.Cmd) {
	m.gitBusy = false
	m.refreshGitStatus()
	if msg.err != nil {
		m.gitNote = "✗ " + msg.err.Error()
		return m, nil
	}
	if msg.hasData {
		// Joining existing data replaces the local copy — that deserves an
		// explicit confirmation. Scope is carried by m.gitScope.
		what := "Replace LOCAL data with the remote version?"
		if msg.scope != "" {
			what = fmt.Sprintf("Replace local project %q with the remote version?", msg.scope)
		}
		return m.askConfirm("Remote already contains stool data. "+what,
			"gitAdoptRemote", msg.branch, screenGitSync)
	}
	// Fresh remote: publish the local state right away.
	m.gitBusy = true
	m.gitNote = "remote set — pushing initial state…"
	if p := m.gitScopeProject(); p != nil {
		if m.syncInflight[p.Name] {
			return m, nil
		}
		m.syncInflight[p.Name] = true
		return m, (&m).gitProjectSyncCmd(p)
	}
	return m, gitSyncCmd()
}

func (m *Model) openImportProject() {
	ti := textinput.New()
	ti.Placeholder = "git@github.com:team/shared-project.git"
	ti.Focus()
	m.gitInput = ti
	m.importErr = ""
	m.importStage = 0
	m.importHosts = true // default: full sync
	m.screen = screenImportProject
}

func (m Model) updateImportProject(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		if m.importStage == 1 {
			m.importStage = 0
			return m, nil
		}
		m.screen = screenProjects
		return m, nil
	case "enter":
		if m.gitBusy {
			return m, nil
		}
		if m.importStage == 0 {
			if strings.TrimSpace(m.gitInput.Value()) == "" {
				return m, nil
			}
			// Stage 1: the machine-local choice — sync ssh hosts too, or
			// only domains (this machine's ~/.ssh/config stays untouched).
			m.importStage = 1
			return m, nil
		}
		m.gitBusy = true
		m.importErr = ""
		return m, gitImportCmd(strings.TrimSpace(m.gitInput.Value()))
	}
	if m.importStage == 1 {
		switch msg.String() {
		case "left", "right", "y", "n", " ":
			m.importHosts = !m.importHosts
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.gitInput, cmd = m.gitInput.Update(msg)
	return m, cmd
}

func (m Model) viewImportProject() string {
	var b strings.Builder
	b.WriteString(m.header("Import project"))
	b.WriteString(dimStyle.Render("Paste the git URL of a shared stool project — it's cloned, added to your") + "\n")
	b.WriteString(dimStyle.Render("projects and kept in sync from then on.") + "\n\n")
	b.WriteString("Remote URL: " + m.gitInput.View() + "\n")
	if m.importStage == 1 {
		b.WriteString("\nSync ssh hosts too?\n")
		b.WriteString(toggleOption("yes — materialize them into ~/.ssh/config", "no — only domains", m.importHosts) + "\n")
		b.WriteString(dimStyle.Render("Machine-local choice; change later via ctrl+g inside the project (h).") + "\n")
	}
	if m.gitBusy {
		b.WriteString("\n" + dimStyle.Render("importing…") + "\n")
	}
	if m.importErr != "" {
		b.WriteString("\n" + badStyle.Render("✗ "+m.importErr) + "\n")
	}
	if m.importStage == 1 {
		b.WriteString("\n" + helpBar("←→/y/n", "toggle", "enter", "import", "esc", "back"))
	} else {
		b.WriteString("\n" + helpBar("enter", "next", "esc", "cancel"))
	}
	return b.String()
}

// localSSHAlias maps a domain's effective host name to the alias to
// actually use on THIS machine. Domains store the repo-wide CANONICAL name;
// when that name is taken locally by a hand-written block, the synced
// definition lives in a derived block with a canonical marker — and for a
// host the project SYNCS, the project's own definition wins. Otherwise the
// name is used as-is (plain local aliases behave exactly as before).
func (m *Model) localSSHAlias(alias string) string {
	if alias == "" {
		return ""
	}
	syncedHere := m.curProject != nil && m.curProject.FindHost(alias) != nil
	var direct, derived *sshconfig.HostEntry
	for i := range m.sshHosts {
		h := &m.sshHosts[i]
		if h.Alias == alias {
			direct = h
		}
		if h.Canonical == alias {
			derived = h
		}
	}
	// The derived block wins when the project syncs this host (its own
	// definition, not the same-named hand-written one) or when nothing else
	// answers to the name.
	if derived != nil && (syncedHere || direct == nil) {
		return derived.Alias
	}
	return alias
}

// applySyncedHosts materializes a project's synced host definitions into
// ~/.ssh/config and surfaces any collision notes (git sync screen + log).
// A no-op when host sync is disabled for the project on this machine.
func (m *Model) applySyncedHosts(p *store.Project, removed []string) {
	if !m.prefs.HostSyncEnabled(p.Name) {
		return
	}
	notes := gitsync.ApplySyncedHosts(m.store, p, removed)
	for _, n := range notes {
		logSyncError(p.Name, fmt.Errorf("%s", n))
	}
	if len(notes) > 0 && m.screen == screenGitSync && m.gitScope == p.Name {
		m.gitNote = "⚠ " + strings.Join(notes, "; ")
	}
}

// logSyncError appends a timestamped sync failure to sync.log in the config
// dir, so intermittent background errors can be diagnosed after the fact.
func logSyncError(scope string, err error) {
	dir, derr := store.ConfigDir()
	if derr != nil {
		return
	}
	f, ferr := os.OpenFile(filepath.Join(dir, "sync.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if ferr != nil {
		return
	}
	defer f.Close()
	if scope == "" {
		scope = "(global)"
	}
	fmt.Fprintf(f, "%s %s: %v\n", time.Now().Format("2006-01-02 15:04:05"), scope, err)
}

// projectSyncLine is the sync status shown in the domains-screen header for
// a project with its own remote: current state, when it last talked to the
// remote, and when the data last changed.
func (m Model) projectSyncLine() string {
	name := m.curProject.Name
	state := okStyle.Render("✓ synced")
	switch {
	case m.syncInflight[name]:
		state = dimStyle.Render("⟳ syncing…")
	case m.syncLastErr[name] != "":
		// Show the actual reason, not just "error" — first line, truncated.
		reason := m.syncLastErr[name]
		if i := strings.IndexByte(reason, '\n'); i >= 0 {
			reason = reason[:i]
		}
		state = badStyle.Render("✗ sync error: "+truncate(reason, 60)) +
			dimStyle.Render("  (ctrl+g for details)")
	case time.Now().Before(m.syncBackoff):
		state = badStyle.Render("✗ sync error — retrying")
	case projectFingerprint(m.curProject) != m.syncSnapshots[name]:
		state = selectedStyle.Render("↑ pending push")
	}

	var lastChange time.Time
	for i := range m.curProject.Domains {
		if s := m.curProject.Domains[i].Stamp(); s.After(lastChange) {
			lastChange = s
		}
	}

	line := dimStyle.Render("git sync: ") + state
	if ls, ok := m.lastProjSync[name]; ok && !ls.IsZero() {
		line += dimStyle.Render(" · last sync " + humanizeAgo(ls))
	}
	if !lastChange.IsZero() {
		line += dimStyle.Render(" · last change " + humanizeAgo(lastChange))
	}
	return line
}

func (m Model) viewGitSync() string {
	var b strings.Builder
	title := "Git sync — all stool data"
	blurb := "Keeps ~/.config/stool in git (projects, tools, whois cache, encrypted vault)."
	if m.gitScope != "" {
		title = "Git sync — project " + m.gitScope
		blurb = "Keeps just this project in its own repo — e.g. to share it with a team.\nWorks alongside the whole-config sync; the two never interfere."
	}
	b.WriteString(m.header(title))
	b.WriteString(dimStyle.Render(blurb) + "\n")
	b.WriteString(dimStyle.Render("Uses your system git (ssh keys, credential helpers). Auto: pull on start, push on quit.") + "\n\n")

	st := m.gitStatus
	if !st.GitInstalled {
		b.WriteString(badStyle.Render("git: not found on PATH") + "\n")
	} else {
		repo := "not initialized (created automatically on first sync)"
		if st.Initialized {
			repo = "initialized"
			if st.Branch != "" {
				repo += " · branch " + st.Branch
			}
		}
		b.WriteString(fmt.Sprintf("repo:    %s\n", repo))
		remote := dimStyle.Render("(none — set one to enable sync)")
		if st.Remote != "" {
			remote = st.Remote
		}
		b.WriteString(fmt.Sprintf("remote:  %s\n", remote))
		if st.Initialized {
			changes := "clean"
			if st.Dirty > 0 {
				changes = fmt.Sprintf("%d file(s) changed since last commit", st.Dirty)
			}
			b.WriteString(fmt.Sprintf("state:   %s", changes))
			if st.LastCommit != "" {
				b.WriteString(dimStyle.Render("  · last commit " + st.LastCommit))
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("\n")

	if m.gitEditing {
		b.WriteString("Remote URL: " + m.gitInput.View() + "\n\n")
		b.WriteString(helpBar("enter", "save", "esc", "cancel"))
		return b.String()
	}

	items := []string{"Sync now", "Set remote..."}
	if m.gitScope != "" {
		hostState := "on"
		if !m.prefs.HostSyncEnabled(m.gitScope) {
			hostState = "off — only domains sync"
		}
		items = append(items, fmt.Sprintf("Host sync: %s (toggle)", hostState))
	}
	for i, it := range items {
		cursor := "  "
		if i == m.gitCursor {
			cursor = cursorStyle.Render("> ")
		}
		b.WriteString(cursor + it + "\n")
	}
	if m.gitNote != "" {
		style := okStyle
		if strings.HasPrefix(m.gitNote, "✗") {
			style = badStyle
		} else if m.gitBusy {
			style = dimStyle
		}
		b.WriteString("\n" + style.Render(m.gitNote) + "\n")
	}
	if m.gitScope != "" {
		b.WriteString("\n" + helpBar("enter", "select", "s", "sync now", "r", "set remote", "h", "toggle host sync", "esc", "back"))
	} else {
		b.WriteString("\n" + helpBar("enter", "select", "s", "sync now", "r", "set remote", "esc", "back"))
	}
	return b.String()
}
