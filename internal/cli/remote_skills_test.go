package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCmdUpdateRemoteSkillsClonesOneRepoAndExtractsMultipleSkills(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"packs/alpha/SKILL.md":  "alpha v1\n",
		"packs/alpha/extra.txt": "extra\n",
		"packs/beta/SKILL.md":   "beta v1\n",
	})
	runTestGit(t, repository, "tag", "-a", "v1", "-m", "version one")
	wantCommit := strings.TrimSpace(runTestGitOutput(t, repository, "rev-parse", "v1^{commit}"))
	writeRemoteTestFile(t, filepath.Join(repository, "packs", "alpha", "SKILL.md"), "alpha v2\n")
	runTestGit(t, repository, "add", ".")
	runTestGit(t, repository, "commit", "-m", "second")

	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		ForeignSkills: []ForeignSkillRepository{{
			Repo: "catalog", Repository: localGitURL(repository), Ref: "v1",
			Skills: []ForeignSkill{{Name: "alpha", Path: "packs/alpha"}, {Name: "beta", Path: "packs/beta"}},
		}},
	})

	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(home, configDirName, "skills", "third-party", "catalog")
	if got := readRemoteTestFile(t, filepath.Join(root, "alpha", "SKILL.md")); got != "alpha v1\n" {
		t.Fatalf("alpha SKILL.md = %q, want tagged v1 content", got)
	}
	if got := readRemoteTestFile(t, filepath.Join(root, "alpha", "extra.txt")); got != "extra\n" {
		t.Fatalf("alpha extra.txt = %q", got)
	}
	if got := readRemoteTestFile(t, filepath.Join(root, "beta", "SKILL.md")); got != "beta v1\n" {
		t.Fatalf("beta SKILL.md = %q", got)
	}

	lock := readRemoteTestLock(t, filepath.Join(home, configDirName, remoteSkillsLockFileName))
	if lock.Version != remoteSkillsLockVersion || len(lock.Entries) != 2 {
		t.Fatalf("remote skills lock = %#v, want version %d with 2 entries", lock, remoteSkillsLockVersion)
	}
	for _, entry := range lock.Entries {
		if entry.Repo != "catalog" || entry.Repository != localGitURL(repository) || entry.Ref != "v1" || entry.Commit != wantCommit {
			t.Fatalf("unexpected lock entry: %#v", entry)
		}
		if entry.ConfiguredPath != entry.Path {
			t.Fatalf("exact lock entry configuredPath = %q, want exact path %q", entry.ConfiguredPath, entry.Path)
		}
	}
	assertRemoteSkillsUpdateLockReleased(t, filepath.Join(home, configDirName))
}

func TestUpdateRemoteSkillsWildcardExpandsDirectSkillsAndCleansUpstreamDeletions(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"packs/zeta/SKILL.md":             "zeta\n",
		"packs/alpha/SKILL.md":            "alpha\n",
		"packs/not-skill/README.md":       "ignore directory\n",
		"packs/not-skill/nested/SKILL.md": "ignore nested skill\n",
		"packs/README.md":                 "ignore file\n",
	})
	configured := []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository), Skills: []ForeignSkill{{Path: "packs/*"}},
	}}

	if err := updateRemoteSkills(home, configured); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, configDirName, "skills", "third-party", "catalog")
	if got := readRemoteTestFile(t, filepath.Join(root, "alpha", "SKILL.md")); got != "alpha\n" {
		t.Fatalf("alpha SKILL.md = %q", got)
	}
	if got := readRemoteTestFile(t, filepath.Join(root, "zeta", "SKILL.md")); got != "zeta\n" {
		t.Fatalf("zeta SKILL.md = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(root, "not-skill")); !os.IsNotExist(err) {
		t.Fatalf("non-Skill directory was installed, lstat err = %v", err)
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock := readRemoteTestLock(t, lockPath)
	if len(lock.Entries) != 2 || lock.Entries[0].Name != "alpha" || lock.Entries[0].Path != "packs/alpha" || lock.Entries[0].ConfiguredPath != "packs/*" ||
		lock.Entries[1].Name != "zeta" || lock.Entries[1].Path != "packs/zeta" || lock.Entries[1].ConfiguredPath != "packs/*" {
		t.Fatalf("wildcard lock entries = %#v, want stable concrete alpha/zeta entries", lock.Entries)
	}
	assertRemoteWildcardSelectors(t, lock, []RemoteWildcardSelectorLock{{
		Repo: "catalog", Repository: localGitURL(repository), Path: "packs/*",
	}})

	removeRemoteTestSkill(t, repository, "packs/zeta")
	runTestGit(t, repository, "add", "-A")
	runTestGit(t, repository, "commit", "-m", "remove zeta")
	if err := updateRemoteSkills(home, configured); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "zeta")); !os.IsNotExist(err) {
		t.Fatalf("deleted upstream zeta remains installed, lstat err = %v", err)
	}
	if got := readRemoteTestFile(t, filepath.Join(root, "alpha", "SKILL.md")); got != "alpha\n" {
		t.Fatalf("remaining alpha SKILL.md = %q", got)
	}
	lock = readRemoteTestLock(t, lockPath)
	if len(lock.Entries) != 1 || lock.Entries[0].Name != "alpha" || lock.Entries[0].Path != "packs/alpha" || lock.Entries[0].ConfiguredPath != "packs/*" {
		t.Fatalf("lock after zeta deletion = %#v", lock.Entries)
	}
	assertRemoteWildcardSelectors(t, lock, []RemoteWildcardSelectorLock{{
		Repo: "catalog", Repository: localGitURL(repository), Path: "packs/*",
	}})

	removeRemoteTestSkill(t, repository, "packs/alpha")
	runTestGit(t, repository, "add", "-A")
	runTestGit(t, repository, "commit", "-m", "remove alpha")
	if err := updateRemoteSkills(home, configured); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("last deleted upstream wildcard skill remains installed, lstat err = %v", err)
	}
	lock = readRemoteTestLock(t, lockPath)
	if len(lock.Entries) != 0 {
		t.Fatalf("lock after all wildcard skills deleted = %#v, want empty", lock.Entries)
	}
	assertRemoteWildcardSelectors(t, lock, []RemoteWildcardSelectorLock{{
		Repo: "catalog", Repository: localGitURL(repository), Path: "packs/*",
	}})
}

