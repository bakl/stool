package ui

// Integration tests for the trickiest state machine in stool: manual ssh
// pins (SSHOverride), the password vault, and how they interact. All flows
// are driven through Update with real key messages. A failing test here is a
// found bug.

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/probe"
	"github.com/bakl/stool/internal/secrets"
	"github.com/bakl/stool/internal/store"
)

// pressCmd is press() that also returns the tea.Cmd of the LAST key — for
// asserting that a flow ended in an actual ssh-session handoff.
func pressCmd(t *testing.T, m Model, keys ...string) (Model, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var res tea.Model
		res, cmd = m.Update(keyMsg(k))
		m = res.(Model)
	}
	return m, cmd
}

// typeStr types s rune by rune through Update.
func typeStr(t *testing.T, m Model, s string) Model {
	t.Helper()
	for _, r := range s {
		res, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = res.(Model)
	}
	return m
}

// cardEnterOn positions the card cursor on the item with the given prefix
// and presses enter. Fails the test if the item isn't on the card.
func cardEnterOn(t *testing.T, m Model, prefix string) (Model, tea.Cmd) {
	t.Helper()
	if m.screen != screenDomainCard {
		t.Fatalf("not on the domain card (screen %v)", m.screen)
	}
	idx := -1
	for i, it := range m.cardItems {
		if strings.HasPrefix(it, prefix) {
			idx = i
			break
		}
	}
	if idx == -1 {
		t.Fatalf("card item %q not found in %v", prefix, m.cardItems)
	}
	m.cardChoice = idx
	return pressCmd(t, m, "enter")
}

func cardHasItem(m Model, prefix string) bool {
	for _, it := range m.cardItems {
		if strings.HasPrefix(it, prefix) {
			return true
		}
	}
	return false
}

// --- the full save-password journey -------------------------------------------

func TestFullSavePasswordFlow(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "a.com", IP: "1.1.1.1"},
		store.Domain{Host: "twin.com", IP: "1.1.1.1"}, // same target, must share state
	)
	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)

	// 1. Password items must be hidden while forced auth is off.
	if cardHasItem(m, "Save password") || cardHasItem(m, "View saved password") {
		t.Fatal("password items visible with auth off")
	}

	// 2. Toggle forced password auth on → "Save password" appears, and the
	// toggle propagates to the twin domain on the same IP.
	m, _ = cardEnterOn(t, m, "Toggle password auth")
	if !d.SSHPasswordAuth || !m.curProject.FindDomain("twin.com").SSHPasswordAuth {
		t.Fatal("auth toggle must propagate to every domain on the same target")
	}
	if !cardHasItem(m, "Save password") {
		t.Fatalf("expected Save password item, got %v", m.cardItems)
	}

	// 3. Save password → first-time vault setup (master password twice).
	m, _ = cardEnterOn(t, m, "Save password")
	if m.screen != screenMasterPassword || !m.vaultCreating {
		t.Fatalf("expected vault-create screen, got %v (creating=%v)", m.screen, m.vaultCreating)
	}
	m = typeStr(t, m, "master1")
	m, _ = pressCmd(t, m, "enter")
	m = typeStr(t, m, "master1")
	m, _ = pressCmd(t, m, "enter")
	if m.screen != screenSavePassword {
		t.Fatalf("expected save-password screen after vault create, got %v (err %q)", m.screen, m.vaultErr)
	}

	// 4. Type the ssh password → saved under ip:1.1.1.1, flags set on BOTH
	// domains, card now offers View/Update/Clear.
	m = typeStr(t, m, "hunter2")
	m, _ = pressCmd(t, m, "enter")
	if pw, ok := m.vault.Get("ip:1.1.1.1"); !ok || pw != "hunter2" {
		t.Fatalf("vault entry wrong: %q %v", pw, ok)
	}
	if !d.SSHPasswordSaved || !m.curProject.FindDomain("twin.com").SSHPasswordSaved {
		t.Fatal("saved flag must propagate to every domain on the same target")
	}
	if !cardHasItem(m, "View saved password") || cardHasItem(m, "Save password") {
		t.Fatalf("card items not updated after save: %v", m.cardItems)
	}

	// 5. View password (vault already unlocked — no master prompt).
	m, _ = cardEnterOn(t, m, "View saved password")
	if m.screen != screenViewPassword || m.viewedPassword != "hunter2" {
		t.Fatalf("view: screen %v pw %q", m.screen, m.viewedPassword)
	}
	m, _ = pressCmd(t, m, "esc")

	// 6. Clear password → confirm → entry gone, flags off everywhere.
	m, _ = cardEnterOn(t, m, "Clear saved password")
	if m.screen != screenConfirm {
		t.Fatalf("expected confirm, got %v", m.screen)
	}
	m, _ = pressCmd(t, m, "y")
	if _, ok := m.vault.Get("ip:1.1.1.1"); ok {
		t.Fatal("vault entry must be deleted")
	}
	if d.SSHPasswordSaved || m.curProject.FindDomain("twin.com").SSHPasswordSaved {
		t.Fatal("saved flags must clear everywhere after Clear")
	}
	if !cardHasItem(m, "Save password") {
		t.Fatalf("card must offer Save password again: %v", m.cardItems)
	}
}

