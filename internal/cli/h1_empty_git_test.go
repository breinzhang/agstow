package cli

// H1 regression: with gitExclude at its default (off), a project sitting in
// a directory whose .git is an empty directory (no HEAD — validateGitDirLayout
// reports "missing HEAD") must not block link/apply/unlink/import/unimport at
// all. --dry-run must be an absolute no-op that never even touches the disk.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newEmptyGitProjectFixture(t *testing.T) (string, string, string) {
	t.Helper()
	_, source, project := newAgentsFixture(t)
	// An empty .git directory: findGitInfo -> validateGitDirLayout fails with
	// a "missing HEAD" error before the H1 fix reordered the checks.
	mkdirTestDir(t, filepath.Join(project, ".git"))
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"local/alpha"}}),
	})
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source})
	return source, source, project
}

func TestLinkSucceedsWithEmptyGitDirAndDefaultOff(t *testing.T) {
	_, source, project := newEmptyGitProjectFixture(t)
	withWorkingDir(t, project, func() {
		out, err := captureStdout(t, func() error { return cmdLink([]string{"--src", source, "skills", "local/alpha"}) })
		if err != nil {
			t.Fatalf("link with empty .git must succeed (default gitExclude off): %v\n%s", err, out)
		}
		if strings.Contains(out, "missing HEAD") {
			t.Fatalf("link surfaced a git-layout error:\n%s", out)
		}
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "alpha", "SKILL.md"))
	})
}

func TestLinkDryRunSucceedsWithEmptyGitDirAndDefaultOff(t *testing.T) {
	_, source, project := newEmptyGitProjectFixture(t)
	withWorkingDir(t, project, func() {
		out, err := captureStdout(t, func() error { return cmdLink([]string{"--src", source, "--dry-run", "skills", "local/alpha"}) })
		if err != nil {
			t.Fatalf("link --dry-run with empty .git must succeed: %v\n%s", err, out)
		}
		// Absolute no-op: nothing materialized.
		if _, statErr := os.Stat(filepath.Join(project, ".claude")); !os.IsNotExist(statErr) {
			t.Fatalf("dry run materialized .claude: %v", statErr)
		}
	})
}
