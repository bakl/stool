// Package tools discovers and runs user-defined scripts from
// ~/.config/stool/tools/. Each script is a standalone executable file;
// metadata (scope/target) is declared via "# stool:key=value" header
// comments rather than a separate registry file.
package tools

import (
	"github.com/bakl/stool/internal/cfgdir"

	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Scope string
type Target string

const (
	ScopeSingle Scope = "single"
	ScopeMulti  Scope = "multi"

	TargetLocal  Target = "local"
	TargetRemote Target = "remote"
)

type Tool struct {
	Name   string
	Path   string
	Scope  Scope
	Target Target
}

func Dir() (string, error) {
	base, err := cfgdir.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "tools"), nil
}

// List scans the tools directory and returns every executable script found,
// parsing its "# stool:" header comments for scope/target metadata.
func List() ([]Tool, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var out []Tool
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		scope, target, err := parseHeader(path)
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		out = append(out, Tool{Name: name, Path: path, Scope: scope, Target: target})
	}
	return out, nil
}

func parseHeader(path string) (Scope, Target, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	scope, target := ScopeSingle, TargetLocal
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "#") {
			if line != "" && !strings.HasPrefix(line, "#!") {
				break
			}
			continue
		}
		const pfx = "# stool:"
		if !strings.HasPrefix(line, pfx) {
			continue
		}
		kv := strings.SplitN(strings.TrimPrefix(line, pfx), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch strings.TrimSpace(kv[0]) {
		case "scope":
			scope = Scope(strings.TrimSpace(kv[1]))
		case "target":
			target = Target(strings.TrimSpace(kv[1]))
		}
	}
	return scope, target, scanner.Err()
}

// New creates a new tool script file with a shebang and header comments,
// marked executable, ready to be opened in an editor.
func New(name string, scope Scope, target Target) (string, error) {
	// The name becomes a filename inside the tools dir — reject anything
	// that could point elsewhere ("../evil", "a/b", absolute paths).
	if name == "" || name != filepath.Base(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid tool name %q (use a plain file name, no slashes)", name)
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name+".sh")
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("tool %q already exists", name)
	}
	content := fmt.Sprintf("#!/usr/bin/env bash\n# stool:scope=%s\n# stool:target=%s\nset -euo pipefail\n\n"+
		"# stool substitutes these placeholders into this script before running:\n"+
		"#   {{domain}}  single domain (scope=single)\n"+
		"#   {{domains}} all selected domains, space-separated (scope=multi)\n"+
		"#   {{host}}    ssh target (alias or user@ip; empty for local tools)\n"+
		"#   {{ip}}      resolved IP of the domain, if known\n"+
		"domain=\"{{domain}}\"\n", scope, target)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		return "", err
	}
	return path, nil
}

// Placeholders are the substitution tokens available inside a tool script.
type Placeholders struct {
	Domain  string // single domain (scope=single)
	Domains string // all domains, space-joined (scope=multi)
	Host    string // ssh target alias or user@ip; "" for local
	IP      string // resolved IP if known
}

// Substitute replaces {{domain}}/{{domains}}/{{host}}/{{ip}} in script with
// the values in p. Tools receive their data this way (placeholders in the
// script body) rather than as positional arguments.
func Substitute(script string, p Placeholders) string {
	r := strings.NewReplacer(
		"{{domain}}", p.Domain,
		"{{domains}}", p.Domains,
		"{{host}}", p.Host,
		"{{ip}}", p.IP,
	)
	return r.Replace(script)
}

// ReadScript returns the raw, unsubstituted contents of a tool file.
func ReadScript(t Tool) (string, error) {
	b, err := os.ReadFile(t.Path)
	return string(b), err
}

// Delete removes a tool script file.
func Delete(path string) error {
	return os.Remove(path)
}
