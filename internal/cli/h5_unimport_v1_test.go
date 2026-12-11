package cli

// H5 regression: cmdUnimport's v1 branch must honor --agent/--target.
// Unimporting with a target that does NOT match the v1 record's bound target
// (.claude) must fail with "not imported for target" and leave .claude fully
// intact; the matching unimport must succeed and refresh info/exclude (the
// managed line disappears when gitExclude is enabled).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func v1UnimportFixture(t *testing.T) (string, string, string) {
	t.Helper()
	base := t.TempDir()
	home, source, project := filepath.Join(base, "home"), filepath.Join(base, "source"), filepath.Join(base, "project")
	setTestHome(t, home)
	writeTestFile(t, filepath.Join(source, "skills", "local", "one", "SKILL.md"))
	on := true
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{SourceRoot: source, GitExclude: &on})
	mkdirTestDir(t, project)
	gitInit(t, project)
	writeTestGroups(t, map[string][]string{"g1": {"local/one"}})
	return home, source, project
}

// v1UnimportProject turns the just-initialized v2 project into a legacy v1
// record bound to .claude (TargetRoot + flat Links/SkillGroups, no targets
// map, no schemaVersion), mirroring pre-v2 on-disk state.
func v1UnimportProject(t *testing.T, project, source string) {
	t.Helper()
	stateDir, err := projectStateDir(project)
	if err != nil {
		t.Fatalf("projectStateDir: %v", err)
	}
	statePath := filepath.Join(stateDir, configFileName)
	legacy := Config{
		ProjectRoot: project,
		SourceRoot:  source,
		TargetRoot:  defaultTargetRoot,
	}

	// A real v1 import records ONLY the subscription (skillGroups); the
	// links stay implied by the group, never duplicated as flat links.
	legacy.SkillGroups = []string{"g1"}
	if err := writeConfigFile(statePath, legacy); err != nil {
		t.Fatalf("writeConfigFile legacy: %v", err)
	}
}

// stripLockProvenance rewrites the target's lock entries without
// OwnerGroups/DirectOwner markers, simulating a pre-P2 v1 lock whose entries
// carry no ownership provenance (forces the legacy-fallback resolution in
// unimportGroupFromTarget).
func stripLockProvenance(t *testing.T, targetRoot string) {
	t.Helper()
	lock, err := readLock(targetRoot)
	if err != nil {
		t.Fatalf("readLock: %v", err)
	}
	for i := range lock.Entries {
		lock.Entries[i].OwnerGroups = nil
		lock.Entries[i].DirectOwner = false
	}
	if err := writeLock(targetRoot, lock); err != nil {
		t.Fatalf("writeLock: %v", err)
	}
}

func requireGitExcludeTest(t *testing.T) {
	t.Helper()
	requireGitT(t)
}

func TestUnimportV1MismatchedAgentRefusedAndClaudeIntact(t *testing.T) {
	requireGitExcludeTest(t)
	_, source, project := v1UnimportFixture(t)
	// v1 project bound to .claude with gitExclude enabled: init, import,
	// then downgrade the on-disk record to a legacy v1 state file.
	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", source, "--git-exclude"}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdImport([]string{"g1"}); err != nil {
			t.Fatalf("import g1: %v", err)
		}
		v1UnimportProject(t, project, source)
	})

	var runErr error
	withWorkingDir(t, project, func() {
		// v1 record binds .claude; asking for cursor must be refused.
		runErr = cmdUnimport([]string{"--agent", "cursor", "g1"})
	})
	if runErr == nil {
		t.Fatal("unimport --agent cursor on a v1 .claude project must fail")
	}
	if !strings.Contains(runErr.Error(), "not imported for target") && !strings.Contains(runErr.Error(), "does not match project's subscribed targetRoot") {
		t.Fatalf("expected not-imported-for-target error, got: %v", runErr)
	}
	// .claude must be fully intact.
	if _, err := os.Lstat(filepath.Join(project, ".claude", "skills", "one")); err != nil {
		t.Fatalf(".claude g1 link must survive refused unimport: %v", err)
	}
	exclude := filepath.Join(project, ".git", "info", "exclude")
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatalf("read exclude: %v", err)
	}
	if !strings.Contains(string(data), "/.claude/skills/one") {
		t.Fatalf("refused unimport must not touch info/exclude:\n%s", data)
	}
}

func TestUnimportV1MatchingAgentUnlinksAndCleansExclude(t *testing.T) {
	requireGitExcludeTest(t)
	_, source, project := v1UnimportFixture(t)
	withWorkingDir(t, project, func() {
		if err := cmdInit([]string{"--src", source, "--git-exclude"}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdImport([]string{"g1"}); err != nil {
			t.Fatalf("import g1: %v", err)
		}
		v1UnimportProject(t, project, source)
		// Pre-P2 v1 locks carry no ownership provenance: this drives the
		// legacy fallback (resolve the group against THIS target's view).
		stripLockProvenance(t, defaultTargetRoot)
		exclude := filepath.Join(project, ".git", "info", "exclude")
		data, err := os.ReadFile(exclude)
		if err != nil {
			t.Fatalf("read exclude: %v", err)
		}
		if !strings.Contains(string(data), "/.claude/skills/one") {
			t.Fatalf("exclude must carry the managed line after import:\n%s", data)
		}
		if err := cmdUnimport([]string{"--agent", "claude", "g1"}); err != nil {
			t.Fatalf("matching unimport: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(project, ".claude", "skills", "one")); !os.IsNotExist(err) {
			t.Fatalf("g1 link must be gone: %v", err)
		}
		data, err = os.ReadFile(exclude)
		if err != nil {
			t.Fatalf("re-read exclude: %v", err)
		}
		if strings.Contains(string(data), "/.claude/skills/one") {
			t.Fatalf("unimport must clear the managed exclude line:\n%s", data)
		}
	})
}
