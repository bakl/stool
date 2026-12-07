// Package gitsync keeps stool data in git repositories and syncs them with
// remotes, using the SYSTEM git binary — so the user's own ~/.gitconfig,
// ssh-agent and credential helpers all just work, and stool never stores
// tokens or auth config of its own.
//
// Two independent levels, usable simultaneously:
//   - the whole config dir (~/.config/stool) — the Global() repo;
//   - a single project — its own repo under project-sync/<name>/ holding
//     project.json (see project.go). Project repos are gitignored by the
//     global repo, so the levels never interfere.
package gitsync

import (
	"github.com/bakl/stool/internal/cfgdir"
	"github.com/bakl/stool/internal/lockfile"

	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const defaultTimeout = 15 * time.Second

// repoMu serializes all mutating git operations per repository directory.
// Two concurrent syncs of the same repo interleave their fetches/rebases
// and die with errors like "Cannot rebase onto multiple branches" — the
// manual "Sync now", the background tick and the quit-time sync must never
// overlap.
var repoMu sync.Map // dir -> *sync.Mutex

func lockRepo(dir string) func() {
	mu, _ := repoMu.LoadOrStore(dir, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	// Another stool process (the CLI next to a running TUI) may sync the
	// same repo: serialize across processes too. After repoLockWait we
	// proceed anyway — git's own index.lock still refuses a real overlap,
	// which surfaces as an ordinary sync error.
	release, err := lockfile.Acquire("git-"+repoLockName(dir), repoLockWait)
	return func() {
		if err == nil {
			release()
		}
		m.Unlock()
	}
}

const repoLockWait = 2 * time.Minute

// repoLockName names a repo's lock by its path inside the working
// directory ("global" for the config repo itself).
func repoLockName(dir string) string {
	if base, err := configDir(); err == nil {
		if rel, err := filepath.Rel(base, dir); err == nil && !strings.HasPrefix(rel, "..") {
			if rel == "." {
				return "global"
			}
			return rel
		}
	}
	return dir
}

func configDir() (string, error) {
	return cfgdir.Dir()
}

// Repo is one syncable git repository (the global config dir or a
// per-project dir).
type Repo struct {
	Dir string
	// ignore lines written to .gitignore when the repo is created.
	ignore []string
}

// Global is the whole-config repo.
func Global() (Repo, error) {
	dir, err := configDir()
	if err != nil {
		return Repo{}, err
	}
	// Backups are local archives; project-sync holds nested per-project
	// repos; local.json and hostauth.json are machine-local state — none of them belong
	// in the global history.
	return Repo{Dir: dir, ignore: []string{"backups/", "project-sync/", "local.json", "hostauth.json", ".locks/", ".*.stool-*"}}, nil
}

// git runs one git command inside the repo with the user's normal
// environment. GIT_TERMINAL_PROMPT=0 and ssh BatchMode make git FAIL fast
// instead of freezing the TUI on a hidden credential prompt.
func (r Repo) git(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Dir
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		if s != "" {
			return s, fmt.Errorf("git %s: %s", args[0], s)
		}
		return s, fmt.Errorf("git %s: %w", args[0], err)
	}
	return s, nil
}

func timeoutCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), defaultTimeout)
}

// Available reports whether a git binary is on PATH.
func Available() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

// Initialized reports whether the repo dir is already a git repo.
func (r Repo) Initialized() bool {
	_, err := os.Stat(filepath.Join(r.Dir, ".git"))
	return err == nil
}

// Remote returns the origin URL, or "" when none is configured.
func (r Repo) Remote() string {
	if !r.Initialized() {
		return ""
	}
	c, cancel := timeoutCtx()
	defer cancel()
	url, err := r.git(c, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return url
}

// Status is a snapshot for the UI.
type Status struct {
	GitInstalled bool
	Initialized  bool
	Remote       string
	Branch       string
	Dirty        int    // files changed/untracked since the last commit
	LastCommit   string // human "2 hours ago", "" if no commits yet
}

func (r Repo) Status() Status {
	st := Status{GitInstalled: Available(), Initialized: r.Initialized()}
	if !st.GitInstalled || !st.Initialized {
		return st
	}
	st.Remote = r.Remote()
	c, cancel := timeoutCtx()
	defer cancel()
	if b, err := r.git(c, "symbolic-ref", "--short", "HEAD"); err == nil {
		st.Branch = b
	}
	if out, err := r.git(c, "status", "--porcelain"); err == nil && out != "" {
		st.Dirty = len(strings.Split(out, "\n"))
	}
	if when, err := r.git(c, "log", "-1", "--format=%cr"); err == nil {
		st.LastCommit = when
	}
	return st
}

// LastCommitAt is the committer time of HEAD (ok=false without commits).
func (r Repo) LastCommitAt() (time.Time, bool) {
	if !r.Initialized() {
		return time.Time{}, false
	}
	c, cancel := timeoutCtx()
	defer cancel()
	out, err := r.git(c, "log", "-1", "--format=%cI")
	if err != nil || out == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, out)
	return t, err == nil
}

