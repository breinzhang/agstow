package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Round 11 (post round-5 final review) — High-1 / High-2 regressions.
// ---------------------------------------------------------------------------

// High-1: validateTargetRootBoundaryForProject must classify the raw
// targetRoot with PURE LEXICAL comparisons. The previous os.SameFile-based
// equality (sameCleanPath) let a symlink loop-back (ws-link -> real-ws making
// ws-link/proj and real-ws/proj the same inode) compare "equal" to the
// canonical project root and skip the ancestor symlink walk entirely.

// TestValidateTargetRootBoundaryForProjectRejectsSymlinkLoopbackSpellings
// pins High-1 regression 1: the same physical directory spelled through a
// symlinked workspace prefix must be rejected even though it is the same
// inode as the canonical in-project directory. Only the raw in-project
// spellings stay accepted.
func TestValidateTargetRootBoundaryForProjectRejectsSymlinkLoopbackSpellings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	base := t.TempDir()
	realWS := filepath.Join(base, "real-ws")
	projectRoot := filepath.Join(realWS, "proj")
	mkdirTestDir(t, filepath.Join(projectRoot, ".claude", "skills"))
	mkdirTestDir(t, filepath.Join(projectRoot, ".claude", "skills", "sub"))

	// ws-link -> real-ws: ws-link/proj is the SAME INODE as real-ws/proj.
	wsLink := filepath.Join(base, "ws-link")
	if err := os.Symlink(realWS, wsLink); err != nil {
		t.Fatal(err)
	}

	// Control: the raw spellings stay accepted.
	if err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, ".claude")); err != nil {
		t.Fatalf("raw in-project targetRoot must stay accepted: %v", err)
	}
	if err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, ".claude", "skills", "sub")); err != nil {
		t.Fatalf("raw nested in-project targetRoot must stay accepted: %v", err)
	}

	// Loop-back spellings (same inode as the accepted raw paths): both must
	// be explicitly rejected — the ancestor walk must not be skipped just
	// because the canonical target equals the canonical project root.
	for _, p := range []string{
		filepath.Join(wsLink, "proj"),
		filepath.Join(wsLink, "proj", ".claude", "skills", "sub"),
	} {
		err := validateTargetRootBoundaryForProject(projectRoot, p)
		if err == nil {
			t.Fatalf("symlink loop-back targetRoot %s must be rejected", p)
		}
		if !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("expected explicit symlink rejection for %s, got: %v", p, err)
		}
	}
}

// TestValidateTargetRootBoundaryForProjectRejectsLinkdirReenter pins High-1
// regression 2: a raw path that leaves the project through one symlinked
// directory and re-enters it through another (linkdir -> outside,
// outside/reenter -> proj) is lexically inside the project prefix yet
// physically escapes it — the volume-rooted ancestor walk must catch every
// hostile segment.
func TestValidateTargetRootBoundaryForProjectRejectsLinkdirReenter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	base := t.TempDir()
	realWS := filepath.Join(base, "real-ws")
	projectRoot := filepath.Join(realWS, "proj")
	outside := filepath.Join(base, "outside")
	mkdirTestDir(t, outside)
	mkdirTestDir(t, filepath.Join(projectRoot, "real", "deep"))

	// The hostile corridor: proj/linkdir -> outside, outside/reenter -> proj/real.
	createTestSymlinkOrSkip(t, outside, filepath.Join(projectRoot, "linkdir"))
	if err := os.Symlink(filepath.Join(projectRoot, "real"), filepath.Join(outside, "reenter")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		filepath.Join(projectRoot, "linkdir", "reenter"),
		filepath.Join(projectRoot, "linkdir", "reenter", ".claude"),
	} {
		err := validateTargetRootBoundaryForProject(projectRoot, p)
		if err == nil {
			t.Fatalf("linkdir/reenter targetRoot %s must be rejected", p)
		}
		if !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("expected explicit symlink rejection for %s, got: %v", p, err)
		}
	}

	// The same corridor spelled through the ws alias must also be rejected.
	wsLink := filepath.Join(base, "ws-link")
	if err := os.Symlink(realWS, wsLink); err != nil {
		t.Fatal(err)
	}
	err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(wsLink, "proj", "linkdir", "reenter"))
	if err == nil {
		t.Fatal("ws-link/proj/linkdir/reenter must be rejected")
	}
	if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("expected explicit symlink rejection, got: %v", err)
	}
}

// High-2: checkProjectLinks must validate every targetRoot boundary BEFORE
// any status inspection or repair runs, and doctor --fix must never write
// through an unsafe symlinked targetRoot.

