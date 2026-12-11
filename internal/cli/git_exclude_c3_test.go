package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

// C3 end-to-end regression: main repo and a linked worktree share the
// commondir info/exclude. Each project links a DIFFERENT skill (alpha in
// main, beta in the worktree), both repositories report a fully empty
// `git status --porcelain`, and uninstalling the worktree's beta keeps the
// main repo's alpha in the shared exclude block.
func TestRealGitWorktreeDifferentLinksShareExcludeAndUnlinkKeepsSibling(t *testing.T) {
	requireGitT(t)
	if os.Getenv("CI") == "" && runtime.GOOS == "windows" {
		t.Skip("worktree path handling differs on local windows dev boxes")
	}
	main := filepath.Join(t.TempDir(), "main-repo")
	mkdirTestDir(t, main)
	gitInit(t, main)
	gitRun(t, main, "commit", "--allow-empty", "-q", "-m", "init")

	mainProject := filepath.Join(main, "project")
	mkdirTestDir(t, mainProject)
	home, source := newGitExcludeFixture(t, main, mainProject)
	_ = home
	// Enable gitExclude globally so cmdLink/cmdUnlink refresh info/exclude
	// through the real command path.
	on := true
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &on})
	withWorkingDir(t, mainProject, func() {
		if err := cmdLink([]string{"--src", source, "skills", "local/alpha"}); err != nil {
			t.Fatalf("main link alpha: %v", err)
		}
	})

	wtParent := filepath.Join(t.TempDir(), "wt-parent")
	mkdirTestDir(t, wtParent)
	worktree := filepath.Join(wtParent, "wt")
	gitRun(t, main, "worktree", "add", "-q", worktree)
	wtProject := filepath.Join(worktree, "project")
	mkdirTestDir(t, wtProject)
	withWorkingDir(t, wtProject, func() {
		if err := cmdLink([]string{"--src", source, "skills", "local/beta"}); err != nil {
			t.Fatalf("wt link beta: %v", err)
		}
	})

	exclude := filepath.Join(main, ".git", "info", "exclude")
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("read shared exclude: %v", err)
	}
	if !strings.Contains(string(data), "/project/.claude/skills/alpha") {
		t.Fatalf("shared exclude missing main alpha:\n%s", data)
	}
	if !strings.Contains(string(data), "/project/.claude/skills/beta") {
		t.Fatalf("shared exclude missing worktree beta:\n%s", data)
	}

	// Both repositories must be clean: nothing untracked leaks through.
	if out := gitRun(t, main, "status", "--porcelain"); out != "" {
		t.Fatalf("main repo status not clean:\n%s", out)
	}
	if out := gitRun(t, worktree, "status", "--porcelain"); out != "" {
		t.Fatalf("worktree status not clean:\n%s", out)
	}

	// Uninstall the worktree's beta: the union rebuild must keep the main
	// repo's alpha (a per-project strip would erase it here).
	withWorkingDir(t, wtProject, func() {
		if err := cmdUnlink([]string{"skills", "local/beta"}); err != nil {
			t.Fatalf("wt unlink beta: %v", err)
		}
	})
	data, err = os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("read shared exclude after unlink: %v", err)
	}
	if strings.Contains(string(data), "/project/.claude/skills/beta") {
		t.Fatalf("shared exclude still contains uninstalled beta:\n%s", data)
	}
	if !strings.Contains(string(data), "/project/.claude/skills/alpha") {
		t.Fatalf("shared exclude lost main alpha after wt unlink:\n%s", data)
	}
	if out := gitRun(t, main, "status", "--porcelain"); out != "" {
		t.Fatalf("main repo status not clean after wt unlink:\n%s", out)
	}
	if out := gitRun(t, worktree, "status", "--porcelain"); out != "" {
		t.Fatalf("worktree status not clean after unlink:\n%s", out)
	}
}

