# stool CLI — machine interface (schema 1)

`stool` with no arguments starts the TUI. With a command it runs once and
exits. Every command accepts `--json`, which switches the output to the
contract below. This is the interface GUI front-ends (e.g. Claude Toolkit)
use. **All writes to `~/.ssh/config` and stool's data go through these
commands — front-ends never edit the files themselves.**

```
stool [-dir DIR] <command> [args] [--json]
```

`-dir` (or `STOOL_DIR`) selects the working directory, as for the TUI.
`HOME` locates `~/.ssh/config` and the default working directory. The
command words come first. Flags may then appear before or after positional
arguments. `--json` is accepted anywhere, including before the command.
With `--json` stool never starts the TUI and never reads the terminal,
whatever the arguments: a malformed command line yields a `usage` envelope.
`--timeout` takes seconds (`15`, `2.5`) or a Go duration (`15s`, `1m`).

## Envelope

stdout always carries exactly one JSON document in `--json` mode, errors
included. Logs and warnings go to stderr, never coloured.

```json
{"schema": 1, "ok": true, "data": { ... }}
{"schema": 1, "ok": false, "error": {"code": "not_found", "message": "project \"web\" not found"}}
```

Exit code: `0` when `ok` is true, `2` for `usage`, `1` for any other error.

`--json` mode never prompts and never needs a TTY.

Conventions:

- Timestamps are RFC 3339 / ISO 8601 (`2026-10-28T21:09:28Z`).
- A missing value is an explicit `null`. Fields are never omitted.
- Lists are wrapped in an object (`{"domains": [...]}`), so fields can be
  added later without breaking decoders. New fields may appear in any object
  within schema 1. Decoders must ignore unknown fields.
- `schema` is bumped only for incompatible changes.

### Error codes

| code | meaning |
|---|---|
| `usage` | unknown command, missing/invalid argument |
| `not_found` | project, domain or ssh host does not exist |
| `exists` | target name already taken (e.g. host rename onto an existing alias) |
| `invalid` | value rejected (e.g. non-numeric port, empty HostName) |
| `locked` | stool's data stayed locked by another stool process for 5 s; retry |
| `needs_tty` | operation requires an interactive terminal (reserved) |
| `needs_password` | operation requires the vault master password (reserved) |
| `git_unavailable` | `git` not found on PATH |
| `sync_failed` | a sync step failed (message has details) |
| `timeout` | `--timeout` elapsed |
| `io` | reading/writing a file failed |

## Objects

### Project

```json
{
  "id": "web",
  "name": "web",
  "slug": "web",
  "domains": 4,
  "hosts": 2,
  "sync_remote": "git@github.com:me/web-hosts.git",
  "host_sync": true
}
```

- `id` is the project name. Names are unique.
- `hosts` is the number of synced host definitions the project carries.
- `sync_remote` is `null` when the project isn't synced on its own.
- `host_sync` is this machine's choice of whether synced hosts are written
  to `~/.ssh/config`.

### Domain

```json
{
  "id": "web/example.com",
  "project": "web",
  "host": "example.com",
  "ip": "203.0.113.10",
  "provider": {"net_name": "HETZNER-CLOUD", "mnt_by": "HOS-GUN"},
  "tls": {"valid": true, "expires_at": "2026-12-01T10:00:00Z"},
  "last_checked": "2026-10-28T20:00:00Z",
  "comment": "main site",
  "ssh": {
    "alias": "web1",
    "local_alias": "web1",
    "exists": true,
    "pinned": false,
    "user": null,
    "target": "web1"
  },
  "ssh_command": ["ssh", "web1"],
  "password_auth": false,
  "password_saved": false,
  "updated_at": "2026-10-28T19:59:00Z"
}
```

- `id` is `"<project>/<host>"`. `host` is lower-case, without a trailing dot.
- `provider` is the WHOIS of the **IP address** (hosting network), from
  stool's cache. It is `null` when not looked up yet. stool does not track
  domain registration expiry.
