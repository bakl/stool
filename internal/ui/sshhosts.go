package ui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

type sshSessionDoneMsg struct{ err error }

// sshHostRow is a flattened, display-ready row for the SSH hosts screen:
// either a group header or a host line. host is nil for "raw" rows — IPs
// used by some domain in the current project that have no ~/.ssh/config
// entry at all. Raw rows are never editable/deletable (there's no real
// config block behind them); target/domains exist so the 'r' run-tool
// action works the same way for both real and raw rows.
type sshHostRow struct {
	isHeader bool
	header   string
	host     *sshconfig.HostEntry
	target   string   // ssh destination for running tools: alias, or "user@ip" for raw rows
	domains  []string // domain hostnames (in the current project) that resolve to this target
	// The machine's password state (core.MachineState), for host rows.
	passwordAuth, passwordSaved bool
}

func (m *Model) loadSSHHosts() {
	hosts, _ := sshconfig.ListHosts()
	m.sshHosts = hosts
	m.rebuildSSHRows()
	if m.sshCursor >= len(m.sshRows) {
		m.sshCursor = firstSelectableSSHRow(m.sshRows)
	}
}

// rebuildSSHRows groups m.sshHosts into "used by <project>" (any host whose
// alias matches EffectiveSSHHost() for at least one domain in m.curProject)
// followed by "other", mirroring rebuildRows' header-row pattern for
// domains. A third group, "no ssh alias (from domains)", lists distinct raw
// IPs used by domains in the project that have no matching ~/.ssh/config
// entry at all — purely for picking a run-tool target, never for editing.
func (m *Model) rebuildSSHRows() {
	aliasSet := map[string]bool{}
	for i := range m.sshHosts {
		aliasSet[m.sshHosts[i].Alias] = true
	}

	aliasDomains := map[string][]string{}
	rawDomains := map[string][]string{} // ip -> domain hostnames
	rawTarget := map[string]string{}    // ip -> representative "user@ip" target
	var rawIPs []string
	if m.curProject != nil {
		for i := range m.curProject.Domains {
			d := &m.curProject.Domains[i]
			// A link to an alias that's gone from ~/.ssh/config (edited
			// externally) must not make the domain vanish from every group —
			// fall through to the raw-IP group so it stays reachable.
			// Canonical names group under this machine's block for them
			// (possibly a derived alias).
			if alias := m.localSSHAlias(d.EffectiveSSHHost()); alias != "" && aliasSet[alias] {
				aliasDomains[alias] = append(aliasDomains[alias], d.Host)
				continue
			}
			if d.IP == "" {
				continue
			}
			if _, ok := rawDomains[d.IP]; !ok {
				rawIPs = append(rawIPs, d.IP)
				user := d.SSHUser
				if user == "" {
					user = "root"
				}
				// Not d.SSHTarget(): for a dangling alias that would return
				// the dead alias itself — build the raw target explicitly.
				rawTarget[d.IP] = user + "@" + d.IP
			}
			rawDomains[d.IP] = append(rawDomains[d.IP], d.Host)
		}
	}
	sort.Strings(rawIPs)

	var usedHosts, otherHosts []sshconfig.HostEntry
	for i := range m.sshHosts {
		h := m.sshHosts[i]
		if !m.matchesFilter(h.Alias, h.HostName, h.User, h.Comment, strings.Join(aliasDomains[h.Alias], " ")) {
			continue
		}
		if len(aliasDomains[h.Alias]) > 0 {
			usedHosts = append(usedHosts, h)
		} else {
			otherHosts = append(otherHosts, h)
		}
	}

	m.sshRows = nil
	ha := store.LoadHostAuth()
	projName := "project"
	if m.curProject != nil {
		projName = m.curProject.Name
	}
	if len(usedHosts) > 0 {
		m.sshRows = append(m.sshRows, sshHostRow{isHeader: true, header: "used by " + projName})
		for i := range usedHosts {
			h := &usedHosts[i]
			m.sshRows = append(m.sshRows, m.hostRow(h, aliasDomains[h.Alias], ha))
		}
	}
	if len(otherHosts) > 0 {
		m.sshRows = append(m.sshRows, sshHostRow{isHeader: true, header: "other"})
		for i := range otherHosts {
			h := &otherHosts[i]
			m.sshRows = append(m.sshRows, m.hostRow(h, aliasDomains[h.Alias], ha))
		}
	}
	var rawHeaderDone bool
	for _, ip := range rawIPs {
		if !m.matchesFilter(rawTarget[ip], ip, strings.Join(rawDomains[ip], " ")) {
			continue
		}
		if !rawHeaderDone {
			m.sshRows = append(m.sshRows, sshHostRow{isHeader: true, header: "no ssh alias (from domains)"})
			rawHeaderDone = true
		}
		m.sshRows = append(m.sshRows, sshHostRow{target: rawTarget[ip], domains: rawDomains[ip]})
	}
}

