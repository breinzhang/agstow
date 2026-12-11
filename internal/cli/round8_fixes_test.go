package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tolerantDoctorRun runs cmdDoctor and returns the rendered report. Doctor
// returns a sentinel error when the report carries ERROR-level checks; those
// scenarios treat the report text as the source of truth.
func tolerantDoctorRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return captureStdout(t, func() error { return cmdDoctor(args) })
}

// ---------------------------------------------------------------------------
// H1: single-project doctor --fix must never lock a corrupt config or a
// forged / non-hashed projectRoot. Read-only diagnostics only.
// ---------------------------------------------------------------------------

// TestDoctorFixCorruptConfigNeverLocks pins H1 item 1: when the registered
// project state config (~/.agstow/projects/<sha>/agstow.json) is corrupt,
// `doctor --fix` must report the corrupt state as ERROR and must not create
// .state.lock anywhere.
func TestDoctorFixCorruptConfigNeverLocks(t *testing.T) {
	home, _, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	// Corrupt the registration config inside the state directory.
	stateDir := projectStateDirMust(t, projectDir)
	writeFileContent(t, filepath.Join(stateDir, configFileName), "{not json")

	out, err := tolerantDoctorRun(t, "--fix")
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor --fix failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "project state config is corrupt") {
		t.Fatalf("expected corrupt-state ERROR, got:\n%s", out)
	}

	// No NEW .state.lock may appear anywhere under the agstow home. The
	// registered project's own lock file pre-dates the doctor run (created
	// during registration), so compare against a baseline snapshot.
	before := map[string]bool{}
	_ = filepath.WalkDir(home, func(path string, d os.DirEntry, werr error) error {
		if werr == nil && d.Name() == projectStateLockFileName {
			before[path] = true
		}
		return nil
	})
	if _, statErr := os.Stat(filepath.Join(stateDir, configFileName)); statErr != nil {
		t.Fatalf("corrupt state config vanished: %v", statErr)
	}
	if err := runDoctorQuiet(t, "--fix"); err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("second doctor --fix failed: %v", err)
	}
	_ = filepath.WalkDir(home, func(path string, d os.DirEntry, werr error) error {
		if werr == nil && d.Name() == projectStateLockFileName && !before[path] {
			t.Fatalf(".state.lock leaked at %s", path)
		}
		return nil
	})
}

// TestDoctorFixForgedRootNeverLocks pins H1 item 2: a registered agstow.json
// pointing at a forged/relative projectRoot must be treated as unsafe-to-lock
// (orphan-state ERROR); no state directory or .state.lock may be created for
// the forged path.
func TestDoctorFixForgedRootNeverLocks(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	forged := filepath.Join(t.TempDir(), "forged-root")
	mkdirTestDir(t, forged)
	stateDir := projectStateDirMust(t, projectDir)
	lockPath := filepath.Join(stateDir, projectStateLockFileName)
	var forgedModTime time.Time
	if info, lerr := os.Lstat(lockPath); lerr == nil {
		forgedModTime = info.ModTime()
	} else {
		t.Fatalf("expected pre-existing registration lock at %s: %v", lockPath, lerr)
	}

	// Overwrite the registration so the state dir hash was minted for the real
	// projectDir while the config claims the forged root.
	cfg := Config{ProjectRoot: forged, SourceRoot: src, TargetRoot: ".claude"}
	writeTestConfig(t, filepath.Join(stateDir, configFileName), cfg)

	out, err := tolerantDoctorRun(t, "--fix")
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor --fix failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "does not match its registered project directory") {
		t.Fatalf("expected hash-mismatch ERROR for forged root, got:\n%s", out)
	}
	// Nothing created for the forged root: no target tree, no state artifacts.
	if entries, rerr := os.ReadDir(forged); rerr != nil || len(entries) != 0 {
		t.Fatalf("forged root must stay untouched, got: %v (%v)", entries, rerr)
	}
	// The pre-existing registration lock file must not be rewritten by the
	// doctor run (no fresh lock acquisition on the forged root).
	if lockInfo, lerr := os.Lstat(lockPath); lerr != nil {
		t.Fatalf("registration lock vanished: %v", lerr)
	} else if lockInfo.ModTime().After(forgedModTime) {
		t.Fatalf(".state.lock rewritten by doctor --fix for forged projectRoot")
	}

	// Relative forged root: also refused, still read-only.
	writeTestConfig(t, filepath.Join(stateDir, configFileName),
		Config{ProjectRoot: "relative/root", SourceRoot: src, TargetRoot: ".claude"})
	out, err = tolerantDoctorRun(t, "--fix")
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor --fix (relative root) failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "not an absolute path") {
		t.Fatalf("expected non-absolute projectRoot ERROR, got:\n%s", out)
	}
	if lockInfo, lerr := os.Lstat(lockPath); lerr != nil || lockInfo.ModTime().After(forgedModTime) {
		t.Fatalf(".state.lock must stay untouched for relative projectRoot (err=%v)", lerr)
	}
}

