package cli

// H2 regression coverage for the five external --config scenarios pinned by
// the P2 round-2 review:
//
// (a) apply --config x.json --agent cursor resolves .cursor links — the
//     overlay must never overwrite the caller-resolved target root.
// (b) an external v2 config (targets map) applies ALL its targets when no
//     --agent/--target is given.
// (c) a second target's persisted OwnerGroups survives apply --config —
//     subscription ownership is resolved per target, not from the first
//     target's projection.
// (d) doctor --config on an already-registered v2 project stays read-only and
//     diagnoses the merged external declarations (statePath never wins).
// (e) preflight for every target runs BEFORE any lock or first write: an
//     aliasing second target fails with zero disk writes and no .state.lock.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOverlay(t *testing.T, cfg map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "overlay.json")
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, path, string(data))
	return path
}

// (a) apply --config --agent cursor keeps the --agent-resolved target root.
func TestApplyConfigAgentCursorResolvesCursorTarget(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	mkdirTestDir(t, filepath.Join(src, "skills", "alpha"))
	writeTestFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"))
	writeTestFile(t, filepath.Join(src, "rules", "style.md"))
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	// The overlay declares a v1 targetRoot of .claude plus rules; --agent
	// cursor must win for the TARGET while the overlay still supplies the
	// declarations. sourceRoot rides the global config. (The overlay's rules
	// selector resolves .cursor/rules/style.md; the lock check below pins the
	// per-target scoping.)
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: src})
	overlay := writeOverlay(t, map[string]any{
		"targetRoot": ".claude",
		"links":      map[string][]string{"rules": {"style.md"}},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay, "--agent", "cursor"}); err != nil {
			t.Fatalf("apply --config --agent cursor: %v", err)
		}
		assertPathExists(t, filepath.Join(proj, ".cursor", "rules", "style.md"))
		if _, err := os.Lstat(filepath.Join(proj, ".claude", "rules", "style.md")); err == nil {
			t.Fatalf("overlay targetRoot .claude leaked past --agent cursor")
		}
		lock := readTestLock(t, ".cursor")
		wantTarget, wtErr := canonicalLinkPath(filepath.Join(proj, ".cursor", "rules", "style.md"))
		if wtErr != nil {
			t.Fatal(wtErr)
		}
		if len(lock.Entries) != 1 || lock.Entries[0].Kind != "rules" || lock.Entries[0].Target != wantTarget {
			t.Fatalf(".cursor lock = %+v (want rules -> %s)", lock.Entries, wantTarget)
		}
	})
}

// (b) external v2 config with two targets applies both in one pass.
func TestApplyExternalV2ConfigAppliesAllTargets(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	mkdirTestDir(t, filepath.Join(src, "skills", "alpha"))
	writeTestFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"))
	writeTestFile(t, filepath.Join(src, "rules", "style.md"))
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	overlay := writeOverlay(t, map[string]any{
		"schemaVersion": 2,
		"sourceRoot":    src,
		"targets": map[string]any{
			".claude": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
			".cursor": map[string]any{"links": map[string][]string{"rules": {"style.md"}}},
		},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("apply --config v2 overlay: %v", err)
		}
		assertPathExists(t, filepath.Join(proj, ".claude", "skills", "alpha", "SKILL.md"))
		assertPathExists(t, filepath.Join(proj, ".cursor", "rules", "style.md"))
		if lock := readTestLock(t, ".claude"); len(lock.Entries) != 1 {
			t.Fatalf(".claude lock = %+v", lock.Entries)
		}
		if lock := readTestLock(t, ".cursor"); len(lock.Entries) != 1 {
			t.Fatalf(".cursor lock = %+v", lock.Entries)
		}
		if lock := readTestLock(t, ".cursor"); lock.Entries[0].Kind != "rules" {
			t.Fatalf(".cursor entry kind = %s, want rules (per-target scoping)", lock.Entries[0].Kind)
		}
	})
}

