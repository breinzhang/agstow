package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const skillGroupsFileName = "skill-groups.json"

type skillGroupConfig struct {
	Groups map[string]any `json:"groups"`
}

func skillGroupsPath() (string, error) {
	path, err := globalConfigPath()
	return filepath.Join(filepath.Dir(path), skillGroupsFileName), err
}

func createDefaultSkillGroups() error {
	return withStateLock(skillGroupsStateLockFileName, func() error {
		path, err := skillGroupsPath()
		if err != nil {
			return err
		}
		if _, err := os.Lstat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		data, err := json.MarshalIndent(skillGroupConfig{Groups: map[string]any{}}, "", "  ")
		if err != nil {
			return err
		}
		return atomicWriteFile(path, append(data, '\n'), 0600)
	})
}

func validateGroupName(name string) error {
	if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) {
		return fmt.Errorf("invalid group name %q", name)
	}
	return nil
}

func validateSkillSelector(group, skill string) error {
	if strings.TrimSpace(skill) == "" || skill != cleanArg(skill) {
		return fmt.Errorf("group %q has an empty or untrimmed Skill selector", group)
	}
	if err := validateRelativeSelectorPath(skill, true); err != nil {
		return fmt.Errorf("group %q: Skill selector %q must stay inside the Skill library: %w", group, skill, err)
	}
	return nil
}

// validateGroupSelectorForKind validates a selector for the given asset
// kind: skills keep the historical P0/P1 containment validation; other
// kinds use the same strict relative-path rules without the Skill wording.
func validateGroupSelectorForKind(group, kind, selector string) error {
	if kind == "skills" {
		return validateSkillSelector(group, selector)
	}
	if strings.TrimSpace(selector) == "" || selector != cleanArg(selector) {
		return fmt.Errorf("group %q has an empty or untrimmed %s selector", group, kind)
	}
	if err := validateRelativeSelectorPath(selector, true); err != nil {
		return fmt.Errorf("group %q: %s selector %q must stay inside the source library: %w", group, kind, selector, err)
	}
	return nil
}

// skillGroupKinds holds the per-kind members of one group. The underlying
// map accepts every kind that passes validateKindName (skills, rules,
// agents, commands, prompts, ...) — custom kinds are never silently
// dropped. Callers must go through get/set; the map is keyed by normalized
// kind name and only carries non-nil slices.
type skillGroupKinds struct {
	members map[string][]string
}

func newSkillGroupKinds() skillGroupKinds {
	return skillGroupKinds{members: map[string][]string{}}
}

func (k skillGroupKinds) get(kind string) []string {
	if k.members == nil {
		return nil
	}
	return k.members[kind]
}

func (k *skillGroupKinds) set(kind string, items []string) {
	if k.members == nil {
		k.members = map[string][]string{}
	}
	if items == nil {
		items = []string{}
	}
	k.members[kind] = items
}

func (k skillGroupKinds) isEmpty() bool {
	for _, items := range k.members {
		if len(items) > 0 {
			return false
		}
	}
	return true
}

// kindNames lists the kinds with at least one member, sorted.
func (k skillGroupKinds) kindNames() []string {
	var names []string
	for kind, items := range k.members {
		if len(items) > 0 {
			names = append(names, kind)
		}
	}
	sort.Strings(names)
	return names
}

// membersSnapshot returns a sorted, defensive copy of the per-kind members
// map (every value non-nil) for serialization and iteration.
func (k skillGroupKinds) membersSnapshot() map[string][]string {
	out := make(map[string][]string, len(k.members))
	for kind, items := range k.members {
		out[kind] = nonNilCopy(items)
	}
	return out
}

// skillGroupStore is the multi-kind in-memory view of skill-groups.json.
type skillGroupStore struct {
	groups map[string]skillGroupKinds
}

func (s *skillGroupStore) requireGroup(name string) (skillGroupKinds, error) {
	kinds, ok := s.groups[name]
	if !ok {
		available := make([]string, 0, len(s.groups))
		for group := range s.groups {
			available = append(available, group)
		}
		sort.Strings(available)
		return skillGroupKinds{}, fmt.Errorf("skill group %q not found; available groups: %s", name, strings.Join(available, ", "))
	}
	return kinds, nil
}

// asSkillMap returns the legacy skills-only projection used by callers that
// still operate on the P0/P1 map[string][]string shape.
func (s *skillGroupStore) asSkillMap() map[string][]string {
	out := make(map[string][]string, len(s.groups))
	for name, kinds := range s.groups {
		out[name] = nonNilCopy(kinds.get("skills"))
	}
	return out
}

// skillsOnly reports whether every group carries only skills members (the
// legacy shape), so the file can round-trip unchanged.
func (s *skillGroupStore) skillsOnly() bool {
	for _, kinds := range s.groups {
		if !kinds.skillsOnly() {
			return false
		}
	}
	return true
}

func (k skillGroupKinds) skillsOnly() bool {
	for kind, items := range k.members {
		if kind != "skills" && len(items) > 0 {
			return false
		}
	}
	return true
}

func writeSkillGroups(groups map[string][]string) error {
	store := &skillGroupStore{groups: map[string]skillGroupKinds{}}
	for name, skills := range groups {
		k := newSkillGroupKinds()
		k.set("skills", skills)
		store.groups[name] = k
	}
	return writeSkillGroupStore(store)
}

// writeSkillGroupStore serializes skill-groups.json. Groups carrying only
// skills keep the legacy array form (backward compatibility); groups with
// any non-skills kind are written as per-kind objects that preserve every
// valid kind, including custom ones. All kinds are normalized to non-nil
// slices so empty kinds stay present with [] values.
func writeSkillGroupStore(store *skillGroupStore) error {
	path, err := skillGroupsPath()
	if err != nil {
		return err
	}
	rawGroups := make(map[string]any, len(store.groups))
	for name, kinds := range store.groups {
		members := kinds.membersSnapshot()
		skills := orEmpty(members["skills"])
		if kinds.skillsOnly() {
			rawGroups[name] = skills
			continue
		}
		if _, ok := members["skills"]; !ok {
			members["skills"] = []string{}
		}
		rawGroups[name] = members
	}
	data, err := json.MarshalIndent(skillGroupConfig{Groups: rawGroups}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0600)
}

