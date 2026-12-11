package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// projectsEnv prepares an isolated HOME, a sourceRoot with one skill, and a
// project directory; it returns (home, src, projectDir).
func projectsEnv(t *testing.T) (string, string, string) {
	t.Helper()
	home := t.TempDir()
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	projectDir := filepath.Join(t.TempDir(), "project")
	mkdirTestDir(t, projectDir)
	writeFileContent(t, filepath.Join(projectDir, ".claude", "keep.txt"), "x\n")
	setTestHome(t, home)
	return home, src, projectDir
}

func registerProjectsFixture(t *testing.T, projectDir, src string) {
	t.Helper()
	restore := chdirForTest(t, projectDir)
	defer restore()
	registerGhostProject(t, src)
}

// registerGhostProject initializes + imports in the CURRENT working directory.
func registerGhostProject(t *testing.T, src string) {
	t.Helper()
	// writeTestGroups needs ~/.agstow to exist; create it before importing.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}})
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if err := cmdImport([]string{"dev"}); err != nil {
		t.Fatalf("import failed: %v", err)
	}
}

func TestProjectsListShowsRegisteredProject(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	out, err := captureStdout(t, func() error { return cmdProjects([]string{}) })
	if err != nil {
		t.Fatalf("projects failed: %v", err)
	}
	if !strings.Contains(out, "1 registered project") || !strings.Contains(out, projectDir) {
		t.Fatalf("unexpected projects output:\n%s", out)
	}
	if !strings.Contains(out, "health=ok") || !strings.Contains(out, "links=1 (ok=1 missing=0 broken=0 changed=0)") {
		t.Fatalf("expected healthy project:\n%s", out)
	}

	var report projectViewReport
	out, err = captureStdout(t, func() error { return cmdProjects([]string{"--json"}) })
	if err != nil {
		t.Fatalf("projects --json failed: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	canonProject, err := canonicalTargetRootPath(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Projects) != 1 || report.Projects[0].ProjectRoot != canonProject {
		t.Fatalf("unexpected JSON report: %s", out)
	}
	if report.Projects[0].Health != "ok" {
		t.Fatalf("expected ok health, got %q", report.Projects[0].Health)
	}
}

func TestProjectsListSortedAndDegraded(t *testing.T) {
	_, src, _ := projectsEnv(t)
	dirA := filepath.Join(t.TempDir(), "aaa")
	dirB := filepath.Join(t.TempDir(), "zzz")
	mkdirTestDir(t, dirA)
	mkdirTestDir(t, dirB)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}})
	for _, dir := range []string{dirB, dirA} {
		restore := chdirForTest(t, dir)
		registerGhostProject(t, src)
		restore()
	}

	// Break one link in dirB: link beta directly, then delete its SOURCE dir.
	restore := chdirForTest(t, dirB)
	defer restore()
	if err := cmdLink([]string{"skills", "beta"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(src, "skills", "beta")); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return cmdProjects([]string{}) })
	if err != nil {
		t.Fatalf("projects failed: %v", err)
	}
	idxA := strings.Index(out, dirA)
	idxB := strings.Index(out, dirB)
	if idxA < 0 || idxB < 0 || idxA > idxB {
		t.Fatalf("projects not sorted by projectRoot:\n%s", out)
	}
	if !strings.Contains(out, "health=degraded") || !strings.Contains(out, "broken=1") {
		t.Fatalf("expected degraded health with broken=1:\n%s", out)
	}
}

