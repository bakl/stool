package cli

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/store"
)

const mobConfig = "Host mob\n    HostName 198.51.100.7\n    User root\n\nHost web1\n    HostName 203.0.113.10\n\nHost *\n    ServerAliveInterval 30\n"

// with runs the next commands with input on stdin.
func (e *env) with(input string) *env {
	e.t.Helper()
	old := stdin
	stdin = strings.NewReader(input)
	e.t.Cleanup(func() { stdin = old })
	return e
}

type hostOut struct {
	Alias         string   `json:"alias"`
	PasswordAuth  bool     `json:"password_auth"`
	PasswordSaved bool     `json:"password_saved"`
	SSHCommand    []string `json:"ssh_command"`
}

func (e *env) host(alias string) hostOut {
	e.t.Helper()
	var l struct {
		Hosts []hostOut `json:"hosts"`
	}
	e.ok(&l, "hosts", "list")
	for _, h := range l.Hosts {
		if h.Alias == alias {
			return h
		}
	}
	e.t.Fatalf("host %q not listed", alias)
	return hostOut{}
}

type domainOut struct {
	ID            string   `json:"id"`
	PasswordAuth  bool     `json:"password_auth"`
	PasswordSaved bool     `json:"password_saved"`
	SSHCommand    []string `json:"ssh_command"`
	SSH           struct {
		Alias  *string `json:"alias"`
		Pinned bool    `json:"pinned"`
	} `json:"ssh"`
}

func (e *env) domain(project, host string) domainOut {
	e.t.Helper()
	var l struct {
		Domains []domainOut `json:"domains"`
	}
	e.ok(&l, "domains", "list", "--project", project)
	for _, d := range l.Domains {
		if d.ID == project+"/"+host {
			return d
		}
	}
	e.t.Fatalf("domain %s/%s not listed", project, host)
	return domainOut{}
}

var pwFlags = []string{"ssh", "-o", "PreferredAuthentications=password", "-o", "PubkeyAuthentication=no"}

func TestHostsListAuthFields(t *testing.T) {
	e := newEnv(t, "", mobConfig)
	h := e.host("mob")
	if h.PasswordAuth || h.PasswordSaved || !reflect.DeepEqual(h.SSHCommand, []string{"ssh", "mob"}) {
		t.Fatalf("%+v", h)
	}
	raw := e.raw("hosts", "list")["hosts"].([]any)
	pattern := raw[len(raw)-1].(map[string]any)
	if v, ok := pattern["ssh_command"]; !ok || v != nil || pattern["password_auth"] != false {
		t.Fatalf("pattern host: %v", pattern)
	}
}

func TestHostAuthOnAHostWithoutDomains(t *testing.T) {
	e := newEnv(t, "", mobConfig)
	var out struct {
		Host hostOut `json:"host"`
	}
	e.ok(&out, "host", "auth", "mob", "password")
	want := append(append([]string{}, pwFlags...), "mob")
	if !out.Host.PasswordAuth || !reflect.DeepEqual(out.Host.SSHCommand, want) {
		t.Fatalf("%+v", out.Host)
	}
	if h := e.host("mob"); !h.PasswordAuth || e.host("web1").PasswordAuth {
		t.Fatal("state must stick to mob only")
	}
	e.ok(&out, "host", "auth", "mob", "key")
	if out.Host.PasswordAuth || !reflect.DeepEqual(out.Host.SSHCommand, []string{"ssh", "mob"}) {
		t.Fatalf("%+v", out.Host)
	}
	e.fails("not_found", 1, "host", "auth", "nope", "password")
	e.fails("invalid", 1, "host", "auth", "*", "password")
	e.fails("usage", 2, "host", "auth", "mob", "maybe")
}

func TestHostAuthReachesTheMachinesDomains(t *testing.T) {
	data := `{"projects":[{"name":"web","domains":[
		{"host":"a.com","ip":"203.0.113.10","sshHostName":"web1"},
		{"host":"b.com","ip":"203.0.113.10"},
		{"host":"c.com","ip":"192.0.2.9"}]}]}`
	e := newEnv(t, data, mobConfig)
	e.ok(nil, "host", "auth", "web1", "password")
	for _, h := range []string{"a.com", "b.com"} {
		if d := e.domain("web", h); !d.PasswordAuth || !reflect.DeepEqual(d.SSHCommand[:5], pwFlags) {
			t.Errorf("%s: %+v", h, d)
		}
	}
	if e.domain("web", "c.com").PasswordAuth {
		t.Error("another machine's domain changed")
	}
	if !e.store().FindProject("web").FindDomain("a.com").SSHPasswordAuth {
		t.Error("the domain's own (synced) flag must be set for the TUI")
	}
}