// Concurrent writes: N goroutines run the locked read-modify-write cycle
// (read current block, merge own line, rewrite) at once. Without the
// per-commonDir lock these cycles interleave and lose updates; with it the
// final block contains exactly the deduplicated union of all contributions.
func TestGitExcludeConcurrentRefreshKeepsUnion(t *testing.T) {
	requireGitT(t)
	setTestHome(t, t.TempDir())
	main := filepath.Join(t.TempDir(), "conc-repo")
	mkdirTestDir(t, main)
	gitInit(t, main)
	gitRun(t, main, "commit", "--allow-empty", "-q", "-m", "init")

	info, err := findGitInfo(main)
	if err != nil || info == nil {
		t.Fatalf("findGitInfo: %v", err)
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			skill := []string{"alpha", "beta", "gamma"}[i%3]
			line := "/.claude/skills/" + skill
			errs[i] = withGitExcludeLock(main, func() error {
				info, err := findGitInfo(main)
				if err != nil || info == nil {
					return err
				}
				// Read-modify-write under the exclusion lock: this is what
				// keeps concurrent refreshers from erasing each other.
				var current []string
				if lines, err := readGitExcludeBlock(info.ExcludePath); err == nil {
					current = lines
				}
				seen := map[string]bool{}
				var merged []string
				for _, l := range append(current, line) {
					if !seen[l] {
						seen[l] = true
						merged = append(merged, l)
					}
				}
				sort.Strings(merged)
				return rewriteGitExcludeBlock(info, merged)
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(main, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("read exclude: %v", err)
	}
	for _, skill := range []string{"alpha", "beta", "gamma"} {
		if !strings.Contains(string(data), "/.claude/skills/"+skill) {
			t.Fatalf("lost update: %s missing from final block:\n%s", skill, data)
		}
	}
	// No duplicates: each managed line appears exactly once.
	block := parseGitExcludeBlock(string(data))
	counts := map[string]int{}
	for _, line := range block {
		counts[line]++
	}
	for line, n := range counts {
		if n != 1 {
			t.Fatalf("duplicate line %q appears %d times", line, n)
		}
	}
}

// C2 regression: multi-target sibling refresh must never erase a sibling's
// non-first targets. The main repo links .claude/skills/alpha AND
// .cursor/rules/style.md (a v2 two-target project); the worktree links
// .claude/skills/beta. Every refresh of the shared info/exclude must keep
// all three lines, and both repositories must stay porcelain-clean.
func TestRealGitWorktreeMultiTargetEntriesSurviveSiblingRefresh(t *testing.T) {
	requireGitT(t)
	if os.Getenv("CI") == "" && runtime.GOOS == "windows" {
		t.Skip("worktree path handling differs on local windows dev boxes")
	}
	main := filepath.Join(t.TempDir(), "multi-repo")
	mkdirTestDir(t, main)
	gitInit(t, main)
	gitRun(t, main, "commit", "--allow-empty", "-q", "-m", "init")

	mainProject := filepath.Join(main, "project")
	mkdirTestDir(t, mainProject)
	_, source := newGitExcludeFixture(t, main, mainProject)
	writeTestFile(t, filepath.Join(source, "rules", "style.md"))
	on := true
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &on})
	withWorkingDir(t, mainProject, func() {
		if err := cmdLink([]string{"--agent", "claude", "skills", "local/alpha"}); err != nil {
			t.Fatalf("main link alpha: %v", err)
		}
		// Second target in the SAME project: the pre-fix collector only saw
		// the first view target, so this entry kept getting wiped by the
		// worktree's refresh.
		if err := cmdLink([]string{"--agent", "cursor", "rules", "style.md"}); err != nil {
			t.Fatalf("main link style -> .cursor: %v", err)
		}
	})

	wtParent := filepath.Join(t.TempDir(), "multi-wt-parent")
	mkdirTestDir(t, wtParent)
	worktree := filepath.Join(wtParent, "wt")
	gitRun(t, main, "worktree", "add", "-q", worktree)
	wtProject := filepath.Join(worktree, "project")
	mkdirTestDir(t, wtProject)
	withWorkingDir(t, wtProject, func() {
		if err := cmdLink([]string{"--agent", "claude", "skills", "local/beta"}); err != nil {
			t.Fatalf("wt link beta: %v", err)
		}
	})

	exclude := filepath.Join(main, ".git", "info", "exclude")
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("read shared exclude: %v", err)
	}
	for _, want := range []string{
		"/project/.claude/skills/alpha",
		"/project/.cursor/rules/style.md",
		"/project/.claude/skills/beta",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("shared exclude lost %s after sibling refresh:\n%s", want, data)
		}
	}
	if out := gitRun(t, main, "status", "--porcelain"); out != "" {
		t.Fatalf("main repo status not clean:\n%s", out)
	}
	if out := gitRun(t, worktree, "status", "--porcelain"); out != "" {
		t.Fatalf("worktree status not clean:\n%s", out)
	}

	// A third refresh round from the main project must stay idempotent and
	// keep the union (targets beyond the first never disappear).
	withWorkingDir(t, mainProject, func() {
		if err := cmdApply([]string{}); err != nil {
			t.Fatalf("main apply: %v", err)
		}
	})
	data, err = os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("re-read shared exclude: %v", err)
	}
	for _, want := range []string{
		"/project/.claude/skills/alpha",
		"/project/.cursor/rules/style.md",
		"/project/.claude/skills/beta",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("shared exclude lost %s after main apply:\n%s", want, data)
		}
	}
	if out := gitRun(t, main, "status", "--porcelain"); out != "" {
		t.Fatalf("main repo status not clean after apply:\n%s", out)
	}
	if out := gitRun(t, worktree, "status", "--porcelain"); out != "" {
		t.Fatalf("worktree status not clean after apply:\n%s", out)
	}
}