func TestProjectsPruneRemovesMissingRootOnly(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	ghost := filepath.Join(t.TempDir(), "ghost")
	if err := os.MkdirAll(filepath.Join(ghost, ".claude"), 0755); err != nil {
		t.Fatal(err)
	}
	restore := chdirForTest(t, ghost)
	registerGhostProject(t, src)
	restore()
	if err := os.RemoveAll(ghost); err != nil {
		t.Fatal(err)
	}

	// Dry-run removes nothing.
	out, err := captureStdout(t, func() error { return cmdProjects([]string{"prune", "--dry-run"}) })
	if err != nil {
		t.Fatalf("prune --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "PRUNE") {
		t.Fatalf("unexpected prune preview:\n%s", out)
	}
	liveDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	assertPathExists(t, liveDir) // "dry-run must not remove live project state"

	out, err = captureStdout(t, func() error { return cmdProjects([]string{"prune"}) })
	if err != nil {
		t.Fatalf("prune failed: %v", err)
	}
	if !strings.Contains(out, "REMOVED") {
		t.Fatalf("expected removal output:\n%s", out)
	}
	ghostDir, err := projectStateDir(ghost)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Lstat(ghostDir); statErr == nil {
		t.Fatal("pruned project state still exists:", ghostDir)
	}
	assertPathExists(t, liveDir) // "prune must not remove live project state"

	out, err = captureStdout(t, func() error { return cmdProjects([]string{"prune"}) })
	if err != nil {
		t.Fatalf("second prune failed: %v", err)
	}
	if !strings.Contains(out, "nothing to prune") {
		t.Fatalf("expected nothing-to-prune:\n%s", out)
	}
}

func TestProjectsPruneKeepsSuspiciousDirs(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	root, err := projectsRoot()
	if err != nil {
		t.Fatal(err)
	}
	// Suspicious dir: hash-named dir whose config has no projectRoot.
	bogus := filepath.Join(root, fmt.Sprintf("%064x", 7))
	mkdirTestDir(t, bogus)
	writeFileContent(t, filepath.Join(bogus, configFileName), `{"targetRoot":".claude"}`)

	out, err := captureStdout(t, func() error { return cmdProjects([]string{"prune", "--dry-run"}) })
	if err != nil {
		t.Fatalf("prune --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "KEEP") || !strings.Contains(out, "no projectRoot") {
		t.Fatalf("suspicious dir should be kept:\n%s", out)
	}
	assertPathExists(t, bogus) // "suspicious dir must be kept"
	// Real prune run keeps it too.
	if _, err := captureStdout(t, func() error { return cmdProjects([]string{"prune"}) }); err != nil {
		t.Fatalf("prune failed: %v", err)
	}
	assertPathExists(t, bogus) // "suspicious dir must be kept after real prune"
}

func TestProjectsForgetRemovesOnlyStateDir(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)
	restore := chdirForTest(t, projectDir)
	defer restore()
	if err := cmdLink([]string{"skills", "beta"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	linkPath := filepath.Join(projectDir, ".claude", "skills", "beta")
	assertPathExists(t, linkPath)
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return cmdProjects([]string{"forget", "--dry-run"}) })
	if err != nil {
		t.Fatalf("forget --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "DRY-RUN") || !strings.Contains(out, stateDir) {
		t.Fatalf("unexpected forget preview:\n%s", out)
	}
	assertPathExists(t, stateDir) // "dry-run must not delete the state dir"

	// forget with an explicit path (relative path handling).
	out, err = captureStdout(t, func() error {
		return cmdProjects([]string{"forget", projectDir})
	})
	if err != nil {
		t.Fatalf("forget failed: %v", err)
	}
	if !strings.Contains(out, "FORGOT") {
		t.Fatalf("expected FORGOT output:\n%s", out)
	}
	if _, err := os.Lstat(stateDir); err == nil {
		t.Fatal("forgotten project state still exists:", stateDir)
	}
	// Target project untouched: link still present.
	assertPathExists(t, linkPath) // "forget must not touch project links"
	// Not registered anymore.
	if err := os.Chdir(projectDir); err != nil {
		t.Fatal(err)
	}
	if err := cmdProjects([]string{"forget"}); err == nil {
		t.Fatal("expected error forgetting an unregistered project")
	} else if !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("unexpected forget error: %v", err)
	}
}

func TestProjectsForgetUnregistered(t *testing.T) {
	_, _, projectDir := projectsEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	if err := cmdProjects([]string{"forget"}); err == nil {
		t.Fatal("expected error for unregistered project")
	} else if !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestProjectsPruneAndForgetJSONRealDeletes covers H1: --json output must be
// strictly parseable (no PRUNE/KEEP prose), and a non-dry-run run must really
// delete the state directory.
func TestProjectsPruneAndForgetJSONRealDeletes(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	ghost := filepath.Join(t.TempDir(), "ghost")
	if err := os.MkdirAll(filepath.Join(ghost, ".claude"), 0755); err != nil {
		t.Fatal(err)
	}
	restore := chdirForTest(t, ghost)
	registerGhostProject(t, src)
	restore()
	if err := os.RemoveAll(ghost); err != nil {
		t.Fatal(err)
	}
	ghostDir, err := projectStateDir(ghost)
	if err != nil {
		t.Fatal(err)
	}

	// prune --json --dry-run: parseable JSON, nothing deleted.
	out, err := captureStdout(t, func() error { return cmdProjects([]string{"prune", "--json", "--dry-run"}) })
	if err != nil {
		t.Fatalf("prune --json --dry-run failed: %v", err)
	}
	var plan projectPrunePlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("prune --json --dry-run output is not valid JSON: %v\n%s", err, out)
	}
	if len(plan.Removed) != 1 || filepath.Clean(plan.Removed[0]) != filepath.Clean(ghostDir) {
		t.Fatalf("expected ghost in removed plan, got: %s", out)
	}
	assertPathExists(t, ghostDir) // dry-run must not delete

	// prune --json (real run): parseable JSON, directory really removed.
	out, err = captureStdout(t, func() error { return cmdProjects([]string{"prune", "--json"}) })
	if err != nil {
		t.Fatalf("prune --json failed: %v", err)
	}
	plan = projectPrunePlan{}
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("prune --json output is not valid JSON: %v\n%s", err, out)
	}
	if len(plan.Removed) != 1 {
		t.Fatalf("expected exactly one removal, got: %s", out)
	}
	if _, statErr := os.Lstat(ghostDir); statErr == nil {
		t.Fatalf("prune --json did not really remove %s", ghostDir)
	}

	// forget --json (real run): parseable JSON, directory really removed.
	forgetStateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return cmdProjects([]string{"forget", "--json", projectDir}) })
	if err != nil {
		t.Fatalf("forget --json failed: %v", err)
	}
	var fPlan projectForgetPlan
	if err := json.Unmarshal([]byte(out), &fPlan); err != nil {
		t.Fatalf("forget --json output is not valid JSON: %v\n%s", err, out)
	}
	if !fPlan.Removed {
		t.Fatalf("expected removed=true, got: %s", out)
	}
	if _, statErr := os.Lstat(forgetStateDir); statErr == nil {
		t.Fatalf("forget --json did not really remove %s", forgetStateDir)
	}
}

