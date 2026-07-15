// Package sshlaunch builds the command used to hand off the terminal to an
// interactive `ssh` session via tea.ExecProcess.
package sshlaunch

import "os/exec"

// Command returns an exec.Cmd that connects to either a known ~/.ssh/config
// alias (sshHost) or, if that's empty, directly to user@ip. If passwordAuth
// is true, the session is forced to authenticate by password (useful when
// key-based auth isn't set up yet on the target host).
func Command(sshHost, user, ip string, passwordAuth bool) *exec.Cmd {
	var args []string
	if passwordAuth {
		args = append(args, "-o", "PreferredAuthentications=password", "-o", "PubkeyAuthentication=no")
	}
	if sshHost != "" {
		args = append(args, sshHost)
		return exec.Command("ssh", args...)
	}
	target := ip
	if user != "" {
		target = user + "@" + ip
	}
	args = append(args, target)
	return exec.Command("ssh", args...)
}

// Args builds the ssh argument list for connecting to either a known
// ~/.ssh/config alias (sshHost) or, if that's empty, directly to user@ip,
// forcing password authentication. Used by the PTY-based auto-login path in
// internal/sshauto, which needs the raw argv rather than an *exec.Cmd.
func Args(sshHost, user, ip string) []string {
	args := []string{"-o", "PreferredAuthentications=password", "-o", "PubkeyAuthentication=no"}
	if sshHost != "" {
		return append(args, sshHost)
	}
	target := ip
	if user != "" {
		target = user + "@" + ip
	}
	return append(args, target)
}