func orEmpty(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

// nonNilCopy copies items, preserving emptiness as an empty non-nil slice.
func nonNilCopy(items []string) []string {
	out := make([]string, 0, len(items))
	out = append(out, items...)
	return out
}

func readSkillGroupStoreIfExists() (*skillGroupStore, bool, error) {
	path, err := skillGroupsPath()
	if err != nil {
		return nil, false, err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return &skillGroupStore{groups: map[string]skillGroupKinds{}}, false, nil
		}
		return nil, false, err
	}
	store, err := readSkillGroupStore()
	if err != nil {
		return nil, true, err
	}
	return store, true, nil
}

func readSkillGroupsIfExists() (map[string][]string, bool, error) {
	path, err := skillGroupsPath()
	if err != nil {
		return nil, false, err
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return map[string][]string{}, false, nil
		}
		return nil, false, err
	}
	groups, err := readSkillGroups()
	if err != nil {
		return nil, true, err
	}
	return groups, true, nil
}

// Reject duplicate object keys: silently losing a group's entries could prune
// links the user still intended to keep.
func uniqueJSONObject(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, errors.New("expected an object key")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected content after JSON object")
	}
	return fields, nil
}

func readSkillGroupStore() (*skillGroupStore, error) {
	path, err := skillGroupsPath()
	if err != nil {
		return nil, err
	}
	return readSkillGroupStoreFromPath(path)
}

func readSkillGroupStoreFromPath(path string) (*skillGroupStore, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read skill groups %s: %w; create this file with a groups object", path, err)
	}
	fields, err := uniqueJSONObject(data)
	if err != nil {
		return nil, fmt.Errorf("invalid skill groups %s: %w", path, err)
	}
	if len(fields) != 1 || fields["groups"] == nil {
		return nil, fmt.Errorf("invalid skill groups %s: expected only a groups object", path)
	}
	rawGroups, err := uniqueJSONObject(fields["groups"])
	if err != nil {
		return nil, fmt.Errorf("invalid skill groups %s: %w", path, err)
	}
	store := &skillGroupStore{groups: map[string]skillGroupKinds{}}
	for name, raw := range rawGroups {
		if err := validateGroupName(name); err != nil {
			return nil, fmt.Errorf("invalid group name %q in %s", name, path)
		}
		// Legacy shape: a plain array is the skills-only projection.
		var legacy []string
		legacyErr := json.Unmarshal(raw, &legacy)
		if legacyErr == nil && legacy != nil {
			for _, skill := range legacy {
				if err := validateSkillSelector(name, skill); err != nil {
					return nil, err
				}
			}
			k := newSkillGroupKinds()
			k.set("skills", legacy)
			store.groups[name] = k
			continue
		}
		// v0.3.0 shape: a per-kind object.
		rawKinds, err := uniqueJSONObject(raw)
		if err != nil {
			return nil, fmt.Errorf("group %q in %s must be an array of Skill selectors or an object with skills/rules/agents/commands arrays: %w", name, path, err)
		}
		kinds := newSkillGroupKinds()
		seenNormalized := map[string]bool{}
		for kindName, rawItems := range rawKinds {
			normalized := normalizeKind(kindName)
			if err := validateKindName(normalized); err != nil {
				return nil, fmt.Errorf("group %q in %s: %w", name, path, err)
			}
			// Strict duplicate/alias detection: {"skill": [], "skills": ["a"]}
			// and repeated kind keys (after normalization) must both be
			// rejected, even when the first occurrence is an empty array.
			if seenNormalized[normalized] {
				return nil, fmt.Errorf("group %q in %s has duplicate kind %q (aliases like %q map to the same kind)", name, path, kindName, kindName)
			}
			seenNormalized[normalized] = true
			var items []string
			if err := json.Unmarshal(rawItems, &items); err != nil || items == nil {
				return nil, fmt.Errorf("group %q, kind %q in %s must be an array of selectors", name, kindName, path)
			}
			for _, item := range items {
				if err := validateGroupSelectorForKind(name, normalized, item); err != nil {
					return nil, err
				}
			}
			kinds.set(normalized, items)
		}
		store.groups[name] = kinds
	}
	return store, nil
}

func readSkillGroups() (map[string][]string, error) {
	store, err := readSkillGroupStore()
	if err != nil {
		return nil, err
	}
	return store.asSkillMap(), nil
}

func requireSkillGroup(groups map[string][]string, name string) ([]string, error) {
	skills, ok := groups[name]
	if !ok {
		available := make([]string, 0, len(groups))
		for group := range groups {
			available = append(available, group)
		}
		sort.Strings(available)
		return nil, fmt.Errorf("skill group %q not found; available groups: %s", name, strings.Join(available, ", "))
	}
	return skills, nil
}

// resolveGroupItemsStore resolves every member of one group across all of
// its kinds: skills go through resolveSkillsWithForeign (P0/P1 category and
// third-party semantics), every other valid kind goes through
// resolveGenericKind. Each produced item records OwnerGroups: [groupName].
func resolveGroupItemsStore(cfg Config, store *skillGroupStore, name string) ([]LinkItem, error) {
	home, _ := os.UserHomeDir()
	return resolveGroupItemsStoreForHome(home, cfg, store, name)
}

func resolveGroupItemsStoreForHome(home string, cfg Config, store *skillGroupStore, name string) ([]LinkItem, error) {
	kinds, err := store.requireGroup(name)
	if err != nil {
		return nil, err
	}
	var items []LinkItem
	for _, kind := range kinds.kindNames() {
		for _, selector := range kinds.get(kind) {
			var xs []LinkItem
			var err error
			if kind == "skills" {
				xs, err = resolveSkillsWithForeignForHome(home, cfg.SourceRoot, cfg.TargetRoot, selector, cfg.ForeignSkills)
				if err != nil {
					return nil, fmt.Errorf("group %q, Skill %q: %w", name, selector, err)
				}
			} else {
				xs, err = resolveGenericKind(cfg.SourceRoot, cfg.TargetRoot, kind, selector)
				if err != nil {
					return nil, fmt.Errorf("group %q, %s %q: %w", name, kind, selector, err)
				}
			}
			for i := range xs {
				xs[i].OwnerGroups = []string{name}
			}
			items = append(items, xs...)
		}
	}
	return dedupeItems(items)
}

