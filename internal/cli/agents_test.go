package cli

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func newAgentsFixture(t *testing.T) (home, source, project string) {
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
	for _, rule := range []string{"style.md", "review.md"} {
		writeTestFile(t, filepath.Join(source, "rules", rule))
	}
	writeTestFile(t, filepath.Join(source, "agents", "reviewer.md"))
	mkdirTestDir(t, filepath.Join(source, "commands", "git"))
	writeTestFile(t, filepath.Join(source, "commands", "git", "commit.md"))
	project = filepath.Join(home, "workspace", "proj")
	mkdirTestDir(t, project)
	return home, source, project
}

func mustStatePath(t *testing.T) string {
	t.Helper()
	statePath, err := currentProjectConfigPath()
	if err != nil {
		t.Fatalf("currentProjectConfigPath: %v", err)
	}
	return statePath
}

func mustGlobalPath(t *testing.T) string {
	t.Helper()
	path, err := globalConfigPath()
	if err != nil {
		t.Fatalf("globalConfigPath: %v", err)
	}
	return path
}

func TestAgentPresetDirMappings(t *testing.T) {
	cases := map[string]string{
		"claude":   ".claude",
		"agents":   ".agents",
		"codex":    ".agents",
		"cursor":   ".cursor",
		"gemini":   ".gemini",
		"copilot":  ".github/copilot",
		"CLAUDE":   ".claude",
		" Codex ":  ".agents",
		"  gemini": ".gemini",
	}
	for name, want := range cases {
		got, ok := agentPresetDir(name)
		if !ok || got != want {
			t.Fatalf("agentPresetDir(%q) = (%q, %v), want (%q, true)", name, got, ok, want)
		}
	}
	if _, ok := agentPresetDir("windsurf"); ok {
		t.Fatal("unknown preset must not resolve")
	}
}

func TestExpandAgentFlagDedupeStableOrder(t *testing.T) {
	got, err := expandAgentFlag([]string{"Claude,cursor", "CODEX", "claude", " agents "})
	if err != nil {
		t.Fatalf("expandAgentFlag: %v", err)
	}
	want := []string{".claude", ".cursor", ".agents"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("expandAgentFlag order/dedupe = %v, want %v", got, want)
	}
	if _, err := expandAgentFlag([]string{"windsurf"}); err == nil {
		t.Fatal("unknown agent must error")
	} else if !strings.Contains(err.Error(), "claude, agents, codex, cursor, gemini, copilot") {
		t.Fatalf("unknown agent error must list presets, got: %v", err)
	}
	if got, err := expandAgentFlag(nil); err != nil || len(got) != 0 {
		t.Fatalf("expandAgentFlag(nil) = %v, %v", got, err)
	}
}

func TestMergeTargetRootsDedupesAndNormalizes(t *testing.T) {
	got := mergeTargetRoots([]string{".claude", ".", ".cursor"}, []string{" .agents ", ".claude"})
	want := []string{".claude", ".cursor", ".agents"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("mergeTargetRoots = %v, want %v", got, want)
	}
	if got := mergeTargetRoots(); len(got) != 0 {
		t.Fatalf("mergeTargetRoots() = %v, want empty", got)
	}
}

