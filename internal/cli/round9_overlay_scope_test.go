package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// High-1 regression: an external v1 --config stacked on a registered project
// must keep the project metadata (projectRoot/sourceRoot/gitExclude) of the
// record just read from the state path, and only overwrite gitExclude when the
// project actually declares one (a nil project gitExclude never erases the
// external overlay's value).
// ---------------------------------------------------------------------------

func TestApplyExternalV1InheritsProjectSourceRootOverGlobal(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	globalSrc := filepath.Join(home, "global-assets")
	projectSrc := filepath.Join(home, "project-assets")
	writeFileContent(t, filepath.Join(globalSrc, "rules", "global.md"), "# global\n")
	writeFileContent(t, filepath.Join(projectSrc, "rules", "style.md"), "# style\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	// The project registers sourceRoot; the global config points elsewhere.
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: globalSrc})
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", projectSrc}); err != nil {
			t.Fatalf("init: %v", err)
		}
	})
	// The external v1 overlay omits sourceRoot: the project's value wins.
	overlay := writeOverlay(t, map[string]any{
		"links": map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("apply --config (v1 overlay omitting sourceRoot): %v", err)
		}
		linkPath := filepath.Join(proj, ".claude", "rules", "style.md")
		resolved, err := os.Readlink(linkPath)
		if err != nil {
			t.Fatalf("read target link: %v", err)
		}
		if !strings.HasPrefix(resolved, projectSrc) {
			t.Fatalf("link %s must resolve inside the PROJECT sourceRoot %s, got %s", linkPath, projectSrc, resolved)
		}
		// Doctor must diagnose the very same sourceRoot.
		var report doctorReport
		report, _, err = doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config must be clean: %v\nchecks: %+v", err, report)
		}
		for _, c := range doctorScopeChecks(report, "") {
			if c.Level == doctorLevelError {
				t.Fatalf("doctor must report zero ERROR for the project-sourceRoot overlay: %+v", c)
			}
			if strings.Contains(c.Message, "missing link") || strings.Contains(c.Message, "broken link") {
				t.Fatalf("doctor reported a phantom link problem: %+v", c)
			}
		}
	})
}

func TestApplyExternalV1KeepsExternalGitExcludeWhenProjectHasNone(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "rules", "style.md"), "# style\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	// Register the project with a real link so ~/.agstow/projects/<sha>/agstow.json
	// exists with ProjectRoot set and GitExclude == nil.
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"skills", "alpha"}); err != nil {
			t.Fatalf("link alpha: %v", err)
		}
	})
	statePath := mustProjectStatePath(t, proj)
	if stateCfg, ok, err := readConfigIfExists(statePath); err != nil || !ok {
		t.Fatalf("expected registered project state at %s: ok=%v err=%v", statePath, ok, err)
	} else if stateCfg.GitExclude != nil {
		t.Fatalf("fixture expects nil project gitExclude, got %v", *stateCfg.GitExclude)
	}

	// Case 1: global gitExclude=nil, project gitExclude=nil, external overlay gitExclude=true.
	enabled := true
	extWithGitExclude := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"gitExclude": enabled,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		cfg, err := loadEffectiveConfig(Options{ConfigPath: extWithGitExclude})
		if err != nil {
			t.Fatalf("loadEffectiveConfig (external gitExclude=true): %v", err)
		}
		if cfg.GitExclude == nil || !*cfg.GitExclude {
			t.Fatalf("external overlay gitExclude=true must survive nil project record, got %v", cfg.GitExclude)
		}
		if cfg.ProjectRoot == "" {
			t.Fatal("rebuilt overlay config lost ProjectRoot")
		}
		// Doctor's overlay merge path must preserve the same gitExclude.
		docCfg, err := resolveOverlayTargetConfig(Options{ConfigPath: extWithGitExclude}, statePath, ".claude")
		if err != nil {
			t.Fatalf("resolveOverlayTargetConfig: %v", err)
		}
		if docCfg.GitExclude == nil || !*docCfg.GitExclude {
			t.Fatalf("doctor/overlay target config lost external gitExclude=true, got %v", docCfg.GitExclude)
		}
		if err := cmdApply([]string{"--config", extWithGitExclude}); err != nil {
			t.Fatalf("apply --config: %v", err)
		}
		report, _, err := doctorJSONTolerant(t, "--json", "--config", extWithGitExclude)
		if err != nil {
			t.Fatalf("doctor --config must succeed: %v\nreport: %+v", err, report)
		}
	})

	// Case 2: global gitExclude=true, project gitExclude=nil, external overlay omits gitExclude.
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: src, GitExclude: &enabled})
	extWithoutGitExclude := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		cfg, err := loadEffectiveConfig(Options{ConfigPath: extWithoutGitExclude})
		if err != nil {
			t.Fatalf("loadEffectiveConfig (global gitExclude=true): %v", err)
		}
		if cfg.GitExclude == nil || !*cfg.GitExclude {
			t.Fatalf("global gitExclude=true must not be wiped by nil project/overlay gitExclude, got %v", cfg.GitExclude)
		}
		noOverlayCfg, err := loadEffectiveConfig(Options{})
		if err != nil {
			t.Fatalf("loadEffectiveConfig (no overlay): %v", err)
		}
		if noOverlayCfg.GitExclude == nil || !*noOverlayCfg.GitExclude {
			t.Fatalf("global gitExclude=true must not be wiped by nil project gitExclude, got %v", noOverlayCfg.GitExclude)
		}
		// Verify doctor's checkGlobal also retains global gitExclude=true when merged with overlay.
		docCfg, err := resolveOverlayTargetConfig(Options{ConfigPath: extWithoutGitExclude}, statePath, ".claude")
		if err != nil {
			t.Fatalf("resolveOverlayTargetConfig (global gitExclude=true): %v", err)
		}
		if docCfg.GitExclude == nil || !*docCfg.GitExclude {
			t.Fatalf("doctor/overlay target config lost global gitExclude=true, got %v", docCfg.GitExclude)
		}
	})
}

