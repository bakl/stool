package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bakl/stool/internal/store"
)

// env is an isolated HOME with optional data.json and ~/.ssh/config.
type env struct {
	t    *testing.T
	home string
}

func newEnv(t *testing.T, data, sshConfig string) *env {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if data != "" {
		dir := filepath.Join(home, ".config", "stool")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data.json"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if sshConfig != "" {
		dir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config"), []byte(sshConfig), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &env{t: t, home: home}
}

type result struct {
	code   int
	stdout string
	stderr string
	env    struct {
		Schema int             `json:"schema"`
		OK     bool            `json:"ok"`
		Data   json.RawMessage `json:"data"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
}

// run executes the CLI in-process with --json and decodes the envelope.
func (e *env) run(args ...string) result {
	e.t.Helper()
	var out, errb bytes.Buffer
	var r result
	r.code = Run(append(args, "--json"), &out, &errb)
	r.stdout, r.stderr = out.String(), errb.String()
	if err := json.Unmarshal(out.Bytes(), &r.env); err != nil {
		e.t.Fatalf("stdout is not one JSON document (%v):\n%s", err, out.String())
	}
	if r.env.Schema != 1 {
		e.t.Fatalf("schema = %d", r.env.Schema)
	}
	return r
}

// ok runs a command that must succeed and decodes data into v.
func (e *env) ok(v any, args ...string) {
	e.t.Helper()
	r := e.run(args...)
	if r.code != 0 || !r.env.OK {
		e.t.Fatalf("%v failed (exit %d): %s %s", args, r.code, r.stdout, r.stderr)
	}
	if v != nil {
		if err := json.Unmarshal(r.env.Data, v); err != nil {
			e.t.Fatalf("decoding data: %v\n%s", err, r.env.Data)
		}
	}
}

// fails runs a command that must fail with the given code.
func (e *env) fails(code string, exit int, args ...string) {
	e.t.Helper()
	r := e.run(args...)
	if r.env.OK || r.env.Error == nil || r.env.Error.Code != code || r.code != exit {
		e.t.Fatalf("%v: want error %q exit %d, got exit %d: %s", args, code, exit, r.code, r.stdout)
	}
}

func (e *env) sshConfig() string {
	b, _ := os.ReadFile(filepath.Join(e.home, ".ssh", "config"))
	return string(b)
}

func (e *env) store() *store.Store {
	s, err := store.Load()
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// raw decodes data into a generic map, to check null vs missing fields.
func (e *env) raw(args ...string) map[string]any {
	e.t.Helper()
	var m map[string]any
	e.ok(&m, args...)
	return m
}

const oneProject = `{"projects":[{"name":"web","domains":[]}]}`

func TestVersion(t *testing.T) {
	e := newEnv(t, "", "")
	var v struct {
		Version string `json:"version"`
		Schema  int    `json:"schema"`
	}
	e.ok(&v, "version")
	if v.Schema != 1 || v.Version == "" {
		t.Fatalf("%+v", v)
	}
}

func TestUnknownCommandIsUsageErrorAsJSON(t *testing.T) {
	e := newEnv(t, "", "")
	e.fails("usage", 2, "frobnicate")
	e.fails("usage", 2, "domain", "add") // missing --project and host
	e.fails("usage", 2, "domains", "list", "--bogus")
}

func TestProjectsList(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"My Web","domains":[{"host":"a.com"}],"syncRemote":"git@x:y.git"},{"name":"b","domains":[]}]}`, "")
	var d struct {
		Projects []map[string]any `json:"projects"`
	}
	e.ok(&d, "projects", "list")
	if len(d.Projects) != 2 {
		t.Fatalf("%+v", d)
	}
	p := d.Projects[0]
	if p["id"] != "My Web" || p["slug"] != "my-web" || p["domains"] != 1.0 || p["sync_remote"] != "git@x:y.git" || p["host_sync"] != true {
		t.Fatalf("%+v", p)
	}
	if v, ok := d.Projects[1]["sync_remote"]; !ok || v != nil {
		t.Fatal("sync_remote must be an explicit null")
	}
}

func TestDomainAddListRemove(t *testing.T) {
	e := newEnv(t, oneProject, "")
	var add struct {
		Domain  map[string]any `json:"domain"`
		Created bool           `json:"created"`
	}
	e.ok(&add, "domain", "add", "--project", "web", "Example.COM.", "--no-probe")
	if !add.Created || add.Domain["id"] != "web/example.com" || add.Domain["host"] != "example.com" {
		t.Fatalf("%+v", add)
	}
	// Absent values are explicit nulls, and tls is always an object.
	for _, k := range []string{"ip", "provider", "last_checked", "comment", "ssh_command"} {
		if v, ok := add.Domain[k]; !ok || v != nil {
			t.Errorf("%s must be null, got %v (present=%v)", k, v, ok)
		}
	}
	tls, _ := add.Domain["tls"].(map[string]any)
	if tls == nil || tls["valid"] != nil || tls["expires_at"] != nil {
		t.Errorf("tls: %v", add.Domain["tls"])
	}

	e.ok(&add, "domain", "add", "--project=web", "example.com", "--no-probe")
	if add.Created {
		t.Fatal("re-adding must report created=false")
	}

	var list struct {
		Domains []map[string]any `json:"domains"`
	}
	e.ok(&list, "domains", "list", "--project", "web")
	if len(list.Domains) != 1 {
		t.Fatalf("%+v", list)
	}

	e.ok(nil, "domain", "rm", "--project", "web", "example.com")
	e.fails("not_found", 1, "domain", "rm", "--project", "web", "example.com")
	e.fails("not_found", 1, "domain", "add", "--project", "nope", "x.com", "--no-probe")
	if len(e.store().FindProject("web").Domains) != 0 {
		t.Fatal("domain not removed from data.json")
	}
}

func TestDomainCommentAndUser(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"a.com","ip":"5.5.5.5"}]}]}`, "")
	var d struct {
		Domain map[string]any `json:"domain"`
	}
	e.ok(&d, "domain", "comment", "--project", "web", "a.com", "main", "site")
	if d.Domain["comment"] != "main site" {
		t.Fatalf("%+v", d.Domain)
	}
	e.ok(&d, "domain", "user", "--project", "web", "a.com", "deploy")
	cmd, _ := d.Domain["ssh_command"].([]any)
	if len(cmd) != 2 || cmd[1] != "deploy@5.5.5.5" {
		t.Fatalf("ssh_command: %v", d.Domain["ssh_command"])
	}
	e.ok(&d, "domain", "comment", "--project", "web", "a.com")
	if d.Domain["comment"] != nil {
		t.Fatal("no text must clear the comment")
	}
	if got := e.store().FindProject("web").FindDomain("a.com"); got.UpdatedAt.IsZero() {
		t.Fatal("CLI edits must stamp the domain for the sync merge")
	}
}

const webHosts = `Host web
    HostName 1.1.1.1
    User deploy
    IdentityFile ~/.ssh/id_test