// ---------------------------------------------------------------------------
// H2: validateTargetRootBoundaryForProject must reject absolute targetRoots
// that traverse symlinks, and relative targetRoots whose leaf is a file.
// ---------------------------------------------------------------------------

func TestValidateTargetRootBoundaryAbsSymlinkEscapeRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	base := t.TempDir()
	projectRoot := filepath.Join(base, "proj")
	outside := filepath.Join(base, "outside")
	mkdirTestDir(t, projectRoot)
	mkdirTestDir(t, outside)
	writeFileContent(t, filepath.Join(outside, "sub"), "payload\n")
	createTestSymlinkOrSkip(t, outside, filepath.Join(projectRoot, "linkdir"))

	// Absolute targetRoot travelling through the symlink ancestor must be
	// rejected even though its canonical form lands outside the project.
	err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, "linkdir", "sub"))
	if err == nil {
		t.Fatal("absolute symlink-escape targetRoot must be rejected")
	}
	if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("expected symlink rejection, got: %v", err)
	}
	// The symlink itself as targetRoot is rejected too.
	if err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, "linkdir")); err == nil {
		t.Fatal("symlink targetRoot must be rejected")
	}
	// A plain absolute directory inside the project stays accepted.
	mkdirTestDir(t, filepath.Join(projectRoot, "skills"))
	if err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, "skills")); err != nil {
		t.Fatalf("legitimate absolute targetRoot rejected: %v", err)
	}
}

func TestValidateTargetRootBoundaryRelativeLeafFileRejected(t *testing.T) {
	base := t.TempDir()
	projectRoot := filepath.Join(base, "proj")
	mkdirTestDir(t, projectRoot)
	writeFileContent(t, filepath.Join(projectRoot, "plainfile"), "x\n")

	err := validateTargetRootBoundaryForProject(projectRoot, "plainfile")
	if err == nil {
		t.Fatal("relative targetRoot pointing at a plain file must be rejected")
	}
	if !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("expected non-directory rejection, got: %v", err)
	}
	// A real directory stays fine.
	mkdirTestDir(t, filepath.Join(projectRoot, "skills"))
	if err := validateTargetRootBoundaryForProject(projectRoot, "skills"); err != nil {
		t.Fatalf("legitimate relative targetRoot rejected: %v", err)
	}
}

// ---------------------------------------------------------------------------
// H3: bash completion must run under set -u without unbound-variable errors,
// apply must list its real flags, and group add --no-validate must still
// complete group names.
// ---------------------------------------------------------------------------

