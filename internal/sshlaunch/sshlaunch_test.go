package sshlaunch

import (
	"strings"
	"testing"
)

func TestCommandPasswordAuthFlags(t *testing.T) {
	// auth off → plain ssh, no pubkey-disabling flags (a freshly installed
	// key must be usable).
	cmd := Command("myhost", "root", "1.1.1.1", false)
	joined := strings.Join(cmd.Args, " ")
	if strings.Contains(joined, "PreferredAuthentications") || strings.Contains(joined, "PubkeyAuthentication") {
		t.Errorf("auth off must not force password flags: %q", joined)
	}
	if cmd.Args[len(cmd.Args)-1] != "myhost" {
		t.Errorf("alias must be the target: %q", joined)
	}

	// auth on → both flags present.
	cmd = Command("", "deploy", "1.1.1.1", true)
	joined = strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "PreferredAuthentications=password") ||
		!strings.Contains(joined, "PubkeyAuthentication=no") {
		t.Errorf("auth on must force password flags: %q", joined)
	}
	if cmd.Args[len(cmd.Args)-1] != "deploy@1.1.1.1" {
		t.Errorf("raw target wrong: %q", joined)
	}
}

func TestArgsAlwaysForcePassword(t *testing.T) {
	// Args feeds the PTY auto-type path, which by definition types a
	// password — it must always force password auth.
	joined := strings.Join(Args("myhost", "root", ""), " ")
	if !strings.Contains(joined, "PreferredAuthentications=password") {
		t.Errorf("auto-type args must force password auth: %q", joined)
	}
	args := Args("", "", "2.2.2.2")
	if args[len(args)-1] != "2.2.2.2" {
		t.Errorf("ip-only target wrong: %v", args)
	}
}
