// Package ui implements the stool Bubble Tea application: project list,
// domain list (grouped/sorted by ssh host), ssh host management, and tool
// execution.
package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/bakl/stool/internal/backup"
	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/runlog"
	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
)

type screen int

const (
	screenProjects screen = iota
	screenDomains
	screenAddPrompt
	screenAddUser
	screenDomainCard
	screenSSHHosts
	screenSSHHostForm
	screenLinkSSHHost
	screenRunToolPicker
	screenRunLog
	screenEditComment
	screenToolNew
	screenToolAsk
	screenAIPrompt
	screenMasterPassword
	screenSavePassword
	screenViewPassword
	screenBackups
	screenGitSync
	screenImportProject
	screenConfirm
)

type groupMode int

const (
	groupBySSHHost groupMode = iota
	groupFlat
	groupByTLS
)

type sortMode int

const (
	sortByName sortMode = iota
	sortByLastChecked
	sortByExpiry
)

var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	cursorStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("212")).Bold(true)
	groupStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("99")).Bold(true)
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	okStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	badStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	helpStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("250"))
	keyHintStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	sepStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("239"))
	selectedStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("220"))
	tabActive     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("212")).Padding(0, 1)
	tabInactive   = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Padding(0, 1)
	ruleStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("237"))
	infoBoxStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("250")).Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("99")).Padding(0, 1)
)

// helpBar renders a row of key hints consistently: bold accent-colored keys
// followed by a dim description, separated by a middle dot. kv must contain
// an even number of strings, alternating key/description.
//
//	helpBar("enter", "open", "d", "delete", "esc", "back")
//	  → "enter open · d delete · esc back" (with enter/d/esc highlighted)
func helpBar(kv ...string) string {
	var parts []string
	for i := 0; i+1 < len(kv); i += 2 {
		parts = append(parts, keyHintStyle.Render(kv[i])+" "+helpStyle.Render(kv[i+1]))
	}
	return strings.Join(parts, sepStyle.Render("  ·  "))
}

// rule draws a thin horizontal divider, used under screen titles to give
// list screens a bit more visual structure.
func rule(width int) string {
	if width <= 0 {
		width = 60
	}
	return ruleStyle.Render(strings.Repeat("─", width))
}

// header renders a screen title followed by a rule and a blank line — the
// consistent top chrome for the modal/form screens.
func (m Model) header(title string) string {
	return titleStyle.Render(title) + "\n" + rule(m.width) + "\n\n"
}

// ---- list filter helpers (shared by domains / ssh hosts / tools) ----

func (m *Model) startFilter() {
	m.filtering = true
	m.filter.Focus()
	m.filter.CursorEnd()
}

func (m *Model) clearFilter() {
	m.filtering = false
	m.filter.SetValue("")
	m.filter.Blur()
}

// filterQuery is the active filter text (lower-cased, trimmed); "" means no
// filter.
func (m Model) filterQuery() string {
	return strings.ToLower(strings.TrimSpace(m.filter.Value()))
}