// ---------------------------------------------------------------------------
// High-2 regression: an external v1 --config combined with an explicit CLI
// target selection must never leak one target's persisted declarations into a
// sibling target. Fixture: registered v2 project with .agents(alpha) and
// .claude(beta); every overlay below declares ONLY rules/style.md.
// ---------------------------------------------------------------------------

func high2OverlayTargets(t *testing.T) (src, proj string) {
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
			t.Fatalf("link alpha: %v", err)
		}
		if err := cmdLink([]string{"--target", ".claude", "skills", "beta"}); err != nil {
			t.Fatalf("link beta: %v", err)
		}
	})
	return src, proj
}

func assertOnlyStyleRules(t *testing.T, targetRoot string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(targetRoot, "rules"))
	if err != nil {
		t.Fatalf("read %s/rules: %v", targetRoot, err)
	}
	if len(entries) != 1 || entries[0].Name() != "style.md" {
		t.Fatalf("%s/rules must contain exactly style.md, got %v", targetRoot, entries)
	}
	if _, err := os.Lstat(filepath.Join(targetRoot, "skills")); err == nil {
		t.Fatalf("%s/skills must not be created: a sibling target's declarations leaked", targetRoot)
	}
}

func TestApplyExternalV1ConfigWithAgentCursorDoesNotLeakPersistedDecls(t *testing.T) {
	src, proj := high2OverlayTargets(t)
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--agent", "cursor"}); err != nil {
			t.Fatalf("apply --config --agent cursor: %v", err)
		}
		assertOnlyStyleRules(t, filepath.Join(proj, ".cursor"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills", "beta"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills", "alpha"))
		// The registered targets keep their own links untouched.
		assertPathExists(t, filepath.Join(proj, ".claude", "skills", "beta"))
		assertPathExists(t, filepath.Join(proj, ".agents", "skills", "alpha"))
	})
}

func TestApplyExternalV1ConfigWithTargetFlagScopesToThatTargetOnly(t *testing.T) {
	src, proj := high2OverlayTargets(t)
	// This overlay pins targetRoot .claude; the CLI asks for .cursor.
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".claude",
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--target", ".cursor"}); err != nil {
			t.Fatalf("apply --config --target .cursor: %v", err)
		}
		assertOnlyStyleRules(t, filepath.Join(proj, ".cursor"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills", "beta"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills", "alpha"))
	})
}

