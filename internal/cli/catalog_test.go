package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// catalogEnv builds an isolated HOME plus a sourceRoot with the given files
// (paths use "/"), and returns both paths.
func catalogEnv(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	home := t.TempDir()
	src := filepath.Join(t.TempDir(), "assets")
	for rel, content := range files {
		path := filepath.Join(src, filepath.FromSlash(rel))
		writeFileContent(t, path, content)
	}
	setTestHome(t, home)
	return home, src
}

func catalogRemoteRepoCfg(repo, url string, paths ...string) ForeignSkillRepository {
	skills := make([]ForeignSkill, 0, len(paths))
	for _, p := range paths {
		skill := ForeignSkill{Path: p}
		if !strings.HasSuffix(p, "/*") {
			skill.Name = filepath.Base(p)
		}
		skills = append(skills, skill)
	}
	return ForeignSkillRepository{Repo: repo, Repository: url, Ref: "main", Skills: skills}
}

func writeCatalogLock(t *testing.T, home string, lock RemoteSkillsLock) {
	t.Helper()
	path := filepath.Join(home, ".agstow", remoteSkillsLockFileName)
	mkdirTestDir(t, filepath.Dir(path))
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, path, string(data))
}

func TestCatalogListsLocalKindsAndSkillsHierarchy(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/custom/my-skill/SKILL.md":   "# my-skill\n",
		"skills/team/frontend/web/SKILL.md": "# web\n",
		"skills/standalone/SKILL.md":        "# standalone\n",
		"agents/reviewer.md":                "# reviewer\n",
		"agents/codex/agent.md":             "# codex\n",
		"commands/git/commit.md":            "# commit\n",
		"commands/lint.sh":                  "#!/bin/sh\n",
	})
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "skills (3)") || !strings.Contains(out, "agents (2)") || !strings.Contains(out, "commands (2)") {
		t.Fatalf("unexpected catalog header output:\n%s", out)
	}
	for _, want := range []string{"custom/my-skill", "team/frontend/web", "standalone", "reviewer.md", "codex", "git", "lint.sh"} {
		if !strings.Contains(out, want) {
			t.Fatalf("catalog output missing %q:\n%s", want, out)
		}
	}

	// JSON output must serialize empty slices as [] and use slash names.
	var report catalogReport
	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"--src", src, "--json"}) })
	if err != nil {
		t.Fatalf("catalog --json failed: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("invalid catalog JSON: %v\n%s", err, out)
	}
	if len(report.Kinds) == 0 {
		t.Fatal("expected kinds in catalog JSON")
	}
	if strings.Contains(out, "null") {
		t.Fatalf("catalog JSON should not contain null:\n%s", out)
	}
}

func TestCatalogKindFilterAndQuery(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/custom/alpha/SKILL.md": "# alpha\n",
		"skills/beta/SKILL.md":         "# beta\n",
		"agents/reviewer.md":           "# reviewer\n",
	})
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"agents", "--src", src}) })
	if err != nil {
		t.Fatalf("catalog agents failed: %v", err)
	}
	if !strings.Contains(out, "agents (1)") || strings.Contains(out, "skills (") {
		t.Fatalf("kind filter failed:\n%s", out)
	}

	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"--query", "ALPHA", "--src", src}) })
	if err != nil {
		t.Fatalf("catalog --query failed: %v", err)
	}
	if !strings.Contains(out, "alpha") || strings.Contains(out, "beta") || strings.Contains(out, "reviewer") {
		t.Fatalf("query filter failed:\n%s", out)
	}

	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"skills", "--query", "beta", "--src", src}) })
	if err != nil {
		t.Fatalf("catalog skills --query failed: %v", err)
	}
	if !strings.Contains(out, "beta") || strings.Contains(out, "alpha") {
		t.Fatalf("kind+query filter failed:\n%s", out)
	}

	if err := cmdCatalog([]string{"skills/extra"}); err == nil {
		t.Fatal("expected error for invalid kind argument")
	}
}

func TestCatalogAnnotatesSkillGroups(t *testing.T) {
	home, src := catalogEnv(t, map[string]string{
		"skills/custom/alpha/SKILL.md": "# alpha\n",
		"skills/custom/beta/SKILL.md":  "# beta\n",
	})
	groupsPath := filepath.Join(home, ".agstow", skillGroupsFileName)
	mkdirTestDir(t, filepath.Dir(groupsPath))
	writeFileContent(t, groupsPath, `{"groups":{"dev":["custom/alpha"],"review":["custom/alpha","custom/beta"]}}`)

	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"skills", "--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "custom/alpha  [dev, review]") {
		t.Fatalf("missing sorted group annotation:\n%s", out)
	}
	if !strings.Contains(out, "custom/beta  [review]") {
		t.Fatalf("missing single group annotation:\n%s", out)
	}
}

