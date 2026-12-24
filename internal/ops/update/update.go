// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

// Package update is `pages update`: download a signed release from GitHub,
// verify it, then atomically switch the active symlink. The box holds no
// source checkout, runs no git and never builds. The predecessor is
// retained and restored on activation/startup/readiness failure. Database
// changes are never reversed; only pending migrations explicitly declared
// backward-compatible run here.
//
// Layout (default paths):
//
//	/opt/pages            → symlink to the active release
//	/opt/pages.releases/  <tag>-<UTC>-<pid>/pages (the binary), assets → /opt/pages.assets
//	/opt/pages.releases/previous → the last successful predecessor
//	/opt/pages.assets     writable assets shared by every release
//	/opt/pages.env        optional local .env shared by every release
//	/usr/local/bin/pages  → /opt/pages/pages (the CLI is the active binary)
//
// The work happens in two stages. Stage one (whichever binary the operator
// ran — possibly the previous release, or the one the scripts/update.sh bridge
// downloaded) picks the release tag, refuses a downgrade, and verifies the
// Sigstore signatures, SHA256SUMS and release.json. It then hands off to the CANDIDATE (`pages update --activate DIR`),
// so the code that preflights, migrates, renders the systemd unit and decides
// readiness is always the code being installed.
package update

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ElcanoTek/pages/internal/ops/install"
	"github.com/ElcanoTek/pages/internal/ops/runner"
	"github.com/ElcanoTek/pages/internal/ops/term"
	"github.com/ElcanoTek/pages/internal/version"
)

// Options configures an update. Zero hooks take production defaults.
type Options struct {
	Settings install.Settings
	Runner   runner.Runner
	Log      *term.Printer

	// FromSource says an older pages compiled the candidate from a source
	// checkout before handing it to this Activate, which refuses it.
	FromSource bool
	// Tag pins a specific release tag vYYYY.MM.DD.N (--tag / PAGES_RELEASE_TAG).
	Tag string
	// AllowDowngrade permits installing a release older than the deployed one
	// (--allow-downgrade / PAGES_ALLOW_DOWNGRADE=1).
	AllowDowngrade bool
	// CurrentVersion overrides the deployed version the tag is compared with
	// (default: what the active release's binary reports).
	CurrentVersion string
	// ReleaseBaseURL overrides DefaultBaseURL (PAGES_RELEASE_BASE_URL).
	ReleaseBaseURL string
	// ReleaseLatestURL overrides DefaultLatestURL (PAGES_RELEASE_LATEST_URL).
	ReleaseLatestURL string
	// GitHubToken optionally authenticates GitHub API requests.
	GitHubToken string
	// CosignCacheDir caches the pinned cosign binary and its TUF root.
	CosignCacheDir string
	// VerifiedStageDir points at a private staging directory already populated
	// by scripts/update.sh (PAGES_VERIFIED_STAGE_DIR); LoadVerified re-verifies
	// every signature and digest before installing.
	VerifiedStageDir string
	// Arch overrides HostArch() in tests.
	Arch string
	// HTTPClient overrides the HTTP client used by Downloader in tests.
	HTTPClient *http.Client
	// Verifier overrides the Cosign verifier in tests.
	Verifier Verifier

	// Yes skips the confirmation prompt (PAGES_UPDATE_YES=1).
	Yes bool
	// Wait waits up to 5 minutes for active staged uploads or write
	// transactions to finish before activating (PAGES_UPDATE_WAIT=1).
	Wait bool
	// Force skips the active-write blocker (PAGES_UPDATE_FORCE=1).
	Force bool
	// SkipTemplateSync skips `pages template sync` after activation.
	SkipTemplateSync bool
	// ServiceFile is the installed unit (PAGES_SERVICE_FILE).
	ServiceFile string
	// MotdFile is the login banner (PAGES_MOTD_FILE).
	MotdFile string
	// Stdin answers the prompt when Interactive.
	Stdin       io.Reader
	Interactive bool

	// Handoff runs stage two in the candidate binary. The default execs it
	// (never returning on success).
	Handoff func(ctx context.Context, binary, candidate string) error
	// Probe GETs url and reports a 2xx answer.
	Probe func(ctx context.Context, url string) bool
	// Sleep waits between readiness polls.
	Sleep func(time.Duration)
	// Rename is os.Rename (tests inject activation failures).
	Rename func(oldpath, newpath string) error
	// Now is the release-name clock.
	Now func() time.Time
	// Chown gives path to the service account (recursively for a
	// directory when recursive; the link itself for a symlink).
	Chown func(ctx context.Context, path string, recursive bool) error
	// ProcCwd resolves a process's working directory (/proc/PID/cwd): the
	// release a running service process was started from.
	ProcCwd func(pid int) (string, error)
}

