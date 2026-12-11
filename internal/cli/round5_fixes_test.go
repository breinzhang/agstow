package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFileContent(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func setupRound5Source(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	writeTestFile(t, filepath.Join(src, "skills", "custom", "a-skill", "SKILL.md"))
	writeTestFile(t, filepath.Join(src, "skills", "custom", "b-skill", "SKILL.md"))
	return src
}

// Round 4 #1: Case-insensitive target-root lock identity (.Mixed vs .mixed).
func TestCaseInsensitiveTargetRootReusesSingleLockFile(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := setupRound5Source(t)
	project := t.TempDir()

	// Probe whether this filesystem treats .Mixed and .mixed as the same directory.
	mixedDir := filepath.Join(project, ".Mixed")
	if err := os.MkdirAll(mixedDir, 0755); err != nil {
		t.Fatal(err)
	}
	stUpper, errU := os.Stat(mixedDir)
	stLower, errL := os.Stat(filepath.Join(project, ".mixed"))
	if errU != nil || errL != nil || !os.SameFile(stUpper, stLower) {
		t.Skip("filesystem is case-sensitive; case-alias lock reuse applies to case-insensitive filesystems")
	}

	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdLink([]string{"--target", ".Mixed", "skills", "custom/a-skill"}); err != nil {
			t.Fatalf("link .Mixed failed: %v", err)
		}
		if err := cmdLink([]string{"--target", ".mixed", "skills", "custom/b-skill"}); err != nil {
			t.Fatalf("link .mixed failed: %v", err)
		}

		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(stateDir, projectLocksDir))
		if err != nil {
			t.Fatal(err)
		}
		var lockFiles []string
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".lock.json") {
				lockFiles = append(lockFiles, e.Name())
			}
		}
		if len(lockFiles) != 1 {
			t.Fatalf("expected exactly 1 lock file for .Mixed/.mixed, got %d: %v", len(lockFiles), lockFiles)
		}

		out, err := captureStdout(t, func() error {
			return cmdStatus([]string{"--target", ".mixed"})
		})
		if err != nil {
			t.Fatalf("status .mixed failed: %v", err)
		}
		if !strings.Contains(out, "a-skill") || !strings.Contains(out, "b-skill") {
			t.Fatalf("expected status --target .mixed to list both skills, got:\n%s", out)
		}

		if err := cmdUnlink([]string{"--target", ".mixed", "skills", "a-skill"}); err != nil {
			t.Fatalf("unlink .mixed failed: %v", err)
		}
		lock, err := readLock(".Mixed")
		if err != nil {
			t.Fatal(err)
		}
		if len(lock.Entries) != 1 || lock.Entries[0].Name != "b-skill" {
			t.Fatalf("unexpected lock entries after unlink: %+v", lock.Entries)
		}
	})
}

// Round 4 #2: Overlay-only --config groups must NOT persist into LockEntry.OwnerGroups.
func TestApplyOverlayOnlyGroupNotPersistedInLockOwnerGroups(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := setupRound5Source(t)
	project := t.TempDir()

	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdGroup([]string{"add", "persisted-g", "custom/a-skill"}); err != nil {
			t.Fatalf("group add persisted-g failed: %v", err)
		}
		if err := cmdGroup([]string{"add", "overlay-g", "custom/b-skill"}); err != nil {
			t.Fatalf("group add overlay-g failed: %v", err)
		}
		if err := cmdImport([]string{"persisted-g"}); err != nil {
			t.Fatalf("import persisted-g failed: %v", err)
		}

		overlayPath := filepath.Join(t.TempDir(), "overlay.json")
		writeFileContent(t, overlayPath, `{"skillGroups":["persisted-g","overlay-g"]}`)
		if err := cmdApply([]string{"--config", overlayPath}); err != nil {
			t.Fatalf("apply --config failed: %v", err)
		}

		lock, err := readLock(defaultTargetRoot)
		if err != nil {
			t.Fatal(err)
		}
		var entryA, entryB *LockEntry
		for i := range lock.Entries {
			switch lock.Entries[i].Name {
			case "a-skill":
				entryA = &lock.Entries[i]
			case "b-skill":
				entryB = &lock.Entries[i]
			}
		}
		if entryA == nil || !stringSliceContains(entryA.OwnerGroups, "persisted-g") {
			t.Fatalf("expected persisted-g ownership preserved on a-skill, got %+v", entryA)
		}
		if entryB == nil {
			t.Fatalf("expected b-skill in lock")
		}
		if len(entryB.OwnerGroups) != 0 {
			t.Fatalf("overlay-only group must not be persisted in OwnerGroups, got %+v", entryB)
		}
		if !entryB.DirectOwner {
			t.Fatalf("expected overlay-only skill to have DirectOwner=true, got %+v", entryB)
		}

		// b-skill must be cleanly unlinkable without --config.
		if err := cmdUnlink([]string{"skills", "b-skill"}); err != nil {
			t.Fatalf("expected unlink of overlay-only skill to succeed, got: %v", err)
		}
		// a-skill belongs to persisted-g, so unlink must still protect it.
		if err := cmdUnlink([]string{"skills", "a-skill"}); err == nil {
			t.Fatalf("expected unlink of persisted-g skill to be blocked")
		}
	})
}

