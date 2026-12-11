package cli

// P2 (v0.3.0) round-2 end-to-end regression coverage.
//
// C1: multi-kind groups (skills + rules + agents + custom "prompts") flow
// through import/apply/sync/unlink-guard/unimport/doctor/catalog/group
// list+show, and group delete never damages sibling groups' non-skills
// kinds.
//
// C2: multi-target projects keep .agents and .claude fully isolated across
// apply/import/unimport; unimport without an explicit --agent/--target
// unsubscribes every target that still subscribes the group.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// testKinds builds a multi-kind member set for a group.
func testKinds(members map[string][]string) skillGroupKinds {
	return skillGroupKinds{members: members}
}

// writeTestGroupStore persists groups through the real writer so object-form
// groups (non-skills kinds, custom kinds) round-trip exactly as production.
func writeTestGroupStore(t *testing.T, groups map[string]skillGroupKinds) {
	t.Helper()
	if err := writeSkillGroupStore(&skillGroupStore{groups: groups}); err != nil {
		t.Fatal(err)
	}
}

// groupStoreFixture creates a source library with skills/rules/agents plus a
// custom "prompts" kind, a fresh project, and a global config pointing at
// the source.
func groupStoreFixture(t *testing.T) (string, string, string) {
	t.Helper()
	base := t.TempDir()
	home, source, project := filepath.Join(base, "home"), filepath.Join(base, "source"), filepath.Join(base, "project")
	setTestHome(t, home)
	mkdirTestDir(t, project)
	for _, name := range []string{"one", "two"} {
		writeTestFile(t, filepath.Join(source, "skills", "local", name, "SKILL.md"))
	}
	writeTestFile(t, filepath.Join(source, "rules", "style.md"))
	writeTestFile(t, filepath.Join(source, "rules", "review.md"))
	writeTestFile(t, filepath.Join(source, "agents", "reviewer.md"))
	writeTestFile(t, filepath.Join(source, "prompts", "plan.md"))
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{SourceRoot: source})
	return home, source, project
}

