package sshconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// UpsertHost creates or updates a Host block in ~/.ssh/config. If the alias
// already exists anywhere in the file — whether inside stool's managed
// section or a hand-written block elsewhere — it's rewritten in place at
// its current position. Only a genuinely new alias gets appended to the
// managed section (creating it if it doesn't exist yet).
//
// Known limitation: renaming a host's alias via the edit form doesn't clean
// up the old block under the previous name — the UI never plumbs the prior
// alias through to here, so this only ever matches by the (possibly new)
// alias in h.
func UpsertHost(h HostEntry) error {
	if err := validatePort(h.Port); err != nil {
		return err
	}
	path, err := Path()
	if err != nil {
		return err
	}
	if err := backupOnce(path); err != nil {
		return err
	}

	lines, err := readLines(path)
	if err != nil {
		return err
	}

	block := renderHostBlock(h)

	if blockStart, blockEnd := findHostBlockInLines(lines, h.Alias); blockStart != -1 {
		// Existing block (managed or external) — rewrite in place.
		newLines := append([]string{}, lines[:blockStart]...)
		newLines = append(newLines, block...)
		newLines = append(newLines, lines[blockEnd:]...)
		return writeLines(path, newLines)
	}

	// Brand-new alias: goes into the managed section, as before.
	startIdx, endIdx := findManagedSection(lines)
	if startIdx == -1 {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, managedStart)
		lines = append(lines, block...)
		lines = append(lines, managedEnd)
	} else {
		inner := lines[startIdx+1 : endIdx]
		inner = append(inner, block...)
		newLines := append([]string{}, lines[:startIdx+1]...)
		newLines = append(newLines, inner...)
		newLines = append(newLines, lines[endIdx:]...)
		lines = newLines
	}

	return writeLines(path, lines)
}

// DeleteHost removes a Host block by alias, wherever it lives in the file
// (managed section or hand-written). No-op if the alias isn't found.
func DeleteHost(alias string) error {
	path, err := Path()
	if err != nil {
		return err
	}
	if err := backupOnce(path); err != nil {
		return err
	}

	lines, err := readLines(path)
	if err != nil {
		return err
	}
	blockStart, blockEnd := findHostBlockInLines(lines, alias)
	if blockStart == -1 {
		return nil
	}
	newLines := append(lines[:blockStart:blockStart], lines[blockEnd:]...)
	return writeLines(path, newLines)
}

func renderHostBlock(h HostEntry) []string {
	var lines []string
	lines = append(lines, fmt.Sprintf("Host %s", h.Alias))
	if h.Canonical != "" {
		lines = append(lines, fmt.Sprintf("    %s %s", canonicalPfx, h.Canonical))
	}
	if h.Comment != "" {
		lines = append(lines, fmt.Sprintf("    %s %s", commentPfx, h.Comment))
	}
	if h.HostName != "" {
		lines = append(lines, fmt.Sprintf("    HostName %s", h.HostName))
	}
	if h.User != "" {
		lines = append(lines, fmt.Sprintf("    User %s", h.User))
	}
	if h.Port != "" {
		lines = append(lines, fmt.Sprintf("    Port %s", h.Port))
	}
	if h.IdentityFile != "" {
		lines = append(lines, fmt.Sprintf("    IdentityFile %s", h.IdentityFile))
	}
	return lines
}

// findManagedSection returns the line indices of the marker lines themselves
// (start, end), or (-1, -1) if no managed section exists.
func findManagedSection(lines []string) (int, int) {
	start, end := -1, -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == managedStart {
			start = i
		} else if t == managedEnd && start != -1 {
			end = i
			break
		}
	}
	if start == -1 || end == -1 {
		return -1, -1
	}
	return start, end
}

// findHostBlockInLines finds a "Host <alias>" block within lines (relative
// indices), returning [start, end) covering the Host line through the line
// before the next Host line, a managed-section marker, or end of slice —
// whichever comes first. The marker check matters when this is called on a
// whole-file slice (as opposed to the managed section's already-isolated
// inner slice): without it, a block immediately preceding
// "# >>> stool managed >>>" would swallow the marker line itself when
// deleted or rewritten.
func findHostBlockInLines(lines []string, alias string) (int, int) {
	start := -1
	for i, l := range lines {
		fields := strings.Fields(strings.TrimSpace(l))
		if len(fields) >= 2 && strings.EqualFold(fields[0], "host") && strings.Join(fields[1:], " ") == alias {
			start = i
			break
		}
	}
	if start == -1 {
		return -1, -1
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == managedStart || trimmed == managedEnd {
			end = i
			break
		}
		fields := strings.Fields(trimmed)
		if len(fields) >= 1 && strings.EqualFold(fields[0], "host") {
			end = i
			break
		}
	}
	return start, end
}

func readLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	content := string(data)
	content = strings.TrimRight(content, "\n")
	if content == "" {
		return nil, nil
	}
	return strings.Split(content, "\n"), nil
}

func writeLines(path string, lines []string) error {
	// A fresh machine may have no ~/.ssh at all yet — create it (0700, as
	// ssh requires) instead of failing on the very first host.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	return os.WriteFile(path, []byte(content), 0o600)
}

// backupOnce copies the current config to config.stool.bak the first time
// stool ever writes to it, preserving the pristine pre-stool state.
func backupOnce(path string) error {
	bakPath := path + ".stool.bak"
	if _, err := os.Stat(bakPath); err == nil {
		return nil // backup already exists, never overwrite it
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil // nothing to back up yet
	}
	if err != nil {
		return err
	}
	return os.WriteFile(bakPath, data, 0o600)
}
