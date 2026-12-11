package cli

// C1 regression: --git-exclude/--no-git-exclude are boolean switches. They
// must never sit in reorderFlags' valueFlags map, or the flag parser eats the
// following positional argument ("flag needs an argument") or reports a
// bogus missing-value error for the boolean itself.

import (
	"strings"
	"testing"
)

func TestCmdDoctorBooleanGitExcludeFlagsParse(t *testing.T) {
	setTestHome(t, t.TempDir())
	src := t.TempDir()
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: src})
	mkdirTestDir(t, t.TempDir())
	// Doctor in an unregistered CWD prints the warning note; what matters is
	// that flag parsing succeeds instead of failing on the boolean switch.
	out, err := captureStdout(t, func() error { return cmdDoctor([]string{"--git-exclude"}) })
	if err != nil && !strings.Contains(err.Error(), "flag needs an argument") {
		t.Fatalf("doctor --git-exclude: %v\n%s", err, out)
	}
	if strings.Contains(out, "flag needs an argument") {
		t.Fatalf("doctor --git-exclude misparsed as value flag:\n%s", out)
	}
	if _, err := captureStdout(t, func() error { return cmdDoctor([]string{"--fix", "--no-git-exclude"}) }); err != nil {
		t.Fatalf("doctor --fix --no-git-exclude: %v", err)
	}
}

func TestCmdSyncBooleanGitExcludeFlagParses(t *testing.T) {
	_, source, project := newAgentsFixture(t)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"local/alpha"}}),
	})
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source})
	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"--agent", "claude", "g1"}); err != nil {
			t.Fatalf("import g1: %v", err)
		}
		out, err := captureStdout(t, func() error { return cmdSync([]string{"g1", "--git-exclude"}) })
		if err != nil {
			t.Fatalf("sync g1 --git-exclude: %v\n%s", err, out)
		}
		out, err = captureStdout(t, func() error { return cmdSync([]string{"--git-exclude", "--dry-run", "g1"}) })
		if err != nil {
			t.Fatalf("sync --git-exclude --dry-run g1: %v\n%s", err, out)
		}
	})
}

func TestCmdUnimportBooleanNoGitExcludeFlagParses(t *testing.T) {
	_, source, project := newAgentsFixture(t)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"local/alpha"}}),
	})
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source})
	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"--agent", "claude", "g1"}); err != nil {
			t.Fatalf("import g1: %v", err)
		}
		if err := cmdApply([]string{}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		out, err := captureStdout(t, func() error { return cmdUnimport([]string{"--no-git-exclude", "--dry-run", "g1"}) })
		if err != nil {
			t.Fatalf("unimport --no-git-exclude --dry-run g1: %v\n%s", err, out)
		}
		if err := cmdUnimport([]string{"--agent", "claude", "g1"}); err != nil {
			t.Fatalf("real unimport: %v", err)
		}
	})
}