// resolveGroupItems is the legacy skills-only wrapper kept for callers that
// operate on the historical map[string][]string shape.
func resolveGroupItems(cfg Config, groups map[string][]string, name string) ([]LinkItem, error) {
	skills, err := requireSkillGroup(groups, name)
	if err != nil {
		return nil, err
	}
	var items []LinkItem
	for _, skill := range skills {
		xs, err := resolveSkillsWithForeign(cfg.SourceRoot, cfg.TargetRoot, skill, cfg.ForeignSkills)
		if err != nil {
			return nil, fmt.Errorf("group %q, Skill %q: %w", name, skill, err)
		}
		for i := range xs {
			xs[i].OwnerGroups = []string{name}
		}
		items = append(items, xs...)
	}
	return dedupeItems(items)
}

func resolveConfiguredLinks(cfg Config) ([]LinkItem, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return resolveConfiguredLinksForContext(AppContext{HomeDir: home}, cfg)
}

func resolveConfiguredLinksForContext(ctx AppContext, cfg Config) ([]LinkItem, error) {
	home := strings.TrimSpace(ctx.HomeDir)
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	var store *skillGroupStore
	if len(cfg.SkillGroups) > 0 {
		var err error
		store, err = readSkillGroupStoreFromPath(filepath.Join(home, configDirName, skillGroupsFileName))
		if err != nil {
			return nil, err
		}
	}
	return resolveLinksWithGroupsStoreForHome(home, cfg, store)
}

// resolveLinksWithGroupsStore resolves the configured links plus every
// referenced skill group across all of its kinds (multi-kind store form).
func resolveLinksWithGroupsStore(cfg Config, store *skillGroupStore) ([]LinkItem, error) {
	home, _ := os.UserHomeDir()
	return resolveLinksWithGroupsStoreForHome(home, cfg, store)
}

func resolveLinksWithGroupsStoreForHome(home string, cfg Config, store *skillGroupStore) ([]LinkItem, error) {
	items, err := resolveLinkSpecForHome(home, cfg)
	if err != nil {
		return nil, err
	}
	if store == nil {
		return dedupeItems(items)
	}
	for _, name := range cfg.SkillGroups {
		xs, err := resolveGroupItemsStoreForHome(home, cfg, store, name)
		if err != nil {
			return nil, err
		}
		items = append(items, xs...)
	}
	return dedupeItems(items)
}