func TestExistingDomainFlagsShowOnTheHost(t *testing.T) {
	data := `{"projects":[{"name":"web","domains":[
		{"host":"a.com","ip":"203.0.113.10","sshHostName":"web1","sshPasswordAuth":true,"sshPasswordSaved":true}]}]}`
	e := newEnv(t, data, mobConfig)
	if h := e.host("web1"); !h.PasswordAuth || !h.PasswordSaved {
		t.Fatalf("%+v", h)
	}
}

type vaultOut struct {
	Host         *hostOut   `json:"host"`
	Domain       *domainOut `json:"domain"`
	CreatedVault bool       `json:"created_vault"`
}

func TestVaultForAHost(t *testing.T) {
	e := newEnv(t, oneProject, mobConfig)
	var st struct {
		Exists bool `json:"exists"`
	}
	e.ok(&st, "vault", "status")
	if st.Exists {
		t.Fatal("no vault yet")
	}
	e.with(`{"master":"m"}`).fails("not_found", 1, "vault", "get", "--host", "mob")

	var set vaultOut
	e.with(`{"master":"m","password":"s3cret"}`).ok(&set, "vault", "set", "--host", "mob")
	if !set.CreatedVault || set.Host == nil || !set.Host.PasswordSaved || !set.Host.PasswordAuth || set.Domain != nil {
		t.Fatalf("%+v", set)
	}
	if raw := e.with(`{"master":"m","password":"x"}`).raw("vault", "set", "--host", "mob"); raw["domain"] != nil || raw["created_vault"] != false {
		t.Fatalf("second set: %v", raw)
	}
	e.with(`{"master":"m","password":"s3cret"}`).ok(nil, "vault", "set", "--host", "mob")
	e.ok(&st, "vault", "status")
	if !st.Exists {
		t.Fatal("vault not created")
	}

	var got struct {
		Password string `json:"password"`
	}
	e.with(`{"master":"m"}`).ok(&got, "vault", "get", "--host", "mob")
	if got.Password != "s3cret" {
		t.Fatalf("got %q", got.Password)
	}
	e.with(`{"master":"wrong"}`).fails("wrong_password", 1, "vault", "get", "--host", "mob")
	e.with(``).fails("needs_password", 1, "vault", "get", "--host", "mob")
	e.with(`{"master":""}`).fails("needs_password", 1, "vault", "get", "--host", "mob")
	e.with(`{"master":"m","password":""}`).fails("invalid", 1, "vault", "set", "--host", "mob")
	e.with(`not json`).fails("usage", 2, "vault", "get", "--host", "mob")
	e.with(`{"master":"m"}`).fails("not_found", 1, "vault", "get", "--host", "web1")
	e.with(`{"master":"m"}`).fails("not_found", 1, "vault", "get", "--host", "nope")
	e.with(`{"master":"m"}`).fails("invalid", 1, "vault", "get", "--host", "*")
	e.with(`{"master":"m"}`).fails("usage", 2, "vault", "get")
	e.with(`{"master":"m"}`).fails("usage", 2, "vault", "get", "--host", "mob", "--domain", "web/x.com")

	var cleared vaultOut
	e.with(`{"master":"m"}`).ok(&cleared, "vault", "clear", "--host", "mob")
	if cleared.Host == nil || cleared.Host.PasswordSaved || !cleared.Host.PasswordAuth {
		t.Fatalf("clear keeps password auth, drops saved: %+v", cleared.Host)
	}
	e.with(`{"master":"m"}`).fails("not_found", 1, "vault", "get", "--host", "mob")
	e.with(`{"master":"wrong"}`).fails("wrong_password", 1, "vault", "clear", "--host", "mob")
}