func TestApplyExternalV1ConfigMultiAgentKeepsEachTargetIsolated(t *testing.T) {
	src, proj := high2OverlayTargets(t)
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--agent", "claude,cursor"}); err != nil {
			t.Fatalf("apply --config --agent claude,cursor: %v", err)
		}
		// .claude = its own persisted beta + the overlay's rules/style.md.
		assertPathExists(t, filepath.Join(proj, ".claude", "skills", "beta"))
		assertPathExists(t, filepath.Join(proj, ".claude", "rules", "style.md"))
		// .cursor = ONLY the overlay's rules/style.md — zero leakage.
		assertOnlyStyleRules(t, filepath.Join(proj, ".cursor"))
	})
}

// ---------------------------------------------------------------------------
// Medium-1 regression: a TRADITIONAL v1 project record (.claude/beta) stacked
// with an external v1 --config omitting targetRoot must keep its persisted
// declaration — doctor may not warn about an undeclared link, and
// apply --prune may not delete the managed symlink.
// ---------------------------------------------------------------------------

func medium1V1Project(t *testing.T) (src, proj string) {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	src = filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	writeFileContent(t, filepath.Join(src, "rules", "style.md"), "# style\n")
	proj = filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"skills", "beta"}); err != nil {
			t.Fatalf("link beta: %v", err)
		}
	})
	// Rewrite the registered record as a LEGACY v1 config (flat targetRoot,
	// no targets map): the shape every pre-v0.3.0 project still has on disk.
	statePath := mustProjectStatePath(t, proj)
	writeTestConfig(t, statePath, Config{
		ProjectRoot: proj,
		SourceRoot:  src,
		TargetRoot:  ".claude",
		Links:       map[string][]string{"skills": {"beta"}},
	})
	return src, proj
}

func TestDoctorExternalV1OverLegacyV1ProjectNoUndeclaredWarn(t *testing.T) {
	src, proj := medium1V1Project(t)
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	// Mount the overlay's declaration first so doctor diagnoses a state that
	// owns it; the point of the test is the LEGACY record's beta, which must
	// not be reported as undeclared.
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("apply --config before doctor: %v", err)
		}
	})
	withWorkingDir(t, proj, func() {
		report, _, err := doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config on a legacy v1 project must not fail: %v\nchecks: %+v", err, report)
		}
		checks := doctorScopeChecks(report, "")
		for _, c := range checks {
			if c.Level == doctorLevelError {
				t.Fatalf("doctor must not report ERROR: %+v", c)
			}
			if strings.Contains(c.Message, "undeclared") || strings.Contains(c.Message, "not declared") {
				t.Fatalf("the legacy v1 record's own beta declaration must not be reported as undeclared: %+v (all: %+v)", c, checks)
			}
		}
	})
}

func TestApplyPruneExternalV1OverLegacyV1ProjectKeepsManagedLink(t *testing.T) {
	src, proj := medium1V1Project(t)
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--prune", "--config", overlay}); err != nil {
			t.Fatalf("apply --prune --config: %v", err)
		}
		// The persisted beta link must survive the prune…
		betaPath := filepath.Join(proj, ".claude", "skills", "beta")
		info, err := os.Lstat(betaPath)
		if err != nil {
			t.Fatalf("apply --prune deleted the legacy record's managed link %s: %v", betaPath, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s must still be a symlink", betaPath)
		}
		// …and the overlay's new declaration must be mounted.
		if _, err := os.Lstat(filepath.Join(proj, ".claude", "rules", "style.md")); err != nil {
			t.Fatalf(".claude/rules/style.md must be linked: %v", err)
		}
		lock := readTestLock(t, filepath.Join(proj, ".claude"))
		names := map[string]bool{}
		for _, e := range lock.Entries {
			names[e.Kind+"/"+e.Name] = true
		}
		if !names["skills/beta"] || !names["rules/style.md"] {
			t.Fatalf(".claude lock = %#v, want skills/beta AND rules/style.md", lock.Entries)
		}
	})
}

// ---------------------------------------------------------------------------
// Low-3 regression: `status --config` resolves the CLI target selection BEFORE
// the external-config preflight, exactly like apply/link/unlink/import, so an
// aliased config is rejected the same deterministic way everywhere.
// ---------------------------------------------------------------------------

func TestStatusConfigRejectsAliasedConfigLikeApply(t *testing.T) {
	_, proj, ext2, _, _ := high3Fixture(t)
	for _, cmd := range []string{"apply", "status"} {
		withWorkingDir(t, proj, func() {
			var err error
			switch cmd {
			case "apply":
				err = cmdApply([]string{"--config", ext2, "--agent", "claude,cursor"})
			case "status":
				err = cmdStatus([]string{"--config", ext2, "--agent", "claude,cursor"})
			}
			if err == nil {
				t.Fatalf("%s --config with a config residing inside an affected target must fail", cmd)
			}
			if !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
				t.Fatalf("%s must report the alias guard error, got: %v", cmd, err)
			}
		})
	}
}