func TestProjectConfigViewV1RoundTripAndMigration(t *testing.T) {
	_, _, project := newAgentsFixture(t)
	withWorkingDir(t, project, func() {
		statePath := mustStatePath(t)
		legacy := Config{ProjectRoot: project, SourceRoot: filepath.Join(project, "src"), TargetRoot: defaultTargetRoot}
		legacy.Links = map[string][]string{"skills": {"local/alpha"}}
		legacy.SkillGroups = []string{"backend"}
		if err := writeConfigFile(statePath, legacy); err != nil {
			t.Fatalf("writeConfigFile: %v", err)
		}
		view, err := readProjectConfigView(statePath)
		if err != nil {
			t.Fatalf("readProjectConfigView: %v", err)
		}
		if view.SchemaVersion != 1 {
			t.Fatalf("legacy view schemaVersion = %d, want 1", view.SchemaVersion)
		}
		if len(view.Targets) != 1 || view.Targets[0].TargetRoot != defaultTargetRoot {
			t.Fatalf("legacy view targets = %+v", view.Targets)
		}
		if strings.Join(view.Targets[0].SkillGroups, ",") != "backend" {
			t.Fatalf("legacy view skillGroups = %v", view.Targets[0].SkillGroups)
		}
		if strings.Join(view.Targets[0].Links["skills"], ",") != "local/alpha" {
			t.Fatalf("legacy view links = %v", view.Targets[0].Links)
		}
		// Writing back migrates to v2 losslessly.
		view.SchemaVersion = schemaVersion2
		if err := writeProjectConfigView(statePath, view); err != nil {
			t.Fatalf("writeProjectConfigView: %v", err)
		}
		migrated, err := readProjectConfigView(statePath)
		if err != nil {
			t.Fatalf("re-read migrated: %v", err)
		}
		if migrated.SchemaVersion != 2 || len(migrated.Targets) != 1 {
			t.Fatalf("migrated view = %+v", migrated)
		}
		if strings.Join(migrated.Targets[0].Links["skills"], ",") != "local/alpha" ||
			strings.Join(migrated.Targets[0].SkillGroups, ",") != "backend" {
			t.Fatalf("migrated target lost declarations: %+v", migrated.Targets[0])
		}
	})
}

func TestProjectConfigViewV2MultiTargetIsolation(t *testing.T) {
	_, _, project := newAgentsFixture(t)
	withWorkingDir(t, project, func() {
		statePath := mustStatePath(t)
		view := projectViewState{SchemaVersion: schemaVersion2, ProjectRoot: project, SourceRoot: project}
		view.Targets = []targetState{
			{TargetRoot: ".agents", SkillGroups: []string{"ui"}, Links: map[string][]string{"rules": {"review.md"}}},
			{TargetRoot: defaultTargetRoot, SkillGroups: []string{"backend"}, Links: map[string][]string{"skills": {"local/alpha"}}},
		}
		sortTargetsStable(view.Targets)
		if err := writeProjectConfigView(statePath, view); err != nil {
			t.Fatalf("writeProjectConfigView: %v", err)
		}
		back, err := readProjectConfigView(statePath)
		if err != nil {
			t.Fatalf("readProjectConfigView: %v", err)
		}
		if len(back.Targets) != 2 || back.Targets[0].TargetRoot == back.Targets[1].TargetRoot {
			t.Fatalf("v2 view targets = %+v", back.Targets)
		}
		// Per-target declarations stay isolated.
		claude := viewTarget(back, defaultTargetRoot)
		agents := viewTarget(back, ".agents")
		if claude == nil || agents == nil {
			t.Fatalf("missing targets in view: %+v", back.Targets)
		}
		if strings.Join(claude.SkillGroups, ",") != "backend" || strings.Join(agents.SkillGroups, ",") != "ui" {
			t.Fatalf("cross-target bleed: %+v vs %+v", claude, agents)
		}
		if strings.Join(claude.Links["skills"], ",") != "local/alpha" || strings.Join(agents.Links["rules"], ",") != "review.md" {
			t.Fatalf("cross-target link bleed: %+v vs %+v", claude, agents)
		}
	})
}

