package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// High-1 regression: an external v1 --config stacked on a registered v2
// multi-target project must never inherit the state's multi-target TargetRoots
// or the first target's Links/SkillGroups projection.
// ---------------------------------------------------------------------------

// high1Fixture registers a v2 dual-target project (.agents -> alpha,
// .claude -> beta) via the real link flow, so the project state view carries
// both targets with independent per-target declarations.
func high1Fixture(t *testing.T) (src, proj string) {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	src = filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	writeFileContent(t, filepath.Join(src, "rules", "style.md"), "# style\n")
	proj = filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"--target", ".agents", "skills", "alpha"}); err != nil {
			t.Fatalf("link alpha into .agents: %v", err)
		}
		if err := cmdLink([]string{"--target", ".claude", "skills", "beta"}); err != nil {
			t.Fatalf("link beta into .claude: %v", err)
		}
	})
	return src, proj
}

// TestDoctorExternalV1OmittedTargetOnMultiTargetProjectNoResidue:
// a registered v2 dual-target project (.agents alpha, .claude beta); the
// external v1 --config omits targetRoot and declares only beta (which lives
// in the .claude target). Previously the state's TargetRoots ["​.agents"
// ".claude"] leaked into the merged diagnosis, making doctor report phantom
// targets/missing links. Doctor must diagnose exactly one effective target
// (the global default .claude) with zero ERROR and no TargetRoots residue.
func TestDoctorExternalV1OmittedTargetOnMultiTargetProjectNoResidue(t *testing.T) {
	src, proj := high1Fixture(t)
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"skills": {"beta"}},
	})
	var report doctorReport
	withWorkingDir(t, proj, func() {
		var err error
		report, _, err = doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config (v1 overlay without targetRoot) must not fail: %v\nchecks: %+v", err, report)
		}
	})
	checks := doctorScopeChecks(report, "")
	if len(checks) == 0 {
		t.Fatal("doctor must produce project-scope checks for the external v1 config")
	}
	for _, c := range checks {
		if c.Level == doctorLevelError {
			t.Fatalf("doctor must not report ERROR: %s (all: %+v)", c.Message, checks)
		}
		if strings.Contains(c.Message, "missing link") || strings.Contains(c.Message, "broken link") {
			t.Fatalf("no false positives allowed for the beta declaration: %s (all: %+v)", c.Message, checks)
		}
	}
	betaOK := false
	for _, c := range checks {
		if c.Level == doctorLevelOK && strings.Contains(c.Message, "skills/beta") {
			betaOK = true
		}
	}
	if !betaOK {
		t.Fatalf("doctor must diagnose the external beta declaration as OK; checks: %+v", checks)
	}
}

// TestApplyDoctorExternalV1CrossTargetNoFirstTargetLeak: the external v1
// --config pins "targetRoot": ".cursor" and declares rules/style.md. Neither
// apply nor doctor may leak the .agents first-target declarations (alpha)
// into .cursor, and doctor must report zero errors for the resulting state.
func TestApplyDoctorExternalV1CrossTargetNoFirstTargetLeak(t *testing.T) {
	src, proj := high1Fixture(t)
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".cursor",
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("apply --config (v1 overlay targeting .cursor): %v", err)
		}
		// .cursor must carry EXACTLY rules/style.md — no alpha leak from .agents.
		cursorInfo, err := os.Lstat(filepath.Join(proj, ".cursor", "rules", "style.md"))
		if err != nil {
			t.Fatalf(".cursor/rules/style.md must exist after apply: %v", err)
		}
		if cursorInfo.Mode()&os.ModeSymlink == 0 {
			t.Fatal(".cursor/rules/style.md must be a symlink")
		}
		assertMissing(t, filepath.Join(proj, ".cursor", "skills", "alpha"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills"))
		// .agents must stay untouched.
		if _, err := os.Lstat(filepath.Join(proj, ".agents", "skills", "alpha")); err != nil {
			t.Fatalf(".agents/skills/alpha must remain: %v", err)
		}
		lock := readTestLock(t, filepath.Join(proj, ".cursor"))
		if len(lock.Entries) != 1 || lock.Entries[0].Kind != "rules" || lock.Entries[0].Name != "style.md" {
			t.Fatalf(".cursor lock = %#v, want exactly [rules/style.md]", lock.Entries)
		}
		// Doctor must confirm the state is clean with zero errors.
		var report doctorReport
		report, _, err = doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config after cross-target apply must be clean: %v\nchecks: %+v", err, report)
		}
		checks := doctorScopeChecks(report, "")
		if n := doctorLevelCount(checks, doctorLevelError); n != 0 {
			t.Fatalf("doctor must report zero ERROR for the cross-target v1 overlay state: %+v", checks)
		}
		for _, c := range checks {
			if strings.Contains(c.Message, "alpha") {
				t.Fatalf(".agents first-target declaration leaked into the .cursor diagnosis: %+v (all: %+v)", c, checks)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Medium-2 regression: preflightAffectedTargetRoots must preflight ONLY the
// explicitly selected targets when --agent/--target is given. An external v2
// config whose UNSELECTED .claude target declares a missing skill must not
// fail an `apply --agent cursor` that only mounts the valid .cursor target.
// ---------------------------------------------------------------------------

func TestApplyExplicitAgentPreflightsOnlySelectedTargets(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "rules", "style.md"), "# style\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	// The .claude target declares a missing skill; the .cursor target is valid.
	overlay := writeOverlay(t, map[string]any{
		"schemaVersion": 2,
		"sourceRoot":    src,
		"targets": map[string]any{
			".claude": map[string]any{"links": map[string][]string{"skills": {"missing/nope"}}},
			".cursor": map[string]any{"links": map[string][]string{"rules": {"style.md"}}},
		},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--agent", "cursor"}); err != nil {
			t.Fatalf("apply --config ext_v2 --agent cursor must succeed even though the unselected .claude target declares a missing skill: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(proj, ".cursor", "rules", "style.md")); err != nil {
			t.Fatalf(".cursor/rules/style.md must be mounted: %v", err)
		}
		assertMissing(t, filepath.Join(proj, ".claude"))
	})
}

// ---------------------------------------------------------------------------
// Medium-1 regression: `import --config <aliasing ext> --agent claude,cursor
// --dry-run` must fail with the alias error BEFORE printing any target
// output (previously target 1 was printed, then target 2 errored).
// ---------------------------------------------------------------------------

func TestImportDryRunAliasedSecondTargetFailsWithZeroStdout(t *testing.T) {
	_, proj, ext2, claudeLockPath, claudeLockBytes := high3Fixture(t)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"beta"}}),
	})
	var err error
	var out string
	withWorkingDir(t, proj, func() {
		out, err = captureStdout(t, func() error {
			return cmdImport([]string{"--config", ext2, "--agent", "claude,cursor", "--dry-run", "g1"})
		})
	})
	if err == nil {
		t.Fatal("import --dry-run must reject the aliasing external config")
	}
	if !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
		t.Fatalf("expected the aliasing rejection error, got: %v", err)
	}
	if out != "" {
		t.Fatalf("import --dry-run must print NOTHING before failing, got %q", out)
	}
	// The first target (.claude) must be untouched and no project state lock
	// must have been created.
	assertHigh3Rejected(t, proj, claudeLockPath, claudeLockBytes, err)
}

