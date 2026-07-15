package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/probe"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/whois"
)

// ---- async messages ----

type resolveMsg struct {
	res    probe.ResolveResult
	domain string
}

type tlsMsg struct {
	res    probe.TLSResult
	domain string
}

type whoisMsg struct {
	ip   string
	info whois.Info
	err  error
}

func resolveCmd(host string) tea.Cmd {
	return func() tea.Msg {
		return resolveMsg{res: probe.Resolve(host), domain: host}
	}
}

// startResolve marks host as resolving (so the list can show "resolving…")
// and returns the command that performs the DNS lookup.
func (m *Model) startResolve(host string) tea.Cmd {
	if m.resolving == nil {
		m.resolving = map[string]bool{}
	}
	m.resolving[host] = true
	return resolveCmd(host)
}

func tlsCmd(host string) tea.Cmd {
	return func() tea.Msg {
		return tlsMsg{res: probe.CheckTLS(host), domain: host}
	}
}

// whoisCmd looks up netname/mnt-by for ip. Results are cached forever by
// internal/whois, so this is only ever a real network call once per IP for
// the lifetime of the machine.
func whoisCmd(ip string) tea.Cmd {
	return func() tea.Msg {
		info, err := whois.Lookup(ip)
		return whoisMsg{ip: ip, info: info, err: err}
	}
}

// whoisCmdIfMissing returns whoisCmd(ip) only if ip isn't already cached, to
// avoid firing redundant lookups for domains sharing an IP.
func whoisCmdIfMissing(ip string) tea.Cmd {
	if ip == "" {
		return nil
	}
	if _, ok := whois.Get(ip); ok {
		return nil
	}
	return whoisCmd(ip)
}

func (m Model) onResolve(msg resolveMsg) (tea.Model, tea.Cmd) {
	delete(m.resolving, msg.domain)
	d := m.curProject.FindDomain(msg.domain)
	if d == nil {
		return m, nil
	}
	if msg.res.Err != nil {
		m.rebuildRows()
		return m, nil
	}
	oldKey := d.VaultKey() // before the IP/link updates below
	if d.IP != msg.res.IP {
		d.IP = msg.res.IP
		d.Touch()
	}
	// A manual override that now equals the auto-match is redundant — collapse
	// it so the card doesn't keep showing "manual override" with a reset that
	// appears to do nothing.
	normalizeSSHLink(d)
	if !d.Pinned() {
		alias, _ := sshconfig.MatchByIPOrName(d.IP, d.Host)
		if alias != d.SSHHostName {
			d.SSHHostName = alias
			d.Touch()
			// The effective target (VaultKey) just changed — re-derive the
			// password-auth flags so they reflect the new target.
			m.resyncDomainAuthState(d, oldKey)
		}
	}
	m.store.Save()
	m.rebuildRows()
	return m, tea.Batch(tlsCmd(d.Host), whoisCmdIfMissing(d.IP))
}

func (m Model) onWhois(msg whoisMsg) (tea.Model, tea.Cmd) {
	m.rebuildRows()
	return m, nil
}

func (m Model) onTLS(msg tlsMsg) (tea.Model, tea.Cmd) {
	d := m.curProject.FindDomain(msg.domain)
	if d == nil {
		return m, nil
	}
	valid := msg.res.Valid
	d.TLSValid = &valid
	if !msg.res.Expiry.IsZero() {
		exp := msg.res.Expiry
		d.TLSExpiry = &exp
	}
	d.LastChecked = time.Now()
	m.store.Save()
	m.rebuildRows()
	return m, nil
}

// ---- domains screen ----

func (m *Model) effectiveHost(d *store.Domain) string {
	return d.EffectiveSSHHost()
}

// hostByAlias looks up a parsed ~/.ssh/config host entry by its alias from
// the list loaded for the current project (m.sshHosts is kept fresh by
// rematchSSHHosts on project entry).
func (m *Model) hostByAlias(alias string) (sshconfig.HostEntry, bool) {
	for _, h := range m.sshHosts {
		if h.Alias == alias {
			return h, true
		}
	}
	return sshconfig.HostEntry{}, false
}

// groupHostIP returns the real address of an ssh-host group: the host's
// configured HostName from ~/.ssh/config (through the canonical→local
// mapping for synced hosts). Only when no block answers to the name does it
// fall back to a domain's resolved IP — a manually linked domain can resolve
// to a different address than the host it's pinned to, so the host's own
// HostName takes priority.
func (m *Model) groupHostIP(alias string, ds []*store.Domain) string {
	if h, ok := m.hostByAlias(m.localSSHAlias(alias)); ok && h.HostName != "" {
		return h.HostName
	}
	for _, d := range ds {
		if d.IP != "" {
			return d.IP
		}
	}
	return ""
}

