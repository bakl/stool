package cli

import (
	"encoding/json"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/probe"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/whois"
)

const (
	defaultProbeTimeout = 15 * time.Second
	defaultSyncTimeout  = 60 * time.Second
	probeParallel       = 8
)

// mutate runs fn on freshly loaded data under the data lock and saves when
// anything changed — one read-modify-write cycle that can't interleave
// with the TUI's or another CLI's.
func mutate(fn func(s *store.Store) error) (*store.Store, error) {
	release, err := store.Lock(lockTimeout)
	if err != nil {
		return nil, err
	}
	defer release()
	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	before := fingerprint(s)
	if err := fn(s); err != nil {
		return nil, err
	}
	if fingerprint(s) != before {
		if err := s.Save(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func fingerprint(s *store.Store) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func findProject(s *store.Store, name string) (*store.Project, error) {
	if p := s.FindProject(name); p != nil {
		return p, nil
	}
	return nil, errf("not_found", "project %q not found", name)
}

func findDomain(s *store.Store, project, host string) (*store.Project, *store.Domain, error) {
	p, err := findProject(s, project)
	if err != nil {
		return nil, nil, err
	}
	host = core.NormalizeHost(host)
	if d := p.FindDomain(host); d != nil {
		return p, d, nil
	}
	return nil, nil, errf("not_found", "domain %q not found in project %q", host, project)
}

// domainResult re-reads the ssh hosts and renders one domain.
func domainResult(s *store.Store, project, host string) (domainDTO, error) {
	p, d, err := findDomain(s, project, host)
	if err != nil {
		return domainDTO{}, err
	}
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return domainDTO{}, err
	}
	return newDomainDTO(s, p, hosts, d), nil
}

// ---- read-only ----

func cmdVersion(*args) (any, error) {
	v := "(devel)"
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
		v = bi.Main.Version
	}
	return map[string]any{"version": v, "schema": Schema}, nil
}

func cmdHelp(*args) (any, error) {
	var names []string
	for _, c := range commands {
		names = append(names, strings.TrimSpace(c.name+" "+c.usage))
	}
	return map[string]any{"commands": names}, nil
}

func cmdProjectsList(*args) (any, error) {
	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	prefs := store.LoadPrefs()
	out := []projectDTO{}
	for i := range s.Projects {
		out = append(out, newProjectDTO(&s.Projects[i], prefs))
	}
	return map[string]any{"projects": out}, nil
}

func cmdDomainsList(a *args) (any, error) {
	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return nil, err
	}
	only, filtered := a.value("project")
	if filtered {
		if _, err := findProject(s, only); err != nil {
			return nil, err
		}
	}
	out := []domainDTO{}
	for pi := range s.Projects {
		p := &s.Projects[pi]
		if filtered && p.Name != only {
			continue
		}
		for di := range p.Domains {
			out = append(out, newDomainDTO(s, p, hosts, &p.Domains[di]))
		}
	}
	return map[string]any{"domains": out}, nil
}

func cmdHostsList(*args) (any, error) {
	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return nil, err
	}
	out := []hostDTO{}
	for _, h := range hosts {
		out = append(out, newHostDTO(s, hosts, h))
	}
	return map[string]any{"hosts": out}, nil
}

// ---- domains ----

func cmdDomainAdd(a *args) (any, error) {
	project, err := a.project()
	if err != nil {
		return nil, err
	}
	timeout, err := a.duration("timeout", defaultProbeTimeout)
	if err != nil {
		return nil, err
	}
	host := core.NormalizeHost(a.pos[0])
	if host == "" {
		return nil, errf("invalid", "empty domain name")
	}
	created := false
	s, err := mutate(func(s *store.Store) error {
		p, err := findProject(s, project)
		if err != nil {
			return err
		}
		_, created = core.AddDomain(p, host)
		return nil
	})
	if err != nil {
		return nil, err
	}
	var probeErr *string
	if !a.bools["no-probe"] {
		var errs map[string]string
		if s, errs, err = probeAndApply(project, []string{host}, timeout); err != nil {
			return nil, err
		}
		if msg, ok := errs[host]; ok {
			probeErr = &msg
		}
	}
	d, err := domainResult(s, project, host)
	if err != nil {
		return nil, err
	}
	return map[string]any{"domain": d, "created": created, "probe_error": probeErr}, nil
}