func bashProbeRunner(t *testing.T, home string) func(words ...string) []string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("bash completion behavior requires a POSIX shell")
	}
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed; skipping bash behavior test")
	}
	bin := completionTestBinary(t)
	script := writeCompletionScript(t, t.TempDir(), "bash")
	probe := filepath.Join(t.TempDir(), "probe.bash")
	var buf strings.Builder
	buf.WriteString("set -u\n")
	buf.WriteString("source " + strconv.Quote(script) + "\n")
	buf.WriteString("t() {\n")
	buf.WriteString("  COMP_WORDS=(\"$@\")\n")
	buf.WriteString("  COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))\n")
	buf.WriteString("  COMPREPLY=()\n")
	buf.WriteString("  _agstow\n")
	buf.WriteString("  printf 'RESULT'\n")
	buf.WriteString("  local w\n")
	buf.WriteString("  for w in \"${COMPREPLY[@]}\"; do printf '\\t%s' \"$w\"; done\n")
	buf.WriteString("  printf '\\n'\n")
	buf.WriteString("}\n")
	buf.WriteString("t \"$@\"\n")
	writeFileContent(t, probe, buf.String())
	return func(words ...string) []string {
		t.Helper()
		args := append([]string{probe}, words...)
		cmd := exec.Command(bashPath, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		text := string(out)
		// set -u must stay silent: any unbound-variable report is a failure
		// even if the probe still exits zero.
		if strings.Contains(text, "unbound variable") {
			t.Fatalf("unbound variable under set -u for probe %v:\n%s", words, text)
		}
		if err != nil {
			t.Fatalf("bash probe %v failed: %v\n%s", words, err, text)
		}
		line := strings.TrimSpace(text)
		if !strings.HasPrefix(line, "RESULT") {
			t.Fatalf("unexpected probe output: %q", line)
		}
		line = strings.TrimPrefix(line, "RESULT")
		var cands []string
		for _, c := range strings.Split(line, "\t") {
			if c != "" {
				cands = append(cands, c)
			}
		}
		return cands
	}
}

func newCompletionProbeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeFileContent(t, filepath.Join(home, ".agstow", configFileName),
		`{"sourceRoot": "/tmp/x", "targetRoot": ".claude"}`+"\n")
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}, "docs": {"readme"}})
	return home
}

func TestBashCompletionSetUApplyFlagsNoUnbound(t *testing.T) {
	home := newCompletionProbeHome(t)
	probe := bashProbeRunner(t, home)

	cands := probe("agstow", "apply", "--")
	for _, want := range []string{"--all", "--config", "--src", "--target", "--force", "--dry-run", "--prune"} {
		if !slicesContains(cands, want) {
			t.Fatalf("apply flags missing %q in %v", want, cands)
		}
	}
	// Bare apply position offers the same list (plus nothing bogus).
	cands = probe("agstow", "apply", "")
	for _, want := range []string{"--all", "--force", "--dry-run", "--prune"} {
		if !slicesContains(cands, want) {
			t.Fatalf("apply bare flags missing %q in %v", want, cands)
		}
	}
	// Value flags route to file completion; nothing explodes under set -u.
	probe("agstow", "apply", "--config", "")
	probe("agstow", "apply", "--src", "")
	probe("agstow", "apply", "--target", "")
}

func TestBashGroupAddNoValidateStillCompletesGroups(t *testing.T) {
	home := newCompletionProbeHome(t)
	probe := bashProbeRunner(t, home)

	// `group add --no-validate <TAB>` must offer configured group names even
	// though --no-validate is a boolean flag (never treated as a value flag).
	cands := probe("agstow", "group", "add", "--no-validate", "")
	for _, want := range []string{"dev", "docs"} {
		if !slicesContains(cands, want) {
			t.Fatalf("group add after --no-validate missing %q in %v", want, cands)
		}
	}
	// And the boolean itself stays completable right after `group add --`.
	cands = probe("agstow", "group", "add", "--n")
	if !slicesContains(cands, "--no-validate") {
		t.Fatalf("group add --n must complete --no-validate, got %v", cands)
	}
}

// ---------------------------------------------------------------------------
// M1: doctor must use declaredTargets for lock-entry scoping in the normal
// path, and the degraded selector sets only when resolution failed.
// ---------------------------------------------------------------------------