// Round 4 #3: Category historical coverage must not include an unrelated skill
// with the same leaf name in another category.
func TestUnlinkCategorySplitIgnoresUnrelatedSkillWithSameName(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := t.TempDir()
	writeTestFile(t, filepath.Join(src, "skills", "team", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(src, "skills", "team", "two", "SKILL.md"))
	writeTestFile(t, filepath.Join(src, "skills", "other", "team", "SKILL.md"))

	project := t.TempDir()
	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdLink([]string{"skills", "team"}); err != nil {
			t.Fatalf("link skills team failed: %v", err)
		}
		if err := cmdLink([]string{"skills", "other/team"}); err != nil {
			t.Fatalf("link skills other/team failed: %v", err)
		}

		if err := cmdUnlink([]string{"skills", "one"}); err != nil {
			t.Fatalf("unlink skills one should split team cleanly without colliding with other/team: %v", err)
		}

		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		managed, ok, err := readConfigIfExists(statePath)
		if err != nil || !ok {
			t.Fatalf("read managed config failed: ok=%v err=%v", ok, err)
		}
		skills := managed.Links["skills"]
		if !stringSliceContains(skills, "team/two") || !stringSliceContains(skills, "other/team") || stringSliceContains(skills, "team") {
			t.Fatalf("unexpected split managed links: %+v", skills)
		}
	})
}

// Round 4 #4: Short fixed-length staging filename avoids ENAMETOOLONG on 238-byte names.
func TestStagePathAsideHandles238ByteFilename(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := t.TempDir()
	longName := strings.Repeat("a", 235) + ".md" // 238 bytes
	writeFileContent(t, filepath.Join(src, "agents", longName), "# long agent\n")
	otherSrc := t.TempDir()
	writeFileContent(t, filepath.Join(otherSrc, "agents", longName), "# replacement long agent\n")

	project := t.TempDir()
	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdLink([]string{"agents", longName}); err != nil {
			t.Fatalf("link 238-byte agent failed: %v", err)
		}
		target := filepath.Join(project, ".claude", "agents", longName)
		if runtime.GOOS == "windows" {
			// --force replaces symlinks. Use a symlink fixture in place of
			// the hardlink that agstow creates for files on Windows.
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			createTestSymlinkOrSkip(t, filepath.Join(src, "agents", longName), target)
		}
		// Replace via --force (exercises stagePathAside).
		if err := cmdLink([]string{"--force", "--src", otherSrc, "agents", longName}); err != nil {
			t.Fatalf("force-replace 238-byte agent failed: %v", err)
		}
		// Unlink (exercises stagePathAside).
		if err := cmdUnlink([]string{"agents", longName}); err != nil {
			t.Fatalf("unlink 238-byte agent failed: %v", err)
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Fatalf("expected 238-byte link to be removed, got err=%v", err)
		}
	})
}