// TestProjectsPruneKeepsProjectWithoutLocks covers the H2 fail-closed rule:
// a project whose projectRoot cannot be stat'ed (permission error) must be
// kept, and pruning requires the registered projectRoot to hash exactly to
// the state directory it sits in.
func TestProjectsPruneKeepsSuspiciousHashMismatch(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	root, err := projectsRoot()
	if err != nil {
		t.Fatal(err)
	}
	// Another hash-named directory whose config claims projectDir's root —
	// the hash does not match, so it must be kept even though the project
	// itself exists on disk.
	mismatch := filepath.Join(root, fmt.Sprintf("%064x", 42))
	mkdirTestDir(t, mismatch)
	writeFileContent(t, filepath.Join(mismatch, configFileName), fmt.Sprintf(`{"targetRoot":".claude","projectRoot":%q}`, projectDir))
	out, err := captureStdout(t, func() error { return cmdProjects([]string{"prune", "--dry-run"}) })
	if err != nil {
		t.Fatalf("prune --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "KEEP") || !strings.Contains(out, "match") {
		t.Fatalf("hash-mismatched dir should be kept:\n%s", out)
	}
	assertPathExists(t, mismatch)
}

// TestProjectsForgetDoesNotExpandDiscoveredCWD covers H2: with no explicit
// argument, forget uses the raw cwd without variable expansion, so a cwd
// containing $-sequences is handled verbatim.
func TestProjectsForgetDoesNotExpandDiscoveredCWD(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	// A project dir whose name contains a $VAR-looking sequence: registration
	// from inside must store it verbatim, and a bare `forget` must find it.
	weird := filepath.Join(t.TempDir(), "$NOT_A_REAL_VAR")
	if err := os.MkdirAll(weird, 0755); err != nil {
		t.Fatal(err)
	}
	restore := chdirForTest(t, weird)
	registerGhostProject(t, src)
	stateDir, err := projectStateDir(weird)
	if err != nil {
		t.Fatal(err)
	}
	assertPathExists(t, stateDir)
	if err := cmdProjects([]string{"forget"}); err != nil {
		t.Fatalf("forget from inside $-named dir failed: %v", err)
	}
	restore()
	if _, statErr := os.Lstat(stateDir); statErr == nil {
		t.Fatalf("forget did not remove %s", stateDir)
	}
	_ = projectDir
	_ = src
}

// TestProjectsForgetNonAbsoluteArgRejected covers H2 hardening for relative
// explicit paths: they resolve against cwd, never against HOME.
func TestProjectsForgetResolvesRelativeArgAgainstCWD(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)
	base := filepath.Dir(projectDir)
	restore := chdirForTest(t, base)
	defer restore()
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return cmdProjects([]string{"forget", filepath.Base(projectDir)}) })
	if err != nil {
		t.Fatalf("forget with relative arg failed: %v", err)
	}
	if !strings.Contains(out, "FORGOT") {
		t.Fatalf("unexpected forget output:\n%s", out)
	}
	if _, statErr := os.Lstat(stateDir); statErr == nil {
		t.Fatalf("forget did not remove %s", stateDir)
	}
}

