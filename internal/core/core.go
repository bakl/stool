// Package core holds stool's domain/host operations shared by the TUI and
// the CLI, so both keep the same invariants: links store CANONICAL host
// names, password flags belong to the machine (VaultKey) rather than the
// domain, every user-visible mutation stamps the domain (Touch) for the
// sync merge, and host edits are recorded into synced projects.
//
// Functions mutate the store in memory; callers save. Functions that need
// ~/.ssh/config take the parsed hosts, so callers control freshness.
package core

import (
	"fmt"
	"strings"
	"time"

	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/probe"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/sshlaunch"
	"github.com/bakl/stool/internal/store"
)

// NormalizeHost canonicalizes user-typed domain names: DNS is
// case-insensitive and a trailing dot is the same name, so "A.com." and
// "a.com" must not become two entries.
func NormalizeHost(h string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
}

// AddDomain adds host (normalized) to p, stamped. Returns the domain and
// whether it was created (false when it already existed).
func AddDomain(p *store.Project, host string) (*store.Domain, bool) {
	host = NormalizeHost(host)
	if d := p.FindDomain(host); d != nil {
		return d, false
	}
	d := p.AddDomain(store.Domain{Host: host})
	d.Touch()
	return d, true
}

// HostByAlias finds a parsed host block by its local alias.
func HostByAlias(hosts []sshconfig.HostEntry, alias string) (sshconfig.HostEntry, bool) {
	for _, h := range hosts {
		if h.Alias == alias {
			return h, true
		}
	}
	return sshconfig.HostEntry{}, false
}

// LocalSSHAlias maps a stored (canonical) host name to the block that
// answers for it on this machine within project p: the derived block wins
// when the project syncs this host (its own definition, not the same-named
// hand-written one) or when nothing else answers to the name.
func LocalSSHAlias(p *store.Project, hosts []sshconfig.HostEntry, alias string) string {
	if alias == "" {
		return ""
	}
	syncedHere := p != nil && p.FindHost(alias) != nil
	var direct, derived *sshconfig.HostEntry
	for i := range hosts {
		h := &hosts[i]
		if h.Alias == alias {
			direct = h
		}
		if h.Canonical == alias {
			derived = h
		}
	}
	if derived != nil && (syncedHere || direct == nil) {
		return derived.Alias
	}
	return alias
}

// SSHCommand is the argv of an interactive ssh session to d: through this
// machine's block for its linked host, otherwise user@ip (user defaults to
// root). Forced password auth adds the flags that make ssh ask for one.
// Nil when there is neither a link nor an IP.
func SSHCommand(p *store.Project, hosts []sshconfig.HostEntry, d *store.Domain) []string {
	return SSHCommandAuth(p, hosts, d, d.SSHPasswordAuth)
}

// SSHCommandAuth is SSHCommand with the password-auth decision given (the
// machine's state rather than the domain's own flag).
func SSHCommandAuth(p *store.Project, hosts []sshconfig.HostEntry, d *store.Domain, passwordAuth bool) []string {
	host := LocalSSHAlias(p, hosts, d.EffectiveSSHHost())
	if host == "" && d.IP == "" {
		return nil
	}
	user := d.SSHUser
	if user == "" {
		user = "root"
	}
	return sshlaunch.Command(host, user, d.IP, passwordAuth).Args
}

// NormalizeSSHLink collapses a manual override that equals what
// auto-matching would pick anyway into a plain auto-match, keeping the
// EffectiveSSHHost (and VaultKey) identical while making the state honest
// (otherwise the card shows "manual override" with a reset that appears to
// do nothing). Returns true if it changed anything.
func NormalizeSSHLink(d *store.Domain) bool {
	if d.SSHOverride == "" {
		return false
	}
	if alias, _ := sshconfig.MatchByIPOrName(d.IP, d.Host); alias == d.SSHOverride {
		d.SSHHostName = alias
		d.SSHOverride = ""
		// Stamp it: an unstamped rewrite ties in the sync merge and
		// ping-pongs between machines forever.
		d.Touch()
		return true
	}
	return false
}

// EquivalentVaultKeys lists every vault key that identifies the same
// machine as d's current target: its own VaultKey plus, for a linked host,
// the raw IP the host points at — a password saved under the bare IP and
// one saved after an alias was created for that same IP belong to the same
// machine.
func EquivalentVaultKeys(hosts []sshconfig.HostEntry, d *store.Domain) []string {
	keys := []string{d.VaultKey()}
	if alias := d.EffectiveSSHHost(); alias != "" {
		if h, ok := HostByAlias(hosts, alias); ok && h.HostName != "" {
			keys = append(keys, "ip:"+h.HostName)
		}
	}
	return keys
}