func TestUpdateRemoteSkillsWildcardSelectorLockIsSortedAndDropsStaleSelectors(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"a/alpha/SKILL.md": "alpha\n",
		"z/zeta/SKILL.md":  "zeta\n",
	})
	repo := ForeignSkillRepository{Repo: "catalog", Repository: localGitURL(repository)}
	repo.Skills = []ForeignSkill{{Path: "z/*"}, {Path: "a/*"}}
	if err := updateRemoteSkills(home, []ForeignSkillRepository{repo}); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock := readRemoteTestLock(t, lockPath)
	assertRemoteWildcardSelectors(t, lock, []RemoteWildcardSelectorLock{
		{Repo: "catalog", Repository: localGitURL(repository), Path: "a/*"},
		{Repo: "catalog", Repository: localGitURL(repository), Path: "z/*"},
	})

	repo.Skills = []ForeignSkill{{Path: "z/*"}}
	if err := updateRemoteSkills(home, []ForeignSkillRepository{repo}); err != nil {
		t.Fatal(err)
	}
	lock = readRemoteTestLock(t, lockPath)
	assertRemoteWildcardSelectors(t, lock, []RemoteWildcardSelectorLock{{
		Repo: "catalog", Repository: localGitURL(repository), Path: "z/*",
	}})
	root := filepath.Join(home, configDirName, "skills", "third-party", "catalog")
	if _, err := os.Lstat(filepath.Join(root, "alpha")); !os.IsNotExist(err) {
		t.Fatalf("skill from stale selector remains installed, lstat err = %v", err)
	}
	if got := readRemoteTestFile(t, filepath.Join(root, "zeta", "SKILL.md")); got != "zeta\n" {
		t.Fatalf("remaining selector skill = %q", got)
	}
}

