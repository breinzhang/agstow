package cli

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func groupFixture(t *testing.T) (string, string, string) {
	t.Helper()
	base := t.TempDir()
	home, source, project := filepath.Join(base, "home"), filepath.Join(base, "source"), filepath.Join(base, "project")
	setTestHome(t, home)
	for _, name := range []string{"one", "two", "shared", "pinned", "unused"} {
		writeTestFile(t, filepath.Join(source, "skills", "local", name, "SKILL.md"))
	}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{SourceRoot: source})
	mkdirTestDir(t, project)
	writeTestGroups(t, map[string][]string{"编程": {"local/one"}})
	return home, source, project
}

func writeTestGroups(t *testing.T, groups map[string][]string) {
	t.Helper()
	path, err := skillGroupsPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(skillGroupConfig{Groups: toAnyGroups(groups)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func toAnyGroups(groups map[string][]string) map[string]any {
	out := make(map[string]any, len(groups))
	for name, skills := range groups {
		out[name] = skills
	}
	return out
}

func runGroupCommand(t *testing.T, project string, command func([]string) error, args ...string) {
	t.Helper()
	withWorkingDir(t, project, func() {
		if err := command(args); err != nil {
			t.Fatal(err)
		}
	})
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected missing path %s; err=%v", path, err)
	}
}

func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	isLockFile := func(name string) bool {
		return name == skillGroupsStateLockFileName ||
			name == globalConfigStateLockFileName ||
			name == projectStateLockFileName
	}
	hasRealContent := func(dir string) bool {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		for _, e := range entries {
			if !isLockFile(e.Name()) {
				return true
			}
		}
		return false
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if isLockFile(entry.Name()) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Skip lock-only auto-created project state directories (e.g. ~/.agstow/projects/<id> containing only .state.lock).
			if filepath.Base(filepath.Dir(path)) == projectsDirName && !hasRealContent(path) {
				return filepath.SkipDir
			}
			if entry.Name() == projectsDirName {
				entries, _ := os.ReadDir(path)
				anyReal := false
				for _, e := range entries {
					if !e.IsDir() || hasRealContent(filepath.Join(path, e.Name())) {
						anyReal = true
						break
					}
				}
				if !anyReal {
					return filepath.SkipDir
				}
			}
			files[rel] = "dir"
		} else if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			files[rel] = "link:" + target
		} else {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[rel] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestInitCreatesEmptyAndPreservesSkillGroups(t *testing.T) {
	_, source, project := groupFixture(t)
	path, _ := skillGroupsPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	runGroupCommand(t, project, cmdInit, "--src", source)
	groups, err := readSkillGroups()
	if err != nil || len(groups) != 0 {
		t.Fatalf("initial groups=%v err=%v, want empty map", groups, err)
	}
	writeTestGroups(t, map[string][]string{"my-group": {"local/one"}})
	before, _ := os.ReadFile(path)
	runGroupCommand(t, project, cmdInit, "--src", source)
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("init overwrote existing group definitions")
	}
}

func TestImportTracksReferencesWithLocalAndRemoteSources(t *testing.T) {
	home, source, project := groupFixture(t)
	repositories := []ForeignSkillRepository{{Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "remote", Path: "remote"}}}}
	remote := filepath.Join(home, configDirName, "skills", "third-party", "catalog", "remote")
	writeTestFile(t, filepath.Join(remote, "SKILL.md"))
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{SourceRoot: source, ForeignSkills: repositories})
	writeTestGroups(t, map[string][]string{"编程": {"local/one", "third-party/catalog/remote", "local/one"}})
	for i := 0; i < 2; i++ {
		runGroupCommand(t, project, cmdImport, "编程")
	}
	stateDir, _ := projectStateDir(project)
	cfg, _, err := readConfigIfExists(filepath.Join(stateDir, configFileName))
	if err != nil {
		t.Fatal(err)
	}
	canonical, _ := canonicalAbsolutePath(project)
	if !reflect.DeepEqual(cfg.SkillGroups, []string{"编程"}) || len(cfg.Links) != 0 || cfg.ProjectRoot != canonical {
		t.Fatalf("unexpected managed config: %#v", cfg)
	}
	for name, want := range map[string]string{"one": filepath.Join(source, "skills", "local", "one"), "remote": remote} {
		target := filepath.Join(project, ".claude", "skills", name)
		got, err := os.Readlink(target)
		if err != nil || got != want {
			t.Fatalf("link %s=%q, err=%v; want %q", name, got, err, want)
		}
	}
	if got := treeSnapshot(t, project); len(got) != 5 {
		t.Fatalf("project must contain only two Skill symlinks and parents: %v", got)
	}
	withWorkingDir(t, project, func() {
		lock := readTestLock(t, filepath.Join(project, ".claude"))
		if len(lock.Entries) != 2 {
			t.Fatalf("duplicate ownership entries: %v", lock.Entries)
		}
	})
}

