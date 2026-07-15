package ui

import (
	"os/exec"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/aigen"
)

func newAIPromptArea() textarea.Model {
	ta := textarea.New()
	ta.Placeholder = "Describe the task..."
	ta.Focus()
	ta.SetWidth(80)
	ta.SetHeight(8)
	return ta
}

// aiReturnScreen is where to go back to after the AI session for the current
// mode.
func (m Model) aiReturnScreen() screen {
	if m.aiMode == "host" {
		return screenSSHHosts
	}
	return screenRunToolPicker
}

func (m Model) updateAIPrompt(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = m.aiReturnScreen()
		return m, nil
	case "ctrl+s":
		return m.startAIGenerate()
	}
	var cmd tea.Cmd
	m.aiPromptArea, cmd = m.aiPromptArea.Update(msg)
	return m, cmd
}

func (m Model) viewAIPrompt() string {
	var b strings.Builder
	switch m.aiMode {
	case "host":
		b.WriteString(titleStyle.Render("Ask Claude to work on host(s)") + "\n")
		b.WriteString(dimStyle.Render(strings.Join(m.aiHostTargets, ", ")) + "\n\n")
		b.WriteString(infoBoxStyle.Render("Opens an interactive Claude session that can ssh into the host(s) and run commands.\nYou'll see its reasoning and it will ask before doing anything destructive.") + "\n\n")
	case "fix":
		b.WriteString(titleStyle.Render("Revise tool with Claude") + "\n")
		b.WriteString(dimStyle.Render(m.aiTargetPath) + "\n\n")
		b.WriteString(infoBoxStyle.Render(toolContractInfo) + "\n\n")
	default:
		b.WriteString(titleStyle.Render("Create new tool with Claude") + "\n")
		b.WriteString(dimStyle.Render(m.aiTargetPath) + "\n\n")
		b.WriteString(infoBoxStyle.Render(toolContractInfo) + "\n\n")
	}
	b.WriteString(m.aiPromptArea.View() + "\n\n")
	b.WriteString(helpBar("ctrl+s", "start interactive session", "esc", "cancel"))
	return b.String()
}

// startAIGenerate assembles the prompt for the current mode and hands the
// terminal over to an interactive claude session (so the user sees its
// reasoning and can answer questions). On exit, control returns to the
// originating screen.
func (m Model) startAIGenerate() (tea.Model, tea.Cmd) {
	task := strings.TrimSpace(m.aiPromptArea.Value())
	if task == "" {
		return m, nil
	}

	var (
		cmd *exec.Cmd
		err error
	)
	switch m.aiMode {
	case "host":
		cmd, err = aigen.HostCmd(aigen.BuildHostPrompt(m.aiHostTargets, task))
	case "fix":
		cmd, err = aigen.ToolCmd(aigen.BuildFixPrompt(m.aiTargetPath, task))
	default:
		cmd, err = aigen.ToolCmd(aigen.BuildCreatePrompt(m.aiTargetPath, task))
	}
	if err != nil {
		m.toolRunErr = err.Error()
		m.screen = m.aiReturnScreen()
		return m, nil
	}

	m.prevScreen = m.aiReturnScreen()
	return m, tea.ExecProcess(cmd, func(e error) tea.Msg {
		return sshSessionDoneMsg{err: e}
	})
}
