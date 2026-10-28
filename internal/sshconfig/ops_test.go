package sshconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListHostsRecordsLineNumbers(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	hosts, err := ListHosts()
	if err != nil {
		t.Fatal(err)
	}
	// "Host ext" is line 1, "Host managed1" is line 6 (1-based).
	if hosts[0].Line != 1 || hosts[1].Line != 6 {
		t.Fatalf("wrong line numbers: ext=%d managed1=%d", hosts[0].Line, hosts[1].Line)
	}
}

func TestPreviewReturnsDiffAndWritesNothing(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	diff, err := Preview(OpUpsert(HostEntry{Alias: "ext", HostName: "8.8.8.8", User: "bob"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "-    HostName 9.9.9.9") || !strings.Contains(diff, "+    HostName 8.8.8.8") {
		t.Fatalf("diff must show the HostName change:\n%s", diff)
	}
	if !strings.HasPrefix(diff, "--- ") || !strings.Contains(diff, "@@ ") {
		t.Fatalf("expected a unified diff:\n%s", diff)
	}
	if readConfig(t, path) != sampleConfig {
		t.Fatal("Preview must not write the file")
	}
	if _, err := os.Stat(path + ".stool.bak"); err == nil {
		t.Fatal("Preview must not create the backup either")
	}
}

func TestPreviewNoChangeIsEmptyDiff(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)
	diff, err := Preview(OpUpsert(HostEntry{Alias: "ext", HostName: "9.9.9.9", User: "bob"}))
	if err != nil {
		t.Fatal(err)
	}
	if diff != "" {
		t.Fatalf("identical rewrite must produce an empty diff, got:\n%s", diff)
	}
}

func TestApplyRenameInOneWrite(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)

	diff, err := Apply(OpDelete("managed1"), OpUpsert(HostEntry{Alias: "managed2", HostName: "1.1.1.1", User: "root"}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "-Host managed1") || !strings.Contains(diff, "+Host managed2") {
		t.Fatalf("diff must show the rename:\n%s", diff)
	}
	got := readConfig(t, path)
	if strings.Contains(got, "Host managed1") || !strings.Contains(got, "Host managed2") {
		t.Fatalf("rename not applied:\n%s", got)
	}
	// The renamed block must still be inside the managed section.
	hosts, _ := ListHosts()
	for _, h := range hosts {
		if h.Alias == "managed2" && !h.Managed {
			t.Fatal("renamed block must stay managed")
		}
	}
}

func TestApplyKeepsSymlinkedConfig(t *testing.T) {
	// Dotfile setups often symlink ~/.ssh/config into a repo. An atomic
	// write must replace the link TARGET, never the link itself.
	path := setHome(t)
	real := filepath.Join(t.TempDir(), "ssh_config")
	writeConfig(t, real, sampleConfig)
	if err := os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}

	if err := UpsertHost(HostEntry{Alias: "new1", HostName: "2.2.2.2"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("~/.ssh/config symlink was replaced by a regular file")
	}
	if !strings.Contains(readConfig(t, real), "Host new1") {
		t.Fatal("the symlink target was not updated")
	}
}

func TestApplyLeavesNoTempFiles(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, sampleConfig)
	if err := UpsertHost(HostEntry{Alias: "new1", HostName: "2.2.2.2"}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if e.Name() != "config" && e.Name() != "config.stool.bak" {
			t.Fatalf("unexpected leftover file in ~/.ssh: %s", e.Name())
		}
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("config must stay 0600, got %v", fi.Mode().Perm())
	}
}

func TestUnifiedDiffContextAndHunks(t *testing.T) {
	a := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}
	b := []string{"1", "X", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13"}
	d := unifiedDiff(a, b, "f")
	want := "--- f\n+++ f (new)\n" +
		"@@ -1,5 +1,5 @@\n 1\n-2\n+X\n 3\n 4\n 5\n" +
		"@@ -10,3 +10,4 @@\n 10\n 11\n 12\n+13\n"
	if d != want {
		t.Fatalf("diff mismatch:\n got:\n%s\nwant:\n%s", d, want)
	}
}

const handWritten = `Host bastion
    HostName 5.5.5.5

Host app
    HostName 9.9.9.9
    User bob
    ProxyJump bastion
    # rotated 2025-01
    ForwardAgent yes
    IdentityFile ~/.ssh/a
    IdentityFile ~/.ssh/b

# --- work ---
Host work
    HostName 7.7.7.7
`

func TestUpsertEditsOnlyChangedLines(t *testing.T) {
	// Editing a hand-written block must not lose what stool doesn't model:
	// other directives, comments, the blank separator, the next block's
	// heading comment — and multi-valued IdentityFile stays as written when
	// unchanged.
	path := setHome(t)
	writeConfig(t, path, handWritten)
	hosts, _ := ListHosts()
	app := hosts[1]
	app.HostName = "8.8.8.8"

	if err := UpsertHost(app); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(handWritten, "HostName 9.9.9.9", "HostName 8.8.8.8", 1)
	if got := readConfig(t, path); got != want {
		t.Fatalf("in-place edit changed more than the HostName:\n%s", got)
	}
}