func TestMultiKindGroupEndToEnd(t *testing.T) {
	_, source, project := groupStoreFixture(t)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		// Mixed group with a custom kind: every kind must survive the whole
		// pipeline (C1).
		"bundle": testKinds(map[string][]string{
			"skills":  {"local/one"},
			"rules":   {"style.md"},
			"agents":  {"reviewer.md"},
			"prompts": {"plan.md"},
		}),
		// Pure non-skills group stays an object after every rewrite.
		"style-only": testKinds(map[string][]string{"rules": {"style.md"}}),
	})

	withWorkingDir(t, project, func() {
		// group list shows per-kind counts (C1).
		out, err := captureStdout(t, func() error { return cmdGroup([]string{"list"}) })
		if err != nil {
			t.Fatalf("group list: %v", err)
		}
		if !strings.Contains(out, "bundle") || !strings.Contains(out, "1 agents") || !strings.Contains(out, "1 prompts") {
			t.Fatalf("group list output missing multi-kind counts: %s", out)
		}

		// group show lists every kind (C1).
		out, err = captureStdout(t, func() error { return cmdGroup([]string{"show", "bundle"}) })
		if err != nil {
			t.Fatalf("group show: %v", err)
		}
		for _, want := range []string{"- local/one", "- style.md", "- reviewer.md", "- plan.md"} {
			if !strings.Contains(out, want) {
				t.Fatalf("group show output missing %q: %s", want, out)
			}
		}

		// import mounts every kind (C1).
		if err := cmdImport([]string{"bundle"}); err != nil {
			t.Fatalf("import bundle: %v", err)
		}
		claudeRoot := filepath.Join(project, ".claude")
		lock := readTestLock(t, claudeRoot)
		for _, rel := range []string{filepath.Join("skills", "one"), filepath.Join("rules", "style.md"), filepath.Join("agents", "reviewer.md"), filepath.Join("prompts", "plan.md")} {
			entry := lock.entryForTarget(filepath.Join(claudeRoot, rel))
			if entry == nil {
				t.Fatalf("lock missing group entry for %s: %#v", rel, lock.Entries)
			}
			if len(entry.OwnerGroups) != 1 || entry.OwnerGroups[0] != "bundle" {
				t.Fatalf("entry %s OwnerGroups = %v, want [bundle]", rel, entry.OwnerGroups)
			}
		}
		assertPathExists(t, filepath.Join(claudeRoot, "prompts", "plan.md"))
		assertPathExists(t, filepath.Join(claudeRoot, "agents", "reviewer.md"))

		// catalog annotates every kind with the owning group (C1).
		out, err = captureStdout(t, func() error { return cmdCatalog([]string{}) })
		if err != nil {
			t.Fatalf("catalog: %v", err)
		}
		if !strings.Contains(out, "plan.md  [bundle]") || !strings.Contains(out, "reviewer.md  [bundle]") || !strings.Contains(out, "one  [bundle]") {
			t.Fatalf("catalog output missing multi-kind group annotations: %s", out)
		}

		// doctor: healthy project, no errors (C1).
		report := doctorJSON(t)
		for _, check := range doctorScopeChecks(report, project) {
			if check.Level == doctorLevelError {
				t.Fatalf("unexpected doctor ERROR before corruption: %+v", check)
			}
		}

		// sync restores drifted links across all kinds (C1).
		if err := os.Remove(filepath.Join(claudeRoot, "rules", "style.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(claudeRoot, "prompts", "plan.md")); err != nil {
			t.Fatal(err)
		}
		if err := cmdSync([]string{"bundle"}); err != nil {
			t.Fatalf("sync bundle: %v", err)
		}
		assertPathExists(t, filepath.Join(claudeRoot, "rules", "style.md"))
		assertPathExists(t, filepath.Join(claudeRoot, "prompts", "plan.md"))

		// fail-closed unlink guard covers non-skills members (C1).
		err = cmdUnlink([]string{"prompts", "plan.md"})
		if err == nil || !strings.Contains(err.Error(), "belongs to imported skill group") {
			t.Fatalf("unlink prompts member err = %v, want group protection", err)
		}
		err = cmdUnlink([]string{"agents", "reviewer.md"})
		if err == nil || !strings.Contains(err.Error(), "belongs to imported skill group") {
			t.Fatalf("unlink agents member err = %v, want group protection", err)
		}
		// Directly owned links stay unlinkable (baseline sanity).
		if err := cmdLink([]string{"rules", "review.md"}); err != nil {
			t.Fatalf("direct link rules/review.md: %v", err)
		}
		if err := cmdUnlink([]string{"rules", "review.md"}); err != nil {
			t.Fatalf("direct unlink rules/review.md: %v", err)
		}
	})

	// group delete removes only the named group and never damages the
	// sibling group's non-skills kinds (C1-4).
	withWorkingDir(t, project, func() {
		if err := cmdGroup([]string{"delete", "style-only"}); err != nil {
			t.Fatalf("group delete style-only: %v", err)
		}
		store, err := readSkillGroupStore()
		if err != nil {
			t.Fatalf("readSkillGroupStore after delete: %v", err)
		}
		if _, ok := store.groups["style-only"]; ok {
			t.Fatalf("style-only still present after delete")
		}
		bundle := store.groups["bundle"]
		for kind, want := range map[string][]string{
			"skills": {"local/one"}, "rules": {"style.md"}, "agents": {"reviewer.md"}, "prompts": {"plan.md"},
		} {
			if got := bundle.get(kind); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("bundle %s = %v after deleting sibling, want %v", kind, got, want)
			}
		}
		// The on-disk store keeps the object form with the custom kind.
		path, err := skillGroupsPath()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "\"prompts\"") {
			t.Fatalf("skill-groups.json lost custom kind after delete: %s", string(data))
		}
	})

	// doctor degraded mode: resolution fails but group-owned entries of any
	// kind keep their declared protection (C1 + no skills hardcoding).
	withWorkingDir(t, project, func() {
		prompt := filepath.Join(source, "prompts", "plan.md")
		movedPrompt := filepath.Join(source, "plan.md")
		if err := os.Rename(prompt, movedPrompt); err != nil {
			t.Fatal(err)
		}
		// Re-pin the v2 state with the same subscription so the degraded run
		// inspects the identical declarations (the deleted prompts source is
		// what forces degradation).
		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatal(err)
		}
		writeTestConfig(t, filepath.Join(stateDir, configFileName), Config{
			ProjectRoot: project,
			SourceRoot:  source,
			TargetRoot:  ".claude",
			SkillGroups: []string{"bundle"},
		})
		// Degraded mode legitimately reports the broken source as ERROR and
		// the unresolvable selector as WARN; the key assertion is that the
		// group-owned prompts entry stays "declared" (never flagged as
		// undeclared residue). The subscribed-group-not-defined check lives in
		// the GLOBAL scope, not the per-project scope, so ghost never appears
		// here.
		report, _, _ := doctorJSONTolerant(t)
		var sawDegrade bool
		for _, check := range doctorScopeChecks(report, project) {
			switch {
			case strings.Contains(check.Message, "could not be fully resolved"):
				sawDegrade = true
			case strings.Contains(check.Message, "apply --prune"), strings.Contains(check.Message, "undeclared"):
				t.Fatalf("group-owned prompts entry lost declared protection: %+v", check)
			}
		}
		if !sawDegrade {
			t.Fatalf("doctor did not enter degraded mode; checks=%+v", doctorScopeChecks(report, project))
		}
		// Restore the original file so Windows can verify the hardlink's
		// identity before unimport removes it.
		if err := os.Rename(movedPrompt, prompt); err != nil {
			t.Fatal(err)
		}
	})

	// unimport removes every kind's ownership while DirectOwner links
	// survive (C1).
	withWorkingDir(t, project, func() {
		if err := cmdUnimport([]string{"bundle"}); err != nil {
			t.Fatalf("unimport bundle: %v", err)
		}
		claudeRoot := filepath.Join(project, ".claude")
		lock := readTestLock(t, claudeRoot)
		for _, rel := range []string{filepath.Join("skills", "one"), filepath.Join("rules", "style.md"), filepath.Join("agents", "reviewer.md"), filepath.Join("prompts", "plan.md")} {
			if entry := lock.entryForTarget(filepath.Join(claudeRoot, rel)); entry != nil {
				t.Fatalf("unimport left group entry for %s: %+v", rel, entry)
			}
		}
		assertMissing(t, filepath.Join(claudeRoot, "prompts", "plan.md"))
		view, err := readProjectConfigView(mustStatePath(t))
		if err != nil {
			t.Fatal(err)
		}
		target := viewTarget(view, ".claude")
		if target != nil && len(target.SkillGroups) != 0 {
			t.Fatalf("unimport did not clear subscriptions: %+v", target)
		}
		// A fully empty target is filtered from the view by design (H2); nil
		// here means the subscription list is gone.
	})
}

