// Package sshauto runs interactive `ssh` sessions for stool. With a
// Password it runs ssh inside a pseudo-terminal and auto-types the saved
// password the first time the remote asks for one, then hands the session
// over to the real terminal (no dependency on the external `sshpass`).
// Without one it runs plain ssh on the terminal. Either way it can keep a
// failure readable (HoldOnFailure) instead of letting the caller's screen
// (the TUI, a terminal window that closes on exit) wipe it.
package sshauto

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/term"
)

// Cmd implements tea.ExecCommand (Run/SetStdin/SetStdout/SetStderr), so it
// can be passed to tea.Exec the same way an *exec.Cmd is passed to
// tea.ExecProcess.
type Cmd struct {
	Args     []string // ssh argv, e.g. from sshlaunch.Args
	Password string   // "" = plain ssh, nothing typed
	// HoldOnFailure: when ssh itself fails (exit 255: connection or
	// authentication), print a note and wait for Enter before returning.
	HoldOnFailure bool

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (c *Cmd) SetStdin(r io.Reader)  { c.stdin = r }
func (c *Cmd) SetStdout(w io.Writer) { c.stdout = w }
func (c *Cmd) SetStderr(w io.Writer) { c.stderr = w }

// sshFailed is ssh's own exit status for its errors; any other non-zero
// status is the remote command's.
const sshFailed = 255

// Run runs the session and returns ssh's result (an *exec.ExitError for a
// non-zero exit).
func (c *Cmd) Run() error {
	var err error
	if c.Password == "" {
		cmd := exec.Command("ssh", c.Args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = c.stdin, c.stdout, c.stderr
		err = cmd.Run()
	} else {
		err = c.runAuto()
	}
	if c.HoldOnFailure {
		c.hold(err)
	}
	return err
}

// hold keeps an ssh failure on screen until Enter.
func (c *Cmd) hold(err error) {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != sshFailed || c.stdin == nil {
		return
	}
	fmt.Fprintf(c.stderr, "\r\n[stool] ssh failed (exit %d). Press Enter to continue…", sshFailed)
	_, _ = bufio.NewReader(c.stdin).ReadString('\n')
	fmt.Fprint(c.stderr, "\r\n")
}

// runAuto starts ssh attached to a pty, types Password at the first
// "password:" prompt, then proxies the real terminal's stdin/stdout to the
// pty for the rest of the session (so host-key prompts, interactive
// shells, etc. all work normally).
func (c *Cmd) runAuto() error {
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

	var w watcher
	buf := make([]byte, 4096)
	for {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			c.stdout.Write(chunk)
			switch w.feed(chunk) {
			case actType:
				ptmx.Write([]byte(c.Password + "\n"))
			case actRejected:
				fmt.Fprint(c.stdout, "\r\n[stool] the saved password was rejected — type it yourself; "+
					"update the saved one in stool (or `stool vault set`).\r\n")
			}
		}
		if rerr != nil {
			break
		}
	}

	return cmd.Wait()
}

type action int

const (
	actNone     action = iota
	actType            // the password prompt appeared: type the password
	actRejected        // the typed password was refused
)

// rejectWindow is how much output after typing the password may still be
// the login phase; past it, a "password:" belongs to the session (sudo).
const rejectWindow = 4096

// watcher follows ssh's output through login: the first password prompt,
// then whether the server refused what was typed.
type watcher struct {
	typed    bool
	done     bool
	tail     []byte
	afterLen int
}

func (w *watcher) feed(chunk []byte) action {
	if w.done {
		return actNone
	}
	w.tail = append(w.tail, bytes.ToLower(chunk)...)
	if len(w.tail) > 256 {
		w.tail = w.tail[len(w.tail)-256:]
	}
	if !w.typed {
		if bytes.Contains(w.tail, []byte("password:")) {
			w.typed = true
			w.tail = w.tail[:0]
			return actType
		}
		return actNone
	}
	w.afterLen += len(chunk)
	if bytes.Contains(w.tail, []byte("permission denied")) || bytes.Contains(w.tail, []byte("password:")) {
		w.done = true
		return actRejected
	}
	if w.afterLen > rejectWindow {
		w.done = true
	}
	return actNone
}