func TestGroupPrunePreservesOtherGroupsAndManualSelections(t *testing.T) {
	_, source, project := groupFixture(t)
	writeTestFile(t, filepath.Join(source, "agents", "reviewer.md"))
	writeTestGroups(t, map[string][]string{"编程": {"local/one", "local/shared", "local/pinned"}, "文案": {"local/shared"}})
	runGroupCommand(t, project, cmdImport, "编程")
	runGroupCommand(t, project, cmdImport, "文案")
	runGroupCommand(t, project, cmdLink, "skills", "local/pinned")
	runGroupCommand(t, project, cmdLink, "agents", "reviewer.md")
	writeTestGroups(t, map[string][]string{"编程": {"local/two"}, "文案": {"local/shared"}})
	runGroupCommand(t, project, cmdApply, "--prune")
	assertMissing(t, filepath.Join(project, ".claude", "skills", "one"))
	for _, name := range []string{"two", "shared", "pinned"} {
		assertPathExists(t, filepath.Join(project, ".claude", "skills", name))
	}
	assertPathExists(t, filepath.Join(project, ".claude", "agents", "reviewer.md"))
	assertPathExists(t, filepath.Join(source, "skills", "local", "one", "SKILL.md"))
	stateDir, _ := projectStateDir(project)
	cfg, _, _ := readConfigIfExists(filepath.Join(stateDir, configFileName))
	if !reflect.DeepEqual(cfg.Links["skills"], []string{"local/pinned"}) || len(cfg.SkillGroups) != 2 {
		t.Fatalf("group members leaked into manual links: %#v", cfg)
	}
}

func TestEmptyGroupPrunesWithoutFallingBackToAll(t *testing.T) {
	_, source, project := groupFixture(t)
	runGroupCommand(t, project, cmdImport, "编程")
	writeTestGroups(t, map[string][]string{"编程": {}})
	runGroupCommand(t, project, cmdApply, "--prune")
	entries, err := os.ReadDir(filepath.Join(project, ".claude", "skills"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty group linked unexpected skills: %v, %v", entries, err)
	}
	assertPathExists(t, filepath.Join(source, "skills", "local", "one", "SKILL.md"))
}

func TestGroupDryRunsNeverWrite(t *testing.T) {
	home, _, project := groupFixture(t)
	base := filepath.Dir(home)
	before := treeSnapshot(t, base)
	runGroupCommand(t, project, cmdImport, "--dry-run", "编程")
	if !reflect.DeepEqual(before, treeSnapshot(t, base)) {
		t.Fatal("import dry-run wrote files")
	}
	runGroupCommand(t, project, cmdImport, "编程")
	writeTestGroups(t, map[string][]string{"编程": {"local/two"}})
	before = treeSnapshot(t, base)
	runGroupCommand(t, project, cmdApply, "--dry-run", "--prune")
	runGroupCommand(t, base, cmdSync, "--dry-run", "编程")
	if !reflect.DeepEqual(before, treeSnapshot(t, base)) {
		t.Fatal("apply or sync dry-run wrote files")
	}
}

func TestInvalidGroupChangesHaveNoSideEffects(t *testing.T) {
	cases := map[string]string{
		"deleted":       `{"groups":{}}`,
		"malformed":     `{"groups":`,
		"null":          `{"groups":{"编程":null}}`,
		"duplicate":     `{"groups":{"编程":["local/one"],"编程":[]}}`,
		"duplicate top": `{"groups":{"编程":[]},"groups":{"编程":[]}}`,
		"typo":          `{"group":{"编程":[]}}`,
		"trailing":      `{"groups":{"编程":[]}} {}`,
		"null entry":    `{"groups":{"编程":[null]}}`,
		"missing skill": `{"groups":{"编程":["local/missing"]}}`,
		"escape":        `{"groups":{"编程":["../outside"]}}`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			home, _, project := groupFixture(t)
			runGroupCommand(t, project, cmdImport, "编程")
			path, _ := skillGroupsPath()
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			before := treeSnapshot(t, filepath.Dir(home))
			withWorkingDir(t, project, func() {
				if err := cmdApply([]string{"--prune"}); err == nil {
					t.Fatal("apply accepted invalid group changes")
				}
				if err := cmdSync([]string{"编程"}); err == nil {
					t.Fatal("sync accepted invalid group changes")
				}
			})
			if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
				t.Fatal("invalid group changes wrote files")
			}
		})
	}
}

