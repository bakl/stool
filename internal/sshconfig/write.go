package sshconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bakl/stool/internal/atomicfile"
	"github.com/bakl/stool/internal/lockfile"
)

// Op is one edit of the config, applied to its lines. Ops compose: a
// rename is OpDelete(old) followed by OpUpsert(new), written in one go.
type Op func(lines []string) ([]string, error)

// ErrHostExists / ErrHostNotFound are returned by OpRename.
var (
	ErrHostExists   = errors.New("ssh host already exists")
	ErrHostNotFound = errors.New("ssh host not found")
)

// OpUpsert creates or updates a Host block. If the alias already exists
// anywhere in the file — whether inside stool's managed section or a
// hand-written block elsewhere — it's edited in place: only the lines of
// fields that actually changed are rewritten, so directives stool doesn't
// model (ProxyJump, ForwardAgent…), comments and the surrounding layout
// survive. Only a genuinely new alias gets appended to the managed section
// (creating it if it doesn't exist yet).
func OpUpsert(h HostEntry) Op {
	h.Alias, h.Canonical = CleanAlias(h.Alias), CleanAlias(h.Canonical)
	return func(lines []string) ([]string, error) {
		if err := validatePort(h.Port); err != nil {
			return nil, err
		}
		if h.Alias == "" {
			return nil, errors.New("empty host alias")
		}

		if blockStart, blockEnd := findBlock(lines, h.Alias, h.Canonical); blockStart != -1 {
			bodyEnd := blockBodyEnd(lines, blockStart, blockEnd)
			newLines := append([]string{}, lines[:blockStart]...)
			newLines = append(newLines, mergeHostBlock(lines[blockStart:bodyEnd], h)...)
			return append(newLines, lines[bodyEnd:]...), nil
		}

		// Brand-new alias: goes into the managed section.
		block := renderHostBlock(h)
		startIdx, endIdx := findManagedSection(lines)
		if startIdx == -1 {
			newLines := append([]string{}, lines...)
			if len(newLines) > 0 && strings.TrimSpace(newLines[len(newLines)-1]) != "" {
				newLines = append(newLines, "")
			}
			newLines = append(newLines, managedStart)
			newLines = append(newLines, block...)
			return append(newLines, managedEnd), nil
		}
		newLines := append([]string{}, lines[:endIdx]...)
		newLines = append(newLines, block...)
		return append(newLines, lines[endIdx:]...), nil
	}
}

// OpDelete removes a Host block by alias, wherever it lives in the file
// (managed section or hand-written). What trails the block — the blank
// separator, a heading comment of the next block — is kept (minus a now
// doubled blank line). No-op if the alias isn't found.
func OpDelete(alias string) Op {
	return deleteBlock(alias, "")
}

// OpDeleteEntry is OpDelete for a parsed entry: a derived block is matched
// by its canonical marker too, so it is told apart from a hand-written
// block that ssh reads under the same name.
func OpDeleteEntry(h HostEntry) Op {
	return deleteBlock(h.Alias, h.Canonical)
}

func deleteBlock(alias, canonical string) Op {
	return func(lines []string) ([]string, error) {
		blockStart, blockEnd := findBlock(lines, alias, canonical)
		if blockStart == -1 {
			return lines, nil
		}
		bodyEnd := blockBodyEnd(lines, blockStart, blockEnd)
		trailer := lines[bodyEnd:blockEnd]
		if blockStart == 0 || isBlank(lines[blockStart-1]) {
			for len(trailer) > 0 && isBlank(trailer[0]) {
				trailer = trailer[1:]
			}
		}
		newLines := append([]string{}, lines[:blockStart]...)
		newLines = append(newLines, trailer...)
		return append(newLines, lines[blockEnd:]...), nil
	}
}

// OpRename renames a Host block in place (it keeps its position, section
// and contents). Fails if oldAlias is missing or newAlias is taken.
func OpRename(oldAlias, newAlias string) Op {
	oldAlias, newAlias = CleanAlias(oldAlias), CleanAlias(newAlias)
	return func(lines []string) ([]string, error) {
		if oldAlias == newAlias {
			return lines, nil
		}
		if s, _ := findBlock(lines, newAlias, ""); s != -1 {
			return nil, fmt.Errorf("%w: %s", ErrHostExists, newAlias)
		}
		start, _ := findBlock(lines, oldAlias, "")
		if start == -1 {
			return nil, fmt.Errorf("%w: %s", ErrHostNotFound, oldAlias)
		}
		newLines := append([]string{}, lines...)
		newLines[start] = setHostLineAlias(lines[start], newAlias)
		return newLines, nil
	}
}

