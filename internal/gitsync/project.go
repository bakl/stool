package gitsync

// Level-2 sync: one project in its own repo. The repo lives at
// ~/.config/stool/project-sync/<slug>/ (gitignored by the global repo) and
// holds a single project.json — an export of the project from data.json.
// Sync = export current state → commit → pull --rebase → push → import the
// merged file back. The remote URL is stored on the project itself
// (store.Project.SyncRemote), which the GLOBAL sync carries between
// machines, so a second machine only needs the global remote to pick up
// every project-level one too.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bakl/stool/internal/store"
)

const projectFile = "project.json"

// slugify turns a project name into a safe directory name.
// Slug is the file-system name of a project (its sync repo directory and
// the suffix of derived host aliases).
func Slug(name string) string { return slugify(name) }

func slugify(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "project"
	}
	return s
}

// ProjectRepo is the per-project repo for the given project name.
func ProjectRepo(name string) (Repo, error) {
	dir, err := configDir()
	if err != nil {
		return Repo{}, err
	}
	return Repo{Dir: filepath.Join(dir, "project-sync", slugify(name))}, nil
}

// ensureProjectRepo prepares the repo and its remote from p.SyncRemote.
// The caller must hold the repo lock.
func ensureProjectRepo(p *store.Project) (Repo, error) {
	if p.SyncRemote == "" {
		return Repo{}, fmt.Errorf("project %q has no sync remote", p.Name)
	}
	r, err := ProjectRepo(p.Name)
	if err != nil {
		return Repo{}, err
	}
	if err := r.ensure(); err != nil {
		return Repo{}, err
	}
	if r.Remote() != p.SyncRemote {
		if err := r.setRemote(p.SyncRemote); err != nil {
			return Repo{}, err
		}
	}
	return r, nil
}

func writeProjectFile(r Repo, p *store.Project) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.Dir, projectFile), append(data, '\n'), 0o644)
}

func readProjectFile(r Repo) (*store.Project, error) {
	data, err := os.ReadFile(filepath.Join(r.Dir, projectFile))
	if err != nil {
		return nil, err
	}
	var p store.Project
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", projectFile, err)
	}
	// Machines on older versions may still push names with inline comments.
	p.NormalizeHostRefs()
	return &p, nil
}

// ProjectRemoteHasData prepares the project repo (from p.SyncRemote) and
// reports whether the remote already contains project history.
func ProjectRemoteHasData(p *store.Project) (bool, string, error) {
	pr, err := ProjectRepo(p.Name)
	if err != nil {
		return false, "", err
	}
	defer lockRepo(pr.Dir)()
	r, err := ensureProjectRepo(p)
	if err != nil {
		return false, "", err
	}
	return r.RemoteHasData()
}

// AdoptProject replaces local project data with the remote branch and
// returns the parsed project — the "second machine / join existing project"
// path. The caller merges it into the store.
func AdoptProject(name, branch string) (*store.Project, error) {
	r, err := ProjectRepo(name)
	if err != nil {
		return nil, err
	}
	defer lockRepo(r.Dir)()
	if err := r.adoptRemote(branch); err != nil {
		return nil, err
	}
	return readProjectFile(r)
}

// SyncProject exports p into its repo, syncs with the remote, and returns
// the merged project (which may include changes pulled from other
// machines). The caller is responsible for putting the result back into the
// store. p.SyncRemote is preserved on the result so a remote written by a
// machine with a different setup can't unset it.
func SyncProject(p *store.Project) (*store.Project, string, error) {
	pr, err := ProjectRepo(p.Name)
	if err != nil {
		return nil, "", err
	}
	defer lockRepo(pr.Dir)()

	r, err := ensureProjectRepo(p)
	if err != nil {
		return nil, "", err
	}

	// Bootstrap: this repo has never held the project file (fresh machine or
	// freshly configured), but the remote already has history. Exporting the
	// local — possibly stale — copy first would collide add/add with the
	// remote's project.json, so adopt the remote instead: it is the source
	// of truth when joining.
	c, cancel := timeoutCtx()
	tracked, _ := r.git(c, "ls-files", projectFile)
	cancel()
	if strings.TrimSpace(tracked) == "" {
		if has, branch, err := r.RemoteHasData(); err == nil && has {
			if err := r.adoptRemote(branch); err != nil {
				return nil, "", err
			}
			merged, err := readProjectFile(r)
			if err != nil {
				return nil, "", err
			}
			merged.SyncRemote = p.SyncRemote
			return merged, "adopted existing project data from " + p.SyncRemote, nil
		}
	}

	if err := writeProjectFile(r, p); err != nil {
		return nil, "", err
	}
	if err := r.commitAll("stool: project sync " + time.Now().Format("2006-01-02 15:04:05")); err != nil {
		return nil, "", err
	}
	// Concurrent edits from two machines conflict at the text level (both
	// touch project.json), but almost never at the DOMAIN level — resolve
	// automatically by merging domain lists instead of failing the sync.
	summary, err := r.syncWith(resolveProjectConflict)
	if err != nil {
		return nil, "", err
	}
	merged, err := readProjectFile(r)
	if err != nil {
		return nil, "", err
	}
	merged.SyncRemote = p.SyncRemote
	return merged, summary, nil
}