func (m *Model) rebuildRows() {
	if m.curProject == nil {
		m.rows = nil
		return
	}
	var domains []*store.Domain
	for i := range m.curProject.Domains {
		d := &m.curProject.Domains[i]
		netname := ""
		if info, ok := whois.Get(d.IP); ok {
			netname = info.NetName
		}
		if !m.matchesFilter(d.Host, d.IP, netname, d.Comment, d.EffectiveSSHHost()) {
			continue
		}
		domains = append(domains, d)
	}

	sortFn := func(a, b *store.Domain) bool {
		switch m.sort {
		case sortByLastChecked:
			return a.LastChecked.Before(b.LastChecked)
		case sortByExpiry:
			ae, be := time.Time{}, time.Time{}
			if a.TLSExpiry != nil {
				ae = *a.TLSExpiry
			}
			if b.TLSExpiry != nil {
				be = *b.TLSExpiry
			}
			return ae.Before(be)
		default:
			return a.Host < b.Host
		}
	}

	switch m.group {
	case groupFlat:
		sort.SliceStable(domains, func(i, j int) bool { return sortFn(domains[i], domains[j]) })
		m.rows = nil
		for _, d := range domains {
			m.rows = append(m.rows, domainRow{domain: d})
		}
	case groupByTLS:
		groups := map[string][]*store.Domain{}
		order := []string{"valid", "invalid", "unchecked"}
		for _, d := range domains {
			key := "unchecked"
			if d.TLSValid != nil {
				if *d.TLSValid {
					key = "valid"
				} else {
					key = "invalid"
				}
			}
			groups[key] = append(groups[key], d)
		}
		m.rows = nil
		for _, key := range order {
			ds := groups[key]
			if len(ds) == 0 {
				continue
			}
			sort.SliceStable(ds, func(i, j int) bool { return sortFn(ds[i], ds[j]) })
			m.rows = append(m.rows, domainRow{isHeader: true, header: key})
			for _, d := range ds {
				m.rows = append(m.rows, domainRow{domain: d})
			}
		}
	default: // groupBySSHHost
		groups := map[string][]*store.Domain{}
		var hostOrder []string
		for _, d := range domains {
			key := m.effectiveHost(d)
			if key == "" {
				key = "no ssh host"
			}
			if _, ok := groups[key]; !ok {
				hostOrder = append(hostOrder, key)
			}
			groups[key] = append(groups[key], d)
		}
		sort.Slice(hostOrder, func(i, j int) bool {
			if hostOrder[i] == "no ssh host" {
				return false
			}
			if hostOrder[j] == "no ssh host" {
				return true
			}
			return hostOrder[i] < hostOrder[j]
		})
		m.rows = nil
		for _, key := range hostOrder {
			ds := groups[key]
			sort.SliceStable(ds, func(i, j int) bool { return sortFn(ds[i], ds[j]) })
			label := key
			if key != "no ssh host" {
				if ip := m.groupHostIP(key, ds); ip != "" {
					label += " [" + ip + "]"
				}
				if ds[0].Pinned() {
					label += " (pinned)"
				}
			}
			m.rows = append(m.rows, domainRow{isHeader: true, header: label})
			for _, d := range ds {
				m.rows = append(m.rows, domainRow{domain: d})
			}
		}
	}
}

