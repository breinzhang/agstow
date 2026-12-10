package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Round 4 #1: Relative targetRoot escaping projectRoot must be rejected instead
// of falling through to the external absolute-target branch.
func TestRejectRelativeTargetRootEscapingProjectRoot(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "workspace", "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "alpha", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"--target", filepath.Join("..", "outside", ".claude"), "skills", "custom/alpha"}); err == nil || !strings.Contains(err.Error(), "escapes project root") {
			t.Fatalf("expected relative targetRoot escape error, got %v", err)
		}
		assertMissing(t, filepath.Join(tmp, "workspace", "outside", ".claude"))

		// Explicit absolute targetRoot outside projectRoot remains allowed.
		absOutside := filepath.Join(tmp, "external-target")
		if err := cmdLink([]string{"--target", absOutside, "skills", "custom/alpha"}); err != nil {
			t.Fatalf("expected explicit absolute targetRoot to succeed, got %v", err)
		}
		assertPathExists(t, filepath.Join(absOutside, "skills", "alpha"))
	})
}

// Round 4 #2: recordCurrentProjectRoot preserves existing JSON keys, unknown keys,
// and explicit empty arrays ("skillGroups": []).
func TestRecordCurrentProjectRootPreservesRawJSONKeysAndEmptyArrays(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "alpha", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	overlayCfg := filepath.Join(tmp, "overlay.json")
	writeTestConfig(t, overlayCfg, Config{
		SourceRoot: sourceRoot,
		TargetRoot: ".agents",
		Links:      map[string][]string{"skills": {"custom/alpha"}},
	})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		initialRaw := `{
  "skillGroups": [],
  "customUnknownField": {
    "nested": true
  }
}
`
		if err := atomicWriteFile(statePath, []byte(initialRaw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := cmdApply([]string{"--config", overlayCfg}); err != nil {
			t.Fatalf("apply --config failed: %v", err)
		}
		data, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(raw["skillGroups"])); got != "[]" {
			t.Fatalf("expected skillGroups=[] preserved verbatim, got %q", got)
		}
		if _, ok := raw["customUnknownField"]; !ok {
			t.Fatalf("expected customUnknownField preserved, got %s", string(data))
		}
		if _, ok := raw["projectRoot"]; !ok {
			t.Fatalf("expected projectRoot recorded, got %s", string(data))
		}
	})
}

// Round 4 #3: External --config aliasing central state or lock files must be
// rejected before mutating anything.
func TestRejectExternalConfigAliasingManagedOutputs(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "alpha", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom/alpha"}); err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		lockFile := mustLockPath(t, filepath.Join(projectRoot, ".claude"))

		// 1. apply --config pointing to central project agstow.json must fail.
		if err := cmdApply([]string{"--config", statePath}); err == nil || !strings.Contains(err.Error(), "must not alias") {
			t.Fatalf("expected alias error for apply --config statePath, got %v", err)
		}
		// 2. link --config pointing to central project agstow.json must fail.
		if err := cmdLink([]string{"--config", statePath, "skills", "custom/alpha"}); err == nil || !strings.Contains(err.Error(), "must not alias") {
			t.Fatalf("expected alias error for link --config statePath, got %v", err)
		}
		// 3. unlink --config pointing to the target lock file must fail without removing link or modifying lock.
		beforeLock, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmdUnlink([]string{"--config", lockFile, "skills", "alpha"}); err == nil || !strings.Contains(err.Error(), "must not alias") {
			t.Fatalf("expected alias error for unlink --config lockFile, got %v", err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "alpha"))
		afterLock, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(beforeLock) != string(afterLock) {
			t.Fatalf("lock file mutated despite alias rejection")
		}
	})
}

// Round 4 #4: Fail closed on group-protection resolution in unlink AND honor
// lock-recorded OwnerGroups provenance.
func TestUnlinkFailsClosedOnBrokenPersistedGroupProtection(t *testing.T) {
	_, source, project := groupFixture(t)
	writeTestFile(t, filepath.Join(source, "skills", "local", "extra", "SKILL.md"))

	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"编程"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "local/extra"}); err != nil {
			t.Fatal(err)
		}
		// Add a broken selector to subscribed group "编程" with --no-validate so
		// persisted group resolution fails.
		if err := cmdGroupAdd([]string{"--no-validate", "编程", "local/does-not-exist"}); err != nil {
			t.Fatal(err)
		}
		// Even with an overlay --config that omits skillGroups, unlink must fail closed!
		overlay := filepath.Join(t.TempDir(), "overlay.json")
		writeTestConfig(t, overlay, Config{SourceRoot: source, TargetRoot: ".claude"})
		if err := cmdUnlink([]string{"--config", overlay, "skills", "extra"}); err == nil || !strings.Contains(err.Error(), "cannot verify persisted skill group") {
			t.Fatalf("expected fail-closed persisted group error, got %v", err)
		}
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "extra"))
	})
}