func cmdImport(args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	opts := newCommonOptions(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s import [options] <group>", appName)
	}
	name := fs.Arg(0)
	explicitTargets, err := opts.resolveCommandTargets()
	if err != nil {
		return err
	}
	gitOverride, err := opts.resolveGitExcludeOverride()
	if err != nil {
		return err
	}
	opts.GitExcludeOverride = gitOverride

	loadImportStore := func() (*skillGroupStore, error) {
		store, err := readSkillGroupStore()
		if err != nil {
			return nil, err
		}
		if _, err := store.requireGroup(name); err != nil {
			return nil, err
		}
		if store.groups[name].isEmpty() {
			return nil, fmt.Errorf("group %q is empty; use apply --prune or sync to remove previously imported links", name)
		}
		return store, nil
	}

	run := func() error {
		store, err := loadImportStore()
		if err != nil {
			return err
		}
		readOpts := *opts
		readOpts.DryRun = true
		cfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		// P2: an explicit --agent/--target selection imports into every
		// selected target; otherwise the effective single target is used.
		importTargets := mergeTargetRoots(explicitTargets)
		if len(importTargets) == 0 {
			if opts.ConfigPath == "" {
				statePath, spErr := currentProjectConfigPath()
				if spErr == nil {
					if configured := sortedConfiguredTargets(statePath); len(configured) > 0 {
						importTargets = configured
					}
				}
				if len(importTargets) == 0 {
					// H4: fresh project — honor global defaultTargets/targetRoot.
					if defaults, derr := defaultTargetSelection(); derr == nil && len(defaults) > 0 {
						importTargets = defaults
					}
				}
			}
			if len(importTargets) == 0 {
				importTargets = []string{cfg.TargetRoot}
			}
		}
		// P2/Med: with an external --config, re-verify EVERY target inside the
		// lock (and before --dry-run prints anything): the pre-lock snapshot
		// may be stale (TOCTOU), and a multi-target dry-run must not emit the
		// first target's output before a later target fails. The full external
		// alias + target-resolution precheck runs once more for all targets.
		if opts.ConfigPath != "" {
			if err := preflightExternalConfigBeforeLock(*opts, false); err != nil {
				return err
			}
			for _, targetRoot := range importTargets {
				if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, targetRoot); err != nil {
					return err
				}
			}
			for _, targetRoot := range importTargets {
				preTargetCfg := cfg
				preTargetCfg.TargetRoot = targetRoot
				preItems, preErr := resolveGroupItemsStore(preTargetCfg, store, name)
				if preErr != nil {
					return preErr
				}
				if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, linkTargetsFromItems(preItems)); err != nil {
					return err
				}
			}
		}
		for _, targetRoot := range importTargets {
			if err := importGroupIntoTarget(*opts, cfg, store, name, targetRoot); err != nil {
				return err
			}
		}
		// P2: refresh the managed info/exclude block after the import.
		if opts.ConfigPath == "" && !opts.DryRun {
			statePath, spErr := currentProjectConfigPath()
			if spErr != nil {
				return spErr
			}
			targets := sortedConfiguredTargets(statePath)
			if len(targets) == 0 {
				targets = importTargets
			}
			projectRoot, prErr := os.Getwd()
			if prErr != nil {
				return prErr
			}
			return syncProjectGitExclude(projectRoot, targets, gitExcludeOverrideForStatePath(statePath, opts.GitExcludeOverride), globalGitExcludeEnabled(), false, opts.GitExcludeOverride)
		}
		return nil
	}

	// P0 cleanup: preflight external --config before reading it, even in
	// --dry-run mode, so aliasing configs fail with zero side effects.
	if err := preflightExternalConfigBeforeLock(*opts, false); err != nil {
		return err
	}
	if opts.DryRun {
		return run()
	}
	if opts.ConfigPath != "" {
		store, err := loadImportStore()
		if err != nil {
			return err
		}
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		if preCfg.SourceRoot != "" {
			preCfg.SourceRoot, err = absoluteCleanPath(preCfg.SourceRoot)
			if err != nil {
				return err
			}
		}
		// High-3: one unified pre-lock pass over EVERY affected target — the
		// ~/.agstow tree/lock-path preflight plus, per target, the link target
		// paths this import will create. Nothing is written (and no .state.lock
		// is created) until all targets pass.
		if err := preflightExternalConfigForAllTargets(*opts, false, func(targetRoot string) ([]string, error) {
			preTargetCfg := preCfg
			preTargetCfg.TargetRoot = targetRoot
			preItems, err := resolveGroupItemsStore(preTargetCfg, store, name)
			if err != nil {
				return nil, err
			}
			return linkTargetsFromItems(preItems), nil
		}); err != nil {
			return err
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// Global lock ordering invariant: always acquire skill-groups lock BEFORE
	// the per-project state lock.
	return withStateLock(skillGroupsStateLockFileName, func() error {
		return withProjectStateLock(cwd, run)
	})
}

// importGroupIntoTarget performs the legacy single-target import body for
// exactly one target root; the P2 fan-out calls it once per selected target.
func importGroupIntoTarget(opts Options, effectiveCfg Config, store *skillGroupStore, name, targetRoot string) error {
	// C3: the conflict pre-check must see THIS target's own persisted
	// declarations, never the first-target projection carried by
	// effectiveCfg. Non---config mode therefore builds a per-target config
	// from the global baseline deep-copied with the target's own view
	// (Links and SkillGroups included) before resolving links.
	var cfg Config
	if opts.ConfigPath != "" {
		cfg = effectiveCfg
	} else {
		var err error
		cfg, err = globalBaselineConfig()
		if err != nil {
			return err
		}
		statePath, statePathErr := currentProjectConfigPath()
		if statePathErr != nil {
			return statePathErr
		}
		view, viewErr := readProjectConfigView(statePath)
		if viewErr == nil {
			if t, ok := configForViewTarget(view, targetRoot); ok {
				mergeTargetConfig(&cfg, t)
			}
		} else if !errors.Is(viewErr, os.ErrNotExist) {
			return viewErr
		}
		cfg.SourceRoot = effectiveCfg.SourceRoot
		cfg.Proxy = effectiveCfg.Proxy
	}
	cfg.TargetRoot = targetRoot
	if err := ensureCurrentProjectTargetCompatible(targetRoot); err != nil {
		return err
	}
	if opts.ConfigPath != "" {
		if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, targetRoot); err != nil {
			return err
		}
	}
	if cfg.SourceRoot != "" {
		var err error
		cfg.SourceRoot, err = absoluteCleanPath(cfg.SourceRoot)
		if err != nil {
			return err
		}
	}
	cfg.SkillGroups = appendUnique(cfg.SkillGroups, name)
	// Check conflicts with every referenced group and explicit selection, but
	// import only the requested group. Other assets are left untouched.
	if _, err := resolveLinksWithGroupsStore(cfg, store); err != nil {
		return err
	}
	items, err := resolveGroupItemsStore(cfg, store, name)
	if err != nil {
		return err
	}
	runOpts := opts
	runOpts.TargetRoot = targetRoot
	if opts.ConfigPath != "" {
		if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, linkTargetsFromItems(items)); err != nil {
			return err
		}
	}
	if err := preflightLinkItems(items, runOpts); err != nil {
		return err
	}
	if opts.DryRun {
		_, err := linkItemsDryRun(items, runOpts)
		return err
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	// P2: never build managed state from the first-target projection.
	// Start from the global baseline and overlay this target's persisted
	// view so sibling targets never bleed into each other.
	managed, err := globalBaselineConfig()
	if err != nil {
		return err
	}
	if view, viewErr := readProjectConfigView(statePath); viewErr == nil {
		if t, ok := configForViewTarget(view, targetRoot); ok {
			mergeTargetConfig(&managed, t)
		}
	} else if !errors.Is(viewErr, os.ErrNotExist) {
		return viewErr
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	managed.ProjectRoot, err = canonicalAbsolutePath(root)
	if err != nil {
		return err
	}
	managed.SkillGroups = appendUnique(managed.SkillGroups, name)
	// Pin the effective roots so batch sync does not depend on its caller's
	// directory or a later change to global defaults.
	managed.TargetRoot = targetRoot
	managed.SourceRoot = cfg.SourceRoot
	priorLockSnap, err := snapshotLockFile(targetRoot)
	if err != nil {
		return err
	}
	lock, err := readLock(targetRoot)
	if err != nil {
		return err
	}
	opLog := &linkOpLog{}
	if _, err := applyLinksToLock(items, runOpts, &lock, opLog, ownershipMerge); err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	if len(items) > 0 {
		if err := writeLock(targetRoot, lock); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}
	if err := writeManagedTargetState(statePath, managed); err != nil {
		lockRbErr := restoreLockSnapshot(priorLockSnap)
		linkRbErr := opLog.rollback()
		return errors.Join(err, lockRbErr, linkRbErr)
	}
	if err := opLog.commit(); err != nil {
		return err
	}
	fmt.Printf("imported group %q (%d item(s))\n", name, len(items))
	return nil
}

func cmdUnimport(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{
		"target": true,
		"agent":  true,
	})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("unimport", flag.ContinueOnError)
	targetFlag := fs.String("target", "", "target root; defaults to every target subscribed to the group")
	var agents stringSliceFlag
	fs.Var(&agents, "agent", "target agent(s), repeatable or comma-separated: claude, agents, codex, cursor, gemini, copilot")
	dryRun := fs.Bool("dry-run", false, "preview removals without changing files")
	gitExclude := fs.Bool("git-exclude", false, "force-enable managed info/exclude updates")
	noGitExclude := fs.Bool("no-git-exclude", false, "disable managed info/exclude updates")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s unimport [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--dry-run] <group>", appName)
	}
	name := fs.Arg(0)
	explicitTargets, err := expandAgentFlag(agents.values)
	if err != nil {
		return err
	}
	gitOverride, err := parseGitExcludeFlags(*gitExclude, *noGitExclude)
	if err != nil {
		return err
	}

	run := func() error {
		statePath, err := currentProjectConfigPath()
		if err != nil {
			return err
		}
		persistedCfg, _, exists, err := loadPersistedProjectConfig()
		if err != nil {
			return err
		}
		// P2 (C2): presence of the group in a multi-target (v2) project is
		// judged from the per-target view, never from the first-target
		// projection in `managed`.
		subscribedAnywhere := exists && stringSliceContains(persistedCfg.SkillGroups, name)
		if statePath != "" {
			if view, viewErr := readProjectConfigView(statePath); viewErr == nil && view.SchemaVersion >= schemaVersion2 {
				for i := range view.Targets {
					if stringSliceContains(view.Targets[i].SkillGroups, name) {
						subscribedAnywhere = true
						break
					}
				}
			}
		}
		if !subscribedAnywhere {
			current := append([]string(nil), persistedCfg.SkillGroups...)
			if view, viewErr := readProjectConfigView(statePath); viewErr == nil && view.SchemaVersion >= schemaVersion2 && len(view.Targets) > 0 {
				current = nil
				for i := range view.Targets {
					current = appendUnique(current, view.Targets[i].SkillGroups...)
				}
			}
			if len(current) == 0 {
				return fmt.Errorf("skill group %q is not imported in this project (no groups currently imported)", name)
			}
			return fmt.Errorf("skill group %q is not imported in this project; currently imported groups: %s", name, strings.Join(current, ", "))
		}

		subscribedTarget := persistedCfg.TargetRoot
		// P2: v2 records keep per-target subscriptions; honor an explicit
		// --agent/--target selection, and with no explicit selection unimport
		// from EVERY configured target subscribed to the group.
		view, viewErr := readProjectConfigView(statePath)
		if viewErr == nil && view.SchemaVersion >= schemaVersion2 {
			var unimportTargets []string
			if len(explicitTargets) > 0 || *targetFlag != "" {
				unimportTargets = mergeTargetRoots(explicitTargets)
				if *targetFlag != "" {
					requested := filepath.Clean(expandVars(*targetFlag))
					if requested == "." || requested == "" {
						requested = defaultTargetRoot
					}
					unimportTargets = mergeTargetRoots(unimportTargets, []string{requested})
				}
				for _, requested := range unimportTargets {
					if viewTarget(view, requested) == nil {
						configured := make([]string, 0, len(view.Targets))
						for i := range view.Targets {
							configured = append(configured, view.Targets[i].TargetRoot)
						}
						return fmt.Errorf("targetRoot %q does not match project's subscribed targets %s for group %q", requested, strings.Join(configured, ", "), name)
					}
				}
			} else {
				for i := range view.Targets {
					if stringSliceContains(view.Targets[i].SkillGroups, name) {
						unimportTargets = mergeTargetRoots(unimportTargets, []string{view.Targets[i].TargetRoot})
					}
				}
			}
			if len(unimportTargets) == 0 {
				unimportTargets = []string{subscribedTarget}
			}
			for _, targetRoot := range unimportTargets {
				if err := unimportGroupFromTarget(statePath, view, persistedCfg, name, targetRoot, *dryRun); err != nil {
					return err
				}
			}
			if !*dryRun {
				projectRoot, prErr := os.Getwd()
				if prErr != nil {
					return prErr
				}
				refresh := mergeTargetRoots(unimportTargets, sortedConfiguredTargets(statePath))
				return syncProjectGitExclude(projectRoot, refresh, gitExcludeOverrideForStatePath(statePath, gitOverride), globalGitExcludeEnabled(), false, gitOverride)
			}
			return nil
		}
		if *targetFlag != "" {
			requestedTarget := filepath.Clean(expandVars(*targetFlag))
			if requestedTarget == "." || requestedTarget == "" {
				requestedTarget = defaultTargetRoot
			}
			if !sameTargetPath(requestedTarget, subscribedTarget) {
				return fmt.Errorf("targetRoot %q does not match project's subscribed targetRoot %q for group %q", requestedTarget, subscribedTarget, name)
			}
		}
		// H5: the v1 branch must honor explicit --agent/--target selection
		// too. A requested target that does not match the v1 record's bound
		// target must fail loudly as "not subscribed" — never silently
		// unimport from the bound target.
		if len(explicitTargets) > 0 || *targetFlag != "" {
			requested := mergeTargetRoots(explicitTargets)
			if *targetFlag != "" {
				requestedTarget := filepath.Clean(expandVars(*targetFlag))
				if requestedTarget == "." || requestedTarget == "" {
					requestedTarget = defaultTargetRoot
				}
				requested = mergeTargetRoots(requested, []string{requestedTarget})
			}
			for _, requestedTarget := range requested {
				if !sameTargetPath(requestedTarget, subscribedTarget) {
					return fmt.Errorf("skill group %q is not imported for target %q in this project (v1 record binds target %q)", name, requestedTarget, subscribedTarget)
				}
			}
		}
		if err := unimportGroupFromTarget(statePath, view, persistedCfg, name, subscribedTarget, *dryRun); err != nil {
			return err
		}
		if !*dryRun {
			// H5: keep info/exclude in sync after the v1 unimport, mirroring
			// the v2 branch.
			projectRoot, prErr := os.Getwd()
			if prErr != nil {
				return prErr
			}
			refresh := mergeTargetRoots([]string{subscribedTarget}, sortedConfiguredTargets(statePath))
			return syncProjectGitExclude(projectRoot, refresh, gitExcludeOverrideForStatePath(statePath, gitOverride), globalGitExcludeEnabled(), false, gitOverride)
		}
		return nil
	}

	if *dryRun {
		return run()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	// Global lock ordering invariant: always acquire skill-groups lock BEFORE
	// the per-project state lock.
	return withStateLock(skillGroupsStateLockFileName, func() error {
		return withProjectStateLock(cwd, run)
	})
}

