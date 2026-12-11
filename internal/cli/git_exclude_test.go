package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// requireGitT skips git-dependent tests when the git binary is unavailable
// (remote_skills_test.go already declares the shared requireGit helper).
func requireGitT(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available; skipping real-git test")
	}
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "test")
}

func TestParseGitExcludeFlagsConflict(t *testing.T) {
	if _, err := parseGitExcludeFlags(true, true); err == nil {
		t.Fatal("both flags must conflict")
	} else if !strings.Contains(err.Error(), "cannot combine --git-exclude and --no-git-exclude") {
		t.Fatalf("conflict error = %v", err)
	}
	on, err := parseGitExcludeFlags(true, false)
	if err != nil || on == nil || !*on {
		t.Fatalf("include flag = %v, %v", on, err)
	}
	off, err := parseGitExcludeFlags(false, true)
	if err != nil || off == nil || *off {
		t.Fatalf("exclude flag = %v, %v", off, err)
	}
	none, err := parseGitExcludeFlags(false, false)
	if err != nil || none != nil {
		t.Fatalf("no flags = %v, %v", none, err)
	}
}

func TestEffectiveGitExcludeOverride(t *testing.T) {
	on := true
	off := false
	if !effectiveGitExclude(nil, true) || effectiveGitExclude(nil, false) {
		t.Fatal("global default must apply when no project override")
	}
	if !effectiveGitExclude(&on, false) || effectiveGitExclude(&off, true) {
		t.Fatal("project override must win over global default")
	}
}

func TestFindGitInfoOrdinaryRepo(t *testing.T) {
	requireGitT(t)
	root := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, root)
	gitInit(t, root)
	info, err := findGitInfo(root)
	if err != nil {
		t.Fatalf("findGitInfo: %v", err)
	}
	if info == nil {
		t.Fatal("ordinary repo must be detected")
	}
	if info.CommonDir != info.GitDir {
		t.Fatalf("ordinary repo commondir = %s, gitdir = %s", info.CommonDir, info.GitDir)
	}
	if !strings.HasSuffix(info.ExcludePath, filepath.Join(".git", "info", "exclude")) {
		t.Fatalf("exclude path = %s", info.ExcludePath)
	}
	// Subdirectory project resolves to the same repository root.
	info2, err := findGitInfo(filepath.Join(root, "deep", "nested"))
	if err != nil {
		t.Fatalf("findGitInfo subdir: %v", err)
	}
	if info2 == nil || info2.GitDir != info.GitDir {
		t.Fatalf("subdir info = %+v, want same gitdir %s", info2, info.GitDir)
	}
}

func TestFindGitInfoOutsideRepoIsSilent(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plain")
	mkdirTestDir(t, root)
	info, err := findGitInfo(root)
	if err != nil {
		t.Fatalf("non-git root must not error: %v", err)
	}
	if info != nil {
		t.Fatalf("non-git root must return nil info, got %+v", info)
	}
}

func TestFindGitInfoRejectsSymlinkedDotGit(t *testing.T) {
	target := filepath.Join(t.TempDir(), "real-git-dir")
	mkdirTestDir(t, target)
	linkRoot := filepath.Join(t.TempDir(), "link-root")
	mkdirTestDir(t, linkRoot)
	if err := os.Symlink(target, filepath.Join(linkRoot, ".git")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := findGitInfo(linkRoot); err == nil {
		t.Fatal("symlinked .git must be rejected")
	} else if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("error = %v", err)
	}
}