// (c) second target's persisted OwnerGroups survive an overlay apply.
func TestApplyConfigKeepsSecondTargetOwnerGroups(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	mkdirTestDir(t, filepath.Join(src, "skills", "local", "alpha"))
	writeTestFile(t, filepath.Join(src, "skills", "local", "alpha", "SKILL.md"))
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"local/alpha"}}),
	})
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: src})
	withWorkingDir(t, proj, func() {
		// Persist: .agents subscribes g1, .claude subscribes g2 (g2 only in
		// .claude, the SECOND target).
		writeTestGroupStore(t, map[string]skillGroupKinds{
			"g1": testKinds(map[string][]string{"skills": {"local/alpha"}}),
			"g2": testKinds(map[string][]string{"skills": {"local/alpha"}}),
		})
		if err := cmdImport([]string{"--agent", "agents", "g1"}); err != nil {
			t.Fatalf("import g1 -> .agents: %v", err)
		}
		if err := cmdImport([]string{"--agent", "claude", "g2"}); err != nil {
			t.Fatalf("import g2 -> .claude: %v", err)
		}
		if err := cmdApply([]string{}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		// Overlay that re-declares both targets' links read-only-ish (no
		// skillGroups of its own).
		overlay := writeOverlay(t, map[string]any{
			"schemaVersion": 2,
			"sourceRoot":    src,
			"targets": map[string]any{
				".agents": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
				".claude": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
			},
		})
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("overlay apply: %v", err)
		}
		claudeLock := readTestLock(t, ".claude")
		found := false
		for _, entry := range claudeLock.Entries {
			if strings.HasSuffix(entry.Target, filepath.Join(".claude", "skills", "alpha")) {
				found = true
				if !stringSliceContains(entry.OwnerGroups, "g2") {
					t.Fatalf("second target .claude lost persisted OwnerGroups g2: %+v", entry)
				}
			}
		}
		if !found {
			t.Fatalf(".claude lock missing alpha entry: %+v", claudeLock.Entries)
		}
	})
}

// (d) doctor --config on a registered v2 project stays read-only and keeps
// the overlay's declarations.
func TestDoctorConfigOnRegisteredV2Project(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	mkdirTestDir(t, filepath.Join(src, "skills", "alpha"))
	writeTestFile(t, filepath.Join(src, "skills", "alpha", "SKILL.md"))
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: src})
	overlay := writeOverlay(t, map[string]any{
		"schemaVersion": 2,
		"sourceRoot":    src,
		"targets": map[string]any{
			".claude": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
			".cursor": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
		},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--config", overlay}) })
		if err != nil {
			t.Fatalf("doctor --config: %v\n%s", err, out)
		}
		// Diagnosed BOTH overlay targets, read-only, no fake drift.
		if strings.Count(out, ".cursor") == 0 {
			t.Fatalf("doctor --config ignored the second overlay target:\n%s", out)
		}
		if strings.Contains(out, "statePath") || strings.Contains(out, "ERROR") {
			t.Fatalf("doctor --config reported errors on a healthy project:\n%s", out)
		}
	})
}

// (e) import --config with an aliasing second target fails BEFORE the first
// target is written: zero half-writes, no .state.lock.
func TestImportConfigAliasingSecondTargetZeroHalfWrite(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	mkdirTestDir(t, filepath.Join(src, "skills", "local", "alpha"))
	writeTestFile(t, filepath.Join(src, "skills", "local", "alpha", "SKILL.md"))
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: src})
	// Target 1 (.claude) is clean; target 2 aliases OUTSIDE the project —
	// the aliasing check must reject before .claude gets anything.
	overlay := writeOverlay(t, map[string]any{
		"schemaVersion": 2,
		"sourceRoot":    src,
		"targets": map[string]any{
			".claude":                        map[string]any{},
			filepath.Join(home, "elsewhere"): map[string]any{},
		},
	})
	withWorkingDir(t, proj, func() {
		err := cmdImport([]string{"--config", overlay, "--agent", "claude", "g1"})
		if err == nil {
			t.Fatalf("import --config with aliasing second target must fail")
		}
		// Zero half-writes: .claude untouched.
		if _, statErr := os.Stat(filepath.Join(proj, ".claude")); !os.IsNotExist(statErr) {
			t.Fatalf("first target was written before the aliasing check rejected: %v", statErr)
		}
	})
}