// ResyncDomainAuthState recomputes a domain's password-auth flags after its
// effective ssh target (and thus VaultKey) changed — linked, unlinked, or
// re-pointed. oldKey is the domain's VaultKey from BEFORE the change.
//
// The flags belong to the *machine*, not the domain: the domain adopts the
// state of any sibling domain whose key identifies the same machine (see
// EquivalentVaultKeys), and keeps its own state when its old key still
// identifies the new target (e.g. an ssh host was just created for the very
// IP the password was saved under). Anything else clears — a password saved
// for one machine must never show as "saved" for an unrelated one.
func ResyncDomainAuthState(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain, oldKey string) {
	keyList := EquivalentVaultKeys(hosts, d)
	keys := keySet(keyList)

	// The new target's machine-local state (an ssh host set up for password
	// auth before any domain linked to it).
	auth, saved := store.LoadHostAuth().State(keyList)
	// Own state carries over only if the old target is the same machine.
	if keys[oldKey] {
		auth = auth || d.SSHPasswordAuth
		saved = saved || d.SSHPasswordSaved
	}
	for pi := range s.Projects {
		for di := range s.Projects[pi].Domains {
			o := &s.Projects[pi].Domains[di]
			if o == d || !keys[o.VaultKey()] {
				continue
			}
			if o.SSHPasswordAuth {
				auth = true
			}
			if o.SSHPasswordSaved {
				saved = true
			}
		}
	}
	if d.SSHPasswordAuth != auth || d.SSHPasswordSaved != saved {
		d.SSHPasswordAuth = auth
		d.SSHPasswordSaved = saved
		d.Touch()
	}
}

// RematchSSHHosts re-reads ~/.ssh/config and refreshes p's automatic links:
// redundant overrides collapse, auto-matches whose block is gone are
// dropped, unlinked domains with an IP get matched. Returns the parsed
// hosts and whether p changed.
func RematchSSHHosts(s *store.Store, p *store.Project) ([]sshconfig.HostEntry, bool, error) {
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return nil, false, err
	}
	aliasSet := map[string]bool{}
	for _, h := range hosts {
		aliasSet[h.Alias] = true
		if h.Canonical != "" {
			// A derived block answers to its canonical name too.
			aliasSet[h.Canonical] = true
		}
	}
	// Canonical names of SYNCED hosts are legitimate links even without a
	// local block (host sync disabled here, or apply not run yet) — clearing
	// them would unlink the domain and push that destruction to every
	// machine.
	for i := range p.Hosts {
		aliasSet[p.Hosts[i].Alias] = true
	}

	changed := false
	for i := range p.Domains {
		d := &p.Domains[i]
		if NormalizeSSHLink(d) {
			changed = true
		}
		// Drop a stale auto-match whose alias no longer exists in the config
		// (manual SSHOverride is the user's explicit choice — leave it).
		if d.SSHHostName != "" && !aliasSet[d.SSHHostName] {
			oldKey := d.VaultKey()
			d.SSHHostName = ""
			d.Touch()
			ResyncDomainAuthState(s, hosts, d, oldKey)
			changed = true
		}
		if d.EffectiveSSHHost() != "" || d.IP == "" {
			continue
		}
		if alias, _ := sshconfig.MatchByIPOrName(d.IP, d.Host); alias != "" {
			oldKey := d.VaultKey()
			d.SSHHostName = alias
			d.Touch()
			ResyncDomainAuthState(s, hosts, d, oldKey)
			changed = true
		}
	}
	return hosts, changed, nil
}

// ApplyResolve records a fresh DNS answer for d and refreshes its automatic
// ssh link (a manual pin is left alone).
func ApplyResolve(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain, ip string) {
	oldKey := d.VaultKey() // before the IP/link updates below
	if d.IP != ip {
		d.IP = ip
		d.Touch()
	}
	NormalizeSSHLink(d)
	if !d.Pinned() {
		alias, _ := sshconfig.MatchByIPOrName(d.IP, d.Host)
		if alias != d.SSHHostName {
			d.SSHHostName = alias
			d.Touch()
			// The effective target (VaultKey) just changed — re-derive the
			// password-auth flags so they reflect the new target.
			ResyncDomainAuthState(s, hosts, d, oldKey)
		}
	}
}

// ApplyTLS records a TLS check result on d. Probe results travel in their
// own merge group (LastChecked), so this deliberately doesn't Touch.
func ApplyTLS(d *store.Domain, res probe.TLSResult) {
	valid := res.Valid
	d.TLSValid = &valid
	if !res.Expiry.IsZero() {
		exp := res.Expiry
		d.TLSExpiry = &exp
	}
	d.LastChecked = time.Now()
}

// LinkDomain pins d to the ssh host answering to alias (a local alias or a
// canonical name). A derived synced block links under its CANONICAL name —
// a machine-local derived alias must never leak into the synced domain
// data. sshconfig.ErrHostNotFound when no block answers to alias.
func LinkDomain(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain, alias string) error {
	var picked *sshconfig.HostEntry
	for i := range hosts {
		if hosts[i].Alias == alias {
			picked = &hosts[i]
			break
		}
	}
	if picked == nil {
		for i := range hosts {
			if hosts[i].Canonical == alias {
				picked = &hosts[i]
				break
			}
		}
	}
	if picked == nil {
		return fmt.Errorf("%w: %s", sshconfig.ErrHostNotFound, alias)
	}
	target := picked.Alias
	if picked.Canonical != "" {
		target = picked.Canonical
	}
	oldKey := d.VaultKey()
	d.SSHOverride = target
	d.Touch()
	ResyncDomainAuthState(s, hosts, d, oldKey)
	return nil
}