// unimportGroupFromTarget removes one imported group's ownership from a single
// target's declarations and lock. v2 records call it once per selected target;
// v1 records call it once with the subscribed target.
func unimportGroupFromTarget(statePath string, view projectViewState, persistedCfg Config, name, targetRoot string, dryRun bool) error {
	managed, ok := configForViewTarget(view, targetRoot)
	if !ok {
		return fmt.Errorf("target %q is not configured in this project", targetRoot)
	}
	if !stringSliceContains(managed.SkillGroups, name) {
		return fmt.Errorf("skill group %q is not imported for target %q in this project", name, targetRoot)
	}
	subscribedTarget := targetRoot
	if clean := filepath.Clean(targetRoot); clean == "." || clean == "" {
		subscribedTarget = defaultTargetRoot
	}

	remainingGroups := make([]string, 0, len(managed.SkillGroups))
	for _, g := range managed.SkillGroups {
		if g != name {
			remainingGroups = append(remainingGroups, g)
		}
	}

	groupStore, err := readSkillGroupStore()
	if err != nil {
		return err
	}

	keepCfg := Config{TargetRoot: defaultTargetRoot}
	globalPath, err := globalConfigPath()
	if err != nil {
		return err
	}
	if gc, ok, err := readConfigIfExists(globalPath); err != nil {
		return err
	} else if ok {
		keepCfg = mergeConfig(keepCfg, gc)
		keepCfg.ForeignSkills = append([]ForeignSkillRepository(nil), gc.ForeignSkills...)
	}
	managedWithoutGroup := managed
	if len(remainingGroups) == 0 {
		managedWithoutGroup.SkillGroups = nil
	} else {
		managedWithoutGroup.SkillGroups = remainingGroups
	}
	keepCfg = mergeConfig(keepCfg, managedWithoutGroup)
	keepCfg.SourceRoot = persistedCfg.SourceRoot
	keepCfg.TargetRoot = subscribedTarget

	keep := map[string]struct{}{}
	if len(keepCfg.SkillGroups) > 0 || !isEmptyLinks(keepCfg.Links) {
		keepItems, err := resolveLinksWithGroupsStore(keepCfg, groupStore)
		if err != nil {
			return err
		}
		keep = linkTargetSet(keepItems)
	}

	lock, err := readLock(subscribedTarget)
	if err != nil {
		return err
	}

	// Legacy fallback: only consult current group members for entries that
	// have no recorded ownership provenance (neither OwnerGroups nor DirectOwner).
	needsLegacyFallback := false
	for _, e := range lock.Entries {
		if len(e.OwnerGroups) == 0 && !e.DirectOwner {
			needsLegacyFallback = true
			break
		}
	}
	legacyGroupTargets := map[string]struct{}{}
	if needsLegacyFallback {
		// H5: the legacy fallback must resolve the group against THIS
		// target's own view config, never the first-target projection in
		// persistedCfg.
		targetCfg, cfgErr := globalBaselineConfig()
		if cfgErr != nil {
			return cfgErr
		}
		if t, ok := configForViewTarget(view, targetRoot); ok {
			mergeTargetConfig(&targetCfg, t)
		}
		targetCfg.SourceRoot = persistedCfg.SourceRoot
		targetCfg.TargetRoot = subscribedTarget
		groupItems, err := resolveGroupItemsStore(targetCfg, groupStore, name)
		if err != nil {
			return err
		}
		legacyGroupTargets = linkTargetSet(groupItems)
	}

	nextLock := cloneLock(lock)
	var toRemove []LockEntry
	removedTargets := map[string]struct{}{}
	lockMetadataChanged := false
	for i := range nextLock.Entries {
		e := &nextLock.Entries[i]
		key := lockTargetKey(e.Target)
		inRecordedGroup := stringSliceContains(e.OwnerGroups, name)
		legacyOwned := !inRecordedGroup && len(e.OwnerGroups) == 0 && !e.DirectOwner
		if legacyOwned {
			_, legacyOwned = legacyGroupTargets[key]
		}
		if !inRecordedGroup && !legacyOwned {
			continue
		}

		var remainingOwners []string
		for _, og := range e.OwnerGroups {
			if og != name {
				remainingOwners = append(remainingOwners, og)
			}
		}
		_, inKeep := keep[key]
		if len(remainingOwners) == 0 && !e.DirectOwner && !inKeep {
			toRemove = append(toRemove, *e)
			removedTargets[key] = struct{}{}
		} else if inRecordedGroup {
			e.OwnerGroups = remainingOwners
			lockMetadataChanged = true
		}
	}

	for _, e := range toRemove {
		if _, err := checkLinkRemoval(subscribedTarget, e); err != nil {
			return err
		}
	}

	if dryRun {
		for _, e := range toRemove {
			if err := removeLink(subscribedTarget, e, true); err != nil {
				return err
			}
		}
		fmt.Printf("dry-run: would unimport group %q\n", name)
		return nil
	}

	nextLock.removeTargets(removedTargets)
	if err := prepareLockForWrite(subscribedTarget, &nextLock); err != nil {
		return err
	}
	priorLockSnap, err := snapshotLockFile(subscribedTarget)
	if err != nil {
		return err
	}

	opLog := &linkOpLog{}
	for _, e := range toRemove {
		if err := stageRemoveLinkWithLog(subscribedTarget, e, opLog); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}
	if len(toRemove) > 0 || lockMetadataChanged {
		if err := writeLock(subscribedTarget, nextLock); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}

	if len(remainingGroups) == 0 {
		managed.SkillGroups = nil
	} else {
		managed.SkillGroups = remainingGroups
	}
	root, err := os.Getwd()
	if err != nil {
		lockRbErr := restoreLockSnapshot(priorLockSnap)
		linkRbErr := opLog.rollback()
		return errors.Join(err, lockRbErr, linkRbErr)
	}
	managed.ProjectRoot, err = canonicalAbsolutePath(root)
	if err != nil {
		lockRbErr := restoreLockSnapshot(priorLockSnap)
		linkRbErr := opLog.rollback()
		return errors.Join(err, lockRbErr, linkRbErr)
	}
	if err := writeManagedTargetState(statePath, managed); err != nil {
		lockRbErr := restoreLockSnapshot(priorLockSnap)
		linkRbErr := opLog.rollback()
		return errors.Join(err, lockRbErr, linkRbErr)
	}
	if err := opLog.commit(); err != nil {
		return err
	}
	fmt.Printf("unimported group %q\n", name)
	return nil
}

