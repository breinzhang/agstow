package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAppContextSyncProjectDoesNotChangeCWD(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	writeRemoteTestFile(t, filepath.Join(src, "skills", "dev", "alpha", "SKILL.md"), "alpha\n")
	writeRemoteTestFile(t, filepath.Join(src, "skills", "dev", "beta", "SKILL.md"), "beta\n")

	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}
	if err := cmdGroup([]string{"add", "team", "dev/alpha"}); err != nil {
		t.Fatalf("cmdGroup add failed: %v", err)
	}

	projA := filepath.Join(t.TempDir(), "proj-a")
	projB := filepath.Join(t.TempDir(), "proj-b")
	if err := os.MkdirAll(projA, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projB, 0755); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// Import group into projB first.
	if err := os.Chdir(projB); err != nil {
		t.Fatal(err)
	}
	if err := cmdImport([]string{"team"}); err != nil {
		t.Fatalf("cmdImport in projB failed: %v", err)
	}

	// Update group membership while standing inside projA.
	if err := os.Chdir(projA); err != nil {
		t.Fatal(err)
	}
	if err := cmdGroup([]string{"add", "team", "dev/beta"}); err != nil {
		t.Fatalf("cmdGroup add beta failed: %v", err)
	}

	beforeWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := syncProject(projB, nil, false); err != nil {
		t.Fatalf("syncProject failed: %v", err)
	}
	afterWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if beforeWD != afterWD {
		t.Fatalf("process working directory mutated: before=%q after=%q", beforeWD, afterWD)
	}

	// projB must have both alpha and beta; projA must remain untouched.
	if _, err := os.Lstat(filepath.Join(projB, ".claude", "skills", "alpha")); err != nil {
		t.Fatalf("expected alpha in projB: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(projB, ".claude", "skills", "beta")); err != nil {
		t.Fatalf("expected beta in projB after syncProject: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(projA, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("expected projA to remain untouched, got err=%v", err)
	}
}

func TestVersionOutputAndInjectedVariables(t *testing.T) {
	origV, origC, origD := Version, Commit, BuildDate
	t.Cleanup(func() {
		Version, Commit, BuildDate = origV, origC, origD
	})

	Version = "v1.0.0-test"
	Commit = "abc1234"
	BuildDate = "2026-12-11T00:00:00Z"

	var buf bytes.Buffer
	if err := writeVersion(&buf, nil); err != nil {
		t.Fatalf("writeVersion failed: %v", err)
	}
	want := "agstow v1.0.0-test (commit: abc1234, built: 2026-12-11T00:00:00Z)\n"
	if buf.String() != want {
		t.Fatalf("writeVersion = %q, want %q", buf.String(), want)
	}

	out, err := captureStdout(t, func() error { return cmdVersion(nil) })
	if err != nil {
		t.Fatalf("cmdVersion failed: %v", err)
	}
	if out != want {
		t.Fatalf("cmdVersion stdout = %q, want %q", out, want)
	}
}

func TestUpdateRemoteSkillsSingleRepoPreservesOthers(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	repoA := filepath.Join(t.TempDir(), "repo-a")
	newRemoteSkillsTestRepo(t, repoA, map[string]string{
		"skills/alpha/SKILL.md": "alpha v1\n",
	})
	commitA1 := strings.TrimSpace(runTestGitOutput(t, repoA, "rev-parse", "HEAD"))
	repoB := filepath.Join(t.TempDir(), "repo-b")
	newRemoteSkillsTestRepo(t, repoB, map[string]string{
		"packs/beta/SKILL.md": "beta v1\n",
	})
	commitB1 := strings.TrimSpace(runTestGitOutput(t, repoB, "rev-parse", "HEAD"))

	globalPath := filepath.Join(home, configDirName, configFileName)
	writeTestConfig(t, globalPath, Config{
		SourceRoot: filepath.Join(t.TempDir(), "src"),
		ForeignSkills: []ForeignSkillRepository{
			{
				Repo:       "alpha-repo",
				Repository: localGitURL(repoA),
				Skills:     []ForeignSkill{{Name: "alpha", Path: "skills/alpha"}},
			},
			{
				Repo:       "beta-repo",
				Repository: localGitURL(repoB),
				Skills:     []ForeignSkill{{Path: "packs/*"}},
			},
		},
	})

	// Initial full sync.
	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatalf("initial update failed: %v", err)
	}

	// Advance BOTH upstream repositories.
	writeRemoteTestFile(t, filepath.Join(repoA, "skills", "alpha", "SKILL.md"), "alpha v2\n")
	runTestGit(t, repoA, "add", ".")
	runTestGit(t, repoA, "commit", "-m", "alpha v2")
	commitA2 := strings.TrimSpace(runTestGitOutput(t, repoA, "rev-parse", "HEAD"))

	writeRemoteTestFile(t, filepath.Join(repoB, "packs", "beta", "SKILL.md"), "beta v2\n")
	runTestGit(t, repoB, "add", ".")
	runTestGit(t, repoB, "commit", "-m", "beta v2")

	// Update ONLY alpha-repo (with duplicate arg to verify deduplication).
	out, err := captureStdout(t, func() error {
		return cmdUpdate([]string{"remote-skills", "alpha-repo", "alpha-repo"})
	})
	if err != nil {
		t.Fatalf("single-repo update failed: %v", err)
	}
	if !strings.Contains(out, "UPDATED alpha-repo") || !strings.Contains(out, shortCommitSHA(commitA1)+" -> "+shortCommitSHA(commitA2)) {
		t.Fatalf("expected UPDATED diff for alpha-repo, got:\n%s", out)
	}
	if strings.Contains(out, "beta-repo") {
		t.Fatalf("did not expect untouched beta-repo in output, got:\n%s", out)
	}

	// Verify alpha-repo updated while beta-repo stayed at commitB1 and v1 cache.
	if got := readRemoteTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "alpha-repo", "alpha", "SKILL.md")); got != "alpha v2\n" {
		t.Fatalf("alpha content = %q, want alpha v2", got)
	}
	if got := readRemoteTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "beta-repo", "beta", "SKILL.md")); got != "beta v1\n" {
		t.Fatalf("beta content = %q, want beta v1 (untouched)", got)
	}
	lock := readRemoteTestLock(t, filepath.Join(home, configDirName, remoteSkillsLockFileName))
	if len(lock.Entries) != 2 {
		t.Fatalf("expected 2 lock entries preserved, got %#v", lock.Entries)
	}
	for _, entry := range lock.Entries {
		switch entry.Repo {
		case "alpha-repo":
			if entry.Commit != commitA2 {
				t.Fatalf("alpha-repo commit = %q, want %q", entry.Commit, commitA2)
			}
		case "beta-repo":
			if entry.Commit != commitB1 {
				t.Fatalf("beta-repo commit = %q, want preserved %q", entry.Commit, commitB1)
			}
		}
	}
	if len(lock.WildcardSelectors) != 1 || lock.WildcardSelectors[0].Repo != "beta-repo" {
		t.Fatalf("expected beta-repo wildcard selector preserved, got %#v", lock.WildcardSelectors)
	}
}

