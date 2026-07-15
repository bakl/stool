package ui

import (
	"testing"

	"github.com/charmbracelet/bubbles/textinput"

	"github.com/bakl/stool/internal/runlog"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

func rowsSummary(rows []domainRow) (headers []string, domains []string) {
	for _, r := range rows {
		if r.isHeader {
			headers = append(headers, r.header)
		} else {
			domains = append(domains, r.domain.Host)
		}
	}
	return
}

func TestRebuildRowsFilterDropsEmptyGroups(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // whois cache lookup must not touch real files
	m := &Model{
		filter: textinput.New(),
		curProject: &store.Project{Name: "p", Domains: []store.Domain{
			{Host: "alpha.com", IP: "1.1.1.1", SSHHostName: "hostA"},
			{Host: "beta.com", IP: "2.2.2.2", SSHHostName: "hostB"},
			{Host: "loose.com"},
		}},
	}

	m.rebuildRows()
	headers, domains := rowsSummary(m.rows)
	if len(domains) != 3 {
		t.Fatalf("no filter: want 3 domains, got %v", domains)
	}
	if len(headers) != 3 { // hostA, hostB, "no ssh host"
		t.Fatalf("want 3 group headers, got %v", headers)
	}

	m.filter.SetValue("alpha")
	m.rebuildRows()
	headers, domains = rowsSummary(m.rows)
	if len(domains) != 1 || domains[0] != "alpha.com" {
		t.Fatalf("filter alpha: got %v", domains)
	}
	// Only hostA's group header may remain — no empty groups.
	if len(headers) != 1 {
		t.Fatalf("empty groups must disappear, got headers %v", headers)
	}

	// Filter also matches the ssh host alias, not just the domain name.
	m.filter.SetValue("hostb")
	m.rebuildRows()
	_, domains = rowsSummary(m.rows)
	if len(domains) != 1 || domains[0] != "beta.com" {
		t.Fatalf("filter by ssh host: got %v", domains)
	}

	m.clearFilter()
	m.rebuildRows()
	if _, domains = rowsSummary(m.rows); len(domains) != 3 {
		t.Fatalf("clearing filter must restore all rows, got %v", domains)
	}
}

func TestRebuildSSHRowsFilter(t *testing.T) {
	m := &Model{
		filter: textinput.New(),
		sshHosts: []sshconfig.HostEntry{
			{Alias: "prod", HostName: "1.1.1.1"},
			{Alias: "staging", HostName: "2.2.2.2"},
		},
		curProject: &store.Project{Name: "p", Domains: []store.Domain{
			{Host: "a.com", SSHHostName: "prod"},
			{Host: "raw.com", IP: "9.9.9.9"}, // no alias → raw group
		}},
	}

	m.rebuildSSHRows()
	var headers int
	for _, r := range m.sshRows {
		if r.isHeader {
			headers++
		}
	}
	if headers != 3 { // used by p / other / no ssh alias
		t.Fatalf("want 3 groups, got %d (%+v)", headers, m.sshRows)
	}

	// Filter that matches only the raw IP row: host groups must vanish,
	// including their headers.
	m.filter.SetValue("9.9.9.9")
	m.rebuildSSHRows()
	var rawRows, hostRows int
	for _, r := range m.sshRows {
		if r.isHeader {
			continue
		}
		if r.host == nil {
			rawRows++
		} else {
			hostRows++
		}
	}
	if rawRows != 1 || hostRows != 0 {
		t.Fatalf("want only the raw row, got raw=%d host=%d", rawRows, hostRows)
	}

	// Filter by a domain attached to an alias keeps that alias visible.
	m.filter.SetValue("a.com")
	m.rebuildSSHRows()
	found := false
	for _, r := range m.sshRows {
		if !r.isHeader && r.host != nil && r.host.Alias == "prod" {
			found = true
		}
	}
	if !found {
		t.Fatal("filtering by attached domain must keep its host visible")
	}
}

func TestRepeatRunMissingTool(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // empty tools dir

	m := Model{filter: textinput.New(), store: &store.Store{}}
	res, _ := m.repeatRun(runlog.Entry{Tool: "gone", Domains: []string{"a.com"}})
	rm := res.(Model)
	if rm.screen != screenRunToolPicker {
		t.Errorf("must return to the picker, got screen %v", rm.screen)
	}
	if rm.toolRunErr == "" {
		t.Error("must surface a 'tool no longer exists' error")
	}
}