// blockBodyEnd returns the end (exclusive) of a block's own lines within
// [start, end): trailing blank lines and unindented foreign comments belong
// to what follows (a separator, the next block's heading).
func blockBodyEnd(lines []string, start, end int) int {
	for end > start+1 {
		l := lines[end-1]
		t := strings.TrimSpace(l)
		if t == "" {
			end--
			continue
		}
		if strings.HasPrefix(t, "#") && !isStoolComment(t) && l == strings.TrimLeft(l, " \t") {
			end--
			continue
		}
		break
	}
	return end
}

func isBlank(l string) bool { return strings.TrimSpace(l) == "" }

func isStoolComment(t string) bool {
	return strings.HasPrefix(t, commentPfx) || strings.HasPrefix(t, canonicalPfx)
}

// modelled maps the directives stool edits to their canonical spelling.
var modelled = []struct{ key, name string }{
	{"hostname", "HostName"},
	{"user", "User"},
	{"port", "Port"},
	{"identityfile", "IdentityFile"},
}

// mergeHostBlock rewrites an existing block (its Host line through its last
// own line) to carry h, touching only the fields whose value changed: a
// changed field replaces its first line and drops the others, a cleared one
// is removed, a new one is added after the last directive (stool comments
// right under the Host line). Everything else stays byte-for-byte.
func mergeHostBlock(body []string, h HostEntry) []string {
	parsed := parseHosts(body)
	var orig HostEntry
	if len(parsed) > 0 {
		orig = parsed[0]
	}
	want := map[string]string{"hostname": h.HostName, "user": h.User, "port": h.Port, "identityfile": h.IdentityFile}
	have := map[string]string{"hostname": orig.HostName, "user": orig.User, "port": orig.Port, "identityfile": orig.IdentityFile}
	indent := blockIndent(body)

	out := []string{body[0]}
	if orig.Alias != h.Alias {
		out[0] = setHostLineAlias(body[0], h.Alias)
	}
	seen := map[string]bool{}
	lastDirective := 0 // index in out after which new directives go
	stoolLine := func(prefix, wantV, haveV, l string) {
		if wantV == haveV {
			out = append(out, l)
		} else if !seen[prefix] && wantV != "" {
			out = append(out, indent+prefix+" "+wantV)
		}
		seen[prefix] = true
	}
	for _, l := range body[1:] {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, canonicalPfx):
			stoolLine(canonicalPfx, h.Canonical, orig.Canonical, l)
			continue
		case strings.HasPrefix(t, commentPfx):
			stoolLine(commentPfx, h.Comment, orig.Comment, l)
			continue
		case t == "" || strings.HasPrefix(t, "#"):
			out = append(out, l)
			continue
		}
		key := strings.ToLower(strings.Fields(t)[0])
		if wv, ok := want[key]; ok && wv != have[key] {
			if !seen[key] && wv != "" {
				out = append(out, indent+directiveName(key)+" "+wv+inlineComment(l))
				lastDirective = len(out)
			}
			seen[key] = true
			continue
		}
		out = append(out, l)
		lastDirective = len(out)
	}

	// Stool comments that weren't there yet go right under the Host line.
	var head []string
	if h.Canonical != orig.Canonical && !seen[canonicalPfx] && h.Canonical != "" {
		head = append(head, indent+canonicalPfx+" "+h.Canonical)
	}
	if h.Comment != orig.Comment && !seen[commentPfx] && h.Comment != "" {
		head = append(head, indent+commentPfx+" "+h.Comment)
	}
	if len(head) > 0 {
		out = append(out[:1], append(head, out[1:]...)...)
		if lastDirective > 0 {
			lastDirective += len(head)
		}
	}
	if lastDirective == 0 {
		lastDirective = 1 + len(head)
	}

	var add []string
	for _, m := range modelled {
		if want[m.key] != have[m.key] && !seen[m.key] && want[m.key] != "" {
			add = append(add, indent+m.name+" "+want[m.key])
		}
	}
	if len(add) > 0 {
		tail := append([]string{}, out[lastDirective:]...)
		out = append(append(out[:lastDirective], add...), tail...)
	}
	return out
}

func directiveName(key string) string {
	for _, m := range modelled {
		if m.key == key {
			return m.name
		}
	}
	return key
}

// blockIndent is the indentation used by a block's existing directives
// (four spaces when it has none).
func blockIndent(body []string) string {
	for _, l := range body[1:] {
		if t := strings.TrimLeft(l, " \t"); t != "" && t != l {
			return l[:len(l)-len(t)]
		}
	}
	return "    "
}