func (o *Options) defaults() {
	if o.Runner == nil {
		o.Runner = runner.Default
	}
	if o.Log == nil {
		o.Log = term.New()
	}
	if o.ServiceFile == "" {
		o.ServiceFile = "/etc/systemd/system/" + install.Service
	}
	if o.MotdFile == "" {
		o.MotdFile = "/etc/motd"
	}
	if o.Stdin == nil {
		o.Stdin = os.Stdin
	}
	if o.Handoff == nil {
		o.Handoff = execHandoff
	}
	if o.Probe == nil {
		o.Probe = httpProbe
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Rename == nil {
		o.Rename = os.Rename
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Chown == nil {
		o.Chown = o.chownUser
	}
	if o.ProcCwd == nil {
		o.ProcCwd = func(pid int) (string, error) { return filepath.EvalSymlinks(fmt.Sprintf("/proc/%d/cwd", pid)) }
	}
	if o.ReleaseBaseURL == "" {
		o.ReleaseBaseURL = BaseURL()
	}
	if o.ReleaseLatestURL == "" {
		o.ReleaseLatestURL = os.Getenv("PAGES_RELEASE_LATEST_URL")
	}
	if o.CosignCacheDir == "" {
		if v := os.Getenv("PAGES_COSIGN_CACHE_DIR"); v != "" {
			o.CosignCacheDir = v
		} else {
			o.CosignCacheDir = filepath.Join(o.Settings.ReleaseRoot(), ".cosign")
		}
	}
	if o.VerifiedStageDir == "" {
		o.VerifiedStageDir = os.Getenv("PAGES_VERIFIED_STAGE_DIR")
	}
	if o.Arch == "" {
		o.Arch = HostArch()
	}
}

// Error is an update error with an operator-facing message. Reported is
// set when the message has already been printed (stage two prints it before
// its recovery lines, so the order reads like the shell updater's).
type Error struct {
	Msg      string
	Reported bool
}

func (e *Error) Error() string { return e.Msg }

// ErrSourceBuild refuses every request to build on the box.
const ErrSourceBuild = "Pages installs signed CI releases only and never builds on the box — run `pages update` (or `pages update --tag vYYYY.MM.DD.N`) without --from-source / PAGES_FROM_SOURCE"

func fail(format string, args ...any) error { return &Error{Msg: fmt.Sprintf(format, args...)} }

// precheck validates the installation before any change.
func (o *Options) precheck() error {
	s := o.Settings
	if err := s.Validate(); err != nil {
		o.Log.PlainErr(err.Error())
		return fail("invalid installation settings")
	}
	if st, err := os.Stat(s.AppDir); err != nil || !st.IsDir() {
		return fail("no installed application at %s — run bootstrap first", s.AppDir)
	}
	if st, err := os.Stat(s.EnvFile); err != nil || !st.Mode().IsRegular() {
		return fail("missing environment file %s", s.EnvFile)
	}
	// Root executes the active release (the CLI is a link to it) and the
	// candidate; the directories holding them must be root's alone.
	for _, dir := range []string{filepath.Dir(s.AppDir), s.ReleaseRoot()} {
		if !exists(dir) {
			continue
		}
		if _, err := install.TrustedDir(dir); err != nil {
			return fail("unsafe installation directory: %v — make it root-owned and not writable by other accounts", err)
		}
	}
	if isSymlink(s.AppDir) {
		target, err1 := filepath.EvalSymlinks(s.AppDir)
		root, err2 := resolveMissing(s.ReleaseRoot())
		st, err3 := os.Stat(s.SharedAssets())
		if err1 != nil || err2 != nil || !strings.HasPrefix(target, root+"/") || err3 != nil || !st.IsDir() {
			return fail("unmanaged or incomplete application symlink at %s; reconcile its release/assets layout before updating", s.AppDir)
		}
	}
	return nil
}

// Run is stage one: lock, fetch and verify the signed release, hand off.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	s := o.Settings
	if err := o.precheck(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.ReleaseRoot(), 0o755); err != nil {
		return err
	}
	lock, err := install.Lock(s.LockFile(), true)
	if err != nil {
		return fail("another Pages update is running for %s", s.AppDir)
	}
	defer func() { _ = lock.Close() }()

	tag, err := o.selectTag(ctx)
	if err != nil {
		return err
	}
	deployed := o.deployedVersion(ctx)
	if cur, ok := ParseVersion(deployed); ok && !o.AllowDowngrade && tag.Compare(cur) < 0 {
		return fail("%s: %s is older than the deployed %s (pass --allow-downgrade to roll back on purpose)", ErrDowngrade, tag, cur)
	}

	if !o.Yes && o.Interactive {
		fmt.Fprintf(o.Log.Out, "Install and activate release %s (deployed: %s)? [y/N] ", tag, deployed)
		answer, _ := bufio.NewReader(o.Stdin).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "y", "yes":
		default:
			return fail("aborted")
		}
	}

	fetched, err := o.fetchVerified(ctx, tag, deployed)
	if err != nil {
		return err
	}
	defer func() { _ = fetched.BinaryFile.Close() }()
	o.Log.Plain(fmt.Sprintf("Verified %s (commit %.12s)", tag, fetched.Manifest.Commit))

	candidate, err := os.MkdirTemp(s.ReleaseRoot(), ".candidate.")
	if err != nil {
		return err
	}
	// A successful handoff activates the candidate (or never returns); on any
	// failure nothing may be left behind.
	activated := false
	defer func() {
		if !activated {
			_ = os.RemoveAll(candidate)
		}
	}()
	if err := copyFromFD(fetched.BinaryFile, filepath.Join(candidate, install.BinaryName), fetched.BinarySHA256); err != nil {
		return fail("installing verified binary: %v — installed service untouched", err)
	}
	// The candidate stays root's: the handoff below executes its binary as
	// root, and so does every later `sudo pages …` once it is the active
	// release behind the CLI. The service account only reads and executes
	// it (0755); what it writes lives outside releases (shared assets).
	trusted, err := trustedCandidate(candidate)
	if err != nil {
		return fail("refusing to hand off to the candidate: %v", err)
	}
	// The candidate takes its own lock; release ours first so the handoff
	// never deadlocks against itself. Handoff may exec, which skips the
	// deferred cleanup: fetchVerified has already removed its staging files.
	_ = fetched.BinaryFile.Close()
	_ = lock.Close()
	if err := o.Handoff(ctx, trusted, candidate); err != nil {
		return err
	}
	activated = true
	return nil
}

