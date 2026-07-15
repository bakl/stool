package ui

import (
	"fmt"
	"strings"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/backup"
	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/sshauto"
	"github.com/bakl/stool/internal/sshconfig"
	"github.com/bakl/stool/internal/sshlaunch"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
)

// ---- vault unlock/create ----

// ensureVaultThen makes sure the password vault is unlocked before running
// one of "save"/"clear"/"connect" against secretDomain. If it's already
// unlocked this session, the action runs immediately; otherwise the user is
// prompted for the master password first (lazily — never at startup).
func (m Model) ensureVaultThen(action string, d *store.Domain) (tea.Model, tea.Cmd) {
	m.secretDomain = d
	if m.vault.Unlocked() {
		return m.runVaultAction(action)
	}
	m.vaultThen = action
	m.vaultErr = ""
	m.vaultStage = 0
	exists, _ := secrets.Exists()
	m.vaultCreating = !exists

	vi := textinput.New()
	vi.EchoMode = textinput.EchoPassword
	vi.EchoCharacter = '•'
	vi.Focus()
	m.vaultInput = vi

	if m.vaultCreating {
		vc := textinput.New()
		vc.EchoMode = textinput.EchoPassword
		vc.EchoCharacter = '•'
		m.vaultConfirm = vc
	}
	m.screen = screenMasterPassword
	return m, nil
}

func (m Model) updateMasterPassword(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		// For a connect action, esc means "skip the vault" — open a plain ssh
		// session (ssh will prompt for the password itself) rather than just
		// bailing out, so a saved password never traps you behind the vault.
		if m.vaultThen == "connect" && m.secretDomain != nil {
			return m.openSSHSession(m.secretDomain)
		}
		// For a tool run, esc skips the vault and runs anyway — ssh will
		// prompt for the password in the live session.
		if m.vaultThen == "runtool" {
			units, err := m.buildToolUnits(m.pendingRunTool)
			if err == nil {
				return m.launchToolUnits(units)
			}
		}
		m.screen = m.prevScreen
		return m, nil
	case "ctrl+r":
		// Forgotten master password: offer to reset the vault (the old file
		// is backed up, not deleted). Only meaningful when unlocking an
		// existing vault.
		if !m.vaultCreating {
			return m.askConfirm(
				"Reset password vault? Saved ssh passwords will be lost (the encrypted file is backed up).",
				"resetVault", "", screenMasterPassword)
		}
		return m, nil
	case "enter":
		if m.vaultCreating {
			return m.handleVaultCreateSubmit()
		}
		return m.handleVaultUnlockSubmit()
	}
	if m.vaultCreating && m.vaultStage == 1 {
		var cmd tea.Cmd
		m.vaultConfirm, cmd = m.vaultConfirm.Update(msg)
		return m, cmd
	}
	var cmd tea.Cmd
	m.vaultInput, cmd = m.vaultInput.Update(msg)
	return m, cmd
}

func (m Model) handleVaultCreateSubmit() (tea.Model, tea.Cmd) {
	if m.vaultStage == 0 {
		if m.vaultInput.Value() == "" {
			m.vaultErr = "passphrase can't be empty"
			return m, nil
		}
		m.vaultStage = 1
		m.vaultConfirm.Focus()
		m.vaultInput.Blur()
		return m, nil
	}
	if m.vaultConfirm.Value() != m.vaultInput.Value() {
		m.vaultErr = "passphrases don't match"
		m.vaultStage = 0
		m.vaultInput.SetValue("")
		m.vaultConfirm.SetValue("")
		m.vaultInput.Focus()
		return m, nil
	}
	if err := m.vault.Create(m.vaultInput.Value()); err != nil {
		m.vaultErr = err.Error()
		return m, nil
	}
	return m.runVaultAction(m.vaultThen)
}

func (m Model) handleVaultUnlockSubmit() (tea.Model, tea.Cmd) {
	if err := m.vault.Unlock(m.vaultInput.Value()); err != nil {
		if err == secrets.ErrWrongPassphrase {
			m.vaultErr = "wrong master password"
		} else {
			m.vaultErr = err.Error()
		}
		m.vaultInput.SetValue("")
		return m, nil
	}
	return m.runVaultAction(m.vaultThen)
}

