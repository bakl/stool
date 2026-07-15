// Package runner executes stool tools as live terminal sessions (handing the
// real terminal over via tea.ExecProcess), so interactive tools like htop,
// top or vim work exactly as they would in a normal shell. A single target
// runs as one full-screen session; multiple targets run as tiled tmux panes
// (one per target, like iTerm splits) when tmux is available, otherwise
// sequentially in the same terminal.
package runner

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Unit is one tool execution: a fully-substituted script run either locally
// (Host == "") or on a remote ssh target.
type Unit struct {
	Title        string // short label for the pane (domain or host)
	Host         string // ssh target (alias or user@ip); "" runs locally
	Script       string // script contents, placeholders already substituted
	PasswordAuth bool   // force ssh password auth for this unit
}

// TmuxAvailable reports whether the tmux binary is on PATH.
func TmuxAvailable() bool {
	_, err := exec.LookPath("tmux")
	return err == nil
}

// Build prepares a command that runs all units live and a cleanup func to
// call once it returns. With one unit it's a single full-screen session;
// with several it's a tiled tmux session (or a sequential run if tmux is
// missing). The returned cmd is meant for tea.ExecProcess.
func Build(units []Unit) (*exec.Cmd, func(), error) {
	if len(units) == 0 {
		return nil, func() {}, fmt.Errorf("nothing to run")
	}

	var tempFiles []string
	shells := make([]string, len(units))
	for i, u := range units {
		sh, tmp, err := unitShell(u)
		if err != nil {
			cleanupFiles(tempFiles)
			return nil, func() {}, err
		}
		if tmp != "" {
			tempFiles = append(tempFiles, tmp)
		}
		shells[i] = sh
	}

	cleanup := func() { cleanupFiles(tempFiles) }

	if len(units) == 1 {
		return exec.Command("bash", "-c", shells[0]), cleanup, nil
	}

	if !TmuxAvailable() {
		// No tmux: run them one after another in the same terminal. Still
		// live (each is a real session), just not side-by-side.
		joined := strings.Join(shells, "\n")
		return exec.Command("bash", "-c", joined), cleanup, nil
	}

	name := fmt.Sprintf("stool-%d", os.Getpid())
	// Start fresh: kill any stale session with this name first.
	exec.Command("tmux", "kill-session", "-t", name).Run()

	if err := exec.Command("tmux", "new-session", "-d", "-s", name, shells[0]).Run(); err != nil {
		cleanup()
		return nil, func() {}, fmt.Errorf("tmux new-session: %w", err)
	}
	exec.Command("tmux", "select-pane", "-t", name, "-T", units[0].Title).Run()
	for i := 1; i < len(shells); i++ {
		exec.Command("tmux", "split-window", "-t", name, shells[i]).Run()
		exec.Command("tmux", "select-pane", "-t", name, "-T", units[i].Title).Run()
		exec.Command("tmux", "select-layout", "-t", name, "tiled").Run()
	}
	exec.Command("tmux", "select-layout", "-t", name, "tiled").Run()
	// Show each pane's title in its border.
	exec.Command("tmux", "set-option", "-t", name, "pane-border-status", "top").Run()
	exec.Command("tmux", "set-option", "-t", name, "mouse", "on").Run()

	tmuxCleanup := func() {
		exec.Command("tmux", "kill-session", "-t", name).Run()
		cleanupFiles(tempFiles)
	}
	return exec.Command("tmux", "attach-session", "-t", name), tmuxCleanup, nil
}

// unitShell returns the shell command string that runs one unit (keeping the
// pane open after it finishes so output stays visible), plus the path of any
// local temp script file that the caller must clean up ("" for remote units).
func unitShell(u Unit) (string, string, error) {
	pause := fmt.Sprintf("; printf '\\n[stool] %s finished — press Enter to close '; read _", u.Title)

	if u.Host == "" {
		f, err := os.CreateTemp("", "stool-tool-*.sh")
		if err != nil {
			return "", "", err
		}
		if _, err := f.WriteString(u.Script); err != nil {
			f.Close()
			os.Remove(f.Name())
			return "", "", err
		}
		f.Close()
		if err := os.Chmod(f.Name(), 0o700); err != nil {
			os.Remove(f.Name())
			return "", "", err
		}
		return shellQuote(f.Name()) + pause, f.Name(), nil
	}

	// Remote: build "ssh -t ... host <remote-self-extracting-cmd>" and splice
	// it (quoted) into the shell line.
	args := RemoteArgs(u)
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return "ssh " + strings.Join(quoted, " ") + pause, "", nil
}

// RemoteArgs returns the ssh argv (everything after the "ssh" program name)
// that runs unit u on its host: -t, optional forced-password-auth options,
// the host, and a base64 self-extracting command that decodes the script
// into a remote temp file and runs it (keeping stdin free for interactive
// programs). Exported so the UI can also run it under PTY automation
// (internal/sshauto) to auto-type a saved password.
func RemoteArgs(u Unit) []string {
	b64 := base64.StdEncoding.EncodeToString([]byte(u.Script))
	remote := fmt.Sprintf(`f=$(mktemp); echo %s | base64 -d > "$f"; chmod +x "$f"; trap 'rm -f "$f"' EXIT; "$f"`, b64)
	args := []string{"-t"}
	if u.PasswordAuth {
		args = append(args, "-o", "PreferredAuthentications=password", "-o", "PubkeyAuthentication=no")
	}
	args = append(args, u.Host, remote)
	return args
}

func cleanupFiles(paths []string) {
	for _, p := range paths {
		os.Remove(p)
	}
}

// shellQuote wraps s in single quotes, escaping embedded single quotes, so
// it's safe to splice into a shell command line verbatim.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
