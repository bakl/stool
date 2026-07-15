package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Choice is one option for a multiple-choice question.
type Choice struct {
	Label string // shown to the user
	Value string // substituted into the script when chosen
}

// Question is something stool asks the user before running a tool, then
// substitutes the answer back into the script. Free-text when Choices is nil.
type Question struct {
	Key     string
	Prompt  string
	Choices []Choice
}

// questionRe matches an interactive placeholder of the form {{prompt|key}}.
// The pipe is what distinguishes it from a plain {{domain}}-style token, so
// built-in placeholders are never mistaken for questions.
var questionRe = regexp.MustCompile(`\{\{\s*([^|{}]+?)\s*\|\s*([^|{}]+?)\s*\}\}`)

// sshPubKeyToken is a special placeholder: stool lists the user's local
// public keys (~/.ssh/*.pub), lets them pick one, and substitutes that key's
// contents — handy for "install my key on the host" tools.
const sshPubKeyToken = "{{sshpubkey}}"

// ParseQuestions scans a tool script for interactive placeholders and returns
// the distinct questions to ask (deduplicated by key, first prompt wins, in
// order of first appearance).
func ParseQuestions(script string) []Question {
	var qs []Question
	seen := map[string]bool{}
	for _, m := range questionRe.FindAllStringSubmatch(script, -1) {
		prompt, key := strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		qs = append(qs, Question{Key: key, Prompt: prompt})
	}
	if strings.Contains(script, sshPubKeyToken) && !seen["sshpubkey"] {
		qs = append(qs, Question{
			Key:     "sshpubkey",
			Prompt:  "Choose a public key to install",
			Choices: PublicKeys(),
		})
	}
	return qs
}

// SubstituteAnswers replaces every interactive placeholder (and the special
// {{sshpubkey}} token) with the collected answers.
func SubstituteAnswers(script string, answers map[string]string) string {
	out := questionRe.ReplaceAllStringFunc(script, func(tok string) string {
		m := questionRe.FindStringSubmatch(tok)
		return answers[strings.TrimSpace(m[2])]
	})
	if v, ok := answers["sshpubkey"]; ok {
		out = strings.ReplaceAll(out, sshPubKeyToken, v)
	}
	return out
}

// PublicKeys lists the user's available public keys as choices whose value
// is the key's full contents. It gathers them from two sources, deduped:
//   - ~/.ssh/*.pub files
//   - the running ssh-agent via `ssh-add -L` (covers 1Password, gpg-agent,
//     and others that hold keys without a .pub file on disk)
func PublicKeys() []Choice {
	var out []Choice
	seen := map[string]bool{}
	add := func(content, label string) {
		content = strings.TrimSpace(content)
		if content == "" || seen[content] {
			return
		}
		seen[content] = true
		out = append(out, Choice{Label: label, Value: content})
	}

	if home, err := os.UserHomeDir(); err == nil {
		matches, _ := filepath.Glob(filepath.Join(home, ".ssh", "*.pub"))
		sort.Strings(matches)
		for _, p := range matches {
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			content := strings.TrimSpace(string(b))
			label := filepath.Base(p)
			if f := strings.Fields(content); len(f) >= 3 {
				label += "  (" + strings.Join(f[2:], " ") + ")"
			}
			add(content, label)
		}
	}

	for _, line := range agentKeyLines() {
		label := "agent"
		if f := strings.Fields(line); len(f) >= 3 {
			label = "agent  (" + strings.Join(f[2:], " ") + ")"
		}
		add(line, label)
	}
	return out
}

// agentKeyLines returns the public-key lines from the ssh-agent, trying
// several ways to reach it so keys are found even when stool's own
// SSH_AUTH_SOCK isn't set (e.g. launched from tmux, or a GUI context where
// 1Password only exports the var into the terminal's ambient env, not the
// shell profile):
//  1. ssh-add directly (uses stool's inherited SSH_AUTH_SOCK)
//  2. via the user's login shell (picks up a profile-exported socket)
//  3. against well-known agent socket paths (1Password, etc.) directly
func agentKeyLines() []string {
	if lines := parseKeyLines(runOut(nil, "ssh-add", "-L")); len(lines) > 0 {
		return lines
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	// Login but NON-interactive (-lc, not -lic): a login shell still sources
	// the profile where SSH_AUTH_SOCK is exported, but an interactive shell
	// (-i) does job control and calls tcsetpgrp(), stealing the controlling
	// terminal from the running Bubble Tea program — which leaves stool in a
	// background process group, so the next tty read raises SIGTTIN and the
	// app suspends ("zsh: suspended (tty input)").
	if lines := parseKeyLines(runOut(nil, shell, "-lc", "ssh-add -L")); len(lines) > 0 {
		return lines
	}
	for _, sock := range knownAgentSockets() {
		env := append(os.Environ(), "SSH_AUTH_SOCK="+sock)
		if lines := parseKeyLines(runOut(env, "ssh-add", "-L")); len(lines) > 0 {
			return lines
		}
	}
	return nil
}

// knownAgentSockets returns existing ssh-agent socket paths to try when
// SSH_AUTH_SOCK isn't in stool's environment. These are exact, well-known
// per-agent locations checked with os.Stat — not globs, because macOS
// blocks directory *enumeration* under ~/Library (so Glob finds nothing
// there) while a direct Stat of a known path still works. The 1Password
// macOS path's id (2BUA8C4S2C) is 1Password's Apple team identifier, the
// same on every Mac, so it's portable rather than machine-specific.
func knownAgentSockets() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	candidates := []string{
		filepath.Join(home, "Library", "Group Containers", "2BUA8C4S2C.com.1password", "t", "agent.sock"), // macOS 1Password
		filepath.Join(home, ".1password", "agent.sock"),                                                   // Linux 1Password
		filepath.Join(home, ".gnupg", "S.gpg-agent.ssh"),                                                  // gpg-agent
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		candidates = append(candidates,
			filepath.Join(xdg, "ssh-agent.socket"),
			filepath.Join(xdg, "gnupg", "S.gpg-agent.ssh"),
			filepath.Join(xdg, "keyring", "ssh"),
		)
	}

	var out []string
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.Mode()&os.ModeSocket != 0 {
			out = append(out, c)
		}
	}
	return out
}

func runOut(env []string, name string, args ...string) string {
	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.Output()
	if err != nil {
		return string(out) // ssh-add exits non-zero with no keys; output still usable
	}
	return string(out)
}

func parseKeyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if isPublicKeyLine(line) {
			out = append(out, line)
		}
	}
	return out
}

func isPublicKeyLine(s string) bool {
	return strings.HasPrefix(s, "ssh-") || strings.HasPrefix(s, "ecdsa-") || strings.HasPrefix(s, "sk-")
}