// Round 4 #5: Persisted selector validation on unlink uses persisted project
// config (not temporary --src) and is not shadowed by exact-priority matching.
func TestUnlinkValidatesSplitAgainstPersistedConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	persistedSrc := filepath.Join(tmp, "persisted-src")
	tempSrc := filepath.Join(tmp, "temp-src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(persistedSrc, "skills", "custom", "alpha", "SKILL.md"))
	writeTestFile(t, filepath.Join(persistedSrc, "skills", "custom", "beta", "SKILL.md"))
	writeTestFile(t, filepath.Join(tempSrc, "skills", "custom", "alpha", "SKILL.md"))
	writeTestFile(t, filepath.Join(tempSrc, "skills", "custom", "gamma", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", persistedSrc}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom"}); err != nil {
			t.Fatal(err)
		}
		// Unlink alpha while passing a DIFFERENT temporary --src that has gamma instead of beta.
		// Managed config splitting must resolve against persistedSrc -> [custom/beta], NOT [custom/gamma]!
		if err := cmdUnlink([]string{"--src", tempSrc, "skills", "alpha"}); err != nil {
			t.Fatalf("unlink failed: %v", err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		managed, ok, err := readConfigIfExists(statePath)
		if err != nil || !ok {
			t.Fatalf("read managed config: ok=%t err=%v", ok, err)
		}
		got := managed.Links["skills"]
		if len(got) != 1 || got[0] != "custom/beta" {
			t.Fatalf("expected split selector [custom/beta] from persisted source, got %#v", got)
		}
	})
}

// Round 4 #7: Unified rollback for apply --prune including ProjectRoot registration.
func TestApplyPruneUnifiedRollbackOnProjectRootWriteFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod 0500 fixture is Unix-specific")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0500")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "old-skill", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "new-skill", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	overlayCfg := filepath.Join(tmp, "overlay.json")
	writeTestConfig(t, overlayCfg, Config{
		SourceRoot: sourceRoot,
		TargetRoot: ".claude",
		Links:      map[string][]string{"skills": {"custom/new-skill"}},
	})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		// Initial link old-skill so stateDir, .state.lock, and locks/<hash>.lock.json exist.
		if err := cmdLink([]string{"skills", "custom/old-skill"}); err != nil {
			t.Fatal(err)
		}
		targetRoot := filepath.Join(projectRoot, ".claude")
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

		// apply --prune --config overlayCfg will create new-skill, prune old-skill,
		// write the new lock, and THEN fail on recordCurrentProjectRoot().
		if err := cmdApply([]string{"--prune", "--config", overlayCfg}); err == nil {
			t.Fatal("expected apply --prune to fail when central stateDir is read-only")
		}

		// Unified rollback must remove new-skill, restore pruned old-skill, and restore prior lock bytes!
		assertMissing(t, filepath.Join(targetRoot, "skills", "new-skill"))
		assertPathExists(t, filepath.Join(targetRoot, "skills", "old-skill"))
		afterLockBytes, err := os.ReadFile(lockFile)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterLockBytes) != string(priorLockBytes) {
			t.Fatalf("expected lock restored byte-for-byte after apply --prune rollback")
		}
	})
}

