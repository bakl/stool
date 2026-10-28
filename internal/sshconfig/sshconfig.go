// Package sshconfig provides a minimal reader/writer for ~/.ssh/config that
// understands a "stool managed" section delimited by marker comments, so
// stool-created Host entries can be edited/removed without touching
// hand-written entries elsewhere in the file.
package sshconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	managedStart = "# >>> stool managed >>>"
	managedEnd   = "# <<< stool managed <<<"
	commentPfx   = "# comment:"
	canonicalPfx = "# stool:canonical"
)

// HostEntry represents one Host block in ~/.ssh/config.
type HostEntry struct {
	Alias        string
	HostName     string
	User         string
	Port         string
	IdentityFile string
	Comment      string
	Managed      bool // true if inside the stool-managed section
	// Canonical is the repo-wide name of a synced host when this block had
	// to be created under a DERIVED local alias (the canonical name was
	// already taken by a hand-written block). The mapping lives right here
	// in the block as a "# stool:canonical <name>" comment.
	Canonical string
	// Line is the 1-based line of the "Host" line in ~/.ssh/config (0 for
	// entries not read from the file).
	Line int
}

func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "config"), nil
}

// ListHosts parses ~/.ssh/config and returns every Host block found,
// including ones outside the stool-managed section (marked Managed=false).
func ListHosts() ([]HostEntry, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	lines, err := readLines(path)
	if err != nil {
		return nil, err
	}
	return parseHosts(lines), nil
}

// parseHosts extracts the Host blocks from config lines.
func parseHosts(lines []string) []HostEntry {
	var hosts []HostEntry
	var cur *HostEntry
	inManaged := false

	flush := func() {
		if cur != nil {
			hosts = append(hosts, *cur)
			cur = nil
		}
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)

		switch trimmed {
		case managedStart:
			inManaged = true
			continue
		case managedEnd:
			inManaged = false
			continue
		}

		if strings.HasPrefix(trimmed, commentPfx) {
			if cur != nil {
				cur.Comment = strings.TrimSpace(strings.TrimPrefix(trimmed, commentPfx))
			}
			continue
		}
		if strings.HasPrefix(trimmed, canonicalPfx) {
			if cur != nil {
				cur.Canonical = CleanAlias(strings.TrimPrefix(trimmed, canonicalPfx))
			}
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := stripComment(strings.Fields(trimmed))
		if len(fields) == 0 {
			continue
		}

		key := strings.ToLower(fields[0])
		if key != "host" && len(fields) < 2 {
			continue // a bare keyword without a value
		}
		switch key {
		case "host":
			flush()
			cur = &HostEntry{Alias: strings.Join(fields[1:], " "), Managed: inManaged, Line: i + 1}
		case "hostname":
			if cur != nil {
				cur.HostName = fields[1]
			}
		case "user":
			if cur != nil {
				cur.User = fields[1]
			}
		case "port":
			if cur != nil {
				cur.Port = fields[1]
			}
		case "identityfile":
			if cur != nil {
				cur.IdentityFile = strings.Join(fields[1:], " ")
			}
		}
	}
	flush()
	return hosts
}

// stripComment cuts a directive's tokens at an inline comment: OpenSSH
// ends the arguments at a token that starts with "#", so "Host web # prod"
// declares the host "web".
func stripComment(fields []string) []string {
	for i, f := range fields {
		if strings.HasPrefix(f, "#") {
			return fields[:i]
		}
	}
	return fields
}

// CleanAlias drops an inline comment from a host name ("web # prod" →
// "web"). Older versions kept it, storing names ssh doesn't know.
func CleanAlias(name string) string {
	return strings.Join(stripComment(strings.Fields(name)), " ")
}

// FindByAlias returns the host entry matching the given alias, if any.
func FindByAlias(alias string) (*HostEntry, error) {
	hosts, err := ListHosts()
	if err != nil {
		return nil, err
	}
	for i := range hosts {
		if hosts[i].Alias == alias {
			return &hosts[i], nil
		}
	}
	return nil, nil
}

// FindByCanonical returns the host entry whose canonical marker matches the
// given repo-wide name — the locally derived block for a synced host whose
// canonical alias is taken by a hand-written one. Nil if none.
func FindByCanonical(canonical string) (*HostEntry, error) {
	if canonical == "" {
		return nil, nil
	}
	hosts, err := ListHosts()
	if err != nil {
		return nil, err
	}
	for i := range hosts {
		if hosts[i].Canonical == canonical {
			return &hosts[i], nil
		}
	}
	return nil, nil
}

// MatchByIPOrName looks for a Host entry whose HostName matches ip, or whose
// Alias literally matches name. Returns the matching alias, or "" if none.
// A derived synced block matches under its CANONICAL name — domain links
// must always store the repo-wide name, never a machine-local derived alias.
func MatchByIPOrName(ip, name string) (string, error) {
	hosts, err := ListHosts()
	if err != nil {
		return "", err
	}
	aliasOf := func(h HostEntry) string {
		if h.Canonical != "" {
			return h.Canonical
		}
		return h.Alias
	}
	for _, h := range hosts {
		if ip != "" && h.HostName == ip {
			return aliasOf(h), nil
		}
	}
	for _, h := range hosts {
		if name != "" && (h.Alias == name || h.Canonical == name) {
			return aliasOf(h), nil
		}
	}
	return "", nil
}

func validatePort(port string) error {
	if port == "" {
		return nil
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}