func TestMultiTargetImportApplyUnimportIsolation(t *testing.T) {
	_, source, project := newAgentsFixture(t)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"rules": {"style.md"}}),
		"g2": testKinds(map[string][]string{"skills": {"local/alpha"}}),
		"g3": testKinds(map[string][]string{"skills": {"local/beta"}}),
	})
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source})

	agentsRoot := filepath.Join(project, ".agents")
	claudeRoot := filepath.Join(project, ".claude")
	readView := func(t *testing.T) projectViewState {
		t.Helper()
		view, err := readProjectConfigView(mustStatePath(t))
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	groupsOf := func(t *testing.T, view projectViewState, root string) []string {
		t.Helper()
		target := viewTarget(view, root)
		if target == nil {
			// Targets without subscriptions or links are filtered from v2
			// views by design; treat absence as "no groups".
			t.Logf("target %s absent from view (no declarations)", root)
			return nil
		}
		out := append([]string(nil), target.SkillGroups...)
		sort.Strings(out)
		return out
	}

	withWorkingDir(t, project, func() {
		// .agents subscribes g1 plus a direct rules link; .claude subscribes g2.
		if err := cmdImport([]string{"--agent", "agents", "g1"}); err != nil {
			t.Fatalf("import g1 -> .agents: %v", err)
		}
		if err := cmdLink([]string{"--agent", "agents", "rules", "review.md"}); err != nil {
			t.Fatalf("direct link -> .agents: %v", err)
		}
		if err := cmdImport([]string{"--agent", "claude", "g2"}); err != nil {
			t.Fatalf("import g2 -> .claude: %v", err)
		}
		// apply fans out to both configured targets without cross-talk (C2).
		if err := cmdApply([]string{}); err != nil {
			t.Fatalf("apply: %v", err)
		}
		assertPathExists(t, filepath.Join(agentsRoot, "rules", "style.md"))
		assertPathExists(t, filepath.Join(agentsRoot, "rules", "review.md"))
		assertPathExists(t, filepath.Join(claudeRoot, "skills", "alpha"))
		assertMissing(t, filepath.Join(claudeRoot, "rules", "style.md"))
		assertMissing(t, filepath.Join(agentsRoot, "skills", "alpha"))
		lock := readTestLock(t, agentsRoot)
		if entry := lock.entryForTarget(filepath.Join(agentsRoot, "skills", "alpha")); entry != nil {
			t.Fatalf(".agents lock leaked .claude entry: %+v", entry)
		}

		// importing g3 into .claude must not touch .agents (C2-2).
		if err := cmdImport([]string{"--agent", "claude", "g3"}); err != nil {
			t.Fatalf("import g3 -> .claude: %v", err)
		}
		view := readView(t)
		if len(view.Targets) != 2 {
			t.Fatalf("view targets = %+v, want exactly .agents and .claude", view.Targets)
		}
		if got := groupsOf(t, view, ".agents"); strings.Join(got, ",") != "g1" {
			t.Fatalf(".agents groups = %v, want [g1]", got)
		}
		if got := groupsOf(t, view, ".claude"); strings.Join(got, ",") != "g2,g3" {
			t.Fatalf(".claude groups = %v, want [g2 g3]", got)
		}

		// an unconfigured target is rejected for bare apply (C2).
		err := cmdApply([]string{"--agent", "cursor"})
		if err == nil || !strings.Contains(err.Error(), "configured for target") {
			t.Fatalf("apply --agent cursor err = %v, want per-target rejection", err)
		}

		// explicit unimport --agent claude only touches .claude (C2-3).
		if err := cmdUnimport([]string{"--agent", "claude", "g2"}); err != nil {
			t.Fatalf("unimport --agent claude g2: %v", err)
		}
		view = readView(t)
		if got := groupsOf(t, view, ".agents"); strings.Join(got, ",") != "g1" {
			t.Fatalf(".agents groups after claude-scoped unimport = %v, want [g1]", got)
		}
		claudeLock := readTestLock(t, claudeRoot)
		if entry := claudeLock.entryForTarget(filepath.Join(claudeRoot, "skills", "alpha")); entry != nil {
			t.Fatalf("g2 entry survived unimport: %+v", entry)
		}
		if entry := claudeLock.entryForTarget(filepath.Join(claudeRoot, "skills", "beta")); entry == nil {
			t.Fatalf("g3 entry lost by g2 unimport: %#v", claudeLock.Entries)
		}

		// subscribe g3 on .agents too, then unimport without any target
		// flag unsubscribes every target still subscribed (C2-3).
		if err := cmdImport([]string{"--agent", "agents", "g3"}); err != nil {
			t.Fatalf("import g3 -> .agents: %v", err)
		}
		if err := cmdApply([]string{}); err != nil {
			t.Fatalf("apply after g3 import: %v", err)
		}
		if err := cmdUnimport([]string{"g3"}); err != nil {
			t.Fatalf("default unimport g3: %v", err)
		}
		view = readView(t)
		if got := groupsOf(t, view, ".agents"); strings.Join(got, ",") != "g1" {
			t.Fatalf(".agents groups after default g3 unimport = %v, want [g1]", got)
		}
		if got := groupsOf(t, view, ".claude"); len(got) != 0 {
			t.Fatalf(".claude groups after default g3 unimport = %v, want []", got)
		}
		assertMissing(t, filepath.Join(agentsRoot, "skills", "beta"))

		// default unimport of g1 keeps the direct link entry (DirectOwner).
		if err := cmdUnimport([]string{"g1"}); err != nil {
			t.Fatalf("default unimport g1: %v", err)
		}
		agentsLock := readTestLock(t, agentsRoot)
		if entry := agentsLock.entryForTarget(filepath.Join(agentsRoot, "rules", "review.md")); entry == nil || !entry.DirectOwner {
			t.Fatalf("direct link lost after unimport: %+v", entry)
		}
		if entry := agentsLock.entryForTarget(filepath.Join(agentsRoot, "rules", "style.md")); entry != nil {
			t.Fatalf("g1 entry survived unimport: %+v", entry)
		}
		assertPathExists(t, filepath.Join(agentsRoot, "rules", "review.md"))
		assertMissing(t, filepath.Join(agentsRoot, "rules", "style.md"))
	})
}