// mustProjectStatePath resolves the state config path of an absolute project.
func mustProjectStatePath(t *testing.T, projectRoot string) string {
	t.Helper()
	dir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatalf("projectStateDir: %v", err)
	}
	return filepath.Join(dir, configFileName)
}

// ---------------------------------------------------------------------------
// Round-6 final closure regressions (Items 1, 2, 3, 4):
// ---------------------------------------------------------------------------

// Item 1(a): external v1 declaring ONLY links.skills or ONLY skillGroups must
// apply cleanly to --agent cursor / --target .cursor without dropping skills
// or erroring as empty.
func TestApplyExternalV1SkillsAndGroupsToCursorAgent(t *testing.T) {
	t.Run("links_skills_only", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		src := filepath.Join(home, "src")
		writeFileContent(t, filepath.Join(src, "skills", "gamma", "SKILL.md"), "# gamma\n")
		proj := filepath.Join(home, "proj")
		mkdirTestDir(t, proj)
		overlay := writeOverlay(t, map[string]any{
			"sourceRoot": src,
			"links":      map[string][]string{"skills": {"gamma"}},
		})
		withWorkingDir(t, proj, func() {
			if err := cmdApply([]string{"--config", overlay, "--agent", "cursor"}); err != nil {
				t.Fatalf("apply --config (v1 skills only) --agent cursor: %v", err)
			}
			assertPathExists(t, filepath.Join(proj, ".cursor", "skills", "gamma", "SKILL.md"))
			assertMissing(t, filepath.Join(proj, ".claude"))
		})
	})

	t.Run("skill_groups_only", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		src := filepath.Join(home, "src")
		writeFileContent(t, filepath.Join(src, "skills", "gamma", "SKILL.md"), "# gamma\n")
		proj := filepath.Join(home, "proj")
		mkdirTestDir(t, proj)
		writeTestGroupStore(t, map[string]skillGroupKinds{
			"dev": testKinds(map[string][]string{"skills": {"gamma"}}),
		})
		overlay := writeOverlay(t, map[string]any{
			"sourceRoot":  src,
			"skillGroups": []string{"dev"},
		})
		withWorkingDir(t, proj, func() {
			if err := cmdApply([]string{"--config", overlay, "--agent", "cursor"}); err != nil {
				t.Fatalf("apply --config (v1 skillGroups only) --agent cursor: %v", err)
			}
			assertPathExists(t, filepath.Join(proj, ".cursor", "skills", "gamma", "SKILL.md"))
			assertMissing(t, filepath.Join(proj, ".claude"))
		})
	})
}

// Item 1(b): registered .claude(skills/beta) and .cursor(skills/delta);
// external v1 declares ONLY rules/style.md; `apply --config overlay --agent
// cursor,claude` (reverse order!) must give .cursor = delta + style.md and
// .claude = beta + style.md with ZERO leakage from .cursor into .claude.
func TestApplyExternalV1ReverseMultiAgentNoCrossTargetLeak(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	writeFileContent(t, filepath.Join(src, "skills", "delta", "SKILL.md"), "# delta\n")
	writeFileContent(t, filepath.Join(src, "rules", "style.md"), "# style\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"--agent", "claude", "skills", "beta"}); err != nil {
			t.Fatalf("link beta -> .claude: %v", err)
		}
		if err := cmdLink([]string{"--agent", "cursor", "skills", "delta"}); err != nil {
			t.Fatalf("link delta -> .cursor: %v", err)
		}
	})
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--agent", "cursor,claude"}); err != nil {
			t.Fatalf("apply --config --agent cursor,claude: %v", err)
		}
		// .cursor gets delta + style.md (no beta)
		assertPathExists(t, filepath.Join(proj, ".cursor", "skills", "delta", "SKILL.md"))
		assertPathExists(t, filepath.Join(proj, ".cursor", "rules", "style.md"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills", "beta"))
		// .claude gets beta + style.md (no delta)
		assertPathExists(t, filepath.Join(proj, ".claude", "skills", "beta", "SKILL.md"))
		assertPathExists(t, filepath.Join(proj, ".claude", "rules", "style.md"))
		assertMissing(t, filepath.Join(proj, ".claude", "skills", "delta"))
	})
}