func TestUpdateRemoteSkillsWildcardConflictsWithExactPortableName(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"packs/Alpha/SKILL.md": "wildcard\n",
		"exact/SKILL.md":       "exact\n",
	})

	err := updateRemoteSkills(home, []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository),
		Skills: []ForeignSkill{{Path: "packs/*"}, {Name: "alpha", Path: "exact"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "duplicate portable name") {
		t.Fatalf("update error = %v, want expanded/exact portable collision", err)
	}
	root := filepath.Join(home, configDirName, "skills", "third-party")
	if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
		t.Fatalf("remote skills modified after wildcard conflict, lstat err = %v", statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(home, configDirName, remoteSkillsLockFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("state lock written after wildcard conflict, lstat err = %v", statErr)
	}
}

func TestValidateForeignSkillsRejectsInvalidWildcards(t *testing.T) {
	tests := []ForeignSkill{
		{Path: "skills/**"},
		{Path: "skills/*/nested"},
		{Path: "skills/prefix*"},
		{Name: "named", Path: "skills/*"},
	}
	for _, skill := range tests {
		t.Run(skill.Name+"_"+skill.Path, func(t *testing.T) {
			err := validateForeignSkills([]ForeignSkillRepository{{
				Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{skill},
			}})
			if err == nil {
				t.Fatalf("validateForeignSkills accepted invalid wildcard %#v", skill)
			}
		})
	}
}

func TestValidateForeignSkillsRejectsNormalizedPortableDuplicateWildcard(t *testing.T) {
	err := validateForeignSkills([]ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused",
		Skills: []ForeignSkill{{Path: "Skills//Engineering/*"}, {Path: "skills/engineering/*"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "duplicate wildcard selector") {
		t.Fatalf("validation error = %v, want normalized portable duplicate wildcard", err)
	}
}

func TestRemoteSkillsLockReadsLegacyEntryWithoutConfiguredPath(t *testing.T) {
	tmp := t.TempDir()
	lockPath := filepath.Join(tmp, remoteSkillsLockFileName)
	writeRemoteTestFile(t, lockPath, `{"version":1,"entries":[{"repo":"catalog","name":"alpha","path":"packs/alpha"}]}`)

	lock, err := readRemoteSkillsLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(lock.Entries) != 1 || lock.Entries[0].ConfiguredPath != "" || len(lock.WildcardSelectors) != 0 {
		t.Fatalf("legacy lock = %#v, want compatible empty configuredPath", lock)
	}
}

func TestUpdateRemoteSkillsExistingUpdateLockDoesNotModifyState(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	stateDir := filepath.Join(home, configDirName)
	rootFile := filepath.Join(stateDir, "skills", "third-party", "catalog", "old", "SKILL.md")
	stateLockPath := filepath.Join(stateDir, remoteSkillsLockFileName)
	updateLockPath := filepath.Join(stateDir, remoteSkillsUpdateLockFileName)
	writeRemoteTestFile(t, rootFile, "before\n")
	writeRemoteTestFile(t, stateLockPath, "{\"version\":1,\"entries\":[]}\n")
	heldLock, err := acquireRemoteSkillsUpdateLock(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer heldLock.release()
	stateLockBefore, err := os.ReadFile(stateLockPath)
	if err != nil {
		t.Fatal(err)
	}

	err = updateRemoteSkills(home, nil)
	if err == nil || !strings.Contains(err.Error(), "update already in progress") {
		t.Fatalf("update error = %v, want existing update lock error", err)
	}
	if got := readRemoteTestFile(t, rootFile); got != "before\n" {
		t.Fatalf("remote skill changed while update lock existed: %q", got)
	}
	stateLockAfter, err := os.ReadFile(stateLockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateLockBefore, stateLockAfter) {
		t.Fatalf("state lock changed while update lock existed\nbefore: %s\nafter: %s", stateLockBefore, stateLockAfter)
	}
	if err := heldLock.release(); err != nil {
		t.Fatal(err)
	}
	updateLockAfter, err := os.ReadFile(updateLockPath)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d\n", os.Getpid()); string(updateLockAfter) != want {
		t.Fatalf("held lock file changed: got %q, want %q", updateLockAfter, want)
	}
}

func TestUpdateRemoteSkillsUsesExactOwnershipKey(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	stateDir := filepath.Join(home, configDirName)
	root := filepath.Join(stateDir, "skills", "third-party")
	managedFile := filepath.Join(root, "Catalog", "x", "SKILL.md")
	unmanagedFile := filepath.Join(root, "catalog", "x", "SKILL.md")
	writeRemoteTestFile(t, managedFile, "managed\n")
	writeRemoteTestFile(t, unmanagedFile, "unmanaged\n")
	managedInfo, err := os.Stat(filepath.Dir(managedFile))
	if err != nil {
		t.Fatal(err)
	}
	unmanagedInfo, err := os.Stat(filepath.Dir(unmanagedFile))
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(managedInfo, unmanagedInfo) {
		t.Skip("filesystem is case-insensitive; exact ownership regression requires distinct case-sensitive paths")
	}
	stateLockPath := filepath.Join(stateDir, remoteSkillsLockFileName)
	if err := writeRemoteSkillsLock(stateLockPath, RemoteSkillsLock{
		Version: remoteSkillsLockVersion,
		Entries: []RemoteSkillLockEntry{{Repo: "Catalog", Name: "x", Target: filepath.Dir(managedFile)}},
	}); err != nil {
		t.Fatal(err)
	}
	stateLockBefore, err := os.ReadFile(stateLockPath)
	if err != nil {
		t.Fatal(err)
	}
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skill/SKILL.md": "incoming\n",
	})

	err = updateRemoteSkills(home, []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "x", Path: "skill"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "not managed") {
		t.Fatalf("update error = %v, want exact ownership rejection", err)
	}
	if got := readRemoteTestFile(t, managedFile); got != "managed\n" {
		t.Fatalf("case-distinct managed directory changed: %q", got)
	}
	if got := readRemoteTestFile(t, unmanagedFile); got != "unmanaged\n" {
		t.Fatalf("case-distinct unmanaged directory changed: %q", got)
	}
	stateLockAfter, err := os.ReadFile(stateLockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateLockBefore, stateLockAfter) {
		t.Fatalf("state lock changed after ownership rejection\nbefore: %s\nafter: %s", stateLockBefore, stateLockAfter)
	}
}

func TestUpdateRemoteSkillsRejectsUnmanagedSymlinkToManagedCaseAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating the untrusted symlink fixture may require elevated Windows privileges")
	}
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	stateDir := filepath.Join(home, configDirName)
	root := filepath.Join(stateDir, "skills", "third-party")
	oldTarget := filepath.Join(root, "Catalog", "x")
	newRepoDir := filepath.Join(root, "catalog")
	newTarget := filepath.Join(newRepoDir, "x")
	writeRemoteTestFile(t, filepath.Join(oldTarget, "SKILL.md"), "managed\n")
	if err := os.MkdirAll(newRepoDir, 0755); err != nil {
		t.Fatal(err)
	}
	oldRepoInfo, err := os.Stat(filepath.Dir(oldTarget))
	if err != nil {
		t.Fatal(err)
	}
	newRepoInfo, err := os.Stat(newRepoDir)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(oldRepoInfo, newRepoInfo) {
		t.Skip("filesystem is case-insensitive; untrusted sibling symlink regression requires distinct paths")
	}
	if err := os.Symlink(oldTarget, newTarget); err != nil {
		t.Fatal(err)
	}
	stateLockPath := filepath.Join(stateDir, remoteSkillsLockFileName)
	if err := writeRemoteSkillsLock(stateLockPath, RemoteSkillsLock{
		Version: remoteSkillsLockVersion,
		Entries: []RemoteSkillLockEntry{{Repo: "Catalog", Name: "x", Target: oldTarget}},
	}); err != nil {
		t.Fatal(err)
	}
	stateLockBefore, err := os.ReadFile(stateLockPath)
	if err != nil {
		t.Fatal(err)
	}
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skill/SKILL.md": "incoming\n",
	})

	err = updateRemoteSkills(home, []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "x", Path: "skill"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "not managed") {
		t.Fatalf("update error = %v, want unmanaged symlink rejection", err)
	}
	newInfo, err := os.Lstat(newTarget)
	if err != nil {
		t.Fatal(err)
	}
	if newInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("unmanaged target is no longer a symlink: mode=%v", newInfo.Mode())
	}
	if got := readRemoteTestFile(t, filepath.Join(oldTarget, "SKILL.md")); got != "managed\n" {
		t.Fatalf("managed target changed through rejected symlink: %q", got)
	}
	stateLockAfter, err := os.ReadFile(stateLockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stateLockBefore, stateLockAfter) {
		t.Fatalf("state lock changed after unmanaged symlink rejection\nbefore: %s\nafter: %s", stateLockBefore, stateLockAfter)
	}
}