func TestImportConflictsFailBeforeAnyWrites(t *testing.T) {
	for _, conflict := range []string{"duplicate source", "existing file", "other group", "manual selection", "ambiguous name"} {
		t.Run(conflict, func(t *testing.T) {
			home, source, project := groupFixture(t)
			writeTestFile(t, filepath.Join(source, "skills", "other", "one", "SKILL.md"))
			groups := map[string][]string{"编程": {"local/one", "local/two"}}
			switch conflict {
			case "duplicate source":
				groups["编程"] = append(groups["编程"], "other/one")
			case "existing file":
				writeTestFile(t, filepath.Join(project, ".claude", "skills", "two"))
			case "other group":
				writeTestGroups(t, map[string][]string{"设计": {"other/one"}})
				runGroupCommand(t, project, cmdImport, "设计")
				groups["设计"] = []string{"other/one"}
			case "manual selection":
				runGroupCommand(t, project, cmdLink, "skills", "other/one")
			case "ambiguous name":
				groups["编程"] = []string{"one"}
			}
			writeTestGroups(t, groups)
			before := treeSnapshot(t, filepath.Dir(home))
			withWorkingDir(t, project, func() {
				if err := cmdImport([]string{"--force", "编程"}); err == nil {
					t.Fatal("import accepted conflict")
				}
			})
			if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
				t.Fatal("failed import changed files")
			}
		})
	}
}

func TestPruneRefusesReplacedLinksBeforeAddingOrRemovingAnything(t *testing.T) {
	for _, replacement := range []string{"symlink", "file", "directory", "hardlink"} {
		t.Run(replacement, func(t *testing.T) {
			home, source, project := groupFixture(t)
			runGroupCommand(t, project, cmdImport, "编程")
			target := filepath.Join(project, ".claude", "skills", "one")
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			switch replacement {
			case "symlink":
				if err := os.Symlink(filepath.Join(source, "skills", "local", "unused"), target); err != nil {
					t.Fatal(err)
				}
			case "file":
				writeTestFile(t, target)
			case "directory":
				mkdirTestDir(t, target)
			case "hardlink":
				if err := os.Link(filepath.Join(source, "skills", "local", "one", "SKILL.md"), target); err != nil {
					t.Fatal(err)
				}
			}
			writeTestGroups(t, map[string][]string{"编程": {"local/two"}})
			before := treeSnapshot(t, filepath.Dir(home))
			withWorkingDir(t, project, func() {
				err := cmdApply([]string{"--prune"})
				if err == nil || !strings.Contains(err.Error(), "refusing to remove") {
					t.Fatalf("prune error=%v", err)
				}
			})
			if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
				t.Fatal("prune changed files despite replaced target")
			}
		})
	}
}

func TestSyncSelectsRegisteredProjectsAndContinuesPastFailures(t *testing.T) {
	home, _, first := groupFixture(t)
	base := filepath.Dir(home)
	projects := []string{first, filepath.Join(base, "second"), filepath.Join(base, "broken"), filepath.Join(base, "missing"), filepath.Join(base, "unrelated")}
	writeTestGroups(t, map[string][]string{"编程": {"local/one"}, "文案": {"local/shared"}})
	for i, project := range projects {
		mkdirTestDir(t, project)
		group := "编程"
		if i == 4 {
			group = "文案"
		}
		runGroupCommand(t, project, cmdImport, group)
	}
	if err := os.RemoveAll(projects[3]); err != nil {
		t.Fatal(err)
	}
	brokenTarget := filepath.Join(projects[2], ".claude", "skills", "one")
	if err := os.Remove(brokenTarget); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, brokenTarget)
	writeTestGroups(t, map[string][]string{"编程": {"local/two"}, "文案": {"local/shared"}})
	beforeOther := treeSnapshot(t, projects[4])
	beforeBroken := treeSnapshot(t, projects[2])
	withWorkingDir(t, base, func() {
		beforeCwd, _ := os.Getwd()
		if err := cmdSync([]string{"编程"}); err == nil || !strings.Contains(err.Error(), "1 project") {
			t.Fatalf("expected exactly one failed project, got %v", err)
		}
		afterCwd, _ := os.Getwd()
		if beforeCwd != afterCwd {
			t.Fatal("sync did not restore cwd")
		}
	})
	for _, project := range projects[:2] {
		assertMissing(t, filepath.Join(project, ".claude", "skills", "one"))
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "two"))
	}
	if !reflect.DeepEqual(beforeOther, treeSnapshot(t, projects[4])) || !reflect.DeepEqual(beforeBroken, treeSnapshot(t, projects[2])) {
		t.Fatal("sync changed unrelated or failed project")
	}
	assertMissing(t, projects[3])
}

