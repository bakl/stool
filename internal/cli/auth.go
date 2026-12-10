package cli

// Password auth and the vault: per-machine flags for ssh hosts and
// domains (core/auth.go), secrets in on stdin only (never argv), and the
// interactive `stool ssh` connect command for front-ends.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/term"

	"github.com/bakl/stool/internal/core"
	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/sshauto"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/sshlaunch"
	"github.com/bakl/stool/internal/store"
)

// stdin carries the secrets of vault commands; tests replace it.
var stdin io.Reader = os.Stdin

// masterTries is how many wrong master passwords `stool ssh` accepts
// before it falls back to a plain ssh session.
const masterTries = 3

type secretInput struct {
	Master   string `json:"master"`
	Password string `json:"password"`
}

// readSecrets reads the JSON object a vault command takes on stdin. An
// empty stdin is an empty object.
func readSecrets() (secretInput, error) {
	var in secretInput
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return in, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return in, nil
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, errf("usage", "stdin must be a JSON object like {\"master\":\"…\"}: %v", err)
	}
	return in, nil
}

// machine is the ssh target a vault/auth command acts on.
type machine struct {
	keys    []string // vault keys identifying it (core.MachineState)
	primary string   // the key a password is saved under
	host    *sshconfig.HostEntry
	project *store.Project
	domain  *store.Domain
}

// findHost finds a connectable host block by alias.
func findHost(hosts []sshconfig.HostEntry, alias string) (sshconfig.HostEntry, error) {
	h, ok := core.HostByAlias(hosts, alias)
	if !ok {
		return h, errf("not_found", "ssh host %q not found", alias)
	}
	if isPattern(h.Alias) {
		return h, errf("invalid", "%q is a pattern block, not a host", h.Alias)
	}
	return h, nil
}

func splitDomainID(v string) (string, string, error) {
	i := strings.LastIndex(v, "/")
	if i <= 0 || i == len(v)-1 {
		return "", "", errf("usage", "--domain takes <project>/<host>")
	}
	return v[:i], core.NormalizeHost(v[i+1:]), nil
}

// resolveMachine reads --host A | --domain P/host.
func resolveMachine(a *args, s *store.Store, hosts []sshconfig.HostEntry) (machine, error) {
	alias, byHost := a.value("host")
	if len(a.pos) == 1 && !byHost { // `stool ssh <alias>`
		alias, byHost = a.pos[0], true
	}
	id, byDomain := a.value("domain")
	if byHost == byDomain {
		return machine{}, errf("usage", "give an ssh host or --domain <project>/<host>")
	}
	if byHost {
		h, err := findHost(hosts, alias)
		if err != nil {
			return machine{}, err
		}
		return machine{keys: core.HostKeys(h), primary: core.HostVaultKey(h), host: &h}, nil
	}
	project, host, err := splitDomainID(id)
	if err != nil {
		return machine{}, err
	}
	p, d, err := findDomain(s, project, host)
	if err != nil {
		return machine{}, err
	}
	m := machine{keys: core.EquivalentVaultKeys(hosts, d), primary: d.VaultKey(), project: p, domain: d}
	if local := core.LocalSSHAlias(p, hosts, d.EffectiveSSHHost()); local != "" {
		if h, ok := core.HostByAlias(hosts, local); ok {
			m.host = &h
		}
	}
	return m, nil
}

// result renders the machine after a change: {"host": Host|null, "domain": Domain|null}.
func (m machine) result(s *store.Store, hosts []sshconfig.HostEntry) map[string]any {
	out := map[string]any{"host": nil, "domain": nil}
	if m.host != nil {
		if h, ok := core.HostByAlias(hosts, m.host.Alias); ok {
			out["host"] = newHostDTO(s, hosts, h)
		}
	}
	if m.domain != nil {
		if p := s.FindProject(m.project.Name); p != nil {
			if d := p.FindDomain(m.domain.Host); d != nil {
				out["domain"] = newDomainDTO(s, p, hosts, d)
			}
		}
	}
	return out
}

// openVault unlocks the vault with master; with create it makes a new one
// when there is none. Returns nil (and no error) for a missing vault
// without create.
func openVault(master string, create bool) (v *secrets.Store, created bool, err error) {
	if master == "" {
		return nil, false, errf("needs_password", "the vault master password is required (stdin {\"master\":\"…\"})")
	}
	exists, err := secrets.Exists()
	if err != nil {
		return nil, false, err
	}
	v = secrets.New()
	if !exists {
		if !create {
			return nil, false, nil
		}
		if err := v.Create(master); err == nil {
			return v, true, nil
		} else if !errors.Is(err, secrets.ErrExists) {
			return nil, false, err
		}
		// Created by someone else meanwhile: unlock it like any other.
	}
	if err := v.Unlock(master); err != nil {
		if errors.Is(err, secrets.ErrWrongPassphrase) {
			return nil, false, errf("wrong_password", "wrong vault master password")
		}
		return nil, false, err
	}
	return v, false, nil
}

