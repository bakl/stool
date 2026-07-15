package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// prepareAsk sets up the input/choice state for the current question in the
// queue.
func (m *Model) prepareAsk() {
	if m.askPos >= len(m.askQueue) {
		return
	}
	q := m.askQueue[m.askPos]
	if len(q.Choices) == 0 {
		ti := textinput.New()
		ti.Focus()
		// Pre-fill with any earlier answer for this key (e.g. revisiting).
		ti.SetValue(m.askAnswers[q.Key])
		ti.CursorEnd()
		m.askInput = ti
	}
	m.askChoice = 0
}

func (m Model) updateToolAsk(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.askPos >= len(m.askQueue) {
		return m, nil
	}
	q := m.askQueue[m.askPos]
	choice := len(q.Choices) > 0

	switch msg.String() {
	case "esc":
		m.screen = screenRunToolPicker
		return m, nil
	case "up", "k":
		if choice && m.askChoice > 0 {
			m.askChoice--
		}
		if choice {
			return m, nil
		}
	case "down", "j":
		if choice && m.askChoice < len(q.Choices)-1 {
			m.askChoice++
		}
		if choice {
			return m, nil
		}
	case "enter":
		if choice {
			m.askAnswers[q.Key] = q.Choices[m.askChoice].Value
		} else {
			m.askAnswers[q.Key] = m.askInput.Value()
		}
		m.askPos++
		if m.askPos >= len(m.askQueue) {
			return m.launchTool(m.askTool) // all answered → run
		}
		m.prepareAsk()
		return m, nil
	}

	if !choice {
		var cmd tea.Cmd
		m.askInput, cmd = m.askInput.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) viewToolAsk() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Run "+m.askTool.Name) + "\n")
	b.WriteString(rule(m.width) + "\n")
	if m.askPos >= len(m.askQueue) {
		return b.String()
	}
	q := m.askQueue[m.askPos]
	b.WriteString(dimStyle.Render(fmt.Sprintf("question %d of %d", m.askPos+1, len(m.askQueue))) + "\n\n")
	b.WriteString(q.Prompt + "\n\n")

	if len(q.Choices) == 0 {
		// Free-text (also the fallback for a key picker that found no keys —
		// you can paste one here).
		b.WriteString(m.askInput.View() + "\n\n")
		b.WriteString(helpBar("enter", "next", "esc", "cancel"))
		return b.String()
	}

	rowLines := make([]string, len(q.Choices))
	for i, c := range q.Choices {
		cursor := "  "
		if i == m.askChoice {
			cursor = cursorStyle.Render("> ")
		}
		rowLines[i] = cursor + c.Label
	}
	visible, above, below := windowLines(rowLines, m.askChoice, m.height-8)
	if above > 0 {
		b.WriteString(scrollHint(above, true) + "\n")
	}
	for _, l := range visible {
		b.WriteString(l + "\n")
	}
	if below > 0 {
		b.WriteString(scrollHint(below, false) + "\n")
	}
	b.WriteString("\n" + helpBar("↑↓", "choose", "enter", "next", "esc", "cancel"))
	return b.String()
}
