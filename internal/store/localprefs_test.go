package store

import "testing"

func TestLocalPrefsRoundtripAndDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Default: host sync is ON for any project.
	p := LoadPrefs()
	if !p.HostSyncEnabled("Web") {
		t.Fatal("host sync must default to enabled")
	}

	// Disable → persists across loads; other projects unaffected.
	p.SetHostSync("Web", false)
	if err := p.Save(); err != nil {
		t.Fatal(err)
	}
	p2 := LoadPrefs()
	if p2.HostSyncEnabled("Web") {
		t.Fatal("disabled host sync must persist")
	}
	if !p2.HostSyncEnabled("Other") {
		t.Fatal("other projects must stay enabled")
	}

	// Re-enable cleans the entry up.
	p2.SetHostSync("Web", true)
	if err := p2.Save(); err != nil {
		t.Fatal(err)
	}
	if !LoadPrefs().HostSyncEnabled("Web") {
		t.Fatal("re-enabling must persist")
	}
}
