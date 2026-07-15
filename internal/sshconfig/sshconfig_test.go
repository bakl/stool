package sshconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setHome points HOME at a temp dir with an existing ~/.ssh and returns the
// config path.
func setHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "config")
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readConfig(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const sampleConfig = `Host ext
    HostName 9.9.9.9
    User bob

# >>> stool managed >>>
Host managed1
    # comment: hello world
    HostName 1.1.1.1
    User root
# <<< stool managed <<<
`

func TestListHostsParsesManagedAndComments(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	hosts, err := ListHosts()
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 2 {
		t.Fatalf("expected 2 hosts, got %d: %+v", len(hosts), hosts)
	}
	ext, managed := hosts[0], hosts[1]
	if ext.Alias != "ext" || ext.Managed || ext.HostName != "9.9.9.9" || ext.User != "bob" {
		t.Errorf("ext parsed wrong: %+v", ext)
	}
	if managed.Alias != "managed1" || !managed.Managed || managed.Comment != "hello world" {
		t.Errorf("managed parsed wrong: %+v", managed)
	}
}

func TestUpsertNewAliasGoesToManagedSection(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	if err := UpsertHost(HostEntry{Alias: "newhost", HostName: "2.2.2.2", User: "root"}); err != nil {
		t.Fatal(err)
	}
	hosts, err := ListHosts()
	if err != nil {
		t.Fatal(err)
	}
	var found *HostEntry
	for i := range hosts {
		if hosts[i].Alias == "newhost" {
			found = &hosts[i]
		}
	}
	if found == nil {
		t.Fatal("new host not found after upsert")
	}
	if !found.Managed {
		t.Error("new alias must land inside the managed section")
	}
	// The hand-written block stays untouched at the top.
	content := readConfig(t, path)
	if !strings.HasPrefix(content, "Host ext") {
		t.Errorf("external block moved: %q", content[:40])
	}
}

func TestUpsertExternalEditsInPlace(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	if err := UpsertHost(HostEntry{Alias: "ext", HostName: "8.8.8.8", User: "alice"}); err != nil {
		t.Fatal(err)
	}
	content := readConfig(t, path)
	if strings.Count(content, "Host ext") != 1 {
		t.Fatalf("duplicate ext block:\n%s", content)
	}
	// Still before the managed section (edited in place, not re-appended).
	if strings.Index(content, "Host ext") > strings.Index(content, managedStart) {
		t.Errorf("ext block moved below managed section:\n%s", content)
	}
	if !strings.Contains(content, "HostName 8.8.8.8") || strings.Contains(content, "9.9.9.9") {
		t.Errorf("hostname not rewritten:\n%s", content)
	}
	// Managed section must survive intact.
	if strings.Count(content, managedStart) != 1 || strings.Count(content, managedEnd) != 1 {
		t.Errorf("managed markers damaged:\n%s", content)
	}
}

func TestUpsertBlockAdjacentToManagedMarker(t *testing.T) {
	path := setHome(t)
	// No blank line between the external block and the managed marker — the
	// block scan must stop AT the marker, not swallow it.
	writeConfig(t, path, "Host ext\n    HostName 9.9.9.9\n# >>> stool managed >>>\nHost m\n    HostName 1.1.1.1\n# <<< stool managed <<<\n")

	if err := UpsertHost(HostEntry{Alias: "ext", HostName: "7.7.7.7"}); err != nil {
		t.Fatal(err)
	}
	content := readConfig(t, path)
	if strings.Count(content, managedStart) != 1 || strings.Count(content, managedEnd) != 1 {
		t.Fatalf("managed markers swallowed:\n%s", content)
	}
	if !strings.Contains(content, "Host m") {
		t.Fatalf("managed host lost:\n%s", content)
	}
}

func TestDeleteHost(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	if err := DeleteHost("ext"); err != nil {
		t.Fatal(err)
	}
	content := readConfig(t, path)
	if strings.Contains(content, "Host ext") {
		t.Errorf("ext not deleted:\n%s", content)
	}
	if !strings.Contains(content, "Host managed1") {
		t.Errorf("unrelated host deleted:\n%s", content)
	}

	// Unknown alias is a no-op, not an error.
	before := readConfig(t, path)
	if err := DeleteHost("nope"); err != nil {
		t.Fatal(err)
	}
	if readConfig(t, path) != before {
		t.Error("no-op delete modified the file")
	}
}

func TestBackupOnceKeepsPristineCopy(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	if err := UpsertHost(HostEntry{Alias: "ext", HostName: "8.8.8.8"}); err != nil {
		t.Fatal(err)
	}
	bak := readConfig(t, path+".stool.bak")
	if bak != sampleConfig {
		t.Errorf("backup is not the pristine pre-stool content:\n%s", bak)
	}
	// A second write must NOT overwrite the original backup.
	if err := UpsertHost(HostEntry{Alias: "ext", HostName: "6.6.6.6"}); err != nil {
		t.Fatal(err)
	}
	if readConfig(t, path+".stool.bak") != sampleConfig {
		t.Error("backup overwritten on second write")
	}
}

func TestMatchByIPOrNamePrefersIP(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, "Host byip\n    HostName 1.1.1.1\n\nHost a.com\n    HostName 2.2.2.2\n")

	// IP match wins even when another alias literally equals the domain name.
	alias, err := MatchByIPOrName("1.1.1.1", "a.com")
	if err != nil {
		t.Fatal(err)
	}
	if alias != "byip" {
		t.Errorf("want byip (ip match priority), got %q", alias)
	}
	// Falls back to alias-by-name.
	alias, _ = MatchByIPOrName("5.5.5.5", "a.com")
	if alias != "a.com" {
		t.Errorf("want a.com, got %q", alias)
	}
	// No match at all.
	alias, _ = MatchByIPOrName("5.5.5.5", "nope")
	if alias != "" {
		t.Errorf("want empty, got %q", alias)
	}
}

func TestUpsertRejectsInvalidPort(t *testing.T) {
	setHome(t)
	if err := UpsertHost(HostEntry{Alias: "x", HostName: "1.1.1.1", Port: "abc"}); err == nil {
		t.Error("expected error for non-numeric port")
	}
}

func TestUpsertWorksWithoutSSHDir(t *testing.T) {
	// Fresh machine: no ~/.ssh directory at all. Creating the first host
	// must not fail.
	home := t.TempDir()
	t.Setenv("HOME", home)

	if err := UpsertHost(HostEntry{Alias: "first", HostName: "1.1.1.1"}); err != nil {
		t.Fatalf("upsert without ~/.ssh: %v", err)
	}
	hosts, err := ListHosts()
	if err != nil || len(hosts) != 1 || hosts[0].Alias != "first" {
		t.Fatalf("host not written: %v %+v", err, hosts)
	}
}

func TestUpsertRenameLeavesOldBlock(t *testing.T) {
	// Documents the known rename limitation the UI compensates for
	// (saveSSHHostForm calls DeleteHost(old) itself): UpsertHost alone,
	// given a new alias, appends rather than renames.
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	if err := UpsertHost(HostEntry{Alias: "ext-renamed", HostName: "9.9.9.9"}); err != nil {
		t.Fatal(err)
	}
	content := readConfig(t, path)
	if !strings.Contains(content, "Host ext\n") || !strings.Contains(content, "Host ext-renamed") {
		t.Errorf("expected both old and new blocks (UI deletes old itself):\n%s", content)
	}
}
