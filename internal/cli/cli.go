// Package cli is stool's non-interactive command interface: one command per
// process, human-readable output by default and a stable JSON contract with
// --json (docs/cli.md) for GUI front-ends. Every write goes through the
// same core operations and locks as the TUI.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/bakl/stool/internal/lockfile"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/store"
)

// Schema is the version of the JSON contract; bumped only for
// incompatible changes.
const Schema = 1

// lockTimeout is how long a command waits for stool's data lock.
var lockTimeout = store.LockTimeout

// Error is a failure with a contract error code (see docs/cli.md).
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func errf(code, format string, a ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

// asError maps any failure onto a contract error code.
func asError(err error) *Error {
	var e *Error
	switch {
	case errors.As(err, &e):
		return e
	case errors.Is(err, lockfile.ErrLocked):
		return &Error{Code: "locked", Message: err.Error()}
	case errors.Is(err, sshconfig.ErrHostExists):
		return &Error{Code: "exists", Message: err.Error()}
	case errors.Is(err, sshconfig.ErrHostNotFound):
		return &Error{Code: "not_found", Message: err.Error()}
	}
	// What remains are file and parse failures.
	return &Error{Code: "io", Message: err.Error()}
}

// command describes one CLI command: its words, flags and positional
// argument count (maxPos < 0 = unlimited).
type command struct {
	name   string
	usage  string
	values []string
	bools  []string
	minPos int
	maxPos int
	run    func(a *args) (any, error)
	text   func(data any) string
	// interactive commands own the terminal (no JSON output); they return
	// the process exit code themselves.
	interactive func(a *args, stderr io.Writer) int
}

var commands []*command

func init() {
	commands = []*command{
		{name: "version", run: cmdVersion, text: textVersion},
		{name: "projects list", run: cmdProjectsList, text: textProjects},
		{name: "domains list", usage: "[--project P]", values: []string{"project"}, run: cmdDomainsList, text: textDomains},
		{name: "domain add", usage: "--project P <host> [--no-probe] [--timeout 15s]", values: []string{"project", "timeout"}, bools: []string{"no-probe"}, minPos: 1, maxPos: 1, run: cmdDomainAdd, text: textDomain},
		{name: "domain rm", usage: "--project P <host>", values: []string{"project"}, minPos: 1, maxPos: 1, run: cmdDomainRm, text: textOK},
		{name: "domain comment", usage: "--project P <host> [text…]", values: []string{"project"}, minPos: 1, maxPos: -1, run: cmdDomainComment, text: textDomain},
		{name: "domain user", usage: "--project P <host> [user]", values: []string{"project"}, minPos: 1, maxPos: 2, run: cmdDomainUser, text: textDomain},
		{name: "domain link", usage: "--project P <host> <alias>", values: []string{"project"}, minPos: 2, maxPos: 2, run: cmdDomainLink, text: textDomain},
		{name: "domain unlink", usage: "--project P <host>", values: []string{"project"}, minPos: 1, maxPos: 1, run: cmdDomainUnlink, text: textDomain},
		{name: "domain probe", usage: "--project P (<host>… | --all) [--timeout 15s]", values: []string{"project", "timeout"}, bools: []string{"all"}, maxPos: -1, run: cmdDomainProbe, text: textProbe},
		{name: "hosts list", run: cmdHostsList, text: textHosts},
		{name: "host upsert", usage: "--alias A [--hostname H] [--user U] [--port N] [--identity F] [--comment C] [--rename-from OLD] [--link-domain P/host] [--dry-run]",
			values: []string{"alias", "hostname", "user", "port", "identity", "comment", "rename-from", "link-domain"}, bools: []string{"dry-run"}, run: cmdHostUpsert, text: textHostWrite},
		{name: "host rm", usage: "<alias> [--dry-run]", bools: []string{"dry-run"}, minPos: 1, maxPos: 1, run: cmdHostRm, text: textHostWrite},
		{name: "host auth", usage: "<alias> (password|key)", minPos: 2, maxPos: 2, run: cmdHostAuth, text: textHostAuth},
		{name: "vault status", run: cmdVaultStatus, text: textVaultStatus},
		{name: "vault set", usage: "(--host A | --domain P/host)  < {\"master\":…,\"password\":…}", values: []string{"host", "domain"}, run: cmdVaultSet, text: textOK},
		{name: "vault get", usage: "(--host A | --domain P/host)  < {\"master\":…}", values: []string{"host", "domain"}, run: cmdVaultGet, text: textVaultGet},
		{name: "vault clear", usage: "(--host A | --domain P/host)  < {\"master\":…}", values: []string{"host", "domain"}, run: cmdVaultClear, text: textOK},
		{name: "ssh", usage: "(<alias> | --domain P/host)   interactive, no --json", values: []string{"domain"}, maxPos: 1, interactive: runSSH},
		{name: "sync", usage: "[--project P] [--timeout 60s]", values: []string{"project", "timeout"}, run: cmdSync, text: textSync},
		{name: "sync status", run: cmdSyncStatus, text: textSyncStatus},
		{name: "help", maxPos: -1, run: cmdHelp, text: func(any) string { return Usage() }},
	}
}

// Usage lists the commands.
func Usage() string {
	var b strings.Builder
	b.WriteString("usage: stool [-dir DIR]                 start the TUI\n")
	b.WriteString("       stool [-dir DIR] <command> [--json]\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %s\n", strings.TrimSpace(c.name+" "+c.usage))
	}
	b.WriteString("\n--json prints one JSON document (see docs/cli.md).\n")
	return b.String()
}