// updateDomains treats the bottom input line as one more row at index
// len(m.rows) (the "input row"). Navigating onto it (with Down/Up, same as
// the "+ new project" row on the Projects screen) gives the input exclusive
// focus, so every key — including letters that double as shortcuts like
// g/s/h/r/d/space — types normally. Off that row, those letters act as
// shortcuts instead, since nothing is being typed.
func (m Model) updateDomains(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// While typing a filter, keystrokes edit it (arrows still navigate).
	if m.filtering {
		switch msg.String() {
		case "esc":
			m.clearFilter()
			m.rebuildRows()
			m.domCursor = firstSelectableRow(m.rows)
			return m, nil
		case "enter":
			m.filtering = false
			m.filter.Blur()
			m.domCursor = firstSelectableRow(m.rows)
			return m, nil
		case "up":
			m.moveCursor(-1)
			return m, nil
		case "down":
			m.moveCursor(1)
			return m, nil
		}
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		m.rebuildRows()
		if m.domCursor > len(m.rows) {
			m.domCursor = firstSelectableRow(m.rows)
		}
		return m, cmd
	}

	onInputRow := m.domCursor == len(m.rows)
	if onInputRow {
		m.input.Focus()
	} else {
		m.input.Blur()
	}

	switch msg.String() {
	case "esc":
		if m.filterQuery() != "" {
			m.clearFilter()
			m.rebuildRows()
			m.domCursor = firstSelectableRow(m.rows)
			return m, nil
		}
		m.input.SetValue("")
		m.input.Blur()
		m.screen = screenProjects
		return m, nil
	case "up":
		m.moveCursor(-1)
		return m, nil
	case "down":
		m.moveCursor(1)
		return m, nil
	case "enter":
		if onInputRow {
			val := strings.TrimSpace(m.input.Value())
			if val != "" {
				m.pendingHost = val
				m.addChoice = 0
				m.input.SetValue("")
				m.screen = screenAddPrompt
			}
			return m, nil
		}
		if d := m.curRowDomain(); d != nil {
			m.openDomainCard(d)
		}
		return m, nil
	}

	if onInputRow {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}

	switch msg.String() {
	case "k":
		m.moveCursor(-1)
	case "j":
		m.moveCursor(1)
	case "g":
		m.group = (m.group + 1) % 3
		m.rebuildRows()
	case "s":
		m.sort = (m.sort + 1) % 3
		m.rebuildRows()
	case "/":
		m.startFilter()
		return m, nil
	case "ctrl+g":
		// Project-level git sync: just this project in its own repo.
		(&m).openGitSync(m.curProject.Name)
		return m, nil
	case "h", "tab":
		m.clearFilter()
		m.screen = screenSSHHosts
		m.loadSSHHosts()
	case "R":
		// Re-resolve every domain in the project (DNS may have changed; also
		// re-checks ssh-host match, TLS and whois).
		var cmds []tea.Cmd
		for i := range m.curProject.Domains {
			cmds = append(cmds, m.startResolve(m.curProject.Domains[i].Host))
		}
		m.rebuildRows()
		return m, tea.Batch(cmds...)
	case " ":
		if d := m.curRowDomain(); d != nil {
			m.selected[d.Host] = !m.selected[d.Host]
		}
	case "r":
		m.collectToolTargets()
		if len(m.toolTargets) > 0 {
			m.toolList, _ = listToolsSafe()
			m.toolCursor = 0
			m.toolHostOverride = ""
			m.clearFilter()
			m.toolPickerReturnScreen = screenDomains
			m.screen = screenRunToolPicker
		}
	case "d":
		if d := m.curRowDomain(); d != nil {
			return m.askConfirm(fmt.Sprintf("Remove domain %q?", d.Host), "deleteDomain", d.Host, screenDomains)
		}
	}
	return m, nil
}

// moveCursor moves the row cursor by delta, skipping group headers. The
// input row (index len(m.rows)) is a valid resting place at either end.
func (m *Model) moveCursor(delta int) {
	n := len(m.rows)
	i := m.domCursor + delta
	for i >= 0 && i < n && m.rows[i].isHeader {
		i += delta
	}
	if i < 0 || i > n {
		return
	}
	m.domCursor = i
}

func (m *Model) curRowDomain() *store.Domain {
	if m.domCursor < 0 || m.domCursor >= len(m.rows) {
		return nil
	}
	return m.rows[m.domCursor].domain
}

func (m *Model) collectToolTargets() {
	m.toolTargets = nil
	any := false
	for h := range m.selected {
		if m.selected[h] {
			any = true
			break
		}
	}
	if any {
		for i := range m.curProject.Domains {
			d := &m.curProject.Domains[i]
			if m.selected[d.Host] {
				m.toolTargets = append(m.toolTargets, d)
			}
		}
		return
	}
	if d := m.curRowDomain(); d != nil {
		m.toolTargets = []*store.Domain{d}
	}
}

func (m *Model) openDomainCard(d *store.Domain) {
	m.cardDomain = d
	m.cardChoice = 0
	m.cardNote = ""
	m.rebuildCardItems()
	m.screen = screenDomainCard
}

func (m *Model) rebuildCardItems() {
	d := m.cardDomain
	// Callers like the save-password flow run both from the card AND from
	// the connect wizard, where no card was ever opened — nothing to rebuild.
	if d == nil {
		m.cardItems = nil
		return
	}
	passwordAuthLabel := "off"
	if d.SSHPasswordAuth {
		passwordAuthLabel = "on"
	}
	m.cardItems = []string{
		"Open SSH session",
		"Run tool...",
		"Refresh (re-resolve, TLS, whois)",
		"Link to SSH host...",
	}
	if d.EffectiveSSHHost() == "" && d.IP != "" {
		m.cardItems = append(m.cardItems, "Create SSH host...")
	}
	if d.SSHOverride != "" {
		m.cardItems = append(m.cardItems, "Reset SSH link")
	}
	m.cardItems = append(m.cardItems,
		"Edit comment",
		fmt.Sprintf("Toggle password auth (%s)", passwordAuthLabel),
		"Change SSH user",
	)
	if d.SSHPasswordAuth {
		if d.SSHPasswordSaved {
			m.cardItems = append(m.cardItems, "View saved password", "Update saved password", "Clear saved password")
		} else {
			m.cardItems = append(m.cardItems, "Save password")
		}
	}
	m.cardItems = append(m.cardItems, "Remove")

	// The item list changes shape with state (e.g. toggling password auth
	// adds/removes save items), so keep the cursor in range.
	if m.cardChoice >= len(m.cardItems) {
		m.cardChoice = len(m.cardItems) - 1
	}
	if m.cardChoice < 0 {
		m.cardChoice = 0
	}
}