func cmdDomainRm(a *args) (any, error) {
	project, err := a.project()
	if err != nil {
		return nil, err
	}
	_, err = mutate(func(s *store.Store) error {
		p, d, err := findDomain(s, project, a.pos[0])
		if err != nil {
			return err
		}
		p.RemoveDomain(d.Host)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"removed": true}, nil
}

// editDomain applies fn to one domain under the lock and returns it.
func editDomain(a *args, fn func(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain) error) (any, error) {
	project, err := a.project()
	if err != nil {
		return nil, err
	}
	host := core.NormalizeHost(a.pos[0])
	s, err := mutate(func(s *store.Store) error {
		_, d, err := findDomain(s, project, host)
		if err != nil {
			return err
		}
		hosts, err := sshconfig.ListHosts()
		if err != nil {
			return err
		}
		return fn(s, hosts, d)
	})
	if err != nil {
		return nil, err
	}
	d, err := domainResult(s, project, host)
	if err != nil {
		return nil, err
	}
	return map[string]any{"domain": d}, nil
}

func cmdDomainComment(a *args) (any, error) {
	text := strings.TrimSpace(strings.Join(a.pos[1:], " "))
	return editDomain(a, func(_ *store.Store, _ []sshconfig.HostEntry, d *store.Domain) error {
		if d.Comment != text {
			d.Comment = text
			d.Touch()
		}
		return nil
	})
}

func cmdDomainUser(a *args) (any, error) {
	user := ""
	if len(a.pos) > 1 {
		user = strings.TrimSpace(a.pos[1])
	}
	return editDomain(a, func(_ *store.Store, _ []sshconfig.HostEntry, d *store.Domain) error {
		if d.SSHUser != user {
			d.SSHUser = user
			d.Touch()
		}
		return nil
	})
}

func cmdDomainLink(a *args) (any, error) {
	alias := a.pos[1]
	return editDomain(a, func(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain) error {
		for _, h := range hosts {
			if (h.Alias == alias || h.Canonical == alias) && isPattern(h.Alias) {
				return errf("invalid", "%q is a pattern block, not a host", h.Alias)
			}
		}
		return core.LinkDomain(s, hosts, d, alias)
	})
}

func cmdDomainUnlink(a *args) (any, error) {
	return editDomain(a, func(s *store.Store, hosts []sshconfig.HostEntry, d *store.Domain) error {
		core.ResetLink(s, hosts, d)
		return nil
	})
}

func cmdDomainProbe(a *args) (any, error) {
	project, err := a.project()
	if err != nil {
		return nil, err
	}
	timeout, err := a.duration("timeout", defaultProbeTimeout)
	if err != nil {
		return nil, err
	}
	if a.bools["all"] == (len(a.pos) > 0) {
		return nil, errf("usage", "give domain names or --all")
	}
	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	p, err := findProject(s, project)
	if err != nil {
		return nil, err
	}
	var targets []string
	if a.bools["all"] {
		for _, d := range p.Domains {
			targets = append(targets, d.Host)
		}
	} else {
		for _, h := range a.pos {
			h = core.NormalizeHost(h)
			if p.FindDomain(h) == nil {
				return nil, errf("not_found", "domain %q not found in project %q", h, project)
			}
			targets = append(targets, h)
		}
	}

	s, errs, err := probeAndApply(project, targets, timeout)
	if err != nil {
		return nil, err
	}
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return nil, err
	}
	out := []domainDTO{}
	errList := []map[string]string{}
	if p = s.FindProject(project); p != nil {
		for _, h := range targets {
			if d := p.FindDomain(h); d != nil {
				out = append(out, newDomainDTO(s, p, hosts, d))
			}
			if msg, ok := errs[h]; ok {
				errList = append(errList, map[string]string{"id": domainID(project, h), "message": msg})
			}
		}
	}
	return map[string]any{"domains": out, "errors": errList}, nil
}

