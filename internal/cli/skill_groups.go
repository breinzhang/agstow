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
	Groups map[string][]string `json:"groups"`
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
		data, err := json.MarshalIndent(skillGroupConfig{Groups: map[string][]string{}}, "", "  ")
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

func writeSkillGroups(groups map[string][]string) error {
	path, err := skillGroupsPath()
	if err != nil {
		return err
	}
	normalized := make(map[string][]string, len(groups))
	for name, skills := range groups {
		if len(skills) == 0 {
			normalized[name] = []string{}
		} else {
			normalized[name] = append([]string(nil), skills...)
		}
	}
	data, err := json.MarshalIndent(skillGroupConfig{Groups: normalized}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0600)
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

func readSkillGroups() (map[string][]string, error) {
	path, err := skillGroupsPath()
	if err != nil {
		return nil, err
	}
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
	groups := map[string][]string{}
	for name, raw := range rawGroups {
		if err := validateGroupName(name); err != nil {
			return nil, fmt.Errorf("invalid group name %q in %s", name, path)
		}
		var skills []string
		if err := json.Unmarshal(raw, &skills); err != nil || skills == nil {
			return nil, fmt.Errorf("group %q in %s must be an array of Skill selectors (use [] for an empty group)", name, path)
		}
		for _, skill := range skills {
			if err := validateSkillSelector(name, skill); err != nil {
				return nil, err
			}
		}
		groups[name] = skills
	}
	return groups, nil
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
	var groups map[string][]string
	if len(cfg.SkillGroups) > 0 {
		var err error
		groups, err = readSkillGroups()
		if err != nil {
			return nil, err
		}
	}
	return resolveLinksWithGroups(cfg, groups)
}

func resolveLinksWithGroups(cfg Config, groups map[string][]string) ([]LinkItem, error) {
	items, err := resolveLinkSpec(cfg)
	if err != nil {
		return nil, err
	}
	for _, name := range cfg.SkillGroups {
		xs, err := resolveGroupItems(cfg, groups, name)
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

	run := func() error {
		groups, err := readSkillGroups()
		if err != nil {
			return err
		}
		skills, err := requireSkillGroup(groups, name)
		if err != nil {
			return err
		}
		if len(skills) == 0 {
			return fmt.Errorf("skill group %q is empty; use apply --prune or sync to remove previously imported links", name)
		}
		readOpts := *opts
		readOpts.DryRun = true
		cfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		if err := ensureCurrentProjectTargetCompatible(cfg.TargetRoot); err != nil {
			return err
		}
		if opts.ConfigPath != "" {
			if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, cfg.TargetRoot); err != nil {
				return err
			}
		}
		if cfg.SourceRoot != "" {
			cfg.SourceRoot, err = absoluteCleanPath(cfg.SourceRoot)
			if err != nil {
				return err
			}
		}
		cfg.SkillGroups = appendUnique(cfg.SkillGroups, name)
		// Check conflicts with every referenced group and explicit selection, but
		// import only the requested group. Other assets are left untouched.
		if _, err := resolveLinksWithGroups(cfg, groups); err != nil {
			return err
		}
		items, err := resolveGroupItems(cfg, groups, name)
		if err != nil {
			return err
		}
		opts.TargetRoot = cfg.TargetRoot
		if opts.ConfigPath != "" {
			if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, linkTargetsFromItems(items)); err != nil {
				return err
			}
		}
		if err := preflightLinkItems(items, *opts); err != nil {
			return err
		}
		if opts.DryRun {
			_, err := linkItemsDryRun(items, *opts)
			return err
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			return err
		}
		managed, _, err := readConfigIfExists(statePath)
		if err != nil {
			return err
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
		managed.TargetRoot = cfg.TargetRoot
		managed.SourceRoot = cfg.SourceRoot
		priorLockSnap, err := snapshotLockFile(cfg.TargetRoot)
		if err != nil {
			return err
		}
		lock, err := readLock(cfg.TargetRoot)
		if err != nil {
			return err
		}
		opLog := &linkOpLog{}
		if _, err := applyLinksToLock(items, *opts, &lock, opLog, ownershipMerge); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
		if len(items) > 0 {
			if err := writeLock(cfg.TargetRoot, lock); err != nil {
				rbErr := opLog.rollback()
				return errors.Join(err, rbErr)
			}
		}
		if err := writeConfigFile(statePath, managed); err != nil {
			lockRbErr := restoreLockSnapshot(priorLockSnap)
			linkRbErr := opLog.rollback()
			return errors.Join(err, lockRbErr, linkRbErr)
		}
		if err := opLog.commit(); err != nil {
			return err
		}
		fmt.Printf("imported group %q (%d Skills)\n", name, len(items))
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
		groups, err := readSkillGroups()
		if err != nil {
			return err
		}
		skills, err := requireSkillGroup(groups, name)
		if err != nil {
			return err
		}
		if len(skills) == 0 {
			return fmt.Errorf("skill group %q is empty; use apply --prune or sync to remove previously imported links", name)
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
		preItems, err := resolveGroupItems(preCfg, groups, name)
		if err != nil {
			return err
		}
		if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, linkTargetsFromItems(preItems)); err != nil {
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

func cmdUnimport(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{
		"target": true,
	})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("unimport", flag.ContinueOnError)
	targetFlag := fs.String("target", "", "target root; defaults to configured targetRoot or .claude")
	dryRun := fs.Bool("dry-run", false, "preview removals without changing files")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s unimport [--target .claude] [--dry-run] <group>", appName)
	}
	name := fs.Arg(0)

	run := func() error {
		statePath, err := currentProjectConfigPath()
		if err != nil {
			return err
		}
		persistedCfg, managed, exists, err := loadPersistedProjectConfig()
		if err != nil {
			return err
		}
		if !exists || !stringSliceContains(managed.SkillGroups, name) {
			if len(managed.SkillGroups) == 0 {
				return fmt.Errorf("skill group %q is not imported in this project (no groups currently imported)", name)
			}
			return fmt.Errorf("skill group %q is not imported in this project; currently imported groups: %s", name, strings.Join(managed.SkillGroups, ", "))
		}

		subscribedTarget := persistedCfg.TargetRoot
		if *targetFlag != "" {
			requestedTarget := filepath.Clean(expandVars(*targetFlag))
			if requestedTarget == "." || requestedTarget == "" {
				requestedTarget = defaultTargetRoot
			}
			if !sameTargetPath(requestedTarget, subscribedTarget) {
				return fmt.Errorf("targetRoot %q does not match project's subscribed targetRoot %q for group %q", requestedTarget, subscribedTarget, name)
			}
		}

		remainingGroups := make([]string, 0, len(managed.SkillGroups))
		for _, g := range managed.SkillGroups {
			if g != name {
				remainingGroups = append(remainingGroups, g)
			}
		}

		groups, err := readSkillGroups()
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
			keepItems, err := resolveLinksWithGroups(keepCfg, groups)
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
			groupItems, err := resolveGroupItems(persistedCfg, groups, name)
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

		if *dryRun {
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
		if err := writeConfigFile(statePath, managed); err != nil {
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
	groups, exists, err := readSkillGroupsIfExists()
	if err != nil {
		return err
	}
	if !exists || len(groups) == 0 {
		fmt.Printf("no skill groups defined; create one with `%s group add <group> [selector...]`\n", appName)
		return nil
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("%-24s %d skill(s)\n", name, len(groups[name]))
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
	groups, err := readSkillGroups()
	if err != nil {
		return err
	}
	skills, err := requireSkillGroup(groups, name)
	if err != nil {
		return err
	}
	projects, err := findProjectsReferencingGroup(name)
	if err != nil {
		return err
	}

	fmt.Printf("Group: %s\n", name)
	fmt.Println("Skills:")
	if len(skills) == 0 {
		fmt.Println("  (empty)")
	} else {
		for _, s := range skills {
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
	reordered, err := reorderFlags(args, nil)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("group add", flag.ContinueOnError)
	noValidate := fs.Bool("no-validate", false, "skip validating selectors against sourceRoot and remote skills")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: %s group add [--no-validate] <group> [selector...]", appName)
	}
	name := rest[0]
	selectors := rest[1:]
	if err := validateGroupName(name); err != nil {
		return err
	}
	for _, sel := range selectors {
		if err := validateSkillSelector(name, sel); err != nil {
			return err
		}
	}

	return withStateLock(skillGroupsStateLockFileName, func() error {
		groups, _, err := readSkillGroupsIfExists()
		if err != nil {
			return err
		}
		existing, exists := groups[name]
		if !exists {
			existing = []string{}
		}
		updated := appendUnique(existing, selectors...)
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
			}
			if _, err := dedupeItems(mergedItems); err != nil {
				return fmt.Errorf("group %q: %w", name, err)
			}
		}

		groups[name] = updated
		if err := writeSkillGroups(groups); err != nil {
			return err
		}
		if !exists {
			fmt.Printf("created group %q (%d skill(s))\n", name, len(updated))
		} else {
			fmt.Printf("updated group %q (%d skill(s))\n", name, len(updated))
		}
		projects, err := findProjectsReferencingGroup(name)
		if err == nil && len(projects) > 0 {
			fmt.Printf("run `%s sync %s` to update %d subscribed project(s)\n", appName, name, len(projects))
		}
		return nil
	})
}

func cmdGroupRemove(args []string) error {
	fs := flag.NewFlagSet("group remove", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: %s group remove <group> <selector...>", appName)
	}
	name := rest[0]
	toRemove := rest[1:]
	return withStateLock(skillGroupsStateLockFileName, func() error {
		groups, err := readSkillGroups()
		if err != nil {
			return err
		}
		skills, err := requireSkillGroup(groups, name)
		if err != nil {
			return err
		}
		removeSet := map[string]struct{}{}
		var missing []string
		for _, sel := range toRemove {
			if !stringSliceContains(skills, sel) {
				missing = appendUnique(missing, sel)
			}
			removeSet[sel] = struct{}{}
		}
		if len(missing) > 0 {
			return fmt.Errorf("selector(s) not found in group %q: %s", name, strings.Join(missing, ", "))
		}
		remaining := make([]string, 0, len(skills))
		for _, sel := range skills {
			if _, ok := removeSet[sel]; !ok {
				remaining = append(remaining, sel)
			}
		}
		groups[name] = remaining
		if err := writeSkillGroups(groups); err != nil {
			return err
		}
		fmt.Printf("removed %d selector(s) from group %q (%d remaining)\n", len(toRemove), name, len(remaining))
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
		groups, err := readSkillGroups()
		if err != nil {
			return err
		}
		if _, err := requireSkillGroup(groups, name); err != nil {
			return err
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
		delete(groups, name)
		if err := writeSkillGroups(groups); err != nil {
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
		cfg, exists, err := readConfigIfExists(filepath.Join(stateDir, configFileName))
		if err != nil {
			return nil, err
		}
		if !exists || !stringSliceContains(cfg.SkillGroups, name) {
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

func cmdSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview all affected projects without changing files")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s sync [--dry-run] <group>", appName)
	}
	name := fs.Arg(0)
	run := func() error {
		groups, err := readSkillGroups()
		if err != nil {
			return err
		}
		if _, err := requireSkillGroup(groups, name); err != nil {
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
			cfg, exists, err := readConfigIfExists(filepath.Join(stateDir, configFileName))
			if err != nil {
				fmt.Fprintf(os.Stderr, "FAILED %s: %v\n", stateDir, err)
				failed++
				continue
			}
			if !exists || !stringSliceContains(cfg.SkillGroups, name) {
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
				err = syncProject(cfg.ProjectRoot, *dryRun)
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

func syncProject(root string, dryRun bool) (err error) {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(root); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Chdir(cwd)) }()
	args := []string{"--prune"}
	if dryRun {
		args = append(args, "--dry-run")
	}
	return cmdApply(args)
}

func linkTargetSet(items []LinkItem) map[string]struct{} {
	keep := map[string]struct{}{}
	for _, item := range items {
		keep[lockTargetKey(item.Target)] = struct{}{}
	}
	return keep
}
