package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Round 3 #3: Symlink ancestor ABOVE relative targetRoot and single-stage
// whitespace-padded "."/".." selector rejection.
func TestTargetRootSymlinkAncestorAboveTargetAndSelectorWhitespaceDots(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	outsideDir := filepath.Join(tmp, "outside")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "one", "SKILL.md"))
	mkdirTestDir(t, projectRoot)
	mkdirTestDir(t, outsideDir)

	// Single-stage segment validation rejects whitespace-padded "." and "..".
	for _, bad := range []string{"custom/ .. /one", "custom/ . /one", " .. /one", "custom/ one"} {
		if _, err := resolveSkillsWithForeign(sourceRoot, filepath.Join(projectRoot, ".claude"), bad, nil); err == nil {
			t.Fatalf("expected invalid selector %q to be rejected", bad)
		}
		if err := validateRelativeSelectorPath(bad, true); err == nil {
			t.Fatalf("validateRelativeSelectorPath(%q) unexpectedly succeeded", bad)
		}
	}

	// Symlink ancestor ABOVE relative targetRoot (nested -> outsideDir, target=nested/.claude).
	nestedLink := filepath.Join(projectRoot, "nested")
	createTestSymlinkOrSkip(t, outsideDir, nestedLink)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		err := cmdLink([]string{"--target", filepath.Join("nested", ".claude"), "skills", "custom/one"})
		if err == nil || !strings.Contains(err.Error(), "symbolic link component") {
			t.Fatalf("expected symlink ancestor above targetRoot rejection, got %v", err)
		}
	})
}

// Round 3 #4 (superseded by P2): native multi-target projects keep fully
// independent declarations per target, so cross-target link/import/apply
// with an explicit --target must succeed and record isolated state. The
// old single-target mixing rejection now only guards the unpinned flow.
func TestCrossTargetWriteRejectionWithoutExternalConfig(t *testing.T) {
	_, source, project := groupFixture(t)
	writeTestFile(t, filepath.Join(source, "skills", "local", "three", "SKILL.md"))

	withWorkingDir(t, project, func() {
		if err := cmdLink([]string{"skills", "local/one"}); err != nil {
			t.Fatal(err)
		}
		// P2: explicit --agent targeting a different preset works in isolation.
		if err := cmdLink([]string{"--agent", "codex", "skills", "local/two"}); err != nil {
			t.Fatalf("expected multi-target link to succeed, got %v", err)
		}
		agentsSkill := filepath.Join(project, ".agents", "skills", "two")
		if info, err := os.Lstat(agentsSkill); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink at %s, got %v", agentsSkill, err)
		}
		// Project state now carries both targets.
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		view, err := readProjectConfigView(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Targets) != 2 {
			t.Fatalf("expected 2 registered targets, got %d (%v)", len(view.Targets), view.Targets)
		}
	})
}

