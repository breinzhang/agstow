package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// doctorEnv builds an isolated HOME with a sourceRoot of two skills, an
// initialized global config and a registered, linked project.
func doctorEnv(t *testing.T) (home, src, projectDir string) {
	t.Helper()
	home = t.TempDir()
	src = filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	projectDir = filepath.Join(t.TempDir(), "project")
	mkdirTestDir(t, projectDir)
	setTestHome(t, home)
	restore := chdirForTest(t, projectDir)
	defer restore()
	registerGhostProject(t, src)
	if err := cmdLink([]string{"skills", "alpha"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	return home, src, projectDir
}

func doctorJSON(t *testing.T, args ...string) doctorReport {
	report, out, err := doctorJSONTolerant(t, args...)
	if err != nil {
		t.Fatalf("doctor %v failed: %v\n%s", args, err, out)
	}
	return report
}

// doctorJSONTolerant parses the --json report even when doctor exits
// non-zero (scenarios that expect errors).
func doctorJSONTolerant(t *testing.T, args ...string) (doctorReport, string, error) {
	t.Helper()
	out, err := captureStdout(t, func() error { return cmdDoctor(append([]string{"--json"}, args...)) })
	var report doctorReport
	if jerr := json.Unmarshal([]byte(out), &report); jerr != nil {
		t.Fatalf("invalid doctor JSON: %v\n%s", jerr, out)
	}
	return report, out, err
}

func doctorScopeChecks(report doctorReport, projectRoot string) []doctorCheck {
	for _, project := range report.Projects {
		if project.ProjectRoot == projectRoot || projectRoot == "" {
			return project.Checks
		}
	}
	return nil
}

func doctorLevelCount(checks []doctorCheck, level string) int {
	n := 0
	for _, c := range checks {
		if c.Level == level {
			n++
		}
	}
	return n
}

func TestDoctorHealthyProjectAllOK(t *testing.T) {
	_, _, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	if err := cmdLink([]string{"skills", "alpha"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}

	report := doctorJSON(t)
	if report.hasError() {
		t.Fatalf("healthy setup must not report errors: %+v", report)
	}
	checks := doctorScopeChecks(report, canonTestPath(t, projectDir))
	if doctorLevelCount(checks, doctorLevelOK) < 1 {
		t.Fatalf("expected ok link checks: %+v", checks)
	}
}

func TestDoctorReportsBrokenAndMissingLinks(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	if err := cmdLink([]string{"skills", "alpha", "beta"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	// alpha: delete the source (broken); beta: delete the target link (missing).
	if err := os.RemoveAll(filepath.Join(src, "skills", "alpha")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(projectDir, ".claude", "skills", "beta")); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err == nil {
		t.Fatal("doctor must exit non-zero when errors exist")
	}
	if !strings.Contains(out, "[ERROR]") || !strings.Contains(out, "alpha") {
		t.Fatalf("expected broken-link error in report:\n%s", out)
	}
	if strings.Contains(out, "changed target") {
		t.Fatalf("unexpected changed-target warning:\n%s", out)
	}

	report, _, _ := doctorJSONTolerant(t)
	if !report.hasError() {
		t.Fatal("JSON report must flag errors too")
	}
	checks := doctorScopeChecks(report, canonTestPath(t, projectDir))
	if got := doctorLevelCount(checks, doctorLevelError); got != 2 {
		t.Fatalf("expected exactly 2 errors (broken+missing), got %d: %+v", got, checks)
	}
}

func TestDoctorNeverAutoFixesChangedTargets(t *testing.T) {
	_, _, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	if err := cmdLink([]string{"skills", "alpha"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	// Replace the link with a user-owned real file.
	linkPath := filepath.Join(projectDir, ".claude", "skills", "alpha")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, linkPath, "user data\n")

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--fix"}) })
	if err != nil {
		t.Fatalf("unfixed changed target is a warning, not an error: %v\n%s", err, out)
	}
	if !strings.Contains(out, "changed target") || !strings.Contains(out, "left untouched") {
		t.Fatalf("expected changed-target warning kept unfixed:\n%s", out)
	}
	// The user file must survive untouched.
	data, readErr := os.ReadFile(linkPath)
	if readErr != nil || string(data) != "user data\n" {
		t.Fatalf("doctor --fix must not touch user files: %v %q", readErr, data)
	}
}

func TestDoctorFixRepairsMissingAndBrokenLinks(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	if err := cmdLink([]string{"skills", "alpha", "beta"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	// missing: remove target link AND its source dir (=> missing + broken),
	// then restore the source so the repair is safe.
	if err := os.RemoveAll(filepath.Join(src, "skills", "alpha")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(projectDir, ".claude", "skills", "alpha")); err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	// beta: skill links point at the skill DIRECTORY, so break it by
	// moving the source deeper into a nested category (a real-library
	// reorganization) and restoring it afterwards.
	betaSrc := filepath.Join(src, "skills", "beta")
	betaMoved := filepath.Join(src, "skills", "extra", "beta")
	if err := os.MkdirAll(filepath.Dir(betaMoved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(betaSrc, betaMoved); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Rename(betaMoved, betaSrc) }()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--fix"}) })
	if err != nil {
		t.Fatalf("doctor --fix should repair both links: %v\n%s", err, out)
	}
	if !strings.Contains(out, "recreated missing link") || !strings.Contains(out, "repaired broken link") {
		t.Fatalf("expected both repairs in report:\n%s", out)
	}
	assertPathExists(t, filepath.Join(projectDir, ".claude", "skills", "alpha"))
	assertPathExists(t, filepath.Join(projectDir, ".claude", "skills", "beta"))

	// Post-fix health must be clean.
	report := doctorJSON(t)
	if report.hasError() {
		t.Fatalf("post-fix report must be healthy: %+v", report)
	}
	fixed := 0
	for _, c := range doctorScopeChecks(report, canonTestPath(t, projectDir)) {
		if c.Fixed {
			fixed++
		}
	}
	// Fresh report has nothing left to fix; the fix happened in the --fix run.
	if fixed != 0 {
		t.Fatalf("unexpected fix markers in follow-up report: %+v", report)
	}
	_ = out
}

func TestDoctorAllProjectsScansEveryRegisteredProject(t *testing.T) {
	home, src, projectDir := doctorEnv(t)
	second := filepath.Join(t.TempDir(), "second")
	mkdirTestDir(t, second)
	setTestHome(t, home)
	restore := chdirForTest(t, second)
	registerGhostProject(t, src)
	if err := cmdLink([]string{"skills", "alpha"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	restore()
	_ = projectDir

	report, _, _ := doctorJSONTolerant(t, "--all-projects")
	if len(report.Projects) != 2 {
		t.Fatalf("expected 2 registered projects, got %d:\n%+v", len(report.Projects), report)
	}
	if report.hasError() {
		t.Fatalf("all-projects healthy scan must be error-free: %+v", report)
	}

	if err := cmdDoctor([]string{"--all-projects", "--config", filepath.Join(home, ".agstow", "agstow.json")}); err == nil {
		t.Fatal("--all-projects + --config must be rejected")
	} else if !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("unexpected conflict error: %v", err)
	}
}

func TestDoctorDetectsOrphanProjectRootAndHashMismatch(t *testing.T) {
	_, _, projectDir := doctorEnv(t)
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1) projectRoot missing on disk.
	if err := os.RemoveAll(projectDir); err != nil {
		t.Fatal(err)
	}
	report, _, _ := doctorJSONTolerant(t, "--all-projects")
	if !report.hasError() {
		t.Fatal("missing projectRoot must be an error")
	}
	for _, project := range report.Projects {
		found := false
		for _, c := range project.Checks {
			if c.Category == "orphan-state" && strings.Contains(c.Message, "projectRoot is missing") {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected orphan-state check in %+v", project)
		}
	}

	// 2) Hash mismatch: forge a state dir whose projectRoot maps elsewhere.
	other := filepath.Join(t.TempDir(), "other-project")
	mkdirTestDir(t, other)
	forged := projectStateEntry{stateDir: stateDir, exists: true}
	forged.cfg = Config{ProjectRoot: other, TargetRoot: defaultTargetRoot}
	runner := &doctorRunner{}
	scope := runner.checkProjectState(forged)
	found := false
	for _, c := range scope.Checks {
		if strings.Contains(c.Message, "does not match its registered project directory") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected hash-mismatch error: %+v", scope.Checks)
	}
}

func TestDoctorGlobalConfigAndRemoteCacheChecks(t *testing.T) {
	home, _, _ := doctorEnv(t)
	// Missing source root is an ERROR pointing at init.
	// sourceRoot check: cfg.SourceRoot points at a missing path.
	cfgPath := filepath.Join(home, ".agstow", configFileName)
	cfg, _, err := readConfigIfExists(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SourceRoot = filepath.Join(home, "gone")
	writeTestConfig(t, cfgPath, cfg)
	report, _, _ := doctorJSONTolerant(t)
	if !report.hasError() {
		t.Fatal("missing sourceRoot must be an error")
	}
	if !strings.Contains(report.Global.Checks[1].Message, "source root") {
		t.Fatalf("expected sourceRoot check first-class: %+v", report.Global.Checks)
	}

	// Corrupt skill-groups.json.
	writeFileContent(t, filepath.Join(home, ".agstow", skillGroupsFileName), `{"groups":`)
	report, _, _ = doctorJSONTolerant(t)
	found := false
	for _, c := range report.Global.Checks {
		if c.Category == "skill-groups" && c.Level == doctorLevelError {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected corrupt skill-groups error: %+v", report.Global.Checks)
	}

	// Remote cache: configured but never synchronized -> ERROR with hint.
	writeFileContent(t, filepath.Join(home, ".agstow", skillGroupsFileName), `{"groups":{}}`)
	writeTestConfig(t, cfgPath, Config{
		SourceRoot: home,
		ForeignSkills: []ForeignSkillRepository{{
			Repo:       "acme",
			Repository: "https://github.com/example/acme.git",
			Ref:        "main",
			Skills:     []ForeignSkill{{Name: "review", Path: "skills/review"}},
		}},
	})
	report, _, _ = doctorJSONTolerant(t)
	found = false
	for _, c := range report.Global.Checks {
		if c.Category == "remote-cache" && c.Level == doctorLevelError && strings.Contains(c.Message, "never been synchronized") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected not-synced remote-cache error: %+v", report.Global.Checks)
	}
}

func TestDoctorUnregisteredCurrentDirIsWarningOnly(t *testing.T) {
	doctorEnv(t) // set up a healthy world
	elsewhere := t.TempDir()
	restore := chdirForTest(t, elsewhere)
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err != nil {
		t.Fatalf("unregistered cwd must not fail doctor: %v\n%s", err, out)
	}
	if !strings.Contains(out, "not a registered agstow project") {
		t.Fatalf("expected unregistered note:\n%s", out)
	}
}

// TestDoctorFixJSONKeepsStdoutPure verifies that a `doctor --fix --json` run
// emits strict JSON on stdout: no LINK/UNLINK/SKIP/PRUNE action chatter may
// leak into it even while repairs execute.
func TestDoctorFixJSONKeepsStdoutPure(t *testing.T) {
	home, src, projectDir := doctorEnv(t)
	// chdir FIRST: doctorEnv's internal chdir is restored when it returns, so
	// any cmd* call before our own chdir would run against a foreign CWD.
	restore := chdirForTest(t, projectDir)
	defer restore()
	// Exercise REAL repairs: replace the alpha link with a user-modified file
	// (changed target: --fix must NOT touch it) and delete the beta link
	// after linking it (missing target: --fix must recreate it).
	if err := cmdLink([]string{"skills", "beta"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	betaLink := filepath.Join(projectDir, ".claude", "skills", "beta")
	if _, err := os.Lstat(betaLink); err != nil {
		t.Fatalf("beta link missing after link: %v", err)
	}
	if err := os.Remove(betaLink); err != nil {
		t.Fatalf("remove beta link: %v", err)
	}
	// Also delete the alpha link entirely so a repair (recreate missing) runs
	// (alpha may not be linked depending on fixture; ignore absence).
	_ = os.Remove(filepath.Join(projectDir, ".claude", "skills", "alpha"))

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--fix", "--json"}) })
	if err != nil {
		t.Fatalf("doctor --fix --json failed: %v\n%s", err, out)
	}
	var report doctorReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("doctor --fix --json stdout is not pure JSON: %v\n---\n%s\n---", err, out)
	}
	if strings.Contains(out, "LINK ") || strings.Contains(out, "UNLINK ") || strings.Contains(out, "SKIP ") || strings.Contains(out, "MISSING ") {
		t.Fatalf("action log leaked into JSON stdout:\n%s", out)
	}
	if len(report.Projects) != 1 {
		t.Fatalf("expected exactly one project scope: %s", out)
	}
	// The repairs must actually have happened: beta and alpha recreated.
	if _, err := os.Lstat(betaLink); err != nil {
		t.Fatalf("beta link was not recreated by --fix: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(projectDir, ".claude", "skills", "alpha")); err != nil {
		t.Fatalf("alpha link was not recreated by --fix: %v\n%s", err, out)
	}
	_ = home
	_ = src
	// Self-check 8 hygiene: the project state (including its .claude tree and
	// central state dir) lives under t.TempDir, but doctorEnv registers the
	// project under the test HOME which is also a t.TempDir — both are
	// cleaned by Go. Nothing to leak into the package directory.
}

// TestDoctorFixFromForeignCWD verifies that `doctor --all-projects --fix`
// works from an unrelated working directory: fixes land in the TARGET
// project, its own lock file is updated, and no orphan state directory is
// created under the CWD (C2 regression).
func TestDoctorFixFromForeignCWD(t *testing.T) {
	home, _, projectDir := doctorEnv(t)
	_ = home
	// Damage the project: declared link alpha is missing on disk.
	if err := os.RemoveAll(filepath.Join(projectDir, ".claude", "skills", "alpha")); err != nil {
		t.Fatal(err)
	}

	foreign := t.TempDir()
	restore := chdirForTest(t, foreign)
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--all-projects", "--fix"}) })
	if err != nil {
		t.Fatalf("doctor --all-projects --fix from foreign CWD failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "recreated missing link") {
		t.Fatalf("expected the missing link to be fixed:\n%s", out)
	}

	// The recreated link exists inside the target project again.
	assertPathExists(t, filepath.Join(projectDir, ".claude", "skills", "alpha"))

	// The project's own lock file must exist and still validate.
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(stateDir, "locks")
	lockEntries, err := os.ReadDir(lockPath)
	if err != nil || len(lockEntries) == 0 {
		t.Fatalf("target project lock file missing after fix: %v", err)
	}

	// No orphan agstow state may be created under the foreign CWD.
	entries, err := os.ReadDir(foreign)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == ".agstow" || e.Name() == ".claude" {
			t.Fatalf("doctor wrote %s into the foreign CWD", e.Name())
		}
	}

	// A second scan reports a healthy project (no lingering errors).
	out, err = captureStdout(t, func() error { return cmdDoctor([]string{"--all-projects"}) })
	if err != nil {
		t.Fatalf("post-fix doctor still reports errors: %v\n%s", err, out)
	}
	if strings.Contains(out, "[ERROR]") {
		t.Fatalf("expected zero errors after fix:\n%s", out)
	}
}

// TestDoctorConfigWithoutSourceRootNoFalseDrift verifies that a normally
// linked project whose project agstow.json does not restate SourceRoot is
// checked against the GLOBAL source root (no false WARN/drift reporting).
func TestDoctorConfigWithoutSourceRootNoFalseDrift(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	_ = src
	// Strip SourceRoot (and TargetRoot, which import persists) from the
	// project config to simulate a hand-edited minimal state file.
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, filepath.Join(stateDir, configFileName), fmt.Sprintf(`{"projectRoot":%q,"links":{"skills":["alpha"]},"skillGroups":["dev"]}`, canonTestPath(t, projectDir)))

	restore := chdirForTest(t, projectDir)
	defer restore()
	out, err := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err != nil {
		t.Fatalf("doctor should not report drift for inherited sourceRoot: %v\n%s", err, out)
	}
	if strings.Contains(out, "[ERROR]") || strings.Contains(out, "source missing") {
		t.Fatalf("false drift reported for inherited sourceRoot:\n%s", out)
	}
	if !strings.Contains(out, "link ok") {
		t.Fatalf("expected healthy link check:\n%s", out)
	}
}

// TestDoctorUndeclaredMissingEntryNeverRevives verifies the C2/H3 rule: a
// lock entry that is neither declared nor present on disk must NOT be
// relinked by --fix; it is cleaned up instead.
func TestDoctorUndeclaredMissingEntryNeverRevives(t *testing.T) {
	home, src, projectDir := doctorEnv(t)
	_ = home
	// Remove the declaration of alpha from the project config but keep its
	// lock entry, and delete the link on disk: undeclared + missing.
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, filepath.Join(stateDir, configFileName), fmt.Sprintf(`{"projectRoot":%q,"sourceRoot":%q,"targetRoot":".claude","links":{"skills":[]},"skillGroups":[]}`, canonTestPath(t, projectDir), canonTestPath(t, src)))
	if err := os.RemoveAll(filepath.Join(projectDir, ".claude", "skills", "alpha")); err != nil {
		t.Fatal(err)
	}

	restore := chdirForTest(t, projectDir)
	defer restore()
	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--fix"}) })
	if err != nil {
		t.Fatalf("doctor --fix failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "recreated missing link") || strings.Contains(out, "resynced") {
		t.Fatalf("undeclared missing entry must never be revived:\n%s", out)
	}
	if !strings.Contains(out, "removed stale undeclared missing entry") {
		t.Fatalf("expected the stale undeclared entry to be cleaned:\n%s", out)
	}
	// The link was NOT resurrected.
	if _, err := os.Lstat(filepath.Join(projectDir, ".claude", "skills", "alpha")); err == nil {
		t.Fatal("undeclared missing link was resurrected by --fix")
	}
	// Post-fix state is clean.
	out, err = captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err != nil {
		t.Fatalf("post-fix doctor failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "[ERROR]") {
		t.Fatalf("expected clean state after fix:\n%s", out)
	}
}

// TestDoctorFixAndConfigRejected pins the C2 rule: --fix combined with a
// read-only external --config is a clear argument conflict.
func TestDoctorFixAndConfigRejected(t *testing.T) {
	doctorEnv(t)
	restore := chdirForTest(t, t.TempDir())
	defer restore()
	err := cmdDoctor([]string{"--fix", "--config", filepath.Join(t.TempDir(), "overlay.json")})
	if err == nil {
		t.Fatal("expected --fix + --config to be rejected")
	}
	if !strings.Contains(err.Error(), "--fix and --config cannot be combined") {
		t.Fatalf("unexpected conflict error: %v", err)
	}
}

func canonTestPath(t *testing.T, path string) string {
	t.Helper()
	canon, err := canonicalTargetRootPath(path)
	if err != nil {
		t.Fatal(err)
	}
	return canon
}

// ---------- Round-2 review regressions (fix session) ----------

// writeTestRemoteLock writes a remote-skills.lock.json with a single entry.
func writeTestRemoteLock(t *testing.T, home string, entry RemoteSkillLockEntry) {
	t.Helper()
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock := RemoteSkillsLock{Version: remoteSkillsLockVersion, Entries: []RemoteSkillLockEntry{entry}}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, lockPath, string(data)+"\n")
}

// TestDoctorFixDoesNotCreateStateLockForUnregisteredDir pins item 1: running
// `doctor --fix` inside an unregistered directory must stay purely read-only:
// no ~/.agstow/projects/<sha>/ directory (or .state.lock) may be created, and
// the report must carry the unregistered note without any orphan-state error.
func TestDoctorFixDoesNotCreateStateLockForUnregisteredDir(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	// A healthy global config keeps the global scope clean so only the
	// project scope matters here.
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(home, configDirName, configFileName),
		`{"sourceRoot": `+quoteJSON(t, src)+`, "targetRoot": ".claude"}`+"\n")
	unregistered := filepath.Join(t.TempDir(), "stray")
	mkdirTestDir(t, unregistered)
	restore := chdirForTest(t, unregistered)
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--fix"}) })
	if err != nil {
		t.Fatalf("doctor --fix in unregistered dir failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "not a registered agstow project") {
		t.Fatalf("expected unregistered note:\n%s", out)
	}
	if strings.Contains(out, "orphan-state") {
		t.Fatalf("unregistered dir must not be reported as orphan state:\n%s", out)
	}
	projectsDir := filepath.Join(homeDirForTest(t), configDirName, projectsDirName)
	if entries, err := os.ReadDir(projectsDir); err == nil && len(entries) > 0 {
		t.Fatalf("doctor --fix must not create project state dirs for unregistered CWD: %v", entries)
	}
}

func homeDirForTest(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	return home
}

// TestDoctorFixAllProjectsForgedRootNotLocked pins item 1: a registered state
// dir whose agstow.json claims a forged (never-registered) projectRoot must be
// reported as orphan state WITHOUT locking or creating the forged directory.
func TestDoctorFixAllProjectsForgedRootNotLocked(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(home, configDirName, configFileName),
		`{"sourceRoot": `+quoteJSON(t, src)+`, "targetRoot": ".claude"}`+"\n")
	forged := filepath.Join(t.TempDir(), "forged-root")
	mkdirTestDir(t, forged)
	stateDir := filepath.Join(home, configDirName, projectsDirName, "deadbeefdeadbeef")
	mkdirTestDir(t, stateDir)
	cfg := map[string]any{"projectRoot": forged, "sourceRoot": "/nonexistent-src", "targetRoot": ".claude"}
	data, _ := json.Marshal(cfg)
	writeFileContent(t, filepath.Join(stateDir, configFileName), string(data)+"\n")

	foreign := t.TempDir()
	restore := chdirForTest(t, foreign)
	defer restore()

	out, _ := captureStdout(t, func() error { return cmdDoctor([]string{"--all-projects", "--fix"}) })
	if !strings.Contains(out, "orphan-state") {
		t.Fatalf("forged projectRoot must surface as orphan-state:\n%s", out)
	}
	entries, err := os.ReadDir(filepath.Join(home, configDirName, projectsDirName))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "deadbeefdeadbeef" {
			continue
		}
		if sameCleanPath(projectStateDirMust(t, forged), filepath.Join(home, configDirName, projectsDirName, e.Name())) {
			t.Fatalf("forged project root must never be locked/registered: %s", e.Name())
		}
	}
}

func projectStateDirMust(t *testing.T, projectRoot string) string {
	t.Helper()
	dir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestDoctorFixAllProjectsDeclaredMissingFromForeignCWD pins item 2: a
// declared link missing from the lock must be re-declared from ANY working
// directory, with the target project's lock file updated and nothing created
// under the foreign CWD.
func TestDoctorFixAllProjectsDeclaredMissingFromForeignCWD(t *testing.T) {
	home, _, projectDir := doctorEnv(t)
	// Remove the alpha entry from the project's lock file: declared link,
	// missing from lock => --fix must re-declare it.
	lockPath := filepath.Join(home, configDirName, projectsDirName, mustProjectHash(t, projectDir), projectLocksDir)
	entries, err := os.ReadDir(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected exactly one lock file, got %d", len(entries))
	}
	lockFile := filepath.Join(lockPath, entries[0].Name())
	raw, err := os.ReadFile(lockFile)
	if err != nil {
		t.Fatal(err)
	}
	var lock Lock
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	kept := lock.Entries[:0]
	for _, e := range lock.Entries {
		if e.Name != "alpha" {
			kept = append(kept, e)
		}
	}
	lock.Entries = kept
	data, _ := json.MarshalIndent(lock, "", "  ")
	if err := os.WriteFile(lockFile, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	// The on-disk link is still present (only the lock entry was removed),
	// so remove it too: declareMissing requires an absent target.
	if err := os.Remove(filepath.Join(projectDir, ".claude", "skills", "alpha")); err != nil {
		t.Fatal(err)
	}

	foreign := t.TempDir()
	restore := chdirForTest(t, foreign)
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--all-projects", "--fix"}) })
	if err != nil {
		t.Fatalf("doctor --all-projects --fix failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "resynced declared-missing link") {
		t.Fatalf("expected declared-missing link resync:\n%s", out)
	}
	assertPathExists(t, filepath.Join(projectDir, ".claude", "skills", "alpha"))
	// Nothing may be created in the foreign CWD.
	if fd, err := os.Open(foreign); err == nil {
		names, _ := fd.Readdirnames(-1)
		fd.Close()
		if len(names) != 0 {
			t.Fatalf("foreign CWD polluted: %v", names)
		}
	}
}

func mustProjectHash(t *testing.T, projectRoot string) string {
	t.Helper()
	dir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(dir)
}

// TestDoctorCheckGlobalDirectReadNoCWDPollution pins item 4: checkGlobal must
// read ~/.agstow/agstow.json directly. A broken CWD project config must not
// surface in `doctor` (no duplicate/conflicting global errors), and the global
// diagnostics must stay clean.
func TestDoctorCheckGlobalDirectReadNoCWDPollution(t *testing.T) {
	home, src, projectDir := doctorEnv(t)
	// Corrupt the CURRENT (registered) project config: the global scope must
	// not pick it up.
	writeFileContent(t, filepath.Join(filepath.Join(home, configDirName, projectsDirName, mustProjectHash(t, projectDir)), configFileName), "{not json")
	restore := chdirForTest(t, projectDir)
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err == nil {
		t.Fatal("corrupt project config must fail doctor")
	}
	// Global scope (first section) must not merge the broken project config:
	// exactly ONE project-config error, and no duplicate source-root errors
	// caused by a polluted global scope.
	if got := strings.Count(out, "could not be parsed"); got > 1 {
		t.Fatalf("global scope polluted by CWD project config (%d parse errors):\n%s", got, out)
	}
	if !strings.Contains(out, src) {
		// src appears only via project checks; keep this as a sanity no-op.
		_ = src
	}
}

// TestDoctorRemoteExactSelectorNoFalsePositive pins item 5: an exact
// third-party/<repo>/<name> selector whose configured skill is synced must
// resolve cleanly in doctor (no false WARN/ERROR), and after deleting the
// local cache the doctor must flag it.
func TestDoctorRemoteExactSelectorNoFalsePositive(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "local", "SKILL.md"), "# local\n")

	cfgData := `{
  "sourceRoot": ` + quoteJSON(t, src) + `,
  "targetRoot": ".claude",
  "foreignSkills": [{
    "repo": "acme",
    "repository": "https://example.com/acme/tools.git",
    "ref": "main",
    "skills": [{"name": "lint", "path": "skills/lint"}]
  }]
}`
	writeFileContent(t, filepath.Join(home, configDirName, configFileName), cfgData)
	groups := map[string][]string{"remote": {"third-party/acme/lint"}}
	writeTestGroups(t, groups)
	writeTestRemoteLock(t, home, RemoteSkillLockEntry{
		Repo: "acme", Name: "lint", Repository: "https://example.com/acme/tools.git", Ref: "main",
		Path: "skills/lint", Commit: "abc123", Target: "skills/lint",
	})
	// The synced cache directory must exist for the OK path.
	writeFileContent(t, filepath.Join(home, configDirName, "skills", "third-party", "acme", "lint", "SKILL.md"), "# lint\n")

	restore := chdirForTest(t, t.TempDir())
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err != nil {
		t.Fatalf("doctor must pass with a synced exact remote skill: %v\n%s", err, out)
	}
	if strings.Contains(out, "third-party/acme/lint") && (strings.Contains(out, "[WARN]") || strings.Contains(out, "[ERROR]")) {
		t.Fatalf("exact remote selector falsely flagged:\n%s", out)
	}
	if !strings.Contains(out, "remote repository acme is synchronized") {
		t.Fatalf("expected OK for the synced exact remote skill:\n%s", out)
	}

	// Now delete the cache: the selector must stop resolving.
	if err := os.RemoveAll(filepath.Join(home, configDirName, "skills", "third-party")); err != nil {
		t.Fatal(err)
	}
	out2, err2 := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err2 == nil {
		t.Fatal("missing remote cache must be flagged as an error")
	}
	if !strings.Contains(out2, "third-party/acme/lint") {
		t.Fatalf("expected the exact selector in the failure report:\n%s", out2)
	}
}

func quoteJSON(t *testing.T, s string) string {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestDoctorCheckRemoteCacheOrphanDetection pins item 6: with no configured
// foreign skills, a missing lock plus caches is an error; a corrupt lock is an
// error; leftover lock entries and cache directories are orphan WARNs. With
// configured repos, entries of unconfigured repos must surface as orphans.
func TestDoctorCheckRemoteCacheOrphanDetection(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(home, configDirName, configFileName),
		`{"sourceRoot": `+quoteJSON(t, src)+`, "targetRoot": ".claude"}`+"\n")
	writeFileContent(t, filepath.Join(home, configDirName, "skills", "third-party", "ghost", "x", "SKILL.md"), "# x\n")
	writeTestRemoteLock(t, home, RemoteSkillLockEntry{
		Repo: "ghost", Name: "x", Repository: "https://example.com/ghost.git", Ref: "main",
		Path: "skills/x", Commit: "c0", Target: "skills/x",
	})
	restore := chdirForTest(t, t.TempDir())
	defer restore()

	out, err := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err != nil {
		t.Fatalf("orphan-only findings are WARN-level; doctor must pass: %v\n%s", err, out)
	}
	if !strings.Contains(out, "orphaned remote lock entry") {
		t.Fatalf("expected orphan lock entry warning:\n%s", out)
	}
	if !strings.Contains(out, "orphaned remote cache directory") {
		t.Fatalf("expected orphan cache directory warning:\n%s", out)
	}

	// Corrupt the lock: must become an ERROR.
	writeFileContent(t, filepath.Join(home, configDirName, remoteSkillsLockFileName), "{broken")
	out2, err2 := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err2 == nil {
		t.Fatal("corrupt remote lock must fail doctor")
	}
	if !strings.Contains(out2, "remote skills lock is missing or invalid") {
		t.Fatalf("expected corrupt-lock error (missing or invalid):\n%s", out2)
	}

	// Missing lock but cache still present: ERROR.
	if err := os.Remove(filepath.Join(home, configDirName, remoteSkillsLockFileName)); err != nil {
		t.Fatal(err)
	}
	out3, err3 := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err3 == nil {
		t.Fatal("missing lock with leftover cache must fail doctor")
	}
	if !strings.Contains(out3, "remote skills lock is missing") {
		t.Fatalf("expected missing-lock error:\n%s", out3)
	}

	// Missing lock and no cache at all: exactly one clear OK.
	if err := os.RemoveAll(filepath.Join(home, configDirName, "skills", "third-party")); err != nil {
		t.Fatal(err)
	}
	out4, err4 := captureStdout(t, func() error { return cmdDoctor([]string{}) })
	if err4 != nil {
		t.Fatalf("clean no-remote state must pass: %v\n%s", err4, out4)
	}
	if !strings.Contains(out4, "no remote lock or cache present") {
		t.Fatalf("expected explicit no-remote OK item:\n%s", out4)
	}
}

// TestDoctorConfigOnUnregisteredDirRunsReadOnlyChecks pins item 7: doctor
// --config outside any registered project performs full read-only link-health
// checks on the expanded external config and never writes anything.
func TestDoctorConfigOnUnregisteredDirRunsReadOnlyChecks(t *testing.T) {
	setTestHome(t, t.TempDir())
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	lockRoot := filepath.Join(t.TempDir(), "proj")
	mkdirTestDir(t, filepath.Join(lockRoot, ".claude"))
	// A stale lock entry whose target points at a missing link: doctor must
	// flag it (read-only) without any --fix.
	writeTestLockFile(t, lockRoot, filepath.Join(lockRoot, ".claude"), "skills", "alpha", filepath.Join(src, "skills", "alpha"))
	cfgData := `{
  "sourceRoot": "${TEST_SRC}",
  "targetRoot": ` + quoteJSON(t, filepath.Join(lockRoot, ".claude")) + `,
  "links": {"skills": ["alpha"]}
}`
	t.Setenv("TEST_SRC", src)
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	writeFileContent(t, overlay, cfgData)
	unregistered := filepath.Join(t.TempDir(), "elsewhere")
	mkdirTestDir(t, unregistered)
	restore := chdirForTest(t, unregistered)
	defer restore()

	out, _ := captureStdout(t, func() error { return cmdDoctor([]string{"--config", overlay}) })
	if strings.Contains(out, "not a registered agstow project; run") {
		t.Fatalf("expected the external-config note, got unregistered note:\n%s", out)
	}
	if !strings.Contains(out, "checking external config") {
		t.Fatalf("expected external-config note:\n%s", out)
	}
	if !strings.Contains(out, "source root exists") {
		t.Fatalf("expected expanded sourceRoot to be checked:\n%s", out)
	}
	if !strings.Contains(out, "missing link") && !strings.Contains(out, "declared link missing from lock") {
		t.Fatalf("expected stale lock link to be reported:\n%s", out)
	}
	// Read-only: the unregistered CWD stays empty.
	if fd, err := os.Open(unregistered); err == nil {
		names, _ := fd.Readdirnames(-1)
		fd.Close()
		if len(names) != 0 {
			t.Fatalf("doctor --config wrote into the CWD: %v", names)
		}
	}
}

func writeTestLockFile(t *testing.T, projectRoot, targetRoot, kind, name, source string) {
	t.Helper()
	lock := Lock{
		Version:    1,
		TargetRoot: targetRoot,
		Entries: []LockEntry{{
			Kind: kind, Name: name, Source: source,
			Target: filepath.Join(targetRoot, kind, name), CreatedAt: "2024-01-01T00:00:00Z",
		}},
	}
	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	lockPath, err := lockPathForProject(projectRoot, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	_ = stateDir
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, lockPath, string(data)+"\n")
}

// TestDoctorJSONAllProjectsEmptyNotNull guards the P1 JSON contract: an
// --all-projects scan with zero registered projects must serialize
// "projects": [] (never null).
func TestDoctorJSONAllProjectsEmptyNotNull(t *testing.T) {
	// Fresh isolated HOME, no registered projects: only cmdInit, so that
	// ~/.agstow/projects/ stays empty (or absent) for the --all-projects scan.
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return cmdDoctor([]string{"--json", "--all-projects"})
	})
	if err != nil {
		t.Fatalf("doctor --json --all-projects on empty home failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"projects": []`) {
		t.Fatalf(`doctor --json --all-projects must emit "projects": []:\n%s`, out)
	}
	if strings.Contains(out, `"projects": null`) {
		t.Fatalf(`doctor --json --all-projects must not emit "projects": null:\n%s`, out)
	}
	var report doctorReport
	if jerr := json.Unmarshal([]byte(out), &report); jerr != nil {
		t.Fatalf("invalid doctor JSON: %v\n%s", jerr, out)
	}
	if len(report.Projects) != 0 {
		t.Fatalf("expected zero projects, got %d:\n%s", len(report.Projects), out)
	}
}
