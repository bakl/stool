package store

import (
	"github.com/bakl/stool/internal/atomicfile"
	"github.com/bakl/stool/internal/cfgdir"
	"github.com/bakl/stool/internal/lockfile"
	"github.com/bakl/stool/internal/sshconfig"

	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Domain struct {
	Host        string     `json:"host"`
	IP          string     `json:"ip,omitempty"`
	SSHHostName string     `json:"sshHostName,omitempty"`
	SSHUser     string     `json:"sshUser,omitempty"`
	TLSValid    *bool      `json:"tlsValid,omitempty"`
	TLSExpiry   *time.Time `json:"tlsExpiry,omitempty"`
	LastChecked time.Time  `json:"lastChecked,omitempty"`
	Comment     string     `json:"comment,omitempty"`
	SSHOverride string     `json:"sshOverride,omitempty"`
	// SSHPasswordAuth forces `-o PreferredAuthentications=password` on connect,
	// for hosts where key-based auth isn't set up yet. Remembered per-domain.
	SSHPasswordAuth bool `json:"sshPasswordAuth,omitempty"`
	// SSHUserAsked records whether the user has already been prompted for a
	// username when no ~/.ssh/config entry was found, so we don't ask again.
	SSHUserAsked bool `json:"sshUserAsked,omitempty"`
	// SSHPasswordSaved is a UI-only flag noting that a password for this
	// host is stored in the encrypted vault (~/.config/stool/secrets.enc).
	// The password itself never lives in this file.
	SSHPasswordSaved bool `json:"sshPasswordSaved,omitempty"`
	// UpdatedAt is bumped on every user-visible edit (comment, ssh link,
	// user, password flags, IP change) — the sync merge uses it to pick the
	// newer of two concurrently edited copies.
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// Touch marks the domain as just-edited (see UpdatedAt).
func (d *Domain) Touch() {
	d.UpdatedAt = time.Now()
}

// Stamp is the domain's effective last-modification time for merge
// decisions: the newer of the explicit edit stamp and the last probe.
func (d *Domain) Stamp() time.Time {
	if d.UpdatedAt.After(d.LastChecked) {
		return d.UpdatedAt
	}
	return d.LastChecked
}

// EffectiveSSHHost returns SSHOverride if set, otherwise the auto-matched SSHHostName.
func (d *Domain) EffectiveSSHHost() string {
	if d.SSHOverride != "" {
		return d.SSHOverride
	}
	return d.SSHHostName
}

// SSHTarget returns the ssh destination to actually run commands on: the
// linked ~/.ssh/config alias if there is one, otherwise a raw "user@ip"
// built from the domain's resolved IP (defaulting to user "root"), so
// remote tools can still run even for domains with no named ssh host. Empty
// if neither an alias nor an IP is known yet.
func (d *Domain) SSHTarget() string {
	if host := d.EffectiveSSHHost(); host != "" {
		return host
	}
	if d.IP == "" {
		return ""
	}
	user := d.SSHUser
	if user == "" {
		user = "root"
	}
	return user + "@" + d.IP
}

// VaultKey identifies the actual connection target a saved password belongs
// to — the ~/.ssh/config alias if one is linked, otherwise the resolved IP,
// falling back to the domain name itself if neither is known yet. Keying on
// the target rather than the domain means two domains pointing at the same
// host/IP transparently share one saved password.
func (d *Domain) VaultKey() string {
	if host := d.EffectiveSSHHost(); host != "" {
		return "host:" + host
	}
	if d.IP != "" {
		return "ip:" + d.IP
	}
	return "domain:" + d.Host
}

// VaultTarget is the human-readable form of VaultKey (without its type
// prefix), for displaying what a saved password is actually attached to.
func (d *Domain) VaultTarget() string {
	if host := d.EffectiveSSHHost(); host != "" {
		return host
	}
	if d.IP != "" {
		return d.IP
	}
	return d.Host
}

// Pinned reports whether the ssh host link is a manual override.
func (d *Domain) Pinned() bool {
	return d.SSHOverride != ""
}

// SyncedHost is an ssh host definition carried by project sync: the config
// of a host that the project's domains link to, exported from ~/.ssh/config
// on the machine that edited it and applied to ~/.ssh/config on the others.
// Alias is the repo-wide CANONICAL name; on a machine where that name is
// taken by a hand-written block, the definition is materialized under a
// derived local alias carrying a canonical marker (see sshconfig.Canonical).
// IdentityFile is deliberately absent — key paths are machine-local.
type SyncedHost struct {
	Alias    string `json:"alias"`
	HostName string `json:"hostName,omitempty"`
	User     string `json:"user,omitempty"`
	Port     string `json:"port,omitempty"`
	Comment  string `json:"comment,omitempty"`
	// UpdatedAt drives the 3-way merge: the newer edit of a host wins.
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

type Project struct {
	Name    string   `json:"name"`
	Domains []Domain `json:"domains"`
	// Hosts are the ssh host definitions referenced by this project's
	// domains, synced alongside them (see SyncedHost).
	Hosts []SyncedHost `json:"hosts,omitempty"`
	// SyncRemote is the git remote for project-level sync (empty = not
	// synced individually). It lives in data.json on purpose: the global
	// sync carries it, so a second machine auto-configures the project repo.
	SyncRemote string `json:"syncRemote,omitempty"`
}

// NormalizeHostRefs drops inline comments from every ssh host name the
// project stores (links and synced hosts): older versions read
// "Host web # prod" as "web # prod", a name ssh doesn't know. Synced hosts
// that collapse onto one name keep the most recently edited definition.
// Deterministic, so every machine converges on the same clean data.
func (p *Project) NormalizeHostRefs() {
	for i := range p.Domains {
		d := &p.Domains[i]
		d.SSHHostName = sshconfig.CleanAlias(d.SSHHostName)
		d.SSHOverride = sshconfig.CleanAlias(d.SSHOverride)
	}
	if p.Hosts == nil {
		return
	}
	hosts := []SyncedHost{}
	at := map[string]int{}
	for _, h := range p.Hosts {
		h.Alias = sshconfig.CleanAlias(h.Alias)
		if j, ok := at[h.Alias]; ok {
			if h.UpdatedAt.After(hosts[j].UpdatedAt) {
				hosts[j] = h
			}
			continue
		}
		at[h.Alias] = len(hosts)
		hosts = append(hosts, h)
	}
	p.Hosts = hosts
}

// FindHost returns the synced host definition with the given canonical
// alias, or nil.
func (p *Project) FindHost(alias string) *SyncedHost {
	for i := range p.Hosts {
		if p.Hosts[i].Alias == alias {
			return &p.Hosts[i]
		}
	}
	return nil
}

type Store struct {
	Projects []Project `json:"projects"`
}

func ConfigDir() (string, error) {
	return cfgdir.Dir()
}

func dataPath() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "data.json"), nil
}

func Load() (*Store, error) {
	path, err := dataPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &Store{}, nil
	}
	if err != nil {
		return nil, err
	}
	s, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return s, nil
}