// ResetLink drops d's manual pin; the automatic match (if any) applies
// again.
func ResetLink(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain) {
	if d.SSHOverride == "" {
		return
	}
	oldKey := d.VaultKey()
	d.SSHOverride = ""
	d.Touch()
	ResyncDomainAuthState(s, hosts, d, oldKey)
}

// RepointSSHAlias updates every domain (across all projects) that linked to
// oldAlias — via auto-match (SSHHostName) or manual override (SSHOverride) —
// to newAlias, so a host rename doesn't silently orphan those links.
func RepointSSHAlias(s *store.Store, oldAlias, newAlias string) {
	for pi := range s.Projects {
		for di := range s.Projects[pi].Domains {
			d := &s.Projects[pi].Domains[di]
			if d.SSHHostName == oldAlias {
				d.SSHHostName = newAlias
				d.Touch()
			}
			if d.SSHOverride == oldAlias {
				d.SSHOverride = newAlias
				d.Touch()
			}
		}
	}
}

// HostWrite is the outcome of a host edit: the ~/.ssh/config diff, whether
// it was written, and the re-parsed hosts afterwards (nil on a dry run).
type HostWrite struct {
	Diff     string
	Applied  bool
	Hosts    []sshconfig.HostEntry
	Unlinked []string // DeleteHost: ids ("project/host") of unlinked domains
}

// SaveHost writes a host block, the way stool's host form does: editing
// is the alias being edited ("" for a new host; a different alias renames
// it in place and repoints every linked domain). The edit is recorded into
// synced projects, and unlinked domains of autoLink whose IP or name equals
// the HostName get linked. With dryRun only the diff is computed.
func SaveHost(s *store.Store, entry sshconfig.HostEntry, editing string, autoLink []*store.Project, dryRun bool) (HostWrite, error) {
	ops := []sshconfig.Op{sshconfig.OpUpsert(entry)}
	rename := editing != "" && editing != entry.Alias
	if rename {
		ops = append([]sshconfig.Op{sshconfig.OpRename(editing, entry.Alias)}, ops...)
	}
	if dryRun {
		diff, err := sshconfig.Preview(ops...)
		return HostWrite{Diff: diff}, err
	}
	diff, err := sshconfig.Apply(ops...)
	if err != nil {
		return HostWrite{}, err
	}
	res := HostWrite{Diff: diff, Applied: true}
	if rename {
		RepointSSHAlias(s, editing, entry.Alias)
	}
	if res.Hosts, err = sshconfig.ListHosts(); err != nil {
		return res, err
	}

	// A deliberate edit through stool is authoritative for synced projects
	// — record it into their host definitions (Collect won't pick up
	// external-block edits by itself, by design).
	gitsync.RecordHostEdit(s, entry)

	for _, p := range autoLink {
		for i := range p.Domains {
			d := &p.Domains[i]
			if (d.IP == entry.HostName || d.Host == entry.HostName) && d.SSHHostName == "" {
				oldKey := d.VaultKey()
				d.SSHHostName = entry.Alias
				d.Touch()
				ResyncDomainAuthState(s, res.Hosts, d, oldKey)
			}
		}
	}
	return res, nil
}

// DeleteHost removes a host block and unhooks every domain (in every
// project — the ssh config is global) that still routes through it;
// otherwise their ssh sessions die with "Could not resolve hostname".
// Their password flags are re-derived for the target they fall back to
// (usually their raw IP).
func DeleteHost(s *store.Store, alias string, dryRun bool) (HostWrite, error) {
	if dryRun {
		diff, err := sshconfig.Preview(sshconfig.OpDelete(alias))
		return HostWrite{Diff: diff}, err
	}
	diff, err := sshconfig.Apply(sshconfig.OpDelete(alias))
	if err != nil {
		return HostWrite{}, err
	}
	res := HostWrite{Diff: diff, Applied: true}
	if res.Hosts, err = sshconfig.ListHosts(); err != nil {
		return res, err
	}
	for pi := range s.Projects {
		p := &s.Projects[pi]
		for di := range p.Domains {
			d := &p.Domains[di]
			oldKey := d.VaultKey()
			changed := false
			if d.SSHHostName == alias {
				d.SSHHostName = ""
				changed = true
			}
			if d.SSHOverride == alias {
				d.SSHOverride = ""
				changed = true
			}
			if changed {
				d.Touch()
				ResyncDomainAuthState(s, res.Hosts, d, oldKey)
				res.Unlinked = append(res.Unlinked, p.Name+"/"+d.Host)
			}
		}
	}
	return res, nil
}