// ---- commands ----

func cmdHostAuth(a *args) (any, error) {
	alias, mode := a.pos[0], a.pos[1]
	if mode != "password" && mode != "key" {
		return nil, errf("usage", "usage: stool host auth <alias> (password|key)")
	}
	var hosts []sshconfig.HostEntry
	s, err := mutate(func(s *store.Store) error {
		var err error
		if hosts, err = sshconfig.ListHosts(); err != nil {
			return err
		}
		h, err := findHost(hosts, alias)
		if err != nil {
			return err
		}
		return core.SetMachineAuth(s, core.HostKeys(h), core.HostVaultKey(h), mode == "password")
	})
	if err != nil {
		return nil, err
	}
	h, _ := core.HostByAlias(hosts, alias)
	return map[string]any{"host": newHostDTO(s, hosts, h)}, nil
}

func cmdVaultStatus(*args) (any, error) {
	exists, err := secrets.Exists()
	if err != nil {
		return nil, err
	}
	return map[string]any{"exists": exists}, nil
}

// loadMachine resolves the target read-only (fail fast before any vault
// work).
func loadMachine(a *args) (machine, error) {
	s, err := store.Load()
	if err != nil {
		return machine{}, err
	}
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return machine{}, err
	}
	return resolveMachine(a, s, hosts)
}

// legacyKeys are the old vault keys recorded for m beyond its own.
func legacyKeys(m machine) []string {
	return core.VaultLookupKeys(m.keys)[len(m.keys):]
}

// updateMachine re-resolves the target under the data lock and applies fn.
func updateMachine(a *args, fn func(s *store.Store, m machine) error) (map[string]any, error) {
	var hosts []sshconfig.HostEntry
	var m machine
	s, err := mutate(func(s *store.Store) error {
		var err error
		if hosts, err = sshconfig.ListHosts(); err != nil {
			return err
		}
		if m, err = resolveMachine(a, s, hosts); err != nil {
			return err
		}
		return fn(s, m)
	})
	if err != nil {
		return nil, err
	}
	return m.result(s, hosts), nil
}

func cmdVaultSet(a *args) (any, error) {
	in, err := readSecrets()
	if err != nil {
		return nil, err
	}
	m, err := loadMachine(a)
	if err != nil {
		return nil, err
	}
	if in.Master == "" {
		return nil, errf("needs_password", "the vault master password is required (stdin {\"master\":\"…\",\"password\":\"…\"})")
	}
	if in.Password == "" {
		return nil, errf("invalid", "empty password")
	}
	v, created, err := openVault(in.Master, true)
	if err != nil {
		return nil, err
	}
	if err := v.Set(m.primary, in.Password); err != nil {
		return nil, err
	}
	// The password now lives under the machine's current key; copies left
	// under a pre-rename name would only go stale.
	for _, k := range legacyKeys(m) {
		if k != m.primary {
			if err := v.Delete(k); err != nil {
				return nil, err
			}
		}
	}
	out, err := updateMachine(a, func(s *store.Store, m machine) error {
		if err := core.SetMachineSaved(s, m.keys, m.primary, true); err != nil {
			return err
		}
		if err := core.DropLegacyKeys(m.keys); err != nil { // deleted from the vault above
			return err
		}
		return core.SetMachineAuth(s, m.keys, m.primary, true)
	})
	if err != nil {
		return nil, err
	}
	out["created_vault"] = created
	return out, nil
}

func cmdVaultGet(a *args) (any, error) {
	in, err := readSecrets()
	if err != nil {
		return nil, err
	}
	m, err := loadMachine(a)
	if err != nil {
		return nil, err
	}
	v, _, err := openVault(in.Master, false)
	if err != nil {
		return nil, err
	}
	if v != nil {
		for _, k := range core.VaultLookupKeys(m.keys) {
			if pw, ok := v.Get(k); ok {
				return map[string]any{"password": pw}, nil
			}
		}
	}
	return nil, errf("not_found", "no password saved for this machine")
}