// Round 4 #5: External --config must not alias or sit inside affected link targets.
func TestExternalConfigRejectsAliasingOrInsideAffectedLinkTargets(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := t.TempDir()
	writeFileContent(t, filepath.Join(src, "commands", "cfg.json"), `{"links":{"commands":["cfg.json"]}}`)
	writeFileContent(t, filepath.Join(src, "skills", "local", "my-skill", "SKILL.md"), "# my-skill\n")
	writeFileContent(t, filepath.Join(src, "skills", "local", "my-skill", "overlay.json"), `{"links":{"skills":["local/my-skill"]}}`)

	project := t.TempDir()
	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdLink([]string{"commands", "cfg.json"}); err != nil {
			t.Fatalf("link commands cfg.json failed: %v", err)
		}
		if err := cmdLink([]string{"skills", "local/my-skill"}); err != nil {
			t.Fatalf("link skills my-skill failed: %v", err)
		}

		// 1. unlink --config aliasing managed symlink directly.
		err := cmdUnlink([]string{"--config", ".claude/commands/cfg.json", "commands", "cfg.json"})
		if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
			t.Fatalf("expected unlink target-alias error, got: %v", err)
		}
		if _, lerr := os.Lstat(filepath.Join(project, ".claude", "commands", "cfg.json")); lerr != nil {
			t.Fatalf("target link must remain intact after rejected unlink: %v", lerr)
		}

		// 2. unlink --config residing INSIDE a managed directory symlink.
		err = cmdUnlink([]string{"--config", ".claude/skills/my-skill/overlay.json", "skills", "my-skill"})
		if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
			t.Fatalf("expected unlink inside-dir-link error, got: %v", err)
		}
		if _, lerr := os.Lstat(filepath.Join(project, ".claude", "skills", "my-skill")); lerr != nil {
			t.Fatalf("skill directory link must remain intact after rejected unlink: %v", lerr)
		}

		// 3. apply --prune --config where --config aliases a link being pruned.
		pruneOverlay := filepath.Join(project, ".claude", "commands", "cfg.json")
		writeFileContent(t, filepath.Join(src, "commands", "cfg.json"), `{"links":{"skills":["local/my-skill"]}}`)
		err = cmdApply([]string{"--prune", "--config", pruneOverlay})
		if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
			t.Fatalf("expected apply --prune target-alias error, got: %v", err)
		}
		if _, lerr := os.Lstat(pruneOverlay); lerr != nil {
			t.Fatalf("pruned target link must remain intact after rejected apply --prune: %v", lerr)
		}

		// 4. link --force --config where --config aliases a link being replaced.
		otherSrc := t.TempDir()
		writeFileContent(t, filepath.Join(otherSrc, "commands", "cfg.json"), `{"links":{"commands":["cfg.json"]}}`)
		err = cmdLink([]string{"--force", "--src", otherSrc, "--config", pruneOverlay, "commands", "cfg.json"})
		if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
			t.Fatalf("expected link --force target-alias error, got: %v", err)
		}
	})
}

// Round 4 #6: apply / sync preserves DirectOwner=true on kept links.
func TestSyncPreservesDirectOwnerSoUnimportKeepsApplyAllLink(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := setupRound5Source(t)
	project := t.TempDir()

	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdApply([]string{"--all"}); err != nil {
			t.Fatalf("apply --all failed: %v", err)
		}
		if err := cmdGroup([]string{"add", "dev", "custom/a-skill"}); err != nil {
			t.Fatalf("group add dev failed: %v", err)
		}
		if err := cmdImport([]string{"dev"}); err != nil {
			t.Fatalf("import dev failed: %v", err)
		}
		if err := cmdSync([]string{"dev"}); err != nil {
			t.Fatalf("sync dev failed: %v", err)
		}

		lock, err := readLock(defaultTargetRoot)
		if err != nil {
			t.Fatal(err)
		}
		var aEntry *LockEntry
		for i := range lock.Entries {
			if lock.Entries[i].Name == "a-skill" {
				aEntry = &lock.Entries[i]
				break
			}
		}
		if aEntry == nil || !aEntry.DirectOwner || !stringSliceContains(aEntry.OwnerGroups, "dev") {
			t.Fatalf("expected sync to preserve DirectOwner=true and OwnerGroups=[dev], got %+v", aEntry)
		}

		if err := cmdUnimport([]string{"dev"}); err != nil {
			t.Fatalf("unimport dev failed: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(project, ".claude", "skills", "a-skill")); err != nil {
			t.Fatalf("expected a-skill installed via apply --all to survive sync + unimport, got err=%v", err)
		}
		lockAfter, err := readLock(defaultTargetRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(lockAfter.Entries) != 1 || !lockAfter.Entries[0].DirectOwner || len(lockAfter.Entries[0].OwnerGroups) != 0 {
			t.Fatalf("expected a-skill to remain DirectOwner=true with empty OwnerGroups, got %+v", lockAfter.Entries)
		}
	})
}