// matchesFilter reports whether any of fields contains the active filter
// query (case-insensitive). An empty query matches everything.
func (m Model) matchesFilter(fields ...string) bool {
	q := m.filterQuery()
	if q == "" {
		return true
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

// filterLine renders the filter row shown on list screens when a filter is
// being typed or is applied.
func (m Model) filterLine() string {
	if m.filtering {
		return keyHintStyle.Render("filter: ") + m.filter.View()
	}
	if m.filterQuery() != "" {
		return dimStyle.Render("filter: "+m.filter.Value()) + dimStyle.Render("  (esc clears)")
	}
	return ""
}

// windowLines returns the slice of lines that fits in maxRows while keeping
// the line at index cursor visible (roughly centered), plus how many lines
// are hidden above and below — so list screens can scroll instead of
// letting long lists push the title/tabs off the top of the terminal.
// maxRows <= 0 (height not yet known) or a list that already fits returns
// everything unchanged.
func windowLines(lines []string, cursor, maxRows int) (out []string, hiddenAbove, hiddenBelow int) {
	n := len(lines)
	if maxRows <= 0 || n <= maxRows {
		return lines, 0, 0
	}
	if cursor < 0 {
		cursor = 0
	}
	start := cursor - maxRows/2
	if start < 0 {
		start = 0
	}
	if start+maxRows > n {
		start = n - maxRows
	}
	if start < 0 {
		start = 0
	}
	end := start + maxRows
	if end > n {
		end = n
	}
	return lines[start:end], start, n - end
}

// scrollHint renders a dim "↑ N more" / "↓ N more" line for windowed lists,
// or empty when nothing is hidden in that direction.
func scrollHint(n int, up bool) string {
	if n <= 0 {
		return ""
	}
	arrow := "↓"
	if up {
		arrow = "↑"
	}
	return dimStyle.Render(fmt.Sprintf("  %s %d more", arrow, n))
}

// domainRow is a flattened, display-ready row: either a group header or a domain line.
type domainRow struct {
	isHeader bool
	header   string
	domain   *store.Domain
}

type Model struct {
	store      *store.Store
	screen     screen
	prevScreen screen
	err        error

	// projects screen
	projCursor int

	// domains screen
	curProject *store.Project
	domCursor  int
	rows       []domainRow
	group      groupMode
	sort       sortMode
	selected   map[string]bool // domain host -> selected
	resolving  map[string]bool // domain host -> DNS lookup in flight
	input      textinput.Model

	// list filter (shared by the domains / ssh-hosts / tools list screens;
	// only one is active at a time). filtering = currently typing the filter.
	filtering bool
	filter    textinput.Model

	// add flow
	pendingHost string
	addChoice   int

	// domain card / menu
	cardDomain *store.Domain
	cardChoice int
	cardItems  []string
	cardNote   string // transient note shown on the card (e.g. why an action can't run)

	// connect prompt (ask user / password-auth when no ssh config match)
	connectDomain       *store.Domain
	connectStage        int // 0 = username, 1 = password-auth toggle, 2 = offer to save password
	connectInput        textinput.Model
	connectPasswordAuth bool
	connectSaveWanted   bool
	connectUserOnly     bool // "Change SSH user" — set the user and return, don't reconnect
	saveThenConnect     bool // after saving a password, open the session (set only by the connect wizard)

	// password vault (lazily unlocked on first real use)
	vault         *secrets.Store
	vaultCreating bool // true if no vault file exists yet (need a confirm step)
	vaultStage    int  // 0 = enter passphrase, 1 = confirm passphrase (create only)
	vaultInput    textinput.Model
	vaultConfirm  textinput.Model
	vaultErr      string
	vaultThen     string // what to do once unlocked: "save", "clear", "connect"

	// save-password screen
	secretDomain *store.Domain
	pwSaveInput  textinput.Model

	// view-password screen
	viewedPassword string
	viewedTarget   string
	viewCopied     bool

	// generic confirm dialog
	confirmMessage      string
	confirmYes          bool
	confirmAction       string // "deleteProject" | "deleteDomain" | "deleteSSHHost" | "clearPassword"
	confirmTarget       string
	confirmReturnScreen screen

	// ssh hosts screen
	sshHosts  []sshconfig.HostEntry // flat data, also used by the (ungrouped) link picker
	sshRows   []sshHostRow          // grouped/flattened rows for screenSSHHosts display + cursor nav
	sshCursor int                   // indexes into sshRows

	// ssh host form
	formFields    []textinput.Model
	formLabels    []string
	formFocus     int
	formEditing   string        // alias being edited, "" if new
	formForDomain *store.Domain // if set, linking after save
	formErr       string        // last save error, shown inline instead of failing silently
	formCanonical string        // canonical marker of the edited block (not editable, must survive)

	// link ssh host picker
	linkChoice int

	// run tool
	toolTargets            []*store.Domain
	toolList               []tools.Tool
	toolCursor             int
	toolHostOverride       string     // non-empty when launched via "run on this host" instead of via domains
	toolPickerReturnScreen screen     // where screenRunToolPicker (and the run it kicks off) goes back to
	toolRunErr             string     // last error building/launching a tool run, shown on the picker
	pendingRunTool         tools.Tool // tool to run after the vault unlocks (auto-password path)

	// run log
	runLog       []runlog.Entry
	runLogCursor int

	// backups screen
	backups      []backup.Info
	backupCursor int
	backupNote   string

	// git sync screen ("" scope = whole config, else one project)
	gitScope   string
	gitStatus  gitsync.Status
	gitCursor  int
	gitNote    string
	gitEditing bool
	gitBusy    bool
	gitInput   textinput.Model

	// project auto-sync (background tick): last-synced fingerprints, syncs
	// in flight, a backoff window after failures (e.g. offline), and the
	// heartbeat clock — idle clients still PULL periodically, otherwise
	// they'd never see other machines' pushes.
	syncSnapshots map[string]string
	syncInflight  map[string]bool
	syncBackoff   time.Time
	lastProjSync  map[string]time.Time
	// syncLastErr remembers the most recent sync failure per scope ("" =
	// global) so the user can always see WHY, not just that something failed.
	syncLastErr map[string]string
	// baselineProjects is every project's state as of app start — the merge
	// base for folding the background global pull into the live store.
	baselineProjects map[string]string

	// import project from a shared remote URL (two stages: URL, then the
	// machine-local "sync ssh hosts too?" choice)
	importErr   string
	importStage int
	importHosts bool

	// machine-local preferences (host sync per project, local.json)
	prefs *store.LocalPrefs

	// edit comment
	commentInput     textinput.Model
	commentForHost   bool // true = editing ssh host comment, false = domain
	commentHostAlias string

	// new tool form
	newToolName   textinput.Model
	newToolScope  tools.Scope
	newToolTarget tools.Target
	newToolFocus  int
	toolNewThenAI bool   // true if this form's "enter" should route to screenAIPrompt instead of $EDITOR
	newToolErr    string // last error from tools.New, shown inline instead of failing silently

	// AI sessions (aitool.go)
	aiPromptArea  textarea.Model
	aiMode        string // "create" | "fix" | "host"
	aiTargetPath  string
	aiHostTargets []string // ssh targets for "host" mode

	// interactive tool questions (toolask.go), asked before a run
	askTool    tools.Tool
	askQueue   []tools.Question
	askPos     int
	askAnswers map[string]string
	askInput   textinput.Model
	askChoice  int

	width, height int
}

func NewModel(s *store.Store) Model {
	ti := textinput.New()
	ti.Placeholder = "type domain or ip and press enter"
	ti.Focus()
	fi := textinput.New()
	fi.Placeholder = "filter…"
	m := Model{
		filter:           fi,
		store:            s,
		screen:           screenProjects,
		group:            groupBySSHHost,
		sort:             sortByName,
		selected:         map[string]bool{},
		resolving:        map[string]bool{},
		syncSnapshots:    map[string]string{},
		syncInflight:     map[string]bool{},
		lastProjSync:     map[string]time.Time{},
		syncLastErr:      map[string]string{},
		baselineProjects: map[string]string{},
		input:            ti,
		vault:            secrets.New(),
		prefs:            store.LoadPrefs(),
	}
	for i := range s.Projects {
		p := &s.Projects[i]
		m.baselineProjects[p.Name] = projectFingerprint(p)
	}
	// Treat the current state as the last-synced baseline; the initial
	// background sync fired from Init reconciles it with the remotes.
	(&m).seedSyncSnapshots()
	return m
}

func (m Model) Init() tea.Cmd {
	// All syncing is backgrounded — the UI comes up instantly and the
	// startup pull (global config, then every synced project) reports back
	// through messages.
	return tea.Batch(globalStartupPullCmd(), autoSyncTick())
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		return m.handleKey(msg)
	case resolveMsg, tlsMsg, whoisMsg, sshSessionDoneMsg,
		gitSyncDoneMsg, gitRemoteDoneMsg, gitImportDoneMsg, autoSyncTickMsg, globalPullDoneMsg:
		return m.handleAsync(msg)
	}
	return m, nil
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.screen {
	case screenProjects:
		return m.updateProjects(msg)
	case screenDomains:
		return m.updateDomains(msg)
	case screenAddPrompt:
		return m.updateAddPrompt(msg)
	case screenAddUser:
		return m.updateAddUser(msg)
	case screenDomainCard:
		return m.updateDomainCard(msg)
	case screenSSHHosts:
		return m.updateSSHHosts(msg)
	case screenSSHHostForm:
		return m.updateSSHHostForm(msg)
	case screenLinkSSHHost:
		return m.updateLinkSSHHost(msg)
	case screenRunToolPicker:
		return m.updateRunToolPicker(msg)
	case screenRunLog:
		return m.updateRunLog(msg)
	case screenEditComment:
		return m.updateEditComment(msg)
	case screenToolNew:
		return m.updateToolNew(msg)
	case screenToolAsk:
		return m.updateToolAsk(msg)
	case screenAIPrompt:
		return m.updateAIPrompt(msg)
	case screenMasterPassword:
		return m.updateMasterPassword(msg)
	case screenSavePassword:
		return m.updateSavePassword(msg)
	case screenViewPassword:
		return m.updateViewPassword(msg)
	case screenBackups:
		return m.updateBackups(msg)
	case screenGitSync:
		return m.updateGitSync(msg)
	case screenImportProject:
		return m.updateImportProject(msg)
	case screenConfirm:
		return m.updateConfirm(msg)
	}
	return m, nil
}

func (m Model) handleAsync(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case resolveMsg:
		return m.onResolve(msg)
	case tlsMsg:
		return m.onTLS(msg)
	case whoisMsg:
		return m.onWhois(msg)
	case gitSyncDoneMsg:
		return m.onGitSyncDone(msg)
	case gitRemoteDoneMsg:
		return m.onGitRemoteDone(msg)
	case gitImportDoneMsg:
		return m.onGitImportDone(msg)
	case autoSyncTickMsg:
		return m.onAutoSyncTick()
	case globalPullDoneMsg:
		return m.onGlobalPullDone(msg)
	case sshSessionDoneMsg:
		// An interactive claude tool session may have created/edited a tool
		// file; refresh the list so it shows up on return.
		m.toolList, _ = listToolsSafe()
		m.screen = m.prevScreen
		return m, nil
	}
	return m, nil
}