func cmdVaultClear(a *args) (any, error) {
	in, err := readSecrets()
	if err != nil {
		return nil, err
	}
	m, err := loadMachine(a)
	if err != nil {
		return nil, err
	}
	v, _, err := openVault(in.Master, false)
	if err != nil {
		return nil, err
	}
	if v != nil {
		// Every key of the machine: a copy left under an equivalent key
		// (its IP, an old name) would resurrect the password.
		for _, k := range core.VaultLookupKeys(m.keys) {
			if err := v.Delete(k); err != nil {
				return nil, err
			}
		}
	}
	return updateMachine(a, func(s *store.Store, m machine) error {
		return core.SetMachineSaved(s, m.keys, m.primary, false)
	})
}

// ---- stool ssh ----

// sshPlan is how `stool ssh` connects: argv for a plain ssh, argv for the
// auto-typing path, and where a saved password would be.
type sshPlan struct {
	label    string   // what the master prompt names
	args     []string // plain ssh argv (password flags when forced)
	autoArgs []string // argv when auto-typing a saved password
	keys     []string // vault keys to look the password up under
	saved    bool
}

func planSSH(a *args) (sshPlan, error) {
	s, err := store.Load()
	if err != nil {
		return sshPlan{}, err
	}
	hosts, err := sshconfig.ListHosts()
	if err != nil {
		return sshPlan{}, err
	}
	m, err := resolveMachine(a, s, hosts)
	if err != nil {
		return sshPlan{}, err
	}
	auth, saved := core.MachineState(s, m.keys)
	plan := sshPlan{keys: core.VaultLookupKeys(m.keys), saved: saved}
	if m.domain == nil {
		alias := m.host.Alias
		plan.label = alias
		plan.args = sshlaunch.Command(alias, "", "", auth).Args[1:]
		plan.autoArgs = sshlaunch.Args(alias, "", "")
		return plan, nil
	}
	cmd := core.SSHCommandAuth(m.project, hosts, m.domain, auth)
	if cmd == nil {
		return sshPlan{}, errf("invalid", "domain %q has neither an ssh host nor an IP", m.domain.Host)
	}
	plan.args = cmd[1:]
	host := core.LocalSSHAlias(m.project, hosts, m.domain.EffectiveSSHHost())
	user := m.domain.SSHUser
	if user == "" {
		user = "root"
	}
	plan.autoArgs = sshlaunch.Args(host, user, m.domain.IP)
	plan.label = plan.autoArgs[len(plan.autoArgs)-1]
	return plan, nil
}

// connectSSH asks for the master password when a password is saved and
// logs in with it typed automatically; an empty answer, no terminal or
// masterTries wrong answers fall back to a plain ssh (which asks for the
// ssh password itself). run gets the ssh argv and the password ("" for a
// plain session) and returns the exit code.
func connectSSH(plan sshPlan, prompt func() (string, error), run func(args []string, password string) int, warn io.Writer) int {
	if exists, _ := secrets.Exists(); plan.saved && exists {
		for try := 0; try < masterTries; try++ {
			master, err := prompt()
			if err != nil || master == "" {
				break
			}
			v := secrets.New()
			if err := v.Unlock(master); err != nil {
				if errors.Is(err, secrets.ErrWrongPassphrase) {
					fmt.Fprintln(warn, "stool: wrong master password")
					continue
				}
				fmt.Fprintln(warn, "stool:", err)
				break
			}
			for _, k := range plan.keys {
				if pw, ok := v.Get(k); ok {
					return run(plan.autoArgs, pw)
				}
			}
			fmt.Fprintln(warn, "stool: no password saved in the vault for", plan.label)
			break
		}
	}
	return run(plan.args, "")
}

// runSSH executes `stool ssh` on the real terminal.
func runSSH(a *args, stderr io.Writer) int {
	plan, err := planSSH(a)
	if err != nil {
		e := asError(err)
		fmt.Fprintln(stderr, "stool: "+e.Message)
		if e.Code == "usage" {
			return 2
		}
		return 1
	}
	fd := int(os.Stdin.Fd())
	prompt := func() (string, error) {
		if !term.IsTerminal(fd) {
			return "", errors.New("not a terminal")
		}
		fmt.Fprintf(stderr, "Vault master password for %s (Enter: type the ssh password yourself): ", plan.label)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		return string(b), err
	}
	run := func(args []string, password string) int {
		// HoldOnFailure: a terminal window opened just for this session
		// would otherwise close with ssh's error still in it.
		c := &sshauto.Cmd{Args: args, Password: password, HoldOnFailure: true}
		c.SetStdin(os.Stdin)
		c.SetStdout(os.Stdout)
		c.SetStderr(os.Stderr)
		err := c.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0
		case errors.As(err, &exit):
			return exit.ExitCode()
		default:
			fmt.Fprintln(stderr, "stool:", err)
			return 1
		}
	}
	return connectSSH(plan, prompt, run, stderr)
}