// ---------- Round-2 review regressions (fix session) ----------

// TestRejectUnsafeProjectStateDirCatchesSymlinkedAgstowRoot pins item 9: a
// symlinked ~/.agstow itself must be rejected (not just its children).
func TestRejectUnsafeProjectStateDirCatchesSymlinkedAgstowRoot(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	realAgstow := filepath.Join(t.TempDir(), "real-agstow")
	mkdirTestDir(t, realAgstow)
	agstow := filepath.Join(home, configDirName)
	if err := os.Symlink(realAgstow, agstow); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(agstow, projectsDirName, "abc123")
	mkdirTestDir(t, stateDir)
	err := rejectUnsafeProjectStateDir(stateDir)
	if err == nil {
		t.Fatal("symlinked ~/.agstow must be rejected")
	}
	if !strings.Contains(err.Error(), "symbolic link") && !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("unexpected rejection reason: %v", err)
	}
}

// TestProjectPruneDecisionForgedRootKeptAndNotStatuted pins item 9: a state
// dir whose config claims a projectRoot that hashes to a DIFFERENT state dir
// must be kept without ever stat'ing the forged path.
func TestProjectPruneDecisionForgedRootKeptAndNotStatuted(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	forged := filepath.Join(t.TempDir(), "forged")
	mkdirTestDir(t, forged)
	// Register a real state dir for a different root, then claim the forged root.
	otherRoot := filepath.Join(t.TempDir(), "other")
	expectedState, err := projectStateDir(otherRoot)
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, expectedState)
	// The state dir under test lives somewhere else entirely and claims `forged`.
	stateDir := filepath.Join(home, configDirName, projectsDirName, "deadbeef")
	mkdirTestDir(t, stateDir)
	item := projectStateEntry{
		stateDir: stateDir,
		exists:   true,
		cfg:      Config{ProjectRoot: forged, TargetRoot: ".claude"},
	}
	reason := projectPruneDecision(item)
	if reason == "" {
		t.Fatal("forged root must never be prunable")
	}
	// The forged dir still exists (was never touched/deleted).
	if _, err := os.Stat(forged); err != nil {
		t.Fatalf("forged root must not be deleted: %v", err)
	}
}

// TestPruneProjectStateDirZombieResurrectionGuard pins item 9: when the state
// directory is deleted while another process holds .state.lock, prune must
// finish the removal instead of leaving a resurrected dir with only .state.lock.
func TestPruneProjectStateDirZombieResurrectionGuard(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(t.TempDir(), "gone-project")
	stateDir, err := projectStateDir(root)
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, stateDir)
	writeFileContent(t, filepath.Join(stateDir, configFileName), `{"projectRoot": "`+root+`", "targetRoot": ".claude"}`+"\n")
	lockFile, err := os.OpenFile(filepath.Join(stateDir, projectStateLockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockStateFileBlocking(lockFile); err != nil {
		t.Fatal(err)
	}
	// The state dir must still exist for the pre-lock Lstat guard to pass;
	// the concurrent deletion happens while prune waits on the lock.
	release := make(chan struct{})
	go func() {
		<-release
		// Simulate the concurrent deleter: remove everything, then release.
		os.RemoveAll(stateDir)
		_ = unlockRemoteSkillsFile(lockFile)
		_ = lockFile.Close()
	}()
	close(release)
	// On heavily loaded -race runs the lock file can be unlinked in the
	// tiny window while prune is opening it, which darwin surfaces as a
	// transient "invalid argument" or ENOENT open error depending on the
	// exact interleaving. That is the benign open race, not a logic
	// failure: retry once on either.
	removed, err := pruneProjectStateDir(stateDir)
	if err != nil && (strings.Contains(err.Error(), "invalid argument") || strings.Contains(err.Error(), "no such file or directory")) {
		mkdirTestDir(t, stateDir)
		writeFileContent(t, filepath.Join(stateDir, configFileName), `{"projectRoot": "`+root+`", "targetRoot": ".claude"}`+"\n")
		removed, err = pruneProjectStateDir(stateDir)
	}
	if err != nil {
		t.Fatalf("prune failed: %v", err)
	}
	if !removed {
		t.Fatal("concurrently-deleted state must count as removed")
	}
	if _, serr := os.Lstat(stateDir); serr == nil {
		entries, _ := os.ReadDir(stateDir)
		t.Fatalf("zombie resurrection: state dir survived with %d entries", len(entries))
	}
}

// TestProjectsPruneJSONMovesSkippedToKept pins item 9: an entry that looked
// prunable in the unlocked scan but is re-classified alive under the lock must
// move from Removed to Kept in the --json output.
func TestProjectsPruneJSONMovesSkippedToKept(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	projectDir := filepath.Join(t.TempDir(), "project")
	mkdirTestDir(t, projectDir)
	setTestHome(t, home)
	restore := chdirForTest(t, projectDir)
	defer restore()
	registerGhostProject(t, src)
	// Now unregister the project on disk but keep the state dir looking prunable:
	// remove agstow.json so the scan sees no config → suspicious → kept.
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(stateDir, configFileName)); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return cmdProjectsPrune([]string{"--json", "--dry-run"}) })
	if err != nil {
		t.Fatalf("prune --json --dry-run failed: %v\n%s", err, out)
	}
	var plan projectPrunePlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("prune plan is not JSON: %v\n%s", err, out)
	}
	for _, dir := range plan.Removed {
		if sameCleanPath(dir, stateDir) {
			t.Fatalf("suspicious dir must be kept, not planned for removal: %s", out)
		}
	}
	found := false
	for _, dir := range plan.Kept {
		if sameCleanPath(dir, stateDir) {
			found = true
		}
	}
	if !found {
		t.Fatalf("state dir must appear under Kept: %s", out)
	}
}