// AheadBehind counts commits HEAD has that the remote-tracking ref of the
// current branch lacks, and vice versa — as of the last fetch, offline.
// ok=false when there is no remote-tracking ref.
func (r Repo) AheadBehind() (ahead, behind int, ok bool) {
	if !r.Initialized() {
		return 0, 0, false
	}
	c, cancel := timeoutCtx()
	defer cancel()
	ref := "refs/remotes/origin/" + r.currentBranch()
	if _, err := r.git(c, "rev-parse", "--verify", "--quiet", ref); err != nil {
		return 0, 0, false
	}
	out, err := r.git(c, "rev-list", "--left-right", "--count", "HEAD..."+ref)
	if err != nil {
		return 0, 0, false
	}
	if _, err := fmt.Sscanf(out, "%d %d", &ahead, &behind); err != nil {
		return 0, 0, false
	}
	return ahead, behind, true
}

// EnsureRepo initializes the repo on first use: git init on a "main" branch,
// the repo's .gitignore, and an initial commit.
func (r Repo) EnsureRepo() error {
	defer lockRepo(r.Dir)()
	return r.ensure()
}

// ensure is EnsureRepo without locking — for callers already holding the
// repo lock.
func (r Repo) ensure() error {
	if !Available() {
		return errors.New("git is not installed (not found on PATH)")
	}
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		return err
	}
	c, cancel := timeoutCtx()
	defer cancel()
	if !r.Initialized() {
		if _, err := r.git(c, "init"); err != nil {
			return err
		}
		// Normalize the unborn branch name so all machines agree.
		if _, err := r.git(c, "symbolic-ref", "HEAD", "refs/heads/main"); err != nil {
			return err
		}
	}
	if err := r.ensureIgnore(); err != nil {
		return err
	}
	return r.commitAll("stool: initial")
}