func TestVaultForADomain(t *testing.T) {
	data := `{"projects":[{"name":"web","domains":[
		{"host":"a.com","ip":"203.0.113.10","sshHostName":"web1"},
		{"host":"raw.com","ip":"192.0.2.9"}]}]}`
	e := newEnv(t, data, mobConfig)
	var set vaultOut
	e.with(`{"master":"m","password":"pw"}`).ok(&set, "vault", "set", "--domain", "web/a.com")
	if set.Domain == nil || !set.Domain.PasswordSaved || !set.Domain.PasswordAuth || set.Host == nil || set.Host.Alias != "web1" || !set.Host.PasswordSaved {
		t.Fatalf("%+v", set)
	}
	// The same machine, asked for through its host.
	var got struct {
		Password string `json:"password"`
	}
	e.with(`{"master":"m"}`).ok(&got, "vault", "get", "--host", "web1")
	if got.Password != "pw" {
		t.Fatalf("got %q", got.Password)
	}
	// A domain without an ssh host: keyed by its IP, host is null.
	raw := e.with(`{"master":"m","password":"r"}`).raw("vault", "set", "--domain", "web/raw.com")
	if raw["host"] != nil || raw["domain"] == nil {
		t.Fatalf("%v", raw)
	}
	e.with(`{"master":"m"}`).fails("not_found", 1, "vault", "get", "--domain", "web/none.com")
	e.with(`{"master":"m"}`).fails("usage", 2, "vault", "get", "--domain", "nohost")
}

func TestRenameCarriesAuthAndVaultLookup(t *testing.T) {
	e := newEnv(t, "", mobConfig)
	e.with(`{"master":"m","password":"pw"}`).ok(nil, "vault", "set", "--host", "mob")
	e.ok(nil, "host", "upsert", "--alias", "mob2", "--rename-from", "mob")
	if h := e.host("mob2"); !h.PasswordAuth || !h.PasswordSaved {
		t.Fatalf("flags must follow the rename: %+v", h)
	}
	var got struct {
		Password string `json:"password"`
	}
	e.with(`{"master":"m"}`).ok(&got, "vault", "get", "--host", "mob2")
	if got.Password != "pw" {
		t.Fatalf("renamed host must still find its password, got %q", got.Password)
	}
	// A new block taking the old name is a different machine.
	e.ok(nil, "host", "upsert", "--alias", "mob", "--hostname", "192.0.2.200")
	if h := e.host("mob"); h.PasswordAuth || h.PasswordSaved {
		t.Fatalf("old name must not keep the state: %+v", h)
	}
	// The next write moves the password under the new name for good.
	e.with(`{"master":"m","password":"pw2"}`).ok(nil, "vault", "set", "--host", "mob2")
	if keys := store.LoadHostAuth()["host:mob2"].VaultKeys; len(keys) != 0 {
		t.Fatalf("legacy keys left: %v", keys)
	}
	v := secrets.New()
	if err := v.Unlock("m"); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.Get("host:mob"); ok {
		t.Fatal("stale entry under the old name must be removed on the next write")
	}
}

func TestHostRmClearsTheMachinesFlags(t *testing.T) {
	e := newEnv(t, "", mobConfig)
	e.ok(nil, "host", "auth", "mob", "password")
	e.ok(nil, "host", "rm", "mob")
	if len(store.LoadHostAuth()) != 0 {
		t.Fatalf("hostauth left: %v", store.LoadHostAuth())
	}
	e.ok(nil, "host", "upsert", "--alias", "mob", "--hostname", "192.0.2.201")
	if e.host("mob").PasswordAuth {
		t.Fatal("a recreated host must start clean")
	}
}

func TestLinkPinsDomainToHostWithAnotherIP(t *testing.T) {
	data := `{"projects":[{"name":"web","domains":[{"host":"soon.com","ip":"192.0.2.50"}]}]}`
	e := newEnv(t, data, mobConfig)
	e.ok(nil, "host", "auth", "web1", "password")
	var out struct {
		Domain domainOut `json:"domain"`
	}
	e.ok(&out, "domain", "link", "--project", "web", "soon.com", "web1")
	if out.Domain.SSH.Alias == nil || *out.Domain.SSH.Alias != "web1" || !out.Domain.SSH.Pinned {
		t.Fatalf("%+v", out.Domain)
	}
	if !out.Domain.PasswordAuth {
		t.Fatal("a domain linked to a password-auth host must report it")
	}
	var hosts struct {
		Hosts []struct {
			Alias  string    `json:"alias"`
			Linked []linkDTO `json:"linked"`
		} `json:"hosts"`
	}
	e.ok(&hosts, "hosts", "list")
	for _, h := range hosts.Hosts {
		if h.Alias == "web1" && (len(h.Linked) != 1 || h.Linked[0].ID != "web/soon.com") {
			t.Fatalf("web1 linked: %+v", h.Linked)
		}
	}
}