func (o *Options) downloader() *Downloader {
	if o.HTTPClient != nil {
		return &Downloader{Client: o.HTTPClient, Token: o.GitHubToken}
	}
	return NewDownloader(o.GitHubToken)
}

// selectTag is the release to install: --tag, else the latest published one.
func (o *Options) selectTag(ctx context.Context) (Tag, error) {
	if o.Tag != "" {
		tag, err := ParseTag(o.Tag)
		if err != nil {
			return Tag{}, fail("%v", err)
		}
		return tag, nil
	}
	o.Log.Plain("Checking latest release")
	tag, err := o.downloader().LatestTag(ctx, o.ReleaseLatestURL)
	if err != nil {
		return Tag{}, fail("could not determine the latest release: %v", err)
	}
	return tag, nil
}

// deployedVersion is the version of the active release, asked of its binary:
// the process running this may be another one (the scripts/update.sh bridge
// runs the release it just downloaded). A binary root should not execute, or
// a legacy install without one, falls back to this process's own version.
func (o *Options) deployedVersion(ctx context.Context) string {
	if o.CurrentVersion != "" {
		return o.CurrentVersion
	}
	if bin, err := install.TrustedFile(o.Settings.Binary()); err == nil {
		out, err := runner.Output(ctx, o.Runner, runner.Cmd{Name: bin, Args: []string{"version"}})
		if f := strings.Fields(out); err == nil && len(f) >= 2 && f[0] == "pages" {
			return f[1]
		}
	}
	return version.Version
}