- `tls` is always an object: `valid` and `expires_at` are `null` until the
  first check. `valid: false` with `expires_at: null` means the TLS handshake
  failed.
- `ssh.alias` is the linked host as stored in the project: the
  **canonical** name, the same on every synced machine. `null` = not linked.
- `ssh.local_alias` is the `Host` block that answers for it **on this
  machine**. It differs from `alias` when the canonical name is taken by a
  hand-written block and stool created `<alias>-<project-slug>` instead.
  Match ssh hosts from other sources (e.g. Claude session `sshConfig.sshHost`)
  against `local_alias`.
- `ssh.exists` reports whether a block for `local_alias` exists in
  `~/.ssh/config`. It can be `false` for a synced host while host sync is
  off on this machine.
- `ssh.pinned` is true for a link set by hand (`domain link`), false for an
  automatic match by IP/name.
- `ssh.user` is the user for connections without an ssh host (raw IP).
  `null` means `root`.
- `ssh.target` is the ssh destination: `local_alias`, or `user@ip` when not
  linked, or `null` when there is neither a link nor an IP.
- `ssh_command` is the argv to start an interactive session, ready to run in
  a terminal as is. It is `null` when `ssh.target` is `null`. With
  `password_auth` it forces password authentication. ssh then asks for the
  password interactively (stool's auto-typing from the vault is TUI-only).
- `password_auth`/`password_saved` are per-machine flags, shown read-only.
  The vault itself is not exposed.

### Host

```json
{
  "id": "web1",
  "alias": "web1",
  "host_name": "203.0.113.10",
  "user": "deploy",
  "port": "2222",
  "identity_file": "~/.ssh/id_ed25519",
  "identity_file_exists": true,
  "comment": "frontend",
  "managed": true,
  "canonical": null,
  "pattern": false,
  "source": {"file": "/Users/me/.ssh/config", "line": 42},
  "linked": [{"project": "web", "domain": "example.com", "id": "web/example.com"}]
}
```

- `id` is the alias, unique: a block that repeats an earlier block's name
  (ssh allows it — `Host *` twice is common) gets `<alias>@<line>`. Names
  never include an inline comment: ssh reads `Host web # prod` as `web`, and
  so does stool. Commands take the alias.
- `managed: true` means the block is inside stool's managed section.
  `false` means a hand-written block. stool edits hand-written blocks
  **in place** and never moves them.
- `canonical` is non-null for a block stool derived for a synced host whose
  name was taken. It holds the synced (canonical) name.
- `pattern` is true for wildcard / multi-name blocks (`Host *`,
  `Host a b`). They are listed but are not link targets.
- `port` is a string as written in the file, or `null`.
- `identity_file_exists` is `null` when there is no `IdentityFile`.
- `source.file` is always `~/.ssh/config`: `Include`d files are not read.
- `linked` lists the domains (all projects) whose `ssh.local_alias` is this
  block.

### Diff

Host writes return the change to `~/.ssh/config` as a unified diff:

```json
{"applied": false, "diff": "--- ~/.ssh/config\n+++ ~/.ssh/config (new)\n@@ -40,3 +40,4 @@\n ..."}
```

`diff` is `""` when the file would not change.

## Commands

### `version`

```
stool version --json
→ {"schema":1,"ok":true,"data":{"version":"v0.2.0","schema":1}}
```

`version` is the module version (`(devel)` for local builds). Front-ends
should check `data.schema`.

### `projects list`

`→ data: {"projects": [Project…]}`

### `domains list [--project P]`

Lists all projects' domains, or only those of `P`.
`→ data: {"domains": [Domain…]}`

### `domain add --project P <host> [--no-probe] [--timeout 15s]`

Adds a domain (normalized), then probes it (DNS, TLS, IP WHOIS) and
auto-links it to an ssh host whose HostName matches its IP. Pass `--no-probe`
to skip the network. Adding an existing domain is not an error.
`→ data: {"domain": Domain, "created": true|false, "probe_error": null|"…"}`

### `domain rm --project P <host>`

`→ data: {"removed": true}`. `not_found` if absent.

### `domain comment --project P <host> <text…>`

Sets the comment. Positional words are joined with spaces. No text clears
it. `→ data: {"domain": Domain}`

### `domain user --project P <host> <user>`

Sets the user for raw-IP connections. Empty means `root`.
`→ data: {"domain": Domain}`

### `domain link --project P <host> <alias>`

Pins the domain to an ssh host. `alias` may be a local alias or a canonical
name, and is stored as canonical. `not_found` if no such block exists.
`→ data: {"domain": Domain}`

### `domain unlink --project P <host>`

Removes the manual pin. The domain falls back to automatic matching by
IP/name (as the TUI's "Reset SSH link" does).
`→ data: {"domain": Domain}`

### `domain probe --project P (<host>… | --all) [--timeout 15s]`

Re-resolves the IP, checks TLS, looks up IP WHOIS (cached forever per IP),
and refreshes the automatic ssh link. Domains are probed concurrently.
Results are saved even if some fail.
`→ data: {"domains": [Domain…], "errors": [{"id": "web/x.com", "message": "…"}]}`

### `hosts list`

`→ data: {"hosts": [Host…]}`, in file order.

### `host upsert --alias A [--hostname H] [--user U] [--port N] [--identity F] [--comment C] [--rename-from OLD] [--link-domain P/host] [--dry-run]`

Creates or edits a host block.

- **Editing** (`A` exists, or `--rename-from OLD` is given): only the flags
  you pass change. Pass an empty value (`--user ""`) to clear a field.
- **Creating**: `--hostname` is required. A new block goes into the managed
  section.
- `--rename-from OLD` renames the block. Every domain linked to `OLD` is
  repointed to `A`. Fails with `exists` if `A` is already taken.
- The edit is recorded into every synced project that carries this host, so
  it propagates on the next sync.
- Domains (all projects) without an ssh link whose IP or name equals the
  HostName are linked automatically.
- `--link-domain P/host` links that domain to the host.
- `--dry-run` writes nothing and returns the diff only.

`→ data: {"applied": bool, "diff": "…", "host": Host|null}`. `host` is `null`
on dry-run.

### `host rm <alias> [--dry-run]`

Deletes the block (managed or hand-written) and unlinks every domain that
pointed to it.
`→ data: {"applied": bool, "diff": "…", "unlinked": ["web/example.com", …]}`

### `sync [--project P] [--timeout 60s]`

Runs git sync, as the TUI does on quit: each project with its own remote
(or just `P`), then the whole config repo (skipped with `--project`). This
is network work: a front-end should run it only on request.
`→ data: {"changed": bool, "notes": ["…"], "summary": "…"|null}`

- `notes` are non-fatal problems (e.g. "host … name taken, created …").
- A failed step returns `ok:false` with `sync_failed`.

### `sync status`

Offline; never touches the network.

```json
{
  "global": {
    "git_installed": true, "initialized": true,
    "remote": "git@…", "branch": "main", "dirty": 0,
    "last_commit_at": "2026-10-28T20:00:00Z",
    "ahead": 0, "behind": 0
  },
  "projects": [
    {"project": "web", "remote": "git@…", "initialized": true, "dirty": 0,
     "last_commit_at": "…", "ahead": 0, "behind": 0}
  ]
}
```

`ahead`/`behind` compare with the remote-tracking ref from the last sync.
They are `null` when there is none. `projects` lists only projects with a
sync remote.

## Concurrency

stool takes a lock (`<dir>/.locks/`) around every read-modify-write of its
data and `~/.ssh/config`, and writes both atomically (temp file + rename).
If `~/.ssh/config` is a symlink, the link target is written. A TUI running
at the same time picks up CLI changes within a couple of seconds, and its
own saves merge rather than overwrite them. A front-end should still issue
writes one at a time. On `locked`, retry once.

Watch the **directories** `<dir>` and `~/.ssh` (not the files: atomic
writes replace the inode) to refresh after changes made by the TUI or
another machine's sync.