// curSSHRow returns the row at the cursor, or nil for the header rows / the
// "+ new host" sentinel.
func (m *Model) curSSHRow() *sshHostRow {
	if m.sshCursor < 0 || m.sshCursor >= len(m.sshRows) || m.sshRows[m.sshCursor].isHeader {
		return nil
	}
	return &m.sshRows[m.sshCursor]
}

// firstSelectableSSHRow returns the index of the first non-header row, or
// len(rows) (the "+ new host" row) if empty/all-headers.
func firstSelectableSSHRow(rows []sshHostRow) int {
	for i, r := range rows {
		if !r.isHeader {
			return i
		}
	}
	return len(rows)
}

// moveSSHCursor moves m.sshCursor by delta, skipping group headers. The
// "+ new host" row at index len(m.sshRows) is a valid resting place.
func (m *Model) moveSSHCursor(delta int) {
	n := len(m.sshRows)
	i := m.sshCursor + delta
	for i >= 0 && i < n && m.sshRows[i].isHeader {
		i += delta
	}
	if i < 0 || i > n {
		return
	}
	m.sshCursor = i
}

func (m *Model) curSSHRowHost() *sshconfig.HostEntry {
	if m.sshCursor < 0 || m.sshCursor >= len(m.sshRows) {
		return nil
	}
	return m.sshRows[m.sshCursor].host
}