// unsafeSymlinkTargetEnv registers a project whose project-state config
// declares TargetRoot -> projectDir/sym-target, a symlink pointing OUTSIDE
// the project (to outsideDir), and plants a lock file (via writeTestLockFile)
// containing a missing "skills/alpha" entry. The lock targetRoot spelled
// through the symlink cannot be classified lexically as inside the project,
// so the pre-validation must flag it and --fix must not create anything in
// outsideDir.
func unsafeSymlinkTargetEnv(t *testing.T) (home, src, projectDir, outsideDir, symTarget string) {
	t.Helper()
	home = t.TempDir()
	src = filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	projectDir = filepath.Join(t.TempDir(), "project")
	mkdirTestDir(t, projectDir)
	setTestHome(t, home)
	restore := chdirForTest(t, projectDir)
	t.Cleanup(restore)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}})
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if err := cmdImport([]string{"dev"}); err != nil {
		t.Fatalf("import failed: %v", err)
	}

	// The hostile target root: a project-local symlink to a directory
	// OUTSIDE the project.
	outsideDir = filepath.Join(filepath.Dir(projectDir), "outside")
	mkdirTestDir(t, outsideDir)
	symTarget = filepath.Join(projectDir, "sym-target")
	createTestSymlinkOrSkip(t, outsideDir, symTarget)

	// Plant a lock whose targetRoot is the symlinked path, with one missing
	// entry (the source exists, but the outside target dir has no link).
	writeTestLockFile(t, projectDir, symTarget, "skills", "alpha", filepath.Join(src, "skills", "alpha"))

	// Rewrite the persisted project config so its TargetRoot declares the
	// symlinked root too (declareMissing drift repair would otherwise use
	// the default .claude target root, which is safe).
	cfgPath := filepath.Join(projectStateDirMust(t, projectDir), configFileName)
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		ProjectRoot string              `json:"projectRoot"`
		SkillGroups []string            `json:"skillGroups,omitempty"`
		SourceRoot  string              `json:"sourceRoot,omitempty"`
		TargetRoot  string              `json:"targetRoot,omitempty"`
		Proxy       string              `json:"proxy,omitempty"`
		Links       map[string][]string `json:"links,omitempty"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("registered project config is not valid JSON: %v", err)
	}
	rec.TargetRoot = symTarget
	out, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(out, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	return home, src, projectDir, outsideDir, symTarget
}

// TestDoctorFixSkipsUnsafeSymlinkTargetRootWithoutWriting pins High-2: a
// lock/config targetRoot spelled through a project-local symlink escaping
// the project must be flagged as an ERROR before any inspection/repair, and
// doctor --fix must create NOTHING outside the project (zero disk writes
// through the hostile root).
func TestDoctorFixSkipsUnsafeSymlinkTargetRootWithoutWriting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	_, src, _, outsideDir, symTarget := unsafeSymlinkTargetEnv(t)

	out, err := tolerantDoctorRun(t, "--fix")
	if err == nil {
		t.Fatalf("doctor --fix must exit non-zero when a targetRoot escapes the project:\n%s", out)
	}
	if !strings.Contains(out, "is unsafe for this project") {
		t.Fatalf("report must flag the unsafe target root explicitly:\n%s", out)
	}

	// Zero disk writes through the hostile root: the outside directory the
	// symlink points at must stay completely empty.
	entries, readErr := os.ReadDir(outsideDir)
	if readErr != nil {
		t.Fatalf("outside dir must stay readable: %v", readErr)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("doctor --fix must create NOTHING outside the project via the symlinked targetRoot, found: %v", names)
	}

	// The hostile symlink itself must survive untouched, and the planted
	// lock entry must not be deleted (repairs are skipped, not pruned).
	if info, lstatErr := os.Lstat(symTarget); lstatErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("hostile symlink must survive untouched: %v %v", info, lstatErr)
	}
	after := readTestLock(t, symTarget)
	if len(after.Entries) != 1 || after.Entries[0].Kind != "skills" || after.Entries[0].Name != "alpha" {
		t.Fatalf("planted lock entry must survive the skipped repair: %+v", after.Entries)
	}

	// Sanity: the source skill the missing entry points at really exists, so
	// a naive --fix would have created the link outside the project.
	if _, statErr := os.Stat(filepath.Join(src, "skills", "alpha", "SKILL.md")); statErr != nil {
		t.Fatalf("precondition: source skill must exist: %v", statErr)
	}
}