// Round 4 #8: Staging rename rollback on --force replace and cleanup of newly
// created empty parent directories.
func TestForceReplaceStagingRollbackAndEmptyDirCleanup(t *testing.T) {
	tmp := t.TempDir()
	srcOld := filepath.Join(tmp, "src-old")
	srcNew := filepath.Join(tmp, "src-new")
	writeTestFile(t, filepath.Join(srcOld, "a.md"))
	writeTestFile(t, filepath.Join(srcNew, "a.md"))
	writeTestFile(t, filepath.Join(srcNew, "sub", "b.md"))

	targetRoot := filepath.Join(tmp, "target")
	mkdirTestDir(t, targetRoot)
	existingTarget := filepath.Join(targetRoot, "a.md")
	createTestSymlinkOrSkip(t, filepath.Join(srcOld, "a.md"), existingTarget)

	nestedParent := filepath.Join(targetRoot, "fresh-parent", "nested")
	newTarget := filepath.Join(nestedParent, "b.md")

	opLog := &linkOpLog{}
	if _, err := ensureLinkWithLog(LinkItem{
		Kind:   "rules",
		Name:   "a.md",
		Source: filepath.Join(srcNew, "a.md"),
		Target: existingTarget,
	}, Options{TargetRoot: targetRoot, Force: true}, nil, opLog); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureLinkWithLog(LinkItem{
		Kind:   "rules",
		Name:   "b.md",
		Source: filepath.Join(srcNew, "sub", "b.md"),
		Target: newTarget,
	}, Options{TargetRoot: targetRoot}, nil, opLog); err != nil {
		t.Fatal(err)
	}

	if err := opLog.rollback(); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
	dst, err := os.Readlink(existingTarget)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(dst) != filepath.Clean(filepath.Join(srcOld, "a.md")) {
		t.Fatalf("expected replaced link restored to %s, got %s", filepath.Join(srcOld, "a.md"), dst)
	}
	assertMissing(t, newTarget)
	assertMissing(t, filepath.Join(targetRoot, "fresh-parent"))
}

// Round 4 #9: Persisted SourceRoot containing literal $FOO must not be double-expanded.
func TestPersistedRootDoesNotDoubleExpandEnvVars(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	literalDir := filepath.Join(tmp, "lib-$AGSTOW_LITERAL_TEST")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(literalDir, "skills", "custom", "alpha", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	// Set env var pointing elsewhere; persisted literalDir must NOT expand it!
	t.Setenv("AGSTOW_LITERAL_TEST", "WRONG_EXPANSION")

	withWorkingDir(t, projectRoot, func() {
		globalPath, err := globalConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeConfigFile(globalPath, Config{
			SourceRoot:    literalDir,
			TargetRoot:    ".claude",
			ForeignSkills: []ForeignSkillRepository{},
		}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom/alpha"}); err != nil {
			t.Fatalf("cmdLink failed with literal $VAR in persisted sourceRoot: %v", err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "alpha"))
	})
}

// Round 4 #10: Filesystem-accurate sameCleanPath does not blindly fold case on non-Windows.
func TestSameCleanPathCaseSensitivity(t *testing.T) {
	if runtime.GOOS == "windows" {
		if !sameCleanPath(`C:\Foo\Bar`, `c:\foo\bar`) {
			t.Fatal("expected Windows path comparison to be case-insensitive")
		}
		return
	}
	tmp := t.TempDir()
	p1 := filepath.Join(tmp, "NonExistentFoo")
	p2 := filepath.Join(tmp, "nonexistentfoo")
	if sameCleanPath(p1, p2) {
		t.Fatalf("expected distinct non-existent paths %q and %q not to match on %s", p1, p2, runtime.GOOS)
	}
}

// Round 4 #11: cmdStatus reports ok, missing, broken, and changed accurately,
// and unlink can remove broken symlinks cleanly.
func TestCmdStatusReportsOkMissingBrokenChanged(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "ok-skill", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "missing-skill", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "broken-skill", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "changed-skill", "SKILL.md"))
	otherDir := filepath.Join(tmp, "other-skill")
	writeTestFile(t, filepath.Join(otherDir, "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "custom"}); err != nil {
			t.Fatal(err)
		}
		// 1. missing-skill: remove target link
		if err := os.Remove(filepath.Join(projectRoot, ".claude", "skills", "missing-skill")); err != nil {
			t.Fatal(err)
		}
		// 2. broken-skill: remove source directory so symlink is dangling
		if err := os.RemoveAll(filepath.Join(sourceRoot, "skills", "custom", "broken-skill")); err != nil {
			t.Fatal(err)
		}
		// 3. changed-skill: replace target with a different symlink
		changedTarget := filepath.Join(projectRoot, ".claude", "skills", "changed-skill")
		if err := os.Remove(changedTarget); err != nil {
			t.Fatal(err)
		}
		createTestSymlinkOrSkip(t, otherDir, changedTarget)

		out, err := captureStdout(t, func() error {
			return cmdStatus(nil)
		})
		if err != nil {
			t.Fatalf("cmdStatus failed: %v", err)
		}
		for _, want := range []string{
			"ok-skill                         ok",
			"missing-skill                    missing",
			"broken-skill                     broken",
			"changed-skill                    changed",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("expected status output to contain %q, got:\n%s", want, out)
			}
		}

		// Unlink must still cleanly remove a broken symlink!
		if err := cmdUnlink([]string{"skills", "broken-skill"}); err != nil {
			t.Fatalf("expected unlink to remove broken symlink cleanly, got %v", err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "broken-skill"))
	})
}