// Item 1(c): registered .agents(rules/agent-only.md); external v2 declares
// ONLY .claude(skills/alpha) and .cursor(skills/beta); `apply --config
// overlay_v2.json` must NOT leak .agents's rules/agent-only.md into .claude or
// .cursor, and doctor --config must report clean (0 WARN, 0 ERROR).
func TestApplyExternalV2DoesNotLeakUnrelatedRegisteredTarget(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	writeFileContent(t, filepath.Join(src, "rules", "agent-only.md"), "# agent-only\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"--agent", "agents", "rules", "agent-only.md"}); err != nil {
			t.Fatalf("link agent-only.md -> .agents: %v", err)
		}
	})
	overlayV2 := writeOverlay(t, map[string]any{
		"schemaVersion": 2,
		"sourceRoot":    src,
		"targets": map[string]any{
			".claude": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
			".cursor": map[string]any{"links": map[string][]string{"skills": {"beta"}}},
		},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlayV2}); err != nil {
			t.Fatalf("apply --config overlay_v2: %v", err)
		}
		assertPathExists(t, filepath.Join(proj, ".claude", "skills", "alpha", "SKILL.md"))
		assertMissing(t, filepath.Join(proj, ".claude", "rules", "agent-only.md"))
		assertMissing(t, filepath.Join(proj, ".claude", "rules"))
		assertPathExists(t, filepath.Join(proj, ".cursor", "skills", "beta", "SKILL.md"))
		assertMissing(t, filepath.Join(proj, ".cursor", "rules", "agent-only.md"))
		assertMissing(t, filepath.Join(proj, ".cursor", "rules"))
		// .agents keeps its own link untouched.
		assertPathExists(t, filepath.Join(proj, ".agents", "rules", "agent-only.md"))

		report, _, err := doctorJSONTolerant(t, "--json", "--config", overlayV2)
		if err != nil {
			t.Fatalf("doctor --config overlay_v2 must be clean: %v\nreport: %+v", err, report)
		}
		checks := doctorScopeChecks(report, "")
		if n := doctorLevelCount(checks, doctorLevelError); n != 0 {
			t.Fatalf("doctor --config overlay_v2 reported %d ERROR: %+v", n, checks)
		}
		if n := doctorLevelCount(checks, doctorLevelWarn); n != 0 {
			t.Fatalf("doctor --config overlay_v2 reported %d WARN: %+v", n, checks)
		}
	})
}

// Item 1(d): same-kind override consistency between `apply --prune --config`
// and `doctor --config`. Project links .claude/skills/old-skill; external v1
// declares targetRoot=".claude" and links.skills=["new-skill"]. `apply --prune
// --config` prunes old-skill and mounts new-skill; subsequent `doctor --config`
// reports OK with 0 WARN and 0 ERROR.
func TestApplyPruneAndDoctorAgreeOnExternalV1SameKindOverride(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "old-skill", "SKILL.md"), "# old\n")
	writeFileContent(t, filepath.Join(src, "skills", "new-skill", "SKILL.md"), "# new\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"skills", "old-skill"}); err != nil {
			t.Fatalf("link old-skill: %v", err)
		}
	})
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".claude",
		"links":      map[string][]string{"skills": {"new-skill"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--prune", "--config", overlay}); err != nil {
			t.Fatalf("apply --prune --config: %v", err)
		}
		assertMissing(t, filepath.Join(proj, ".claude", "skills", "old-skill"))
		assertPathExists(t, filepath.Join(proj, ".claude", "skills", "new-skill", "SKILL.md"))

		report, _, err := doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config after prune must succeed: %v\nreport: %+v", err, report)
		}
		checks := doctorScopeChecks(report, "")
		if n := doctorLevelCount(checks, doctorLevelError); n != 0 {
			t.Fatalf("doctor --config reported %d ERROR: %+v", n, checks)
		}
		if n := doctorLevelCount(checks, doctorLevelWarn); n != 0 {
			t.Fatalf("doctor --config reported %d WARN: %+v", n, checks)
		}
	})
}