// guard: the raw JSON shapes stay as specified (C1-3 writeSkillGroupStore).
func TestGroupStoreOnDiskShapes(t *testing.T) {
	flattenJSON := func(t *testing.T, raw []byte, path ...string) string {
		t.Helper()
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, key := range path {
			m, ok := doc.(map[string]any)
			if !ok {
				t.Fatalf("%s is not an object: %v", strings.Join(path, "/"), doc)
			}
			doc = m[key]
		}
		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	home := t.TempDir()
	setTestHome(t, home)
	if err := os.MkdirAll(filepath.Join(home, configDirName), 0755); err != nil {
		t.Fatal(err)
	}
	// skills-only group serializes as a plain string array (back-compat).
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"plain": testKinds(map[string][]string{"skills": {"a"}}),
	})
	path, err := skillGroupsPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := flattenJSON(t, data, "groups", "plain"); got != "[\"a\"]" {
		t.Fatalf("skills-only group serialized as %s, want [\"a\"]", got)
	}
	// any non-skills kind switches the group to the object form.
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"mixed": testKinds(map[string][]string{"rules": {"r.md"}, "prompts": {"p.md"}}),
	})
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(doc["groups"], &groups); err != nil {
		t.Fatal(err)
	}
	var mixed map[string]json.RawMessage
	if err := json.Unmarshal(groups["mixed"], &mixed); err != nil {
		t.Fatalf("mixed group is not an object: %s", string(groups["mixed"]))
	}
	if _, ok := mixed["prompts"]; !ok {
		t.Fatalf("custom kind lost on write: %s", string(groups["mixed"]))
	}
}