func TestUpdateGitExcludeBlockLifecycle(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	info, err := findGitInfo(repo)
	if err != nil || info == nil {
		t.Fatalf("findGitInfo: %v, %v", info, err)
	}
	// Modern git seeds info/exclude with comment lines. Remove it so the
	// "nothing managed -> nothing written" leaf behavior is observable.
	_ = os.Remove(info.ExcludePath)
	// Nothing managed: file must not appear at all.
	if err := updateGitExclude(info, nil); err != nil {
		t.Fatalf("empty update: %v", err)
	}
	if _, err := os.Stat(info.ExcludePath); !os.IsNotExist(err) {
		t.Fatalf("exclude file must not exist before managed paths appear: %v", err)
	}

	if err := updateGitExclude(info, []string{"/.claude/skills/my-skill", "/.claude/rules/memory.md", "/.agents/skills/my-skill"}); err != nil {
		t.Fatalf("add block: %v", err)
	}
	data, err := os.ReadFile(info.ExcludePath)
	if err != nil {
		t.Fatalf("read exclude: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, gitExcludeBegin) || !strings.Contains(content, gitExcludeEnd) {
		t.Fatalf("block markers missing:\n%s", content)
	}
	if !strings.Contains(content, "/.claude/skills/my-skill") || !strings.Contains(content, "/.claude/rules/memory.md") || !strings.Contains(content, "/.agents/skills/my-skill") {
		t.Fatalf("managed paths missing:\n%s", content)
	}
	// User content outside the block must survive round trips.
	if err := updateGitExclude(info, []string{"/.cursor/rules/keep.md"}); err != nil {
		t.Fatalf("second update: %v", err)
	}
	data, _ = os.ReadFile(info.ExcludePath)
	if strings.Contains(string(data), "/.claude/skills/my-skill") {
		t.Fatalf("stale managed path survived:\n%s", data)
	}
	if !strings.Contains(string(data), "/.cursor/rules/keep.md") {
		t.Fatalf("new managed path missing:\n%s", data)
	}
	// Removing everything drops the block but keeps the file + user lines.
	if err := updateGitExclude(info, nil); err != nil {
		t.Fatalf("drain block: %v", err)
	}
	data, _ = os.ReadFile(info.ExcludePath)
	if strings.Contains(string(data), gitExcludeBegin) {
		t.Fatalf("block survived removal:\n%s", data)
	}
}

func TestUpdateGitExcludeKeepsUserRulesAndWhitespace(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	info, err := findGitInfo(repo)
	if err != nil || info == nil {
		t.Fatalf("findGitInfo: %v, %v", info, err)
	}
	excludeDir := filepath.Dir(info.ExcludePath)
	if err := os.MkdirAll(excludeDir, 0o755); err != nil {
		t.Fatalf("mkdir info: %v", err)
	}
	userContent := "*.log\n.DS_Store\n\n"
	if err := os.WriteFile(info.ExcludePath, []byte(userContent), 0o644); err != nil {
		t.Fatalf("seed exclude: %v", err)
	}
	if err := updateGitExclude(info, []string{"/.claude/skills/a"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	data, _ := os.ReadFile(info.ExcludePath)
	content := string(data)
	if !strings.HasPrefix(content, "*.log\n.DS_Store\n") {
		t.Fatalf("user rules must stay at top:\n%s", content)
	}
	if !strings.Contains(content, "/.claude/skills/a") {
		t.Fatalf("managed block missing:\n%s", content)
	}
	// No duplicate blank line stacking across repeated updates.
	if err := updateGitExclude(info, []string{"/.claude/skills/a", "/.claude/skills/b"}); err != nil {
		t.Fatalf("update2: %v", err)
	}
	data, _ = os.ReadFile(info.ExcludePath)
	if strings.Contains(string(data), "\n\n\n") {
		t.Fatalf("blank line stacking:\n%s", data)
	}
}

func TestUpdateGitExcludeRejectsSymlinkedExclude(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	info, err := findGitInfo(repo)
	if err != nil || info == nil {
		t.Fatalf("findGitInfo: %v, %v", info, err)
	}
	sourceDir := filepath.Join(t.TempDir(), "outside")
	mkdirTestDir(t, sourceDir)
	outside := filepath.Join(sourceDir, "victim")
	if err := os.WriteFile(outside, []byte("keep\n"), 0o644); err != nil {
		t.Fatalf("seed victim: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(info.ExcludePath), 0o755); err != nil {
		t.Fatalf("mkdir info: %v", err)
	}
	_ = os.Remove(info.ExcludePath)
	if err := os.Symlink(outside, info.ExcludePath); err != nil {
		t.Fatalf("symlink exclude: %v", err)
	}
	if err := updateGitExclude(info, []string{"/.claude/skills/a"}); err == nil {
		t.Fatal("symlinked exclude must be refused")
	} else if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("error = %v", err)
	}
	// Victim untouched.
	data, _ := os.ReadFile(outside)
	if string(data) != "keep\n" {
		t.Fatalf("victim modified: %q", data)
	}
}

func TestGitExcludeManagedPathsForLockEntry(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	// Real lock entries always store absolute canonical targets; a target
	// under the repo root maps to a repo-root-relative exclude line.
	line, ok := gitExcludeManagedPathsForLockEntry(repo, filepath.Join(repo, ".claude"), filepath.Join(repo, ".claude", "skills", "my-skill"))
	if !ok || line != "/.claude/skills/my-skill" {
		t.Fatalf("absolute entry = %q, %v", line, ok)
	}
	// Absolute target inside the repo root.
	line, ok = gitExcludeManagedPathsForLockEntry(repo, ".claude", filepath.Join(repo, ".claude", "skills", "x"))
	if !ok || line != "/.claude/skills/x" {
		t.Fatalf("absolute entry = %q, %v", line, ok)
	}
	// Target outside the repo root is skipped.
	line, ok = gitExcludeManagedPathsForLockEntry(repo, ".claude", filepath.Join(t.TempDir(), "elsewhere", ".claude", "skills", "y"))
	if ok {
		t.Fatalf("outside-repo target must be skipped, got %q", line)
	}
	// Escaping relative target is skipped.
	if _, ok = gitExcludeManagedPathsForLockEntry(repo, "../esc", "../esc/skills/z"); ok {
		t.Fatal("escaping target must be skipped")
	}
}

// newGitExcludeFixture mirrors newAgentsFixture but anchors home/source
// OUTSIDE the repo when the project lives inside one (source must not be a
// sibling that git would see as untracked noise; it is placed under home).
func newGitExcludeFixture(t *testing.T, repo, project string) (home, source string) {
	t.Helper()
	home = t.TempDir()
	setTestHome(t, home)
	source = filepath.Join(home, "library", "src")
	mkdirTestDir(t, source)
	for _, skill := range []string{"alpha", "beta", "gamma"} {
		dir := filepath.Join(source, "skills", "local", skill)
		mkdirTestDir(t, dir)
		writeTestFile(t, filepath.Join(dir, "SKILL.md"))
	}
	return home, source
}

func TestExtractAndRenderGitExcludeBlock(t *testing.T) {
	content := "user1\n" + gitExcludeBegin + "\n/old\n" + gitExcludeEnd + "\nuser2"
	before, block, after, err := extractGitExcludeBlockLines(content)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(before) != 1 || before[0] != "user1" {
		t.Fatalf("before = %v", before)
	}
	if len(block) != 3 || block[0] != gitExcludeBegin || block[2] != gitExcludeEnd {
		t.Fatalf("block = %v", block)
	}
	if len(after) != 1 || after[0] != "user2" {
		t.Fatalf("after = %v", after)
	}
	rendered := renderGitExcludeContent(before, []string{gitExcludeBegin, "/new", gitExcludeEnd}, after)
	if !strings.Contains(rendered, "user1\n\n# >>> agstow managed (do not edit manually) >>>\n/new\n# <<< agstow managed <<<\n\nuser2") {
		t.Fatalf("rendered = %q", rendered)
	}
	if parseGitExcludeBlock(rendered) == nil || reflect.DeepEqual(parseGitExcludeBlock(rendered), []string{"/new"}) == false {
		t.Fatalf("parse round trip = %v", parseGitExcludeBlock(rendered))
	}
}

func TestExtractGitExcludeBlockRejectsUnclosedMarker(t *testing.T) {
	content := "user1\n" + gitExcludeBegin + "\n/old\nuser2"
	_, _, _, err := extractGitExcludeBlockLines(content)
	if err == nil {
		t.Fatalf("unclosed begin marker must be rejected")
	}
	if !strings.Contains(err.Error(), "unclosed") {
		t.Fatalf("err = %v", err)
	}
}

func TestSyncProjectGitExcludeDryRunWritesNothing(t *testing.T) {
	requireGitT(t)
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	project := filepath.Join(repo, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	home, source := newGitExcludeFixture(t, repo, project)
	_ = home
	_ = home
	withWorkingDir(t, project, func() {
		if err := cmdLink([]string{"--src", source, "skills", "local/alpha"}); err != nil {
			t.Fatalf("link: %v", err)
		}
	})
	on := true
	// git seeds info/exclude with comment boilerplate; remove it so the
	// dry-run assertion proves agstow created nothing.
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	if err := os.Remove(exclude); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove seeded exclude: %v", err)
	}
	if err := syncProjectGitExclude(project, []string{".claude"}, &on, false, true, nil); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if _, err := os.Stat(exclude); !os.IsNotExist(err) {
		t.Fatalf("dry run must not write info/exclude: %v", err)
	}
	if err := syncProjectGitExclude(project, []string{".claude"}, &on, false, false, nil); err != nil {
		t.Fatalf("real run: %v", err)
	}
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("exclude missing after real run: %v", err)
	}
	if !strings.Contains(string(data), "/.claude/skills/alpha") {
		t.Fatalf("managed path missing:\n%s", data)
	}
}

// TestRealGitWorktreeExcludeHidesLinksInBothWorktrees is the end-to-end P2
// acceptance test: a managed link inside a linked git worktree must be hidden
// from `git status --porcelain` in BOTH the worktree and the main checkout
// through the shared commondir/info/exclude.
func TestRealGitWorktreeExcludeHidesLinksInBothWorktrees(t *testing.T) {
	requireGitT(t)
	if os.Getenv("CI") == "" && runtime.GOOS == "windows" {
		t.Skip("worktree path handling differs on local windows dev boxes")
	}
	main := filepath.Join(t.TempDir(), "main-repo")
	mkdirTestDir(t, main)
	gitInit(t, main)
	gitRun(t, main, "commit", "--allow-empty", "-q", "-m", "init")

	mainProject := filepath.Join(main, "project")
	if err := os.MkdirAll(mainProject, 0o755); err != nil {
		t.Fatalf("mkdir main project: %v", err)
	}
	home, source := newGitExcludeFixture(t, main, mainProject)
	_ = home
	withWorkingDir(t, mainProject, func() {
		if err := cmdLink([]string{"--src", source, "skills", "local/alpha"}); err != nil {
			t.Fatalf("main link: %v", err)
		}
	})
	on := true
	if err := syncProjectGitExclude(mainProject, []string{".claude"}, &on, false, false, nil); err != nil {
		t.Fatalf("main exclude sync: %v", err)
	}

	wtParent := filepath.Join(t.TempDir(), "wt-parent")
	mkdirTestDir(t, wtParent)
	worktree := filepath.Join(wtParent, "wt")
	gitRun(t, main, "worktree", "add", "-q", worktree)
	wtProject := filepath.Join(worktree, "project")
	if err := os.MkdirAll(wtProject, 0o755); err != nil {
		t.Fatalf("mkdir wt project: %v", err)
	}
	withWorkingDir(t, wtProject, func() {
		if err := cmdLink([]string{"--src", source, "skills", "local/alpha"}); err != nil {
			t.Fatalf("wt link: %v", err)
		}
	})
	if err := syncProjectGitExclude(wtProject, []string{".claude"}, &on, false, false, nil); err != nil {
		t.Fatalf("wt exclude sync: %v", err)
	}

	// The worktree's exclude block must live in the SHARED common dir, so the
	// worktree-managed path appears in main repo's info/exclude too.
	data, err := os.ReadFile(filepath.Join(main, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("main exclude: %v", err)
	}
	if !strings.Contains(string(data), "/.claude/skills/alpha") {
		t.Fatalf("main exclude missing managed path:\n%s", data)
	}

	if out := gitRun(t, main, "status", "--porcelain"); out != "" {
		t.Fatalf("main repo status not clean:\n%s", out)
	}
	if out := gitRun(t, worktree, "status", "--porcelain"); out != "" {
		t.Fatalf("worktree status not clean:\n%s", out)
	}
}

func TestFindGitInfoWorktreeCommonDir(t *testing.T) {
	requireGitT(t)
	main := filepath.Join(t.TempDir(), "main-repo2")
	mkdirTestDir(t, main)
	gitInit(t, main)
	gitRun(t, main, "commit", "--allow-empty", "-q", "-m", "init")
	wtParent := filepath.Join(t.TempDir(), "wt-parent2")
	mkdirTestDir(t, wtParent)
	worktree := filepath.Join(wtParent, "wt")
	gitRun(t, main, "worktree", "add", "-q", worktree)

	info, err := findGitInfo(worktree)
	if err != nil {
		t.Fatalf("findGitInfo worktree: %v", err)
	}
	if info == nil {
		t.Fatal("worktree must be detected")
	}
	if sameCleanPath(info.CommonDir, info.GitDir) {
		t.Fatalf("worktree commondir must differ from gitdir: %+v", info)
	}
	if !strings.HasSuffix(info.CommonDir, filepath.FromSlash(".git")) {
		t.Fatalf("commondir = %s, want main repo .git", info.CommonDir)
	}
	if !strings.Contains(info.ExcludePath, filepath.Join("info", "exclude")) {
		t.Fatalf("exclude path = %s", info.ExcludePath)
	}
}

func TestApplyWritesGitExcludeWhenEnabled(t *testing.T) {
	requireGitT(t)
	repo := filepath.Join(t.TempDir(), "repo3")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	project := filepath.Join(repo, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	home, source := newGitExcludeFixture(t, repo, project)
	_ = home
	_ = home
	on := true
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &on})
	withWorkingDir(t, project, func() {
		if err := cmdLink([]string{"skills", "local/alpha"}); err != nil {
			t.Fatalf("link: %v", err)
		}
	})
	data, err := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("exclude not written: %v", err)
	}
	if !strings.Contains(string(data), "/proj/.claude/skills/alpha") {
		t.Fatalf("managed path missing:\n%s", data)
	}
	// Disabling removes the block again.
	off := false
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &off})
	withWorkingDir(t, project, func() {
		if err := cmdLink([]string{"--no-git-exclude", "skills", "local/beta"}); err != nil {
			t.Fatalf("link2: %v", err)
		}
	})
	data, err = os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("exclude removed: %v", err)
	}
	if strings.Contains(string(data), gitExcludeBegin) {
		t.Fatalf("block must be removed when disabled:\n%s", data)
	}
}