// Round 4 #7: Structured URL sanitization in git stderr/error text.
func TestSanitizeOutputCredentialsHandlesMalformedAndValidURLs(t *testing.T) {
	input := "fatal: unable to access 'https://user:topsecret@github.com:notaport/acme/skills.git?tok=xyz': invalid port; " +
		"also tried https://alice:pw123@github.com:8443/acme/skills.git?tok=abc#frag and " +
		"bob:pw456@github.com:acme/skills.git?tok=def and git@github.com:acme/skills.git."
	got := sanitizeOutputCredentials(input)
	for _, leaked := range []string{"topsecret", "notaport", "pw123", "pw456", "tok=xyz", "tok=abc", "tok=def", "#frag"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("sanitizeOutputCredentials leaked %q in %q", leaked, got)
		}
	}
	if !strings.Contains(got, "'<invalid-url>'") {
		t.Fatalf("expected malformed URL to be replaced with <invalid-url>, got %q", got)
	}
	if !strings.Contains(got, "https://***@github.com:8443/acme/skills.git") {
		t.Fatalf("expected valid URL with port to be sanitized, got %q", got)
	}
	if !strings.Contains(got, "***@github.com:acme/skills.git") {
		t.Fatalf("expected SCP URL with password to be sanitized, got %q", got)
	}
	if !strings.Contains(got, "git@github.com:acme/skills.git.") {
		t.Fatalf("expected clean SCP URL and trailing dot preserved, got %q", got)
	}

	if runtime.GOOS != "windows" {
		binDir := t.TempDir()
		fakeGit := filepath.Join(binDir, "git")
		script := "#!/bin/sh\necho \"fatal: unable to access 'https://u:s3cr3t@github.com:badport/acme/skills.git?tok=1': bad port\" >&2\nexit 128\n"
		if err := os.WriteFile(fakeGit, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		err := shallowClone(fakeGit, ForeignSkillRepository{
			Repo:       "acme",
			Repository: "https://github.com/acme/skills.git",
		}, filepath.Join(t.TempDir(), "clone"), nil)
		if err == nil {
			t.Fatalf("expected fake git clone failure")
		}
		if strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "badport") || strings.Contains(err.Error(), "tok=1") {
			t.Fatalf("shallowClone error leaked stderr URL details: %v", err)
		}
		if !strings.Contains(err.Error(), "<invalid-url>") {
			t.Fatalf("expected <invalid-url> in shallowClone error, got: %v", err)
		}
	}
}

// Round 4 #8: Single-pass expandVars never re-expands expanded values.
func TestExpandVarsSinglePass(t *testing.T) {
	t.Setenv("AGSTOW_FIRST", "%AGSTOW_OTHER%")
	t.Setenv("AGSTOW_SECOND", "$AGSTOW_OTHER")
	t.Setenv("AGSTOW_OTHER", "INJECTED")

	if got := expandVars("$AGSTOW_FIRST/dir"); got != "%AGSTOW_OTHER%/dir" {
		t.Fatalf("expandVars($AGSTOW_FIRST/dir) = %q, want %%AGSTOW_OTHER%%/dir", got)
	}
	if got := expandVars("${AGSTOW_FIRST}/dir"); got != "%AGSTOW_OTHER%/dir" {
		t.Fatalf("expandVars(${AGSTOW_FIRST}/dir) = %q, want %%AGSTOW_OTHER%%/dir", got)
	}
	if got := expandVars("%AGSTOW_SECOND%/dir"); got != "$AGSTOW_OTHER/dir" {
		t.Fatalf("expandVars(%%AGSTOW_SECOND%%/dir) = %q, want $AGSTOW_OTHER/dir", got)
	}
	if got := expandVars("$AGSTOW_OTHER/%AGSTOW_UNSET_999%"); got != "INJECTED/%AGSTOW_UNSET_999%" {
		t.Fatalf("expandVars mixed = %q, want INJECTED/%%AGSTOW_UNSET_999%%", got)
	}
}