func TestUpdateRemoteSkillsAllowsManagedCaseOnlyAliasOnCaseInsensitiveFilesystem(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skill/SKILL.md": "content\n",
	})
	initial := []ForeignSkillRepository{{
		Repo: "Catalog", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "Alpha", Path: "skill"}},
	}}
	if err := updateRemoteSkills(home, initial); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(home, configDirName, "skills", "third-party")
	oldTarget := filepath.Join(root, "Catalog", "Alpha")
	newTarget := filepath.Join(root, "catalog", "alpha")
	oldInfo, err := os.Stat(oldTarget)
	if err != nil {
		t.Fatal(err)
	}
	newInfo, err := os.Stat(newTarget)
	if os.IsNotExist(err) || err == nil && !os.SameFile(oldInfo, newInfo) {
		t.Skip("filesystem is case-sensitive; managed case-only alias requires a shared physical object")
	}
	if err != nil {
		t.Fatal(err)
	}

	renamed := []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "alpha", Path: "skill"}},
	}}
	if err := updateRemoteSkills(home, renamed); err != nil {
		t.Fatal(err)
	}
	if got := readRemoteTestFile(t, filepath.Join(newTarget, "SKILL.md")); got != "content\n" {
		t.Fatalf("case-only renamed skill content = %q", got)
	}
	lock := readRemoteTestLock(t, filepath.Join(home, configDirName, remoteSkillsLockFileName))
	if len(lock.Entries) != 1 || lock.Entries[0].Repo != "catalog" || lock.Entries[0].Name != "alpha" {
		t.Fatalf("lock after case-only rename = %#v, want only new casing", lock.Entries)
	}
}

func TestCmdUpdateRemoteSkillsSupportsRepositoryRootSkillWithoutGitMetadata(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"SKILL.md":  "root skill\n",
		"asset.txt": "asset\n",
	})
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "root", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "skill", Path: "."}},
	}}})

	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(home, configDirName, "skills", "third-party", "root", "skill")
	if got := readRemoteTestFile(t, filepath.Join(target, "SKILL.md")); got != "root skill\n" {
		t.Fatalf("root SKILL.md = %q", got)
	}
	if _, err := os.Lstat(filepath.Join(target, ".git")); !os.IsNotExist(err) {
		t.Fatalf("root skill copied .git metadata, lstat err = %v", err)
	}
}