Host *
    ServerAliveInterval 30

# >>> stool managed >>>
Host db
    # comment: database
    HostName 2.2.2.2
    Port 2222
# <<< stool managed <<<
`

func TestDomainLinkUnlink(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"a.com","ip":"9.9.9.9"}]}]}`, webHosts)
	var d struct {
		Domain struct {
			SSH struct {
				Alias      *string `json:"alias"`
				LocalAlias *string `json:"local_alias"`
				Exists     bool    `json:"exists"`
				Pinned     bool    `json:"pinned"`
				Target     *string `json:"target"`
			} `json:"ssh"`
			SSHCommand []string `json:"ssh_command"`
		} `json:"domain"`
	}
	e.ok(&d, "domain", "link", "--project", "web", "a.com", "web")
	s := d.Domain.SSH
	if s.Alias == nil || *s.Alias != "web" || !s.Pinned || !s.Exists || *s.LocalAlias != "web" || *s.Target != "web" {
		t.Fatalf("%+v", s)
	}
	if strings.Join(d.Domain.SSHCommand, " ") != "ssh web" {
		t.Fatalf("%v", d.Domain.SSHCommand)
	}
	e.fails("not_found", 1, "domain", "link", "--project", "web", "a.com", "nope")
	e.fails("invalid", 1, "domain", "link", "--project", "web", "a.com", "*")

	e.ok(&d, "domain", "unlink", "--project", "web", "a.com")
	if d.Domain.SSH.Pinned || d.Domain.SSH.Alias != nil {
		t.Fatalf("unlink: %+v", d.Domain.SSH)
	}
}