// fetchVerified downloads tag (or loads the stage scripts/update.sh already
// downloaded) and verifies every signature and digest. The returned open file
// is the verified binary; the staging directory is already gone.
func (o *Options) fetchVerified(ctx context.Context, tag Tag, deployed string) (*Fetched, error) {
	dl := o.downloader()
	verifier := o.Verifier
	if verifier == nil {
		cosignBin, err := EnsureCosign(ctx, dl, o.CosignCacheDir, o.Arch)
		if err != nil {
			return nil, fail("%v", err)
		}
		verifier = &Cosign{
			Bin:     cosignBin,
			Policy:  PagesPolicy(),
			TUFRoot: filepath.Join(o.CosignCacheDir, "tuf"),
		}
	}
	var fetched *Fetched
	var err error
	if o.VerifiedStageDir != "" {
		o.Log.Plain("Verifying staged release " + tag.String())
		fetched, err = LoadVerified(ctx, verifier, o.VerifiedStageDir, tag, o.Arch)
	} else {
		o.Log.Plain("Downloading and verifying release " + tag.String())
		stage, serr := os.MkdirTemp("", "pages-release-")
		if serr != nil {
			return nil, serr
		}
		defer func() { _ = os.RemoveAll(stage) }()
		fetched, err = FetchRelease(ctx, dl, verifier, FetchOptions{
			Tag:            tag,
			Arch:           o.Arch,
			Dir:            stage,
			BaseURL:        o.ReleaseBaseURL,
			Current:        deployed,
			AllowDowngrade: o.AllowDowngrade,
		})
	}
	if err != nil {
		return nil, fail("%v — installed service untouched", err)
	}
	return fetched, nil
}

// trustedCandidate makes the candidate directory and its binary 0755 and
// confirms that no other account can change either (or anything above
// them); it returns the resolved binary path to execute.
func trustedCandidate(candidate string) (string, error) {
	bin := filepath.Join(candidate, install.BinaryName)
	st, err := os.Lstat(bin)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", bin)
	}
	for _, p := range []string{candidate, bin} {
		if err := os.Chmod(p, 0o755); err != nil {
			return "", err
		}
	}
	if _, err := install.TrustedDir(candidate); err != nil {
		return "", err
	}
	return install.TrustedFile(bin)
}