// truncate shortens s to at most width runes, appending an ellipsis when it
// doesn't fit — used to keep fixed-width list columns aligned even when
// real-world values (like a long WHOIS netname) would otherwise overflow.
func truncate(s string, width int) string {
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	if width <= 1 {
		return string(r[:width])
	}
	return string(r[:width-1]) + "…"
}

// renderTabs draws the Domains / SSH Hosts tab bar shared by both screens,
// so it's clear at a glance which view you're in and that there's another
// one a keypress away.
func renderTabs(active string) string {
	domTab, sshTab := "Domains", "SSH Hosts"
	if active == "domains" {
		domTab, sshTab = tabActive.Render(domTab), tabInactive.Render(sshTab)
	} else {
		domTab, sshTab = tabInactive.Render(domTab), tabActive.Render(sshTab)
	}
	return domTab + " " + sshTab
}

func (m Model) viewDomains() string {
	var b strings.Builder
	groupName := map[groupMode]string{groupBySSHHost: "ssh-host", groupFlat: "flat", groupByTLS: "tls"}[m.group]
	sortName := map[sortMode]string{sortByName: "name", sortByLastChecked: "last-checked", sortByExpiry: "expiry"}[m.sort]

	b.WriteString(titleStyle.Render(m.curProject.Name) + "   " + renderTabs("domains") + "\n")
	b.WriteString(dimStyle.Render(fmt.Sprintf("group: %s · sort: %s", groupName, sortName)) + "\n")
	if m.curProject.SyncRemote != "" {
		b.WriteString(m.projectSyncLine() + "\n")
	}
	if fl := m.filterLine(); fl != "" {
		b.WriteString(fl + "\n")
	}
	b.WriteString(rule(m.width) + "\n")

	if len(m.rows) > 0 {
		// 4-space prefix matches the data rows' cursor(2) + select-mark(2)
		// columns so headers line up with their values.
		b.WriteString(dimStyle.Render(fmt.Sprintf("    %-30s %-16s %-18s %-12s %s", "DOMAIN", "IP", "NETNAME", "TLS", "COMMENT")) + "\n")
	}

	rowLines := make([]string, len(m.rows))
	for i, row := range m.rows {
		if row.isHeader {
			rowLines[i] = groupStyle.Render("▾ " + row.header)
			continue
		}
		d := row.domain
		cursor := "  "
		if i == m.domCursor {
			cursor = cursorStyle.Render("> ")
		}
		mark := "  "
		if m.selected[d.Host] {
			mark = selectedStyle.Render("* ")
		}
		ip := d.IP
		if ip == "" {
			ip = "—"
		}
		if m.resolving[d.Host] {
			ip = "resolving…"
		}
		// Pad the TLS status as plain text *before* styling — styling adds
		// ANSI bytes that would otherwise throw off column width if padded
		// afterward (Sprintf counts escape codes as visible characters).
		tlsPlain := "—"
		if d.TLSValid != nil {
			if *d.TLSValid {
				days := "?"
				if d.TLSExpiry != nil {
					days = fmt.Sprintf("%dd", int(time.Until(*d.TLSExpiry).Hours()/24))
				}
				tlsPlain = "valid " + days
			} else {
				tlsPlain = "invalid"
			}
		}
		tlsPadded := fmt.Sprintf("%-12s", tlsPlain)
		tls := tlsPadded
		if d.TLSValid != nil {
			if *d.TLSValid {
				tls = okStyle.Render(tlsPadded)
			} else {
				tls = badStyle.Render(tlsPadded)
			}
		}
		netname := "—"
		if info, ok := whois.Get(d.IP); ok && info.NetName != "" {
			netname = info.NetName
		}
		comment := ""
		if d.Comment != "" {
			comment = "💬 " + truncate(d.Comment, 30)
		}
		line := fmt.Sprintf("%-30s %-16s %-18s %s %s",
			truncate(d.Host, 30), truncate(ip, 16), truncate(netname, 18), tls, dimStyle.Render(comment))
		rowLines[i] = cursor + mark + line
	}

	// Reserve room for the fixed chrome (title, group/sort, [sync line],
	// rule, column header, blank, input, blank, help ≈ 8-9 lines) and
	// scroll the rest.
	reserve := 8
	if m.curProject.SyncRemote != "" {
		reserve = 9
	}
	visible, above, below := windowLines(rowLines, m.domCursor, m.height-reserve)
	if above > 0 {
		b.WriteString(scrollHint(above, true) + "\n")
	}
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(scrollHint(below, false) + "\n")
	}

	inputCursor := "  "
	if m.domCursor == len(m.rows) {
		inputCursor = cursorStyle.Render("> ")
	}
	b.WriteString("\n" + inputCursor + m.input.View() + "\n\n")
	if m.domCursor == len(m.rows) {
		b.WriteString(helpBar("enter", "add domain", "↑", "back to list", "esc", "cancel"))
	} else {
		b.WriteString(helpBar(
			"↓", "type a domain", "enter", "open", "/", "filter", "space", "select",
			"r", "run tool", "R", "refresh all", "g", "group", "s", "sort", "tab", "ssh hosts", "d", "delete", "esc", "back",
		))
	}
	return b.String()
}