// C3 regression: the conflict pre-check inside importGroupIntoTarget must
// resolve THIS target's persisted declarations, not the first target's
// projection carried by the effective config. .agents subscribes g1
// (skills/cat1/shared), then `import --agent claude g2` (skills/cat2/shared)
// must succeed — both targets legitimately own a skill named "shared" in
// different categories — without a bogus cross-target "target conflict".
func TestImportSecondTargetIgnoresFirstTargetProjection(t *testing.T) {
	_, source, project := newAgentsFixture(t)
	mkdirTestDir(t, filepath.Join(source, "skills", "cat1", "shared"))
	writeTestFile(t, filepath.Join(source, "skills", "cat1", "shared", "SKILL.md"))
	mkdirTestDir(t, filepath.Join(source, "skills", "cat2", "shared"))
	writeTestFile(t, filepath.Join(source, "skills", "cat2", "shared", "SKILL.md"))
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"cat1/shared"}}),
		"g2": testKinds(map[string][]string{"skills": {"cat2/shared"}}),
	})
	writeTestConfig(t, mustGlobalPath(t), Config{SourceRoot: source})

	withWorkingDir(t, project, func() {
		if err := cmdImport([]string{"--agent", "agents", "g1"}); err != nil {
			t.Fatalf("import g1 -> .agents: %v", err)
		}
		// The pre-fix path reused effectiveCfg's Links (the .agents
		// projection) while importing into .claude, so resolving g2's
		// cat2/shared collided with g1's cat1/shared link.
		if err := cmdImport([]string{"--agent", "claude", "g2"}); err != nil {
			t.Fatalf("import g2 -> .claude must not report a cross-target conflict: %v", err)
		}
		// import subscribes only; apply materializes both targets' links.
		if err := cmdApply([]string{}); err != nil {
			t.Fatalf("apply after g2 import: %v", err)
		}
		assertPathExists(t, filepath.Join(project, ".agents", "skills", "shared", "SKILL.md"))
		assertPathExists(t, filepath.Join(project, ".claude", "skills", "shared", "SKILL.md"))

		view, err := readProjectConfigView(mustStatePath(t))
		if err != nil {
			t.Fatal(err)
		}
		agents := viewTarget(view, ".agents")
		claude := viewTarget(view, ".claude")
		if agents == nil || claude == nil {
			t.Fatalf("view targets missing: %+v", view.Targets)
		}
		if strings.Join(agents.SkillGroups, ",") != "g1" || strings.Join(claude.SkillGroups, ",") != "g2" {
			t.Fatalf("skillGroups drifted: agents=%v claude=%v", agents.SkillGroups, claude.SkillGroups)
		}
	})
}
