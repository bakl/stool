package runlog

import "testing"

func TestAppendLoadOrder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Append(Entry{Tool: "first", Project: "p", Domains: []string{"a.com"}})
	Append(Entry{Tool: "second", Project: "p", HostOverride: "h1"})

	got := Load()
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(got))
	}
	if got[0].Tool != "second" {
		t.Errorf("most recent should be first, got %q", got[0].Tool)
	}
	if got[0].Time.IsZero() {
		t.Errorf("Append should stamp the time")
	}
	if got[1].Tool != "first" || got[1].Domains[0] != "a.com" {
		t.Errorf("second entry wrong: %+v", got[1])
	}
}