// TestDoctorUndeclaredDifferentKindReported pins M1 item 1: a lock holding an
// extra commands/shared.md entry while config declares only agents/shared.md
// must be reported as undeclared residue (not swallowed by a loose matcher).
func TestDoctorUndeclaredDifferentKindReported(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	targetRoot := filepath.Join(projectDir, ".claude")
	// Declared: agents/shared.md (source must exist so resolution fully
	// succeeds); replace the link target with a user-owned file so it
	// surfaces as a changed target.
	writeFileContent(t, filepath.Join(src, "agents", "shared.md"), "# shared\n")
	stateDir := projectStateDirMust(t, projectDir)
	writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{
		ProjectRoot: projectDir,
		SourceRoot:  src,
		TargetRoot:  ".claude",
		Links: map[string][]string{
			"agents": {"shared.md"},
			"skills": {"alpha"},
		},
		SkillGroups: []string{"dev"},
	})
	agentsTarget := filepath.Join(targetRoot, "agents", "shared.md")
	writeFileContent(t, agentsTarget, "user edit\n")
	writeTestLockFile(t, projectDir, targetRoot, "agents", "shared.md", "agents/shared.md")
	// Undeclared sibling entry of another kind with a real target file.
	commandsTarget := filepath.Join(targetRoot, "commands", "shared.md")
	writeFileContent(t, commandsTarget, "orphan\n")
	lock := readTestLock(t, targetRoot)
	lock.Entries = append(lock.Entries, LockEntry{
		Kind: "commands", Name: "shared.md", Source: "commands/shared.md",
		Target:      commandsTarget,
		OwnerGroups: []string{"dev"}, CreatedAt: "2024-01-01T00:00:00Z",
	})
	lockData, merr := json.MarshalIndent(lock, "", "  ")
	if merr != nil {
		t.Fatal(merr)
	}
	lockPath, lerr := lockPathForProject(projectDir, targetRoot)
	if lerr != nil {
		t.Fatal(lerr)
	}
	writeFileContent(t, lockPath, string(lockData)+"\n")

	out, err := tolerantDoctorRun(t)
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor failed: %v\n%s", err, out)
	}
	// The declared agents entry stays a kept changed target...
	if !strings.Contains(out, "changed target (user-modified, left untouched)") ||
		!strings.Contains(out, agentsTarget) {
		t.Fatalf("declared agents/shared.md must stay a kept changed target, got:\n%s", out)
	}
	// ...while the commands entry is explicitly flagged as undeclared residue.
	if !strings.Contains(out, commandsTarget) ||
		!(strings.Contains(out, "undeclared target kept untouched (user-modified)") ||
			strings.Contains(out, "undeclared dead link remains") ||
			strings.Contains(out, "no longer declared by config or groups")) {
		t.Fatalf("commands/shared.md must be reported undeclared, got:\n%s", out)
	}
}