func TestMasterPasswordMismatchRestartsCreate(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1", SSHPasswordAuth: true})
	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)

	m, _ = cardEnterOn(t, m, "Save password")
	m = typeStr(t, m, "one")
	m, _ = pressCmd(t, m, "enter")
	m = typeStr(t, m, "two") // mismatched confirmation
	m, _ = pressCmd(t, m, "enter")

	if m.screen != screenMasterPassword || m.vaultErr == "" {
		t.Fatalf("mismatch must stay on the vault screen with an error, got %v %q", m.screen, m.vaultErr)
	}
	if m.vault.Unlocked() {
		t.Fatal("vault must not be created from mismatched passphrases")
	}
	// Retry correctly — must go through.
	m = typeStr(t, m, "same")
	m, _ = pressCmd(t, m, "enter")
	m = typeStr(t, m, "same")
	m, _ = pressCmd(t, m, "enter")
	if m.screen != screenSavePassword || !m.vault.Unlocked() {
		t.Fatalf("retry failed: screen %v unlocked %v (err %q)", m.screen, m.vault.Unlocked(), m.vaultErr)
	}
}

func TestWrongThenRightMasterPasswordOnUnlock(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true})
	// Existing vault on disk, but the model's handle is locked (fresh start).
	pre := secrets.New()
	if err := pre.Create("right"); err != nil {
		t.Fatal(err)
	}
	if err := pre.Set("ip:1.1.1.1", "pw"); err != nil {
		t.Fatal(err)
	}

	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "View saved password")
	if m.screen != screenMasterPassword || m.vaultCreating {
		t.Fatalf("expected unlock screen, got %v (creating=%v)", m.screen, m.vaultCreating)
	}

	m = typeStr(t, m, "wrong")
	m, _ = pressCmd(t, m, "enter")
	if m.screen != screenMasterPassword || !strings.Contains(m.vaultErr, "wrong") {
		t.Fatalf("wrong passphrase: screen %v err %q", m.screen, m.vaultErr)
	}

	m = typeStr(t, m, "right")
	m, _ = pressCmd(t, m, "enter")
	if m.screen != screenViewPassword || m.viewedPassword != "pw" {
		t.Fatalf("unlock+view failed: screen %v pw %q", m.screen, m.viewedPassword)
	}
}

// --- connect wizard end to end -------------------------------------------------

func TestConnectWizardSaveAndConnect(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "c.com", IP: "3.3.3.3"})
	d := m.curProject.FindDomain("c.com")

	res, _ := m.startConnect(d)
	m = res.(Model)
	if m.screen != screenAddUser || m.connectStage != 0 {
		t.Fatalf("expected wizard stage 0, got screen %v stage %d", m.screen, m.connectStage)
	}

	// Stage 0: accept the prefilled user.
	m, _ = pressCmd(t, m, "enter")
	// Stage 1: turn forced password auth ON.
	m, _ = pressCmd(t, m, "y", "enter")
	if m.connectStage != 2 {
		t.Fatalf("expected the save-password offer (stage 2), got %d", m.connectStage)
	}
	// Stage 2: yes, remember the password.
	m, _ = pressCmd(t, m, "y", "enter")
	if m.screen != screenMasterPassword {
		t.Fatalf("expected vault setup, got %v", m.screen)
	}
	m = typeStr(t, m, "m@ster")
	m, _ = pressCmd(t, m, "enter")
	m = typeStr(t, m, "m@ster")
	m, _ = pressCmd(t, m, "enter")
	if m.screen != screenSavePassword {
		t.Fatalf("expected ssh-password prompt, got %v", m.screen)
	}
	m = typeStr(t, m, "s3cret")
	m, cmd := pressCmd(t, m, "enter")

	// Everything persisted…
	if !d.SSHPasswordAuth || !d.SSHPasswordSaved || !d.SSHUserAsked || d.SSHUser != "root" {
		t.Errorf("wizard state not persisted: %+v", d)
	}
	if pw, ok := m.vault.Get("ip:3.3.3.3"); !ok || pw != "s3cret" {
		t.Errorf("password not in vault: %q %v", pw, ok)
	}
	// …and the flow must end in an actual session handoff (auto-type).
	if cmd == nil {
		t.Error("wizard must end by opening the ssh session")
	}
	if m.screen == screenMasterPassword || m.screen == screenSavePassword {
		t.Errorf("stuck on a vault screen: %v", m.screen)
	}
}