func TestUpsertClearsAndAddsFieldsInPlace(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, handWritten)
	hosts, _ := ListHosts()
	app := hosts[1]
	app.User = ""      // cleared → line removed
	app.Port = "2222"  // new → added after the last directive
	app.Comment = "db" // stool comment → right under the Host line

	if err := UpsertHost(app); err != nil {
		t.Fatal(err)
	}
	want := `Host bastion
    HostName 5.5.5.5

Host app
    # comment: db
    HostName 9.9.9.9
    ProxyJump bastion
    # rotated 2025-01
    ForwardAgent yes
    IdentityFile ~/.ssh/a
    IdentityFile ~/.ssh/b
    Port 2222

# --- work ---
Host work
    HostName 7.7.7.7
`
	if got := readConfig(t, path); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestUpsertChangedIdentityReplacesAllOccurrences(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, handWritten)
	hosts, _ := ListHosts()
	app := hosts[1]
	app.IdentityFile = "~/.ssh/c"
	if err := UpsertHost(app); err != nil {
		t.Fatal(err)
	}
	got := readConfig(t, path)
	if strings.Contains(got, "~/.ssh/a") || strings.Contains(got, "~/.ssh/b") ||
		strings.Count(got, "IdentityFile ~/.ssh/c") != 1 {
		t.Fatalf("changed IdentityFile must replace the old values:\n%s", got)
	}
	again, _ := FindByAlias("app")
	if again.IdentityFile != "~/.ssh/c" {
		t.Fatalf("re-read IdentityFile = %q", again.IdentityFile)
	}
}

func TestDeleteKeepsNextBlocksHeading(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, handWritten)
	if err := DeleteHost("app"); err != nil {
		t.Fatal(err)
	}
	want := `Host bastion
    HostName 5.5.5.5

# --- work ---
Host work
    HostName 7.7.7.7
`
	if got := readConfig(t, path); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenameEditsInPlace(t *testing.T) {
	// A rename keeps the block where it is (hand-written stays hand-written)
	// with everything stool doesn't model.
	path := setHome(t)
	writeConfig(t, path, handWritten)
	hosts, _ := ListHosts()
	app := hosts[1]
	app.Alias = "app2"
	if _, err := Apply(OpRename("app", "app2"), OpUpsert(app)); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(handWritten, "Host app\n", "Host app2\n", 1)
	if got := readConfig(t, path); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, err := Preview(OpRename("app2", "work")); err == nil {
		t.Fatal("renaming onto an existing alias must fail")
	}
}

// Inline comments: OpenSSH ends a directive's arguments at a token that
// starts with "#", so "Host web # prod" names the host "web".

const inlineCommented = `Host web # prod
    HostName 1.1.1.1 # main ip
    IdentityFile ~/.ssh/k # deploy key
`

func TestInlineCommentIsNotPartOfValues(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, inlineCommented)
	hosts, err := ListHosts()
	if err != nil {
		t.Fatal(err)
	}
	h := hosts[0]
	if h.Alias != "web" || h.HostName != "1.1.1.1" || h.IdentityFile != "~/.ssh/k" {
		t.Fatalf("%+v", h)
	}
}

func TestEditKeepsInlineComments(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, inlineCommented)
	hosts, _ := ListHosts()
	h := hosts[0]
	h.User = "deploy"
	if err := UpsertHost(h); err != nil {
		t.Fatal(err)
	}
	want := inlineCommented + "    User deploy\n"
	if got := readConfig(t, path); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, err := Apply(OpRename("web", "web2")); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t, path); !strings.HasPrefix(got, "Host web2 # prod\n") {
		t.Fatalf("rename must keep the Host line's comment:\n%s", got)
	}
}

func TestAliasWithCommentIsNeverWritten(t *testing.T) {
	path := setHome(t)
	if err := UpsertHost(HostEntry{Alias: "db # old name", HostName: "2.2.2.2", Canonical: "x # y"}); err != nil {
		t.Fatal(err)
	}
	got := readConfig(t, path)
	if !strings.Contains(got, "Host db\n") || !strings.Contains(got, "# stool:canonical x\n") {
		t.Fatalf("names must be written without the comment:\n%s", got)
	}
}

// What older stool versions left behind: a derived block whose name, as
// ssh reads it, is the same as the hand-written block it was derived from.
const brokenDerived = `Host x # timeweb
HostName 9.9.9.9
User root

# >>> stool managed >>>
Host x # timeweb-acme
    # stool:canonical x # timeweb
    HostName 9.9.9.9
    User root
# <<< stool managed <<<
`

func TestDerivedAndHandWrittenNamesakesAreTargetedApart(t *testing.T) {
	path := setHome(t)
	writeConfig(t, path, brokenDerived)
	hosts, _ := ListHosts()
	if len(hosts) != 2 || hosts[0].Alias != "x" || hosts[1].Alias != "x" || hosts[1].Canonical != "x" || hosts[0].Canonical != "" {
		t.Fatalf("%+v", hosts)
	}

	derived := hosts[1]
	derived.User = "admin"
	if err := UpsertHost(derived); err != nil {
		t.Fatal(err)
	}
	got := readConfig(t, path)
	if !strings.HasPrefix(got, "Host x # timeweb\nHostName 9.9.9.9\nUser root\n") {
		t.Fatalf("editing the derived block touched the hand-written one:\n%s", got)
	}
	if !strings.Contains(got, "    User admin\n# <<< stool managed") {
		t.Fatalf("derived block not edited:\n%s", got)
	}

	if _, err := Apply(OpDeleteEntry(hosts[1])); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t, path); !strings.HasPrefix(got, "Host x # timeweb\n") || strings.Contains(got, "stool:canonical") {
		t.Fatalf("deleting the derived block must leave the hand-written one:\n%s", got)
	}
}