func (m Model) updateSSHHosts(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.filtering {
		switch msg.String() {
		case "esc":
			m.clearFilter()
			m.rebuildSSHRows()
			m.sshCursor = firstSelectableSSHRow(m.sshRows)
			return m, nil
		case "enter":
			m.filtering = false
			m.filter.Blur()
			m.sshCursor = firstSelectableSSHRow(m.sshRows)
			return m, nil
		case "up", "down":
			m.moveSSHCursor(map[string]int{"up": -1, "down": 1}[msg.String()])
			return m, nil
		}
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		m.rebuildSSHRows()
		m.sshCursor = firstSelectableSSHRow(m.sshRows)
		return m, cmd
	}

	switch msg.String() {
	case "esc", "tab":
		if msg.String() == "esc" && m.filterQuery() != "" {
			m.clearFilter()
			m.rebuildSSHRows()
			m.sshCursor = firstSelectableSSHRow(m.sshRows)
			return m, nil
		}
		m.clearFilter()
		m.rebuildSSHRows()
		m.screen = screenDomains
	case "/":
		m.startFilter()
	case "up", "k":
		m.moveSSHCursor(-1)
	case "down", "j":
		m.moveSSHCursor(1)
	case "n":
		m.formEditing = ""
		m.formForDomain = nil
		m.initSSHHostForm(sshconfig.HostEntry{User: "root", Port: "22"})
		m.screen = screenSSHHostForm
	case "enter":
		if m.sshCursor == len(m.sshRows) {
			// "+ new host" sentinel row — same as pressing 'n'.
			m.formEditing = ""
			m.formForDomain = nil
			m.initSSHHostForm(sshconfig.HostEntry{User: "root", Port: "22"})
			m.screen = screenSSHHostForm
			return m, nil
		}
		if h := m.curSSHRowHost(); h != nil {
			m.formEditing = h.Alias
			m.initSSHHostForm(*h)
			m.screen = screenSSHHostForm
		}
	case "c":
		if h := m.curSSHRowHost(); h != nil {
			ci := textinput.New()
			ci.SetValue(h.Comment)
			ci.Focus()
			m.commentInput = ci
			m.commentForHost = true
			m.commentHostAlias = h.Alias
			m.screen = screenEditComment
		}
	case "d":
		if h := m.curSSHRowHost(); h != nil {
			return m.askConfirm(fmt.Sprintf("Delete SSH host %q?", h.Alias), "deleteSSHHost", h.Alias, screenSSHHosts)
		}
	case "r":
		if row := m.curSSHRow(); row != nil {
			m.toolTargets = nil
			if m.curProject != nil {
				for i := range m.curProject.Domains {
					d := &m.curProject.Domains[i]
					for _, name := range row.domains {
						if d.Host == name {
							m.toolTargets = append(m.toolTargets, d)
							break
						}
					}
				}
			}
			m.toolHostOverride = row.target
			m.toolList, _ = listToolsSafe()
			m.toolCursor = 0
			m.clearFilter()
			m.toolPickerReturnScreen = screenSSHHosts
			m.screen = screenRunToolPicker
		}
	case "o":
		if row := m.curSSHRow(); row != nil {
			return m.openSessionForRow(*row)
		}
	case "p":
		// Password auth on/off for the host's machine (and its domains).
		if h := m.curSSHRowHost(); h != nil && !isPatternHost(h.Alias) {
			d := m.hostAsDomain(*h)
			m.markPasswordAuth(d.VaultKey(), !d.SSHPasswordAuth)
			m.save()
			m.rebuildSSHRows()
		}
	case "s":
		// Save (or replace) the host's ssh password in the vault.
		if h := m.curSSHRowHost(); h != nil && !isPatternHost(h.Alias) {
			m.prevScreen = screenSSHHosts
			m.saveThenConnect = false
			return m.ensureVaultThen("save", m.hostAsDomain(*h))
		}
	case "x":
		if h := m.curSSHRowHost(); h != nil && !isPatternHost(h.Alias) {
			if d := m.hostAsDomain(*h); d.SSHPasswordSaved {
				m.secretDomain = d
				m.prevScreen = screenSSHHosts
				return m.askConfirm(fmt.Sprintf("Delete the saved password of %q?", h.Alias),
					"clearPassword", "", screenSSHHosts)
			}
		}
	case "a":
		if row := m.curSSHRow(); row != nil && row.target != "" {
			m.aiMode = "host"
			m.aiHostTargets = []string{row.target}
			m.aiPromptArea = newAIPromptArea()
			m.screen = screenAIPrompt
		}
	}
	return m, nil
}

// openSessionForRow opens an SSH session for the host/IP under row. If a
// domain in the current project maps to it, that domain's own settings
// (password-auth, saved vault password, username) apply via startConnect —
// same path as "Open SSH session" on the domain card. If no domain backs
// it (e.g. an ssh-config host nothing in this project happens to use), it's
// just a plain key-based session via its alias.
func (m Model) openSessionForRow(row sshHostRow) (tea.Model, tea.Cmd) {
	m.prevScreen = screenSSHHosts
	if m.curProject != nil {
		for i := range m.curProject.Domains {
			d := &m.curProject.Domains[i]
			for _, name := range row.domains {
				if d.Host == name {
					return m.startConnect(d)
				}
			}
		}
	}
	if row.host == nil {
		return m, nil // raw row with no backing domain shouldn't happen
	}
	// A host without domains: connect with ITS password state, else ssh
	// offers every key and the server may drop it ("Too many
	// authentication failures") before ever asking for the password.
	return m.connectWithVault(m.hostAsDomain(*row.host))
}

// hostAsDomain is a stand-in domain for an ssh host on its own, so the
// domain-based connect and vault flows work for it: linked to the host
// (VaultKey = core.HostVaultKey) and carrying the machine's password state.
// It is not part of the store.
func (m *Model) hostAsDomain(h sshconfig.HostEntry) *store.Domain {
	name := h.Alias
	if h.Canonical != "" {
		name = h.Canonical // domains store canonical names; localSSHAlias maps back
	}
	auth, saved := core.MachineState(m.store, core.HostKeys(h))
	return &store.Domain{Host: h.Alias, SSHHostName: name, SSHUser: h.User,
		SSHPasswordAuth: auth, SSHPasswordSaved: saved}
}