func (m Model) runVaultAction(action string) (tea.Model, tea.Cmd) {
	switch action {
	case "save":
		pi := textinput.New()
		pi.EchoMode = textinput.EchoPassword
		pi.EchoCharacter = '•'
		pi.Focus()
		m.pwSaveInput = pi
		m.screen = screenSavePassword
		return m, nil
	case "clear":
		// Delete every equivalent key (alias + its underlying IP), otherwise
		// the fallback lookup would resurrect the password on next connect.
		for _, k := range m.equivalentVaultKeys(m.secretDomain) {
			_ = m.vault.Delete(k)
			m.markPasswordSaved(k, false)
		}
		m.store.Save()
		m.rebuildCardItems()
		m.screen = m.prevScreen
		return m, nil
	case "connect":
		return m.openSSHSession(m.secretDomain)
	case "view":
		pw, _ := m.vaultPassword(m.secretDomain)
		m.viewedPassword = pw
		m.viewedTarget = m.secretDomain.VaultTarget()
		m.screen = screenViewPassword
		return m, nil
	case "runtool":
		return m.launchTool(m.pendingRunTool)
	}
	m.screen = m.prevScreen
	return m, nil
}

func (m Model) updateViewPassword(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "c":
		if m.viewedPassword != "" {
			if clipboard.WriteAll(m.viewedPassword) == nil {
				m.viewCopied = true
			}
		}
		return m, nil
	case "esc", "enter", "q":
		m.viewedPassword = ""
		m.viewCopied = false
		m.screen = screenDomainCard
	}
	return m, nil
}

func (m Model) viewViewPassword() string {
	pw := m.viewedPassword
	if pw == "" {
		pw = dimStyle.Render("(no password saved for this target)")
	} else {
		pw = selectedStyle.Render(pw)
	}
	copied := ""
	if m.viewCopied {
		copied = okStyle.Render("  ✓ copied")
	}
	return m.header("Saved password") +
		fmt.Sprintf("target:   %s\n", m.viewedTarget) +
		"password: " + pw + copied + "\n\n" +
		helpBar("c", "copy", "esc", "back")
}

func (m Model) viewMasterPassword() string {
	var b strings.Builder
	if m.vaultCreating {
		b.WriteString(m.header("Set up password vault"))
		b.WriteString(dimStyle.Render("First time saving a password — choose a master password to encrypt ~/.config/stool/secrets.enc") + "\n\n")
		if m.vaultStage == 0 {
			b.WriteString("Master password:          " + m.vaultInput.View() + "\n")
		} else {
			b.WriteString(fmt.Sprintf("Master password:          %s\n", strings.Repeat("•", len(m.vaultInput.Value()))))
			b.WriteString("Confirm master password:  " + m.vaultConfirm.View() + "\n")
		}
	} else {
		b.WriteString(m.header("Unlock password vault"))
		b.WriteString("Master password: " + m.vaultInput.View() + "\n")
	}
	if m.vaultErr != "" {
		b.WriteString("\n" + badStyle.Render(m.vaultErr) + "\n")
	}
	b.WriteString("\n")
	switch {
	case m.vaultCreating:
		b.WriteString(helpBar("enter", "confirm", "esc", "cancel"))
	case m.vaultThen == "connect" || m.vaultThen == "runtool":
		// esc here skips the vault and runs with a normal ssh prompt.
		b.WriteString(helpBar("enter", "unlock & use saved password", "esc", "skip — type password in ssh", "ctrl+r", "reset vault"))
	default:
		b.WriteString(helpBar("enter", "unlock", "ctrl+r", "reset vault", "esc", "cancel"))
	}
	return b.String()
}

// ---- save password ----