// resolveProjectConflict is called mid-rebase when project.json conflicts:
// stage :1 is the common ancestor, stage :2 is "ours" (the remote branch
// being rebased onto), stage :3 is "theirs" (the local commit being
// replayed). It three-way-merges the projects at the domain level, writes
// the result and stages it.
func resolveProjectConflict(r Repo) error {
	c, cancel := timeoutCtx()
	defer cancel()
	remoteRaw, err := r.git(c, "show", ":2:"+projectFile)
	if err != nil {
		return err
	}
	localRaw, err := r.git(c, "show", ":3:"+projectFile)
	if err != nil {
		return err
	}
	var remote, local store.Project
	if err := json.Unmarshal([]byte(remoteRaw), &remote); err != nil {
		return fmt.Errorf("parsing remote %s: %w", projectFile, err)
	}
	if err := json.Unmarshal([]byte(localRaw), &local); err != nil {
		return fmt.Errorf("parsing local %s: %w", projectFile, err)
	}
	// The ancestor stage is absent for add/add conflicts — degrade to union.
	var base *store.Project
	if baseRaw, err := r.git(c, "show", ":1:"+projectFile); err == nil {
		var b store.Project
		if json.Unmarshal([]byte(baseRaw), &b) == nil {
			base = &b
		}
	}
	merged := MergeProjects3(base, &local, &remote)
	if err := writeProjectFile(r, merged); err != nil {
		return err
	}
	_, err = r.git(c, "add", projectFile)
	return err
}

// MergeProjects merges two versions of a project WITHOUT a common ancestor
// (first contact): a plain union — deletions can't be told apart from
// additions, so nothing is dropped. Prefer MergeProjects3 whenever a base
// is available.
func MergeProjects(local, remote *store.Project) *store.Project {
	return MergeProjects3(nil, local, remote)
}

// MergeProjects3 is a three-way merge of a project edited concurrently on
// two machines, with base = the last state both sides agreed on:
//
//   - a domain missing from one side but present in base was DELETED there —
//     the deletion propagates (this is what a plain union gets wrong:
//     it resurrects every deleted domain);
//   - a domain absent from base is an addition — kept from either side;
//   - a domain edited on both sides → the newer Stamp() wins (tie → local).
//
// Name stays local; SyncRemote prefers local but falls back to remote.
// A nil base degrades to a union.
func MergeProjects3(base, local, remote *store.Project) *store.Project {
	out := *local
	if out.SyncRemote == "" {
		out.SyncRemote = remote.SyncRemote
	}

	inBase := map[string]bool{}
	if base != nil {
		for _, d := range base.Domains {
			inBase[d.Host] = true
		}
	}
	localBy := map[string]*store.Domain{}
	for i := range local.Domains {
		localBy[local.Domains[i].Host] = &local.Domains[i]
	}
	remoteHosts := map[string]bool{}

	var result []store.Domain
	for i := range remote.Domains {
		rd := &remote.Domains[i]
		remoteHosts[rd.Host] = true
		ld, inLocal := localBy[rd.Host]
		switch {
		case inLocal:
			result = append(result, mergeDomain(*ld, *rd))
		case inBase[rd.Host]:
			// We had it and deleted it — the deletion sticks.
		default:
			// Added remotely.
			result = append(result, *rd)
		}
	}
	for _, ld := range local.Domains {
		if remoteHosts[ld.Host] {
			continue
		}
		if inBase[ld.Host] {
			// Deleted remotely — propagate the deletion.
			continue
		}
		// Added locally.
		result = append(result, ld)
	}
	out.Domains = result
	out.Hosts = mergeHosts3(base, local, remote)
	return &out
}

// mergeHosts3 applies the same 3-way semantics to the synced ssh host
// definitions: deletions propagate via the base, additions survive from
// either side, concurrent edits resolve to the newer UpdatedAt (tie → local).
func mergeHosts3(base, local, remote *store.Project) []store.SyncedHost {
	inBase := map[string]bool{}
	if base != nil {
		for _, h := range base.Hosts {
			inBase[h.Alias] = true
		}
	}
	localBy := map[string]*store.SyncedHost{}
	for i := range local.Hosts {
		localBy[local.Hosts[i].Alias] = &local.Hosts[i]
	}
	remoteSeen := map[string]bool{}

	var result []store.SyncedHost
	for i := range remote.Hosts {
		rh := &remote.Hosts[i]
		remoteSeen[rh.Alias] = true
		lh, inLocal := localBy[rh.Alias]
		switch {
		case inLocal:
			if rh.UpdatedAt.After(lh.UpdatedAt) {
				result = append(result, *rh)
			} else {
				result = append(result, *lh)
			}
		case inBase[rh.Alias]:
			// Deleted locally — the deletion sticks.
		default:
			result = append(result, *rh)
		}
	}
	for _, lh := range local.Hosts {
		if remoteSeen[lh.Alias] || inBase[lh.Alias] {
			continue
		}
		result = append(result, lh)
	}
	return result
}

