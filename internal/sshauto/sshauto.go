// Package sshauto runs `ssh` inside a pseudo-terminal and auto-types a
// saved password the first time the remote asks for one, then hands the
// session over to the real terminal for fully interactive use. It exists so
// stool can auto-login with a saved password without depending on the
// external `sshpass` binary.
package sshauto

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"
)

// Cmd implements tea.ExecCommand (Run/SetStdin/SetStdout/SetStderr), so it
// can be passed to tea.Exec the same way an *exec.Cmd is passed to
// tea.ExecProcess.
type Cmd struct {
	Args     []string // ssh argv, e.g. from sshlaunch.Args
	Password string

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (c *Cmd) SetStdin(r io.Reader)  { c.stdin = r }
func (c *Cmd) SetStdout(w io.Writer) { c.stdout = w }
func (c *Cmd) SetStderr(w io.Writer) { c.stderr = w }

// Run starts ssh attached to a pty, types Password the first time the
// output contains a case-insensitive "password:" prompt, then proxies the
// real terminal's stdin/stdout to the pty for the rest of the session
// (so host-key prompts, interactive shells, etc. all work normally).
func (c *Cmd) Run() error {
	cmd := exec.Command("ssh", c.Args...)

	ptmx, err := pty.Start(cmd)
	if err != nil {
		return err
	}
	defer ptmx.Close()

	if f, ok := c.stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		if old, err := term.MakeRaw(int(f.Fd())); err == nil {
			defer term.Restore(int(f.Fd()), old)
		}
		if w, h, err := term.GetSize(int(f.Fd())); err == nil {
			pty.Setsize(ptmx, &pty.Winsize{Rows: uint16(h), Cols: uint16(w)})
		}
	}

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			if f, ok := c.stdin.(*os.File); ok {
				if w, h, err := term.GetSize(int(f.Fd())); err == nil {
					pty.Setsize(ptmx, &pty.Winsize{Rows: uint16(h), Cols: uint16(w)})
				}
			}
		}
	}()

	go io.Copy(ptmx, c.stdin)

	matched := false
	var tail []byte
	buf := make([]byte, 4096)
	for {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			c.stdout.Write(chunk)
			if !matched {
				tail = append(tail, chunk...)
				if len(tail) > 256 {
					tail = tail[len(tail)-256:]
				}
				if bytes.Contains([]byte(strings.ToLower(string(tail))), []byte("password:")) {
					matched = true
					ptmx.Write([]byte(c.Password + "\n"))
				}
			}
		}
		if rerr != nil {
			break
		}
	}

	return cmd.Wait()
}