func (m Model) updateSavePassword(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.screen = m.prevScreen
		return m, nil
	case "enter":
		pw := m.pwSaveInput.Value()
		if pw == "" {
			return m, nil
		}
		if err := m.vault.Set(m.secretDomain.VaultKey(), pw); err != nil {
			return m, nil
		}
		m.markPasswordSaved(m.secretDomain.VaultKey(), true)
		m.store.Save()
		m.rebuildCardItems()
		d := m.secretDomain
		m.screen = m.prevScreen
		// If we got here from the connect wizard (not the domain card's
		// "Save password" item), follow through and open the session now,
		// using the password just saved.
		if m.saveThenConnect {
			m.saveThenConnect = false
			return m.openSSHSession(d)
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.pwSaveInput, cmd = m.pwSaveInput.Update(msg)
	return m, cmd
}

func (m Model) viewSavePassword() string {
	return m.header("Save SSH password") +
		fmt.Sprintf("Password for %s:  %s\n\n%s\n%s",
			selectedStyle.Render(m.secretDomain.VaultTarget()), m.pwSaveInput.View(),
			helpBar("enter", "save", "esc", "cancel"),
			dimStyle.Render("Shared by every domain pointing at this host. Stored encrypted with your master password."))
}

// ---- connect using the vault when possible ----

// connectWithVault opens an SSH session for d, auto-typing a saved vault
// password (via the built-in PTY automation in internal/sshauto) when one
// exists, otherwise falling back to a regular interactive ssh that prompts
// for the password itself if password auth is forced.
//
// The decision to prompt for the master password is based on whether a
// vault file exists at all and password auth is in play for d — not on d's
// own SSHPasswordSaved flag, which only tracks what *this* domain looked
// like the last time something was saved/cleared and can lag behind other
// domains sharing the same host/IP (e.g. a domain added or re-resolved
// after the password was saved elsewhere). The actual lookup in
// openSSHSession always re-checks the vault directly by VaultKey once
// unlocked, so it works regardless of whether the flag is stale.
func (m Model) connectWithVault(d *store.Domain) (tea.Model, tea.Cmd) {
	// Only involve the vault when forced password auth is actually on AND a
	// password is saved for this host. If forced auth is off (e.g. you've
	// since installed a key and disabled it), open a normal key-based ssh
	// session and never prompt for the master password — the saved password
	// stays in the vault untouched and is used again if you re-enable forced
	// auth. markPasswordAuth propagates SSHPasswordAuth across all domains
	// sharing a VaultKey, so this flag is as consistent as SSHPasswordSaved.
	if d.SSHPasswordAuth && d.SSHPasswordSaved && !m.vault.Unlocked() {
		return m.ensureVaultThen("connect", d)
	}
	return m.openSSHSession(d)
}

func (m Model) openSSHSession(d *store.Domain) (tea.Model, tea.Cmd) {
	// The stored name is canonical; connect through this machine's block
	// for it (a derived alias when the canonical name is locally taken).
	host := (&m).localSSHAlias(d.EffectiveSSHHost())
	if host == "" && d.IP == "" {
		return m, nil
	}
	user := d.SSHUser
	if user == "" {
		user = "root"
	}

	// m.prevScreen is set by the caller (whichever screen the user opened
	// this session from), so the TUI resumes there once ssh exits — don't
	// override it here.
	m.screen = screenDomains

	// Auto-type a saved password only while forced password auth is on. With
	// it off we fall through to a plain ssh below (sshlaunch.Args always
	// disables pubkey auth, so auto-typing here would prevent a freshly
	// installed key from ever being used).
	if d.SSHPasswordAuth && m.vault.Unlocked() {
		if pw, ok := m.vaultPassword(d); ok {
			if !d.SSHPasswordSaved {
				// Flag was stale (e.g. password saved via another domain
				// sharing this host/IP) — bring it in line now that we know.
				m.markPasswordSaved(d.VaultKey(), true)
				m.store.Save()
			}
			autoCmd := &sshauto.Cmd{Args: sshlaunch.Args(host, user, d.IP), Password: pw}
			return m, tea.Exec(autoCmd, func(err error) tea.Msg {
				return sshSessionDoneMsg{err: err}
			})
		}
	}

	cmd := sshlaunch.Command(host, user, d.IP, d.SSHPasswordAuth)
	return m, tea.ExecProcess(cmd, func(err error) tea.Msg {
		return sshSessionDoneMsg{err: err}
	})
}

// markPasswordSaved updates SSHPasswordSaved on every domain (across all
// projects) that resolves to the same vault key, since they all share one
// saved password for that host/IP.
func (m *Model) markPasswordSaved(key string, saved bool) {
	for pi := range m.store.Projects {
		for di := range m.store.Projects[pi].Domains {
			d := &m.store.Projects[pi].Domains[di]
			if d.VaultKey() == key && d.SSHPasswordSaved != saved {
				d.SSHPasswordSaved = saved
				d.Touch()
			}
		}
	}
}

// equivalentVaultKeys returns every vault key that identifies the same
// physical machine as d's current target: the VaultKey itself, plus — when
// the target is an ssh alias — the "ip:<addr>" key of the address that alias
// points at in ~/.ssh/config. A password saved while a host was a raw IP and
// one saved after an alias was created for that same IP belong to the same
// machine.
func (m *Model) equivalentVaultKeys(d *store.Domain) []string {
	keys := []string{d.VaultKey()}
	if alias := d.EffectiveSSHHost(); alias != "" {
		if h, ok := m.hostByAlias(alias); ok && h.HostName != "" {
			keys = append(keys, "ip:"+h.HostName)
		}
	}
	return keys
}

// vaultPassword looks up the saved password for d across its equivalent
// keys, so a password saved under the raw IP keeps working after an ssh
// host is created/linked for that same address.
func (m Model) vaultPassword(d *store.Domain) (string, bool) {
	for _, k := range m.equivalentVaultKeys(d) {
		if pw, ok := m.vault.Get(k); ok {
			return pw, true
		}
	}
	return "", false
}

// resyncDomainAuthState recomputes a domain's password-auth flags after its
// effective ssh target (and thus VaultKey) changed — linked, unlinked, or
// re-pointed. oldKey is the domain's VaultKey from BEFORE the change.
//
// The flags belong to the *machine*, not the domain: the domain adopts the
// state of any sibling domain whose key identifies the same machine (see
// equivalentVaultKeys), and keeps its own state when its old key still
// identifies the new target (e.g. an ssh host was just created for the very
// IP the password was saved under). Anything else clears — a password saved
// for one machine must never show as "saved" for an unrelated one.
func (m *Model) resyncDomainAuthState(d *store.Domain, oldKey string) {
	keys := map[string]bool{}
	for _, k := range m.equivalentVaultKeys(d) {
		keys[k] = true
	}

	auth, saved := false, false
	// Own state carries over only if the old target is the same machine.
	if keys[oldKey] {
		auth, saved = d.SSHPasswordAuth, d.SSHPasswordSaved
	}
	for pi := range m.store.Projects {
		for di := range m.store.Projects[pi].Domains {
			o := &m.store.Projects[pi].Domains[di]
			if o == d || !keys[o.VaultKey()] {
				continue
			}
			if o.SSHPasswordAuth {
				auth = true
			}
			if o.SSHPasswordSaved {
				saved = true
			}
		}
	}
	if d.SSHPasswordAuth != auth || d.SSHPasswordSaved != saved {
		d.SSHPasswordAuth = auth
		d.SSHPasswordSaved = saved
		d.Touch()
	}
}

// markPasswordAuth propagates the "force password auth" toggle to every
// domain sharing the same vault key — it's a property of the host, not any
// one domain pointing at it.
func (m *Model) markPasswordAuth(key string, forced bool) {
	for pi := range m.store.Projects {
		for di := range m.store.Projects[pi].Domains {
			d := &m.store.Projects[pi].Domains[di]
			if d.VaultKey() == key && d.SSHPasswordAuth != forced {
				d.SSHPasswordAuth = forced
				d.Touch()
			}
		}
	}
}

// ---- generic delete confirmation ----

func (m Model) askConfirm(message, action, target string, returnTo screen) (tea.Model, tea.Cmd) {
	m.confirmMessage = message
	m.confirmAction = action
	m.confirmTarget = target
	m.confirmReturnScreen = returnTo
	m.confirmYes = false
	m.screen = screenConfirm
	return m, nil
}

func (m Model) updateConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "n":
		// "n" is an answer (No), never a toggle — a toggle would turn a
		// reflexive "n" into a confirmed destructive action.
		m.screen = m.confirmReturnScreen
		return m, nil
	case "y":
		return m.performConfirmedAction()
	case "left", "right", "tab":
		m.confirmYes = !m.confirmYes
		return m, nil
	case "enter":
		if !m.confirmYes {
			m.screen = m.confirmReturnScreen
			return m, nil
		}
		return m.performConfirmedAction()
	}
	return m, nil
}