func TestSSHIsInteractiveOnly(t *testing.T) {
	e := newEnv(t, "", mobConfig)
	e.fails("needs_tty", 1, "ssh", "mob")
}

func TestSSHPlan(t *testing.T) {
	data := `{"projects":[{"name":"web","domains":[
		{"host":"a.com","ip":"203.0.113.10","sshHostName":"web1"},
		{"host":"raw.com","ip":"192.0.2.9","sshUser":"deploy"},
		{"host":"none.com"}]}]}`
	e := newEnv(t, data, mobConfig)
	plan := func(argv ...string) sshPlan {
		t.Helper()
		_, a, err := parse(append([]string{"ssh"}, argv...))
		if err != nil {
			t.Fatal(err)
		}
		p, err := planSSH(a)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := plan("mob"); !reflect.DeepEqual(p.args, []string{"mob"}) || p.saved {
		t.Fatalf("%+v", p)
	}
	e.ok(nil, "host", "auth", "mob", "password")
	if p := plan("mob"); !reflect.DeepEqual(p.args, append(append([]string{}, pwFlags[1:]...), "mob")) {
		t.Fatalf("%+v", p)
	}
	if p := plan("--domain", "web/raw.com"); !reflect.DeepEqual(p.args, []string{"deploy@192.0.2.9"}) {
		t.Fatalf("%+v", p)
	}
	if p := plan("--domain", "web/a.com"); !reflect.DeepEqual(p.args, []string{"web1"}) {
		t.Fatalf("%+v", p)
	}
	e.with(`{"master":"m","password":"pw"}`).ok(nil, "vault", "set", "--domain", "web/a.com")
	p := plan("--domain", "web/a.com")
	if !p.saved || !reflect.DeepEqual(p.autoArgs, append(append([]string{}, pwFlags[1:]...), "web1")) || p.label != "web1" {
		t.Fatalf("%+v", p)
	}

	for _, bad := range [][]string{{}, {"mob", "--domain", "web/a.com"}, {"*"}, {"nope"}, {"--domain", "web/none.com"}} {
		_, a, err := parse(append([]string{"ssh"}, bad...))
		if err == nil {
			_, err = planSSH(a)
		}
		if err == nil {
			t.Errorf("%v: want an error", bad)
		}
	}
}

func TestSSHConnectFlow(t *testing.T) {
	e := newEnv(t, "", mobConfig)
	e.with(`{"master":"m","password":"pw"}`).ok(nil, "vault", "set", "--host", "mob")
	_, a, _ := parse([]string{"ssh", "mob"})
	p, err := planSSH(a)
	if err != nil {
		t.Fatal(err)
	}
	type call struct {
		args []string
		pw   string
	}
	run := func(answers ...string) (call, int) {
		var c call
		tries := 0
		var warn bytes.Buffer
		code := connectSSH(p,
			func() (string, error) {
				if tries >= len(answers) {
					return "", errors.New("eof")
				}
				tries++
				return answers[tries-1], nil
			},
			func(args []string, pw string) int { c = call{args, pw}; return 7 },
			&warn)
		if code != 7 {
			t.Fatalf("exit code of ssh must pass through, got %d", code)
		}
		return c, tries
	}

	if c, _ := run("m"); c.pw != "pw" || !reflect.DeepEqual(c.args, p.autoArgs) {
		t.Fatalf("right master must auto-type: %+v", c)
	}
	if c, tries := run(""); c.pw != "" || tries != 1 || !reflect.DeepEqual(c.args, p.args) {
		t.Fatalf("empty master must fall back to plain ssh: %+v", c)
	}
	if c, tries := run("x", "y", "z", "m"); c.pw != "" || tries != 3 || !reflect.DeepEqual(c.args, p.args) {
		t.Fatalf("three wrong masters must fall back: %+v tries=%d", c, tries)
	}
	if c, _ := run("x", "m"); c.pw != "pw" {
		t.Fatalf("a retry may succeed: %+v", c)
	}

	// Nothing saved: no prompt at all.
	p.saved = false
	if c, tries := run("m"); tries != 0 || c.pw != "" {
		t.Fatalf("prompted without a saved password: %+v", c)
	}
}
