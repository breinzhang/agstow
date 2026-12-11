package cli

// C3 regression: importGroupIntoTarget's conflict pre-check must build the
// per-target config (global baseline + configForViewTarget for THIS target),
// never the first-target projection carried by effectiveCfg. A v2 project
// that subscribed .agents to g1 (cat1/shared) must accept
// `import --agent claude g2` (cat2/shared) without a bogus target conflict
// against .agents' declarations.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImportSecondTargetOwnDeclarationsNoFirstTargetConflict(t *testing.T) {
	base := t.TempDir()
	home, source, project := filepath.Join(base, "home"), filepath.Join(base, "source"), filepath.Join(base, "project")
	setTestHome(t, home)
	// g1 lives under cat1/shared, g2 under cat2/shared — disjoint sources.
	writeTestFile(t, filepath.Join(source, "skills", "cat1", "shared", "SKILL.md"))
	writeTestFile(t, filepath.Join(source, "skills", "cat2", "shared", "SKILL.md"))
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{SourceRoot: source})
	writeTestGroups(t, map[string][]string{
		"g1": {"cat1/shared"},
		"g2": {"cat2/shared"},
	})
	mkdirTestDir(t, project)

	withWorkingDir(t, project, func() {
		// Subscribe .agents to g1 (v2 multi-target record after two imports).
		if err := cmdImport([]string{"--agent", "agents", "g1"}); err != nil {
			t.Fatalf("import g1 -> .agents: %v", err)
		}
		// Pre-fix this failed with a target conflict: the pre-check resolved
		// g2 against .agents' first-target projection (cat1/shared already
		// managed) instead of .claude's own (empty) declarations.
		if err := cmdImport([]string{"--agent", "claude", "g2"}); err != nil {
			t.Fatalf("import g2 -> .claude must not conflict with .agents g1: %v", err)
		}
	})

	for _, link := range []string{
		filepath.Join(project, ".claude", "skills", "shared"),
		filepath.Join(project, ".agents", "skills", "shared"),
	} {
		if _, err := os.Lstat(link); err != nil {
			t.Fatalf("expected managed link %s: %v", link, err)
		}
	}

	statePath, err := projectStateDir(project)
	if err != nil {
		t.Fatal(err)
	}
	view, viewErr := readProjectConfigView(filepath.Join(statePath, configFileName))
	if viewErr != nil {
		t.Fatalf("read project view: %v", viewErr)
	}
	if view.SchemaVersion < 2 {
		t.Fatal("expected schemaVersion >= 2 after two-target imports")
	}
	claudeGroups := []string(nil)
	for _, tgt := range view.Targets {
		if filepath.Clean(tgt.TargetRoot) == filepath.Clean(".claude") {
			claudeGroups = tgt.SkillGroups
		}
	}
	if len(claudeGroups) != 1 || claudeGroups[0] != "g2" {
		t.Fatalf(".claude must subscribe exactly [g2], got %v", claudeGroups)
	}
}