func TestCmdUpdateRemoteSkillsRejectsSymlinkWithoutModifyingState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating the repository fixture symlink may require elevated Windows privileges")
	}
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skill/SKILL.md":  "skill\n",
		"skill/asset.txt": "asset\n",
	})
	if err := os.Symlink("asset.txt", filepath.Join(repository, "skill", "linked.txt")); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repository, "add", ".")
	runTestGit(t, repository, "commit", "-m", "add symlink")
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "linked", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "skill", Path: "skill"}},
	}}})

	err := cmdUpdate([]string{"remote-skills"})
	if err == nil || !strings.Contains(err.Error(), "symbolic links are not supported") {
		t.Fatalf("update error = %v, want symbolic link rejection", err)
	}
	root := filepath.Join(home, configDirName, "skills", "third-party")
	if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
		t.Fatalf("remote skill root modified after symlink rejection, lstat err = %v", statErr)
	}
}

func TestCmdUpdateRemoteSkillsFailureDoesNotModifyOrClean(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skills/old/SKILL.md": "installed\n",
	})
	configPath := filepath.Join(home, configDirName, configFileName)
	writeTestConfig(t, configPath, Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository),
		Skills: []ForeignSkill{{Name: "old", Path: "skills/old"}},
	}}})
	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatal(err)
	}

	installed := filepath.Join(home, configDirName, "skills", "third-party", "catalog", "old", "SKILL.md")
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lockBefore, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, configPath, Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository),
		Skills: []ForeignSkill{{Name: "broken", Path: "skills/missing"}},
	}}})

	err = cmdUpdate([]string{"remote-skills"})
	if err == nil || !strings.Contains(err.Error(), "SKILL.md") && !strings.Contains(err.Error(), "skill path not found") {
		t.Fatalf("update error = %v, want missing skill validation error", err)
	}
	if got := readRemoteTestFile(t, installed); got != "installed\n" {
		t.Fatalf("previously installed skill changed after failure: %q", got)
	}
	lockAfter, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(lockBefore, lockAfter) {
		t.Fatalf("lock changed after failed update\nbefore: %s\nafter: %s", lockBefore, lockAfter)
	}
	assertRemoteSkillsUpdateLockReleased(t, filepath.Join(home, configDirName))
}

func TestCmdUpdateRemoteSkillsCleansOnlyRemovedManagedSkills(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skills/old/SKILL.md": "installed\n",
	})
	configPath := filepath.Join(home, configDirName, configFileName)
	writeTestConfig(t, configPath, Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "catalog", Repository: localGitURL(repository),
		Skills: []ForeignSkill{{Name: "old", Path: "skills/old"}},
	}}})
	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(home, configDirName, "skills", "third-party")
	unmanaged := filepath.Join(root, "manual", "keep", "note.txt")
	writeRemoteTestFile(t, unmanaged, "keep\n")
	writeTestConfig(t, configPath, Config{})
	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(filepath.Join(root, "catalog", "old")); !os.IsNotExist(err) {
		t.Fatalf("removed managed skill still exists, lstat err = %v", err)
	}
	if got := readRemoteTestFile(t, unmanaged); got != "keep\n" {
		t.Fatalf("unmanaged content = %q, want preserved", got)
	}
	lock := readRemoteTestLock(t, filepath.Join(home, configDirName, remoteSkillsLockFileName))
	if len(lock.Entries) != 0 {
		t.Fatalf("lock entries = %#v, want empty after configured skill removal", lock.Entries)
	}
}

func TestCmdUpdateRemoteSkillsReadsOnlyGlobalConfig(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	project := filepath.Join(tmp, "project")
	setTestHome(t, home)
	repository := newRemoteSkillsTestRepo(t, filepath.Join(tmp, "source"), map[string]string{
		"skill/SKILL.md": "global\n",
	})
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "global", Repository: localGitURL(repository), Skills: []ForeignSkill{{Name: "one", Path: "skill"}},
	}}})
	mkdirTestDir(t, project)
	stateDir, err := projectStateDir(project)
	if err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{ForeignSkills: []ForeignSkillRepository{{
		Repo: "project", Repository: "invalid://must-not-be-used", Skills: []ForeignSkill{{Name: "bad", Path: "missing"}},
	}}})

	withWorkingDir(t, project, func() {
		if err := cmdUpdate([]string{"remote-skills"}); err != nil {
			t.Fatal(err)
		}
	})

	installed := filepath.Join(home, configDirName, "skills", "third-party", "global", "one", "SKILL.md")
	if got := readRemoteTestFile(t, installed); got != "global\n" {
		t.Fatalf("installed global skill = %q", got)
	}
}

