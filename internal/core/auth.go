package core

import (
	"strings"

	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

// Password-auth state belongs to the MACHINE an ssh target reaches, named
// by vault keys ("host:<name>", "ip:<address>"). Two places carry it:
//
//   - domains: their SSHPasswordAuth/SSHPasswordSaved flags (data.json,
//     synced with the project);
//   - store.HostAuth (hostauth.json, machine-local): the same flags for an
//     ssh host on its own, with or without domains.
//
// A machine's state is the OR of both over its keys. Writes go to both, so
// the TUI (which reads domain flags) and the CLI agree.

// HostVaultKey is the vault key a host block's password is saved under:
// its canonical name for a derived block (what domains store), else its
// alias.
func HostVaultKey(h sshconfig.HostEntry) string {
	if h.Canonical != "" {
		return "host:" + h.Canonical
	}
	return "host:" + h.Alias
}

// HostKeys are the vault keys identifying a host block's machine: its
// alias, its canonical name (derived blocks) and the address it points at
// — the same set EquivalentVaultKeys yields for a domain linked to it.
func HostKeys(h sshconfig.HostEntry) []string {
	keys := []string{"host:" + h.Alias}
	if h.Canonical != "" && h.Canonical != h.Alias {
		keys = append(keys, "host:"+h.Canonical)
	}
	if h.HostName != "" {
		keys = append(keys, "ip:"+h.HostName)
	}
	return keys
}

// KeysForVaultKey expands one vault key to its machine's keys: a host key
// of an existing block gets that block's HostKeys.
func KeysForVaultKey(hosts []sshconfig.HostEntry, key string) []string {
	if name, ok := strings.CutPrefix(key, "host:"); ok {
		for _, h := range hosts {
			if h.Alias == name || h.Canonical == name {
				return HostKeys(h)
			}
		}
	}
	return []string{key}
}

func keySet(keys []string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// MachineState reports whether password auth is forced and a password is
// saved for the machine named by keys.
func MachineState(s *store.Store, keys []string) (auth, saved bool) {
	return MachineStateWith(s, store.LoadHostAuth(), keys)
}

// MachineStateWith is MachineState with hostauth.json already loaded (for
// callers asking about many machines at once).
func MachineStateWith(s *store.Store, ha store.HostAuth, keys []string) (auth, saved bool) {
	auth, saved = ha.State(keys)
	if s == nil {
		return auth, saved
	}
	in := keySet(keys)
	for pi := range s.Projects {
		for _, d := range s.Projects[pi].Domains {
			if in[d.VaultKey()] {
				auth = auth || d.SSHPasswordAuth
				saved = saved || d.SSHPasswordSaved
			}
		}
	}
	return auth, saved
}

// setMachineFlag writes one flag for the machine named by keys: on every
// domain reaching it (stamped) and in hostauth.json — set on primary, or
// cleared from every entry of the machine.
func setMachineFlag(s *store.Store, keys []string, primary string, on bool,
	field func(*store.Domain) *bool, entry func(*store.MachineAuth) *bool) error {
	in := keySet(keys)
	for pi := range s.Projects {
		for di := range s.Projects[pi].Domains {
			d := &s.Projects[pi].Domains[di]
			if f := field(d); in[d.VaultKey()] && *f != on {
				*f = on
				d.Touch()
			}
		}
	}
	return store.UpdateHostAuth(func(h store.HostAuth) {
		if on {
			a := h[primary]
			*entry(&a) = true
			h.Set(primary, a)
			return
		}
		for _, k := range keys {
			if a, ok := h[k]; ok {
				*entry(&a) = false
				h.Set(k, a)
			}
		}
	})
}

// SetMachineAuth forces (or stops forcing) password auth for the machine.
func SetMachineAuth(s *store.Store, keys []string, primary string, on bool) error {
	return setMachineFlag(s, keys, primary, on,
		func(d *store.Domain) *bool { return &d.SSHPasswordAuth },
		func(a *store.MachineAuth) *bool { return &a.PasswordAuth })
}

// SetMachineSaved records whether the vault holds a password for the
// machine. Clearing it also drops recorded legacy vault keys (the vault
// copies under them are gone too).
func SetMachineSaved(s *store.Store, keys []string, primary string, saved bool) error {
	if err := setMachineFlag(s, keys, primary, saved,
		func(d *store.Domain) *bool { return &d.SSHPasswordSaved },
		func(a *store.MachineAuth) *bool { return &a.PasswordSaved }); err != nil {
		return err
	}
	if saved {
		return nil // a password may still live only under an old key
	}
	return DropLegacyKeys(keys)
}

// DropLegacyKeys forgets the old vault keys recorded for the machine — call
// it once the vault copies under them were deleted.
func DropLegacyKeys(keys []string) error {
	return store.UpdateHostAuth(func(h store.HostAuth) {
		for _, k := range keys {
			if a, ok := h[k]; ok && len(a.VaultKeys) > 0 {
				a.VaultKeys = nil
				h.Set(k, a)
			}
		}
	})
}

// VaultLookupKeys are the vault keys to try, in order, for a password of
// the machine named by keys: its own keys, then old names it was saved
// under before a rename.
func VaultLookupKeys(keys []string) []string {
	out := append([]string{}, keys...)
	seen := keySet(keys)
	for _, k := range store.LoadHostAuth().LegacyKeys(keys) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// RenameMachineAuth moves a renamed host's machine-local state from its old
// vault key to the new one. The vault entry can't move without the master
// password, so the old key is remembered for lookups (VaultLookupKeys)
// until the next vault write for the machine.
func RenameMachineAuth(oldKey, newKey string) error {
	if oldKey == newKey {
		return nil
	}
	return store.UpdateHostAuth(func(h store.HostAuth) {
		a, ok := h[oldKey]
		if !ok {
			return
		}
		delete(h, oldKey)
		n := h[newKey]
		n.PasswordAuth = n.PasswordAuth || a.PasswordAuth
		n.PasswordSaved = n.PasswordSaved || a.PasswordSaved
		n.VaultKeys = append(n.VaultKeys, a.VaultKeys...)
		if a.PasswordSaved {
			n.VaultKeys = append(n.VaultKeys, oldKey)
		}
		h.Set(newKey, n)
	})
}

// RecordLegacyVaultKey notes that the machine now named newKey may have its
// password saved under oldKey (a rename of a host whose state lives on its
// domains rather than in hostauth.json).
func RecordLegacyVaultKey(oldKey, newKey string) error {
	if oldKey == newKey {
		return nil
	}
	return store.UpdateHostAuth(func(h store.HostAuth) {
		a := h[newKey]
		for _, k := range a.VaultKeys {
			if k == oldKey {
				return
			}
		}
		a.VaultKeys = append(a.VaultKeys, oldKey)
		h.Set(newKey, a)
	})
}

// ForgetMachineAuth drops the machine-local entries for keys (a deleted
// host). Domains keep their own flags; DeleteHost re-derives those.
func ForgetMachineAuth(keys []string) error {
	return store.UpdateHostAuth(func(h store.HostAuth) {
		for _, k := range keys {
			delete(h, k)
		}
	})
}