// UpsertHost applies OpUpsert to ~/.ssh/config.
//
// Known limitation: it only ever matches by the (possibly new) alias in h —
// a rename must delete the old block itself (Apply(OpDelete(old),
// OpUpsert(h)) does both in one write).
func UpsertHost(h HostEntry) error {
	_, err := Apply(OpUpsert(h))
	return err
}

// DeleteHost applies OpDelete to ~/.ssh/config.
func DeleteHost(alias string) error {
	_, err := Apply(OpDelete(alias))
	return err
}

// lockTimeout bounds the wait for another stool process editing the config.
const lockTimeout = 5 * time.Second

// Apply runs ops over ~/.ssh/config under the cross-process lock and writes
// the result atomically, returning the unified diff of the change ("" when
// nothing changed — the file is then left untouched).
func Apply(ops ...Op) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	release, err := lockfile.Acquire("sshconfig", lockTimeout)
	if err != nil {
		return "", err
	}
	defer release()

	lines, newLines, err := runOps(path, ops)
	if err != nil {
		return "", err
	}
	diff := unifiedDiff(lines, newLines, displayPath(path))
	if diff == "" {
		return "", nil
	}
	if err := backupOnce(path); err != nil {
		return "", err
	}
	return diff, writeLines(path, newLines)
}

// Preview is Apply without writing: the diff the ops would produce.
func Preview(ops ...Op) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	lines, newLines, err := runOps(path, ops)
	if err != nil {
		return "", err
	}
	return unifiedDiff(lines, newLines, displayPath(path)), nil
}

func runOps(path string, ops []Op) (before, after []string, err error) {
	before, err = readLines(path)
	if err != nil {
		return nil, nil, err
	}
	after = before
	for _, op := range ops {
		if after, err = op(after); err != nil {
			return nil, nil, err
		}
	}
	return before, after, nil
}

// displayPath shortens the home directory to "~" for diffs shown to users.
func displayPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "~" + path[len(home):]
	}
	return path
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

// findBlock locates the block to edit for alias (compared without inline
// comments). A derived block (canonical set) only matches its own marker,
// so it is never confused with a hand-written block ssh reads under the
// same name; a plain name prefers a block without a marker. Returns
// [start, end): the Host line through the line before the next Host line,
// a managed-section marker, or end of slice — whichever comes first. The
// marker check matters on a whole-file slice: without it, a block right
// before "# >>> stool managed >>>" would swallow the marker when deleted or
// rewritten.
func findBlock(lines []string, alias, canonical string) (int, int) {
	alias, canonical = CleanAlias(alias), CleanAlias(canonical)
	fbStart, fbEnd := -1, -1
	for start := range lines {
		if a, ok := hostLineAlias(lines[start]); !ok || a != alias {
			continue
		}
		end := blockEnd(lines, start)
		if blockCanonical(lines[start+1:end]) == canonical {
			return start, end
		}
		if canonical == "" && fbStart == -1 {
			fbStart, fbEnd = start, end
		}
	}
	return fbStart, fbEnd
}

func blockEnd(lines []string, start int) int {
	for i := start + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == managedStart || trimmed == managedEnd {
			return i
		}
		if _, ok := hostLineAlias(lines[i]); ok {
			return i
		}
	}
	return len(lines)
}

// hostLineAlias returns the name a "Host" line declares (inline comment
// excluded); ok is false for any other line.
func hostLineAlias(l string) (string, bool) {
	fields := stripComment(strings.Fields(strings.TrimSpace(l)))
	if len(fields) == 0 || !strings.EqualFold(fields[0], "host") {
		return "", false
	}
	return strings.Join(fields[1:], " "), true
}

func blockCanonical(body []string) string {
	for _, l := range body {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, canonicalPfx) {
			return CleanAlias(strings.TrimPrefix(t, canonicalPfx))
		}
	}
	return ""
}

// inlineComment returns a directive line's trailing comment (with its
// leading space), or "".
func inlineComment(l string) string {
	if loc := inlineCommentRe.FindStringIndex(l); loc != nil {
		return " " + l[loc[0]+1:]
	}
	return ""
}

var inlineCommentRe = regexp.MustCompile(`[ \t]#`)

// setHostLineAlias rewrites the name on a Host line, keeping its
// indentation, keyword spelling and inline comment.
func setHostLineAlias(line, alias string) string {
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	kw := "Host"
	if f := strings.Fields(line); len(f) > 0 {
		kw = f[0]
	}
	return indent + kw + " " + alias + inlineComment(line)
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
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	// A fresh machine may have no ~/.ssh at all yet — atomicfile creates it
	// (0700, as ssh requires) instead of failing on the very first host.
	return atomicfile.WriteFile(path, []byte(content), 0o600, 0o700)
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
