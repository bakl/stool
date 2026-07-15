package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
)

func writeTempTool(t *testing.T, body string) tools.Tool {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "x.sh")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return tools.Tool{Name: "x", Path: path}
}

func TestBuildToolUnitsRemoteNeedsHost(t *testing.T) {
	tool := writeTempTool(t, "echo {{domain}}\n")
	tool.Target = tools.TargetRemote
	tool.Scope = tools.ScopeSingle

	// Domain with neither ssh host nor IP → no ssh target → must error,
	// never silently run locally.
	m := Model{toolTargets: []*store.Domain{{Host: "a.com"}}}
	if _, err := m.buildToolUnits(tool); err == nil {
		t.Fatal("expected error for remote tool with no ssh target, got nil")
	}
}

func TestBuildToolUnitsRemoteUsesRawIP(t *testing.T) {
	tool := writeTempTool(t, `host="{{host}}" d="{{domain}}"`)
	tool.Target = tools.TargetRemote
	tool.Scope = tools.ScopeSingle

	m := Model{toolTargets: []*store.Domain{{Host: "a.com", IP: "1.2.3.4"}}}
	units, err := m.buildToolUnits(tool)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 {
		t.Fatalf("expected 1 unit, got %d", len(units))
	}
	if units[0].Host != "root@1.2.3.4" {
		t.Fatalf("host = %q, want root@1.2.3.4", units[0].Host)
	}
	if !strings.Contains(units[0].Script, `host="root@1.2.3.4"`) || !strings.Contains(units[0].Script, `d="a.com"`) {
		t.Fatalf("placeholders not substituted: %q", units[0].Script)
	}
}

func TestBuildToolUnitsMultiGroupsByHost(t *testing.T) {
	tool := writeTempTool(t, `run "{{domains}}" on "{{host}}"`)
	tool.Target = tools.TargetRemote
	tool.Scope = tools.ScopeMulti

	// Five domains across two ssh hosts (plus a third host with one).
	m := Model{toolTargets: []*store.Domain{
		{Host: "a.com", SSHHostName: "hostA"},
		{Host: "b.com", SSHHostName: "hostB"},
		{Host: "c.com", SSHHostName: "hostA"},
		{Host: "d.com", SSHHostName: "hostB"},
		{Host: "e.com", SSHHostName: "hostC"},
	}}
	units, err := m.buildToolUnits(tool)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 3 {
		t.Fatalf("expected one unit per host (3), got %d", len(units))
	}

	byHost := map[string]string{} // host -> script
	for _, u := range units {
		byHost[u.Host] = u.Script
	}
	// hostA gets exactly its own domains (a.com, c.com), in order.
	if got := byHost["hostA"]; got != `run "a.com c.com" on "hostA"` {
		t.Errorf("hostA unit wrong: %q", got)
	}
	if got := byHost["hostB"]; got != `run "b.com d.com" on "hostB"` {
		t.Errorf("hostB unit wrong: %q", got)
	}
	if got := byHost["hostC"]; got != `run "e.com" on "hostC"` {
		t.Errorf("hostC unit wrong: %q", got)
	}
}

func TestBuildToolUnitsLocalRunsHeadless(t *testing.T) {
	tool := writeTempTool(t, "echo hi\n")
	tool.Target = tools.TargetLocal
	tool.Scope = tools.ScopeSingle
	// Local tool with a host-less domain must NOT error.
	m := Model{toolTargets: []*store.Domain{{Host: "a.com"}}}
	units, err := m.buildToolUnits(tool)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 || units[0].Host != "" {
		t.Fatalf("local unit should have empty host, got %+v", units)
	}
}

func TestRepointSSHAlias(t *testing.T) {
	m := &Model{store: &store.Store{Projects: []store.Project{{
		Name: "p",
		Domains: []store.Domain{
			{Host: "a.com", SSHHostName: "old"},
			{Host: "b.com", SSHOverride: "old"},
			{Host: "c.com", SSHHostName: "other"},
		},
	}}}}
	// store.Save writes to ~/.config; point HOME at a temp dir so the test
	// doesn't touch the real file.
	t.Setenv("HOME", t.TempDir())
	m.repointSSHAlias("old", "new")

	ds := m.store.Projects[0].Domains
	if ds[0].SSHHostName != "new" {
		t.Errorf("auto-match not repointed: %q", ds[0].SSHHostName)
	}
	if ds[1].SSHOverride != "new" {
		t.Errorf("override not repointed: %q", ds[1].SSHOverride)
	}
	if ds[2].SSHHostName != "other" {
		t.Errorf("unrelated alias changed: %q", ds[2].SSHHostName)
	}
}

func TestRebuildCardItemsResetLinkOnlyWhenPinned(t *testing.T) {
	m := &Model{}
	m.cardDomain = &store.Domain{Host: "a.com", IP: "1.2.3.4", SSHHostName: "h"}
	m.rebuildCardItems()
	if contains(m.cardItems, "Reset SSH link") {
		t.Error("Reset SSH link should be hidden without an override")
	}

	m.cardDomain = &store.Domain{Host: "a.com", IP: "1.2.3.4", SSHOverride: "pinned"}
	m.cardChoice = 0
	m.rebuildCardItems()
	if !contains(m.cardItems, "Reset SSH link") {
		t.Error("Reset SSH link should appear when override is set")
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