func TestImportOptionsPersistForBatchSyncAndPreserveExplicitConfig(t *testing.T) {
	home, source, project := groupFixture(t)
	explicit := filepath.Join(filepath.Dir(home), "explicit.json")
	writeTestConfig(t, explicit, Config{SourceRoot: source})
	before, _ := os.ReadFile(explicit)
	runGroupCommand(t, project, cmdImport, "--config", explicit, "--target", "nested/.agents", "编程")
	writeTestGroups(t, map[string][]string{"编程": {"local/two"}})
	runGroupCommand(t, filepath.Dir(home), cmdSync, "编程")
	assertMissing(t, filepath.Join(project, "nested", ".agents", "skills", "one"))
	assertPathExists(t, filepath.Join(project, "nested", ".agents", "skills", "two"))
	assertMissing(t, filepath.Join(project, ".claude"))
	after, _ := os.ReadFile(explicit)
	if string(before) != string(after) {
		t.Fatal("import modified explicit config")
	}
}

func TestSyncRejectsMismatchedProjectIdentity(t *testing.T) {
	home, _, project := groupFixture(t)
	runGroupCommand(t, project, cmdImport, "编程")
	other := filepath.Join(filepath.Dir(home), "other")
	mkdirTestDir(t, other)
	stateDir, _ := projectStateDir(project)
	statePath := filepath.Join(stateDir, configFileName)
	cfg, _, _ := readConfigIfExists(statePath)
	cfg.ProjectRoot = other
	writeTestConfig(t, statePath, cfg)
	before := treeSnapshot(t, filepath.Dir(home))
	withWorkingDir(t, other, func() {
		if err := cmdSync([]string{"编程"}); err == nil {
			t.Fatal("sync accepted a mismatched project identity")
		}
	})
	if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
		t.Fatal("sync changed files despite invalid identity")
	}
}

func TestImportRelativeSourceProducesWorkingLinksAndSyncIgnoresCallerConfig(t *testing.T) {
	home, source, project := groupFixture(t)
	runGroupCommand(t, project, cmdImport, "--src", "../source", "编程")
	info, err := os.Stat(filepath.Join(project, ".claude", "skills", "one", "SKILL.md"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("relative source produced broken Skill link: %v", err)
	}
	caller := filepath.Join(filepath.Dir(home), "caller")
	mkdirTestDir(t, caller)
	callerState, _ := projectStateDir(caller)
	writeTestConfig(t, filepath.Join(callerState, configFileName), Config{SourceRoot: "/nonexistent", Proxy: "invalid://proxy"})
	writeTestGroups(t, map[string][]string{"编程": {"local/two"}})
	for _, key := range proxyEnvironmentVariables {
		t.Setenv(key, "http://caller-proxy:8080")
	}
	runGroupCommand(t, caller, cmdSync, "编程")
	for _, key := range proxyEnvironmentVariables {
		if got := os.Getenv(key); got != "http://caller-proxy:8080" {
			t.Fatalf("sync changed caller's %s=%q", key, got)
		}
	}
	assertPathExists(t, filepath.Join(project, ".claude", "skills", "two", "SKILL.md"))
	assertPathExists(t, filepath.Join(source, "skills", "local", "one", "SKILL.md"))
}

func TestImportRemoteOnlyAndStaleCacheValidation(t *testing.T) {
	home, _, project := groupFixture(t)
	repositories := []ForeignSkillRepository{{Repo: "catalog", Repository: "unused", Skills: []ForeignSkill{{Name: "remote", Path: "remote"}}}}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{ForeignSkills: repositories})
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "catalog", "remote", "SKILL.md"))
	writeTestGroups(t, map[string][]string{"编程": {"third-party/catalog/remote"}})
	before := treeSnapshot(t, filepath.Dir(home))
	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"编程"}); err == nil || !strings.Contains(err.Error(), "update remote-skills") {
			t.Fatalf("stale remote import error=%v", err)
		}
	})
	if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
		t.Fatal("stale remote import changed files")
	}
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries(repositories))
	runGroupCommand(t, project, cmdImport, "编程")
	writeTestGroups(t, map[string][]string{"编程": {}})
	runGroupCommand(t, filepath.Dir(home), cmdSync, "编程")
	assertMissing(t, filepath.Join(project, ".claude", "skills", "remote"))
}