func cmdGroup(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: %s group <list|show|add|remove|delete> ...", appName)
	}
	switch args[0] {
	case "list", "ls":
		return cmdGroupList(args[1:])
	case "show":
		return cmdGroupShow(args[1:])
	case "add":
		return cmdGroupAdd(args[1:])
	case "remove", "rm":
		return cmdGroupRemove(args[1:])
	case "delete", "del":
		return cmdGroupDelete(args[1:])
	default:
		return fmt.Errorf("unknown group subcommand %q; usage: %s group <list|show|add|remove|delete> ...", args[0], appName)
	}
}

func cmdGroupList(args []string) error {
	fs := flag.NewFlagSet("group list", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: %s group list", appName)
	}
	store, exists, err := readSkillGroupStoreIfExists()
	if err != nil {
		return err
	}
	if !exists || len(store.groups) == 0 {
		fmt.Printf("no skill groups defined; create one with `%s group add <group> [selector...]`\n", appName)
		return nil
	}
	names := make([]string, 0, len(store.groups))
	for name := range store.groups {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		kinds := store.groups[name]
		var parts []string
		for _, kind := range kinds.kindNames() {
			parts = append(parts, fmt.Sprintf("%d %s", len(kinds.get(kind)), kind))
		}
		if len(parts) == 0 {
			parts = []string{"0 skills"}
		}
		fmt.Printf("%-24s %s\n", name, strings.Join(parts, ", "))
	}
	return nil
}