// ---------------------------------------------------------------------------
// Low-1 regression: two unrelated files that merely share a parent directory
// are NOT an aliasing conflict. An external config that lives NEXT TO (not
// inside) the affected target's subtree must be accepted.
// ---------------------------------------------------------------------------

func TestExternalConfigSiblingOfTargetDirectoryIsAccepted(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
	})
	// ext config is a SIBLING of the .claude target directory (same parent),
	// sharing no path components with the affected link target itself.
	ext := filepath.Join(proj, "overlay.json")
	writeRawOverlayAt(t, ext, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".claude",
		"links":      map[string][]string{"skills": {"alpha"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", ext}); err != nil {
			t.Fatalf("apply must accept an external config that merely siblings the target directory: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(proj, ".claude", "skills", "alpha")); err != nil {
			t.Fatalf(".claude/skills/alpha must be linked: %v", err)
		}
	})
}

// ---------------------------------------------------------------------------
// Low-3 regression: doctor on an unregistered directory with a multi-segment
// relative target (.github/copilot) must derive projectRoot = cwd (not a
// filepath.Dir truncation of the resolved target), so lock health checks run.
// ---------------------------------------------------------------------------

func TestDoctorUnregisteredMultiSegmentRelativeTargetUsesCwdProjectRoot(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	mkdirTestDir(t, filepath.Join(proj, ".github", "copilot", "skills"))
	createTestSymlinkOrSkip(t, filepath.Join(src, "skills", "alpha"), filepath.Join(proj, ".github", "copilot", "skills", "alpha"))
	// Seed ONLY the per-target lock for the multi-segment relative target —
	// the project stays unregistered (no .state.lock, no projectRoot), so the
	// doctor unregistered-branch fix (projectRoot = cwd) is what makes the
	// lock-health checks reachable at all.
	// The doctor canonicalizes cwd for projectRoot and then resolves the
	// relative targetRoot against it; seed the lock with the SAME canonical
	// spellings (macOS /var -> /private/var) so lock and declared items match.
	projCanon, canonErr := canonicalAbsolutePath(proj)
	if canonErr != nil {
		t.Fatalf("canonicalAbsolutePath(proj): %v", canonErr)
	}
	writeProjectTestLock(t, projCanon, ".github/copilot", "skills", "alpha", filepath.Join(src, "skills", "alpha"))
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".github/copilot",
		"links":      map[string][]string{"skills": {"alpha"}},
	})
	withWorkingDir(t, proj, func() {
		var report doctorReport
		report, _, err := doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config with multi-segment relative target must not fail: %v\nchecks: %+v", err, report)
		}
		checks := doctorScopeChecks(report, "")
		found := false
		for _, c := range checks {
			if strings.Contains(c.Message, "skills/alpha") && c.Level == doctorLevelOK {
				found = true
			}
		}
		if !found {
			t.Fatalf("doctor must run lock-health checks for the .github/copilot target (projectRoot=cwd); checks: %+v", checks)
		}
	})
}