func TestImportRejectsEmptyUnknownAndMissingGroupFile(t *testing.T) {
	home, _, project := groupFixture(t)
	writeTestGroups(t, map[string][]string{"办公": {}})
	before := treeSnapshot(t, filepath.Dir(home))
	withWorkingDir(t, project, func() {
		for _, name := range []string{"办公", "unknown"} {
			if err := cmdImport([]string{name}); err == nil {
				t.Fatalf("import accepted %q", name)
			}
		}
	})
	if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
		t.Fatal("invalid import changed files")
	}
	path, _ := skillGroupsPath()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"办公"}); err == nil || !strings.Contains(err.Error(), skillGroupsFileName) {
			t.Fatalf("missing file error=%v", err)
		}
	})
}

func TestImportForceOnlyReplacesConflictingSymlink(t *testing.T) {
	_, source, project := groupFixture(t)
	target := filepath.Join(project, ".claude", "skills", "one")
	mkdirTestDir(t, filepath.Dir(target))
	if err := os.Symlink(filepath.Join(source, "skills", "local", "unused"), target); err != nil {
		t.Fatal(err)
	}
	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"编程"}); err == nil {
			t.Fatal("import replaced symlink without --force")
		}
	})
	runGroupCommand(t, project, cmdImport, "--force", "编程")
	got, err := os.Readlink(target)
	if err != nil || got != filepath.Join(source, "skills", "local", "one") {
		t.Fatalf("forced link=%q err=%v", got, err)
	}
}