// Round 3 #5: --config contract for unlink (different sourceRoot overlay cannot
// bypass persisted group protection) and apply/link --config (records canonical
// ProjectRoot without mutating external config or leaking overlay fields).
func TestExternalConfigContractUnlinkProtectionAndProjectRootRecording(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceA := filepath.Join(tmp, "srcA")
	sourceB := filepath.Join(tmp, "srcB")
	projectA := filepath.Join(tmp, "projectA")
	projectB := filepath.Join(tmp, "projectB")
	writeTestFile(t, filepath.Join(sourceA, "skills", "local", "grouped", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceA, "skills", "local", "manual", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceB, "skills", "other", "overlay", "SKILL.md"))
	mkdirTestDir(t, projectA)
	mkdirTestDir(t, projectB)

	withWorkingDir(t, projectA, func() {
		if err := cmdInit([]string{"--src", sourceA}); err != nil {
			t.Fatal(err)
		}
		if err := cmdGroup([]string{"add", "team", "local/grouped"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdImport([]string{"team"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "local/manual"}); err != nil {
			t.Fatal(err)
		}

		// Overlay --config points to a DIFFERENT sourceRoot (sourceB) and empty skillGroups.
		overlay := filepath.Join(tmp, "overlay-diff-src.json")
		writeTestConfig(t, overlay, Config{
			SourceRoot: sourceB,
			TargetRoot: ".claude",
			Links:      map[string][]string{"skills": {"other/overlay"}},
		})
		overlayBefore, _ := os.ReadFile(overlay)
		statePath, _ := currentProjectConfigPath()
		managedBefore, _ := os.ReadFile(statePath)

		// Unlink via overlay with different sourceRoot must STILL refuse to delete
		// persisted group member "grouped".
		if err := cmdUnlink([]string{"--config", overlay, "skills", "grouped"}); err == nil || !strings.Contains(err.Error(), "team") {
			t.Fatalf("expected persisted group protection even with different-sourceRoot --config, got %v", err)
		}
		assertPathExists(t, filepath.Join(projectA, ".claude", "skills", "grouped"))

		// External config and managed config must both remain untouched.
		overlayAfter, _ := os.ReadFile(overlay)
		managedAfter, _ := os.ReadFile(statePath)
		if string(overlayBefore) != string(overlayAfter) {
			t.Fatal("external --config was modified")
		}
		if string(managedBefore) != string(managedAfter) {
			t.Fatal("managed agstow.json was modified by --config unlink")
		}
	})

	// Fresh projectB: apply --config and link --config must persist canonical
	// ProjectRoot without modifying external --config or writing overlay links.
	extApply := filepath.Join(tmp, "ext-apply.json")
	writeTestConfig(t, extApply, Config{
		SourceRoot: sourceB,
		TargetRoot: ".claude",
		Links:      map[string][]string{"skills": {"other/overlay"}},
	})
	extBefore, _ := os.ReadFile(extApply)

	withWorkingDir(t, projectB, func() {
		if err := cmdApply([]string{"--config", extApply}); err != nil {
			t.Fatal(err)
		}
		assertPathExists(t, filepath.Join(projectB, ".claude", "skills", "overlay"))
		extAfter, _ := os.ReadFile(extApply)
		if string(extBefore) != string(extAfter) {
			t.Fatal("apply --config modified external config file")
		}
		statePath, _ := currentProjectConfigPath()
		managed, exists, err := readConfigIfExists(statePath)
		if err != nil || !exists {
			t.Fatalf("expected managed config with ProjectRoot recorded; exists=%t err=%v", exists, err)
		}
		wantRoot, _ := canonicalAbsolutePath(projectB)
		if managed.ProjectRoot != wantRoot {
			t.Fatalf("managed.ProjectRoot = %q, want %q", managed.ProjectRoot, wantRoot)
		}
		if len(managed.Links) != 0 || len(managed.SkillGroups) != 0 {
			t.Fatalf("apply --config leaked overlay fields into managed config: %#v", managed)
		}
	})
}

// Round 3 #6: unlink selector priority & ambiguity rejection.
func TestUnlinkSelectorPriorityAndAmbiguityRejection(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "publish"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "publish.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "deploy.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "deploy.txt"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"agents", "publish", "publish.md", "deploy.md", "deploy.txt"}); err != nil {
			t.Fatal(err)
		}

		// Tier 1 exact match "publish" must delete ONLY "publish", NOT "publish.md".
		if err := cmdUnlink([]string{"agents", "publish"}); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "agents", "publish"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "agents", "publish.md"))

		// Ambiguous extensionless shorthand "deploy" matches both deploy.md and deploy.txt
		// -> must fail with ambiguity error and delete neither.
		err := cmdUnlink([]string{"agents", "deploy"})
		if err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("expected ambiguity error for 'deploy', got %v", err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "agents", "deploy.md"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "agents", "deploy.txt"))
	})
}

// Round 3 #7: unlink config pruning inspects preLock unconditionally even when
// a source member was temporarily removed/moved.
func TestUnlinkSplitsCategorySelectorEvenWhenUnlinkedSourceWasTemporarilyRemoved(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "alpha", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "beta", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom"}); err != nil {
			t.Fatal(err)
		}
		// Temporarily remove alpha from source BEFORE unlinking alpha.
		if err := os.RemoveAll(filepath.Join(sourceRoot, "skills", "custom", "alpha")); err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"skills", "alpha"}); err != nil {
			t.Fatalf("cmdUnlink failed: %v", err)
		}

		// Config must NOT still contain wildcard category "custom" (which would
		// resurrect alpha if alpha returns); it must have split to ["custom/beta"].
		statePath, _ := currentProjectConfigPath()
		managed, exists, err := readConfigIfExists(statePath)
		if err != nil || !exists {
			t.Fatalf("read managed config failed: exists=%t err=%v", exists, err)
		}
		got := managed.Links["skills"]
		if len(got) != 1 || got[0] != "custom/beta" {
			t.Fatalf("managed.Links[skills] = %#v, want [custom/beta]", got)
		}
	})
}