func TestUpdateRemoteSkillsRejectsUnknownAndInvalidAliasesBeforeSideEffects(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	globalPath := filepath.Join(home, configDirName, configFileName)
	writeTestConfig(t, globalPath, Config{
		SourceRoot: filepath.Join(t.TempDir(), "src"),
		ForeignSkills: []ForeignSkillRepository{
			{Repo: "acme", Repository: "https://example.invalid/acme.git", Skills: []ForeignSkill{{Name: "one", Path: "skills/one"}}},
			{Repo: "beta", Repository: "https://example.invalid/beta.git", Skills: []ForeignSkill{{Name: "two", Path: "skills/two"}}},
		},
	})

	err := cmdUpdate([]string{"remote-skills", "acme", "nonexistent"})
	if err == nil || !strings.Contains(err.Error(), "nonexistent") || !strings.Contains(err.Error(), "acme") || !strings.Contains(err.Error(), "beta") {
		t.Fatalf("expected unknown repo error listing configured repos, got %v", err)
	}
	for _, bad := range []string{"", "   ", "--evil", "-x", "a/b", ".."} {
		if err := cmdUpdate([]string{"remote-skills", bad}); err == nil {
			t.Fatalf("expected invalid alias %q to fail", bad)
		}
	}
	// Verify zero lock or cache files were created on rejection.
	if _, err := os.Stat(filepath.Join(home, configDirName, remoteSkillsLockFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected no lock file created on pre-check failure, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(home, configDirName, "skills", "third-party")); !os.IsNotExist(err) {
		t.Fatalf("expected no cache dir created on pre-check failure, got err=%v", err)
	}
}

func TestUpdateRemoteSkillsDiffSummaryAndAffectedGroups(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	writeRemoteTestFile(t, filepath.Join(src, "skills", "local", "plain", "SKILL.md"), "local\n")
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(t.TempDir(), "repo")
	newRemoteSkillsTestRepo(t, repo, map[string]string{
		"packs/alpha/SKILL.md": "alpha v1\n",
		"packs/old/SKILL.md":   "old v1\n",
	})
	commit1 := strings.TrimSpace(runTestGitOutput(t, repo, "rev-parse", "HEAD"))

	if err := cmdRemote([]string{"add", "acme", localGitURL(repo), "--path", "packs/*"}); err != nil {
		t.Fatal(err)
	}

	// Create skill groups referencing acme (exact, wildcard, and unrelated).
	groupsPath := filepath.Join(home, configDirName, skillGroupsFileName)
	writeRemoteTestFile(t, groupsPath, `{
  "groups": {
    "exact-grp": ["third-party/acme/alpha"],
    "wild-grp": {"skills": ["third-party/acme/*"]},
    "other-grp": ["local/plain"]
  }
}
`)

	// First sync: ADDED + affected groups hint.
	out1, err := captureStdout(t, func() error { return cmdUpdate([]string{"remote-skills"}) })
	if err != nil {
		t.Fatalf("first update failed: %v", err)
	}
	if !strings.Contains(out1, "ADDED third-party/acme/alpha") || !strings.Contains(out1, "ADDED third-party/acme/old") {
		t.Fatalf("expected ADDED lines on first sync, got:\n%s", out1)
	}
	if !strings.Contains(out1, "affected groups: exact-grp, wild-grp") || !strings.Contains(out1, "agstow sync") {
		t.Fatalf("expected affected groups hint (without other-grp), got:\n%s", out1)
	}
	if strings.Contains(out1, "other-grp") {
		t.Fatalf("unrelated group should not appear in affected groups:\n%s", out1)
	}

	// Second sync without upstream changes: UNCHANGED and no affected-group hint.
	out2, err := captureStdout(t, func() error { return cmdUpdate([]string{"remote-skills"}) })
	if err != nil {
		t.Fatalf("unchanged update failed: %v", err)
	}
	if !strings.Contains(out2, "UNCHANGED acme") || strings.Contains(out2, "affected groups:") {
		t.Fatalf("expected UNCHANGED without affected groups, got:\n%s", out2)
	}

	// Third sync: modify alpha, add fresh, remove old.
	writeRemoteTestFile(t, filepath.Join(repo, "packs", "alpha", "SKILL.md"), "alpha v2\n")
	writeRemoteTestFile(t, filepath.Join(repo, "packs", "fresh", "SKILL.md"), "fresh v1\n")
	if err := os.RemoveAll(filepath.Join(repo, "packs", "old")); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "update alpha, add fresh, remove old")
	commit2 := strings.TrimSpace(runTestGitOutput(t, repo, "rev-parse", "HEAD"))

	out3, err := captureStdout(t, func() error { return cmdUpdate([]string{"remote-skills", "acme"}) })
	if err != nil {
		t.Fatalf("third update failed: %v", err)
	}
	for _, want := range []string{
		"UPDATED acme",
		shortCommitSHA(commit1) + " -> " + shortCommitSHA(commit2),
		"ADDED third-party/acme/fresh",
		"REMOVED third-party/acme/old",
		"affected groups: exact-grp, wild-grp",
		"agstow sync",
	} {
		if !strings.Contains(out3, want) {
			t.Fatalf("expected output to contain %q, got:\n%s", want, out3)
		}
	}
}