// Doctor must detect drift between the managed info/exclude block and the
// project's current links, and --fix must refresh only this project's share
// of the block (entries contributed by other projects stay untouched).
func TestDoctorGitExcludeDriftWarnsAndFixRefreshes(t *testing.T) {
	requireGitT(t)
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	project := filepath.Join(repo, "proj")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	home, source := newGitExcludeFixture(t, repo, project)
	_ = home
	on := true
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &on})
	withWorkingDir(t, project, func() {
		if err := cmdLink([]string{"skills", "local/alpha", "local/beta"}); err != nil {
			t.Fatalf("link: %v", err)
		}
	})
	excludePath := filepath.Join(repo, ".git", "info", "exclude")
	data, err := os.ReadFile(excludePath)
	if err != nil || !strings.Contains(string(data), "/proj/.claude/skills/alpha") {
		t.Fatalf("managed paths missing after link: %v\n%s", err, data)
	}
	// Introduce drift by removing one managed line.
	changed := strings.ReplaceAll(string(data), "/proj/.claude/skills/beta\n", "")
	if changed == string(data) {
		t.Fatalf("expected managed line to strip:\n%s", data)
	}
	if err := atomicWriteFile(excludePath, []byte(changed), 0o644); err != nil {
		t.Fatalf("drift write: %v", err)
	}

	withWorkingDir(t, project, func() {
		report, out, err := doctorJSONTolerant(t)
		_ = out
		if err != nil {
			t.Fatalf("doctor (WARN only) must not fail: %v", err)
		}
		checks := doctorScopeChecks(report, canonTestPath(t, project))
		found := false
		for _, c := range checks {
			if c.Category == "git-exclude" && c.Level == doctorLevelWarn {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected git-exclude drift WARN, got: %+v", checks)
		}
		// --fix repairs the drift.
		if err := cmdDoctor([]string{"--fix"}); err != nil {
			t.Fatalf("doctor --fix: %v", err)
		}
	})
	data, err = os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("exclude after fix: %v", err)
	}
	if !strings.Contains(string(data), "/proj/.claude/skills/beta") {
		t.Fatalf("fix did not restore managed line:\n%s", data)
	}
	if !strings.Contains(string(data), "/proj/.claude/skills/alpha") {
		t.Fatalf("fix dropped unrelated managed line:\n%s", data)
	}
}