// Round 3 #8 + Round 4 #6: unimport strict target matching & ownership-provenance
// scoping (preserves apply --all links even when touched by import, removes
// group-only links even after group remove).
func TestUnimportStrictTargetMatchAndPreservesApplyAllLinks(t *testing.T) {
	_, source, project := groupFixture(t)
	writeTestFile(t, filepath.Join(source, "rules", "extra.md"))
	writeTestFile(t, filepath.Join(source, "skills", "local", "standalone", "SKILL.md"))

	withWorkingDir(t, project, func() {
		// Install everything via apply --all (creates standalone + extra.md + one + two with DirectOwner=true).
		if err := cmdApply([]string{"--all"}); err != nil {
			t.Fatal(err)
		}
		// Add a brand-new skill only introduced via group "编程".
		writeTestFile(t, filepath.Join(source, "skills", "local", "group-only", "SKILL.md"))
		if err := cmdGroupAdd([]string{"编程", "local/group-only"}); err != nil {
			t.Fatal(err)
		}
		// Import group "编程" (contains local/one + local/group-only).
		if err := cmdImport([]string{"编程"}); err != nil {
			t.Fatal(err)
		}

		// Mismatched --target must fail without touching links or subscription.
		// (P2: records may hold several targets, so the check runs against the
		// configured target set; "编程" is subscribed to .claude only.)
		if err := cmdUnimport([]string{"--target", ".agents", "编程"}); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("expected mismatched target error, got %v", err)
		}
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "one"))
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "group-only"))

		// Remove local/group-only from group definition before unimporting:
		// provenance in lock still knows group-only was owned solely by "编程".
		if err := cmdGroupRemove([]string{"编程", "local/group-only"}); err != nil {
			t.Fatal(err)
		}

		// Unimport "编程": must remove group-only, preserve "one" (DirectOwner from apply --all)
		// while stripping "编程" from its OwnerGroups, and preserve all other apply --all links!
		if err := cmdUnimport([]string{"编程"}); err != nil {
			t.Fatalf("cmdUnimport failed: %v", err)
		}
		assertMissing(t, filepath.Join(project, ".claude", "skills", "group-only"))
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "one"))
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "standalone"))
		assertPathExists(t, filepath.Join(project, ".claude", "rules", "extra.md"))

		lock := readTestLock(t, filepath.Join(project, ".claude"))
		oneEntry := lock.entryForTarget(filepath.Join(project, ".claude", "skills", "one"))
		if oneEntry == nil {
			t.Fatal("expected lock entry for 'one' to remain")
		}
		if !oneEntry.DirectOwner {
			t.Fatalf("expected DirectOwner=true on 'one', got %#v", oneEntry)
		}
		if len(oneEntry.OwnerGroups) != 0 {
			t.Fatalf("expected '编程' stripped from OwnerGroups on 'one', got %#v", oneEntry.OwnerGroups)
		}
	})
}

// Round 3 #9 + Round 4 #17: Real post-write rollback on failed central agstow.json
// commit while locks/ stays writable (proves lock write succeeded and was restored
// byte-for-byte along with created/removed links).
func TestLinkAndUnlinkRollbackOnProjectConfigWriteFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory chmod 0500 read-only fixture is Unix-specific")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0500 directory permissions")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectA := filepath.Join(tmp, "projectA")
	projectB := filepath.Join(tmp, "projectB")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "two", "SKILL.md"))
	mkdirTestDir(t, projectA)
	mkdirTestDir(t, projectB)

	// 1. cmdLink post-lock-write rollback: stateDir is 0500 while locks/ stays 0755,
	// so symlink creation AND lock file update both succeed before agstow.json fails.
	withWorkingDir(t, projectA, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom/one"}); err != nil {
			t.Fatal(err)
		}
		targetRoot := filepath.Join(projectA, ".claude")
		lockFile := mustLockPath(t, targetRoot)
		priorLockBytes, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		stateDir := filepath.Dir(statePath)
		if err := os.Chmod(stateDir, 0500); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(stateDir, 0755) }()

		if err := cmdLink([]string{"skills", "custom/two"}); err == nil {
			t.Fatal("expected cmdLink to fail when central stateDir is read-only")
		}
		// Newly created link must be removed AND lock file restored byte-for-byte!
		assertMissing(t, filepath.Join(targetRoot, "skills", "two"))
		assertPathExists(t, filepath.Join(targetRoot, "skills", "one"))
		afterLockBytes, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterLockBytes) != string(priorLockBytes) {
			t.Fatalf("expected lock file restored byte-for-byte:\ngot:  %s\nwant: %s", string(afterLockBytes), string(priorLockBytes))
		}
	})

	// 2. cmdUnlink post-lock-write rollback: stateDir is 0500 while locks/ stays 0755,
	// so link removal AND lock write both succeed before agstow.json fails.
	withWorkingDir(t, projectB, func() {
		if err := cmdLink([]string{"skills", "custom/one"}); err != nil {
			t.Fatal(err)
		}
		targetRoot := filepath.Join(projectB, ".claude")
		lockFile := mustLockPath(t, targetRoot)
		priorLockBytes, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		stateDir := filepath.Dir(statePath)
		if err := os.Chmod(stateDir, 0500); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(stateDir, 0755) }()

		if err := cmdUnlink([]string{"skills", "one"}); err == nil {
			t.Fatal("expected cmdUnlink to fail when central stateDir is read-only")
		}
		// Removed link must be restored AND lock file restored byte-for-byte!
		assertPathExists(t, filepath.Join(targetRoot, "skills", "one"))
		afterLockBytes, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterLockBytes) != string(priorLockBytes) {
			t.Fatalf("expected lock file restored byte-for-byte:\ngot:  %s\nwant: %s", string(afterLockBytes), string(priorLockBytes))
		}
	})
}

