package ui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/runlog"
	"github.com/bakl/stool/internal/runner"
	"github.com/bakl/stool/internal/sshauto"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
)

func listToolsSafe() ([]tools.Tool, error) {
	return tools.List()
}

// ---- run tool picker ----

func (m Model) updateRunToolPicker(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.filtering {
		switch msg.String() {
		case "esc":
			m.clearFilter()
			m.toolCursor = 0
			return m, nil
		case "enter":
			m.filtering = false
			m.filter.Blur()
			m.toolCursor = 0
			return m, nil
		case "up":
			if m.toolCursor > 0 {
				m.toolCursor--
			}
			return m, nil
		case "down":
			if m.toolCursor < len(m.filteredTools())-1 {
				m.toolCursor++
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		if m.toolCursor >= len(m.filteredTools()) {
			m.toolCursor = 0
		}
		return m, cmd
	}

	ft := m.filteredTools()
	switch msg.String() {
	case "esc":
		if m.filterQuery() != "" {
			m.clearFilter()
			m.toolCursor = 0
			return m, nil
		}
		m.clearFilter()
		m.screen = m.toolPickerReturnScreen
		return m, nil
	case "/":
		m.startFilter()
		return m, nil
	case "l":
		m.runLog = runlog.Load()
		m.runLogCursor = 0
		m.screen = screenRunLog
		return m, nil
	case "up", "k":
		if m.toolCursor > 0 {
			m.toolCursor--
		}
	case "down", "j":
		if m.toolCursor < len(ft)-1 {
			m.toolCursor++
		}
	case "n":
		m.newToolName = textinput.New()
		m.newToolName.Focus()
		m.newToolScope = tools.ScopeSingle
		m.newToolTarget = tools.TargetLocal
		m.newToolFocus = 0
		m.newToolErr = ""
		m.toolNewThenAI = false
		m.screen = screenToolNew
		return m, nil
	case "a":
		m.newToolName = textinput.New()
		m.newToolName.Focus()
		m.newToolScope = tools.ScopeSingle
		m.newToolTarget = tools.TargetLocal
		m.newToolFocus = 0
		m.newToolErr = ""
		m.toolNewThenAI = true
		m.screen = screenToolNew
		return m, nil
	case "f":
		if m.toolCursor < len(ft) {
			m.aiMode = "fix"
			m.aiTargetPath = ft[m.toolCursor].Path
			m.aiPromptArea = newAIPromptArea()
			m.screen = screenAIPrompt
		}
		return m, nil
	case "d":
		if m.toolCursor < len(ft) {
			t := ft[m.toolCursor]
			return m.askConfirm(fmt.Sprintf("Delete tool %q?", t.Name), "deleteTool", t.Path, screenRunToolPicker)
		}
		return m, nil
	case "e":
		if m.toolCursor < len(ft) {
			m.prevScreen = screenRunToolPicker
			return m, openEditorCmd(ft[m.toolCursor].Path)
		}
		return m, nil
	case "enter":
		if m.toolCursor < len(ft) {
			return m.beginRunTool(ft[m.toolCursor])
		}
	}
	return m, nil
}

// recordRun appends the current run to the run log (for the "run log" screen
// and repeat).
func (m Model) recordRun(t tools.Tool) {
	proj := ""
	if m.curProject != nil {
		proj = m.curProject.Name
	}
	domains := make([]string, len(m.toolTargets))
	for i, d := range m.toolTargets {
		domains[i] = d.Host
	}
	runlog.Append(runlog.Entry{
		Project:      proj,
		Tool:         t.Name,
		Domains:      domains,
		HostOverride: m.toolHostOverride,
	})
}

// filteredTools is m.toolList narrowed by the active filter (by tool name).
func (m Model) filteredTools() []tools.Tool {
	if m.filterQuery() == "" {
		return m.toolList
	}
	var out []tools.Tool
	for _, t := range m.toolList {
		if m.matchesFilter(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func (m Model) runTargetLabel() string {
	if len(m.toolTargets) > 0 {
		names := make([]string, len(m.toolTargets))
		for i, d := range m.toolTargets {
			names[i] = d.Host
		}
		return fmt.Sprintf("on %d domain(s): %s", len(names), strings.Join(names, ", "))
	}
	if m.toolHostOverride != "" {
		return "on host: " + m.toolHostOverride
	}
	return "(no target)"
}

func (m Model) viewRunToolPicker() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Run tool") + "  " + dimStyle.Render(m.runTargetLabel()) + "\n")
	if fl := m.filterLine(); fl != "" {
		b.WriteString(fl + "\n")
	}
	b.WriteString(rule(m.width) + "\n")
	ft := m.filteredTools()
	if len(m.toolList) == 0 {
		b.WriteString(dimStyle.Render("no tools yet — press n (manual) or a (ask Claude) to create one") + "\n")
	} else if len(ft) == 0 {
		b.WriteString(dimStyle.Render("no tools match the filter") + "\n")
	}
	rowLines := make([]string, len(ft))
	for i, t := range ft {
		cursor := "  "
		if i == m.toolCursor {
			cursor = cursorStyle.Render("> ")
		}
		rowLines[i] = fmt.Sprintf("%s%-20s scope=%-7s target=%s", cursor, truncate(t.Name, 20), t.Scope, t.Target)
	}
	visible, above, below := windowLines(rowLines, m.toolCursor, m.height-5)
	if above > 0 {
		b.WriteString(scrollHint(above, true) + "\n")
	}
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(scrollHint(below, false) + "\n")
	}
	if m.toolRunErr != "" {
		b.WriteString("\n" + badStyle.Render("✗ "+m.toolRunErr) + "\n")
	}
	b.WriteString("\n" + helpBar("enter", "run", "/", "filter", "l", "run log", "e", "edit", "n", "new", "a", "ai create", "f", "ai fix", "d", "delete", "esc", "back"))
	return b.String()
}

// beginRunTool checks whether the tool's script has interactive
// {{prompt|key}} placeholders (or {{sshpubkey}}). If so it collects the
// answers via the ask screen first; otherwise it launches straight away.
func (m Model) beginRunTool(t tools.Tool) (tea.Model, tea.Cmd) {
	raw, err := tools.ReadScript(t)
	if err != nil {
		m.toolRunErr = err.Error()
		return m, nil
	}
	qs := tools.ParseQuestions(raw)
	if len(qs) == 0 {
		m.askAnswers = nil
		return m.launchTool(t)
	}
	m.askTool = t
	m.askQueue = qs
	m.askPos = 0
	m.askAnswers = map[string]string{}
	m.toolRunErr = ""
	m.prepareAsk()
	m.screen = screenToolAsk
	return m, nil
}

// launchTool builds the per-target execution units and runs them. For a
// single remote target with forced password auth and a saved vault password,
// it routes through the PTY auto-login (so the password is typed for you);
// otherwise it hands the terminal over to a live session / tmux panes where
// ssh prompts for the password itself.
func (m Model) launchTool(t tools.Tool) (tea.Model, tea.Cmd) {
	units, err := m.buildToolUnits(t)
	if err != nil {
		m.toolRunErr = err.Error()
		return m, nil
	}
	m.toolRunErr = ""
	m.recordRun(t)

	// Auto-password path: exactly one remote unit, password auth, one target
	// domain whose password we have (or can unlock). tmux panes can't be
	// auto-filled, so this only applies to a single session.
	if len(units) == 1 && units[0].Host != "" && units[0].PasswordAuth && len(m.toolTargets) >= 1 {
		d := m.toolTargets[0]
		if m.vault.Unlocked() {
			if pw, ok := m.vaultPassword(d); ok {
				m.prevScreen = screenRunToolPicker
				m.screen = screenDomains
				autoCmd := &sshauto.Cmd{Args: runner.RemoteArgs(units[0]), Password: pw, HoldOnFailure: true}
				return m, tea.Exec(autoCmd, func(e error) tea.Msg {
					return sshSessionDoneMsg{err: e}
				})
			}
		} else if d.SSHPasswordSaved {
			// Unlock the vault first, then come back here to run.
			m.pendingRunTool = t
			m.prevScreen = screenRunToolPicker
			return m.ensureVaultThen("runtool", d)
		}
	}

	return m.launchToolUnits(units)
}

// launchToolUnits runs already-built units as a live session / tmux panes via
// tea.ExecProcess (ssh prompts for any password itself).
func (m Model) launchToolUnits(units []runner.Unit) (tea.Model, tea.Cmd) {
	cmd, cleanup, err := runner.Build(units)
	if err != nil {
		m.toolRunErr = err.Error()
		return m, nil
	}
	m.prevScreen = screenRunToolPicker
	return m, tea.ExecProcess(cmd, func(e error) tea.Msg {
		cleanup()
		return sshSessionDoneMsg{err: e}
	})
}

// toolUnitTitle picks a short pane label: the domain if there is one, else
// the ssh host, else "local".
func toolUnitTitle(host, domain string) string {
	if domain != "" {
		return domain
	}
	if host != "" {
		return host
	}
	return "local"
}

// buildToolUnits turns the current tool targets into runner.Units with all
// placeholders substituted. scope=single → one unit per domain; scope=multi
// → one unit per ssh host (domains joined into {{domains}}); local tools run
// with no host. A run with no domains at all produces a single unit (e.g.
// run-by-host with no backing domains, or a tool that needs no domain data).
func (m Model) buildToolUnits(t tools.Tool) ([]runner.Unit, error) {
	raw, err := tools.ReadScript(t)
	if err != nil {
		return nil, err
	}
	// Apply answers to interactive {{prompt|key}} / {{sshpubkey}} placeholders
	// once for the whole run (the user answered them once), before the
	// per-target built-in substitution below.
	if len(m.askAnswers) > 0 {
		raw = tools.SubstituteAnswers(raw, m.askAnswers)
	}
	local := t.Target == tools.TargetLocal
	hostFor := func(d *store.Domain) string {
		if local {
			return ""
		}
		if m.toolHostOverride != "" {
			return m.toolHostOverride
		}
		// Localize a canonical alias to this machine's block (derived name
		// when the canonical one is taken by a hand-written host).
		if alias := d.EffectiveSSHHost(); alias != "" {
			return (&m).localSSHAlias(alias)
		}
		return d.SSHTarget()
	}

	var units []runner.Unit
	switch {
	case len(m.toolTargets) == 0:
		host := ""
		if !local {
			host = m.toolHostOverride
		}
		units = append(units, runner.Unit{
			Title:  toolUnitTitle(host, ""),
			Host:   host,
			Script: tools.Substitute(raw, tools.Placeholders{Host: host}),
		})
	case t.Scope == tools.ScopeMulti:
		var order []string
		byHost := map[string][]*store.Domain{}
		for _, d := range m.toolTargets {
			h := hostFor(d)
			if _, ok := byHost[h]; !ok {
				order = append(order, h)
			}
			byHost[h] = append(byHost[h], d)
		}
		for _, h := range order {
			ds := byHost[h]
			names := make([]string, len(ds))
			pw := false
			ip := ""
			for i, d := range ds {
				names[i] = d.Host
				if d.SSHPasswordAuth {
					pw = true
				}
				if ip == "" {
					ip = d.IP
				}
			}
			joined := strings.Join(names, " ")
			units = append(units, runner.Unit{
				Title:        toolUnitTitle(h, joined),
				Host:         h,
				PasswordAuth: pw && !local,
				Script:       tools.Substitute(raw, tools.Placeholders{Domain: names[0], Domains: joined, Host: h, IP: ip}),
			})
		}
	default: // scope=single: one unit per domain.
		for _, d := range m.toolTargets {
			h := hostFor(d)
			units = append(units, runner.Unit{
				Title:        toolUnitTitle(h, d.Host),
				Host:         h,
				PasswordAuth: d.SSHPasswordAuth && !local,
				Script:       tools.Substitute(raw, tools.Placeholders{Domain: d.Host, Domains: d.Host, Host: h, IP: d.IP}),
			})
		}
	}

	// A remote tool needs a real ssh target per unit. An empty host would
	// otherwise make runner execute it locally — silently wrong — so refuse
	// instead, naming what's missing a target.
	if !local {
		var missing []string
		for _, u := range units {
			if u.Host == "" {
				missing = append(missing, u.Title)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("remote tool needs an ssh host; none for: %s (resolve the domain or link an ssh host first)", strings.Join(missing, ", "))
		}
	}
	return units, nil
}

// ---- new tool form ----

func (m Model) updateToolNew(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenRunToolPicker
		return m, nil
	case "tab":
		m.newToolFocus = (m.newToolFocus + 1) % 3
		return m, nil
	case "left", "right":
		if m.newToolFocus == 1 {
			if m.newToolScope == tools.ScopeSingle {
				m.newToolScope = tools.ScopeMulti
			} else {
				m.newToolScope = tools.ScopeSingle
			}
		} else if m.newToolFocus == 2 {
			if m.newToolTarget == tools.TargetLocal {
				m.newToolTarget = tools.TargetRemote
			} else {
				m.newToolTarget = tools.TargetLocal
			}
		}
		return m, nil
	case "enter":
		name := strings.TrimSpace(m.newToolName.Value())
		if name == "" {
			m.newToolErr = "name can't be empty"
			return m, nil
		}
		path, err := tools.New(name, m.newToolScope, m.newToolTarget)
		if err != nil {
			m.newToolErr = err.Error()
			return m, nil
		}
		m.newToolErr = ""
		m.toolList, _ = listToolsSafe()
		if m.toolNewThenAI {
			m.aiMode = "create"
			m.aiTargetPath = path
			m.aiPromptArea = newAIPromptArea()
			m.screen = screenAIPrompt
			return m, nil
		}
		m.screen = screenRunToolPicker
		m.prevScreen = screenRunToolPicker
		return m, openEditorCmd(path)
	}
	if m.newToolFocus == 0 {
		var cmd tea.Cmd
		m.newToolName, cmd = m.newToolName.Update(msg)
		return m, cmd
	}
	return m, nil
}

// toggleOption renders a two-choice toggle with the selected option
// bracketed and highlighted, e.g. "[single]  multi" — used so it's obvious
// at a glance which value is active and that ←→ switches it.
func toggleOption(labelA, labelB string, isA bool) string {
	a, b := labelA, labelB
	if isA {
		a = selectedStyle.Render("[" + labelA + "]")
	} else {
		b = selectedStyle.Render("[" + labelB + "]")
	}
	return a + "  " + b
}

// toolContractInfo explains the on-disk shape of a stool tool script, shown
// right before creating or generating one so the convention isn't a
// surprise once $EDITOR (or Claude) opens.
const toolContractInfo = `A tool is one executable script in ~/.config/stool/tools/.
stool substitutes placeholders into the script text before running it:
  {{domain}} one domain   {{domains}} all selected   {{host}} ssh target   {{ip}} resolved ip
  {{Your question?|key}} asks you and substitutes the answer   {{sshpubkey}} pick a local public key
  scope=single → run once per domain     scope=multi → all domains, one run
  target=local → runs on this machine    target=remote → via ssh on the linked host
Tools run as live terminal sessions (htop, vim work); several targets open as tmux panes.`

func (m Model) viewToolNew() string {
	focus := func(i int) string {
		if i == m.newToolFocus {
			return cursorStyle.Render("> ")
		}
		return "  "
	}
	var b strings.Builder
	title := "New tool"
	if m.toolNewThenAI {
		title = "New tool (Claude writes it next)"
	}
	b.WriteString(m.header(title))
	b.WriteString(infoBoxStyle.Render(toolContractInfo) + "\n\n")
	b.WriteString(focus(0) + "Name:   " + m.newToolName.View() + "\n")
	b.WriteString(focus(1) + "Scope:  " + toggleOption("single", "multi", m.newToolScope == tools.ScopeSingle) + "\n")
	b.WriteString(focus(2) + "Target: " + toggleOption("local", "remote", m.newToolTarget == tools.TargetLocal) + "\n\n")
	if m.newToolErr != "" {
		b.WriteString(badStyle.Render("✗ "+m.newToolErr) + "\n\n")
	}
	b.WriteString(helpBar("tab", "move", "←→", "change scope/target", "enter", "confirm", "esc", "cancel"))
	return b.String()
}

func openEditorCmd(path string) tea.Cmd {
	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = "vi"
	}
	cmd := exec.Command(editor, path)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return sshSessionDoneMsg{err: err}
	})
}