// Activate is stage two, run by the candidate binary: preflight, migrate,
// switch, start, verify — or restore the predecessor.
func Activate(ctx context.Context, o Options, candidate string) (err error) {
	o.defaults()
	s := o.Settings
	if dir := os.Getenv("PAGES_UPDATE_SHIM_DIR"); strings.HasPrefix(dir, os.TempDir()+"/pages-update-") {
		_ = os.RemoveAll(dir) // the scripts/update.sh download has done its job
	}
	if err := o.precheck(); err != nil {
		_ = os.RemoveAll(candidate)
		return err
	}
	root, _ := resolveMissing(s.ReleaseRoot())
	if c, cerr := resolveMissing(candidate); cerr != nil || filepath.Dir(c) != root || !strings.HasPrefix(filepath.Base(c), ".candidate.") {
		return fail("refusing to activate %s: not a candidate under %s", candidate, s.ReleaseRoot())
	}
	if o.FromSource {
		_ = os.RemoveAll(candidate)
		return fail("%s; installed service untouched", ErrSourceBuild)
	}
	if _, err := trustedCandidate(candidate); err != nil {
		_ = os.RemoveAll(candidate)
		return fail("refusing to activate %s: %v", candidate, err)
	}
	lock, lerr := install.Lock(s.LockFile(), true)
	if lerr != nil {
		return fail("another Pages update is running for %s", s.AppDir)
	}
	defer lock.Close()

	a := &activation{o: &o, candidate: candidate}
	defer func() { err = a.cleanup(err) }()
	return a.run(ctx)
}

type activation struct {
	o                                      *Options
	candidate, release, previous, recovery string
	switching                              bool
	nextLink                               string
}

// appCommand runs argv as the service account with the service environment,
// from directory — the way the service itself sees its configuration.
func (o *Options) appCommand(ctx context.Context, directory string, argv ...string) error {
	script := `env_file="$1"; directory="$2"; shift 2
set -a; . "$env_file"; set +a
export PAGES_ENV=production
cd "$directory"
exec "$@"`
	args := append([]string{"-u", o.Settings.AppUser, "--", "bash", "-c", script, "_", o.Settings.EnvFile, directory}, argv...)
	_, err := o.Runner.Run(ctx, runner.Cmd{Name: "runuser", Args: args, Stdout: o.Log.Out, Stderr: o.Log.Err})
	return err
}