func TestRemotePinAndUnpinWorkflow(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(t.TempDir(), "repo")
	newRemoteSkillsTestRepo(t, repo, map[string]string{
		"skills/review/SKILL.md": "review v1\n",
	})
	commit1 := strings.TrimSpace(runTestGitOutput(t, repo, "rev-parse", "HEAD"))
	branchName := strings.TrimSpace(runTestGitOutput(t, repo, "rev-parse", "--abbrev-ref", "HEAD"))
	runTestGit(t, repo, "tag", "v1.0")

	if err := cmdRemote([]string{"add", "acme", localGitURL(repo), "--ref", branchName, "--path", "skills/review"}); err != nil {
		t.Fatal(err)
	}

	// Auto-pin before sync must fail with guidance.
	if err := cmdRemote([]string{"pin", "acme"}); err == nil || !strings.Contains(err.Error(), "not been synchronized") {
		t.Fatalf("expected error auto-pinning unsynced repo, got %v", err)
	}

	// Reject flag-injection and invalid pin values.
	for _, bad := range []string{"--upload-pack=evil", "-b", "bad ref", "a..b", "bad\nref"} {
		if err := cmdRemote([]string{"pin", "acme", bad}); err == nil {
			t.Fatalf("expected invalid pin %q to fail", bad)
		}
	}
	if err := cmdRemote([]string{"pin", "unknown-repo", "v1.0"}); err == nil {
		t.Fatal("expected unknown repo pin to fail")
	}

	// Initial sync at commit1, then auto-pin without explicit arg.
	if err := cmdUpdate([]string{"remote-skills", "acme"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdRemote([]string{"pin", "acme"}); err != nil {
		t.Fatalf("auto-pin failed: %v", err)
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	cfg, _, err := readConfigIfExists(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ForeignSkills[0].Pin != commit1 || cfg.ForeignSkills[0].Ref != branchName {
		t.Fatalf("expected Pin=%q Ref=%q, got %#v", commit1, branchName, cfg.ForeignSkills[0])
	}

	// `remote list` must show pin=<commit1> and stay synced.
	listOut, err := captureStdout(t, func() error { return cmdRemote([]string{"list"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listOut, "pin="+commit1) || !strings.Contains(listOut, "status=synced") {
		t.Fatalf("expected pin and synced status in remote list, got:\n%s", listOut)
	}

	// Push commit2 + tag v2.0 upstream; pinned repo MUST stay at commit1!
	writeRemoteTestFile(t, filepath.Join(repo, "skills", "review", "SKILL.md"), "review v2\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "v2")
	commit2 := strings.TrimSpace(runTestGitOutput(t, repo, "rev-parse", "HEAD"))
	runTestGit(t, repo, "tag", "v2.0")

	if err := cmdUpdate([]string{"remote-skills", "acme"}); err != nil {
		t.Fatalf("pinned update failed: %v", err)
	}
	skillPath := filepath.Join(home, configDirName, "skills", "third-party", "acme", "review", "SKILL.md")
	if got := readRemoteTestFile(t, skillPath); got != "review v1\n" {
		t.Fatalf("expected pinned content v1, got %q", got)
	}

	// Explicit pin to tag v2.0 -> updates to commit2.
	if err := cmdRemote([]string{"pin", "acme", "v2.0"}); err != nil {
		t.Fatalf("explicit tag pin failed: %v", err)
	}
	if err := cmdUpdate([]string{"remote-skills", "acme"}); err != nil {
		t.Fatalf("tag pinned update failed: %v", err)
	}
	if got := readRemoteTestFile(t, skillPath); got != "review v2\n" {
		t.Fatalf("expected v2 content after pinning to v2.0, got %q", got)
	}
	lock := readRemoteTestLock(t, filepath.Join(home, configDirName, remoteSkillsLockFileName))
	if lock.Entries[0].Commit != commit2 || lock.Entries[0].Pin != "v2.0" {
		t.Fatalf("unexpected lock after v2.0 pin: %#v", lock.Entries[0])
	}

	// Explicit pin back to short commit1 SHA -> fallback checkout works!
	if err := cmdRemote([]string{"pin", "acme", commit1[:10]}); err != nil {
		t.Fatalf("short SHA pin failed: %v", err)
	}
	if err := cmdUpdate([]string{"remote-skills", "acme"}); err != nil {
		t.Fatalf("short SHA pinned update failed: %v", err)
	}
	if got := readRemoteTestFile(t, skillPath); got != "review v1\n" {
		t.Fatalf("expected v1 content after pinning to short SHA, got %q", got)
	}

	// Unpin without --ref restores branchName -> advances to commit2.
	if err := cmdRemote([]string{"unpin", "acme"}); err != nil {
		t.Fatalf("unpin failed: %v", err)
	}
	cfg, _, _ = readConfigIfExists(globalPath)
	if cfg.ForeignSkills[0].Pin != "" || cfg.ForeignSkills[0].Ref != branchName {
		t.Fatalf("expected empty Pin and restored Ref=%q, got %#v", branchName, cfg.ForeignSkills[0])
	}
	if err := cmdUpdate([]string{"remote-skills", "acme"}); err != nil {
		t.Fatalf("update after unpin failed: %v", err)
	}
	if got := readRemoteTestFile(t, skillPath); got != "review v2\n" {
		t.Fatalf("expected v2 content after unpinning, got %q", got)
	}

	// Unpin with --ref updates Ref; reject invalid --ref.
	if err := cmdRemote([]string{"unpin", "acme", "--ref", "--evil"}); err == nil {
		t.Fatal("expected invalid --ref to fail")
	}
	if err := cmdRemote([]string{"unpin", "acme", "--ref", "v1.0"}); err != nil {
		t.Fatalf("unpin --ref v1.0 failed: %v", err)
	}
	cfg, _, _ = readConfigIfExists(globalPath)
	if cfg.ForeignSkills[0].Ref != "v1.0" || cfg.ForeignSkills[0].Pin != "" {
		t.Fatalf("expected Ref=v1.0 Pin='', got %#v", cfg.ForeignSkills[0])
	}
	if err := cmdUpdate([]string{"remote-skills", "acme"}); err != nil {
		t.Fatalf("update after unpin --ref v1.0 failed: %v", err)
	}
	if got := readRemoteTestFile(t, skillPath); got != "review v1\n" {
		t.Fatalf("expected v1 content after unpin --ref v1.0, got %q", got)
	}
}

func TestRemoteAddDiscoverMultiLevelRootSymlinkAndEmptyRepo(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	// Parameter conflicts and security checks.
	if err := cmdRemote([]string{"add", "bad", "https://example.com/r.git", "--discover", "--path", "skills/a"}); err == nil || !strings.Contains(err.Error(), "--discover") {
		t.Fatalf("expected --discover + --path conflict error, got %v", err)
	}
	if err := cmdRemote([]string{"add", "bad", "https://example.com/r.git", "--discover", "--name", "x"}); err == nil {
		t.Fatal("expected --discover + --name conflict error")
	}
	if err := cmdRemote([]string{"add", "bad", "https://user:secret@example.com/r.git", "--discover"}); err == nil {
		t.Fatal("expected credentialed URL to be rejected with --discover")
	}
	if err := cmdRemote([]string{"add", "bad", "--upload-pack=evil", "--discover"}); err == nil {
		t.Fatal("expected -prefixed URL to be rejected")
	}

	// 1. Multi-level repo + symlink directory & symlink SKILL.md (must be ignored safely).
	outside := t.TempDir()
	writeRemoteTestFile(t, filepath.Join(outside, "SKILL.md"), "escaped\n")

	multiRepo := filepath.Join(t.TempDir(), "multi-repo")
	newRemoteSkillsTestRepo(t, multiRepo, map[string]string{
		"skills/alpha/SKILL.md":     "alpha\n",
		"nested/deep/beta/SKILL.md": "beta\n",
		"docs/README.md":            "not a skill\n",
		"symlink-file/placeholder":  "x\n",
	})
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(multiRepo, "linked-dir")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "SKILL.md"), filepath.Join(multiRepo, "symlink-file", "SKILL.md")); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, multiRepo, "add", "linked-dir", "symlink-file/SKILL.md")
		runTestGit(t, multiRepo, "commit", "-m", "add symlinks")
	}

	if err := cmdRemote([]string{"add", "multi", localGitURL(multiRepo), "--discover", "--sync"}); err != nil {
		t.Fatalf("discover --sync failed: %v", err)
	}
	globalPath := filepath.Join(home, configDirName, configFileName)
	cfg, _, err := readConfigIfExists(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ForeignSkills) != 1 || cfg.ForeignSkills[0].Repo != "multi" {
		t.Fatalf("unexpected foreignSkills: %#v", cfg.ForeignSkills)
	}
	gotSkills := cfg.ForeignSkills[0].Skills
	if len(gotSkills) != 2 ||
		gotSkills[0].Path != "nested/deep/beta" || gotSkills[0].Name != "beta" ||
		gotSkills[1].Path != "skills/alpha" || gotSkills[1].Name != "alpha" {
		t.Fatalf("unexpected discovered skills (must skip symlinks): %#v", gotSkills)
	}
	if got := readRemoteTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "multi", "beta", "SKILL.md")); got != "beta\n" {
		t.Fatalf("synced discovered beta = %q", got)
	}

	// 2. Root-level SKILL.md -> selector ".".
	rootRepo := filepath.Join(t.TempDir(), "root-repo")
	newRemoteSkillsTestRepo(t, rootRepo, map[string]string{
		"SKILL.md": "root skill\n",
	})
	if err := cmdRemote([]string{"add", "rootskill", localGitURL(rootRepo), "--discover", "--sync"}); err != nil {
		t.Fatalf("root discover --sync failed: %v", err)
	}
	cfg, _, _ = readConfigIfExists(globalPath)
	if len(cfg.ForeignSkills) != 2 || len(cfg.ForeignSkills[1].Skills) != 1 ||
		cfg.ForeignSkills[1].Skills[0].Path != "." || cfg.ForeignSkills[1].Skills[0].Name != "rootskill" {
		t.Fatalf("unexpected root discovered skill: %#v", cfg.ForeignSkills)
	}
	if got := readRemoteTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "rootskill", "rootskill", "SKILL.md")); got != "root skill\n" {
		t.Fatalf("synced root skill = %q", got)
	}

	// 3. Duplicate basenames across subdirs are disambiguated cleanly.
	dupRepo := filepath.Join(t.TempDir(), "dup-repo")
	newRemoteSkillsTestRepo(t, dupRepo, map[string]string{
		"team-a/review/SKILL.md": "a\n",
		"team-b/review/SKILL.md": "b\n",
	})
	if err := cmdRemote([]string{"add", "dups", localGitURL(dupRepo), "--discover", "--sync"}); err != nil {
		t.Fatalf("dup basename discover failed: %v", err)
	}
	cfg, _, _ = readConfigIfExists(globalPath)
	dupSkills := cfg.ForeignSkills[2].Skills
	if len(dupSkills) != 2 || dupSkills[0].Name != "team-a-review" || dupSkills[1].Name != "team-b-review" {
		t.Fatalf("expected disambiguated names, got %#v", dupSkills)
	}

	// 4. Empty repo (no SKILL.md) -> error and ZERO config write!
	beforeBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	emptyRepo := filepath.Join(t.TempDir(), "empty-repo")
	newRemoteSkillsTestRepo(t, emptyRepo, map[string]string{
		"README.md": "no skills here\n",
	})
	if err := cmdRemote([]string{"add", "empty", localGitURL(emptyRepo), "--discover"}); err == nil || !strings.Contains(err.Error(), "no SKILL.md found") {
		t.Fatalf("expected no SKILL.md error, got %v", err)
	}
	afterBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("global config was modified even though --discover found no SKILL.md")
	}
}