func TestMasterPasswordEscSkipsVaultForConnect(t *testing.T) {
	// Vault exists on disk, model handle locked, forced auth on + saved:
	// connect prompts for the master password, but esc must NOT trap you —
	// it opens a plain ssh session instead.
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true, SSHUserAsked: true})
	pre := secrets.New()
	if err := pre.Create("master"); err != nil {
		t.Fatal(err)
	}

	d := m.curProject.FindDomain("a.com")
	res, _ := m.connectWithVault(d)
	m = res.(Model)
	if m.screen != screenMasterPassword {
		t.Fatalf("expected master-password prompt, got %v", m.screen)
	}
	m, cmd := pressCmd(t, m, "esc")
	if m.screen == screenMasterPassword {
		t.Fatal("esc must leave the vault prompt")
	}
	if cmd == nil {
		t.Fatal("esc must still open a plain ssh session")
	}
}

func TestAutoTypeWhenVaultAlreadyUnlocked(t *testing.T) {
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true, SSHUserAsked: true})
	if err := m.vault.Create("master"); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.Set("ip:1.1.1.1", "pw"); err != nil {
		t.Fatal(err)
	}

	d := m.curProject.FindDomain("a.com")
	res, cmd := m.connectWithVault(d)
	m = res.(Model)
	if m.screen == screenMasterPassword {
		t.Fatal("unlocked vault must not prompt again")
	}
	if cmd == nil {
		t.Fatal("expected an auto-type session command")
	}
}

func TestOpenSSHSessionSelfHealsStaleSavedFlag(t *testing.T) {
	// Password saved via another domain on the same IP → this domain's flag
	// is stale-false. Opening a session with the vault unlocked must repair it.
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHUserAsked: true})
	if err := m.vault.Create("master"); err != nil {
		t.Fatal(err)
	}
	if err := m.vault.Set("ip:1.1.1.1", "pw"); err != nil {
		t.Fatal(err)
	}

	d := m.curProject.FindDomain("a.com")
	res, cmd := m.openSSHSession(d)
	m = res.(Model)
	if cmd == nil {
		t.Fatal("expected a session command")
	}
	if !m.curProject.FindDomain("a.com").SSHPasswordSaved {
		t.Error("stale SSHPasswordSaved flag must self-heal on connect")
	}
}

// --- pin (manual override) flows ------------------------------------------------

func TestLinkPickerPinResyncAndReset(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "a.com", IP: "1.1.1.1"},
		store.Domain{Host: "twin.com", IP: "1.1.1.1"},
	)
	writeSSHConfig(t, "Host h1\n    HostName 9.9.9.9\n")
	// Password state lives on ip:1.1.1.1 for both domains.
	a := m.curProject.FindDomain("a.com")
	tw := m.curProject.FindDomain("twin.com")
	a.SSHPasswordAuth, a.SSHPasswordSaved = true, true
	tw.SSHPasswordAuth, tw.SSHPasswordSaved = true, true

	// Pin a.com to h1 via the card's link picker.
	(&m).openDomainCard(a)
	m, _ = cardEnterOn(t, m, "Link to SSH host...")
	if m.screen != screenLinkSSHHost {
		t.Fatalf("expected link picker, got %v", m.screen)
	}
	m, _ = pressCmd(t, m, "enter") // first (only) host: h1

	if a.SSHOverride != "h1" || !a.Pinned() {
		t.Fatalf("pin not set: %+v", a)
	}
	// New target host:h1 has no password state — flags must clear on a.com
	// but stay on the twin (still ip:1.1.1.1).
	if a.SSHPasswordAuth || a.SSHPasswordSaved {
		t.Error("flags must reset for the freshly pinned target")
	}
	if !tw.SSHPasswordAuth || !tw.SSHPasswordSaved {
		t.Error("twin's flags must be untouched by someone else's pin")
	}
	if !cardHasItem(m, "Reset SSH link") {
		t.Fatalf("pinned card must offer Reset SSH link: %v", m.cardItems)
	}

	// Reset the pin → back on ip:1.1.1.1 → flags re-adopted from the twin.
	m, _ = cardEnterOn(t, m, "Reset SSH link")
	if a.SSHOverride != "" {
		t.Fatal("reset must clear the override")
	}
	if !a.SSHPasswordAuth || !a.SSHPasswordSaved {
		t.Error("unpinning back onto the shared IP must re-adopt its password state")
	}
}