// TestDoctorDegradedResolutionProtectsDeclaredBroken pins M1 item 2: when link
// resolution degrades (a named selector no longer resolves), declared entries
// matching the degraded selector sets (all / category prefixes) must stay
// protected from --fix, while entries outside the sets still get cleaned up.
func TestDoctorDegradedResolutionProtectsDeclaredBroken(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()
	targetRoot := filepath.Join(projectDir, ".claude")
	// Category content for the `custom` selector; alpha stays healthy.
	writeFileContent(t, filepath.Join(src, "skills", "custom", "a", "SKILL.md"), "# a\n")
	// Links: `beta` (missing source → resolution error), `custom` (category
	// selector covering custom/a). The registration config lives in the STATE
	// directory, not projectDir. "ghost" is an undefined subscribed group:
	// resolveGroupItems → requireSkillGroup fails on it, making the degrade
	// deterministic even before the beta selector errors.
	stateDir := projectStateDirMust(t, projectDir)
	writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{
		ProjectRoot: projectDir,
		SourceRoot:  src,
		TargetRoot:  ".claude",
		Links: map[string][]string{
			"skills": {"beta", "custom"},
		},
		SkillGroups: []string{"dev", "ghost"},
	})
	// Break resolution: the named selector `beta` no longer has a source.
	if err := os.RemoveAll(filepath.Join(src, "skills", "beta")); err != nil {
		t.Fatal(err)
	}

	// Lock entries: beta (declared, degraded), custom/a (declared via
	// category), stranger (commands kind — matches nothing).
	writeEntry := func(kind, name, source string, owners ...string) {
		t.Helper()
		if len(owners) == 0 {
			owners = []string{"dev"}
		}
		lock := readTestLock(t, targetRoot)
		if len(lock.Entries) == 0 {
			lock = Lock{Version: 1, TargetRoot: targetRoot}
		}
		lock.Entries = append(lock.Entries, LockEntry{
			Kind: kind, Name: name, Source: source,
			Target:      filepath.Join(targetRoot, kind, name),
			OwnerGroups: owners, CreatedAt: "2024-01-01T00:00:00Z",
		})
		lockPath, lerr := lockPathForProject(projectDir, targetRoot)
		if lerr != nil {
			t.Fatal(lerr)
		}
		lockData, merr := json.MarshalIndent(lock, "", "  ")
		if merr != nil {
			t.Fatal(merr)
		}
		writeFileContent(t, lockPath, string(lockData)+"\n")
	}
	writeEntry("skills", "beta", filepath.Join(src, "skills", "beta"))
	writeEntry("skills", "custom/a", filepath.Join(src, "skills", "custom", "a"))
	// P2 multi-kind: a commands entry owned by the subscribed group is now
	// fail-closed protected during degraded resolution (it must survive).
	writeEntry("commands", "owned", filepath.Join(src, "commands", "owned"))
	// A truly undeclared entry (no ownership provenance at all) is residue.
	writeEntry("commands", "stranger", filepath.Join(src, "commands", "stranger"), "")

	out, err := tolerantDoctorRun(t, "--fix")
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor --fix failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "declared links could not be fully resolved") {
		t.Fatalf("expected degraded-resolution warning, got:\n%s", out)
	}
	lock2 := readTestLock(t, targetRoot)
	var hasBeta, hasCustom, hasOwned, hasStranger bool
	for _, e := range lock2.Entries {
		switch {
		case e.Kind == "skills" && e.Name == "beta":
			hasBeta = true
		case e.Kind == "skills" && e.Name == "custom/a":
			hasCustom = true
		case e.Kind == "commands" && e.Name == "owned":
			hasOwned = true
		case e.Kind == "commands" && e.Name == "stranger":
			hasStranger = true
		}
	}
	if !hasBeta || !hasCustom {
		t.Fatalf("degraded declared entries must survive --fix (beta=%v custom/a=%v); lock: %+v", hasBeta, hasCustom, lock2.Entries)
	}
	if !hasOwned {
		t.Fatalf("P2 multi-kind: group-owned commands entry must survive degraded --fix; lock: %+v", lock2.Entries)
	}
	if hasStranger {
		t.Fatalf("undeclared commands/stranger must be pruned by --fix; lock: %+v", lock2.Entries)
	}
}

// ---------------------------------------------------------------------------
// M2: doctor --config in an unregistered directory merges the global config
// as the base (inherit sourceRoot) and never duplicates global-scope checks.
// ---------------------------------------------------------------------------

// runDoctorQuiet runs cmdDoctor discarding stdout (for lock-side-effect
// probes where the report text is not needed).
func runDoctorQuiet(t *testing.T, args ...string) error {
	t.Helper()
	_, err := tolerantDoctorRun(t, args...)
	return err
}