// Round 4 #9: Pre-lock --config alias check has zero side effects (no .state.lock).
func TestExternalConfigAliasPreLockZeroSideEffects(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := setupRound5Source(t)
	project := t.TempDir()

	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}
		if err := cmdGroup([]string{"add", "dev", "custom/a-skill"}); err != nil {
			t.Fatalf("group add failed: %v", err)
		}
		globalCfg, err := globalConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatal(err)
		}

		type cmdCase struct {
			name string
			fn   func() error
		}
		cases := []cmdCase{
			{"apply", func() error { return cmdApply([]string{"--config", globalCfg}) }},
			{"link", func() error { return cmdLink([]string{"--config", globalCfg, "skills", "custom/a-skill"}) }},
			{"unlink", func() error { return cmdUnlink([]string{"--config", globalCfg, "skills", "a-skill"}) }},
			{"import", func() error { return cmdImport([]string{"--config", globalCfg, "dev"}) }},
		}
		for _, tc := range cases {
			err := tc.fn()
			if err == nil || !strings.Contains(err.Error(), "must not alias managed output file") {
				t.Fatalf("cmd %s expected alias error, got: %v", tc.name, err)
			}
			if _, stErr := os.Stat(stateDir); !os.IsNotExist(stErr) {
				t.Fatalf("cmd %s created project state dir %s on rejected alias (err=%v)", tc.name, stateDir, stErr)
			}
		}
	})
}

// Round 4 #10: Accurate broken status for missing-source hardlinks while unlink guard stays strict.
func TestCmdStatusReportsBrokenForMissingSourceHardlink(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := t.TempDir()
	srcFile := filepath.Join(src, "agents", "helper.md")
	writeFileContent(t, srcFile, "# helper\n")

	project := t.TempDir()
	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init failed: %v", err)
		}

		targetFile := filepath.Join(project, ".claude", "agents", "helper.md")
		if err := os.MkdirAll(filepath.Dir(targetFile), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(srcFile, targetFile); err != nil {
			t.Skipf("hardlinks unsupported in temp dir: %v", err)
		}
		canonTargetRoot, err := canonicalTargetRootPath(defaultTargetRoot)
		if err != nil {
			t.Fatal(err)
		}
		lock := Lock{
			Version:    1,
			TargetRoot: canonTargetRoot,
			Entries: []LockEntry{
				{
					Kind:        "agents",
					Name:        "helper.md",
					Source:      srcFile,
					Target:      targetFile,
					LinkType:    "hardlink",
					DirectOwner: true,
				},
			},
		}
		if err := writeLock(defaultTargetRoot, lock); err != nil {
			t.Fatal(err)
		}

		if got := inspectLockEntryStatus(defaultTargetRoot, lock.Entries[0]); got != "ok" {
			t.Fatalf("expected ok hardlink status before source removal, got %q", got)
		}

		if err := os.Remove(srcFile); err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error {
			return cmdStatus(nil)
		})
		if err != nil {
			t.Fatalf("status failed: %v", err)
		}
		if !strings.Contains(out, "broken") {
			t.Fatalf("expected status to report broken for missing-source hardlink, got:\n%s", out)
		}
		// unlink must still refuse removal because os.SameFile cannot be proven.
		if err := cmdUnlink([]string{"agents", "helper.md"}); err == nil {
			t.Fatalf("expected unlink to keep refusing missing-source hardlink removal")
		}
	})
}

// Round 4 #11: Post-commit staged backup cleanup errors are surfaced, never swallowed.
func TestLinkOpLogCommitReportsStagedCleanupError(t *testing.T) {
	dir := t.TempDir()
	// Make stagedPath a non-empty directory so os.Remove deterministically fails on every OS.
	stagedDir := filepath.Join(dir, ".agstow-stage-leftover")
	writeFileContent(t, filepath.Join(stagedDir, "child.txt"), "keep")

	opLog := &linkOpLog{}
	opLog.recordRemoved(filepath.Join(dir, "orig"), stagedDir)
	err := opLog.commit()
	if err == nil {
		t.Fatalf("expected commit to return error when staged backup cannot be removed")
	}
	if !strings.Contains(err.Error(), stagedDir) {
		t.Fatalf("expected commit error to name leftover staged path %s, got: %v", stagedDir, err)
	}
}