func TestValidateForeignSkillsRejectsEscapingPath(t *testing.T) {
	err := validateForeignSkills([]ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "bad", Path: "../outside"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "invalid path") {
		t.Fatalf("validation error = %v, want invalid path", err)
	}
}

func TestValidateForeignSkillsRejectsEmptyPath(t *testing.T) {
	err := validateForeignSkills([]ForeignSkillRepository{{
		Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "bad", Path: "  "}},
	}})
	if err == nil || !strings.Contains(err.Error(), "empty path") {
		t.Fatalf("validation error = %v, want empty path", err)
	}
}

func TestValidateForeignSkillsRejectsPortableNameCollisions(t *testing.T) {
	tests := []struct {
		name         string
		repositories []ForeignSkillRepository
	}{
		{
			name: "repo differs only by case",
			repositories: []ForeignSkillRepository{
				{Repo: "Catalog", Repository: "one", Skills: []ForeignSkill{{Name: "one", Path: "."}}},
				{Repo: "catalog", Repository: "two", Skills: []ForeignSkill{{Name: "two", Path: "."}}},
			},
		},
		{
			name: "skill differs only by case",
			repositories: []ForeignSkillRepository{{
				Repo: "catalog", Repository: "one",
				Skills: []ForeignSkill{{Name: "Alpha", Path: "one"}, {Name: "alpha", Path: "two"}},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateForeignSkills(tt.repositories); err == nil || !strings.Contains(err.Error(), "duplicate") {
				t.Fatalf("validation error = %v, want duplicate portable name", err)
			}
		})
	}
}

func TestValidPathSegmentRejectsNonPortableNames(t *testing.T) {
	for _, name := range []string{" leading", "trailing ", "trailing.", "bad:name", "CON", "com1.txt"} {
		t.Run(name, func(t *testing.T) {
			if validPathSegment(name) {
				t.Fatalf("validPathSegment(%q) = true, want false", name)
			}
		})
	}
	for _, name := range []string{"catalog", "skill.name", "中文技能"} {
		if !validPathSegment(name) {
			t.Fatalf("validPathSegment(%q) = false, want true", name)
		}
	}
}

func TestValidateRemoteSkillsLockRejectsPortableCollision(t *testing.T) {
	err := validateRemoteSkillsLock(RemoteSkillsLock{Version: remoteSkillsLockVersion, Entries: []RemoteSkillLockEntry{
		{Repo: "Catalog", Name: "Skill"},
		{Repo: "catalog", Name: "skill"},
	}})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("lock validation error = %v, want portable collision", err)
	}
}