func (m Model) View() string {
	switch m.screen {
	case screenProjects:
		return m.viewProjects()
	case screenDomains:
		return m.viewDomains()
	case screenAddPrompt:
		return m.viewAddPrompt()
	case screenAddUser:
		return m.viewAddUser()
	case screenDomainCard:
		return m.viewDomainCard()
	case screenSSHHosts:
		return m.viewSSHHosts()
	case screenSSHHostForm:
		return m.viewSSHHostForm()
	case screenLinkSSHHost:
		return m.viewLinkSSHHost()
	case screenRunToolPicker:
		return m.viewRunToolPicker()
	case screenRunLog:
		return m.viewRunLog()
	case screenEditComment:
		return m.viewEditComment()
	case screenToolNew:
		return m.viewToolNew()
	case screenToolAsk:
		return m.viewToolAsk()
	case screenAIPrompt:
		return m.viewAIPrompt()
	case screenMasterPassword:
		return m.viewMasterPassword()
	case screenSavePassword:
		return m.viewSavePassword()
	case screenViewPassword:
		return m.viewViewPassword()
	case screenBackups:
		return m.viewBackups()
	case screenGitSync:
		return m.viewGitSync()
	case screenImportProject:
		return m.viewImportProject()
	case screenConfirm:
		return m.viewConfirm()
	}
	return ""
}