// unregisteredConfigEnv builds: isolated home with a global config, a healthy
// source library, an external project with one stale lock entry, an overlay
// config and an unregistered CWD. overlayJSON receives the built paths so the
// overlay can reference them.
func unregisteredConfigEnv(t *testing.T, overlayJSON func(globalSrc, ownSrc, targetRoot string, quote func(string) string) string) (overlay, globalSrc, ownSrc, unregistered string) {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	globalSrc = filepath.Join(t.TempDir(), "global-assets")
	writeFileContent(t, filepath.Join(globalSrc, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(home, configDirName, configFileName),
		`{"sourceRoot": `+quoteJSON(t, globalSrc)+`, "targetRoot": ".claude"}`+"\n")
	ownSrc = filepath.Join(t.TempDir(), "own-assets")
	writeFileContent(t, filepath.Join(ownSrc, "skills", "gamma", "SKILL.md"), "# gamma\n")

	lockRoot := filepath.Join(t.TempDir(), "proj")
	targetRoot := filepath.Join(lockRoot, ".claude")
	mkdirTestDir(t, targetRoot)
	writeTestLockFile(t, lockRoot, targetRoot, "skills", "gamma", filepath.Join(ownSrc, "skills", "gamma"))

	overlay = filepath.Join(t.TempDir(), "overlay.json")
	writeFileContent(t, overlay, overlayJSON(globalSrc, ownSrc, targetRoot, func(v string) string { return quoteJSON(t, v) })+"\n")

	unregistered = filepath.Join(t.TempDir(), "stray")
	mkdirTestDir(t, unregistered)
	restore := chdirForTest(t, unregistered)
	t.Cleanup(restore)
	return overlay, globalSrc, ownSrc, unregistered
}

func TestDoctorConfigUnregisteredInheritsGlobalSourceRoot(t *testing.T) {
	overlay, globalSrc, _, unregistered := unregisteredConfigEnv(t,
		func(globalSrc, ownSrc, targetRoot string, quote func(string) string) string {
			_ = globalSrc
			_ = ownSrc
			// External config omits sourceRoot entirely — it must inherit the
			// global one. The lock holds a stale entry whose source is gone,
			// so link diagnostics must flag it.
			return `{"targetRoot": ` + quote(targetRoot) + `, "links": {"skills": ["gamma"]}}`
		})
	out, err := tolerantDoctorRun(t, "--config", overlay)
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor --config failed: %v\n%s", err, out)
	}
	if strings.Contains(out, "source root is not configured") {
		t.Fatalf("global sourceRoot must be inherited, got:\n%s", out)
	}
	if !strings.Contains(out, globalSrc) {
		t.Fatalf("inherited global sourceRoot %s must be checked, got:\n%s", globalSrc, out)
	}
	if !strings.Contains(out, "missing link") && !strings.Contains(out, "undeclared") {
		t.Fatalf("expected link diagnostics for the external targetRoot, got:\n%s", out)
	}
	if entries, _ := os.ReadDir(unregistered); len(entries) != 0 {
		t.Fatalf("unregistered dir polluted: %v", entries)
	}
}