func TestValidateRemoteSkillsLockRejectsInvalidAndDuplicateWildcardSelectors(t *testing.T) {
	invalid := []RemoteWildcardSelectorLock{
		{Repo: "catalog", Repository: "repo", Path: "skills/**"},
		{Repo: "catalog", Repository: "repo", Path: "skills//engineering/*"},
		{Repo: "catalog", Path: "skills/engineering/*"},
	}
	for _, selector := range invalid {
		t.Run(selector.Path+selector.Repository, func(t *testing.T) {
			err := validateRemoteSkillsLock(RemoteSkillsLock{
				Version: remoteSkillsLockVersion, WildcardSelectors: []RemoteWildcardSelectorLock{selector},
			})
			if err == nil {
				t.Fatalf("lock validation accepted invalid wildcard selector %#v", selector)
			}
		})
	}

	err := validateRemoteSkillsLock(RemoteSkillsLock{
		Version: remoteSkillsLockVersion,
		WildcardSelectors: []RemoteWildcardSelectorLock{
			{Repo: "Catalog", Repository: "repo", Path: "Skills/Engineering/*"},
			{Repo: "catalog", Repository: "repo", Path: "skills/engineering/*"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate remote wildcard selector") {
		t.Fatalf("lock validation error = %v, want portable duplicate selector", err)
	}
}

func TestUpdateRemoteSkillsReportsRollbackFailureAndPreservesBackup(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	stateDir := filepath.Join(home, configDirName)
	root := filepath.Join(stateDir, "skills", "third-party")
	lockPath := filepath.Join(stateDir, remoteSkillsLockFileName)
	writeRemoteTestFile(t, filepath.Join(root, "old.txt"), "old\n")
	if err := writeRemoteSkillsLock(lockPath, RemoteSkillsLock{Version: remoteSkillsLockVersion}); err != nil {
		t.Fatal(err)
	}

	originalRename := remoteSkillsRename
	remoteSkillsRename = func(oldPath, newPath string) error {
		if filepath.Base(oldPath) == remoteSkillsLockFileName && newPath == lockPath {
			return errors.New("install lock denied")
		}
		if filepath.Base(oldPath) == "previous" && newPath == root {
			return errors.New("restore denied")
		}
		return os.Rename(oldPath, newPath)
	}
	defer func() { remoteSkillsRename = originalRename }()

	err := updateRemoteSkills(home, nil)
	if err == nil {
		t.Fatal("updateRemoteSkills succeeded, want lock install and rollback failure")
	}
	for _, want := range []string{"install remote skills lock", "rollback failed", "restore previous remote skills"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("replace error = %v, want %q", err, want)
		}
	}
	recoveryDirs, globErr := filepath.Glob(filepath.Join(stateDir, ".remote-skills-update-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(recoveryDirs) != 1 {
		t.Fatalf("recovery directories = %v, want exactly one preserved", recoveryDirs)
	}
	if got := readRemoteTestFile(t, filepath.Join(recoveryDirs[0], "previous", "old.txt")); got != "old\n" {
		t.Fatalf("preserved backup = %q, want old content", got)
	}
	assertRemoteSkillsUpdateLockReleased(t, stateDir)
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

func newRemoteSkillsTestRepo(t *testing.T, path string, files map[string]string) string {
	t.Helper()
	// The clone spawned by agstow must preserve the fixture's bytes, even
	// when the system Git configuration enables CRLF conversion.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.autocrlf")
	t.Setenv("GIT_CONFIG_VALUE_0", "false")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, path, "init")
	runTestGit(t, path, "config", "user.email", "agstow-test@example.invalid")
	runTestGit(t, path, "config", "user.name", "agstow test")
	for name, content := range files {
		writeRemoteTestFile(t, filepath.Join(path, filepath.FromSlash(name)), content)
	}
	runTestGit(t, path, "add", ".")
	runTestGit(t, path, "commit", "-m", "initial")
	return path
}

func removeRemoteTestSkill(t *testing.T, repository, relativePath string) {
	t.Helper()
	dir := filepath.Join(repository, filepath.FromSlash(relativePath))
	if err := os.Remove(filepath.Join(dir, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
}

func runTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	runTestGitOutput(t, dir, args...)
}

func runTestGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmdArgs := append([]string{"-C", dir}, args...)
	output, err := exec.Command("git", cmdArgs...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(cmdArgs, " "), err, output)
	}
	return string(output)
}

func localGitURL(path string) string {
	path = filepath.ToSlash(path)
	if runtime.GOOS == "windows" {
		return "file:///" + path
	}
	return "file://" + path
}

func writeRemoteTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func readRemoteTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func readRemoteTestLock(t *testing.T, path string) RemoteSkillsLock {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lock RemoteSkillsLock
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatal(err)
	}
	return lock
}

func assertRemoteWildcardSelectors(t *testing.T, lock RemoteSkillsLock, want []RemoteWildcardSelectorLock) {
	t.Helper()
	if len(lock.WildcardSelectors) != len(want) {
		t.Fatalf("wildcard selectors = %#v, want %#v", lock.WildcardSelectors, want)
	}
	for i := range want {
		got := lock.WildcardSelectors[i]
		if want[i].Commit == "" {
			got.Commit = ""
		}
		if got != want[i] {
			t.Fatalf("wildcard selectors = %#v, want %#v", lock.WildcardSelectors, want)
		}
	}
}

func assertRemoteSkillsUpdateLockReleased(t *testing.T, stateDir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(stateDir, remoteSkillsUpdateLockFileName)); err != nil {
		t.Fatalf("stable advisory lock file is missing: %v", err)
	}
	lock, err := acquireRemoteSkillsUpdateLock(stateDir)
	if err != nil {
		t.Fatalf("advisory update lock was not released: %v", err)
	}
	if err := lock.release(); err != nil {
		t.Fatalf("release advisory update lock: %v", err)
	}
}