func TestCmdGroupCRUDAndDeleteProtection(t *testing.T) {
	_, _, project := groupFixture(t)
	writeTestGroups(t, map[string][]string{})

	// Empty list succeeds.
	if err := cmdGroup([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	// Create empty group.
	if err := cmdGroup([]string{"add", "dev"}); err != nil {
		t.Fatal(err)
	}
	groups, err := readSkillGroups()
	if err != nil || !reflect.DeepEqual(groups["dev"], []string{}) {
		t.Fatalf("expected empty dev group, got %#v err=%v", groups, err)
	}
	// Reject invalid selector format.
	if err := cmdGroup([]string{"add", "dev", "../escape"}); err == nil {
		t.Fatal("expected error for escaping selector")
	}
	// Reject missing skill without --no-validate.
	if err := cmdGroup([]string{"add", "dev", "local/nonexistent"}); err == nil {
		t.Fatal("expected validation error for missing skill")
	}
	// Accept missing skill with --no-validate placed after <group>.
	if err := cmdGroup([]string{"add", "future", "local/planned", "--no-validate"}); err != nil {
		t.Fatal(err)
	}
	// Add validated selectors and deduplicate preserving order.
	if err := cmdGroup([]string{"add", "dev", "local/one", "local/two", "local/one"}); err != nil {
		t.Fatal(err)
	}
	groups, err = readSkillGroups()
	if err != nil || !reflect.DeepEqual(groups["dev"], []string{"local/one", "local/two"}) {
		t.Fatalf("dev group = %#v, want [local/one local/two]", groups["dev"])
	}

	// Import into project, then test show and delete protection.
	runGroupCommand(t, project, cmdImport, "dev")
	if err := cmdGroup([]string{"show", "dev"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdGroup([]string{"ls"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdGroup([]string{"delete", "dev"}); err == nil || !strings.Contains(err.Error(), "unimport") {
		t.Fatalf("expected delete refusal for subscribed group, got %v", err)
	}

	// Remove selector; error if any listed selector is absent.
	if err := cmdGroup([]string{"remove", "dev", "local/missing"}); err == nil {
		t.Fatal("expected error removing missing selector")
	}
	if err := cmdGroup([]string{"rm", "dev", "local/two"}); err != nil {
		t.Fatal(err)
	}
	groups, err = readSkillGroups()
	if err != nil || !reflect.DeepEqual(groups["dev"], []string{"local/one"}) {
		t.Fatalf("dev group after rm = %#v", groups["dev"])
	}

	// Delete unsubscribed group succeeds.
	if err := cmdGroup([]string{"del", "future"}); err != nil {
		t.Fatal(err)
	}
	// Unimport dev from project, then delete succeeds.
	runGroupCommand(t, project, cmdUnimport, "dev")
	if err := cmdGroup([]string{"delete", "dev"}); err != nil {
		t.Fatal(err)
	}
	groups, err = readSkillGroups()
	if err != nil || len(groups) != 0 {
		t.Fatalf("expected all groups deleted, got %#v", groups)
	}
}

func TestCmdUnimportPreservesSharedAndExplicitAndPreflights(t *testing.T) {
	home, _, project := groupFixture(t)
	writeTestGroups(t, map[string][]string{
		"dev":  {"local/one", "local/shared", "local/pinned"},
		"docs": {"local/shared"},
	})
	runGroupCommand(t, project, cmdImport, "dev")
	runGroupCommand(t, project, cmdImport, "docs")
	runGroupCommand(t, project, cmdLink, "skills", "local/pinned")

	// Reject unimporting an unsubscribed group, listing currently imported groups.
	withWorkingDir(t, project, func() {
		err := cmdUnimport([]string{"unknown"})
		if err == nil || !strings.Contains(err.Error(), "dev") || !strings.Contains(err.Error(), "docs") {
			t.Fatalf("unimport unknown error = %v, want list of imported groups", err)
		}
	})

	// Dry-run with flag AFTER positional changes nothing.
	before := treeSnapshot(t, filepath.Dir(home))
	runGroupCommand(t, project, cmdUnimport, "dev", "--dry-run")
	if !reflect.DeepEqual(before, treeSnapshot(t, filepath.Dir(home))) {
		t.Fatal("unimport --dry-run modified files")
	}

	// Preflight refuses replaced target before changing anything.
	targetOne := filepath.Join(project, ".claude", "skills", "one")
	if err := os.Remove(targetOne); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, targetOne)
	beforeReplaced := treeSnapshot(t, filepath.Dir(home))
	withWorkingDir(t, project, func() {
		if err := cmdUnimport([]string{"dev"}); err == nil || !strings.Contains(err.Error(), "refusing to remove") {
			t.Fatalf("expected preflight refusal on replaced target, got %v", err)
		}
	})
	if !reflect.DeepEqual(beforeReplaced, treeSnapshot(t, filepath.Dir(home))) {
		t.Fatal("failed unimport modified files")
	}

	// Restore symlink via --force import, then unimport dev cleanly.
	if err := os.Remove(targetOne); err != nil {
		t.Fatal(err)
	}
	runGroupCommand(t, project, cmdApply)
	runGroupCommand(t, project, cmdUnimport, "dev")
	assertMissing(t, targetOne)
	assertPathExists(t, filepath.Join(project, ".claude", "skills", "shared"))
	assertPathExists(t, filepath.Join(project, ".claude", "skills", "pinned"))

	// Unimport remaining group docs; pinned stays because it's explicit.
	runGroupCommand(t, project, cmdUnimport, "--target", ".claude", "docs")
	assertMissing(t, filepath.Join(project, ".claude", "skills", "shared"))
	assertPathExists(t, filepath.Join(project, ".claude", "skills", "pinned"))

	// Verify removing last explicit link then unimporting when empty never falls back to all.
	stateDir, _ := projectStateDir(project)
	cfg, _, err := readConfigIfExists(filepath.Join(stateDir, configFileName))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SkillGroups) != 0 {
		t.Fatalf("expected no skillGroups remaining, got %v", cfg.SkillGroups)
	}
}

func TestCmdUnimportLastGroupDoesNotFallBackToAll(t *testing.T) {
	_, _, project := groupFixture(t)
	runGroupCommand(t, project, cmdImport, "编程")
	assertPathExists(t, filepath.Join(project, ".claude", "skills", "one"))

	runGroupCommand(t, project, cmdUnimport, "编程")
	assertMissing(t, filepath.Join(project, ".claude", "skills", "one"))
	assertMissing(t, filepath.Join(project, ".claude", "skills", "two"))
	lock := readTestLock(t, filepath.Join(project, ".claude"))
	if len(lock.Entries) != 0 {
		t.Fatalf("expected empty lock after unimporting last group, got %#v", lock.Entries)
	}
}