// Run executes one command and returns the process exit code: 0 on
// success, 2 for usage errors, 1 otherwise.
func Run(argv []string, stdout, stderr io.Writer) int {
	jsonOut := false
	for _, a := range argv {
		if a == "--" {
			break
		}
		if a == "--json" || a == "-json" {
			jsonOut = true
		}
	}

	cmd, a, err := parse(argv)
	if err == nil && cmd.interactive != nil {
		if !jsonOut {
			return cmd.interactive(a, stderr)
		}
		err = errf("needs_tty", "stool %s is interactive: run it in a terminal, without --json", cmd.name)
	}
	var data any
	if err == nil {
		data, err = cmd.run(a)
	}
	if err != nil {
		e := asError(err)
		if jsonOut {
			writeJSON(stdout, failure{Schema: Schema, Error: errorBody{Code: e.Code, Message: e.Message}})
		} else {
			fmt.Fprintln(stderr, "stool: "+e.Message)
			if e.Code == "usage" {
				fmt.Fprint(stderr, "\n"+Usage())
			}
		}
		if e.Code == "usage" {
			return 2
		}
		return 1
	}
	if jsonOut {
		writeJSON(stdout, success{Schema: Schema, OK: true, Data: data})
	} else if cmd.text != nil {
		fmt.Fprint(stdout, cmd.text(data))
	}
	return 0
}

// The envelope, as structs so "schema" leads the document.
type success struct {
	Schema int  `json:"schema"`
	OK     bool `json:"ok"`
	Data   any  `json:"data"`
}

type failure struct {
	Schema int       `json:"schema"`
	OK     bool      `json:"ok"`
	Error  errorBody `json:"error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// args are a command's parsed arguments.
type args struct {
	pos    []string
	values map[string]string
	bools  map[string]bool
}

// value returns a value flag and whether it was given at all (an empty
// value is a deliberate "clear").
func (a *args) value(name string) (string, bool) {
	v, ok := a.values[name]
	return v, ok
}

func (a *args) duration(name string, def time.Duration) (time.Duration, error) {
	v, ok := a.values[name]
	if !ok {
		return def, nil
	}
	// A Go duration ("15s", "1m30s") or plain seconds ("15", "2.5").
	d, err := time.ParseDuration(v)
	if err != nil {
		if secs, ferr := strconv.ParseFloat(v, 64); ferr == nil {
			d, err = time.Duration(secs*float64(time.Second)), nil
		}
	}
	if err != nil || d <= 0 {
		return 0, errf("usage", "invalid --%s %q (seconds, or a duration like 15s)", name, v)
	}
	return d, nil
}

func (a *args) project() (string, error) {
	p, ok := a.values["project"]
	if !ok || p == "" {
		return "", errf("usage", "--project is required")
	}
	return p, nil
}

// parse matches the command words (which come first), then reads flags
// anywhere among the remaining arguments.
func parse(argv []string) (*command, *args, error) {
	var words []string
	for _, a := range argv {
		if strings.HasPrefix(a, "-") || len(words) == 2 {
			break
		}
		words = append(words, a)
	}
	var cmd *command
	n := 0
	for _, c := range commands {
		cw := strings.Fields(c.name)
		if len(cw) <= len(words) && strings.Join(words[:len(cw)], " ") == c.name && len(cw) > n {
			cmd, n = c, len(cw)
		}
	}
	if cmd == nil {
		if len(words) == 0 {
			return nil, nil, errf("usage", "no command given")
		}
		return nil, nil, errf("usage", "unknown command %q", strings.Join(words, " "))
	}

	a := &args{values: map[string]string{}, bools: map[string]bool{}}
	isValue := map[string]bool{}
	for _, v := range cmd.values {
		isValue[v] = true
	}
	isBool := map[string]bool{"json": true}
	for _, b := range cmd.bools {
		isBool[b] = true
	}
	rest := argv[n:]
	for i := 0; i < len(rest); i++ {
		tok := rest[i]
		if tok == "--" {
			a.pos = append(a.pos, rest[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			a.pos = append(a.pos, tok)
			continue
		}
		name := strings.TrimLeft(tok, "-")
		val, hasVal := "", false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name, val, hasVal = name[:eq], name[eq+1:], true
		}
		switch {
		case isBool[name]:
			if hasVal {
				return nil, nil, errf("usage", "--%s takes no value", name)
			}
			a.bools[name] = true
		case isValue[name]:
			if !hasVal {
				if i+1 >= len(rest) {
					return nil, nil, errf("usage", "--%s needs a value", name)
				}
				i++
				val = rest[i]
			}
			a.values[name] = val
		default:
			return nil, nil, errf("usage", "unknown flag --%s for %q", name, cmd.name)
		}
	}
	if len(a.pos) < cmd.minPos || (cmd.maxPos >= 0 && len(a.pos) > cmd.maxPos) {
		return nil, nil, errf("usage", "usage: stool %s %s", cmd.name, cmd.usage)
	}
	return cmd, a, nil
}