func TestCatalogThirdPartyAndPending(t *testing.T) {
	home, src := catalogEnv(t, map[string]string{
		"skills/local/SKILL.md": "# local\n",
	})
	cfgPath := filepath.Join(home, ".agstow", configFileName)
	mkdirTestDir(t, filepath.Dir(cfgPath))
	cfg := Config{SourceRoot: src, TargetRoot: defaultTargetRoot, ForeignSkills: []ForeignSkillRepository{
		catalogRemoteRepoCfg("acme", "https://github.com/example/acme.git", "skills/*", "curated/promo"),
	}}
	writeTestConfig(t, cfgPath, cfg)

	// No lock at all: everything pending.
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "pendingRemote:") || !strings.Contains(out, "acme") || !strings.Contains(out, "skills/*") || !strings.Contains(out, "curated/promo") {
		t.Fatalf("pending remote hints missing:\n%s", out)
	}
	if strings.Contains(out, "third-party/acme/review") {
		t.Fatalf("nothing should be synced before the lock exists:\n%s", out)
	}

	// Lock present with one synced wildcard skill and cache dir on disk;
	// exact selector still pending.
	writeCatalogLock(t, home, RemoteSkillsLock{
		Version:   remoteSkillsLockVersion,
		UpdatedAt: "2026-01-01T00:00:00Z",
		Entries: []RemoteSkillLockEntry{{
			Repo:           "acme",
			Name:           "review",
			Repository:     "https://github.com/example/acme.git",
			Ref:            "main",
			Path:           "skills/review",
			ConfiguredPath: "skills/*",
		}},
		WildcardSelectors: []RemoteWildcardSelectorLock{{Repo: "acme", Repository: "https://github.com/example/acme.git", Ref: "main", Path: "skills/*"}},
	})
	skillDir := filepath.Join(home, ".agstow", "skills", "third-party", "acme", "review")
	mkdirTestDir(t, skillDir)
	writeFileContent(t, filepath.Join(skillDir, "SKILL.md"), "# review\n")

	out, err = captureStdout(t, func() error { return cmdCatalog([]string{}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "third-party/acme/review") {
		t.Fatalf("synced third-party skill missing:\n%s", out)
	}
	if !strings.Contains(out, "curated/promo") || strings.Contains(out, "skills/*  (") {
		t.Fatalf("expected only exact-selector pending hint:\n%s", out)
	}

	// kind filter skills keeps pending, agents filter drops it.
	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"skills"}) })
	if err != nil {
		t.Fatalf("catalog skills failed: %v", err)
	}
	if !strings.Contains(out, "pendingRemote:") {
		t.Fatalf("skills filter should keep pending hints:\n%s", out)
	}

	// --query matching a group name filters entries.
	groupsPath := filepath.Join(home, ".agstow", skillGroupsFileName)
	writeFileContent(t, groupsPath, `{"groups":{"third":["third-party/acme/review"]}}`)
	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"--query", "third"}) })
	if err != nil {
		t.Fatalf("catalog --query third failed: %v", err)
	}
	if !strings.Contains(out, "third-party/acme/review") {
		t.Fatalf("group-based query match failed:\n%s", out)
	}
	if strings.Contains(out, "skills/local") {
		t.Fatalf("query should exclude non-matching local skills:\n%s", out)
	}
}

func TestCatalogReadOnlyZeroSideEffects(t *testing.T) {
	home, src := catalogEnv(t, map[string]string{
		"skills/custom/alpha/SKILL.md": "# alpha\n",
	})
	restore := chdirForTest(t, t.TempDir())
	defer restore()
	if err := cmdCatalog([]string{"--json"}); err != nil {
		t.Fatalf("catalog on empty home failed: %v", err)
	}
	agstowDir := filepath.Join(home, ".agstow")
	if entries, err := os.ReadDir(home); err == nil {
		for _, e := range entries {
			if e.Name() == ".agstow" {
				t.Fatalf("catalog must not create %s", agstowDir)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(src, ".agstow")); err == nil {
		t.Fatal("catalog must not write into the sourceRoot")
	}
}

func TestCatalogExternalConfigMustNotAlias(t *testing.T) {
	home, src := catalogEnv(t, map[string]string{
		"skills/custom/alpha/SKILL.md": "# alpha\n",
	})
	alias := filepath.Join(home, ".agstow", skillGroupsFileName)
	if err := cmdCatalog([]string{"--config", alias, "--src", src}); err == nil {
		t.Fatal("expected alias rejection for --config pointing into ~/.agstow")
	} else if !strings.Contains(err.Error(), "must not alias") {
		t.Fatalf("expected must not alias error, got: %v", err)
	}
}

func TestCatalogBrowseAliasAndUsage(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/alpha/SKILL.md": "# alpha\n",
	})
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--src", src, "--json"}) })
	if err != nil {
		t.Fatalf("catalog --src failed: %v", err)
	}
	if !strings.Contains(out, "alpha") {
		t.Fatalf("--src override failed:\n%s", out)
	}
}

