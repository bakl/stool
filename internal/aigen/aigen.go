// Package aigen builds interactive `claude` CLI invocations — for generating
// or revising stool tool scripts, and for ad-hoc "do something on these
// hosts" sessions. They run interactively (the terminal is handed over to
// claude) so the user sees its reasoning and can answer its questions.
package aigen

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/bakl/stool/internal/tools"
)

// toolContractPrompt is the shared explanation of the stool tool-script
// contract, prepended to tool create/fix prompts.
const toolContractPrompt = `You are editing a "stool tool" script: a standalone executable that stool runs as a live terminal session. stool substitutes these placeholders into the script TEXT before running it (do NOT read positional args $1/$2 — use the placeholders directly):
  {{domain}}  a single domain (for scope=single)
  {{domains}} all selected domains, space-separated (for scope=multi)
  {{host}}    the ssh target (alias or user@ip); empty for local tools
  {{ip}}      the resolved IP of the domain, if known
  {{Question text?|key}} stool asks the user this question before running and substitutes their typed answer (reuse the same key to reuse the answer)
  {{sshpubkey}} stool lets the user pick one of their local ~/.ssh/*.pub keys and substitutes its contents
The script must:
- start with a shebang (e.g. #!/usr/bin/env bash)
- declare its scope via a header comment: "# stool:scope=single" (run once per domain) or "# stool:scope=multi" (all domains in one run)
- declare its target via a header comment: "# stool:target=local" (runs on this machine) or "# stool:target=remote" (runs on the linked ssh host)
- quote substituted placeholders defensively (e.g. domain="{{domain}}")
- be safe to re-run (idempotent where reasonable)
`

// BuildCreatePrompt assembles the prompt for generating a brand-new tool at
// path (already created via tools.New as an empty skeleton) from task.
func BuildCreatePrompt(path, task string) string {
	return fmt.Sprintf("%s\nCreate/fill in the tool script at %s.\n\nTask: %s\n",
		toolContractPrompt, path, task)
}

// BuildFixPrompt assembles the prompt for revising an existing tool at path.
func BuildFixPrompt(path, task string) string {
	return fmt.Sprintf("%s\nRevise the existing tool script at %s. Read it first.\n\nTask: %s\n",
		toolContractPrompt, path, task)
}

// BuildHostPrompt assembles the opening message for an interactive session
// that operates on remote hosts over SSH.
func BuildHostPrompt(targets []string, task string) string {
	example := "<host>"
	if len(targets) > 0 {
		example = targets[0]
	}
	return fmt.Sprintf(`You are helping operate on these remote host(s) over SSH: %s.
Run commands on a host with `+"`ssh <host> '<command>'`"+` (e.g. `+"`ssh %s 'uname -a'`"+`); use sudo where root is needed. Think step by step, explain what you're about to do, and ask me before anything destructive or irreversible.

Task: %s
`, strings.Join(targets, ", "), example, task)
}

// ToolCmd builds an interactive claude session for tool create/fix, scoped to
// the stool tools dir, restricted to file edits (no Bash), auto-accepting
// edits. Interactive so the user sees claude's reasoning and can answer
// questions.
func ToolCmd(prompt string) (*exec.Cmd, error) {
	dir, err := tools.Dir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return interactive(dir, prompt,
		"--permission-mode", "acceptEdits",
		"--allowedTools", "Read Write Edit WebSearch WebFetch",
		"--disallowedTools", "Bash"), nil
}

// HostCmd builds an interactive claude session for operating on hosts. It
// uses claude's default tools (Bash included, so it can ssh) and default
// permission mode, so claude asks before running commands and the user stays
// in control.
func HostCmd(prompt string) (*exec.Cmd, error) {
	home, _ := os.UserHomeDir()
	return interactive(home, prompt), nil
}

// interactive builds `claude "<prompt>" --model opus <extra...>` run through
// the user's login shell (so PATH and agent/session env from the profile are
// present — the "works in my terminal but not here" fix). The prompt and
// flags are passed as argv via "$@", never spliced into a shell string, so
// arbitrary prompt text is safe. No -p: claude takes over the terminal as a
// normal interactive session.
func interactive(dir, prompt string, extra ...string) *exec.Cmd {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	argv := append([]string{"claude", prompt, "--model", "claude-opus-4-8"}, extra...)
	full := append([]string{"-lic", `exec "$@"`, "--"}, argv...)
	cmd := exec.Command(shell, full...)
	cmd.Dir = dir
	return cmd
}