func TestDoctorConfigExternalSourceRootNoDuplicateGlobalChecks(t *testing.T) {
	overlay, globalSrc, ownSrc, _ := unregisteredConfigEnv(t,
		func(globalSrc, ownSrc, targetRoot string, quote func(string) string) string {
			_ = globalSrc
			return `{"sourceRoot": ` + quote(ownSrc) + `, "targetRoot": ` + quote(targetRoot) + `, "links": {"skills": ["gamma"]}}`
		})
	out, err := tolerantDoctorRun(t, "--config", overlay)
	if err != nil && !strings.Contains(err.Error(), "doctor found errors") {
		t.Fatalf("doctor --config failed: %v\n%s", err, out)
	}
	// Global-scope checks must run exactly once (no project-scope duplicate):
	// one global section, one source-root line and one remote-cache line.
	if got := strings.Count(out, "== global =="); got != 1 {
		t.Fatalf("global section must appear exactly once, got %d:\n%s", got, out)
	}
	if got := strings.Count(out, "remote-cache:"); got != 1 {
		t.Fatalf("remote-cache scope must appear exactly once, got %d:\n%s", got, out)
	}
	if got := strings.Count(out, "source root exists"); got != 1 {
		t.Fatalf("source root must be checked exactly once, got %d:\n%s", got, out)
	}
	// The global source root must not leak into the diagnostics.
	if strings.Contains(out, globalSrc) {
		t.Fatalf("global sourceRoot must not be reported when the external config defines its own:\n%s", out)
	}
	if !strings.Contains(out, ownSrc) {
		t.Fatalf("external sourceRoot must be checked, got:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// M3: projects forget must not resurrect a state directory deleted by a
// concurrent forget, and must clean up its own .state.lock shell.
// ---------------------------------------------------------------------------

func TestProjectsForgetVanishedStateNeverResurrected(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	root := filepath.Join(t.TempDir(), "gone-project")
	stateDir, err := projectStateDir(root)
	if err != nil {
		t.Fatal(err)
	}
	mkdirTestDir(t, stateDir)
	writeReg := func() {
		writeFileContent(t, filepath.Join(stateDir, configFileName),
			`{"projectRoot": `+quoteJSON(t, root)+`, "targetRoot": ".claude"}`+"\n")
	}
	writeReg()

	// Hold the project state lock so forget blocks after its pre-lock guard;
	// while it waits, a "concurrent" process clears the registration.
	lockFile, err := os.OpenFile(filepath.Join(stateDir, projectStateLockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := lockStateFileBlocking(lockFile); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = os.Remove(filepath.Join(stateDir, configFileName))
		_ = unlockRemoteSkillsFile(lockFile)
		_ = lockFile.Close()
	}()

	out, err := captureStdout(t, func() error { return cmdProjectsForget([]string{root}) })
	if err != nil {
		// The friendly unregistered error is acceptable only if the directory
		// was never locked (no .state.lock residue).
		if !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("forget failed unexpectedly: %v\n%s", err, out)
		}
	} else if !strings.Contains(out, "not registered anymore") {
		t.Fatalf("expected not-registered-anymore output, got:\n%s", out)
	}
	// The state directory shell must be gone (no dir holding only .state.lock).
	if _, serr := os.Lstat(stateDir); serr == nil {
		entries, _ := os.ReadDir(stateDir)
		t.Fatalf("zombie state dir survived forget with %d entries", len(entries))
	}
	_ = home
}

// ---------------------------------------------------------------------------
// M7: doctorRemoteSelectorResolves must accept repo-level selectors, reject
// over-long paths, and enforce Repository/Ref consistency on wildcards.
// ---------------------------------------------------------------------------

func remoteSelectorFixture(t *testing.T) (home string, repos []ForeignSkillRepository) {
	t.Helper()
	home = t.TempDir()
	setTestHome(t, home)
	repos = []ForeignSkillRepository{{
		Repo:       "upstream",
		Repository: "https://example.com/upstream.git",
		Ref:        "main",
		Skills: []ForeignSkill{
			{Name: "lint", Path: "skills/lint"},
			{Name: "tools", Path: "third-party/tools/*"},
		},
	}}
	entry := RemoteSkillLockEntry{
		Repo: "upstream", Name: "lint",
		Repository: "https://example.com/upstream.git", Ref: "main",
		Path: "skills/lint", Commit: "abc123", Target: "skills/third-party/upstream/lint",
	}
	writeTestRemoteLock(t, home, entry)
	cacheDir := filepath.Join(home, configDirName, "skills", "third-party", "upstream", "lint")
	mkdirTestDir(t, cacheDir)
	writeFileContent(t, filepath.Join(cacheDir, "SKILL.md"), "# lint\n")
	return home, repos
}

func TestDoctorRemoteRepoLevelSelectorAccepted(t *testing.T) {
	_, repos := remoteSelectorFixture(t)
	if !doctorRemoteSelectorResolves(repos, "third-party/upstream") {
		t.Fatal("repo-level selector third-party/<repo> must resolve when a cached synced entry matches")
	}
	if doctorRemoteSelectorResolves(repos, "third-party/missingrepo") {
		t.Fatal("repo-level selector for an unconfigured repo must be rejected")
	}
}

func TestDoctorRemoteOverLongSelectorRejected(t *testing.T) {
	_, repos := remoteSelectorFixture(t)
	if doctorRemoteSelectorResolves(repos, "third-party/upstream/a/b") {
		t.Fatal("over-long selector third-party/<repo>/a/b must be rejected")
	}
	if doctorRemoteSelectorResolves(repos, "third-party/") {
		t.Fatal("bare third-party/ must be rejected")
	}
}

func TestDoctorRemoteWildcardRefChangeRejected(t *testing.T) {
	home, repos := remoteSelectorFixture(t)
	// Add a wildcard selector entry for tools/* so the wildcard branch runs.
	wildcard := RemoteSkillLockEntry{
		Repo: "upstream", Name: "deploy",
		Repository: "https://example.com/upstream.git", Ref: "main",
		Path: "third-party/tools/deploy", ConfiguredPath: "third-party/tools/*",
		Commit: "abc123", Target: "skills/third-party/upstream/deploy",
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	data, rerr := os.ReadFile(lockPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	var lock RemoteSkillsLock
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatal(err)
	}
	lock.Entries = append(lock.Entries, wildcard)
	lock.WildcardSelectors = append(lock.WildcardSelectors, RemoteWildcardSelectorLock{
		Repo: "upstream", Repository: "https://example.com/upstream.git", Ref: "main",
		Path: "third-party/tools/*",
	})
	nd, merr := json.MarshalIndent(lock, "", "  ")
	if merr != nil {
		t.Fatal(merr)
	}
	writeFileContent(t, lockPath, string(nd)+"\n")
	// Cache the deploy skill so cachedRemoteSkillExists passes.
	mkdirTestDir(t, filepath.Join(home, configDirName, "skills", "third-party", "upstream", "deploy"))
	writeFileContent(t, filepath.Join(home, configDirName, "skills", "third-party", "upstream", "deploy", "SKILL.md"), "# deploy\n")

	// Consistent state: the exact skill selector, the wildcard selector and
	// the repo-level selector all resolve.
	if !doctorRemoteSelectorResolves(repos, "third-party/upstream/lint") {
		t.Fatal("exact selector must resolve in consistent state")
	}
	if !doctorRemoteSelectorResolves(repos, "third-party/upstream/deploy") {
		t.Fatal("wildcard selector third-party/upstream/deploy must resolve in consistent state")
	}
	if !doctorRemoteSelectorResolves(repos, "third-party/upstream") {
		t.Fatal("repo-level selector must resolve in consistent state")
	}

	// Bump the configured Ref: every branch must now refuse.
	stale := append([]ForeignSkillRepository(nil), repos...)
	stale[0].Ref = "v2"
	if doctorRemoteSelectorResolves(stale, "third-party/upstream/lint") {
		t.Fatal("exact selector must fail after configured ref change")
	}
	if doctorRemoteSelectorResolves(stale, "third-party/upstream/deploy") {
		t.Fatal("wildcard selector must fail after configured ref change (Repository/Ref consistency)")
	}
	if doctorRemoteSelectorResolves(stale, "third-party/upstream") {
		t.Fatal("repo-level selector must fail after configured ref change")
	}
}

// ---------------------------------------------------------------------------
// L6: a real (non-dry-run) prune must actually remove the zombie project
// state and reflect the under-lock re-classification in plan.Removed/Kept.
// ---------------------------------------------------------------------------

func TestProjectsPruneRealRunRemovesZombieAndSyncsPlan(t *testing.T) {
	home, src, projectDir := projectsEnv(t)
	registerProjectsFixture(t, projectDir, src)

	// Second, zombie fixture: register then delete the project root.
	zombieDir := filepath.Join(t.TempDir(), "zombie")
	mkdirTestDir(t, zombieDir)
	registerProjectsFixture(t, zombieDir, src)
	zombieState := projectStateDirMust(t, zombieDir)
	if err := os.RemoveAll(zombieDir); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error { return cmdProjectsPrune([]string{}) })
	if err != nil {
		t.Fatalf("prune failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "REMOVED") || !strings.Contains(out, zombieState) {
		t.Fatalf("zombie state must be removed in a real prune, got:\n%s", out)
	}
	if strings.Contains(out, "re-classified as alive") {
		t.Fatalf("zombie must not be re-classified alive:\n%s", out)
	}
	if _, serr := os.Lstat(zombieState); serr == nil {
		t.Fatalf("zombie state directory survived real prune: %s", zombieState)
	}
	// Healthy project state untouched.
	healthyState := projectStateDirMust(t, projectDir)
	if _, serr := os.Lstat(healthyState); serr != nil {
		t.Fatalf("healthy state must survive: %v", serr)
	}
	_ = home
}