func (m Model) performConfirmedAction() (tea.Model, tea.Cmd) {
	switch m.confirmAction {
	case "deleteProject":
		m.store.RemoveProject(m.confirmTarget)
		m.store.Save()
		if m.projCursor > len(m.store.Projects) {
			m.projCursor = len(m.store.Projects)
		}
		m.screen = screenProjects
	case "deleteDomain":
		m.curProject.RemoveDomain(m.confirmTarget)
		delete(m.selected, m.confirmTarget)
		m.store.Save()
		m.rebuildRows()
		if m.domCursor >= len(m.rows) {
			m.domCursor = len(m.rows)
		}
		m.screen = screenDomains
	case "deleteSSHHost":
		sshconfig.DeleteHost(m.confirmTarget)
		// Unhook every domain (in every project — the ssh config is global)
		// that still routes through the deleted alias; otherwise their ssh
		// sessions die with "Could not resolve hostname". Their password
		// flags are re-derived for the target they fall back to (usually
		// their raw IP).
		for pi := range m.store.Projects {
			for di := range m.store.Projects[pi].Domains {
				d := &m.store.Projects[pi].Domains[di]
				oldKey := d.VaultKey()
				changed := false
				if d.SSHHostName == m.confirmTarget {
					d.SSHHostName = ""
					changed = true
				}
				if d.SSHOverride == m.confirmTarget {
					d.SSHOverride = ""
					changed = true
				}
				if changed {
					d.Touch()
					m.resyncDomainAuthState(d, oldKey)
				}
			}
		}
		m.store.Save()
		m.loadSSHHosts()
		m.rebuildRows()
		if m.sshCursor > len(m.sshRows) {
			m.sshCursor = firstSelectableSSHRow(m.sshRows)
		}
		m.screen = screenSSHHosts
	case "clearPassword":
		return m.ensureVaultThen("clear", m.secretDomain)
	case "resetVault":
		// Back up the old vault and restart the original action in
		// create-a-new-vault mode.
		_, _ = secrets.Reset()
		m.vault = secrets.New()
		return m.ensureVaultThen(m.vaultThen, m.secretDomain)
	case "deleteTool":
		tools.Delete(m.confirmTarget)
		m.toolList, _ = listToolsSafe()
		if m.toolCursor >= len(m.toolList) {
			m.toolCursor = len(m.toolList) - 1
		}
		if m.toolCursor < 0 {
			m.toolCursor = 0
		}
		m.screen = screenRunToolPicker
	case "gitAdoptRemote":
		if m.gitScope != "" {
			// Project scope: adopt just this project's repo and fold the
			// parsed result into the store, keeping the remote we configured.
			if adopted, err := gitsync.AdoptProject(m.gitScope, m.confirmTarget); err != nil {
				m.gitNote = "✗ adopt failed: " + err.Error()
			} else if p := m.store.FindProject(m.gitScope); p != nil {
				remote := p.SyncRemote
				*p = *adopted
				p.SyncRemote = remote
				m.store.Save()
				m.syncSnapshots[p.Name] = projectFingerprint(p)
				m.applySyncedHosts(p, nil)
				if m.curProject != nil && m.curProject.Name == m.gitScope {
					(&m).rematchSSHHosts(m.curProject)
					m.rebuildRows()
				}
				m.gitNote = "✓ adopted remote project data"
			}
			m.refreshGitStatus()
			m.screen = screenGitSync
			return m, nil
		}
		if err := gitsync.AdoptRemote(m.confirmTarget); err != nil {
			m.gitNote = "✗ adopt failed: " + err.Error()
		} else if s, err := store.Load(); err != nil {
			m.gitNote = "✗ adopted, but reloading data failed: " + err.Error()
		} else {
			// Same reload dance as a backup restore: fresh store, locked
			// vault, back to a clean projects list.
			m.store = s
			m.curProject = nil
			m.projCursor = 0
			m.vault = secrets.New()
			m.gitStatus = gitsync.GetStatus()
			m.gitNote = "✓ adopted remote data"
		}
		m.screen = screenGitSync
	case "restoreBackup":
		if err := backup.Restore(m.confirmTarget); err != nil {
			m.backupNote = "✗ restore failed: " + err.Error()
		} else if s, err := store.Load(); err != nil {
			m.backupNote = "✗ restored, but reloading data failed: " + err.Error()
		} else {
			// Reload everything from the restored files and go back to a
			// clean projects list.
			m.store = s
			m.curProject = nil
			m.projCursor = 0
			m.vault = secrets.New()
			m.backups = backup.List()
			m.backupNote = "✓ restored"
		}
		m.screen = screenBackups
	default:
		m.screen = m.confirmReturnScreen
	}
	return m, nil
}

func (m Model) viewConfirm() string {
	yes, no := "  Yes", "  No"
	if m.confirmYes {
		yes = cursorStyle.Render("> Yes")
	} else {
		no = cursorStyle.Render("> No")
	}
	return m.header("Confirm") +
		badStyle.Render("⚠ ") + m.confirmMessage + "\n\n" +
		yes + "   " + no + "\n\n" +
		helpBar("←→/y/n", "choose", "enter", "confirm", "esc", "cancel")
}