func (a *activation) run(ctx context.Context) error {
	o, s := a.o, a.o.Settings
	bin := filepath.Join(a.candidate, install.BinaryName)
	if err := o.appCommand(ctx, a.candidate, bin, "preflight"); err != nil {
		return fail("release preflight failed — installed service untouched")
	}
	if err := o.appCommand(ctx, a.candidate, bin, "check-migrations"); err != nil {
		return fail("migration compatibility check failed — installed service untouched")
	}
	now := o.Now()

	// Snapshot the small installed control files and inspect the active
	// installation before fencing writes or running migrations.
	// Release contents are retained; mutable paths live outside releases.
	var err error
	if a.recovery, err = os.MkdirTemp(s.ReleaseRoot(), ".recovery."); err != nil {
		return err
	}
	for _, f := range [][2]string{{o.ServiceFile, "service"}, {s.CLITarget, "cli"}} {
		if _, err := os.Lstat(f[0]); err == nil {
			if err := install.CopyPreserving(f[0], filepath.Join(a.recovery, f[1])); err != nil {
				return err
			}
		}
	}
	legacy := !isSymlink(s.AppDir)
	if legacy {
		a.previous = filepath.Join(s.ReleaseRoot(), install.ReleaseName("legacy", now))
		if exists(s.SharedAssets()) {
			return fail("%s already exists; reconcile it before converting the legacy install", s.SharedAssets())
		}
		if exists(s.SharedEnv()) {
			return fail("%s already exists; reconcile it before converting the legacy install", s.SharedEnv())
		}
	} else if a.previous, err = filepath.EvalSymlinks(s.AppDir); err != nil {
		return err
	}

	if !o.Force {
		// Fence admission of new writes ("draining") while allowing already-
		// started staged uploads to finish, wait for active work to drain,
		// then lock out all remaining writes ("quiesced") across migrations
		// and shutdown.
		if err := install.WriteFileAtomic(s.DrainFile(), []byte("draining\n"), 0o644); err != nil {
			return err
		}
		idleArgs := []string{bin, "check-idle"}
		if o.Wait {
			idleArgs = append(idleArgs, "--wait")
		}
		if err := o.appCommand(ctx, a.candidate, idleArgs...); err != nil {
			return fail("active write in progress — installed service untouched (retry once the write finishes, pass --wait, or pass --force)")
		}
		if err := install.WriteFileAtomic(s.DrainFile(), []byte("quiesced\n"), 0o644); err != nil {
			return err
		}
		if err := o.appCommand(ctx, a.candidate, bin, "check-idle"); err != nil {
			return fail("active write in progress — installed service untouched (retry once the write finishes, pass --wait, or pass --force)")
		}
	}
	if err := o.appCommand(ctx, a.candidate, bin, "migrate"); err != nil {
		return fail("migrations failed — installed service untouched")
	}
	a.release = filepath.Join(s.ReleaseRoot(), install.ReleaseName(version.Version, now))
	if err := o.Rename(a.candidate, a.release); err != nil {
		return err
	}
	a.candidate = ""

	o.Log.Plain("Activating " + a.release)
	a.switching = true
	// A failed stop can leave the old process serving: switching the link
	// and control files under it would make the later start a no-op and let
	// the old process's readiness pass for the new release.
	if err := o.systemctl(ctx, "stop", install.Service); err != nil {
		return fail("could not stop %s (%v) — active release not switched", install.Service, err)
	}
	_ = os.Remove(s.DrainFile())
	if legacy {
		if err := o.Rename(s.AppDir, a.previous); err != nil {
			return err
		}
		if exists(filepath.Join(a.previous, "assets")) {
			if err := o.Rename(filepath.Join(a.previous, "assets"), s.SharedAssets()); err != nil {
				return err
			}
		} else if err := os.Mkdir(s.SharedAssets(), 0o755); err != nil {
			return err
		}
		if err := os.Symlink(s.SharedAssets(), filepath.Join(a.previous, "assets")); err != nil {
			return err
		}
		if exists(filepath.Join(a.previous, ".env")) {
			if err := o.Rename(filepath.Join(a.previous, ".env"), s.SharedEnv()); err != nil {
				return err
			}
			if err := os.Symlink(s.SharedEnv(), filepath.Join(a.previous, ".env")); err != nil {
				return err
			}
		}
	}
	if err := os.Symlink(s.SharedAssets(), filepath.Join(a.release, "assets")); err != nil {
		return err
	}
	if exists(s.SharedEnv()) {
		if err := os.Symlink(s.SharedEnv(), filepath.Join(a.release, ".env")); err != nil {
			return err
		}
	}
	if err := o.Chown(ctx, s.SharedAssets(), false); err != nil {
		return err
	}
	if err := o.Chown(ctx, filepath.Join(a.release, "assets"), false); err != nil {
		return err
	}
	if err := a.switchLink(a.release); err != nil {
		return err
	}
	unit, err := s.RenderService()
	if err != nil {
		return err
	}
	if err := install.WriteFileAtomic(o.ServiceFile, []byte(unit), 0o644); err != nil {
		return err
	}
	if err := install.SymlinkAtomic(s.Binary(), s.CLITarget); err != nil {
		return err
	}
	if err := o.systemctl(ctx, "daemon-reload"); err != nil {
		return fail("systemctl daemon-reload failed (%v) — the new unit was not loaded", err)
	}
	if err := o.systemctl(ctx, "start", install.Service); err != nil {
		return fail("new release failed to start")
	}
	if !a.ready(ctx) {
		return fail("new release failed readiness")
	}
	if err := a.servingRelease(ctx); err != nil {
		return err
	}
	if err := install.SymlinkAtomic(a.previous, filepath.Join(s.ReleaseRoot(), "previous")); err != nil {
		return err
	}
	a.switching = false
	o.Log.Plain(fmt.Sprintf("Pages ready on :%s; previous release retained at %s", s.Port, a.previous))
	o.Log.Plain("Installed control-file backup retained at " + a.recovery)

	if !o.SkipTemplateSync {
		if err := o.appCommand(ctx, s.AppDir, s.Binary(), "template", "sync"); err != nil {
			o.Log.PlainErr("template sync reported problems; previous revisions remain current")
		}
	}
	a.syncMotd()
	o.Log.Plain("update complete")
	return nil
}

