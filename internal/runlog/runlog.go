// Package runlog records a history of tool runs (what tool, on which
// targets, when) so they can be reviewed and repeated. Stored as JSON at
// ~/.config/stool/runlog.json, capped to the most recent entries.
package runlog

import (
	"github.com/bakl/stool/internal/cfgdir"

	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const maxEntries = 100

// Entry is one recorded tool run.
type Entry struct {
	Time         time.Time `json:"time"`
	Project      string    `json:"project"`
	Tool         string    `json:"tool"`
	Domains      []string  `json:"domains,omitempty"`      // domain hosts the run targeted
	HostOverride string    `json:"hostOverride,omitempty"` // ssh target if launched by host
}

func path() (string, error) {
	base, err := cfgdir.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "runlog.json"), nil
}

// Load returns recorded runs, most recent first.
func Load() []Entry {
	p, err := path()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var entries []Entry
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	return entries
}

// Append records a run at the front of the log (most recent first), capping
// the total to the newest maxEntries.
func Append(e Entry) {
	e.Time = time.Now()
	entries := append([]Entry{e}, Load()...)
	if len(entries) > maxEntries {
		entries = entries[:maxEntries]
	}
	p, err := path()
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(p, data, 0o644)
}