// ---- add flow ----

func (m Model) updateAddPrompt(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenDomains
	case "up", "k", "down", "j":
		m.addChoice = 1 - m.addChoice
	case "enter":
		if m.addChoice == 0 {
			return m.addAsDomain()
		}
		return m.addAsSSHHost()
	}
	return m, nil
}

func (m Model) viewAddPrompt() string {
	opts := []string{"Domain   (resolve + match ssh config)", "SSH host (use directly as ssh target)"}
	var b strings.Builder
	b.WriteString(m.header("Add"))
	b.WriteString(fmt.Sprintf("Add %s as:\n\n", selectedStyle.Render(m.pendingHost)))
	for i, o := range opts {
		cursor := "  "
		if i == m.addChoice {
			cursor = cursorStyle.Render("> ")
		}
		b.WriteString(cursor + o + "\n")
	}
	b.WriteString("\n" + helpBar("↑↓", "choose", "enter", "confirm", "esc", "cancel"))
	return b.String()
}

// normalizeHost canonicalizes user-typed domain names: DNS is
// case-insensitive and a trailing dot is the same name, so "A.com." and
// "a.com" must not become two entries.
func normalizeHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
}

func (m Model) addAsDomain() (tea.Model, tea.Cmd) {
	host := normalizeHost(m.pendingHost)
	if host == "" {
		m.screen = screenDomains
		return m, nil
	}
	if m.curProject.FindDomain(host) == nil {
		m.curProject.AddDomain(store.Domain{Host: host}).Touch()
		m.store.Save()
	}
	m.rebuildRows()
	m.domCursor = len(m.rows) // stay on the input row to keep adding
	m.screen = screenDomains
	return m, m.startResolve(host)
}

func (m Model) addAsSSHHost() (tea.Model, tea.Cmd) {
	m.formForDomain = nil
	m.formEditing = ""
	m.initSSHHostForm(sshconfig.HostEntry{HostName: m.pendingHost, User: "root"})
	m.screen = screenSSHHostForm
	return m, nil
}

