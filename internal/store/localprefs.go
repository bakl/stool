package store

import (
	"github.com/bakl/stool/internal/atomicfile"

	"encoding/json"
	"os"
	"path/filepath"
)

// LocalPrefs are MACHINE-LOCAL settings that must never travel through any
// sync channel — each machine decides for itself. Stored in local.json in
// the config dir, which the global sync repo gitignores.
//
// Currently: per-project "sync ssh hosts too, or only domains". The
// importer of a shared project chooses whether stool may touch this
// machine's ~/.ssh/config for it.
type LocalPrefs struct {
	// HostSyncOff holds project names whose HOST sync is disabled here
	// (absence = enabled, the default).
	HostSyncOff map[string]bool `json:"hostSyncOff,omitempty"`
}

func prefsPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "local.json"), nil
}

// LoadPrefs reads the machine-local preferences; a missing or unreadable
// file yields defaults (everything enabled).
func LoadPrefs() *LocalPrefs {
	p := &LocalPrefs{HostSyncOff: map[string]bool{}}
	path, err := prefsPath()
	if err != nil {
		return p
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return p
	}
	_ = json.Unmarshal(data, p)
	if p.HostSyncOff == nil {
		p.HostSyncOff = map[string]bool{}
	}
	return p
}

func (p *LocalPrefs) Save() error {
	path, err := prefsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o644, 0o755)
}

// HostSyncEnabled reports whether host definitions sync for the project on
// THIS machine (default true).
func (p *LocalPrefs) HostSyncEnabled(project string) bool {
	return !p.HostSyncOff[project]
}

// SetHostSync flips the per-project host sync for this machine.
func (p *LocalPrefs) SetHostSync(project string, enabled bool) {
	if enabled {
		delete(p.HostSyncOff, project)
	} else {
		p.HostSyncOff[project] = true
	}
}
