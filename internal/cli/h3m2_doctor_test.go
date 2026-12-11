package cli

// H3 + M2 regressions:
//   H3 — a v1 project whose own .claude lock is healthy but whose locks/
//        directory carries an unclaimed .cursor orphan lock must report the
//        .claude links OK (no fake ERROR from the orphan's empty lock being
//        fed through the full declaration check) and mention the orphan
//        exactly once.
//   M2 — the main repo keeping gitExclude off must NOT flag the sibling
//        worktree's enabled union as drift: doctor reports git-exclude OK
//        in the main repo while the worktree's contributions stay live.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDoctorV1OrphanLockSingleReportNoFalseError(t *testing.T) {
	_, src, projectDir := doctorEnv(t)
	// Downgrade the project record to a legacy v1 state file bound to .claude.
	stateDir, err := projectStateDir(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	legacy := Config{
		ProjectRoot: projectDir,
		SourceRoot:  src,
		TargetRoot:  defaultTargetRoot,
		SkillGroups: []string{"dev"},
	}
	if err := writeConfigFile(filepath.Join(stateDir, configFileName), legacy); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}
	// An orphan lock for a target nothing claims anymore.
	writeTestLockFile(t, projectDir, filepath.Join(projectDir, ".cursor"), "skills", "ghost", filepath.Join(src, "skills", "beta"))

	restore := chdirForTest(t, projectDir)
	defer restore()
	report, out, err := doctorJSONTolerant(t)
	if err != nil {
		t.Fatalf("doctor must tolerate the orphan (no ERROR): %v\n%s", err, out)
	}
	if report.hasError() {
		t.Fatalf("healthy v1 project + orphan lock must not produce ERRORs:\n%s", out)
	}
	checks := doctorScopeChecks(report, "") // single-project scan: match the only reported project
	if doctorLevelCount(checks, doctorLevelOK) < 1 {
		t.Fatalf("expected OK checks for the declared .claude links:\n%s", out)
	}
	if report.hasError() {
		t.Fatalf("orphan lock must stay a WARN, never an ERROR:\n%s", out)
	}
	// The orphan surfaces exactly once, as an undeclared-residue WARN.
	orphanWarns := 0
	for _, c := range checks {
		if strings.Contains(c.Message, ".cursor") {
			orphanWarns++
		}
	}
	if orphanWarns != 1 {
		t.Fatalf("orphan .cursor lock must be reported exactly once, got %d:\n%+v\n%s", orphanWarns, checks, out)
	}
}

func TestDoctorGitExcludeOffKeepsSiblingEnabledUnionOK(t *testing.T) {
	requireGitT(t)
	if runtime.GOOS == "windows" {
		t.Skip("worktree path handling differs on local windows dev boxes")
	}
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	gitRun(t, repo, "commit", "--allow-empty", "-q", "-m", "init")

	mainProject := filepath.Join(repo, "main")
	mkdirTestDir(t, mainProject)
	_, source := newGitExcludeFixture(t, repo, mainProject)
	off := false
	on := true
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &off})

	// Main repo links with gitExclude OFF.
	withWorkingDir(t, mainProject, func() {
		if err := cmdInit([]string{"--src", source, "--no-git-exclude"}); err != nil {
			t.Fatalf("main init: %v", err)
		}
		if err := cmdLink([]string{"skills", "local/alpha"}); err != nil {
			t.Fatalf("main link: %v", err)
		}
	})

	// Sibling worktree links with gitExclude ON.
	wtParent := filepath.Join(t.TempDir(), "m2-wt-parent")
	mkdirTestDir(t, wtParent)
	worktree := filepath.Join(wtParent, "wt")
	gitRun(t, repo, "worktree", "add", "-q", worktree)
	wtProject := filepath.Join(worktree, "wt-proj")
	mkdirTestDir(t, wtProject)
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, GitExclude: &on})
	withWorkingDir(t, wtProject, func() {
		if err := cmdInit([]string{"--src", source, "--git-exclude"}); err != nil {
			t.Fatalf("wt init: %v", err)
		}
		if err := cmdLink([]string{"skills", "local/beta"}); err != nil {
			t.Fatalf("wt link: %v", err)
		}
	})

	excludePath := filepath.Join(repo, ".git", "info", "exclude")
	data, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("read shared exclude: %v", err)
	}
	if !strings.Contains(string(data), "/wt-proj/.claude/skills/beta") {
		t.Fatalf("sibling enabled union must stay in the shared block:\n%s", data)
	}

	// Doctor in the main repo (gitExclude=false): the sibling's legal
	// contributions are the EXPECTED content, so git-exclude reports OK.
	withWorkingDir(t, mainProject, func() {
		report, out, err := doctorJSONTolerant(t)
		if err != nil {
			t.Fatalf("doctor must succeed: %v\n%s", err, out)
		}
		checks := doctorScopeChecks(report, "") // single-project scan: match the only reported project
		for _, c := range checks {
			if c.Category == "git-exclude" && c.Level == doctorLevelWarn {
				t.Fatalf("main repo must not WARN about the sibling-enabled union: %+v\n%s", checks, out)
			}
		}
		foundOK := false
		for _, c := range checks {
			if c.Category == "git-exclude" && c.Level == doctorLevelOK {
				foundOK = true
			}
		}
		if !foundOK {
			t.Fatalf("expected a git-exclude OK check in the main repo: %+v\n%s", checks, out)
		}
	})
}