// Item 2: external --config residing inside .claude/overlay.json (for apply)
// or .claude/skills/alpha/overlay.json (for doctor) must be rejected with the
// alias error.
func TestExternalConfigInsideTargetRootAndSkillRejectedByApplyAndDoctor(t *testing.T) {
	t.Run("apply_rejects_config_inside_claude_target_root", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		src := filepath.Join(home, "src")
		writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
		proj := filepath.Join(home, "proj")
		mkdirTestDir(t, filepath.Join(proj, ".claude"))
		cfgPath := filepath.Join(proj, ".claude", "overlay.json")
		writeRawOverlayAt(t, cfgPath, map[string]any{
			"sourceRoot": src,
			"targetRoot": ".claude",
			"links":      map[string][]string{"skills": {"alpha"}},
		})
		withWorkingDir(t, proj, func() {
			err := cmdApply([]string{"--config", filepath.Join(".claude", "overlay.json")})
			if err == nil {
				t.Fatal("apply --config .claude/overlay.json must fail with alias rejection")
			}
			if !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
				t.Fatalf("expected alias rejection error, got: %v", err)
			}
		})
	})

	t.Run("doctor_rejects_config_inside_claude_skills_alpha", func(t *testing.T) {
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
			if err := cmdLink([]string{"skills", "alpha"}); err != nil {
				t.Fatalf("link alpha: %v", err)
			}
		})
		// Write overlay.json inside the linked skill directory.
		cfgPath := filepath.Join(proj, ".claude", "skills", "alpha", "overlay.json")
		writeRawOverlayAt(t, cfgPath, map[string]any{
			"sourceRoot": src,
			"targetRoot": ".claude",
			"links":      map[string][]string{"skills": {"alpha"}},
		})
		withWorkingDir(t, proj, func() {
			err := cmdDoctor([]string{"--config", filepath.Join(".claude", "skills", "alpha", "overlay.json")})
			if err == nil {
				t.Fatal("doctor --config .claude/skills/alpha/overlay.json must fail with alias rejection")
			}
			if !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
				t.Fatalf("expected alias rejection error, got: %v", err)
			}
			// Also verify the symlink-reachable real source path is caught by
			// doctor's externalConfigAliasError.
			srcOverlay := filepath.Join(src, "skills", "alpha", "overlay.json")
			report, _, docErr := doctorJSONTolerant(t, "--json", "--config", srcOverlay)
			if docErr == nil {
				t.Fatalf("doctor --config %s (reachable via .claude/skills/alpha symlink) must fail; report: %+v", srcOverlay, report)
			}
			foundAliasErr := false
			for _, c := range doctorScopeChecks(report, "") {
				if c.Level == doctorLevelError && strings.Contains(c.Message, "must not alias or reside inside affected link target") {
					foundAliasErr = true
				}
			}
			if !foundAliasErr && !strings.Contains(docErr.Error(), "must not alias") {
				t.Fatalf("expected alias rejection from doctor for %s, err=%v checks=%+v", srcOverlay, docErr, doctorScopeChecks(report, ""))
			}
		})
	})
}