func TestCatalogQueryDropsEmptyKindSections(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/alpha/SKILL.md": "# alpha\n",
		"agents/reviewer.md":    "# reviewer\n",
		"commands/lint.sh":      "#!/bin/sh\n",
		"rules/style.md":        "# style\n",
		"prompts/summarize.txt": "summarize\n",
	})
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--query", "alpha", "--src", src}) })
	if err != nil {
		t.Fatalf("catalog --query failed: %v", err)
	}
	// Only the matching kind section remains; empty sections are dropped.
	if !strings.Contains(out, "skills (1)") {
		t.Fatalf("expected matching skills section:\n%s", out)
	}
	for _, banned := range []string{"agents (", "commands (", "rules (", "prompts ("} {
		if strings.Contains(out, banned) {
			t.Fatalf("--query should drop empty %q section:\n%s", banned, out)
		}
	}

	// Without --query, all kinds (including custom kinds) still appear.
	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	for _, want := range []string{"skills (1)", "agents (1)", "commands (1)", "rules (1)", "prompts (1)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("catalog output missing %q:\n%s", want, out)
		}
	}
}

func TestCatalogCustomKindsSortAfterBuiltin(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/alpha/SKILL.md": "# alpha\n",
		"agents/r.md":           "# r\n",
		"commands/c.md":         "# c\n",
		"rules/a.md":            "# a\n",
		"prompts/z.md":          "# z\n",
	})
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	idx := func(s string) int { return strings.Index(out, s) }
	if idx("skills (1)") < 0 || idx("agents (1)") < 0 || idx("commands (1)") < 0 {
		t.Fatalf("builtin kinds missing:\n%s", out)
	}
	// Built-in order first, then custom kinds alphabetically.
	if !(idx("skills (1)") < idx("agents (1)") && idx("agents (1)") < idx("commands (1)") &&
		idx("commands (1)") < idx("prompts (1)") && idx("prompts (1)") < idx("rules (1)")) {
		t.Fatalf("kind ordering wrong (builtin first, custom alphabetical):\n%s", out)
	}
	var report catalogReport
	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"--src", src, "--json"}) })
	if err != nil {
		t.Fatalf("catalog --json failed: %v", err)
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if report.SourceRoot == "" {
		t.Fatalf("catalog JSON missing sourceRoot:\n%s", out)
	}
}

func TestCatalogSelectorCoversSkillsOnly(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/custom/alpha/SKILL.md": "# alpha\n",
		"agents/reviewer.md":           "# reviewer\n",
		"rules/style.md":               "# style\n",
	})
	home, _ := catalogEnv(t, nil)
	groupsPath := filepath.Join(home, ".agstow", skillGroupsFileName)
	mkdirTestDir(t, filepath.Dir(groupsPath))
	// A group that mentions "reviewer" (an agents name) must NOT tag the
	// agents entry; selectors only cover skills.
	writeFileContent(t, groupsPath, `{"groups":{"dev":["*"],"mislabeled":["reviewer","style"]}}`)

	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "custom/alpha  [dev]") {
		t.Fatalf("skills entry should carry wildcard group:\n%s", out)
	}
	if strings.Contains(out, "reviewer.md  [") || strings.Contains(out, "style.md  [") {
		t.Fatalf("non-skills entries must never carry group annotations:\n%s", out)
	}
}

func TestCatalogBareSkillNameGroupAnnotation(t *testing.T) {
	_, src := catalogEnv(t, map[string]string{
		"skills/custom/alpha/SKILL.md": "# alpha\n",
		"skills/other/beta/SKILL.md":   "# beta\n",
	})
	home, _ := catalogEnv(t, nil)
	groupsPath := filepath.Join(home, ".agstow", skillGroupsFileName)
	mkdirTestDir(t, filepath.Dir(groupsPath))
	// Bare leaf "alpha" uniquely resolves to custom/alpha.
	writeFileContent(t, groupsPath, `{"groups":{"dev":["alpha"]}}`)
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"skills", "--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "custom/alpha  [dev]") {
		t.Fatalf("bare selector should annotate unique skill:\n%s", out)
	}
	if strings.Contains(out, "other/beta  [dev]") {
		t.Fatalf("bare selector must not annotate other skills:\n%s", out)
	}
}