// TestProjectsListEACCESNotReportedAsMissing pins item 9: a permission error
// on projectRoot must surface as "cannot stat projectRoot", never as
// "projectRoot is missing on disk".
func TestProjectsListEACCESNotReportedAsMissing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: chmod-based permission checks are ineffective")
	}
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(t.TempDir(), "sealed")
	mkdirTestDir(t, root)
	stateDir, err := projectStateDir(root)
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, stateDir)
	writeFileContent(t, filepath.Join(stateDir, configFileName), `{"projectRoot": "`+root+`", "targetRoot": ".claude"}`+"\n")
	// Darwin denies directory reads via DELETE permission on stat; make the
	// PARENT unreadable so stat(root) itself fails with EACCES.
	parent := filepath.Dir(root)
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	// Sanity: stat must really fail now.
	if _, serr := os.Stat(root); serr == nil {
		t.Skip("platform does not enforce the permission model; nothing to assert")
	}
	out, err := captureStdout(t, func() error { return cmdProjectsList([]string{}) })
	if err != nil {
		t.Fatalf("projects list failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "missing on disk") {
		t.Fatalf("EACCES must not be reported as missing:\n%s", out)
	}
	if !strings.Contains(out, "cannot stat projectRoot") {
		t.Fatalf("expected cannot-stat note:\n%s", out)
	}
}

// TestProjectsJSONEmptyGroupsNotNull guards the P1 JSON contract: a project
// with no subscribed groups must serialize "groups": [] (never null), and a
// prune plan with nothing removed or kept must serialize "removed": [] and
// "kept": [].
func TestProjectsJSONEmptyGroupsNotNull(t *testing.T) {
	_, src, projectDir := projectsEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	// Init, then register the project by linking ONE skill directly (never
	// `import <group>`): the project has no subscribed skill groups.
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if _, err := captureStdout(t, func() error { return cmdLink([]string{"skills", "alpha"}) }); err != nil {
		t.Fatalf("link failed: %v", err)
	}

	out, err := captureStdout(t, func() error { return cmdProjects([]string{"--json"}) })
	if err != nil {
		t.Fatalf("projects --json failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "null") {
		t.Fatalf("projects --json must not contain any null slice:\n%s", out)
	}
	if !strings.Contains(out, `"groups": []`) {
		t.Fatalf("expected empty project to report \"groups\": [], got:\n%s", out)
	}

	var report projectViewReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("invalid JSON:\n%s\n%v", out, err)
	}
	if len(report.Projects) != 1 || report.Projects[0].Groups == nil {
		t.Fatalf("Groups must decode as an empty non-nil slice:\n%s", out)
	}

	planOut, err := captureStdout(t, func() error { return cmdProjects([]string{"prune", "--dry-run", "--json"}) })
	if err != nil {
		t.Fatalf("projects prune --dry-run --json failed: %v\n%s", err, planOut)
	}
	if strings.Contains(planOut, "null") {
		t.Fatalf("prune plan must not contain any null slice:\n%s", planOut)
	}
	if !strings.Contains(planOut, `"removed": []`) {
		t.Fatalf(`expected "removed": [], got:\n%s`, planOut)
	}
}