// ---- Projects screen ----

func (m Model) updateProjects(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	onNewRow := m.projCursor == len(m.store.Projects)
	if onNewRow {
		m.input.Focus()
	} else {
		m.input.Blur()
	}

	switch msg.String() {
	case "ctrl+b":
		// Backups (export/restore). ctrl+b so it works even while the
		// new-project input row has focus.
		m.backups = backup.List()
		m.backupCursor = 0
		m.backupNote = ""
		m.screen = screenBackups
		return m, nil
	case "ctrl+g":
		// Git sync for ALL data — ctrl+g for the same input-row-safety
		// reason. (Inside a project, ctrl+g syncs just that project.)
		(&m).openGitSync("")
		return m, nil
	case "ctrl+o":
		// Import a shared project by git URL. A ctrl-chord so it also works
		// on a fresh install, where the input row has focus ('i' would just
		// type into the new-project name).
		(&m).openImportProject()
		return m, nil
	case "up":
		if m.projCursor > 0 {
			m.projCursor--
		}
		return m, nil
	case "down":
		if m.projCursor < len(m.store.Projects) {
			m.projCursor++
		}
		return m, nil
	case "enter":
		if onNewRow {
			name := strings.TrimSpace(m.input.Value())
			if name != "" {
				// Entering an existing name opens that project — duplicates
				// would make delete-by-name remove both.
				p := m.store.FindProject(name)
				if p == nil {
					p = m.store.AddProject(name)
					m.store.Save()
				}
				m.curProject = p
				m.input.SetValue("")
				cmd := m.enterProject(m.curProject)
				return m, cmd
			}
			return m, nil
		}
		m.curProject = &m.store.Projects[m.projCursor]
		cmd := m.enterProject(m.curProject)
		return m, cmd
	}

	// On the "+ new project" row, the input field owns every other keystroke
	// (so typing letters like n/q/d/k/j works normally); elsewhere those
	// letters act as single-key shortcuts.
	if !onNewRow {
		switch msg.String() {
		case "q":
			return m, tea.Quit
		case "k":
			if m.projCursor > 0 {
				m.projCursor--
			}
			return m, nil
		case "j":
			if m.projCursor < len(m.store.Projects) {
				m.projCursor++
			}
			return m, nil
		case "d":
			name := m.store.Projects[m.projCursor].Name
			return m.askConfirm(fmt.Sprintf("Delete project %q and all its domains?", name), "deleteProject", name, screenProjects)
		case "i":
			(&m).openImportProject()
			return m, nil
		}
		return m, nil
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) enterProject(p *store.Project) tea.Cmd {
	m.curProject = p
	m.selected = map[string]bool{}
	m.input.SetValue("")
	m.clearFilter()
	m.rematchSSHHosts(p)
	m.rebuildRows()
	m.domCursor = firstSelectableRow(m.rows)
	m.screen = screenDomains

	// Backfill whois info for domains that already have an IP from a
	// previous run but never got cached (e.g. cache didn't exist yet then).
	var cmds []tea.Cmd
	seen := map[string]bool{}
	for i := range p.Domains {
		ip := p.Domains[i].IP
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		if cmd := whoisCmdIfMissing(ip); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// rematchSSHHosts re-checks ~/.ssh/config for domains that have a resolved
// IP but no matched ssh host cached yet — covers the case where the host
// was added to ~/.ssh/config (via stool or by hand) *after* the domain was
// last resolved, so the original match attempt found nothing. Without this,
// connecting/running tools would keep falling back to the raw IP forever
// even once a matching alias exists, since EffectiveSSHHost() only reads
// the cached SSHHostName field.
// normalizeSSHLink demotes a redundant manual override to an auto-match. A
// manual SSHOverride exists to pin a domain to a host *different* from what
// IP/name auto-matching would pick. Once the domain's IP changes to match the
// pinned host's address, auto-matching would select that very host anyway, so
// the override no longer does anything — yet the card would still say "manual
// override" and offer a "Reset SSH link" that just re-auto-matches to the same
// host (looking like it can't be unlinked). Collapsing it to an auto-match
// keeps the EffectiveSSHHost (and VaultKey) identical while making the state
// honest. Returns true if it changed anything.
func normalizeSSHLink(d *store.Domain) bool {
	if d.SSHOverride == "" {
		return false
	}
	if alias, _ := sshconfig.MatchByIPOrName(d.IP, d.Host); alias == d.SSHOverride {
		d.SSHHostName = alias
		d.SSHOverride = ""
		// Stamp it: an unstamped rewrite ties in the sync merge and
		// ping-pongs between machines forever.
		d.Touch()
		return true
	}
	return false
}

func (m *Model) rematchSSHHosts(p *store.Project) {
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return
	}
	// Keep the parsed host list available to the domains screen too (group
	// headers and the domain card show host info by alias), not just the
	// SSH Hosts screen.
	m.sshHosts = hosts
	aliasSet := map[string]bool{}
	for _, h := range hosts {
		aliasSet[h.Alias] = true
		if h.Canonical != "" {
			// A derived block answers to its canonical name too.
			aliasSet[h.Canonical] = true
		}
	}
	// Canonical names of SYNCED hosts are legitimate links even without a
	// local block (host sync disabled here, or apply not run yet) — clearing
	// them would unlink the domain and push that destruction to every
	// machine.
	for i := range p.Hosts {
		aliasSet[p.Hosts[i].Alias] = true
	}

	changed := false
	for i := range p.Domains {
		d := &p.Domains[i]
		// Collapse a now-redundant manual override (it points at the host
		// auto-matching would pick anyway) so the card reads honestly.
		if normalizeSSHLink(d) {
			changed = true
		}
		// Drop a stale auto-match whose alias no longer exists in the config
		// (manual SSHOverride is the user's explicit choice — leave it).
		if d.SSHHostName != "" && !aliasSet[d.SSHHostName] {
			oldKey := d.VaultKey()
			d.SSHHostName = ""
			d.Touch()
			m.resyncDomainAuthState(d, oldKey)
			changed = true
		}
		if d.EffectiveSSHHost() != "" || d.IP == "" {
			continue
		}
		if alias, _ := sshconfig.MatchByIPOrName(d.IP, d.Host); alias != "" {
			oldKey := d.VaultKey()
			d.SSHHostName = alias
			d.Touch()
			m.resyncDomainAuthState(d, oldKey)
			changed = true
		}
	}
	if changed {
		m.store.Save()
	}
}

// firstSelectableRow returns the index of the first non-header row, or
// len(rows) (the input row) if the list is empty or all-headers.
func firstSelectableRow(rows []domainRow) int {
	for i, r := range rows {
		if !r.isHeader {
			return i
		}
	}
	return len(rows)
}

func (m Model) viewProjects() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Projects") + "\n")
	b.WriteString(rule(m.width) + "\n\n")
	if len(m.store.Projects) == 0 {
		b.WriteString(dimStyle.Render("no projects yet — type a name below and press enter") + "\n\n")
	}
	rowLines := make([]string, len(m.store.Projects))
	for i, p := range m.store.Projects {
		cursor := "  "
		if i == m.projCursor {
			cursor = cursorStyle.Render("> ")
		}
		count := dimStyle.Render(fmt.Sprintf(" (%d domain%s)", len(p.Domains), plural(len(p.Domains))))
		rowLines[i] = cursor + p.Name + count
	}
	visible, above, below := windowLines(rowLines, m.projCursor, m.height-6)
	if above > 0 {
		b.WriteString(scrollHint(above, true) + "\n")
	}
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(scrollHint(below, false) + "\n")
	}
	cursor := "  "
	if m.projCursor == len(m.store.Projects) {
		cursor = cursorStyle.Render("> ")
	}
	b.WriteString(cursor + dimStyle.Render("+ new project: ") + m.input.View() + "\n\n")
	b.WriteString(helpBar("↑↓", "select", "enter", "open/create", "ctrl+o", "import", "d", "delete", "ctrl+b", "backups", "ctrl+g", "git sync", "q", "quit"))
	return b.String()
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