// H1 regression: remote add --discover on a repo that already configures a
// wildcard selector (e.g. packs/*) must skip discovered subdirectories covered
// by that wildcard instead of writing self-conflicting selectors.
func TestRemoteAddDiscoverDeduplicatesAgainstExistingWildcard(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "wild-repo")
	newRemoteSkillsTestRepo(t, repoDir, map[string]string{
		"packs/p1/SKILL.md": "p1\n",
		"extra/e1/SKILL.md": "e1\n",
	})
	url := localGitURL(repoDir)

	if err := cmdRemote([]string{"add", "wild", url, "--path", "packs/*"}); err != nil {
		t.Fatalf("initial wildcard remote add failed: %v", err)
	}

	out, err := captureStdout(t, func() error {
		return cmdRemote([]string{"add", "wild", url, "--discover", "--sync"})
	})
	if err != nil {
		t.Fatalf("remote add --discover --sync failed: %v", err)
	}
	if !strings.Contains(out, "already covered by existing wildcard") {
		t.Fatalf("expected wildcard skip notice in output, got:\n%s", out)
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	cfg, _, err := readConfigIfExists(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ForeignSkills) != 1 || cfg.ForeignSkills[0].Repo != "wild" {
		t.Fatalf("unexpected foreignSkills: %#v", cfg.ForeignSkills)
	}
	got := cfg.ForeignSkills[0].Skills
	if len(got) != 2 || got[0].Path != "packs/*" || got[1].Path != "extra/e1" || got[1].Name != "e1" {
		t.Fatalf("expected packs/* + extra/e1 only (packs/p1 skipped), got %#v", got)
	}

	// Subsequent full update remote-skills must succeed cleanly with zero duplicate name conflict.
	if err := cmdUpdate([]string{"remote-skills"}); err != nil {
		t.Fatalf("subsequent update remote-skills failed: %v", err)
	}
	for _, skill := range []string{"p1", "e1"} {
		p := filepath.Join(home, configDirName, "skills", "third-party", "wild", skill, "SKILL.md")
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected synced skill %s at %s: %v", skill, p, err)
		}
	}
}

// H2 Scenario A regression: auto-pinning a repo that combines an exact skill
// with a valid 0-match wildcard selector (packs/*) must keep remote list synced,
// doctor OK (exit 0), and group add / link fully functional.
func TestRemoteAutoPinWithEmptyWildcardSelectorStaysSynced(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "mixed-repo")
	newRemoteSkillsTestRepo(t, repoDir, map[string]string{
		"skills/r1/SKILL.md": "r1\n",
		"packs/.keep":        "empty wildcard parent\n",
	})
	headSHA := strings.TrimSpace(runTestGitOutput(t, repoDir, "rev-parse", "HEAD"))

	if err := cmdRemote([]string{"add", "mixed", localGitURL(repoDir), "--path", "skills/r1", "--path", "packs/*", "--sync"}); err != nil {
		t.Fatalf("remote add --sync failed: %v", err)
	}
	if err := cmdRemote([]string{"pin", "mixed"}); err != nil {
		t.Fatalf("auto remote pin failed: %v", err)
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	cfg, _, err := readConfigIfExists(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ForeignSkills[0].Pin != headSHA {
		t.Fatalf("pin = %q, want %q", cfg.ForeignSkills[0].Pin, headSHA)
	}

	listOut, err := captureStdout(t, func() error {
		return cmdRemote([]string{"list"})
	})
	if err != nil {
		t.Fatalf("remote list failed: %v", err)
	}
	if !strings.Contains(listOut, "status=synced") || strings.Contains(listOut, "out-of-sync") {
		t.Fatalf("expected status=synced after auto-pin, got:\n%s", listOut)
	}

	projDir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, projDir, func() {
		docOut, docErr := captureStdout(t, func() error {
			return cmdDoctor([]string{"--json"})
		})
		if docErr != nil {
			t.Fatalf("doctor returned error after auto-pin with empty wildcard: %v\n%s", docErr, docOut)
		}
		var report doctorReport
		if err := json.Unmarshal([]byte(docOut), &report); err != nil {
			t.Fatalf("parse doctor json: %v\n%s", err, docOut)
		}
		if report.hasError() {
			t.Fatalf("expected 0 doctor errors, got:\n%s", docOut)
		}

		if err := cmdGroup([]string{"add", "g1", "third-party/mixed/r1"}); err != nil {
			t.Fatalf("group add failed after auto-pin: %v", err)
		}
		if err := cmdLink([]string{"skills", "third-party/mixed/r1"}); err != nil {
			t.Fatalf("link failed after auto-pin: %v", err)
		}
	})
}

