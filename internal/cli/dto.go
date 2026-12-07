package cli

// JSON shapes of the contract (docs/cli.md). Absent values are explicit
// nulls: pointers for scalars, nil slices only where null is documented.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/sshlaunch"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/whois"
)

type projectDTO struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Slug       string  `json:"slug"`
	Domains    int     `json:"domains"`
	Hosts      int     `json:"hosts"`
	SyncRemote *string `json:"sync_remote"`
	HostSync   bool    `json:"host_sync"`
}

type providerDTO struct {
	NetName *string `json:"net_name"`
	MntBy   *string `json:"mnt_by"`
}

type tlsDTO struct {
	Valid     *bool      `json:"valid"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type sshDTO struct {
	Alias      *string `json:"alias"`
	LocalAlias *string `json:"local_alias"`
	Exists     bool    `json:"exists"`
	Pinned     bool    `json:"pinned"`
	User       *string `json:"user"`
	Target     *string `json:"target"`
}

type domainDTO struct {
	ID            string       `json:"id"`
	Project       string       `json:"project"`
	Host          string       `json:"host"`
	IP            *string      `json:"ip"`
	Provider      *providerDTO `json:"provider"`
	TLS           tlsDTO       `json:"tls"`
	LastChecked   *time.Time   `json:"last_checked"`
	Comment       *string      `json:"comment"`
	SSH           sshDTO       `json:"ssh"`
	SSHCommand    []string     `json:"ssh_command"`
	PasswordAuth  bool         `json:"password_auth"`
	PasswordSaved bool         `json:"password_saved"`
	UpdatedAt     *time.Time   `json:"updated_at"`
}

type sourceDTO struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

type linkDTO struct {
	Project string `json:"project"`
	Domain  string `json:"domain"`
	ID      string `json:"id"`
}

type hostDTO struct {
	ID                 string    `json:"id"`
	Alias              string    `json:"alias"`
	HostName           *string   `json:"host_name"`
	User               *string   `json:"user"`
	Port               *string   `json:"port"`
	IdentityFile       *string   `json:"identity_file"`
	IdentityFileExists *bool     `json:"identity_file_exists"`
	Comment            *string   `json:"comment"`
	Managed            bool      `json:"managed"`
	Canonical          *string   `json:"canonical"`
	Pattern            bool      `json:"pattern"`
	Source             sourceDTO `json:"source"`
	Linked             []linkDTO `json:"linked"`
	PasswordAuth       bool      `json:"password_auth"`
	PasswordSaved      bool      `json:"password_saved"`
	SSHCommand         []string  `json:"ssh_command"`
}

func str(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func domainID(project, host string) string { return project + "/" + host }

func newProjectDTO(p *store.Project, prefs *store.LocalPrefs) projectDTO {
	return projectDTO{
		ID: p.Name, Name: p.Name, Slug: gitsync.Slug(p.Name),
		Domains: len(p.Domains), Hosts: len(p.Hosts),
		SyncRemote: str(p.SyncRemote), HostSync: prefs.HostSyncEnabled(p.Name),
	}
}

func newDomainDTO(s *store.Store, p *store.Project, hosts []sshconfig.HostEntry, d *store.Domain) domainDTO {
	// The flags belong to the machine: the domain's own, its siblings' and
	// its ssh host's (hostauth.json).
	auth, saved := core.MachineState(s, core.EquivalentVaultKeys(hosts, d))
	out := domainDTO{
		ID: domainID(p.Name, d.Host), Project: p.Name, Host: d.Host,
		IP: str(d.IP), LastChecked: timePtr(d.LastChecked), Comment: str(d.Comment),
		PasswordAuth: auth, PasswordSaved: saved,
		UpdatedAt:  timePtr(d.UpdatedAt),
		SSHCommand: core.SSHCommandAuth(p, hosts, d, auth),
	}
	if d.IP != "" {
		if info, ok := whois.Get(d.IP); ok {
			out.Provider = &providerDTO{NetName: str(info.NetName), MntBy: str(info.MntBy)}
		}
	}
	out.TLS.Valid = d.TLSValid
	if d.TLSExpiry != nil {
		out.TLS.ExpiresAt = timePtr(*d.TLSExpiry)
	}

	alias := d.EffectiveSSHHost()
	local := core.LocalSSHAlias(p, hosts, alias)
	out.SSH = sshDTO{Alias: str(alias), LocalAlias: str(local), Pinned: d.Pinned(), User: str(d.SSHUser)}
	if local != "" {
		_, out.SSH.Exists = core.HostByAlias(hosts, local)
		out.SSH.Target = str(local)
	} else if d.IP != "" {
		user := d.SSHUser
		if user == "" {
			user = "root"
		}
		out.SSH.Target = str(user + "@" + d.IP)
	}
	return out
}

func newHostDTO(s *store.Store, hosts []sshconfig.HostEntry, h sshconfig.HostEntry) hostDTO {
	path, _ := sshconfig.Path()
	out := hostDTO{
		ID: hostID(hosts, h), Alias: h.Alias,
		HostName: str(h.HostName), User: str(h.User), Port: str(h.Port),
		IdentityFile: str(h.IdentityFile), Comment: str(h.Comment),
		Managed: h.Managed, Canonical: str(h.Canonical), Pattern: isPattern(h.Alias),
		Source: sourceDTO{File: path, Line: h.Line},
		Linked: []linkDTO{},
	}
	if !out.Pattern {
		out.PasswordAuth, out.PasswordSaved = core.MachineState(s, core.HostKeys(h))
		out.SSHCommand = sshlaunch.Command(h.Alias, "", "", out.PasswordAuth).Args
	}
	if h.IdentityFile != "" && !strings.Contains(h.IdentityFile, "%") {
		_, err := os.Stat(expandHome(h.IdentityFile))
		exists := err == nil
		out.IdentityFileExists = &exists
	}
	for pi := range s.Projects {
		p := &s.Projects[pi]
		for di := range p.Domains {
			d := &p.Domains[di]
			alias := d.EffectiveSSHHost()
			if alias != "" && core.LocalSSHAlias(p, hosts, alias) == h.Alias {
				out.Linked = append(out.Linked, linkDTO{Project: p.Name, Domain: d.Host, ID: domainID(p.Name, d.Host)})
			}
		}
	}
	return out
}

// hostID is the alias, made unique for a block that repeats an earlier
// block's name (ssh allows that — "Host *" twice is common): "<alias>@<line>".
func hostID(hosts []sshconfig.HostEntry, h sshconfig.HostEntry) string {
	for _, o := range hosts {
		if o.Alias == h.Alias && o.Line < h.Line {
			return h.Alias + "@" + strconv.Itoa(h.Line)
		}
	}
	return h.Alias
}

// isPattern reports wildcard or multi-name Host lines, which are not
// connection targets.
func isPattern(alias string) bool {
	return strings.ContainsAny(alias, "*?! \t")
}

func expandHome(p string) string {
	p = strings.Trim(p, `"`)
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
