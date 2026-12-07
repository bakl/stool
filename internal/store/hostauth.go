package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"github.com/bakl/stool/internal/atomicfile"
	"github.com/bakl/stool/internal/lockfile"
)

// MachineAuth is THIS machine's password-auth state for one ssh target,
// keyed by vault key (see Domain.VaultKey): what a domain carries in its
// SSHPasswordAuth/SSHPasswordSaved flags, stored independently of any
// domain so an ssh host with no domains linked can have it too.
type MachineAuth struct {
	// PasswordAuth forces password authentication on connect.
	PasswordAuth bool `json:"passwordAuth,omitempty"`
	// PasswordSaved notes that the vault holds a password for the target.
	PasswordSaved bool `json:"passwordSaved,omitempty"`
	// VaultKeys are other vault keys the password may still sit under — a
	// host renamed without the master password keeps its vault entry under
	// the old name until the next vault write.
	VaultKeys []string `json:"vaultKeys,omitempty"`
}

func (a MachineAuth) empty() bool {
	return !a.PasswordAuth && !a.PasswordSaved && len(a.VaultKeys) == 0
}

// HostAuth is the machine-local password-auth state of ssh targets
// (hostauth.json in the config dir). It never syncs: the ssh hosts it
// describes live in this machine's ~/.ssh/config; domains keep carrying
// their own (synced) flags.
type HostAuth map[string]MachineAuth

func hostAuthPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hostauth.json"), nil
}

// LoadHostAuth reads hostauth.json; missing or unreadable yields empty.
func LoadHostAuth() HostAuth {
	h := HostAuth{}
	path, err := hostAuthPath()
	if err != nil {
		return h
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return h
	}
	_ = json.Unmarshal(data, &h)
	if h == nil {
		h = HostAuth{}
	}
	return h
}

// UpdateHostAuth applies fn to the current hostauth.json under its own
// lock and saves the result — a read-modify-write that can't lose another
// process's update.
func UpdateHostAuth(fn func(HostAuth)) error {
	release, err := lockfile.Acquire("hostauth", LockTimeout)
	if err != nil {
		return err
	}
	defer release()
	h := LoadHostAuth()
	fn(h)
	path, err := hostAuthPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o644, 0o755)
}

// Set stores a for key, dropping the entry when it carries nothing.
func (h HostAuth) Set(key string, a MachineAuth) {
	if a.empty() {
		delete(h, key)
		return
	}
	h[key] = a
}

// State ORs the flags of every entry among keys.
func (h HostAuth) State(keys []string) (auth, saved bool) {
	for _, k := range keys {
		a := h[k]
		auth = auth || a.PasswordAuth
		saved = saved || a.PasswordSaved
	}
	return auth, saved
}

// LegacyKeys lists the extra vault keys recorded on the entries for keys.
func (h HostAuth) LegacyKeys(keys []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range keys {
		for _, l := range h[k].VaultKeys {
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	sort.Strings(out)
	return out
}