// H2 Scenario B regression: after changing ref via `remote unpin --ref` without
// resynchronizing, auto `remote pin <repo>` must reject and prompt the user to
// run `update remote-skills`.
func TestRemoteAutoPinRejectsRefDriftBeforeResync(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "drift-repo")
	newRemoteSkillsTestRepo(t, repoDir, map[string]string{
		"skills/r1/SKILL.md": "v1.0\n",
	})
	runTestGit(t, repoDir, "tag", "v1.0")
	defaultBranch := strings.TrimSpace(runTestGitOutput(t, repoDir, "rev-parse", "--abbrev-ref", "HEAD"))
	otherBranch := "main"
	if defaultBranch == "main" {
		otherBranch = "develop"
		runTestGit(t, repoDir, "checkout", "-b", otherBranch)
		writeRemoteTestFile(t, filepath.Join(repoDir, "skills", "r1", "SKILL.md"), "develop\n")
		runTestGit(t, repoDir, "add", "-A")
		runTestGit(t, repoDir, "commit", "-m", "develop")
	}

	if err := cmdRemote([]string{"add", "drift", localGitURL(repoDir), "--ref", "v1.0", "--path", "skills/r1", "--sync"}); err != nil {
		t.Fatalf("remote add --ref v1.0 --sync failed: %v", err)
	}
	if err := cmdRemote([]string{"unpin", "drift", "--ref", otherBranch}); err != nil {
		t.Fatalf("remote unpin --ref failed: %v", err)
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	beforeBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}

	err = cmdRemote([]string{"pin", "drift"})
	if err == nil {
		t.Fatal("expected auto remote pin to fail when ref changed without resync")
	}
	if !strings.Contains(err.Error(), "update remote-skills") {
		t.Fatalf("expected error to mention `update remote-skills`, got: %v", err)
	}

	afterBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("global config was modified even though auto remote pin was rejected")
	}
}

// M1 regression: validateGitRefValue must reject git refspec and revision
// metacharacters, and `remote pin` must perform zero writes on rejection.
func TestRemotePinRejectsGitRefspecAndRevisionMetacharacters(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}
	if err := cmdRemote([]string{"add", "acme", "https://github.com/example/skills.git", "--path", "skills/alpha"}); err != nil {
		t.Fatal(err)
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	beforeBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}

	badRefs := []string{
		"main:evilref",
		"+main",
		"HEAD~1",
		"main^",
		"refs/heads/a.lock",
		"refs/heads/a.lock/b",
		"a//b",
		"/main",
		"main/",
		"a?b",
		"a*b",
		"a[0]",
		`a\b`,
		"-evil",
		"a..b",
		"main@{1}",
	}
	for _, bad := range badRefs {
		if err := cmdRemote([]string{"pin", "acme", bad}); err == nil {
			t.Fatalf("expected remote pin %q to be rejected", bad)
		}
		if err := validateGitRefValue(bad, "ref"); err == nil {
			t.Fatalf("expected validateGitRefValue(%q) to fail", bad)
		}
	}

	afterBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("global config was written despite rejected pin values")
	}
}