type probeOutcome struct {
	host    string
	ip      string
	tls     probe.TLSResult
	tlsDone bool
	err     string
}

// probeAndApply probes the domains concurrently WITHOUT holding the data
// lock (it is network work), then applies the results in one locked
// read-modify-write. Domains that failed or timed out are reported in the
// returned map (host → message); their partial results still apply.
func probeAndApply(project string, hostsToProbe []string, timeout time.Duration) (*store.Store, map[string]string, error) {
	results := make(chan probeOutcome, len(hostsToProbe))
	sem := make(chan struct{}, probeParallel)
	var wg sync.WaitGroup
	for _, h := range hostsToProbe {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out := probeOutcome{host: h}
			res := probe.Resolve(h)
			switch {
			case res.Err != nil:
				out.err = "resolve: " + res.Err.Error()
			case res.IP == "":
				out.err = "resolve: no address"
			default:
				out.ip = res.IP
				out.tls = probe.CheckTLS(h)
				out.tlsDone = true
				if out.tls.Err != nil {
					out.err = "tls: " + out.tls.Err.Error()
				}
				_, _ = whois.Lookup(res.IP) // cached for the provider field
			}
			results <- out
		}(h)
	}

	errs := map[string]string{}
	outcomes := map[string]probeOutcome{}
	deadline := time.After(timeout)
collect:
	for range hostsToProbe {
		select {
		case o := <-results:
			outcomes[o.host] = o
			if o.err != "" {
				errs[o.host] = o.err
			}
		case <-deadline:
			break collect
		}
	}
	for _, h := range hostsToProbe {
		if _, ok := outcomes[h]; !ok {
			errs[h] = "timeout"
		}
	}

	s, err := mutate(func(s *store.Store) error {
		p, err := findProject(s, project)
		if err != nil {
			return err
		}
		hosts, err := sshconfig.ListHosts()
		if err != nil {
			return err
		}
		for _, o := range outcomes {
			d := p.FindDomain(o.host)
			if d == nil || o.ip == "" {
				continue // removed meanwhile, or nothing resolved
			}
			core.ApplyResolve(s, hosts, d, o.ip)
			if o.tlsDone {
				core.ApplyTLS(d, o.tls)
			}
		}
		return nil
	})
	return s, errs, err
}

// ---- ssh hosts ----