func TestRefreshDemotesRedundantPinKeepsRealPin(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "same.com", IP: "1.1.1.1"},
		store.Domain{Host: "other.com", IP: "1.1.1.1"},
	)
	writeSSHConfig(t, "Host h\n    HostName 5.5.5.5\n")
	same := m.curProject.FindDomain("same.com")
	other := m.curProject.FindDomain("other.com")
	same.SSHOverride = "h"
	other.SSHOverride = "h"

	// same.com re-resolves to the pinned host's own address → the pin is now
	// redundant and must demote to a plain auto-match.
	res, _ := m.onResolve(resolveMsg{domain: "same.com", res: probe.ResolveResult{Host: "same.com", IP: "5.5.5.5"}})
	m = res.(Model)
	if same.SSHOverride != "" || same.SSHHostName != "h" {
		t.Errorf("redundant pin must demote: override=%q auto=%q", same.SSHOverride, same.SSHHostName)
	}
	if same.EffectiveSSHHost() != "h" {
		t.Error("demotion must not change the effective host")
	}

	// other.com resolves to a DIFFERENT address → its pin is intentional and
	// must survive, and auto-match must not overwrite anything.
	res, _ = m.onResolve(resolveMsg{domain: "other.com", res: probe.ResolveResult{Host: "other.com", IP: "7.7.7.7"}})
	m = res.(Model)
	if other.SSHOverride != "h" {
		t.Errorf("genuine pin lost on refresh: %+v", other)
	}
	if other.IP != "7.7.7.7" {
		t.Errorf("IP not updated: %q", other.IP)
	}
}

func TestDeletePinnedHostRestoresIPPasswordState(t *testing.T) {
	m := newFlowModel(t,
		store.Domain{Host: "a.com", IP: "1.1.1.1", SSHOverride: "h"},
		store.Domain{Host: "twin.com", IP: "1.1.1.1", SSHPasswordAuth: true, SSHPasswordSaved: true},
	)
	writeSSHConfig(t, "Host h\n    HostName 9.9.9.9\n")

	res, _ := m.askConfirm("del", "deleteSSHHost", "h", screenSSHHosts)
	m = res.(Model)
	m, _ = pressCmd(t, m, "y")

	a := m.curProject.FindDomain("a.com")
	if a.EffectiveSSHHost() == "h" {
		t.Fatal("reference to the deleted host must be cleared")
	}
	// Back on ip:1.1.1.1 — must adopt the twin's password state.
	if !a.SSHPasswordAuth || !a.SSHPasswordSaved {
		t.Errorf("password state not re-adopted after host delete: %+v", a)
	}
}

func TestResyncMergesMixedSiblingFlags(t *testing.T) {
	// Siblings on the same target with split flags (one has auth, another
	// has saved) — a domain joining that target must adopt the union.
	m := &Model{store: &store.Store{Projects: []store.Project{{
		Name: "p",
		Domains: []store.Domain{
			{Host: "s1.com", IP: "1.1.1.1", SSHPasswordAuth: true},
			{Host: "s2.com", IP: "1.1.1.1", SSHPasswordSaved: true},
			{Host: "joiner.com", SSHOverride: "x"},
		},
	}}}}
	d := &m.store.Projects[0].Domains[2]
	oldKey := d.VaultKey()
	d.SSHOverride = ""
	d.IP = "1.1.1.1"
	m.resyncDomainAuthState(d, oldKey)
	if !d.SSHPasswordAuth || !d.SSHPasswordSaved {
		t.Errorf("must adopt the union of sibling flags: %+v", d)
	}
}

func TestViewPasswordMissingEntryShowsEmpty(t *testing.T) {
	// Flag says saved but the vault has no entry (e.g. restored old backup):
	// viewing must not panic and must show the empty state.
	m := newFlowModel(t, store.Domain{Host: "a.com", IP: "1.1.1.1",
		SSHPasswordAuth: true, SSHPasswordSaved: true})
	if err := m.vault.Create("master"); err != nil {
		t.Fatal(err)
	}

	d := m.curProject.FindDomain("a.com")
	(&m).openDomainCard(d)
	m, _ = cardEnterOn(t, m, "View saved password")
	if m.screen != screenViewPassword {
		t.Fatalf("expected view screen, got %v", m.screen)
	}
	if m.viewedPassword != "" {
		t.Errorf("expected empty password, got %q", m.viewedPassword)
	}
	_ = m.viewViewPassword() // render must not panic
}
