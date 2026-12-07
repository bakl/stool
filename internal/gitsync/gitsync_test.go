package gitsync

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newHome points HOME at a fresh temp dir with a config dir and the given
// data.json content.
func newHome(t *testing.T, data string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, ".config", "stool")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	if data != "" {
		if err := os.WriteFile(filepath.Join(cfg, "data.json"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func readData(t *testing.T, home string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".config", "stool", "data.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTwoMachineSyncViaBareRemote(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	// The shared "remote": a local bare repo — same mechanics as GitHub,
	// no network needed.
	bare := filepath.Join(t.TempDir(), "remote.git")
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("bare init: %v %s", err, out)
	}

	// -- Machine A: has data, adds the remote, pushes. --
	homeA := newHome(t, `{"projects":[{"name":"p","domains":[]}]}`)
	if err := SetRemote(bare); err != nil {
		t.Fatal(err)
	}
	hasData, _, err := RemoteHasData()
	if err != nil {
		t.Fatal(err)
	}
	if hasData {
		t.Fatal("fresh bare remote must report no data")
	}
	if _, err := Sync(); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	st := GetStatus()
	if !st.Initialized || st.Remote != bare || st.Dirty != 0 {
		t.Fatalf("status after sync: %+v", st)
	}

	// -- Machine B: empty, joins the same remote, adopts its data. --
	newHome(t, "")
	if err := SetRemote(bare); err != nil {
		t.Fatal(err)
	}
	hasData, branch, err := RemoteHasData()
	if err != nil {
		t.Fatal(err)
	}
	if !hasData || branch == "" {
		t.Fatalf("remote must report existing data, got %v %q", hasData, branch)
	}
	if err := AdoptRemote(branch); err != nil {
		t.Fatal(err)
	}
	homeB := os.Getenv("HOME")
	if got := readData(t, homeB); got != `{"projects":[{"name":"p","domains":[]}]}` {
		t.Fatalf("machine B did not adopt remote data: %q", got)
	}

	// -- B edits and syncs; A pulls the change on startup. --
	v2 := `{"projects":[{"name":"p2","domains":[]}]}`
	if err := os.WriteFile(filepath.Join(homeB, ".config", "stool", "data.json"), []byte(v2), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(); err != nil {
		t.Fatalf("sync from B: %v", err)
	}

	t.Setenv("HOME", homeA)
	if note := StartupPull(); note != "" {
		t.Fatalf("startup pull on A: %s", note)
	}
	if got := readData(t, homeA); got != v2 {
		t.Fatalf("machine A did not receive B's change: %q", got)
	}
}

func TestSyncWithoutRemoteCommitsLocally(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	newHome(t, `{"projects":[]}`)
	summary, err := Sync()
	if err != nil {
		t.Fatal(err)
	}
	if summary == "" {
		t.Fatal("expected a summary")
	}
	st := GetStatus()
	if !st.Initialized || st.Dirty != 0 || st.LastCommit == "" {
		t.Fatalf("local commit missing: %+v", st)
	}
	// Local-only artifacts must be ignored by the repo: backup archives,
	// the nested per-project sync repos and the cross-process lock files.
	home, _ := os.UserHomeDir()
	gi, err := os.ReadFile(filepath.Join(home, ".config", "stool", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"backups/", "project-sync/", ".locks/", "local.json", "hostauth.json"} {
		if !strings.Contains(string(gi), line) {
			t.Errorf(".gitignore missing %q: %q", line, gi)
		}
	}
}

func TestStartupAndQuitAreNoopsWhenUnconfigured(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	newHome(t, `{"projects":[]}`)
	// No repo at all → both must stay silent and do nothing.
	if note := StartupPull(); note != "" {
		t.Fatalf("StartupPull on plain dir: %q", note)
	}
	if note := QuitSync(); note != "" {
		t.Fatalf("QuitSync on plain dir: %q", note)
	}
	if Initialized() {
		t.Fatal("no-op paths must not create a repo")
	}
}

func TestStatusDetailsWithoutRemote(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	newHome(t, `{"projects":[]}`)
	if _, err := Sync(); err != nil {
		t.Fatal(err)
	}
	r, _ := Global()
	if when, ok := r.LastCommitAt(); !ok || time.Since(when) > time.Minute {
		t.Fatalf("last commit time: %v %v", when, ok)
	}
	if _, _, ok := r.AheadBehind(); ok {
		t.Fatal("ahead/behind must be unknown without a remote-tracking ref")
	}
	if Slug("My Project!") != "my-project" {
		t.Fatalf("slug: %q", Slug("My Project!"))
	}
}

// A repo created by an older stool has an older .gitignore: entries added
// since (hostauth.json) must still keep machine-local files out of the
// history on the next sync.
func TestSyncUpgradesAnOldGitignore(t *testing.T) {
	if !Available() {
		t.Skip("git not installed")
	}
	newHome(t, `{"projects":[]}`)
	if _, err := Sync(); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config", "stool")
	old := "backups/\nproject-sync/\nlocal.json\n.locks/\n.*.stool-*\n"
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hostauth.json"), []byte(`{"host:x":{"passwordAuth":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Sync(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", dir, "ls-files", "hostauth.json").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatal("hostauth.json (machine-local) was committed to the sync repo")
	}
}