// updateAddUser drives the "no matching ssh host" connect wizard: username
// (stage 0) → force password-auth toggle (stage 1) → if password-auth was
// just turned on and nothing's saved yet, offer to remember the password via
// the encrypted vault (stage 2). Confirming saves everything onto the domain
// and opens the SSH session.
func (m Model) updateAddUser(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenDomainCard
		return m, nil
	case "enter":
		switch m.connectStage {
		case 0:
			user := strings.TrimSpace(m.connectInput.Value())
			if user == "" {
				user = "root"
			}
			if m.connectDomain.SSHUser != user {
				m.connectDomain.SSHUser = user
				m.connectDomain.Touch()
			}
			m.store.Save()
			if m.connectUserOnly {
				// "Change SSH user" — just persist and return, no reconnect.
				m.connectUserOnly = false
				m.rebuildCardItems()
				m.screen = screenDomainCard
				return m, nil
			}
			m.connectStage = 1
			return m, nil
		case 1:
			// markPasswordAuth sets the flag on every domain sharing the
			// target — including this one — and stamps the ones that change.
			m.markPasswordAuth(m.connectDomain.VaultKey(), m.connectPasswordAuth)
			if m.connectPasswordAuth && !m.connectDomain.SSHPasswordSaved {
				m.connectSaveWanted = false
				m.connectStage = 2
				return m, nil
			}
			if !m.connectDomain.SSHUserAsked {
				m.connectDomain.SSHUserAsked = true
				m.connectDomain.Touch()
			}
			m.store.Save()
			d := m.connectDomain
			m.screen = screenDomainCard
			return m.connectWithVault(d)
		default: // stage 2
			if !m.connectDomain.SSHUserAsked {
				m.connectDomain.SSHUserAsked = true
				m.connectDomain.Touch()
			}
			m.store.Save()
			d := m.connectDomain
			m.screen = screenDomainCard
			if m.connectSaveWanted {
				m.saveThenConnect = true
				return m.ensureVaultThen("save", d)
			}
			return m.connectWithVault(d)
		}
	}
	switch m.connectStage {
	case 1:
		switch msg.String() {
		case "left", "right", "y", "n", " ":
			m.connectPasswordAuth = !m.connectPasswordAuth
		}
		return m, nil
	case 2:
		switch msg.String() {
		case "left", "right", "y", "n", " ":
			m.connectSaveWanted = !m.connectSaveWanted
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.connectInput, cmd = m.connectInput.Update(msg)
	return m, cmd
}

func (m Model) viewAddUser() string {
	if m.connectUserOnly {
		return m.header("Change SSH user — "+m.connectDomain.Host) +
			fmt.Sprintf("SSH user: %s\n\n%s", m.connectInput.View(), helpBar("enter", "save", "esc", "cancel"))
	}
	h := m.header("Connect — " + m.connectDomain.Host)
	switch m.connectStage {
	case 0:
		return h + fmt.Sprintf("No matching SSH host in ~/.ssh/config, connecting via IP.\nSSH user: %s\n\n%s",
			m.connectInput.View(), helpBar("enter", "next", "esc", "cancel"))
	case 1:
		return h + fmt.Sprintf("Force password authentication?\n%s\n%s\n\n%s",
			toggleOption("on", "off", m.connectPasswordAuth),
			dimStyle.Render("adds -o PreferredAuthentications=password -o PubkeyAuthentication=no"),
			helpBar("←→/y/n", "toggle", "enter", "connect", "esc", "cancel"))
	default:
		return h + fmt.Sprintf("Remember this password (encrypted, via a master password)?\n%s\n\n%s",
			toggleOption("yes", "no", m.connectSaveWanted), helpBar("←→/y/n", "toggle", "enter", "confirm", "esc", "cancel"))
	}
}

// ---- domain card ----

func (m Model) updateDomainCard(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Defensive: if the card state is missing (e.g. reached through a stale
	// navigation path), bail out to the list instead of indexing into an
	// empty menu.
	if m.cardDomain == nil || len(m.cardItems) == 0 {
		m.screen = screenDomains
		return m, nil
	}
	if m.cardChoice < 0 || m.cardChoice >= len(m.cardItems) {
		m.cardChoice = 0
	}
	switch msg.String() {
	case "esc":
		m.screen = screenDomains
	case "up", "k":
		if m.cardChoice > 0 {
			m.cardChoice--
		}
	case "down", "j":
		if m.cardChoice < len(m.cardItems)-1 {
			m.cardChoice++
		}
	case "enter":
		choice := m.cardItems[m.cardChoice]
		switch {
		case choice == "Open SSH session":
			m.prevScreen = screenDomainCard
			return m.startConnect(m.cardDomain)
		case choice == "Run tool...":
			m.toolTargets = []*store.Domain{m.cardDomain}
			m.toolList, _ = listToolsSafe()
			m.toolCursor = 0
			m.toolHostOverride = ""
			m.clearFilter()
			m.toolPickerReturnScreen = screenDomainCard
			m.screen = screenRunToolPicker
		case choice == "Refresh (re-resolve, TLS, whois)":
			d := m.cardDomain
			m.cardNote = ""
			m.screen = screenDomains
			return m, m.startResolve(d.Host)
		case choice == "Link to SSH host...":
			m.loadSSHHosts()
			m.formForDomain = m.cardDomain
			m.linkChoice = 0
			m.screen = screenLinkSSHHost
		case choice == "Create SSH host...":
			m.formForDomain = m.cardDomain
			m.formEditing = ""
			m.initSSHHostForm(sshconfig.HostEntry{Alias: m.cardDomain.Host, HostName: m.cardDomain.IP, User: "root", Port: "22"})
			m.screen = screenSSHHostForm
		case choice == "Reset SSH link":
			oldKey := m.cardDomain.VaultKey()
			m.cardDomain.SSHOverride = ""
			m.cardDomain.Touch()
			m.resyncDomainAuthState(m.cardDomain, oldKey)
			m.store.Save()
			m.rebuildRows()
			m.screen = screenDomains
		case choice == "Edit comment":
			m.commentForHost = false
			ci := textinput.New()
			ci.SetValue(m.cardDomain.Comment)
			ci.Focus()
			m.commentInput = ci
			m.screen = screenEditComment
		case strings.HasPrefix(choice, "Toggle password auth"):
			// Don't set the flag directly first: markPasswordAuth only
			// touches domains whose value CHANGES, so pre-setting would
			// leave the toggled domain itself unstamped for the sync merge.
			newVal := !m.cardDomain.SSHPasswordAuth
			m.markPasswordAuth(m.cardDomain.VaultKey(), newVal)
			m.store.Save()
			m.rebuildCardItems()
		case choice == "Change SSH user":
			m.prevScreen = screenDomainCard
			m.connectDomain = m.cardDomain
			m.connectUserOnly = true
			m.connectStage = 0
			ci := textinput.New()
			def := m.cardDomain.SSHUser
			if def == "" {
				def = "root"
			}
			ci.SetValue(def)
			ci.Focus()
			ci.CursorEnd()
			m.connectInput = ci
			m.connectPasswordAuth = m.cardDomain.SSHPasswordAuth
			m.screen = screenAddUser
		case choice == "View saved password":
			m.prevScreen = screenDomainCard
			return m.ensureVaultThen("view", m.cardDomain)
		case choice == "Save password" || choice == "Update saved password":
			m.prevScreen = screenDomainCard
			m.saveThenConnect = false
			return m.ensureVaultThen("save", m.cardDomain)
		case choice == "Clear saved password":
			m.prevScreen = screenDomainCard
			m.secretDomain = m.cardDomain
			return m.askConfirm(fmt.Sprintf("Clear saved password for %q?", m.cardDomain.Host), "clearPassword", m.cardDomain.Host, screenDomainCard)
		case choice == "Remove":
			return m.askConfirm(fmt.Sprintf("Remove domain %q?", m.cardDomain.Host), "deleteDomain", m.cardDomain.Host, screenDomains)
		}
	}
	return m, nil
}

// startConnect opens an SSH session for d, first prompting for a username
// (and optional password-auth) if d has no matched/linked ssh config host
// and hasn't been asked before.
func (m Model) startConnect(d *store.Domain) (tea.Model, tea.Cmd) {
	if d.EffectiveSSHHost() == "" && d.IP == "" {
		m.cardNote = "Can't connect: no ssh host and no resolved IP yet (resolution may have failed)."
		m.screen = screenDomainCard
		return m, nil
	}
	if d.EffectiveSSHHost() == "" && !d.SSHUserAsked {
		m.connectUserOnly = false
		m.connectDomain = d
		m.connectStage = 0
		ci := textinput.New()
		def := d.SSHUser
		if def == "" {
			def = "root"
		}
		ci.SetValue(def)
		ci.Focus()
		ci.CursorEnd()
		m.connectInput = ci
		m.connectPasswordAuth = d.SSHPasswordAuth
		m.screen = screenAddUser
		return m, nil
	}
	return m.connectWithVault(d)
}

func (m Model) viewDomainCard() string {
	d := m.cardDomain
	var b strings.Builder
	b.WriteString(m.header(d.Host))
	ip := d.IP
	if ip == "" {
		ip = "—"
	}
	b.WriteString(fmt.Sprintf("ip:        %s\n", ip))
	if info, ok := whois.Get(d.IP); ok {
		if info.NetName != "" {
			b.WriteString(fmt.Sprintf("netname:   %s\n", info.NetName))
		}
		if info.MntBy != "" {
			b.WriteString(fmt.Sprintf("mnt-by:    %s\n", info.MntBy))
		}
	}
	host := d.EffectiveSSHHost()
	if host == "" {
		b.WriteString("ssh host:  —\n")
	} else {
		user := d.SSHUser
		if user == "" {
			user = "root"
		}
		// Show where the alias actually points (its ~/.ssh/config HostName),
		// so a manual link to the wrong host is obvious. For a synced host
		// materialized under a derived local alias, show that too.
		localAlias := (&m).localSSHAlias(host)
		target := ""
		if h, ok := m.hostByAlias(localAlias); ok && h.HostName != "" && h.HostName != host {
			target = "  →  " + h.HostName
		}
		local := ""
		if localAlias != host {
			local = dimStyle.Render("  (local: " + localAlias + ")")
		}
		b.WriteString(fmt.Sprintf("ssh host:  %s%s%s  (user: %s)\n", host, target, local, user))
		if d.Pinned() {
			b.WriteString("link:      " + selectedStyle.Render("manual override") + dimStyle.Render(" — reset to use auto-match") + "\n")
		} else {
			b.WriteString("link:      " + dimStyle.Render("auto-matched from ~/.ssh/config") + "\n")
		}
	}
	if d.TLSValid != nil {
		if *d.TLSValid {
			exp := ""
			if d.TLSExpiry != nil {
				exp = fmt.Sprintf(", expires in %dd", int(time.Until(*d.TLSExpiry).Hours()/24))
			}
			b.WriteString("tls:       " + okStyle.Render("valid"+exp) + "\n")
		} else {
			b.WriteString("tls:       " + badStyle.Render("invalid") + "\n")
		}
	}
	if d.Comment != "" {
		b.WriteString(fmt.Sprintf("comment:   %s\n", d.Comment))
	}
	if d.SSHPasswordAuth {
		saved := dimStyle.Render(" (no saved password)")
		if d.SSHPasswordSaved {
			saved = okStyle.Render(fmt.Sprintf(" (password saved for %s)", d.VaultTarget()))
		}
		b.WriteString(badStyle.Render("password auth: forced") + saved + "\n")
	}
	b.WriteString("\n")
	for i, item := range m.cardItems {
		cursor := "  "
		if i == m.cardChoice {
			cursor = cursorStyle.Render("> ")
		}
		b.WriteString(cursor + item + "\n")
	}
	if m.cardNote != "" {
		b.WriteString("\n" + badStyle.Render("✗ "+m.cardNote) + "\n")
	}
	b.WriteString("\n" + helpBar("↑↓", "choose", "enter", "select", "esc", "back"))
	return b.String()
}

// ---- link ssh host picker ----

func (m Model) updateLinkSSHHost(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenDomainCard
	case "up", "k":
		if m.linkChoice > 0 {
			m.linkChoice--
		}
	case "down", "j":
		if m.linkChoice < len(m.sshHosts)-1 {
			m.linkChoice++
		}
	case "enter":
		if m.linkChoice < len(m.sshHosts) && m.formForDomain != nil {
			oldKey := m.formForDomain.VaultKey()
			// Picking a derived synced block links the domain to its
			// CANONICAL name — a machine-local derived alias must never
			// leak into the synced domain data.
			picked := m.sshHosts[m.linkChoice]
			target := picked.Alias
			if picked.Canonical != "" {
				target = picked.Canonical
			}
			m.formForDomain.SSHOverride = target
			m.formForDomain.Touch()
			m.resyncDomainAuthState(m.formForDomain, oldKey)
			m.store.Save()
			m.rebuildRows()
			m.rebuildCardItems()
		}
		m.screen = screenDomainCard
	}
	return m, nil
}

func (m Model) viewLinkSSHHost() string {
	title := "Link to SSH host"
	if m.formForDomain != nil {
		title = "Link " + m.formForDomain.Host + " to SSH host"
	}
	var b strings.Builder
	b.WriteString(m.header(title))
	if len(m.sshHosts) == 0 {
		b.WriteString(dimStyle.Render("no ssh hosts in ~/.ssh/config yet") + "\n")
	}
	rowLines := make([]string, len(m.sshHosts))
	for i, h := range m.sshHosts {
		cursor := "  "
		if i == m.linkChoice {
			cursor = cursorStyle.Render("> ")
		}
		rowLines[i] = fmt.Sprintf("%s%-20s %s", cursor, h.Alias, h.HostName)
	}
	visible, above, below := windowLines(rowLines, m.linkChoice, m.height-5)
	if above > 0 {
		b.WriteString(scrollHint(above, true) + "\n")
	}
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(scrollHint(below, false) + "\n")
	}
	b.WriteString("\n" + helpBar("↑↓", "choose", "enter", "select", "esc", "cancel"))
	return b.String()
}