func cmdGroupShow(args []string) error {
	fs := flag.NewFlagSet("group show", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s group show <group>", appName)
	}
	name := fs.Arg(0)
	store, err := readSkillGroupStore()
	if err != nil {
		return err
	}
	kinds, err := store.requireGroup(name)
	if err != nil {
		return err
	}
	projects, err := findProjectsReferencingGroup(name)
	if err != nil {
		return err
	}

	fmt.Printf("Group: %s\n", name)
	for _, kind := range kinds.kindNames() {
		items := kinds.get(kind)
		title := kind
		if kind == "skills" {
			title = "Skills"
		}
		fmt.Printf("%s:\n", title)
		if len(items) == 0 {
			fmt.Println("  (none)")
			continue
		}
		for _, s := range items {
			fmt.Printf("  - %s\n", s)
		}
	}
	fmt.Println("Projects:")
	if len(projects) == 0 {
		fmt.Println("  (none)")
	} else {
		for _, p := range projects {
			fmt.Printf("  - %s\n", p)
		}
	}
	return nil
}

func cmdGroupAdd(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{"kind": true})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("group add", flag.ContinueOnError)
	noValidate := fs.Bool("no-validate", false, "skip validating selectors against sourceRoot and remote skills")
	kind := fs.String("kind", "skills", "asset kind to extend: skills, rules, agents, commands, ...")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: %s group add [--kind <kind>] [--no-validate] <group> <item...>", appName)
	}
	name := rest[0]
	selectors := rest[1:]
	kindName := normalizeKind(*kind)
	if err := validateKindName(kindName); err != nil {
		return err
	}
	if err := validateGroupName(name); err != nil {
		return err
	}
	for _, sel := range selectors {
		if err := validateGroupSelectorForKind(name, kindName, sel); err != nil {
			return err
		}
	}

	return withStateLock(skillGroupsStateLockFileName, func() error {
		store, _, err := readSkillGroupStoreIfExists()
		if err != nil {
			return err
		}
		kinds, exists := store.groups[name]
		if !exists {
			kinds = newSkillGroupKinds()
		}
		updated := appendUnique(kinds.get(kindName), selectors...)
		if updated == nil {
			updated = []string{}
		}

		if !*noValidate && len(updated) > 0 {
			globalPath, err := globalConfigPath()
			if err != nil {
				return err
			}
			globalCfg, _, err := readConfigIfExists(globalPath)
			if err != nil {
				return err
			}
			srcRoot := strings.TrimSpace(globalCfg.SourceRoot)
			if srcRoot != "" {
				srcRoot, err = absoluteCleanPath(srcRoot)
				if err != nil {
					return err
				}
			}
			var mergedItems []LinkItem
			for _, sel := range updated {
				if kindName == "skills" {
					parts, _, err := parseRelativeSelectorSegments(sel, true)
					if err != nil {
						return fmt.Errorf("group %q, Skill %q: %w", name, sel, err)
					}
					if len(parts) > 0 && parts[0] == "third-party" {
						if len(globalCfg.ForeignSkills) == 0 {
							return fmt.Errorf("group %q, Skill %q: no remote skill repositories configured", name, sel)
						}
						if len(parts) >= 2 && !configuredRemoteRepository(globalCfg.ForeignSkills, parts[1]) {
							return fmt.Errorf("group %q, Skill %q: remote repository %q is not configured", name, sel, parts[1])
						}
					}
					xs, err := resolveSkillsWithForeign(srcRoot, defaultTargetRoot, sel, globalCfg.ForeignSkills)
					if err != nil {
						return fmt.Errorf("group %q, Skill %q: %w", name, sel, err)
					}
					mergedItems = append(mergedItems, xs...)
					continue
				}
				xs, err := resolveGenericKind(srcRoot, defaultTargetRoot, kindName, sel)
				if err != nil {
					return fmt.Errorf("group %q, %s %q: %w", name, kindName, sel, err)
				}
				mergedItems = append(mergedItems, xs...)
			}
			if _, err := dedupeItems(mergedItems); err != nil {
				return fmt.Errorf("group %q: %w", name, err)
			}
		}

		kinds.set(kindName, updated)
		store.groups[name] = kinds
		if err := writeSkillGroupStore(store); err != nil {
			return err
		}
		total := 0
		for _, kind := range store.groups[name].kindNames() {
			total += len(store.groups[name].get(kind))
		}
		if !exists {
			fmt.Printf("created group %q (%d item(s))\n", name, total)
		} else {
			fmt.Printf("updated group %q (%d item(s))\n", name, total)
		}
		projects, err := findProjectsReferencingGroup(name)
		if err == nil && len(projects) > 0 {
			fmt.Printf("run `%s sync %s` to update %d subscribed project(s)\n", appName, name, len(projects))
		}
		return nil
	})
}

func cmdGroupRemove(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{"kind": true})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("group remove", flag.ContinueOnError)
	kind := fs.String("kind", "skills", "asset kind to remove from: skills, rules, agents, commands, ...")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: %s group remove [--kind <kind>] <group> <item...>", appName)
	}
	name := rest[0]
	toRemove := rest[1:]
	kindName := normalizeKind(*kind)
	if err := validateKindName(kindName); err != nil {
		return err
	}
	return withStateLock(skillGroupsStateLockFileName, func() error {
		store, err := readSkillGroupStore()
		if err != nil {
			return err
		}
		kinds, ok := store.groups[name]
		if !ok {
			if _, grpErr := store.requireGroup(name); grpErr != nil {
				return grpErr
			}
		}
		items := kinds.get(kindName)
		removeSet := map[string]struct{}{}
		var missing []string
		for _, sel := range toRemove {
			if !stringSliceContains(items, sel) {
				missing = appendUnique(missing, sel)
			}
			removeSet[sel] = struct{}{}
		}
		if len(missing) > 0 {
			return fmt.Errorf("selector(s) not found in group %q (%s): %s", name, kindName, strings.Join(missing, ", "))
		}
		remaining := make([]string, 0, len(items))
		for _, sel := range items {
			if _, ok := removeSet[sel]; !ok {
				remaining = append(remaining, sel)
			}
		}
		kinds.set(kindName, remaining)
		store.groups[name] = kinds
		if err := writeSkillGroupStore(store); err != nil {
			return err
		}
		fmt.Printf("removed %d %s selector(s) from group %q (%d remaining)\n", len(toRemove), kindName, name, len(remaining))
		fmt.Printf("run `%s sync %s` to update subscribed projects\n", appName, name)
		return nil
	})
}

