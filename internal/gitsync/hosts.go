package gitsync

// Host sync: exporting the ssh host definitions a project's domains link to
// (CollectProjectHosts, before every sync) and applying the synced
// definitions to the local ~/.ssh/config (ApplySyncedHosts, after every
// fold). The safety contract:
//
//   - hand-written config blocks are never modified or deleted; when a
//     synced host's canonical name collides with one, the definition is
//     materialized under a derived alias ("<canonical>-<project-slug>")
//     carrying a "# stool:canonical" marker that maps it back;
//   - IdentityFile is machine-local: never exported, and preserved when a
//     synced update rewrites a managed block;
//   - deletions remove MANAGED blocks only, and only when no domain of any
//     project still resolves to the host.

import (
	"fmt"
	"sort"
	"time"

	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

// sameHostDef reports whether a synced definition already matches a local
// block (the synced fields only — IdentityFile is machine-local).
func sameHostDef(h store.SyncedHost, e sshconfig.HostEntry) bool {
	return h.HostName == e.HostName && h.User == e.User && h.Port == e.Port && h.Comment == e.Comment
}

// CollectProjectHosts refreshes p.Hosts from the local ~/.ssh/config: one
// entry per alias referenced by the project's domains, published under the
// CANONICAL name (a locally derived block exports as its canonical).
// UpdatedAt is restamped only when the definition actually changed —
// otherwise idle machines would ping-pong stamps forever. Hosts no domain
// references anymore drop out of the list, which travels as a deletion.
func CollectProjectHosts(p *store.Project) {
	referenced := map[string]bool{}
	for i := range p.Domains {
		if alias := p.Domains[i].EffectiveSSHHost(); alias != "" {
			referenced[alias] = true
		}
	}

	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return // unreadable config — keep the current export untouched
	}
	byAlias := map[string]*sshconfig.HostEntry{}
	byCanonical := map[string]*sshconfig.HostEntry{}
	for i := range hosts {
		h := &hosts[i]
		byAlias[h.Alias] = h
		if h.Canonical != "" {
			byCanonical[h.Canonical] = h
		}
	}

	aliases := make([]string, 0, len(referenced))
	for a := range referenced {
		aliases = append(aliases, a)
	}
	sort.Strings(aliases) // deterministic project.json

	var out []store.SyncedHost
	for _, alias := range aliases {
		// A derived local block (canonical marker) is THE project's config
		// for this host on this machine — it wins over a same-named
		// hand-written block.
		entry := byCanonical[alias]
		if entry == nil {
			entry = byAlias[alias]
		}
		prev := p.FindHost(alias)
		if entry == nil {
			// Not materialized locally (e.g. apply hasn't run here yet):
			// keep the synced definition as-is rather than dropping it.
			if prev != nil {
				out = append(out, *prev)
			}
			continue
		}
		// POISONING GUARD: an EXTERNAL (hand-written) block that differs
		// from an existing synced definition is indistinguishable from an
		// unrelated local namesake — exporting it would overwrite the
		// shared definition with a stranger's config and push that to every
		// machine. Only stool-owned blocks (managed/derived) carry silent
		// local edits into the sync; deliberate edits of external blocks
		// flow through RecordHostEdit (stool's own host form).
		if prev != nil && entry.Canonical == "" && !entry.Managed && !sameHostDef(*prev, *entry) {
			out = append(out, *prev)
			continue
		}
		h := store.SyncedHost{
			Alias:    alias,
			HostName: entry.HostName,
			User:     entry.User,
			Port:     entry.Port,
			Comment:  entry.Comment,
		}
		if prev != nil && sameHostDef(*prev, *entry) {
			h.UpdatedAt = prev.UpdatedAt // unchanged — keep the stamp
		} else {
			h.UpdatedAt = time.Now()
		}
		out = append(out, h)
	}
	p.Hosts = out
}

// RecordHostEdit pushes a DELIBERATE host edit (made through stool's own
// host form) into every project that syncs this host, stamping it fresh.
// This is the authoritative path for edits to hand-written blocks, which
// CollectProjectHosts refuses to pick up silently (see the poisoning guard).
// Returns whether anything changed (caller saves the store).
func RecordHostEdit(s *store.Store, e sshconfig.HostEntry) bool {
	canonical := e.Canonical
	if canonical == "" {
		canonical = e.Alias
	}
	changed := false
	for pi := range s.Projects {
		h := s.Projects[pi].FindHost(canonical)
		if h == nil {
			continue
		}
		if sameHostDef(*h, e) {
			continue
		}
		h.HostName, h.User, h.Port, h.Comment = e.HostName, e.User, e.Port, e.Comment
		h.UpdatedAt = time.Now()
		changed = true
	}
	return changed
}

// deriveHostAlias picks a free local alias for a synced host whose canonical
// name is taken: "<canonical>-<project-slug>", suffixed -2, -3… on further
// collisions. Deterministic, so both reading and writing sides agree.
func deriveHostAlias(canonical, projectName string, taken map[string]bool) string {
	base := canonical + "-" + slugify(projectName)
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken[cand] {
			return cand
		}
	}
}