func TestCatalogOrphanRemoteLockEntries(t *testing.T) {
	home, src := catalogEnv(t, map[string]string{
		"skills/local/SKILL.md": "# local\n",
	})
	// No repositories configured, but a lock with one orphaned entry exists.
	writeCatalogLock(t, home, RemoteSkillsLock{
		Version:   remoteSkillsLockVersion,
		UpdatedAt: "2026-01-01T00:00:00Z",
		Entries: []RemoteSkillLockEntry{{
			Repo:           "ghost",
			Name:           "stale",
			Repository:     "https://github.com/example/ghost.git",
			Ref:            "main",
			Path:           "skills/stale",
			ConfiguredPath: "skills/*",
		}},
		WildcardSelectors: []RemoteWildcardSelectorLock{{Repo: "ghost", Repository: "https://github.com/example/ghost.git", Ref: "main", Path: "skills/*"}},
	})

	// With cache present: orphan shows as a synced third-party entry.
	skillDir := filepath.Join(home, ".agstow", "skills", "third-party", "ghost", "stale")
	mkdirTestDir(t, skillDir)
	writeFileContent(t, filepath.Join(skillDir, "SKILL.md"), "# stale\n")
	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "third-party/ghost/stale") {
		t.Fatalf("orphaned cache-backed lock entry missing:\n%s", out)
	}

	// Remove the cache: the orphan degrades to a pending hint, not a phantom
	// entry pointing at a missing path.
	if err := os.RemoveAll(filepath.Join(home, ".agstow", "skills", "third-party", "ghost")); err != nil {
		t.Fatal(err)
	}
	out, err = captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "pendingRemote:") || !strings.Contains(out, "ghost") || !strings.Contains(out, "missing cache") {
		t.Fatalf("missing-cache orphan should surface as pending hint:\n%s", out)
	}
}

// chdirForTest changes the working directory and registers a cleanup that
// restores it, so a failing test cannot poison later tests.
func chdirForTest(t *testing.T, dir string) func() {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Chdir(old); err != nil {
			t.Logf("restore working directory %s: %v", old, err)
		}
	}
}

// TestCatalogThirdPartyWildcardGroupAnnotation pins item 11: the
// third-party/* wildcard selector in skill-groups.json must annotate every
// synchronized remote skill in the catalog.
func TestCatalogThirdPartyWildcardGroupAnnotation(t *testing.T) {
	home, src := catalogEnv(t, map[string]string{
		"skills/local/SKILL.md": "# local\n",
	})
	cfgPath := filepath.Join(home, ".agstow", configFileName)
	mkdirTestDir(t, filepath.Dir(cfgPath))
	cfg := Config{SourceRoot: src, TargetRoot: defaultTargetRoot, ForeignSkills: []ForeignSkillRepository{
		catalogRemoteRepoCfg("acme", "https://github.com/example/acme.git", "skills/*"),
	}}
	writeTestConfig(t, cfgPath, cfg)

	// Simulate a synchronized wildcard repo: lock entry + cached SKILL.md.
	writeCatalogLock(t, home, RemoteSkillsLock{
		Version:   remoteSkillsLockVersion,
		UpdatedAt: "2026-01-01T00:00:00Z",
		Entries: []RemoteSkillLockEntry{{
			Repo:           "acme",
			Name:           "promo",
			Repository:     "https://github.com/example/acme.git",
			Ref:            "main",
			Path:           "skills/promo",
			ConfiguredPath: "skills/*",
		}},
		WildcardSelectors: []RemoteWildcardSelectorLock{{Repo: "acme", Repository: "https://github.com/example/acme.git", Ref: "main", Path: "skills/*"}},
	})
	skillDir := filepath.Join(home, ".agstow", "skills", "third-party", "acme", "promo")
	mkdirTestDir(t, skillDir)
	writeFileContent(t, filepath.Join(skillDir, "SKILL.md"), "# promo\n")

	groupsPath := filepath.Join(home, ".agstow", skillGroupsFileName)
	mkdirTestDir(t, filepath.Dir(groupsPath))
	writeFileContent(t, groupsPath, `{"groups":{"remote-all":["third-party/*"],"acme-only":["third-party/acme"]}}`)

	out, err := captureStdout(t, func() error { return cmdCatalog([]string{"--src", src}) })
	if err != nil {
		t.Fatalf("catalog failed: %v", err)
	}
	if !strings.Contains(out, "third-party/acme/promo") {
		t.Fatalf("synchronized remote skill missing from catalog:\n%s", out)
	}
	if !strings.Contains(out, "third-party/acme/promo  [acme-only, remote-all]") {
		t.Fatalf("third-party/* wildcard must annotate the remote skill with its groups:\n%s", out)
	}
	// Local skills must not be tagged by the third-party/* selector.
	if strings.Contains(out, "local  [") {
		t.Fatalf("third-party/* must not annotate local skills:\n%s", out)
	}
}
