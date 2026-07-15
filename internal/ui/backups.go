package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/backup"
)

// The backups list shows a "Create backup now" action as row 0, followed by
// existing archives. backupCursor indexes that combined list.

func (m Model) updateBackups(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = screenProjects
	case "up", "k":
		if m.backupCursor > 0 {
			m.backupCursor--
		}
	case "down", "j":
		if m.backupCursor < len(m.backups) { // +1 for the "create" row
			m.backupCursor++
		}
	case "enter":
		if m.backupCursor == 0 {
			path, err := backup.Export()
			if err != nil {
				m.backupNote = "✗ backup failed: " + err.Error()
			} else {
				m.backupNote = "✓ saved " + path
				m.backups = backup.List()
			}
			return m, nil
		}
		idx := m.backupCursor - 1
		if idx < len(m.backups) {
			b := m.backups[idx]
			return m.askConfirm(
				fmt.Sprintf("Restore %q? This overwrites current projects, vault and tools.", b.Name),
				"restoreBackup", b.Path, screenBackups)
		}
	}
	return m, nil
}

func (m Model) viewBackups() string {
	var b strings.Builder
	b.WriteString(m.header("Backups"))
	b.WriteString(dimStyle.Render("Snapshots of ~/.config/stool (projects, vault, tools, caches).") + "\n\n")

	cursor := func(i int) string {
		if i == m.backupCursor {
			return cursorStyle.Render("> ")
		}
		return "  "
	}
	b.WriteString(cursor(0) + selectedStyle.Render("+ Create backup now") + "\n")
	if len(m.backups) == 0 {
		b.WriteString(dimStyle.Render("  (no backups yet)") + "\n")
	}
	for i, bk := range m.backups {
		line := fmt.Sprintf("%-32s %s  %s", bk.Name, humanSize(bk.Size), dimStyle.Render(humanizeAgo(bk.Time)))
		b.WriteString(cursor(i+1) + line + "\n")
	}
	if m.backupNote != "" {
		style := okStyle
		if strings.HasPrefix(m.backupNote, "✗") {
			style = badStyle
		}
		b.WriteString("\n" + style.Render(m.backupNote) + "\n")
	}
	b.WriteString("\n" + helpBar("enter", "create / restore", "esc", "back"))
	return b.String()
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}
