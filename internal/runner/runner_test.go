package runner

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestBuildSingleLocalRuns builds a single local unit and actually runs the
// resulting command (with no stdin, so the trailing "read" returns on EOF),
// verifying the substituted script executed end-to-end and the temp file is
// cleaned up afterward.
func TestBuildSingleLocalRuns(t *testing.T) {
	u := Unit{
		Title:  "a.com",
		Host:   "",
		Script: "#!/usr/bin/env bash\necho hello-a.com\n",
	}
	cmd, cleanup, err := Build([]Unit{u})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// Re-create the command capturing output (Build returns it ready for a
	// tty handoff; here we just run it headless).
	run := exec.Command(cmd.Args[0], cmd.Args[1:]...)
	run.Stdin = strings.NewReader("\n") // simulate the user pressing Enter at the pause
	out, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\noutput: %s", err, out)
	}
	if !strings.Contains(string(out), "hello-a.com") {
		t.Fatalf("expected script output, got: %s", out)
	}

	// The temp script path is the quoted first token of the bash -c string.
	script := cmd.Args[2]
	path := strings.Trim(strings.Fields(script)[0], "'")
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("temp file %s not cleaned up (err=%v)", path, err)
	}
}

func TestBuildSingleRemoteShape(t *testing.T) {
	u := Unit{Title: "h", Host: "user@1.2.3.4", Script: "echo hi\n", PasswordAuth: true}
	cmd, cleanup, err := Build([]Unit{u})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	shell := cmd.Args[2] // bash -c <shell>
	for _, want := range []string{"ssh ", "-t", "base64 -d", "user@1.2.3.4", "PreferredAuthentications=password"} {
		if !strings.Contains(shell, want) {
			t.Errorf("remote command missing %q in: %s", want, shell)
		}
	}

	// RemoteArgs gives the raw argv after "ssh" (for the PTY auto-password path).
	ra := RemoteArgs(u)
	if len(ra) == 0 || ra[0] != "-t" {
		t.Fatalf("RemoteArgs should start with -t: %v", ra)
	}
	joined := strings.Join(ra, " ")
	if !strings.Contains(joined, "user@1.2.3.4") || !strings.Contains(joined, "base64 -d") {
		t.Errorf("RemoteArgs missing host/command: %v", ra)
	}
}