func TestHostsList(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"a.com","sshHostName":"web"}]}]}`, webHosts)
	if err := os.WriteFile(filepath.Join(e.home, ".ssh", "id_test"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	var d struct {
		Hosts []map[string]any `json:"hosts"`
	}
	e.ok(&d, "hosts", "list")
	if len(d.Hosts) != 3 {
		t.Fatalf("%+v", d.Hosts)
	}
	web, star, db := d.Hosts[0], d.Hosts[1], d.Hosts[2]
	if web["managed"] != false || web["identity_file_exists"] != true || web["port"] != nil || web["pattern"] != false {
		t.Errorf("web: %+v", web)
	}
	src, _ := web["source"].(map[string]any)
	if src["line"] != 1.0 || !strings.HasSuffix(src["file"].(string), "/.ssh/config") {
		t.Errorf("source: %v", web["source"])
	}
	linked, _ := web["linked"].([]any)
	if len(linked) != 1 || linked[0].(map[string]any)["id"] != "web/a.com" {
		t.Errorf("linked: %v", web["linked"])
	}
	if star["pattern"] != true || star["identity_file_exists"] != nil {
		t.Errorf("star: %+v", star)
	}
	if db["managed"] != true || db["port"] != "2222" || db["comment"] != "database" {
		t.Errorf("db: %+v", db)
	}
	if l, _ := db["linked"].([]any); l == nil || len(l) != 0 {
		t.Errorf("linked must be an empty list, got %v", db["linked"])
	}
}

type hostWrite struct {
	Applied bool           `json:"applied"`
	Diff    string         `json:"diff"`
	Host    map[string]any `json:"host"`
}

func TestHostUpsertCreateAndPatch(t *testing.T) {
	e := newEnv(t, oneProject, webHosts)
	e.fails("invalid", 1, "host", "upsert", "--alias", "new1") // no HostName for a new host
	e.fails("invalid", 1, "host", "upsert", "--alias", "web", "--port", "x")
	e.fails("usage", 2, "host", "upsert", "--hostname", "1.2.3.4") // no alias

	var w hostWrite
	e.ok(&w, "host", "upsert", "--alias", "new1", "--hostname", "3.3.3.3", "--user", "root")
	if !w.Applied || !strings.Contains(w.Diff, "+Host new1") || w.Host["managed"] != true {
		t.Fatalf("%+v", w)
	}

	// Editing changes only the given flags; an empty value clears.
	e.ok(&w, "host", "upsert", "--alias", "web", "--user", "")
	got := e.sshConfig()
	if strings.Contains(got, "User deploy") || !strings.Contains(got, "HostName 1.1.1.1") || !strings.Contains(got, "IdentityFile ~/.ssh/id_test") {
		t.Fatalf("patch semantics broken:\n%s", got)
	}
	if w.Host["user"] != nil || w.Host["managed"] != false {
		t.Fatalf("%+v", w.Host)
	}
}

func TestHostUpsertDryRunWritesNothing(t *testing.T) {
	e := newEnv(t, oneProject, webHosts)
	var w hostWrite
	e.ok(&w, "host", "upsert", "--alias", "web", "--hostname", "8.8.8.8", "--dry-run")
	if w.Applied || w.Host != nil || !strings.Contains(w.Diff, "+    HostName 8.8.8.8") {
		t.Fatalf("%+v", w)
	}
	if e.sshConfig() != webHosts {
		t.Fatal("dry run wrote the config")
	}
}

func TestHostUpsertRenameAndLinkDomain(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"a.com","sshHostName":"web"},{"host":"b.com"}]}]}`, webHosts)
	e.fails("exists", 1, "host", "upsert", "--rename-from", "web", "--alias", "db")
	e.fails("not_found", 1, "host", "upsert", "--rename-from", "nope", "--alias", "x")

	var w hostWrite
	e.ok(&w, "host", "upsert", "--rename-from", "web", "--alias", "web2", "--link-domain", "web/b.com")
	if !strings.Contains(e.sshConfig(), "Host web2\n    HostName 1.1.1.1\n    User deploy") {
		t.Fatalf("rename must be in place:\n%s", e.sshConfig())
	}
	p := e.store().FindProject("web")
	if p.FindDomain("a.com").SSHHostName != "web2" || p.FindDomain("b.com").SSHHostName != "web2" {
		t.Fatalf("links: %+v", p.Domains)
	}
	e.fails("not_found", 1, "host", "upsert", "--alias", "web2", "--link-domain", "web/zzz.com")
}