func mustLockPath(t *testing.T, targetRoot string) string {
	t.Helper()
	p, err := lockPath(targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Round 3 #11: atomicWriteFile preserves existing permissions and defaults new
// state files to private 0600.
func TestAtomicWriteFilePermissionsAndPrivateStateFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced identically on Windows")
	}
	tmp := t.TempDir()
	existing := filepath.Join(tmp, "existing.json")
	if err := os.WriteFile(existing, []byte("{}\n"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(existing, []byte("{\"ok\":true}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != 0640 {
		t.Fatalf("existing file perm = %o, want preserved 0640", got)
	}

	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	src := filepath.Join(tmp, "src")
	mkdirTestDir(t, src)
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(home, configDirName, configFileName),
		filepath.Join(home, configDirName, skillGroupsFileName),
	} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != 0600 {
			t.Fatalf("%s perm = %o, want 0600", p, got)
		}
	}
}

// Round 3 #12 & #13: Reject query/fragment in remote Git URLs, sanitize errors,
// and validate lock + Lstat cache in remote list.
func TestRemoteURLRejectsQueryFragmentAndRemoteListValidatesLockAndSymlinkCache(t *testing.T) {
	for _, bad := range []string{
		"https://github.com/example/skills.git?token=secret",
		"https://github.com/example/skills.git?",
		"https://github.com/example/skills.git#ref=secret",
		"git@github.com:example/skills.git?foo=bar",
		"git@github.com:example/skills.git#frag",
	} {
		err := validateRepositoryURL(bad)
		if err == nil {
			t.Fatalf("expected validateRepositoryURL(%q) to fail", bad)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("error leaked secret query/fragment: %v", err)
		}
	}

	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	src := filepath.Join(tmp, "src")
	mkdirTestDir(t, src)
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}
	if err := cmdRemote([]string{"add", "acme", "https://github.com/example/skills.git", "--path", "skills/one"}); err != nil {
		t.Fatal(err)
	}

	// Corrupt/unsupported lock version must report invalid-lock, NOT synced.
	lockFile := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	badLock := RemoteSkillsLock{Version: 99}
	data, _ := json.Marshal(badLock)
	if err := os.WriteFile(lockFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return cmdRemoteList(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "invalid-lock") {
		t.Fatalf("expected invalid-lock status for version 99, got:\n%s", out)
	}

	// Symlink at cache path must NOT be accepted as a valid cached skill directory.
	validLock := resolverExactRemoteLockEntries([]ForeignSkillRepository{{
		Repo:       "acme",
		Repository: "https://github.com/example/skills.git",
		Skills:     []ForeignSkill{{Name: "one", Path: "skills/one"}},
	}})
	writeResolverRemoteSkillsLock(t, home, validLock)
	outside := filepath.Join(tmp, "outside-cache")
	mkdirTestDir(t, outside)
	remoteRoot, err := globalRemoteSkillsRoot()
	if err != nil {
		t.Fatal(err)
	}
	cacheParent := filepath.Join(remoteRoot, "acme")
	mkdirTestDir(t, cacheParent)
	createTestSymlinkOrSkip(t, outside, filepath.Join(cacheParent, "one"))

	out, err = captureStdout(t, func() error { return cmdRemoteList(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "status=synced") {
		t.Fatalf("symlink cache path must NOT report status=synced, got:\n%s", out)
	}
}

// Round 3 #14: group add validates ALL selectors in updated group (not only new ones).
func TestGroupAddValidatesAllExistingSelectorsInGroup(t *testing.T) {
	_, source, _ := groupFixture(t)
	writeTestFile(t, filepath.Join(source, "skills", "local", "three", "SKILL.md"))

	// Seed a group with a nonexistent selector via --no-validate.
	if err := cmdGroup([]string{"add", "--no-validate", "broken", "local/missing"}); err != nil {
		t.Fatal(err)
	}
	// Adding a valid selector without --no-validate must still catch the broken existing selector!
	if err := cmdGroup([]string{"add", "broken", "local/three"}); err == nil {
		t.Fatal("expected group add to validate existing broken selector in updated group")
	}
}

// Round 3 #15: Literal $ and % in discovered filenames/directories are NOT expanded.
func TestEnvVarsNotExpandedInDiscoveredPaths(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	t.Setenv("AGSTOW_LITERAL_TEST", "EXPANDED_WRONG")

	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "proj-$AGSTOW_LITERAL_TEST")
	skillName := "skill-$AGSTOW_LITERAL_TEST"
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", skillName, "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom"}); err != nil {
			t.Fatalf("link failed with literal $ in path: %v", err)
		}
		target := filepath.Join(projectRoot, ".claude", "skills", skillName)
		assertPathExists(t, target)

		statePath, _ := currentProjectConfigPath()
		managed, _, err := readConfigIfExists(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(managed.ProjectRoot, "EXPANDED_WRONG") {
			t.Fatalf("ProjectRoot expanded literal $VAR: %q", managed.ProjectRoot)
		}
	})
}