func cmdHostUpsert(a *args) (any, error) {
	alias, ok := a.value("alias")
	alias = strings.TrimSpace(alias)
	if !ok || alias == "" {
		return nil, errf("usage", "--alias is required")
	}
	if strings.ContainsAny(alias, " \t") {
		return nil, errf("invalid", "alias %q must be a single word", alias)
	}
	renameFrom, rename := a.value("rename-from")
	editing := alias
	if rename {
		editing = strings.TrimSpace(renameFrom)
	}

	existing, err := sshconfig.FindByAlias(editing)
	if err != nil {
		return nil, err
	}
	var entry sshconfig.HostEntry
	switch {
	case existing != nil:
		entry = *existing
	case rename:
		return nil, errf("not_found", "ssh host %q not found", editing)
	default:
		editing = "" // a new host
	}
	if rename && editing != alias {
		if taken, _ := sshconfig.FindByAlias(alias); taken != nil {
			return nil, errf("exists", "ssh host %q already exists", alias)
		}
	}
	entry.Alias = alias
	for flag, field := range map[string]*string{
		"hostname": &entry.HostName, "user": &entry.User, "port": &entry.Port,
		"identity": &entry.IdentityFile, "comment": &entry.Comment,
	} {
		if v, ok := a.value(flag); ok {
			*field = strings.TrimSpace(v)
		}
	}
	if entry.HostName == "" {
		return nil, errf("invalid", "HostName is required (--hostname)")
	}
	if entry.Port != "" {
		if _, err := strconv.Atoi(entry.Port); err != nil {
			return nil, errf("invalid", "port must be a number, got %q", entry.Port)
		}
	}

	linkProject, linkHost := "", ""
	if v, ok := a.value("link-domain"); ok {
		i := strings.LastIndex(v, "/")
		if i <= 0 || i == len(v)-1 {
			return nil, errf("usage", "--link-domain takes <project>/<host>")
		}
		linkProject, linkHost = v[:i], core.NormalizeHost(v[i+1:])
	}

	if a.bools["dry-run"] {
		if linkProject != "" {
			s, err := store.Load()
			if err != nil {
				return nil, err
			}
			if _, _, err := findDomain(s, linkProject, linkHost); err != nil {
				return nil, err
			}
		}
		res, err := core.SaveHost(nil, entry, editing, nil, true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"applied": false, "diff": res.Diff, "host": nil}, nil
	}

	var res core.HostWrite
	s, err := mutate(func(s *store.Store) error {
		var linkTo *store.Domain
		if linkProject != "" {
			_, d, err := findDomain(s, linkProject, linkHost)
			if err != nil {
				return err
			}
			linkTo = d
		}
		all := make([]*store.Project, len(s.Projects))
		for i := range s.Projects {
			all[i] = &s.Projects[i]
		}
		// A rename moves this machine's password-auth state to the new
		// name (core.RenameMachineAuth).
		var oldKey string
		var oldSaved bool
		if rename && existing != nil {
			oldKey = core.HostVaultKey(*existing)
			_, oldSaved = core.MachineState(s, core.HostKeys(*existing))
		}
		var err error
		if res, err = core.SaveHost(s, entry, editing, all, false); err != nil {
			return err
		}
		if h, ok := core.HostByAlias(res.Hosts, alias); ok && oldKey != "" {
			newKey := core.HostVaultKey(h)
			if err := core.RenameMachineAuth(oldKey, newKey); err != nil {
				return err
			}
			if oldSaved {
				// The vault entry stays under the old name until the next
				// vault write; lookups follow it.
				if err := core.RecordLegacyVaultKey(oldKey, newKey); err != nil {
					return err
				}
			}
		}
		if linkTo != nil {
			oldKey := linkTo.VaultKey()
			linkTo.SSHHostName = alias
			linkTo.Touch()
			core.ResyncDomainAuthState(s, res.Hosts, linkTo, oldKey)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var host any
	if h, ok := core.HostByAlias(res.Hosts, alias); ok {
		host = newHostDTO(s, res.Hosts, h)
	}
	return map[string]any{"applied": true, "diff": res.Diff, "host": host}, nil
}

func cmdHostRm(a *args) (any, error) {
	alias := a.pos[0]
	existing, err := sshconfig.FindByAlias(alias)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, errf("not_found", "ssh host %q not found", alias)
	}
	if a.bools["dry-run"] {
		res, err := core.DeleteHost(nil, alias, true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"applied": false, "diff": res.Diff, "unlinked": []string{}}, nil
	}
	var res core.HostWrite
	if _, err := mutate(func(s *store.Store) error {
		var err error
		if res, err = core.DeleteHost(s, alias, false); err != nil {
			return err
		}
		// The block is gone: so is this machine's state for its name (a new
		// block taking the name later is another machine). Linked domains
		// were re-derived by DeleteHost.
		return core.ForgetMachineAuth([]string{"host:" + alias, core.HostVaultKey(*existing)})
	}); err != nil {
		return nil, err
	}
	unlinked := res.Unlinked
	if unlinked == nil {
		unlinked = []string{}
	}
	return map[string]any{"applied": true, "diff": res.Diff, "unlinked": unlinked}, nil
}

// ---- sync ----

func cmdSync(a *args) (any, error) {
	if !gitsync.Available() {
		return nil, errf("git_unavailable", "git is not installed (not found on PATH)")
	}
	timeout, err := a.duration("timeout", defaultSyncTimeout)
	if err != nil {
		return nil, err
	}
	only, single := a.value("project")

	// Snapshot under the lock; the network part runs without it.
	release, err := store.Lock(lockTimeout)
	if err != nil {
		return nil, err
	}
	base, err := store.Load()
	release()
	if err != nil {
		return nil, err
	}
	if single {
		p, err := findProject(base, only)
		if err != nil {
			return nil, err
		}
		if p.SyncRemote == "" {
			return nil, errf("invalid", "project %q has no sync remote", only)
		}
	}

	type outcome struct {
		data map[string]any
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		data, err := runSync(base, only, single)
		done <- outcome{data, err}
	}()
	select {
	case o := <-done:
		return o.data, o.err
	case <-time.After(timeout):
		return nil, errf("timeout", "sync did not finish within %s", timeout)
	}
}

func runSync(base *store.Store, only string, single bool) (map[string]any, error) {
	work := copyStore(base)
	var filter func(string) bool
	if single {
		filter = func(name string) bool { return name == only }
	}
	_, notes, failed := gitsync.SyncProjectsMatching(work, filter)
	if single && len(failed) > 0 {
		return nil, errf("sync_failed", "%s", strings.Join(notes, "; "))
	}

	// Fold the sync results into data.json as it is NOW (the TUI or another
	// command may have written meanwhile), with the snapshot as the base.
	baseFP := map[string]string{}
	for i := range base.Projects {
		baseFP[base.Projects[i].Name] = core.ProjectFingerprint(&base.Projects[i])
	}
	changed := false
	if _, err := mutate(func(s *store.Store) error {
		changed = core.MergeStores(baseFP, s, work)
		return nil
	}); err != nil {
		return nil, err
	}

	var summary *string
	if !single {
		sum, err := gitsync.Sync()
		if err != nil {
			return nil, errf("sync_failed", "%v", err)
		}
		summary = &sum
	}
	if notes == nil {
		notes = []string{}
	}
	return map[string]any{"changed": changed, "notes": notes, "summary": summary}, nil
}

func copyStore(s *store.Store) *store.Store {
	var c store.Store
	_ = json.Unmarshal([]byte(fingerprint(s)), &c)
	return &c
}

func cmdSyncStatus(*args) (any, error) {
	st := gitsync.GetStatus()
	global := map[string]any{
		"git_installed": st.GitInstalled, "initialized": st.Initialized,
		"remote": str(st.Remote), "branch": str(st.Branch), "dirty": st.Dirty,
		"last_commit_at": nil, "ahead": nil, "behind": nil,
	}
	if r, err := gitsync.Global(); err == nil {
		repoDetails(r, global)
	}

	s, err := store.Load()
	if err != nil {
		return nil, err
	}
	projects := []map[string]any{}
	for i := range s.Projects {
		p := &s.Projects[i]
		if p.SyncRemote == "" {
			continue
		}
		row := map[string]any{"project": p.Name, "remote": p.SyncRemote, "initialized": false,
			"dirty": 0, "last_commit_at": nil, "ahead": nil, "behind": nil}
		if r, err := gitsync.ProjectRepo(p.Name); err == nil {
			pst := r.Status()
			row["initialized"], row["dirty"] = pst.Initialized, pst.Dirty
			repoDetails(r, row)
		}
		projects = append(projects, row)
	}
	sort.SliceStable(projects, func(i, j int) bool { return projects[i]["project"].(string) < projects[j]["project"].(string) })
	return map[string]any{"global": global, "projects": projects}, nil
}

func repoDetails(r gitsync.Repo, into map[string]any) {
	if when, ok := r.LastCommitAt(); ok {
		into["last_commit_at"] = when
	}
	if ahead, behind, ok := r.AheadBehind(); ok {
		into["ahead"], into["behind"] = ahead, behind
	}
}