func TestHostRemove(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"a.com","sshOverride":"db"}]}]}`, webHosts)
	var w struct {
		Applied  bool     `json:"applied"`
		Diff     string   `json:"diff"`
		Unlinked []string `json:"unlinked"`
	}
	e.ok(&w, "host", "rm", "db", "--dry-run")
	if w.Applied || !strings.Contains(w.Diff, "-Host db") || e.sshConfig() != webHosts {
		t.Fatalf("dry run: %+v", w)
	}
	e.ok(&w, "host", "rm", "db")
	if !w.Applied || len(w.Unlinked) != 1 || w.Unlinked[0] != "web/a.com" {
		t.Fatalf("%+v", w)
	}
	if strings.Contains(e.sshConfig(), "Host db") || e.store().FindProject("web").FindDomain("a.com").SSHOverride != "" {
		t.Fatal("not removed/unlinked")
	}
	e.fails("not_found", 1, "host", "rm", "db")
}

func TestDomainProbeLoopback(t *testing.T) {
	// A literal IP needs no DNS; nothing listens on 127.0.0.1:443 in CI, so
	// TLS fails fast and is recorded as invalid.
	e := newEnv(t, oneProject, "Host local\n    HostName 127.0.0.1\n")
	var add struct {
		Domain map[string]any `json:"domain"`
	}
	e.ok(&add, "domain", "add", "--project", "web", "127.0.0.1", "--timeout", "10s")
	d := add.Domain
	if d["ip"] != "127.0.0.1" || d["last_checked"] == nil {
		t.Fatalf("%+v", d)
	}
	ssh, _ := d["ssh"].(map[string]any)
	if ssh["alias"] != "local" || ssh["pinned"] != false {
		t.Fatalf("auto-link by IP: %+v", ssh)
	}

	var pr struct {
		Domains []map[string]any `json:"domains"`
		Errors  []any            `json:"errors"`
	}
	e.ok(&pr, "domain", "probe", "--project", "web", "--all")
	if len(pr.Domains) != 1 || pr.Errors == nil {
		t.Fatalf("%+v", pr)
	}
}

func TestLockedDataReturnsLocked(t *testing.T) {
	e := newEnv(t, oneProject, "")
	old := lockTimeout
	lockTimeout = 50 * time.Millisecond
	defer func() { lockTimeout = old }()
	release, err := store.Lock(time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	e.fails("locked", 1, "domain", "add", "--project", "web", "a.com", "--no-probe")
}

func TestSyncStatusOffline(t *testing.T) {
	e := newEnv(t, oneProject, "")
	d := e.raw("sync", "status")
	g, _ := d["global"].(map[string]any)
	if g == nil || g["initialized"] != false || g["ahead"] != nil || g["last_commit_at"] != nil {
		t.Fatalf("%+v", d)
	}
	if p, _ := d["projects"].([]any); p == nil || len(p) != 0 {
		t.Fatalf("projects must be an empty list: %+v", d["projects"])
	}
}

func TestHumanOutput(t *testing.T) {
	newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"a.com","ip":"5.5.5.5"}]}]}`, "")
	var out, errb bytes.Buffer
	if code := Run([]string{"domains", "list"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "a.com") || strings.Contains(out.String(), "{") {
		t.Fatalf("expected a table:\n%s", out.String())
	}
	out.Reset()
	if code := Run([]string{"domain", "rm", "--project", "web", "nope.com"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "not found") || strings.Contains(errb.String(), "\x1b[") {
		t.Fatalf("stderr: %q", errb.String())
	}
}

func TestTimeoutAcceptsSecondsOrDuration(t *testing.T) {
	e := newEnv(t, `{"projects":[{"name":"web","domains":[{"host":"127.0.0.1"}]}]}`, "")
	e.ok(nil, "domain", "probe", "--project", "web", "--all", "--timeout", "10")
	e.ok(nil, "domain", "probe", "--project", "web", "--all", "--timeout", "9.5")
	e.ok(nil, "domain", "probe", "--project", "web", "--all", "--timeout", "10s")
	e.fails("usage", 2, "domain", "probe", "--project", "web", "--all", "--timeout", "soon")
	e.fails("usage", 2, "domain", "probe", "--project", "web", "--all", "--timeout", "0")
}

func TestJSONEnvelopeEvenWithoutACommand(t *testing.T) {
	// A GUI must always get JSON back with --json, whatever the argv.
	e := newEnv(t, "", "")
	e.fails("usage", 2)                     // just --json
	e.fails("usage", 2, "-x", "version")    // a stray flag before the command
	e.fails("usage", 2, "domain", "--json") // incomplete command
}

func TestHostIDsAreUnique(t *testing.T) {
	// ssh allows several blocks with one name (Host * twice is common);
	// ids must still be unique for a GUI to key rows on.
	e := newEnv(t, oneProject, "Host *\n    ServerAliveInterval 30\n\nHost web\n    HostName 1.1.1.1\n\nHost *\n    ForwardAgent no\n")
	var d struct {
		Hosts []struct {
			ID    string `json:"id"`
			Alias string `json:"alias"`
		} `json:"hosts"`
	}
	e.ok(&d, "hosts", "list")
	if len(d.Hosts) != 3 || d.Hosts[0].ID != "*" || d.Hosts[1].ID != "web" || d.Hosts[2].ID != "*@7" || d.Hosts[2].Alias != "*" {
		t.Fatalf("%+v", d.Hosts)
	}
}