// hostReferencedAnywhere reports whether any domain of any project resolves
// to the alias, or any project still syncs a host under that name — the
// deletion guard.
func hostReferencedAnywhere(s *store.Store, alias string) bool {
	for pi := range s.Projects {
		p := &s.Projects[pi]
		for di := range p.Domains {
			if p.Domains[di].EffectiveSSHHost() == alias {
				return true
			}
		}
		if p.FindHost(alias) != nil {
			return true
		}
	}
	return false
}

// ApplySyncedHosts materializes p.Hosts into the local ~/.ssh/config and
// processes deletions (removed = canonical aliases that just left p.Hosts).
// Returns human-readable notes about collisions/errors for the UI and
// sync.log; an empty slice means everything applied cleanly.
func ApplySyncedHosts(s *store.Store, p *store.Project, removed []string) []string {
	var notes []string

	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return []string{"reading ~/.ssh/config: " + err.Error()}
	}
	byAlias := map[string]*sshconfig.HostEntry{}
	byCanonical := map[string]*sshconfig.HostEntry{}
	taken := map[string]bool{}
	named := map[string]int{} // blocks per alias
	for i := range hosts {
		h := &hosts[i]
		named[h.Alias]++
		if h.Canonical == "" || byAlias[h.Alias] == nil {
			byAlias[h.Alias] = h // a plain block wins a shared name
		}
		taken[h.Alias] = true
		if h.Canonical != "" {
			byCanonical[h.Canonical] = h
		}
	}

	upsert := func(e sshconfig.HostEntry) {
		if err := sshconfig.UpsertHost(e); err != nil {
			notes = append(notes, fmt.Sprintf("host %s: %v", e.Alias, err))
		}
	}

	for _, h := range p.Hosts {
		// 0. A derived block that ssh can't tell from another block (older
		// versions named it after an inline comment: "Host x # t-acme" is
		// just "x") → re-create it under a real derived name.
		if der := byCanonical[h.Alias]; der != nil && (der.Alias == h.Alias || named[der.Alias] > 1) {
			e := *der // keeps the local IdentityFile
			e.Alias = deriveHostAlias(h.Alias, p.Name, taken)
			taken[e.Alias] = true
			e.HostName, e.User, e.Port, e.Comment = h.HostName, h.User, h.Port, h.Comment
			if _, err := sshconfig.Apply(sshconfig.OpDeleteEntry(*der), sshconfig.OpUpsert(e)); err != nil {
				notes = append(notes, fmt.Sprintf("host %s: %v", h.Alias, err))
				continue
			}
			named[der.Alias]--
			notes = append(notes, fmt.Sprintf(
				"host %q: derived block had no name of its own — re-created as %q", h.Alias, e.Alias))
			continue
		}
		// 1. A derived block already maps this canonical name → update it.
		if der := byCanonical[h.Alias]; der != nil {
			if !sameHostDef(h, *der) {
				e := *der // keeps Alias, Canonical and the local IdentityFile
				e.HostName, e.User, e.Port, e.Comment = h.HostName, h.User, h.Port, h.Comment
				upsert(e)
			}
			continue
		}
		local := byAlias[h.Alias]
		switch {
		case local == nil:
			// 2. Free name → create under the canonical alias (UpsertHost
			// appends new aliases to the managed section).
			upsert(sshconfig.HostEntry{
				Alias: h.Alias, HostName: h.HostName, User: h.User, Port: h.Port, Comment: h.Comment,
			})
		case local.Managed:
			// 3. Our own managed block → update in place, keeping the
			// machine-local IdentityFile.
			if !sameHostDef(h, *local) {
				e := *local
				e.HostName, e.User, e.Port, e.Comment = h.HostName, h.User, h.Port, h.Comment
				upsert(e)
			}
		default:
			// 4. Hand-written block owns the name → NEVER touch it;
			// materialize the synced definition under a derived alias with
			// the canonical marker.
			derived := deriveHostAlias(h.Alias, p.Name, taken)
			taken[derived] = true
			upsert(sshconfig.HostEntry{
				Alias: derived, Canonical: h.Alias,
				HostName: h.HostName, User: h.User, Port: h.Port, Comment: h.Comment,
			})
			notes = append(notes, fmt.Sprintf(
				"host %q: name taken by a local block — created %q instead", h.Alias, derived))
		}
	}

	// Deletions: managed blocks only, and only when truly unreferenced.
	for _, alias := range removed {
		if hostReferencedAnywhere(s, alias) {
			continue
		}
		block := byCanonical[alias]
		if block == nil {
			block = byAlias[alias]
		}
		if block == nil || !block.Managed {
			continue // unknown or hand-written — never delete
		}
		if _, err := sshconfig.Apply(sshconfig.OpDeleteEntry(*block)); err != nil {
			notes = append(notes, fmt.Sprintf("removing host %s: %v", block.Alias, err))
		}
	}
	return notes
}