// mergeDomain merges one domain edited on both sides. USER edits (comment,
// ssh link/user, password flags — everything Touch() stamps into UpdatedAt)
// are compared by UpdatedAt; PROBE results (TLS status, LastChecked) travel
// independently by LastChecked. Comparing whole domains by a single mixed
// stamp would let a routine TLS re-check on one machine silently suppress a
// real edit made on the other. Ties go to local (the side merging now).
func mergeDomain(local, remote store.Domain) store.Domain {
	out := local
	if remote.UpdatedAt.After(local.UpdatedAt) {
		out = remote
	}
	probe := local
	if remote.LastChecked.After(local.LastChecked) {
		probe = remote
	}
	out.TLSValid = probe.TLSValid
	out.TLSExpiry = probe.TLSExpiry
	out.LastChecked = probe.LastChecked
	return out
}

// ImportProject fetches a project from a shared remote URL — the "someone
// sent me a link" path. It adopts the remote into a temporary repo, reads
// the project (its name isn't known until then), moves the repo into its
// proper project-sync/<slug> home and returns the project with SyncRemote
// configured. The caller adds it to the store.
func ImportProject(url string) (*store.Project, error) {
	base, err := configDir()
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(base, "project-sync", fmt.Sprintf(".import-%d", time.Now().UnixNano()))
	r := Repo{Dir: tmp}
	defer os.RemoveAll(tmp) // no-op after the successful rename below

	if err := r.EnsureRepo(); err != nil {
		return nil, err
	}
	if err := r.SetRemote(url); err != nil {
		return nil, err
	}
	hasData, branch, err := r.RemoteHasData()
	if err != nil {
		return nil, err
	}
	if !hasData {
		return nil, fmt.Errorf("remote %s has no project data", url)
	}
	if err := r.AdoptRemote(branch); err != nil {
		return nil, err
	}
	p, err := readProjectFile(r)
	if err != nil {
		return nil, err
	}
	p.SyncRemote = url

	dest, err := ProjectRepo(p.Name)
	if err != nil {
		return nil, err
	}
	// A leftover repo dir is derived data (the remote is the source of
	// truth) — replace it with the freshly imported one. Lock the target so
	// a background sync of an existing same-name project can't race the swap.
	unlock := lockRepo(dest.Dir)
	defer unlock()
	if err := os.RemoveAll(dest.Dir); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, dest.Dir); err != nil {
		return nil, err
	}
	return p, nil
}

// HostsRemoved lists canonical aliases present in old but gone from new —
// the host deletions a merge brought in, to be passed to ApplySyncedHosts.
func HostsRemoved(old, new []store.SyncedHost) []string {
	kept := map[string]bool{}
	for _, h := range new {
		kept[h.Alias] = true
	}
	var removed []string
	for _, h := range old {
		if !kept[h.Alias] {
			removed = append(removed, h.Alias)
		}
	}
	return removed
}

// SyncProjects syncs every project that has a SyncRemote and merges the
// results into s — used on startup and on quit. Host definitions are
// exported before each sync and applied to ~/.ssh/config after. Returns
// whether the store changed (caller saves) and human-readable notes for any
// failures — a broken remote must never block the app.
func SyncProjects(s *store.Store) (bool, []string) {
	changed, notes, _ := SyncProjectsMatching(s, nil)
	return changed, notes
}

// SyncProjectsMatching is SyncProjects limited to the projects for which
// only returns true (nil = all). It also returns the names of the projects
// whose sync failed (their failure is among the notes too).
func SyncProjectsMatching(s *store.Store, only func(name string) bool) (bool, []string, []string) {
	if !Available() {
		return false, nil, nil
	}
	prefs := store.LoadPrefs()
	changed := false
	var notes, failed []string
	for i := range s.Projects {
		p := &s.Projects[i]
		if p.SyncRemote == "" || (only != nil && !only(p.Name)) {
			continue
		}
		// Host sync is a MACHINE-LOCAL choice: disabled → neither export
		// this machine's hosts nor touch its ~/.ssh/config. The received
		// definitions still flow through p.Hosts untouched, so this machine
		// never deletes them from the remote either.
		hostSync := prefs.HostSyncEnabled(p.Name)
		if hostSync {
			CollectProjectHosts(p)
		}
		merged, _, err := SyncProject(p)
		if err != nil {
			notes = append(notes, fmt.Sprintf("project %q sync: %v", p.Name, err))
			failed = append(failed, p.Name)
			continue
		}
		removed := HostsRemoved(p.Hosts, merged.Hosts)
		before, _ := json.Marshal(p)
		after, _ := json.Marshal(merged)
		if string(before) != string(after) {
			*p = *merged
			changed = true
		}
		if hostSync {
			for _, n := range ApplySyncedHosts(s, p, removed) {
				notes = append(notes, fmt.Sprintf("project %q: %s", p.Name, n))
			}
		}
	}
	return changed, notes, failed
}