// ---- edit comment ----

func (m Model) updateEditComment(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		// Return to wherever the editor was opened from: host comments come
		// from the SSH Hosts screen, domain comments from the domain card.
		// (Landing on a never-opened card would render an empty menu.)
		if m.commentForHost {
			m.screen = screenSSHHosts
		} else {
			m.screen = screenDomainCard
		}
		return m, nil
	case "enter":
		val := strings.TrimSpace(m.commentInput.Value())
		if m.commentForHost {
			h, _ := sshconfig.FindByAlias(m.commentHostAlias)
			if h != nil {
				h.Comment = val
				sshconfig.UpsertHost(*h)
			}
			m.screen = screenSSHHosts
			m.loadSSHHosts()
		} else {
			m.cardDomain.Comment = val
			m.cardDomain.Touch()
			m.store.Save()
			m.screen = screenDomainCard
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.commentInput, cmd = m.commentInput.Update(msg)
	return m, cmd
}

func (m Model) viewEditComment() string {
	title := "Edit domain comment"
	if m.commentForHost {
		title = "Edit ssh host comment — " + m.commentHostAlias
	}
	return m.header(title) + fmt.Sprintf("Comment: %s\n\n%s", m.commentInput.View(), helpBar("enter", "save", "esc", "cancel"))
}