// syncMotd keeps the login banner in sync with the deploy/motd embedded in
// this binary: boxes bootstrapped before the banner existed kept the image's
// motd. Nonfatal, the release is already active.
func (a *activation) syncMotd() {
	o := a.o
	want, err := install.Motd()
	if err != nil {
		return
	}
	if have, err := os.ReadFile(o.MotdFile); err == nil && string(have) == want {
		return
	}
	if err := install.WriteFileAtomic(o.MotdFile, []byte(want), 0o644); err != nil {
		o.Log.PlainErr("could not install the login banner to " + o.MotdFile)
		return
	}
	o.Log.Plain("motd installed/refreshed")
}

func (a *activation) switchLink(target string) error {
	s := a.o.Settings
	a.nextLink = fmt.Sprintf("%s.next.%d", s.AppDir, os.Getpid())
	_ = os.Remove(a.nextLink)
	if err := os.Symlink(target, a.nextLink); err != nil {
		return err
	}
	if err := a.o.Rename(a.nextLink, s.AppDir); err != nil {
		return err
	}
	return nil
}

// ready polls readiness of the release now behind APP_DIR. A predecessor
// from before /readyz existed answers only /healthz; then the NEW release's
// bounded database readiness probe (`pages ready-check`) stands in for the
// schema half.
func (a *activation) ready(ctx context.Context) bool {
	o, s := a.o, a.o.Settings
	endpoint := "readyz"
	if !exists(filepath.Join(s.AppDir, install.BinaryName)) && !exists(filepath.Join(s.AppDir, "lib", "readiness.js")) {
		endpoint = "healthz"
	}
	url := fmt.Sprintf("http://127.0.0.1:%s/%s", s.Port, endpoint)
	for attempt := 0; attempt < 10; attempt++ {
		if o.Probe(ctx, url) {
			if endpoint == "readyz" {
				return true
			}
			if a.release != "" && o.appCommand(ctx, a.release, filepath.Join(a.release, install.BinaryName), "ready-check") == nil {
				return true
			}
		}
		o.Sleep(time.Second)
	}
	return false
}

// servingRelease confirms the service's main process runs the new release:
// a start that was a no-op on a process left over from the predecessor would
// otherwise pass readiness on the old code. A definite mismatch fails; an
// unreadable MainPID or cwd is left to readiness, which has already passed.
func (a *activation) servingRelease(ctx context.Context) error {
	pid, running, known := a.mainProcessDir(ctx)
	if !known {
		return nil
	}
	want, err := filepath.EvalSymlinks(a.release)
	if err != nil {
		want = a.release
	}
	if running != want {
		return fail("%s (pid %d) still runs %s, not the new release %s", install.Service, pid, running, a.release)
	}
	return nil
}

// mainProcessDir is the service's MainPID and that process's working
// directory; known is false when either cannot be read.
func (a *activation) mainProcessDir(ctx context.Context) (pid int, dir string, known bool) {
	out, err := runner.Output(ctx, a.o.Runner, runner.Cmd{Name: "systemctl", Args: []string{"show", "-p", "MainPID", "--value", install.Service}})
	if err != nil {
		return 0, "", false
	}
	if pid, err = strconv.Atoi(out); err != nil || pid <= 0 {
		return 0, "", false
	}
	if dir, err = a.o.ProcCwd(pid); err != nil || dir == "" {
		return 0, "", false
	}
	return pid, dir, true
}