// M4 regression: `-v` flag prints version and exits 0; usage includes `-v`.
func TestVersionShortFlagAndUsage(t *testing.T) {
	usageOut, err := captureStdout(t, func() error {
		printUsage()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(usageOut, "-v") {
		t.Fatalf("expected printUsage to mention -v, got:\n%s", usageOut)
	}

	bin := filepath.Join(t.TempDir(), "agstow-test-bin")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildCmd := exec.Command("go", "build",
		"-ldflags", "-X github.com/breinzhang/agstow/internal/cli.Version=v1.0.0-flagtest -X github.com/breinzhang/agstow/internal/cli.Commit=deadbeef -X github.com/breinzhang/agstow/internal/cli.BuildDate=2026-12-11",
		"-o", bin, "../..",
	)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	for _, flagArg := range []string{"-v", "--version", "version"} {
		out, err := exec.Command(bin, flagArg).CombinedOutput()
		if err != nil {
			t.Fatalf("agstow %s failed: %v\n%s", flagArg, err, out)
		}
		want := "agstow v1.0.0-flagtest (commit: deadbeef, built: 2026-12-11)\n"
		if string(out) != want {
			t.Fatalf("agstow %s = %q, want %q", flagArg, string(out), want)
		}
	}
}

// M5 regression: cmdApplyWithContext with explicit HomeDir + ProjectRoot +
// --config overlay must operate strictly under ctx.ProjectRoot and ctx.HomeDir
// with zero reads/writes against an unrelated process CWD or HOME env var.
func TestCmdApplyWithContextExternalOverlayRespectsCustomHomeAndProjectRoot(t *testing.T) {
	defaultHome := filepath.Join(t.TempDir(), "default-home")
	customHome := filepath.Join(t.TempDir(), "custom-home")
	otherCwd := filepath.Join(t.TempDir(), "other-cwd")
	projDir := filepath.Join(t.TempDir(), "target-proj")
	srcDir := filepath.Join(t.TempDir(), "custom-src")
	for _, d := range []string{defaultHome, customHome, otherCwd, projDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeRemoteTestFile(t, filepath.Join(srcDir, "skills", "core", "alpha", "SKILL.md"), "alpha\n")
	writeRemoteTestFile(t, filepath.Join(srcDir, "rules", "style.md"), "style\n")

	// Prepare customHome (~/.agstow/agstow.json and skill-groups.json) ONLY in customHome.
	customAgstow := filepath.Join(customHome, configDirName)
	if err := os.MkdirAll(customAgstow, 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeGlobalConfigFile(filepath.Join(customAgstow, configFileName), Config{
		SourceRoot: srcDir,
		TargetRoot: defaultTargetRoot,
	}); err != nil {
		t.Fatal(err)
	}
	writeRemoteTestFile(t, filepath.Join(customAgstow, skillGroupsFileName), `{"groups":{"team":{"skills":["core/alpha"]}}}`+"\n")

	// External read-only overlay referencing both the skillGroup in customHome and a direct rule.
	overlayPath := filepath.Join(t.TempDir(), "overlay.json")
	writeRemoteTestFile(t, overlayPath, `{"skillGroups":["team"],"links":{"rules":["style.md"]}}`+"\n")

	// Point HOME to defaultHome and CWD to otherCwd so any fallback would fail or pollute.
	setTestHome(t, defaultHome)

	withWorkingDir(t, otherCwd, func() {
		var outBuf, errBuf bytes.Buffer
		ctx := AppContext{
			HomeDir:     customHome,
			ProjectRoot: projDir,
			Stdout:      &outBuf,
			Stderr:      &errBuf,
		}
		if err := cmdApplyWithContext(ctx, []string{"--config", overlayPath}); err != nil {
			t.Fatalf("cmdApplyWithContext failed: %v (stdout=%q stderr=%q)", err, outBuf.String(), errBuf.String())
		}

		// Links must be created inside projDir/.claude.
		for _, rel := range []string{
			filepath.Join(".claude", "skills", "alpha"),
			filepath.Join(".claude", "rules", "style.md"),
		} {
			if _, err := os.Lstat(filepath.Join(projDir, rel)); err != nil {
				t.Fatalf("expected link %s in projDir: %v", rel, err)
			}
		}

		// Project lock & state must live inside customHome/.agstow/projects/.
		projStateDir, err := projectStateDirForHome(customHome, projDir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(projStateDir, configFileName)); err != nil {
			t.Fatalf("expected project state in customHome: %v", err)
		}

		// otherCwd and defaultHome must have ZERO pollution.
		if entries, err := os.ReadDir(otherCwd); err != nil || len(entries) != 0 {
			t.Fatalf("expected otherCwd untouched, got entries=%v err=%v", entries, err)
		}
		if entries, err := os.ReadDir(defaultHome); err != nil || len(entries) != 0 {
			t.Fatalf("expected defaultHome untouched, got entries=%v err=%v", entries, err)
		}

		// An overlay placed inside customHome/.agstow must be rejected even though HOME=defaultHome.
		badOverlay := filepath.Join(customAgstow, "bad-overlay.json")
		writeRemoteTestFile(t, badOverlay, `{"links":{"rules":["style.md"]}}`+"\n")
		if err := cmdApplyWithContext(ctx, []string{"--config", badOverlay}); err == nil {
			t.Fatal("expected overlay inside customHome/.agstow to be rejected")
		}
	})
}

// L1 regression: groupReferencesRemoteChanges recognizes all/*/. via isAllArg
// and normalizes Windows backslash selectors cross-platform.
func TestGroupReferencesRemoteChangesAllAndBackslash(t *testing.T) {
	changedRepos := map[string]struct{}{"acme": {}}
	changedExact := map[string]struct{}{"third-party/acme/alpha": {}}
	changedNames := map[string]struct{}{"alpha": {}}

	for _, sel := range []string{"*", "all", "ALL", ".", `third-party\acme\alpha`, `third-party\acme\*`, `third-party\acme`} {
		if !groupReferencesRemoteChanges([]string{sel}, changedRepos, changedExact, changedNames) {
			t.Fatalf("expected selector %q to match remote changes", sel)
		}
	}
	if groupReferencesRemoteChanges([]string{`third-party\other\beta`}, changedRepos, changedExact, changedNames) {
		t.Fatal("did not expect unrelated repo selector to match")
	}
}

// L2 regression: empty wildcard repo emits UNCHANGED on no-change resync, and
// resolveTargetRemoteRepos preserves deduplicated user input order.
func TestEmptyWildcardUnchangedAndResolveTargetOrder(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	// Input order preservation.
	repos := []ForeignSkillRepository{
		{Repo: "alpha", Repository: "https://example.com/a.git", Skills: []ForeignSkill{{Name: "a", Path: "a"}}},
		{Repo: "beta", Repository: "https://example.com/b.git", Skills: []ForeignSkill{{Name: "b", Path: "b"}}},
		{Repo: "gamma", Repository: "https://example.com/g.git", Skills: []ForeignSkill{{Name: "g", Path: "g"}}},
	}
	selected, _, err := resolveTargetRemoteRepos(repos, []string{"gamma", "alpha", "gamma"})
	if err != nil {
		t.Fatalf("resolveTargetRemoteRepos failed: %v", err)
	}
	if len(selected) != 2 || selected[0].Repo != "gamma" || selected[1].Repo != "alpha" {
		t.Fatalf("expected order [gamma alpha], got %#v", selected)
	}

	// Empty wildcard UNCHANGED on second sync.
	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}
	emptyWildRepo := filepath.Join(t.TempDir(), "empty-wild-repo")
	newRemoteSkillsTestRepo(t, emptyWildRepo, map[string]string{
		"packs/.keep": "no skills yet\n",
	})
	if err := cmdRemote([]string{"add", "emptywild", localGitURL(emptyWildRepo), "--path", "packs/*", "--sync"}); err != nil {
		t.Fatalf("initial sync failed: %v", err)
	}
	out, err := captureStdout(t, func() error {
		return cmdUpdate([]string{"remote-skills", "emptywild"})
	})
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if !strings.Contains(out, "UNCHANGED emptywild") {
		t.Fatalf("expected UNCHANGED for empty wildcard repo on no-change sync, got:\n%s", out)
	}
}

// Regression test: pinning a repository by tag (e.g. v1.0) or short SHA,
// synchronizing, and then running parameterless `remote pin <repo>` to lock the
// resolved 40-char commit SHA must keep `remote list` synced, `doctor` clean
// (exit 0), and `group add` / `link` working for both the pinned repo and other
// repositories.
func TestRemoteAutoPinAfterTagAndShortSHAPinStaysSynced(t *testing.T) {
	requireGit(t)

	for _, tc := range []struct {
		name     string
		firstPin func(v1SHA string) string
	}{
		{
			name:     "tag_v1.0_then_auto_pin",
			firstPin: func(string) string { return "v1.0" },
		},
		{
			name:     "short_sha_then_auto_pin",
			firstPin: func(v1SHA string) string { return v1SHA[:8] },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setTestHome(t, home)

			src := filepath.Join(t.TempDir(), "src")
			if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := cmdInit([]string{"--src", src}); err != nil {
				t.Fatal(err)
			}

			pinnedRepoDir := filepath.Join(t.TempDir(), "pinned-repo")
			newRemoteSkillsTestRepo(t, pinnedRepoDir, map[string]string{
				"skills/exact1/SKILL.md": "exact v1\n",
				"packs/w1/SKILL.md":      "wild v1\n",
				"empty/.keep":            "empty wildcard parent\n",
			})
			v1SHA := strings.TrimSpace(runTestGitOutput(t, pinnedRepoDir, "rev-parse", "HEAD"))
			runTestGit(t, pinnedRepoDir, "tag", "v1.0")

			// Advance default branch past v1.0 so the pin genuinely points to an older commit.
			writeRemoteTestFile(t, filepath.Join(pinnedRepoDir, "skills", "exact1", "SKILL.md"), "exact v2\n")
			runTestGit(t, pinnedRepoDir, "add", "-A")
			runTestGit(t, pinnedRepoDir, "commit", "-m", "v2")

			otherRepoDir := filepath.Join(t.TempDir(), "other-repo")
			newRemoteSkillsTestRepo(t, otherRepoDir, map[string]string{
				"skills/other1/SKILL.md": "other v1\n",
			})

			if err := cmdRemote([]string{"add", "other", localGitURL(otherRepoDir), "--path", "skills/other1", "--sync"}); err != nil {
				t.Fatalf("remote add other --sync failed: %v", err)
			}
			if err := cmdRemote([]string{"add", "pinned", localGitURL(pinnedRepoDir), "--path", "skills/exact1", "--path", "packs/*", "--path", "empty/*"}); err != nil {
				t.Fatalf("remote add pinned failed: %v", err)
			}

			initialPin := tc.firstPin(v1SHA)
			if err := cmdRemote([]string{"pin", "pinned", initialPin}); err != nil {
				t.Fatalf("remote pin pinned %s failed: %v", initialPin, err)
			}
			if err := cmdUpdate([]string{"remote-skills", "pinned"}); err != nil {
				t.Fatalf("update remote-skills pinned failed: %v", err)
			}

			lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
			lock, err := readRemoteSkillsLock(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			sawPinnedEntry := false
			for _, entry := range lock.Entries {
				if entry.Repo != "pinned" {
					continue
				}
				sawPinnedEntry = true
				if entry.Pin != initialPin || entry.Commit != v1SHA {
					t.Fatalf("unexpected lock entry after initial pin sync: %#v (want Pin=%q Commit=%q)", entry, initialPin, v1SHA)
				}
			}
			if !sawPinnedEntry {
				t.Fatalf("expected lock entries for repo pinned, got %#v", lock.Entries)
			}
			sawWildcard := 0
			for _, ws := range lock.WildcardSelectors {
				if ws.Repo != "pinned" {
					continue
				}
				sawWildcard++
				if ws.Pin != initialPin || ws.Commit != v1SHA {
					t.Fatalf("unexpected wildcard selector after initial pin sync: %#v (want Pin=%q Commit=%q)", ws, initialPin, v1SHA)
				}
			}
			if sawWildcard != 2 {
				t.Fatalf("expected 2 wildcard selectors for repo pinned, got %d (%#v)", sawWildcard, lock.WildcardSelectors)
			}

			// Now run parameterless `remote pin pinned` to promote the pin to the full 40-char SHA.
			pinOut, err := captureStdout(t, func() error {
				return cmdRemote([]string{"pin", "pinned"})
			})
			if err != nil {
				t.Fatalf("auto remote pin pinned failed: %v", err)
			}
			if strings.Contains(pinOut, "update remote-skills") {
				t.Fatalf("did not expect auto-pin at identical commit to request resync, got:\n%s", pinOut)
			}

			globalPath := filepath.Join(home, configDirName, configFileName)
			cfg, _, err := readConfigIfExists(globalPath)
			if err != nil {
				t.Fatal(err)
			}
			var pinnedCfg *ForeignSkillRepository
			for i := range cfg.ForeignSkills {
				if cfg.ForeignSkills[i].Repo == "pinned" {
					pinnedCfg = &cfg.ForeignSkills[i]
					break
				}
			}
			if pinnedCfg == nil || pinnedCfg.Pin != v1SHA {
				t.Fatalf("expected pinned repo config Pin=%q, got %#v", v1SHA, pinnedCfg)
			}

			listOut, err := captureStdout(t, func() error {
				return cmdRemote([]string{"list"})
			})
			if err != nil {
				t.Fatalf("remote list failed: %v", err)
			}
			if !strings.Contains(listOut, "pin="+v1SHA) || !strings.Contains(listOut, "status=synced") || strings.Contains(listOut, "out-of-sync") {
				t.Fatalf("expected pinned repo synced with full SHA in remote list, got:\n%s", listOut)
			}

			projDir := filepath.Join(t.TempDir(), "proj")
			if err := os.MkdirAll(projDir, 0755); err != nil {
				t.Fatal(err)
			}
			withWorkingDir(t, projDir, func() {
				docOut, docErr := captureStdout(t, func() error {
					return cmdDoctor([]string{"--json"})
				})
				if docErr != nil {
					t.Fatalf("doctor returned error after auto-pin from %s: %v\n%s", initialPin, docErr, docOut)
				}
				var report doctorReport
				if err := json.Unmarshal([]byte(docOut), &report); err != nil {
					t.Fatalf("parse doctor json: %v\n%s", err, docOut)
				}
				if report.hasError() {
					t.Fatalf("expected 0 doctor errors, got:\n%s", docOut)
				}

				if err := cmdGroup([]string{"add", "g-other", "third-party/other/other1"}); err != nil {
					t.Fatalf("group add for other repo failed: %v", err)
				}
				if err := cmdLink([]string{"skills", "third-party/other/other1"}); err != nil {
					t.Fatalf("link for other repo failed: %v", err)
				}
				if err := cmdGroup([]string{"add", "g-pinned", "third-party/pinned/exact1", "third-party/pinned/w1"}); err != nil {
					t.Fatalf("group add for pinned repo failed: %v", err)
				}
				if err := cmdLink([]string{"skills", "third-party/pinned/exact1", "third-party/pinned/w1"}); err != nil {
					t.Fatalf("link for pinned repo failed: %v", err)
				}
			})
		})
	}
}

// Regression test: unpinning a repository (`repoPin == ""`) while the lock
// still records a non-empty pin must continue to require resynchronization
// back to the tracking ref.
func TestRemoteUnpinRequiresResyncWhenLockHasPin(t *testing.T) {
	requireGit(t)

	const fullSHA = "0123456789abcdef0123456789abcdef01234567"
	const shortSHA = "01234567"

	// Unit checks on remoteLockPinMatches.
	if remoteLockPinMatches("v1.0", fullSHA, "") {
		t.Fatal("expected unpinned repoPin to reject lock entry with tag pin")
	}
	if remoteLockPinMatches(fullSHA, fullSHA, "") {
		t.Fatal("expected unpinned repoPin to reject lock entry with full SHA pin")
	}
	if !remoteLockPinMatches("", fullSHA, "") {
		t.Fatal("expected unpinned repoPin to match unpinned lock entry")
	}
	if !remoteLockPinMatches("v1.0", fullSHA, fullSHA) {
		t.Fatal("expected tag-pinned lock entry at fullSHA to match fullSHA repoPin")
	}
	if !remoteLockPinMatches(shortSHA, fullSHA, fullSHA) {
		t.Fatal("expected short-SHA-pinned lock entry at fullSHA to match fullSHA repoPin")
	}
	if remoteLockPinMatches("v1.0", fullSHA, "v2.0") {
		t.Fatal("expected tag-pinned lock entry at v1.0 not to match v2.0")
	}

	// Unit checks on currentWildcardSelectorInLock (including legacy locks without ws.Commit).
	legacyLock := RemoteSkillsLock{
		Version: remoteSkillsLockVersion,
		Entries: []RemoteSkillLockEntry{{
			Repo:           "acme",
			Name:           "w1",
			Repository:     "https://example.com/acme.git",
			Ref:            "main",
			Pin:            "v1.0",
			Path:           "packs/w1",
			ConfiguredPath: "packs/*",
			Commit:         fullSHA,
		}},
		WildcardSelectors: []RemoteWildcardSelectorLock{{
			Repo:       "acme",
			Repository: "https://example.com/acme.git",
			Ref:        "main",
			Pin:        "v1.0",
			Path:       "packs/*",
		}},
	}
	if currentWildcardSelectorInLock(legacyLock, ForeignSkillRepository{
		Repo: "acme", Repository: "https://example.com/acme.git", Ref: "main", Pin: "",
	}, "packs/*") {
		t.Fatal("expected unpinned repo not to match pinned wildcard selector in lock")
	}
	if !currentWildcardSelectorInLock(legacyLock, ForeignSkillRepository{
		Repo: "acme", Repository: "https://example.com/acme.git", Ref: "main", Pin: fullSHA,
	}, "packs/*") {
		t.Fatal("expected legacy pinned wildcard selector at fullSHA to match fullSHA repoPin")
	}

	// End-to-end check: pin to v1.0 -> sync -> unpin -> must be out-of-sync.
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "unpin-repo")
	newRemoteSkillsTestRepo(t, repoDir, map[string]string{
		"skills/exact1/SKILL.md": "v1\n",
		"packs/w1/SKILL.md":      "wild v1\n",
	})
	runTestGit(t, repoDir, "tag", "v1.0")

	if err := cmdRemote([]string{"add", "pinned", localGitURL(repoDir), "--path", "skills/exact1", "--path", "packs/*"}); err != nil {
		t.Fatalf("remote add failed: %v", err)
	}
	if err := cmdRemote([]string{"pin", "pinned", "v1.0"}); err != nil {
		t.Fatalf("remote pin failed: %v", err)
	}
	if err := cmdUpdate([]string{"remote-skills", "pinned"}); err != nil {
		t.Fatalf("update remote-skills failed: %v", err)
	}
	if err := cmdRemote([]string{"unpin", "pinned"}); err != nil {
		t.Fatalf("remote unpin failed: %v", err)
	}

	listOut, err := captureStdout(t, func() error {
		return cmdRemote([]string{"list"})
	})
	if err != nil {
		t.Fatalf("remote list failed: %v", err)
	}
	if !strings.Contains(listOut, "status=out-of-sync") || strings.Contains(listOut, "status=synced") {
		t.Fatalf("expected status=out-of-sync after unpinning a pinned lock, got:\n%s", listOut)
	}

	projDir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, projDir, func() {
		docOut, docErr := captureStdout(t, func() error {
			return cmdDoctor([]string{"--json"})
		})
		if docErr == nil {
			t.Fatalf("expected doctor error after unpin without resync, got ok:\n%s", docOut)
		}
		var report doctorReport
		if err := json.Unmarshal([]byte(docOut), &report); err != nil {
			t.Fatalf("parse doctor json: %v\n%s", err, docOut)
		}
		if !report.hasError() {
			t.Fatalf("expected doctor report to contain error after unpin, got:\n%s", docOut)
		}

		if err := cmdLink([]string{"skills", "third-party/pinned/exact1"}); err == nil || !strings.Contains(err.Error(), "update remote-skills") {
			t.Fatalf("expected link to require update remote-skills after unpin, got: %v", err)
		}
	})
}

// Regression test: when a repo with ref=main is pinned to v1.0 and synced,
// then unpinned with the same ref (`remote unpin <repo> --ref main`) without
// resynchronizing, parameterless `remote pin <repo>` must reject and perform
// zero writes (leaving Pin empty).
func TestRemoteAutoPinRejectsUnpinSameRefBeforeResync(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "unpin-same-ref-repo")
	newRemoteSkillsTestRepo(t, repoDir, map[string]string{
		"skills/exact1/SKILL.md": "v1\n",
		"packs/w1/SKILL.md":      "wild v1\n",
		"empty/.keep":            "empty wildcard parent\n",
	})
	runTestGit(t, repoDir, "branch", "-M", "main")
	runTestGit(t, repoDir, "tag", "v1.0")

	writeRemoteTestFile(t, filepath.Join(repoDir, "skills", "exact1", "SKILL.md"), "v2 on main\n")
	runTestGit(t, repoDir, "add", ".")
	runTestGit(t, repoDir, "commit", "-m", "advance main")

	if err := cmdRemote([]string{"add", "acme", localGitURL(repoDir), "--ref", "main", "--path", "skills/exact1", "--path", "packs/*"}); err != nil {
		t.Fatalf("remote add acme failed: %v", err)
	}
	if err := cmdRemote([]string{"add", "emptywild", localGitURL(repoDir), "--ref", "main", "--path", "empty/*"}); err != nil {
		t.Fatalf("remote add emptywild failed: %v", err)
	}
	for _, alias := range []string{"acme", "emptywild"} {
		if err := cmdRemote([]string{"pin", alias, "v1.0"}); err != nil {
			t.Fatalf("remote pin %s v1.0 failed: %v", alias, err)
		}
		if err := cmdUpdate([]string{"remote-skills", alias}); err != nil {
			t.Fatalf("update remote-skills %s failed: %v", alias, err)
		}
		if err := cmdRemote([]string{"unpin", alias, "--ref", "main"}); err != nil {
			t.Fatalf("remote unpin %s --ref main failed: %v", alias, err)
		}
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	beforeBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, alias := range []string{"acme", "emptywild"} {
		err = cmdRemote([]string{"pin", alias})
		if err == nil {
			t.Fatalf("expected auto remote pin %s to fail after unpin --ref main without resync", alias)
		}
		if !strings.Contains(err.Error(), "update remote-skills") {
			t.Fatalf("expected error for %s to mention `update remote-skills`, got: %v", alias, err)
		}
	}

	afterBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("global config was modified even though auto remote pin was rejected")
	}

	cfg, _, err := readConfigIfExists(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.ForeignSkills {
		if r.Ref != "main" || r.Pin != "" {
			t.Fatalf("expected repo %q to keep Ref=%q and empty Pin, got Ref=%q Pin=%q", r.Repo, "main", r.Ref, r.Pin)
		}
	}
}

// Regression test: when a repo is synced at v1.0 and then re-pinned to v2.0
// without resynchronizing, parameterless `remote pin <repo>` must reject and
// leave Pin as "v2.0" rather than reverting to the stale v1.0 commit.
func TestRemoteAutoPinRejectsUpdatedPinBeforeResync(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(src, "skills"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(t.TempDir(), "updated-pin-repo")
	newRemoteSkillsTestRepo(t, repoDir, map[string]string{
		"skills/exact1/SKILL.md": "v1\n",
		"packs/w1/SKILL.md":      "wild v1\n",
		"empty/.keep":            "empty wildcard parent\n",
	})
	runTestGit(t, repoDir, "branch", "-M", "main")
	runTestGit(t, repoDir, "tag", "v1.0")

	writeRemoteTestFile(t, filepath.Join(repoDir, "skills", "exact1", "SKILL.md"), "v2\n")
	runTestGit(t, repoDir, "add", ".")
	runTestGit(t, repoDir, "commit", "-m", "v2")
	runTestGit(t, repoDir, "tag", "v2.0")

	if err := cmdRemote([]string{"add", "acme", localGitURL(repoDir), "--ref", "main", "--path", "skills/exact1", "--path", "packs/*"}); err != nil {
		t.Fatalf("remote add acme failed: %v", err)
	}
	if err := cmdRemote([]string{"add", "emptywild", localGitURL(repoDir), "--ref", "main", "--path", "empty/*"}); err != nil {
		t.Fatalf("remote add emptywild failed: %v", err)
	}
	for _, alias := range []string{"acme", "emptywild"} {
		if err := cmdRemote([]string{"pin", alias, "v1.0"}); err != nil {
			t.Fatalf("remote pin %s v1.0 failed: %v", alias, err)
		}
		if err := cmdUpdate([]string{"remote-skills", alias}); err != nil {
			t.Fatalf("update remote-skills %s failed: %v", alias, err)
		}
		if err := cmdRemote([]string{"pin", alias, "v2.0"}); err != nil {
			t.Fatalf("remote pin %s v2.0 failed: %v", alias, err)
		}
	}

	globalPath := filepath.Join(home, configDirName, configFileName)
	beforeBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}

	for _, alias := range []string{"acme", "emptywild"} {
		err = cmdRemote([]string{"pin", alias})
		if err == nil {
			t.Fatalf("expected auto remote pin %s to fail when pin changed to v2.0 without resync", alias)
		}
		if !strings.Contains(err.Error(), "update remote-skills") {
			t.Fatalf("expected error for %s to mention `update remote-skills`, got: %v", alias, err)
		}
	}

	afterBytes, err := os.ReadFile(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatal("global config was modified even though auto remote pin was rejected")
	}

	cfg, _, err := readConfigIfExists(globalPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range cfg.ForeignSkills {
		if r.Pin != "v2.0" {
			t.Fatalf("expected repo %q to keep Pin=%q, got %q", r.Repo, "v2.0", r.Pin)
		}
	}
}
