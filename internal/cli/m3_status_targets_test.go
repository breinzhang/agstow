package cli

// M3 regression: statusTargetRoots must follow global defaultTargets when a
// project has no configured targets and no explicit --agent/--target was
// passed, so `agstow status` in an unregistered directory does not fall back
// to .claude when the user's global default is e.g. .gemini.

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusTargetRootsFollowGlobalDefaultTargets(t *testing.T) {
	home, source, project := filepath.Join(t.TempDir(), "home"), filepath.Join(t.TempDir(), "src"), filepath.Join(t.TempDir(), "project")
	setTestHome(t, home)
	writeTestFile(t, filepath.Join(source, "rules", "hello.md"))
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot:     source,
		TargetRoot:     ".claude",
		DefaultTargets: []string{".gemini"},
	})
	mkdirTestDir(t, project)
	mkdirTestDir(t, project)

	withWorkingDir(t, project, func() {
		// No registered project state: statusTargetRoots falls back to the
		// global defaultTargets (.gemini), not .claude.
		got, err := statusTargetRoots(Options{}, Config{TargetRoot: ".claude"})
		if err != nil {
			t.Fatalf("statusTargetRoots: %v", err)
		}
		if strings.Join(got, "|") != ".gemini" {
			t.Fatalf("statusTargetRoots = %v, want [.gemini]", got)
		}
	})
}