func (a *activation) restoreFile(name, target string) error {
	src := filepath.Join(a.recovery, name)
	if _, err := os.Lstat(src); err == nil {
		return install.CopyPreserving(src, target)
	}
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// cleanup restores the predecessor when the failure happened after the
// service was stopped, and always removes an unconsumed candidate.
func (a *activation) cleanup(result error) error {
	o, s := a.o, a.o.Settings
	ctx := context.Background()
	_ = os.Remove(s.DrainFile())
	if result != nil {
		o.Log.PlainErr(result.Error())
	}
	if a.switching {
		o.Log.PlainErr("update failed; restoring the previous compatible release")
		restored := true
		if err := o.systemctl(ctx, "stop", install.Service); err != nil {
			o.Log.PlainErr(fmt.Sprintf("could not stop %s: %v", install.Service, err))
			restored = false
		}
		if st, err := os.Stat(a.previous); err == nil && st.IsDir() {
			// Repair the first legacy conversion if it failed between moving
			// a mutable path and installing its shared symlink.
			for _, l := range [][2]string{{s.SharedAssets(), "assets"}, {s.SharedEnv(), ".env"}} {
				if link := filepath.Join(a.previous, l[1]); exists(l[0]) && !lexists(link) {
					if err := os.Symlink(l[0], link); err != nil {
						o.Log.PlainErr("could not relink " + link + ": " + err.Error())
						restored = false
					}
				}
			}
			if a.nextLink != "" {
				_ = os.Remove(a.nextLink)
			}
			if err := a.switchLink(a.previous); err != nil {
				o.Log.PlainErr("could not switch back to " + a.previous + ": " + err.Error())
				restored = false
			}
		}
		if a.recovery != "" {
			for _, f := range [][2]string{{"service", o.ServiceFile}, {"cli", s.CLITarget}} {
				if err := a.restoreFile(f[0], f[1]); err != nil {
					o.Log.PlainErr("could not restore " + f[1] + ": " + err.Error())
					restored = false
				}
			}
		}
		if err := o.systemctl(ctx, "daemon-reload"); err != nil {
			o.Log.PlainErr(fmt.Sprintf("systemctl daemon-reload failed: %v", err))
			restored = false
		}
		// Start regardless (best effort), but only a fully restored install
		// — after a successful stop, so the started process is known to be
		// the predecessor rather than whatever kept running — is reported
		// as recovered.
		started := o.systemctl(ctx, "start", install.Service) == nil && a.ready(ctx)
		if restored && started {
			o.Log.PlainErr("previous release is ready again; the update failed and was not committed")
		} else {
			o.Log.PlainErr(fmt.Sprintf("automatic recovery needs operator attention; predecessor=%s; configuration backup=%s", a.previous, a.recovery))
		}
	}
	if !a.switching && a.recovery != "" {
		_ = os.RemoveAll(a.recovery)
	}
	if a.candidate != "" {
		_ = os.RemoveAll(a.candidate)
	}
	if a.nextLink != "" {
		_ = os.Remove(a.nextLink)
	}
	if result != nil {
		return &Error{Msg: result.Error(), Reported: true}
	}
	return nil
}

func (o *Options) systemctl(ctx context.Context, args ...string) error {
	_, err := o.Runner.Run(ctx, runner.Cmd{Name: "systemctl", Args: args, Stdout: o.Log.Out, Stderr: o.Log.Err})
	return err
}

func (o *Options) chownUser(ctx context.Context, path string, recursive bool) error {
	args := []string{}
	if recursive {
		args = append(args, "-R")
	} else {
		args = append(args, "-h")
	}
	args = append(args, o.Settings.AppUser+":"+o.Settings.AppUser, path)
	_, err := o.Runner.Run(ctx, runner.Cmd{Name: "chown", Args: args})
	return err
}

func execHandoff(_ context.Context, binary, candidate string) error {
	env := append(os.Environ(), "PAGES_UPDATE_YES=1")
	return syscall.Exec(binary, []string{binary, "update", "--activate", candidate}, env)
}

func httpProbe(ctx context.Context, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func isSymlink(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode()&os.ModeSymlink != 0
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func lexists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// resolveMissing is `readlink -m`: the path with every existing prefix's
// symlinks resolved.
func resolveMissing(p string) (string, error) {
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r, nil
	}
	parent, err := resolveMissing(filepath.Dir(p))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(p)), nil
}