func TestProjectConfigViewRejectsUnsupportedSchema(t *testing.T) {
	_, _, project := newAgentsFixture(t)
	withWorkingDir(t, project, func() {
		statePath := mustStatePath(t)
		if err := os.MkdirAll(filepath.Dir(statePath), 0755); err != nil {
			t.Fatalf("mkdir state dir: %v", err)
		}
		if err := os.WriteFile(statePath, []byte(`{"schemaVersion": 3, "targets": {}}`), 0600); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := readProjectConfigView(statePath); err == nil {
			t.Fatal("schemaVersion 3 must be rejected")
		} else if !strings.Contains(err.Error(), "unsupported schemaVersion") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestValidateTargetKeyRejectsUnsafeKeys(t *testing.T) {
	// H4: Windows-style backslash traversal and absolute keys with
	// trailing/embedded whitespace, control characters or ".." segments.
	for _, bad := range []string{
		"", ".", "..", "../up", "a/../b", ".claude/../escape", `..\escape`,
		" .claude", ".claude ", "a\tb",
		`a\..\..\escape`, "/tmp/foo ", "/tmp/foo\nbar", "/tmp/a/../b",
	} {
		if err := validateTargetKey(bad); err == nil {
			t.Fatalf("validateTargetKey(%q) must fail", bad)
		}
	}
	for _, good := range []string{".claude", ".agents", ".github/copilot", "a/b"} {
		if err := validateTargetKey(good); err != nil {
			t.Fatalf("validateTargetKey(%q): %v", good, err)
		}
	}
}

func TestResolveCommandTargetRootsPrecedence(t *testing.T) {
	home, source, project := newAgentsFixture(t)
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source, TargetRoot: ".global-target", DefaultTargets: []string{".gemini"}})
	withWorkingDir(t, project, func() {
		statePath := mustStatePath(t)
		// 1. Explicit CLI --agent beats everything.
		got, err := resolveCommandTargetRoots(Options{Agents: []string{"cursor"}}, statePath)
		if err != nil {
			t.Fatalf("resolveCommandTargetRoots: %v", err)
		}
		if strings.Join(got, "|") != ".cursor" {
			t.Fatalf("explicit agent resolution = %v, want [.cursor]", got)
		}
		// 2. Project-configured targets beat global defaults. Targets carry
		// declarations: writeProjectConfigView drops empty ones (H2).
		view := projectViewState{SchemaVersion: schemaVersion2, ProjectRoot: project}
		view.Targets = []targetState{
			{TargetRoot: ".agents", SkillGroups: []string{"backend"}},
			{TargetRoot: defaultTargetRoot, Links: map[string][]string{"skills": {"local/alpha"}}},
		}
		if err := writeProjectConfigView(statePath, view); err != nil {
			t.Fatalf("writeProjectConfigView: %v", err)
		}
		got, err = resolveCommandTargetRoots(Options{}, statePath)
		if err != nil {
			t.Fatalf("resolveCommandTargetRoots: %v", err)
		}
		if strings.Join(got, "|") != ".agents|.claude" {
			t.Fatalf("project targets resolution = %v, want [.agents .claude]", got)
		}
		// 3. Global defaultTargets when the project is unconfigured.
		if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove: %v", err)
		}
		got, err = resolveCommandTargetRoots(Options{}, statePath)
		if err != nil {
			t.Fatalf("resolveCommandTargetRoots: %v", err)
		}
		if strings.Join(got, "|") != ".gemini" {
			t.Fatalf("global defaultTargets resolution = %v, want [.gemini]", got)
		}
	})
	_ = home
}

func TestConfigForViewTargetProjection(t *testing.T) {
	_, _, project := newAgentsFixture(t)
	withWorkingDir(t, project, func() {
		view := projectViewState{SchemaVersion: schemaVersion2, ProjectRoot: project, SourceRoot: filepath.Join(project, "src")}
		view.Targets = []targetState{{TargetRoot: ".agents", SkillGroups: []string{"ui"}, Links: map[string][]string{"rules": {"review.md"}}}}
		cfg, ok := configForViewTarget(view, ".agents")
		if !ok {
			t.Fatal("configForViewTarget must find declared target")
		}
		if cfg.TargetRoot != ".agents" || strings.Join(cfg.SkillGroups, ",") != "ui" || strings.Join(cfg.Links["rules"], ",") != "review.md" {
			t.Fatalf("projection = %+v", cfg)
		}
		if _, ok := configForViewTarget(view, ".missing"); ok {
			t.Fatal("undeclared target must not project")
		}
	})
}