// M1-1 regression: with user rules BELOW the managed block, repeated refresh
// rounds must be byte-for-byte idempotent (no trailing blank line stacking).
func TestGitExcludeRefreshIdempotentWithTrailingUserRules(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	info, err := findGitInfo(repo)
	if err != nil || info == nil {
		t.Fatalf("findGitInfo: %v, %v", info, err)
	}
	if err := updateGitExclude(info, []string{"/.claude/skills/a"}); err != nil {
		t.Fatalf("seed block: %v", err)
	}
	// Add a user rule below the managed block, exactly as a user would.
	f, err := os.OpenFile(info.ExcludePath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("*.log\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	var prev []byte
	for i := 0; i < 3; i++ {
		if err := updateGitExclude(info, []string{"/.claude/skills/a"}); err != nil {
			t.Fatalf("refresh %d: %v", i+1, err)
		}
		data, err := os.ReadFile(info.ExcludePath)
		if err != nil {
			t.Fatal(err)
		}
		if prev != nil && string(data) != string(prev) {
			t.Fatalf("refresh %d changed bytes:\nprev=%q\ncurr=%q", i+1, prev, data)
		}
		prev = data
	}
	if !strings.HasSuffix(string(prev), "managed <<<\n\n*.log\n") {
		t.Fatalf("unexpected final layout:\n%q", prev)
	}
}

// M1-2 regression: a well-formed block followed by a SECOND dangling begin
// marker and user rules must be rejected (never silently swallowed), and the
// file must stay byte-identical.
func TestGitExcludeRejectsSecondUnclosedBegin(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo2")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	info, err := findGitInfo(repo)
	if err != nil || info == nil {
		t.Fatalf("findGitInfo: %v, %v", info, err)
	}
	original := "user1\n" + gitExcludeBegin + "\n/.claude/skills/a\n" + gitExcludeEnd + "\n" + gitExcludeBegin + "\n*.log\n"
	if err := os.WriteFile(info.ExcludePath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	err = updateGitExclude(info, []string{"/.claude/skills/a"})
	if err == nil || !strings.Contains(err.Error(), "unclosed") {
		t.Fatalf("second unclosed begin must be rejected, got %v", err)
	}
	data, readErr := os.ReadFile(info.ExcludePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != original {
		t.Fatalf("file mutated by rejected refresh:\n%q", data)
	}
}