func TestCmdRemoteAddListRemoveWorkflow(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	mkdirTestDir(t, sourceRoot)
	repoURL := localGitURL(newRemoteSkillsTestRepo(t, filepath.Join(tmp, "remote-repo"), map[string]string{
		"packs/alpha/SKILL.md": "alpha\n",
		"packs/beta/SKILL.md":  "beta\n",
		"packs/gamma/SKILL.md": "gamma\n",
		"extra/delta/SKILL.md": "delta\n",
	}))

	// Requires global config first.
	if err := cmdRemote([]string{"add", "acme", repoURL, "--path", "packs/alpha"}); err == nil || !strings.Contains(err.Error(), "init") {
		t.Fatalf("expected error requiring init before remote add, got %v", err)
	}

	if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
		t.Fatal(err)
	}
	// Empty list succeeds.
	if err := cmdRemote([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdRemote([]string{"ls"}); err != nil {
		t.Fatal(err)
	}

	// Add new repo with flags AFTER positional arguments + repeatable --path.
	if err := cmdRemote([]string{"add", "acme", repoURL, "--path", "packs/alpha", "--path", "packs/beta"}); err != nil {
		t.Fatal(err)
	}
	globalPath := filepath.Join(home, configDirName, configFileName)
	cfg, ok, err := readConfigIfExists(globalPath)
	if err != nil || !ok {
		t.Fatalf("read global config failed: ok=%v err=%v", ok, err)
	}
	if len(cfg.ForeignSkills) != 1 || cfg.ForeignSkills[0].Repo != "acme" || len(cfg.ForeignSkills[0].Skills) != 2 {
		t.Fatalf("unexpected foreignSkills after add: %#v", cfg.ForeignSkills)
	}
	if cfg.ForeignSkills[0].Skills[0].Name != "alpha" || cfg.ForeignSkills[0].Skills[1].Name != "beta" {
		t.Fatalf("expected default basename names, got %#v", cfg.ForeignSkills[0].Skills)
	}

	// Append to existing repo omitting git-url with custom --name and --sync.
	if err := cmdRemote([]string{"add", "acme", "--path", "packs/gamma", "--name", "custom-gamma", "--sync"}); err != nil {
		t.Fatal(err)
	}
	if got := readRemoteTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "acme", "custom-gamma", "SKILL.md")); got != "gamma\n" {
		t.Fatalf("synced custom-gamma = %q", got)
	}
	if err := cmdRemote([]string{"list"}); err != nil {
		t.Fatal(err)
	}

	// Reject conflicting URL or ref when appending to existing repo.
	if err := cmdRemote([]string{"add", "acme", "https://github.com/example/other.git", "--path", "extra/delta"}); err == nil {
		t.Fatal("expected error when overwriting existing repo URL")
	}
	if err := cmdRemote([]string{"add", "acme", "--ref", "v9", "--path", "extra/delta"}); err == nil {
		t.Fatal("expected error when overwriting existing repo ref")
	}
	// Reject --name with wildcard or multiple --path values.
	if err := cmdRemote([]string{"add", "acme", "--path", "extra/*", "--name", "bad"}); err == nil {
		t.Fatal("expected error for --name with wildcard path")
	}
	if err := cmdRemote([]string{"add", "acme", "--path", "extra/delta", "--path", "extra/other", "--name", "bad"}); err == nil {
		t.Fatal("expected error for --name with multiple --path")
	}
	// Reject invalid wildcard before saving.
	if err := cmdRemote([]string{"add", "acme", "--path", "extra/**"}); err == nil {
		t.Fatal("expected validation error for invalid wildcard")
	}

	// Remove single path with flag after positional.
	if err := cmdRemote([]string{"rm", "acme", "--path", "packs/alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdRemote([]string{"remove", "--path", "packs/beta", "acme"}); err != nil {
		t.Fatal(err)
	}
	// Removing the last remaining path must fail with clear guidance.
	if err := cmdRemote([]string{"remove", "acme", "--path", "packs/gamma"}); err == nil || !strings.Contains(err.Error(), "remove the whole repository") {
		t.Fatalf("expected error removing last skill path, got %v", err)
	}
	// Removing nonexistent path fails.
	if err := cmdRemote([]string{"remove", "acme", "--path", "packs/missing"}); err == nil {
		t.Fatal("expected error removing missing path")
	}
	// Removing whole repo succeeds and leaves global foreignSkills: [].
	if err := cmdRemote([]string{"remove", "acme"}); err != nil {
		t.Fatal(err)
	}
	raw := readRawJSONMap(t, globalPath)
	if got := strings.TrimSpace(string(raw["foreignSkills"])); got != "[]" {
		t.Fatalf("global foreignSkills after removing last repo = %q, want []", got)
	}
	// Removing unknown repo fails.
	if err := cmdRemote([]string{"remove", "acme"}); err == nil {
		t.Fatal("expected error removing unknown repo")
	}
}

func TestCmdUpdateRemoteSkillsInjectsGlobalProxyWithoutMutatingProcessEnv(t *testing.T) {
	requireGit(t)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	for _, key := range proxyEnvironmentVariables {
		t.Setenv(key, "")
	}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		Proxy: "socks5://127.0.0.1:1080",
	})
	env, err := proxyCommandEnv()
	if err != nil {
		t.Fatal(err)
	}
	envMap := envSliceToMap(env)
	for _, key := range proxyEnvironmentVariables {
		if got := envMap[key]; got != "socks5://127.0.0.1:1080" {
			t.Fatalf("command env %s = %q, want socks5://127.0.0.1:1080", key, got)
		}
	}
	if err := cmdUpdateRemoteSkills(); err != nil {
		t.Fatal(err)
	}
	// Process-wide env vars must remain untouched.
	for _, key := range proxyEnvironmentVariables {
		if got := os.Getenv(key); got != "" {
			t.Fatalf("process env %s mutated to %q, want empty", key, got)
		}
	}
}