func TestWriteManagedTargetStatePreservesOtherTargets(t *testing.T) {
	_, _, project := newAgentsFixture(t)
	withWorkingDir(t, project, func() {
		statePath := mustStatePath(t)
		view := projectViewState{SchemaVersion: schemaVersion2, ProjectRoot: project, SourceRoot: project}
		view.Targets = []targetState{{TargetRoot: ".agents", SkillGroups: []string{"ui"}}}
		if err := writeProjectConfigView(statePath, view); err != nil {
			t.Fatalf("writeProjectConfigView: %v", err)
		}
		managed := Config{ProjectRoot: project, SourceRoot: project, TargetRoot: defaultTargetRoot}
		managed.Links = map[string][]string{"skills": {"local/beta"}}
		if err := writeManagedTargetState(statePath, managed); err != nil {
			t.Fatalf("writeManagedTargetState: %v", err)
		}
		back, err := readProjectConfigView(statePath)
		if err != nil {
			t.Fatalf("readProjectConfigView: %v", err)
		}
		if len(back.Targets) != 2 {
			t.Fatalf("targets after write = %+v", back.Targets)
		}
		if got := viewTarget(back, ".agents"); got == nil || strings.Join(got.SkillGroups, ",") != "ui" {
			t.Fatalf(".agents target clobbered: %+v", got)
		}
		if got := viewTarget(back, defaultTargetRoot); got == nil || strings.Join(got.Links["skills"], ",") != "local/beta" {
			t.Fatalf(".claude target missing links: %+v", got)
		}
	})
}

func TestSortedConfiguredTargetsReadsV1AndV2(t *testing.T) {
	_, _, project := newAgentsFixture(t)
	withWorkingDir(t, project, func() {
		statePath := mustStatePath(t)
		if got := sortedConfiguredTargets(statePath); len(got) != 0 {
			t.Fatalf("missing file => %v, want empty", got)
		}
		legacy := Config{ProjectRoot: project, TargetRoot: ".custom"}
		if err := writeConfigFile(statePath, legacy); err != nil {
			t.Fatalf("writeConfigFile: %v", err)
		}
		got := sortedConfiguredTargets(statePath)
		if len(got) != 1 || got[0] != ".custom" {
			t.Fatalf("v1 sortedConfiguredTargets = %v, want [.custom]", got)
		}
	})
}

func TestAgentCommandsDriveMultiTargetLinks(t *testing.T) {
	home, source, project := newAgentsFixture(t)
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source})
	withWorkingDir(t, project, func() {
		if err := cmdLink([]string{"--agent", "claude,codex", "skills", "local/alpha"}); err != nil {
			t.Fatalf("cmdLink multi agent: %v", err)
		}
		if err := cmdLink([]string{"--agent", "cursor", "--target", ".agents", "rules", "style.md"}); err != nil {
			t.Fatalf("cmdLink agent+target: %v", err)
		}
		statePath := mustStatePath(t)
		view, err := readProjectConfigView(statePath)
		if err != nil {
			t.Fatalf("readProjectConfigView: %v", err)
		}
		if view.SchemaVersion != 2 || len(view.Targets) != 3 {
			t.Fatalf("state after multi-target link = %+v", view)
		}
		if _, err := os.Lstat(filepath.Join(project, ".claude", "skills", "alpha")); err != nil {
			t.Fatalf("expected .claude/skills/alpha: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(project, ".agents", "skills", "alpha")); err != nil {
			t.Fatalf("expected .agents/skills/alpha: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(project, ".cursor", "rules", "style.md")); err != nil {
			t.Fatalf("expected .cursor/rules/style.md: %v", err)
		}
		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatalf("projectStateDir: %v", err)
		}
		locks, err := collectProjectLocks(stateDir, project)
		if err != nil {
			t.Fatalf("collectProjectLocks: %v", err)
		}
		if len(locks.byTarget) != 3 {
			t.Fatalf("expected 3 per-target locks, got %d (%v)", len(locks.byTarget), locks.order)
		}
	})
	_ = home
	_ = sort.Strings
}