func (m Model) viewSSHHosts() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("SSH Hosts") + "   " + renderTabs("ssh") + "\n")
	if fl := m.filterLine(); fl != "" {
		b.WriteString(fl + "\n")
	}
	b.WriteString(rule(m.width) + "\n")
	if len(m.sshRows) > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("  %-22s %-22s %-12s %s", "ALIAS", "HOSTNAME", "USER", "TAG / COMMENT / DOMAINS")) + "\n")
	}
	rowLines := make([]string, len(m.sshRows))
	for i, row := range m.sshRows {
		if row.isHeader {
			rowLines[i] = groupStyle.Render("▾ " + row.header)
			continue
		}
		cursor := "  "
		if i == m.sshCursor {
			cursor = cursorStyle.Render("> ")
		}
		if row.host == nil {
			// Raw row: an IP some domain uses with no ~/.ssh/config entry —
			// shown only as a run-tool target, never editable here.
			label := dimStyle.Render(fmt.Sprintf("(%s)", strings.Join(row.domains, ", ")))
			rowLines[i] = fmt.Sprintf("%s%-22s %-22s %-12s %s",
				cursor, truncate(row.target, 22), "—", "—", label)
			continue
		}
		h := row.host
		var trailer []string
		switch {
		case h.Canonical != "":
			// A synced host materialized under a derived local name.
			trailer = append(trailer, dimStyle.Render("(sync: "+h.Canonical+")"))
		case h.Managed:
			trailer = append(trailer, dimStyle.Render("(stool)"))
		default:
			trailer = append(trailer, dimStyle.Render("(external)"))
		}
		switch {
		case row.passwordAuth && row.passwordSaved:
			trailer = append(trailer, selectedStyle.Render("🔒 password (saved)"))
		case row.passwordAuth:
			trailer = append(trailer, selectedStyle.Render("🔒 password"))
		case row.passwordSaved:
			trailer = append(trailer, dimStyle.Render("key, password saved"))
		}
		if h.Comment != "" {
			trailer = append(trailer, dimStyle.Render("💬 "+h.Comment))
		}
		if len(row.domains) > 0 {
			trailer = append(trailer, dimStyle.Render(strings.Join(row.domains, ", ")))
		}
		rowLines[i] = fmt.Sprintf("%s%-22s %-22s %-12s %s",
			cursor, truncate(h.Alias, 22), truncate(h.HostName, 22), truncate(h.User, 12), strings.Join(trailer, "  "))
	}

	// Reserve room for fixed chrome (title, rule, column header, "+ new
	// host", blank, help ≈ 6 lines) and scroll the rest.
	visible, above, below := windowLines(rowLines, m.sshCursor, m.height-6)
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
	if m.sshCursor == len(m.sshRows) {
		cursor = cursorStyle.Render("> ")
	}
	b.WriteString(cursor + dimStyle.Render("+ new host") + "\n\n")
	b.WriteString(helpBar("enter", "edit", "o", "open session", "p", "password auth", "s", "save password", "x", "forget password",
		"a", "ask claude", "r", "run tool", "/", "filter", "n", "new", "c", "comment", "d", "delete", "tab", "domains", "esc", "back"))
	return b.String()
}

// ---- ssh host form ----

const (
	fieldHost = iota
	fieldHostName
	fieldUser
	fieldPort
	fieldIdentity
	fieldComment
	fieldCount
)

func (m *Model) initSSHHostForm(h sshconfig.HostEntry) {
	m.formLabels = []string{"Host", "HostName", "User", "Port", "IdentityFile", "Comment"}
	values := []string{h.Alias, h.HostName, h.User, h.Port, h.IdentityFile, h.Comment}
	m.formFields = make([]textinput.Model, fieldCount)
	for i := 0; i < fieldCount; i++ {
		ti := textinput.New()
		ti.SetValue(values[i])
		m.formFields[i] = ti
	}
	m.formFocus = 0
	m.formFields[0].Focus()
	m.formErr = ""
	// The canonical marker isn't editable in the form, but it must survive
	// an edit round-trip — losing it would orphan the derived block's
	// mapping to its synced host.
	m.formCanonical = h.Canonical
}