// Parse decodes data.json content (normalized, as Load returns it).
func Parse(data []byte) (*Store, error) {
	var s Store
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	for i := range s.Projects {
		s.Projects[i].NormalizeHostRefs()
	}
	return &s, nil
}

func (s *Store) Save() error {
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path, err := dataPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, data, 0o644, 0o755)
}

// LockTimeout is how long a stool process waits for the data lock.
const LockTimeout = 5 * time.Second

// Lock takes stool's data lock. Hold it around every Load → modify → Save
// cycle, so concurrent stool processes (the TUI, the CLI driven by a GUI)
// never overwrite each other's changes. Returns lockfile.ErrLocked when
// another process kept it for the whole timeout.
func Lock(timeout time.Duration) (func(), error) {
	return lockfile.Acquire("data", timeout)
}

// Path is the location of data.json.
func Path() (string, error) {
	return dataPath()
}

func (s *Store) FindProject(name string) *Project {
	for i := range s.Projects {
		if s.Projects[i].Name == name {
			return &s.Projects[i]
		}
	}
	return nil
}

func (s *Store) AddProject(name string) *Project {
	s.Projects = append(s.Projects, Project{Name: name})
	return &s.Projects[len(s.Projects)-1]
}

func (s *Store) RemoveProject(name string) {
	out := s.Projects[:0]
	for _, p := range s.Projects {
		if p.Name != name {
			out = append(out, p)
		}
	}
	s.Projects = out
}

func (p *Project) FindDomain(host string) *Domain {
	for i := range p.Domains {
		if p.Domains[i].Host == host {
			return &p.Domains[i]
		}
	}
	return nil
}

func (p *Project) AddDomain(d Domain) *Domain {
	p.Domains = append(p.Domains, d)
	return &p.Domains[len(p.Domains)-1]
}

func (p *Project) RemoveDomain(host string) {
	out := p.Domains[:0]
	for _, d := range p.Domains {
		if d.Host != host {
			out = append(out, d)
		}
	}
	p.Domains = out
}