func cmdGroupDelete(args []string) error {
	fs := flag.NewFlagSet("group delete", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s group delete <group>", appName)
	}
	name := fs.Arg(0)
	return withStateLock(skillGroupsStateLockFileName, func() error {
		store, err := readSkillGroupStore()
		if err != nil {
			return err
		}
		if _, grpErr := store.requireGroup(name); grpErr != nil {
			return grpErr
		}
		projects, err := findProjectsReferencingGroup(name)
		if err != nil {
			return err
		}
		if len(projects) > 0 {
			return fmt.Errorf(
				"cannot delete group %q because it is subscribed by %d project(s): %s; run `%s unimport %s` in each project first",
				name,
				len(projects),
				strings.Join(projects, ", "),
				appName,
				name,
			)
		}
		delete(store.groups, name)
		if err := writeSkillGroupStore(store); err != nil {
			return err
		}
		fmt.Printf("deleted group %q\n", name)
		return nil
	})
}

func findProjectsReferencingGroup(name string) ([]string, error) {
	globalPath, err := globalConfigPath()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(filepath.Dir(globalPath), projectsDirName)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var projects []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		stateDir := filepath.Join(root, entry.Name())
		statePath := filepath.Join(stateDir, configFileName)
		cfg, exists, err := readConfigIfExists(statePath)
		if err != nil {
			return nil, err
		}
		if !exists || !projectSubscribesToGroup(statePath, cfg, name) {
			continue
		}
		label := cfg.ProjectRoot
		if strings.TrimSpace(label) == "" {
			label = stateDir
		}
		projects = append(projects, label)
	}
	sort.Strings(projects)
	return projects, nil
}

// projectSubscribesToGroup reports whether a project (given its on-disk
// state file and projected legacy config) subscribes to the group anywhere:
// v1 files subscribe through the top-level skillGroups list, v2 files through
// any target's skillGroups.
func projectSubscribesToGroup(statePath string, cfg Config, name string) bool {
	if stringSliceContains(cfg.SkillGroups, name) {
		return true
	}
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return false
	}
	for i := range view.Targets {
		if stringSliceContains(view.Targets[i].SkillGroups, name) {
			return true
		}
	}
	return false
}

func cmdSync(args []string) error {
	reordered, err := reorderFlags(args, nil)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview all affected projects without changing files")
	gitExclude := fs.Bool("git-exclude", false, "force-enable managed info/exclude updates")
	noGitExclude := fs.Bool("no-git-exclude", false, "disable managed info/exclude updates")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s sync [--git-exclude|--no-git-exclude] [--dry-run] <group>", appName)
	}
	name := fs.Arg(0)
	gitOverride, err := parseGitExcludeFlags(*gitExclude, *noGitExclude)
	if err != nil {
		return err
	}
	run := func() error {
		groupStore, err := readSkillGroupStore()
		if err != nil {
			return err
		}
		if _, err := groupStore.requireGroup(name); err != nil {
			return err
		}
		globalPath, err := globalConfigPath()
		if err != nil {
			return err
		}
		root := filepath.Join(filepath.Dir(globalPath), projectsDirName)
		entries, err := os.ReadDir(root)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		synced, skipped, failed := 0, 0, 0
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			stateDir := filepath.Join(root, entry.Name())
			statePath := filepath.Join(stateDir, configFileName)
			cfg, exists, err := readConfigIfExists(statePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: %v\n", stateDir, err)
				failed++
				continue
			}
			if !exists || !projectSubscribesToGroup(statePath, cfg, name) {
				continue
			}
			if !filepath.IsAbs(cfg.ProjectRoot) {
				fmt.Fprintf(os.Stderr, "FAILED %s: missing absolute projectRoot; run %s import in the project again\n", stateDir, appName)
				failed++
				continue
			}
			info, err := os.Stat(cfg.ProjectRoot)
			if os.IsNotExist(err) || err == nil && !info.IsDir() {
				fmt.Println("SKIP missing project:", cfg.ProjectRoot)
				skipped++
				continue
			}
			if err == nil {
				var expected string
				expected, err = projectStateDir(cfg.ProjectRoot)
				if err == nil && filepath.Clean(expected) != filepath.Clean(stateDir) {
					err = errors.New("projectRoot does not match its registered project identity")
				}
			}
			if err == nil {
				fmt.Println("SYNC", cfg.ProjectRoot)
				err = syncProject(cfg.ProjectRoot, gitOverride, *dryRun)
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: %v\n", cfg.ProjectRoot, err)
				failed++
				continue
			}
			synced++
		}
		fmt.Printf("sync group %q: synced=%d skipped=%d failed=%d dry-run=%t\n", name, synced, skipped, failed, *dryRun)
		if failed > 0 {
			return fmt.Errorf("could not sync %d project(s); see failures above", failed)
		}
		return nil
	}
	if *dryRun {
		return run()
	}
	// Acquire global skill-groups lock BEFORE each project lock acquired inside syncProject -> cmdApply.
	return withStateLock(skillGroupsStateLockFileName, run)
}

func syncProject(root string, gitOverride *bool, dryRun bool) error {
	ctx, err := newAppContextForProject(root)
	if err != nil {
		return err
	}
	args := []string{"--prune"}
	if gitOverride != nil {
		if *gitOverride {
			args = append(args, "--git-exclude")
		} else {
			args = append(args, "--no-git-exclude")
		}
	}
	if dryRun {
		args = append(args, "--dry-run")
	}
	return cmdApplyWithContext(ctx, args)
}

func linkTargetSet(items []LinkItem) map[string]struct{} {
	keep := map[string]struct{}{}
	for _, item := range items {
		keep[lockTargetKey(item.Target)] = struct{}{}
	}
	return keep
}
