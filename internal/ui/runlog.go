package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/runlog"
	"github.com/bakl/stool/internal/tools"
)

func (m Model) updateRunLog(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenRunToolPicker
		return m, nil
	case "up", "k":
		if m.runLogCursor > 0 {
			m.runLogCursor--
		}
	case "down", "j":
		if m.runLogCursor < len(m.runLog)-1 {
			m.runLogCursor++
		}
	case "enter":
		if m.runLogCursor < len(m.runLog) {
			return m.repeatRun(m.runLog[m.runLogCursor])
		}
	}
	return m, nil
}

// repeatRun re-runs a logged entry: it finds the tool by name and resolves
// the stored domain hosts against the current project, then launches it the
// normal way (questions, auto-password, live session all apply).
func (m Model) repeatRun(e runlog.Entry) (tea.Model, tea.Cmd) {
	list, _ := listToolsSafe()
	var found *tools.Tool
	for i := range list {
		if list[i].Name == e.Tool {
			found = &list[i]
			break
		}
	}
	if found == nil {
		m.toolRunErr = fmt.Sprintf("tool %q no longer exists", e.Tool)
		m.screen = screenRunToolPicker
		return m, nil
	}

	m.toolTargets = nil
	if m.curProject != nil {
		for _, host := range e.Domains {
			if d := m.curProject.FindDomain(host); d != nil {
				m.toolTargets = append(m.toolTargets, d)
			}
		}
	}
	m.toolHostOverride = e.HostOverride
	m.toolList = list
	m.toolRunErr = ""
	m.clearFilter()
	m.toolPickerReturnScreen = screenRunToolPicker
	return m.beginRunTool(*found)
}

func (m Model) viewRunLog() string {
	var b strings.Builder
	b.WriteString(m.header("Run log"))
	if len(m.runLog) == 0 {
		b.WriteString(dimStyle.Render("no tool runs recorded yet") + "\n")
	}
	rowLines := make([]string, len(m.runLog))
	for i, e := range m.runLog {
		cursor := "  "
		if i == m.runLogCursor {
			cursor = cursorStyle.Render("> ")
		}
		target := e.HostOverride
		if len(e.Domains) > 0 {
			target = strings.Join(e.Domains, ", ")
		}
		if target == "" {
			target = "—"
		}
		when := humanizeAgo(e.Time)
		rowLines[i] = fmt.Sprintf("%s%-18s %-26s %s", cursor, truncate(e.Tool, 18), truncate(target, 26), dimStyle.Render(when))
	}
	visible, above, below := windowLines(rowLines, m.runLogCursor, m.height-5)
	if above > 0 {
		b.WriteString(scrollHint(above, true) + "\n")
	}
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(scrollHint(below, false) + "\n")
	}
	b.WriteString("\n" + helpBar("enter", "repeat", "esc", "back"))
	return b.String()
}

// humanizeAgo renders a coarse "x ago" (run log, sync header). "just now"
// is reserved for genuinely fresh events (≤5s); under a minute it counts
// seconds, so a ticking sync status visibly ages.
func humanizeAgo(t time.Time) string {
	d := time.Since(t)
	switch {
	case d <= 5*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
