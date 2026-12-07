package cli

// Plain-text renderings for terminal use (no colour — output may be piped).

import (
	"bytes"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
)

func table(header string, rows [][]string) string {
	var b bytes.Buffer
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, header)
	for _, r := range rows {
		fmt.Fprintln(w, strings.Join(r, "\t"))
	}
	w.Flush()
	return b.String()
}

func dash(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func tlsText(t tlsDTO) string {
	switch {
	case t.Valid == nil:
		return "-"
	case !*t.Valid:
		return "invalid"
	case t.ExpiresAt != nil:
		return fmt.Sprintf("%dd", int(time.Until(*t.ExpiresAt).Hours()/24))
	}
	return "ok"
}

func sshText(s sshDTO) string {
	if s.Alias == nil {
		return "-"
	}
	out := *s.Alias
	if s.LocalAlias != nil && *s.LocalAlias != *s.Alias {
		out += " (" + *s.LocalAlias + ")"
	}
	if s.Pinned {
		out += " *"
	}
	return out
}

func textVersion(data any) string {
	m := data.(map[string]any)
	return fmt.Sprintf("stool %v (cli schema %v)\n", m["version"], m["schema"])
}

func textProjects(data any) string {
	var rows [][]string
	for _, p := range data.(map[string]any)["projects"].([]projectDTO) {
		rows = append(rows, []string{p.Name, fmt.Sprint(p.Domains), dash(p.SyncRemote)})
	}
	return table("PROJECT\tDOMAINS\tSYNC", rows)
}

func domainRow(d domainDTO) []string {
	return []string{d.Project, d.Host, dash(d.IP), tlsText(d.TLS), sshText(d.SSH), dash(d.Comment)}
}

const domainHeader = "PROJECT\tHOST\tIP\tTLS\tSSH\tCOMMENT"

func textDomains(data any) string {
	var rows [][]string
	for _, d := range data.(map[string]any)["domains"].([]domainDTO) {
		rows = append(rows, domainRow(d))
	}
	return table(domainHeader, rows)
}

func textDomain(data any) string {
	m := data.(map[string]any)
	out := table(domainHeader, [][]string{domainRow(m["domain"].(domainDTO))})
	if e, ok := m["probe_error"].(*string); ok && e != nil {
		out += "probe: " + *e + "\n"
	}
	return out
}

func textProbe(data any) string {
	m := data.(map[string]any)
	var rows [][]string
	for _, d := range m["domains"].([]domainDTO) {
		rows = append(rows, domainRow(d))
	}
	out := table(domainHeader, rows)
	for _, e := range m["errors"].([]map[string]string) {
		out += e["id"] + ": " + e["message"] + "\n"
	}
	return out
}

func textHosts(data any) string {
	var rows [][]string
	for _, h := range data.(map[string]any)["hosts"].([]hostDTO) {
		kind := "external"
		if h.Managed {
			kind = "managed"
		}
		auth := "-"
		if !h.Pattern {
			auth = authText(h.PasswordAuth, h.PasswordSaved)
		}
		rows = append(rows, []string{h.Alias, dash(h.HostName), dash(h.User), dash(h.Port), kind, fmt.Sprint(len(h.Linked)), auth})
	}
	return table("ALIAS\tHOSTNAME\tUSER\tPORT\tKIND\tDOMAINS\tAUTH", rows)
}

func textHostWrite(data any) string {
	m := data.(map[string]any)
	out := m["diff"].(string)
	switch {
	case out == "":
		out = "no changes\n"
	case m["applied"] == false:
		out += "(dry run — nothing written)\n"
	}
	return out
}

func textOK(any) string { return "ok\n" }

func textSync(data any) string {
	m := data.(map[string]any)
	var b strings.Builder
	if s, ok := m["summary"].(*string); ok && s != nil {
		b.WriteString(*s + "\n")
	}
	for _, n := range m["notes"].([]string) {
		b.WriteString("note: " + n + "\n")
	}
	if b.Len() == 0 {
		b.WriteString("ok\n")
	}
	return b.String()
}

func textSyncStatus(data any) string {
	m := data.(map[string]any)
	line := func(name string, r map[string]any) string {
		if r["initialized"] != true {
			return name + ": not initialized\n"
		}
		s := fmt.Sprintf("%s: %v uncommitted", name, r["dirty"])
		if a, ok := r["ahead"].(int); ok {
			s += fmt.Sprintf(", ahead %d, behind %v", a, r["behind"])
		}
		if t, ok := r["last_commit_at"].(time.Time); ok {
			s += ", last commit " + t.Format(time.RFC3339)
		}
		return s + "\n"
	}
	out := line("config", m["global"].(map[string]any))
	for _, p := range m["projects"].([]map[string]any) {
		out += line("project "+p["project"].(string), p)
	}
	return out
}

func authText(passwordAuth, saved bool) string {
	out := "key"
	if passwordAuth {
		out = "password"
	}
	if saved {
		out += " (saved)"
	}
	return out
}

func textHostAuth(data any) string {
	h := data.(map[string]any)["host"].(hostDTO)
	return h.Alias + ": " + authText(h.PasswordAuth, h.PasswordSaved) + "\n"
}

func textVaultStatus(data any) string {
	if data.(map[string]any)["exists"] == true {
		return "vault exists\n"
	}
	return "no vault yet\n"
}

func textVaultGet(data any) string {
	return fmt.Sprintln(data.(map[string]any)["password"])
}