// Round 3 #16: cmdStatus reports ok, missing, and changed.
func TestStatusReportsOkMissingAndChanged(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "ok.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "gone.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "tampered.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"rules", "ok.md", "gone.md", "tampered.md"}); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(projectRoot, ".claude", "rules", "gone.md")); err != nil {
			t.Fatal(err)
		}
		tamperedTarget := filepath.Join(projectRoot, ".claude", "rules", "tampered.md")
		if err := os.Remove(tamperedTarget); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, tamperedTarget) // independent regular file replaces link

		out, err := captureStdout(t, func() error { return cmdStatus(nil) })
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"ok.md", "ok", "gone.md", "missing", "tampered.md", "changed"} {
			if !strings.Contains(out, want) {
				t.Fatalf("status output missing %q:\n%s", want, out)
			}
		}
	})
}

// Round 3 #18: Strict lock version & TargetRoot validation.
func TestReadLockRejectsUnsupportedVersionAndMissingTargetRoot(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	projectRoot := filepath.Join(tmp, "project")
	targetRoot := filepath.Join(projectRoot, ".claude")
	mkdirTestDir(t, targetRoot)

	withWorkingDir(t, projectRoot, func() {
		p := mustLockPath(t, targetRoot)
		mkdirTestDir(t, filepath.Dir(p))

		// Unsupported version 2.
		v2, _ := json.Marshal(Lock{Version: 2, TargetRoot: targetRoot})
		if err := os.WriteFile(p, v2, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLock(targetRoot); err == nil || !strings.Contains(err.Error(), "unsupported lock version") {
			t.Fatalf("expected unsupported lock version error, got %v", err)
		}

		// Version 0 with entries must be rejected (no silent coercion).
		v0, _ := json.Marshal(Lock{
			Version:    0,
			TargetRoot: targetRoot,
			Entries:    []LockEntry{{Kind: "rules", Name: "a.md", Target: filepath.Join(targetRoot, "rules", "a.md")}},
		})
		if err := os.WriteFile(p, v0, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLock(targetRoot); err == nil || !strings.Contains(err.Error(), "unsupported lock version") {
			t.Fatalf("expected version 0 with entries to be rejected, got %v", err)
		}

		// Missing TargetRoot with non-empty entries must be rejected.
		noRoot, _ := json.Marshal(Lock{
			Version: 1,
			Entries: []LockEntry{{Kind: "rules", Name: "a.md", Target: filepath.Join(targetRoot, "rules", "a.md")}},
		})
		if err := os.WriteFile(p, noRoot, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readLock(targetRoot); err == nil || !strings.Contains(err.Error(), "missing targetRoot") {
			t.Fatalf("expected missing targetRoot error, got %v", err)
		}
	})
}