// ensureIgnore writes the repo's .gitignore, appending any missing entries
// to an existing file (upgrade path when new ignores are introduced).
func (r Repo) ensureIgnore() error {
	if len(r.ignore) == 0 {
		return nil
	}
	gi := filepath.Join(r.Dir, ".gitignore")
	existing, _ := os.ReadFile(gi)
	content := string(existing)
	changed := false
	for _, line := range r.ignore {
		if !strings.Contains(content, line) {
			if content != "" && !strings.HasSuffix(content, "\n") {
				content += "\n"
			}
			content += line + "\n"
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return os.WriteFile(gi, []byte(content), 0o644)
}

// commitAll stages everything and commits if there is anything to commit.
// The identity is pinned so sync works even without user.name/email in the
// global git config (these are machine-sync commits, not authored work).
func (r Repo) commitAll(message string) error {
	c, cancel := timeoutCtx()
	defer cancel()
	if _, err := r.git(c, "add", "-A"); err != nil {
		return err
	}
	out, err := r.git(c, "status", "--porcelain")
	if err != nil {
		return err
	}
	if out == "" {
		return nil // nothing changed
	}
	_, err = r.git(c, "-c", "user.name=stool", "-c", "user.email=stool@localhost",
		"commit", "-m", message)
	return err
}

func (r Repo) currentBranch() string {
	c, cancel := timeoutCtx()
	defer cancel()
	b, err := r.git(c, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "main"
	}
	return b
}

// SetRemote points origin at url (initializing the repo first if needed).
func (r Repo) SetRemote(url string) error {
	defer lockRepo(r.Dir)()
	return r.setRemote(url)
}

// setRemote is SetRemote without locking (caller holds the repo lock).
func (r Repo) setRemote(url string) error {
	if err := r.ensure(); err != nil {
		return err
	}
	c, cancel := timeoutCtx()
	defer cancel()
	if r.Remote() == "" {
		_, err := r.git(c, "remote", "add", "origin", url)
		return err
	}
	_, err := r.git(c, "remote", "set-url", "origin", url)
	return err
}

// RemoteHasData fetches origin and reports whether it already contains any
// history (true = a "second machine" joining existing data), along with the
// branch to adopt.
func (r Repo) RemoteHasData() (bool, string, error) {
	c, cancel := timeoutCtx()
	defer cancel()
	out, err := r.git(c, "ls-remote", "--symref", "origin")
	if err != nil {
		return false, "", err
	}
	if strings.TrimSpace(out) == "" {
		return false, "", nil // empty remote
	}
	branch := ""
	var anyBranch string
	for _, line := range strings.Split(out, "\n") {
		// "ref: refs/heads/main\tHEAD" — the remote's default branch.
		if strings.HasPrefix(line, "ref: refs/heads/") {
			f := strings.Fields(strings.TrimPrefix(line, "ref: refs/heads/"))
			if len(f) > 0 {
				branch = f[0]
			}
		}
		if i := strings.Index(line, "refs/heads/"); i >= 0 && !strings.HasPrefix(line, "ref:") && anyBranch == "" {
			anyBranch = strings.TrimSpace(line[i+len("refs/heads/"):])
		}
	}
	if branch == "" {
		branch = anyBranch
	}
	if branch == "" {
		return false, "", nil // refs exist but no branches (tags only) — treat as empty
	}
	// The symref may point at an unborn branch (fresh bare repo) while a
	// pushed branch exists — make sure the chosen branch actually has a ref.
	if !strings.Contains(out, "refs/heads/"+branch) {
		branch = anyBranch
	}
	return branch != "", branch, nil
}

// AdoptRemote replaces the local state with the remote branch — the
// "second machine" path. Local files are first committed so nothing is
// silently destroyed (the commit stays reachable via reflog).
func (r Repo) AdoptRemote(branch string) error {
	defer lockRepo(r.Dir)()
	return r.adoptRemote(branch)
}

// adoptRemote is AdoptRemote without locking (caller holds the repo lock).
func (r Repo) adoptRemote(branch string) error {
	if err := r.commitAll("stool: local state before adopting remote"); err != nil {
		return err
	}
	c, cancel := timeoutCtx()
	defer cancel()
	if _, err := r.git(c, "fetch", "origin", branch); err != nil {
		return err
	}
	if _, err := r.git(c, "checkout", "-B", branch, "origin/"+branch); err != nil {
		return err
	}
	_, err := r.git(c, "branch", "--set-upstream-to=origin/"+branch, branch)
	return err
}

// Sync is the core loop: commit local changes, rebase onto the remote, push.
// Returns a short human summary. With no remote configured it still commits,
// so history is kept locally.
func (r Repo) Sync() (string, error) {
	defer lockRepo(r.Dir)()
	return r.syncWith(nil)
}

// syncWith is Sync with an optional conflict resolver: when the rebase stops
// on a conflict, resolve is called to fix and stage the files, after which
// the rebase is continued (looping, in case several commits replay). A nil
// resolver — or a resolver error — aborts the rebase and reports the
// failure, leaving the repo clean. Caller holds the repo lock.
//
// Deliberately fetch+rebase rather than `git pull --rebase`: pull decides
// what to rebase onto from the shared FETCH_HEAD file, which a concurrent
// git process (another stool instance on the same dir) can corrupt into
// "Cannot rebase onto multiple branches"; rebasing onto the remote-tracking
// ref has no such shared state.
func (r Repo) syncWith(resolve func(Repo) error) (string, error) {
	if err := r.ensure(); err != nil {
		return "", err
	}
	if err := r.commitAll("stool: sync " + time.Now().Format("2006-01-02 15:04:05")); err != nil {
		return "", err
	}
	remote := r.Remote()
	if remote == "" {
		return "committed locally — no remote configured yet", nil
	}
	branch := r.currentBranch()

	c, cancel := timeoutCtx()
	defer cancel()
	if _, err := r.git(c, "fetch", "origin", branch); err != nil {
		// An empty remote (nothing pushed yet) is fine — just push below.
		if !strings.Contains(err.Error(), "couldn't find remote ref") {
			return "", fmt.Errorf("fetch failed: %s", err)
		}
	} else if _, err := r.git(c, "rebase", "origin/"+branch); err != nil {
		msg := err.Error()
		if resolve != nil && isConflict(msg) {
			if err := r.resolveRebase(resolve); err != nil {
				r.abortRebase()
				return "", fmt.Errorf("sync conflict (resolve manually in %s): %s", r.Dir, err)
			}
		} else {
			// A real failure: abort the rebase so the repo isn't left
			// mid-operation, and tell the user where to resolve it.
			r.abortRebase()
			return "", fmt.Errorf("sync failed (resolve manually in %s): %s", r.Dir, msg)
		}
	}
	if _, err := r.git(c, "push", "-u", "origin", branch); err != nil {
		return "", err
	}
	return "synced with " + remote, nil
}

func isConflict(msg string) bool {
	return strings.Contains(msg, "CONFLICT") || strings.Contains(msg, "could not apply")
}

func (r Repo) abortRebase() {
	c, cancel := timeoutCtx()
	defer cancel()
	_, _ = r.git(c, "rebase", "--abort")
}

// resolveRebase drives a stopped rebase to completion: resolve+stage, then
// continue; repeat while further replayed commits conflict. A commit whose
// resolution turns out empty is skipped.
func (r Repo) resolveRebase(resolve func(Repo) error) error {
	for i := 0; i < 10; i++ {
		if err := resolve(r); err != nil {
			return err
		}
		c, cancel := timeoutCtx()
		out, err := r.git(c, "-c", "core.editor=true", "rebase", "--continue")
		cancel()
		if err == nil {
			return nil
		}
		if strings.Contains(err.Error(), "empty") || strings.Contains(out, "empty") {
			c2, cancel2 := timeoutCtx()
			_, err = r.git(c2, "rebase", "--skip")
			cancel2()
			if err == nil {
				return nil
			}
		}
		if !isConflict(err.Error()) {
			return err
		}
	}
	return errors.New("rebase did not converge")
}

// pullOnly commits leftovers, fetches and rebases without pushing — the
// startup path. Caller holds the repo lock.
func (r Repo) pullOnly(timeout time.Duration) error {
	if err := r.commitAll("stool: sync " + time.Now().Format("2006-01-02 15:04:05")); err != nil {
		return err
	}
	branch := r.currentBranch()
	c, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if _, err := r.git(c, "fetch", "origin", branch); err != nil {
		if strings.Contains(err.Error(), "couldn't find remote ref") {
			return nil
		}
		return err
	}
	if _, err := r.git(c, "rebase", "origin/"+branch); err != nil {
		r.abortRebase()
		return err
	}
	return nil
}

// ---- global-repo convenience wrappers (the level-1 sync) ----

func globalRepo() (Repo, bool) {
	r, err := Global()
	return r, err == nil
}

// Initialized reports whether the global config repo exists.
func Initialized() bool {
	r, ok := globalRepo()
	return ok && r.Initialized()
}

// Remote returns the global repo's origin URL ("" when unset).
func Remote() string {
	r, ok := globalRepo()
	if !ok {
		return ""
	}
	return r.Remote()
}

func GetStatus() Status {
	r, ok := globalRepo()
	if !ok {
		return Status{GitInstalled: Available()}
	}
	return r.Status()
}

func EnsureRepo() error {
	r, err := Global()
	if err != nil {
		return err
	}
	return r.EnsureRepo()
}

func SetRemote(url string) error {
	r, err := Global()
	if err != nil {
		return err
	}
	return r.SetRemote(url)
}

func RemoteHasData() (bool, string, error) {
	r, err := Global()
	if err != nil {
		return false, "", err
	}
	return r.RemoteHasData()
}

func AdoptRemote(branch string) error {
	r, err := Global()
	if err != nil {
		return err
	}
	return r.AdoptRemote(branch)
}

func Sync() (string, error) {
	r, err := Global()
	if err != nil {
		return "", err
	}
	return r.Sync()
}

// StartupPull runs on app start when a global remote is configured: commit
// any leftovers (e.g. after a crash) and pull the latest state before the
// store is loaded. Errors are returned as a note, never fatal — offline use
// must keep working.
func StartupPull() string {
	r, ok := globalRepo()
	if !ok || !Available() || !r.Initialized() || r.Remote() == "" {
		return ""
	}
	defer lockRepo(r.Dir)()
	if err := r.pullOnly(5 * time.Second); err != nil {
		return "git sync: " + err.Error()
	}
	return ""
}

// QuitSync runs on app exit when a global remote is configured. Returns a
// note for the terminal ("" when there is nothing to say).
func QuitSync() string {
	r, ok := globalRepo()
	if !ok || !Available() || !r.Initialized() || r.Remote() == "" {
		return ""
	}
	summary, err := r.Sync()
	if err != nil {
		return "stool git sync failed: " + err.Error()
	}
	return "stool: " + summary
}
