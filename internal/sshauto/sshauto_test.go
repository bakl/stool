package sshauto

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatcherTypesOnceAtThePrompt(t *testing.T) {
	var w watcher
	if a := w.feed([]byte("Warning: Permanently added '1.2.3.4'\r\n")); a != actNone {
		t.Fatalf("no prompt yet, got %v", a)
	}
	if a := w.feed([]byte("root@1.2.3.4's pass")); a != actNone {
		t.Fatalf("partial prompt, got %v", a)
	}
	if a := w.feed([]byte("word: ")); a != actType {
		t.Fatalf("prompt split across reads must still be seen, got %v", a)
	}
	if a := w.feed([]byte("\r\nWelcome to Ubuntu\r\n$ ")); a != actNone {
		t.Fatalf("after a good login, got %v", a)
	}
}

func TestWatcherReportsARejectedPassword(t *testing.T) {
	for _, reply := range []string{
		"\r\nPermission denied, please try again.\r\nroot@1.2.3.4's password: ",
		"\r\nroot@1.2.3.4's password: ", // some servers just ask again
		"\r\nroot@1.2.3.4: Permission denied (publickey,password).\r\n",
	} {
		var w watcher
		if a := w.feed([]byte("root@1.2.3.4's password: ")); a != actType {
			t.Fatal("prompt not seen")
		}
		if a := w.feed([]byte(reply)); a != actRejected {
			t.Errorf("%q: got %v, want rejected", reply, a)
		}
		if a := w.feed([]byte("root@1.2.3.4's password: ")); a != actNone {
			t.Errorf("%q: reported twice (%v)", reply, a)
		}
	}
}

func TestWatcherStopsLookingOnceTheSessionRuns(t *testing.T) {
	var w watcher
	w.feed([]byte("password: "))
	w.feed(bytes.Repeat([]byte("motd line\r\n"), 600)) // well past the login
	if a := w.feed([]byte("sudo: [sudo] password: ")); a != actNone {
		t.Fatalf("a password prompt inside the session is not a rejection, got %v", a)
	}
}

// fakeSSH puts an "ssh" exiting with code on PATH.
func fakeSSH(t *testing.T, code string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho ssh: connect to host x port 22: Connection refused >&2\nexit " + code + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func runPlain(t *testing.T, input string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := &Cmd{Args: []string{"x"}, HoldOnFailure: true}
	c.SetStdin(strings.NewReader(input))
	c.SetStdout(&out)
	c.SetStderr(&out)
	err := c.Run()
	return out.String(), err
}

func TestFailedSSHWaitsForEnter(t *testing.T) {
	fakeSSH(t, "255")
	out, err := runPlain(t, "\n")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 255 {
		t.Fatalf("exit code must pass through, got %v", err)
	}
	if !strings.Contains(out, "Connection refused") || !strings.Contains(out, "Press Enter") {
		t.Fatalf("error must stay readable until Enter:\n%s", out)
	}
}

func TestSessionEndingNormallyDoesNotWait(t *testing.T) {
	for _, code := range []string{"0", "1"} { // 1 = the remote command's own status
		fakeSSH(t, code)
		if out, _ := runPlain(t, ""); strings.Contains(out, "Press Enter") {
			t.Errorf("exit %s must not hold:\n%s", code, out)
		}
	}
}