// Round 4 #12: atomicWriteFile rejects non-regular state files (symlinks & directories).
func TestAtomicWriteFileRejectsNonRegularTarget(t *testing.T) {
	tmp := t.TempDir()
	realFile := filepath.Join(tmp, "real.json")
	writeTestFile(t, realFile)
	symlinkPath := filepath.Join(tmp, "link.json")
	createTestSymlinkOrSkip(t, realFile, symlinkPath)

	if err := atomicWriteFile(symlinkPath, []byte(`{"a":1}`), 0600); err == nil || !strings.Contains(err.Error(), "non-regular state file") {
		t.Fatalf("expected non-regular state file error for symlink, got %v", err)
	}
	dirPath := filepath.Join(tmp, "dir.json")
	mkdirTestDir(t, dirPath)
	if err := atomicWriteFile(dirPath, []byte(`{"a":1}`), 0600); err == nil || !strings.Contains(err.Error(), "non-regular state file") {
		t.Fatalf("expected non-regular state file error for directory, got %v", err)
	}
}

// Round 4 #13: sanitizeRepositoryURL never echoes raw untrusted URL on parse failure.
func TestSanitizeRepositoryURLNeverEchoesUnparseableURL(t *testing.T) {
	cases := []string{
		"https://example.com:badport/secret-token-path/repo.git",
		"http://[::1/weird-secret",
		"://broken-url-with-secret",
		"https://user:pass123@example.com:notaport/org/repo.git",
	}
	for _, raw := range cases {
		got := sanitizeRepositoryURL(raw)
		if got != "<invalid-url>" {
			t.Fatalf("sanitizeRepositoryURL(%q) = %q, want <invalid-url>", raw, got)
		}
		if strings.Contains(got, "secret") || strings.Contains(got, "example.com") {
			t.Fatalf("sanitizeRepositoryURL leaked untrusted input: %q", got)
		}
	}
	if got := sanitizeRepositoryURL("https://user:token123@github.com/acme/skills.git?token=abc#frag"); got != "https://***@github.com/acme/skills.git" {
		t.Fatalf("unexpected sanitized valid URL: %q", got)
	}
}

// Round 4 #14: Rejected bare apply on an unconfigured project has ZERO side effects
// (does not even create ~/.agstow/projects/<id>/.state.lock).
func TestBareApplyRejectionCreatesZeroSideEffects(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "alpha", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		stateDir, err := projectStateDir(projectRoot)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmdApply(nil); err == nil || !strings.Contains(err.Error(), "no links or skill groups configured") {
			t.Fatalf("expected bare apply error, got %v", err)
		}
		assertMissing(t, stateDir)
		assertMissing(t, filepath.Join(projectRoot, ".claude"))
	})
}

// Round 4 #15: Existing lock files missing version=1 or targetRoot are strictly rejected.
func TestReadLockStrictlyValidatesExistingLockFiles(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	projectRoot := filepath.Join(tmp, "project")
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		targetRoot := filepath.Join(projectRoot, ".claude")
		lockFile := mustLockPath(t, targetRoot)
		for name, content := range map[string]string{
			"empty-object":       `{}`,
			"missing-targetRoot": `{"version":1,"entries":[]}`,
			"wrong-version":      `{"version":2,"targetRoot":"` + filepath.ToSlash(targetRoot) + `","entries":[]}`,
		} {
			t.Run(name, func(t *testing.T) {
				if err := atomicWriteFile(lockFile, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := readLock(targetRoot); err == nil {
					t.Fatalf("expected readLock to reject %s (%s)", name, content)
				}
			})
		}
	})
}