func (m Model) updateSSHHostForm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenSSHHosts
		m.loadSSHHosts()
		return m, nil
	case "tab", "down":
		m.formFields[m.formFocus].Blur()
		m.formFocus = (m.formFocus + 1) % fieldCount
		m.formFields[m.formFocus].Focus()
		return m, nil
	case "shift+tab", "up":
		m.formFields[m.formFocus].Blur()
		m.formFocus = (m.formFocus - 1 + fieldCount) % fieldCount
		m.formFields[m.formFocus].Focus()
		return m, nil
	case "enter":
		return m.saveSSHHostForm()
	}
	var cmd tea.Cmd
	m.formFields[m.formFocus], cmd = m.formFields[m.formFocus].Update(msg)
	return m, cmd
}

// repointSSHAlias moves every link from oldAlias to newAlias and saves
// (see core.RepointSSHAlias).
func (m *Model) repointSSHAlias(oldAlias, newAlias string) {
	core.RepointSSHAlias(m.store, oldAlias, newAlias)
	m.save()
}

func (m Model) saveSSHHostForm() (tea.Model, tea.Cmd) {
	alias := strings.TrimSpace(m.formFields[fieldHost].Value())
	hostName := strings.TrimSpace(m.formFields[fieldHostName].Value())
	if alias == "" || hostName == "" {
		m.formErr = "Host and HostName are required"
		return m, nil
	}
	port := strings.TrimSpace(m.formFields[fieldPort].Value())
	if port != "" {
		if _, err := strconv.Atoi(port); err != nil {
			m.formErr = "Port must be a number"
			return m, nil
		}
	}
	entry := sshconfig.HostEntry{
		Alias:        alias,
		HostName:     hostName,
		User:         strings.TrimSpace(m.formFields[fieldUser].Value()),
		Port:         port,
		IdentityFile: strings.TrimSpace(m.formFields[fieldIdentity].Value()),
		Comment:      strings.TrimSpace(m.formFields[fieldComment].Value()),
		Canonical:    m.formCanonical, // survives edit round-trips
	}
	// Renames in place and repoints linked domains, records the edit into
	// synced projects, and links the current project's unlinked domains
	// whose IP/name equals the HostName (core.SaveHost).
	var autoLink []*store.Project
	if m.curProject != nil {
		autoLink = []*store.Project{m.curProject}
	}
	if _, err := core.SaveHost(m.store, entry, m.formEditing, autoLink, false); err != nil {
		m.formErr = err.Error()
		return m, nil
	}
	m.formErr = ""
	m.loadSSHHosts()
	m.save()
	if m.curProject != nil {
		m.rebuildRows()
	}

	if m.formForDomain != nil {
		oldKey := m.formForDomain.VaultKey()
		m.formForDomain.SSHHostName = alias
		m.formForDomain.Touch()
		m.resyncDomainAuthState(m.formForDomain, oldKey)
		m.save()
		m.rebuildRows()
		m.formForDomain = nil
		m.screen = screenDomains
		return m, nil
	}

	m.screen = screenSSHHosts
	m.loadSSHHosts()
	return m, nil
}

func (m Model) viewSSHHostForm() string {
	title := "New SSH host"
	if m.formEditing != "" {
		title = "Edit SSH host — " + m.formEditing
	}
	var b strings.Builder
	b.WriteString(m.header(title))
	for i, label := range m.formLabels {
		b.WriteString(fmt.Sprintf("%-13s %s\n", label+":", m.formFields[i].View()))
	}
	if m.formErr != "" {
		b.WriteString("\n" + badStyle.Render("✗ "+m.formErr) + "\n")
	}
	b.WriteString("\n" + helpBar("tab/shift+tab", "move", "enter", "save", "esc", "cancel"))
	return b.String()
}

// SSH session launch lives in vault.go (openSSHSession / connectWithVault),
// since it needs to consult the password vault before falling back to a
// plain interactive ssh.

// hostRow is the list row of a host block, with its machine's password state.
func (m *Model) hostRow(h *sshconfig.HostEntry, domains []string, ha store.HostAuth) sshHostRow {
	r := sshHostRow{host: h, target: h.Alias, domains: domains}
	if !isPatternHost(h.Alias) {
		r.passwordAuth, r.passwordSaved = core.MachineStateWith(m.store, ha, core.HostKeys(*h))
	}
	return r
}

// isPatternHost: a wildcard block ("*", "*.example.com") is no machine.
func isPatternHost(alias string) bool {
	return strings.ContainsAny(alias, "*?!")
}