// Item 3: `status --config` read-only / allowMissingSource contract across 4
// scenarios: (1) no global sourceRoot, (2) only --src passed, (3) deleted
// source skill reported as broken, (4) passing .state.lock returns "must not
// alias" instead of a JSON parse error.
func TestStatusConfigReadOnlyAndPreflightOrder(t *testing.T) {
	t.Run("no_global_source_root", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		src := filepath.Join(home, "src")
		writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
		proj := filepath.Join(home, "proj")
		mkdirTestDir(t, proj)
		// Seed a link using --src without initializing global config.
		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"--src", src, "skills", "alpha"}); err != nil {
				t.Fatalf("link: %v", err)
			}
		})
		// Ensure global config has no sourceRoot.
		_ = os.Remove(mustGlobalPath(t))
		overlay := writeOverlay(t, map[string]any{
			"targetRoot": ".claude",
			"links":      map[string][]string{"skills": {"alpha"}},
		})
		withWorkingDir(t, proj, func() {
			out, err := captureStdout(t, func() error {
				return cmdStatus([]string{"--config", overlay})
			})
			if err != nil {
				t.Fatalf("status --config without global sourceRoot must succeed: %v", err)
			}
			if !strings.Contains(out, "alpha") {
				t.Fatalf("status output should list alpha, got:\n%s", out)
			}
		})
	})

	t.Run("only_cli_src_flag", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		src := filepath.Join(home, "src")
		writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
		proj := filepath.Join(home, "proj")
		mkdirTestDir(t, proj)
		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"--src", src, "skills", "alpha"}); err != nil {
				t.Fatalf("link: %v", err)
			}
		})
		_ = os.Remove(mustGlobalPath(t))
		overlay := writeOverlay(t, map[string]any{
			"targetRoot": ".claude",
			"links":      map[string][]string{"skills": {"alpha"}},
		})
		withWorkingDir(t, proj, func() {
			out, err := captureStdout(t, func() error {
				return cmdStatus([]string{"--src", src, "--config", overlay})
			})
			if err != nil {
				t.Fatalf("status --src --config must succeed: %v", err)
			}
			if !strings.Contains(out, "alpha") {
				t.Fatalf("status output should list alpha, got:\n%s", out)
			}
		})
	})

	t.Run("deleted_source_skill_reports_broken", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		src := filepath.Join(home, "src")
		skillDir := filepath.Join(src, "skills", "alpha")
		writeFileContent(t, filepath.Join(skillDir, "SKILL.md"), "# alpha\n")
		proj := filepath.Join(home, "proj")
		mkdirTestDir(t, proj)
		withWorkingDir(t, proj, func() {
			if err := cmdInit([]string{"--src", src}); err != nil {
				t.Fatalf("init: %v", err)
			}
			if err := cmdLink([]string{"skills", "alpha"}); err != nil {
				t.Fatalf("link: %v", err)
			}
		})
		// Delete the source skill on disk; status must succeed and report broken.
		if err := os.RemoveAll(skillDir); err != nil {
			t.Fatalf("remove source skill: %v", err)
		}
		overlay := writeOverlay(t, map[string]any{
			"sourceRoot": src,
			"targetRoot": ".claude",
			"links":      map[string][]string{"skills": {"alpha"}},
		})
		withWorkingDir(t, proj, func() {
			out, err := captureStdout(t, func() error {
				return cmdStatus([]string{"--config", overlay})
			})
			if err != nil {
				t.Fatalf("status --config with deleted source skill must succeed: %v", err)
			}
			if !strings.Contains(out, "broken") {
				t.Fatalf("status --config must report broken for deleted source skill, got:\n%s", out)
			}
		})
	})

	t.Run("state_lock_rejected_with_must_not_alias", func(t *testing.T) {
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
			if err := cmdLink([]string{"skills", "alpha"}); err != nil {
				t.Fatalf("link: %v", err)
			}
		})
		stateLock := filepath.Join(filepath.Dir(mustProjectStatePath(t, proj)), projectStateLockFileName)
		// Ensure the empty .state.lock file exists on disk.
		if _, err := os.Stat(stateLock); os.IsNotExist(err) {
			writeFileContent(t, stateLock, "")
		}
		withWorkingDir(t, proj, func() {
			err := cmdStatus([]string{"--config", stateLock})
			if err == nil {
				t.Fatal("status --config .state.lock must fail")
			}
			if !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("status --config .state.lock must report 'must not alias' (not JSON parse error), got: %v", err)
			}
		})
	})
}

// Item 4: preflightAffectedTargetRoots must return ONLY the explicitly selected
// CLI targets when --agent / --target is specified. A registered project whose
// unselected .claude target has a deleted skill beta must NOT fail an
// `apply --config overlay.json --agent cursor` that mounts .cursor/rules/style.md.
func TestApplyExplicitAgentIgnoresBrokenUnselectedV1Target(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	betaDir := filepath.Join(src, "skills", "beta")
	writeFileContent(t, filepath.Join(betaDir, "SKILL.md"), "# beta\n")
	writeFileContent(t, filepath.Join(src, "rules", "style.md"), "# style\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"--agent", "claude", "skills", "beta"}); err != nil {
			t.Fatalf("link beta -> .claude: %v", err)
		}
	})
	// Delete beta from source so .claude's persisted declaration is now broken.
	if err := os.RemoveAll(betaDir); err != nil {
		t.Fatalf("remove beta source: %v", err)
	}
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--agent", "cursor"}); err != nil {
			t.Fatalf("apply --config overlay --agent cursor must not fail due to unselected .claude's deleted skill beta: %v", err)
		}
		assertPathExists(t, filepath.Join(proj, ".cursor", "rules", "style.md"))
		assertMissing(t, filepath.Join(proj, ".cursor", "skills"))
	})
}
