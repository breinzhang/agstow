package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type LinkItem struct {
	Kind        string
	Name        string
	Group       string
	Source      string
	Target      string
	OwnerGroups []string
	DirectOwner bool
}

// overlayPerTargetApplyItems resolves, for one target root of an external
// --config apply run, exactly the item set applyTargetRootWithContext will act
// on using the unified 4-layer merge model, with --all expanding to */* kinds.
func overlayPerTargetApplyItems(opts Options, cfg Config, targetRoot string, allFlag bool) ([]LinkItem, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return overlayPerTargetApplyItemsForContext(ctx, opts, cfg, targetRoot, allFlag)
}

func overlayPerTargetApplyItemsForContext(ctx AppContext, opts Options, _ Config, targetRoot string, allFlag bool) ([]LinkItem, error) {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil, nil
	}
	ctx, err := ctx.normalized()
	if err != nil {
		return nil, err
	}
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return nil, err
	}
	targetCfg, err := resolveOverlayTargetConfigForContext(ctx, opts, statePath, targetRoot)
	if err != nil {
		return nil, err
	}
	targetCfg.TargetRoot = ctx.resolveTargetRoot(targetRoot)
	return overlayApplyItemsForContext(ctx, opts, targetCfg, allFlag)
}

// overlayPerTargetApplyPaths is the affected-path view the alias guards use
// for ONE target of an external --config apply run.
func overlayPerTargetApplyPaths(opts Options, cfg Config, targetRoot string, allFlag bool) ([]string, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return overlayPerTargetApplyPathsForContext(ctx, opts, cfg, targetRoot, allFlag)
}

func overlayPerTargetApplyPathsForContext(ctx AppContext, opts Options, cfg Config, targetRoot string, allFlag bool) ([]string, error) {
	items, err := overlayPerTargetApplyItemsForContext(ctx, opts, cfg, targetRoot, allFlag)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && !allFlag && !opts.Prune {
		return nil, nil
	}
	affected, err := applyAffectedTargetsForContext(ctx, targetRoot, items, opts.Prune)
	if err != nil {
		return nil, err
	}
	lockFile, lockErr := lockPathForContext(ctx, targetRoot)
	if lockErr != nil {
		return nil, lockErr
	}
	return append(affected, lockFile), nil
}

// unresolvedLinkItems projects the config's declared names onto their
// would-be target paths WITHOUT requiring the asset to exist. It backs the
// alias guards, which care only about where a declaration would land: an
// unresolvable asset is reported by the ordinary resolution step (doctor's
// link diagnostics, apply's preflight), never as a guard failure.
func unresolvedLinkItems(cfg Config) []LinkItem {
	var items []LinkItem
	kinds := make([]string, 0, len(cfg.Links))
	for kind := range cfg.Links {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		for _, name := range cfg.Links[kind] {
			name = strings.TrimSpace(name)
			if name == "" || name == "*" {
				continue
			}
			base := filepath.Base(filepath.FromSlash(name))
			if base == "" || base == "." || base == string(filepath.Separator) {
				continue
			}
			item := LinkItem{Kind: kind, Name: base}
			if kind == "skills" {
				item.Target = filepath.Join(cfg.TargetRoot, "skills", base)
			} else {
				item.Target = filepath.Join(cfg.TargetRoot, kind, base)
			}
			items = append(items, item)
		}
	}
	return items
}

// overlayApplyItems resolves the item set one target of an external --config
// apply run will write (declarations of targetCfg; --all expands to every
// available kind). It returns (nil, nil) when that set is empty.
func overlayApplyItems(opts Options, targetCfg Config, allFlag bool) ([]LinkItem, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return overlayApplyItemsForContext(ctx, opts, targetCfg, allFlag)
}

func overlayApplyItemsForContext(ctx AppContext, _ Options, targetCfg Config, allFlag bool) ([]LinkItem, error) {
	if !isEmptyLinks(targetCfg.Links) || len(targetCfg.SkillGroups) > 0 {
		items, err := resolveConfiguredLinksForContext(ctx, targetCfg)
		return items, err
	}
	if !allFlag {
		return nil, nil
	}
	kinds, err := allAvailableKinds(targetCfg)
	if err != nil {
		return nil, err
	}
	targetCfg.Links = map[string][]string{}
	for _, kind := range kinds {
		targetCfg.Links[kind] = []string{"*"}
	}
	return resolveConfiguredLinksForContext(ctx, targetCfg)
}

func resolveLinkCommandSpecAndItems(cfg Config, kind string, names []string) (map[string][]string, []LinkItem, error) {
	spec := map[string][]string{}
	switch kind {
	case "skills":
		if len(names) == 0 {
			return nil, nil, errors.New("missing skill category or name")
		}
		spec[kind] = names
	case "all":
		resolvedNames := names
		if len(resolvedNames) == 0 {
			resolvedNames = []string{"*"}
		}
		kinds, err := allAvailableKinds(cfg)
		if err != nil {
			return nil, nil, err
		}
		for _, k := range kinds {
			spec[k] = resolvedNames
		}
	default:
		if len(names) == 0 {
			return nil, nil, fmt.Errorf("missing %s item name", kind)
		}
		if err := validateKindName(kind); err != nil {
			return nil, nil, err
		}
		if err := validateKindRoot(cfg.SourceRoot, kind); err != nil {
			return nil, nil, err
		}
		spec[kind] = names
	}
	cfg.Links = spec
	items, err := resolveLinkSpec(cfg)
	if err != nil {
		return nil, nil, err
	}
	return spec, items, nil
}

func allSourceKinds(sourceRoot string) ([]string, error) {
	if err := requireSourceRoot(sourceRoot); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(sourceRoot)
	if err != nil {
		return nil, err
	}
	var kinds []string
	for _, e := range entries {
		if shouldSkipName(e.Name()) {
			continue
		}
		if e.IsDir() {
			kinds = append(kinds, e.Name())
		}
	}
	sort.Strings(kinds)
	return kinds, nil
}

func allAvailableKinds(cfg Config) ([]string, error) {
	var kinds []string
	var err error
	if cfg.SourceRoot != "" {
		kinds, err = allSourceKinds(cfg.SourceRoot)
		if err != nil {
			return nil, err
		}
	}
	if len(cfg.ForeignSkills) > 0 && !stringSliceContains(kinds, "skills") {
		kinds = append(kinds, "skills")
		sort.Strings(kinds)
	}
	if len(kinds) == 0 && cfg.SourceRoot == "" {
		return nil, sourceRootRequiredError()
	}
	return kinds, nil
}

func resolveLinkSpec(cfg Config) ([]LinkItem, error) {
	home, _ := os.UserHomeDir()
	return resolveLinkSpecForHome(home, cfg)
}

func resolveLinkSpecForHome(home string, cfg Config) ([]LinkItem, error) {
	var items []LinkItem
	var kinds []string
	for kind := range cfg.Links {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		if err := validateKindName(kind); err != nil {
			return nil, err
		}
		for _, n := range cfg.Links[kind] {
			var xs []LinkItem
			var err error
			if kind == "skills" {
				xs, err = resolveSkillsWithForeignForHome(home, cfg.SourceRoot, cfg.TargetRoot, n, cfg.ForeignSkills)
			} else {
				xs, err = resolveGenericKind(cfg.SourceRoot, cfg.TargetRoot, kind, n)
			}
			if err != nil {
				return nil, err
			}
			for i := range xs {
				xs[i].DirectOwner = true
			}
			items = append(items, xs...)
		}
	}
	return dedupeItems(items)
}

func resolveSkills(sourceRoot, targetRoot, arg string) ([]LinkItem, error) {
	return resolveSkillsWithForeign(sourceRoot, targetRoot, arg, nil)
}

type skillMatch struct {
	path      string
	qualified string
	group     string
	remote    bool
}

func resolveSkillsWithForeign(sourceRoot, targetRoot, arg string, repositories []ForeignSkillRepository) ([]LinkItem, error) {
	home, _ := os.UserHomeDir()
	return resolveSkillsWithForeignForHome(home, sourceRoot, targetRoot, arg, repositories)
}

func resolveSkillsWithForeignForHome(home, sourceRoot, targetRoot, arg string, repositories []ForeignSkillRepository) ([]LinkItem, error) {
	arg = cleanArg(arg)
	parts, isAll, err := parseRelativeSelectorSegments(arg, true)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sourceRoot) != "" {
		sourceRoot, err = absoluteCleanPath(sourceRoot)
		if err != nil {
			return nil, err
		}
	}
	if isAll {
		var local []LinkItem
		if sourceRoot != "" {
			var err error
			local, err = resolveAllLocalSkills(sourceRoot, targetRoot)
			if err != nil {
				return nil, err
			}
		}
		if len(repositories) == 0 {
			if sourceRoot == "" {
				return nil, sourceRootRequiredError()
			}
			if err := validateLinkItemsContainmentForHome(home, local, sourceRoot, targetRoot); err != nil {
				return nil, err
			}
			return local, nil
		}
		remote, err := resolveRemoteSkillsForHome(home, targetRoot, []string{"third-party"}, repositories)
		if err != nil {
			return nil, err
		}
		all := append(local, remote...)
		if err := validateLinkItemsContainmentForHome(home, all, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return all, nil
	}

	if len(parts) > 0 && parts[0] == "third-party" {
		items, err := resolveRemoteSkillsForHome(home, targetRoot, parts, repositories)
		if err != nil {
			return nil, err
		}
		if err := validateLinkItemsContainmentForHome(home, items, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return items, nil
	}
	base := ""
	if sourceRoot != "" {
		if err := requireSourceRoot(sourceRoot); err != nil {
			return nil, err
		}
		base = filepath.Join(sourceRoot, "skills")
	}
	if len(parts) == 1 {
		if base != "" {
			catDir := filepath.Join(base, parts[0])
			if st, err := os.Stat(catDir); err == nil && st.IsDir() {
				isGroup, err := isSkillGroupDir(catDir)
				if err != nil {
					return nil, err
				}
				if isGroup {
					items, err := resolveSkillCategory(sourceRoot, targetRoot, parts[0], catDir)
					if err != nil {
						return nil, err
					}
					if err := validateLinkItemsContainmentForHome(home, items, sourceRoot, targetRoot); err != nil {
						return nil, err
					}
					return items, nil
				}
			}
		}

		var matches []skillMatch
		if base != "" {
			var err error
			matches, err = findSkillMatches(base, parts[0])
			if err != nil {
				return nil, err
			}
		}
		remoteMatches, err := findRemoteSkillsByNameForHome(home, parts[0], repositories)
		if err != nil {
			return nil, err
		}
		matches = append(matches, remoteMatches...)
		if len(matches) == 0 {
			return nil, fmt.Errorf("skill category or skill not found: %s", arg)
		}
		if len(matches) > 1 {
			var names []string
			for _, m := range matches {
				names = append(names, m.qualified)
			}
			sort.Strings(names)
			return nil, fmt.Errorf("multiple skills named %q found; use a qualified name. matches: %s", arg, strings.Join(names, ", "))
		}
		m := matches[0]
		if err := requireCachedRemoteSkill(m); err != nil {
			return nil, err
		}
		items := []LinkItem{skillItem(targetRoot, m.path, m.group)}
		if err := validateLinkItemsContainmentForHome(home, items, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return items, nil
	}

	if len(parts) >= 2 {
		if base == "" {
			return nil, sourceRootRequiredError()
		}
		direct := filepath.Join(append([]string{base}, parts...)...)
		st, err := os.Stat(direct)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("skill not found: %s", arg)
			}
			return nil, err
		}
		if st.IsDir() {
			if isGroup, err := isSkillGroupDir(direct); err != nil {
				return nil, err
			} else if isGroup {
				items, err := resolveSkillCategory(sourceRoot, targetRoot, strings.Join(parts, "/"), direct)
				if err != nil {
					return nil, err
				}
				if err := validateLinkItemsContainmentForHome(home, items, sourceRoot, targetRoot); err != nil {
					return nil, err
				}
				return items, nil
			}
		}
		items := []LinkItem{skillItem(targetRoot, direct, strings.Join(parts[:len(parts)-1], "/"))}
		if err := validateLinkItemsContainmentForHome(home, items, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return items, nil
	}

	return nil, fmt.Errorf("skill argument must be category or category/name: %s", arg)
}

func resolveAllLocalSkills(sourceRoot, targetRoot string) ([]LinkItem, error) {
	if err := requireSourceRoot(sourceRoot); err != nil {
		return nil, err
	}
	base := filepath.Join(sourceRoot, "skills")
	if _, err := os.Stat(base); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return collectSkillsUnder(base, targetRoot, base)
}

func resolveRemoteSkills(targetRoot string, parts []string, repositories []ForeignSkillRepository) ([]LinkItem, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return resolveRemoteSkillsForHome(home, targetRoot, parts, repositories)
}

func resolveRemoteSkillsForHome(home, targetRoot string, parts []string, repositories []ForeignSkillRepository) ([]LinkItem, error) {
	if len(parts) < 1 || len(parts) > 3 || parts[0] != "third-party" {
		return nil, fmt.Errorf("remote skill argument must be third-party, third-party/repo or third-party/repo/name: %s", strings.Join(parts, "/"))
	}
	catalog, err := buildRemoteSkillCatalogForHome(home, repositories)
	if err != nil {
		return nil, err
	}
	var matches []skillMatch
	for _, match := range catalog {
		matchParts := splitLinkArg(match.qualified)
		if len(parts) >= 2 && matchParts[1] != parts[1] {
			continue
		}
		if len(parts) == 3 && matchParts[2] != parts[2] {
			continue
		}
		matches = append(matches, match)
	}
	if len(matches) == 0 {
		if len(parts) == 1 || len(parts) == 2 && configuredRemoteRepository(repositories, parts[1]) {
			return nil, nil
		}
		return nil, fmt.Errorf("remote skill or category not found: %s", strings.Join(parts, "/"))
	}
	items := make([]LinkItem, 0, len(matches))
	for _, match := range matches {
		if err := requireCachedRemoteSkill(match); err != nil {
			return nil, err
		}
		items = append(items, skillItem(targetRoot, match.path, match.group))
	}
	return items, nil
}

func configuredRemoteRepository(repositories []ForeignSkillRepository, repo string) bool {
	for _, repository := range repositories {
		if repository.Repo == repo {
			return true
		}
	}
	return false
}

func findRemoteSkillsByName(name string, repositories []ForeignSkillRepository) ([]skillMatch, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return findRemoteSkillsByNameForHome(home, name, repositories)
}

func findRemoteSkillsByNameForHome(home, name string, repositories []ForeignSkillRepository) ([]skillMatch, error) {
	catalog, err := buildRemoteSkillCatalogForHome(home, repositories)
	if err != nil {
		return nil, err
	}
	var matches []skillMatch
	for _, match := range catalog {
		if filepath.Base(match.path) == name {
			matches = append(matches, match)
		}
	}
	return matches, nil
}

func buildRemoteSkillCatalog(repositories []ForeignSkillRepository) ([]skillMatch, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return buildRemoteSkillCatalogForHome(home, repositories)
}

func buildRemoteSkillCatalogForHome(home string, repositories []ForeignSkillRepository) ([]skillMatch, error) {
	if err := validateForeignSkills(repositories); err != nil {
		return nil, err
	}
	if len(repositories) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(home) == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, err
		}
	}
	root := remoteSkillsRootForHome(home)

	lock, err := readResolverRemoteSkillsLockForHome(home)
	if err != nil {
		return nil, err
	}

	var matches []skillMatch
	for _, repository := range repositories {
		for _, skill := range repository.Skills {
			_, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path))
			if !wildcard {
				selector := normalizedForeignSkillPath(skill.Path, false)
				found := false
				for _, entry := range lock.Entries {
					if exactRemoteLockEntryMatches(entry, repository, skill.Name, selector) {
						found = true
						break
					}
				}
				if !found {
					return nil, remoteSkillsUpdateRequired(fmt.Sprintf("exact skill %s/%s has no current lock entry", repository.Repo, skill.Name))
				}
				matches = append(matches, remoteSkillMatch(root, repository.Repo, skill.Name))
				continue
			}
			selector := normalizedForeignSkillPath(skill.Path, true)
			if !currentWildcardSelectorInLock(lock, repository, selector) {
				return nil, remoteSkillsUpdateRequired(fmt.Sprintf("wildcard %s/%s has not been synchronized", repository.Repo, selector))
			}
			for _, entry := range lock.Entries {
				if entry.Repo != repository.Repo || entry.Repository != repository.Repository ||
					entry.Ref != repository.Ref || !remoteLockPinMatches(entry.Pin, entry.Commit, repository.Pin) {
					continue
				}
				if entry.ConfiguredPath != selector || !validWildcardLockEntry(entry, selector) {
					continue
				}
				matches = append(matches, remoteSkillMatch(root, repository.Repo, entry.Name))
			}
		}
	}

	sort.Slice(matches, func(i, j int) bool {
		left, right := portableNameKey(matches[i].qualified), portableNameKey(matches[j].qualified)
		if left != right {
			return left < right
		}
		return matches[i].qualified < matches[j].qualified
	})
	deduped := matches[:0]
	seen := map[string]struct{}{}
	for _, match := range matches {
		key := portableNameKey(match.qualified)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		deduped = append(deduped, match)
	}
	return deduped, nil
}

func remoteLockPinMatches(entryPin, entryCommit, repoPin string) bool {
	repoPin = strings.TrimSpace(repoPin)
	entryPin = strings.TrimSpace(entryPin)
	if repoPin == "" {
		return entryPin == ""
	}
	if entryPin == repoPin {
		return true
	}
	entryCommit = strings.TrimSpace(entryCommit)
	return entryCommit != "" && entryCommit == repoPin
}

func currentWildcardSelectorInLock(lock RemoteSkillsLock, repository ForeignSkillRepository, selector string) bool {
	repoPin := strings.TrimSpace(repository.Pin)
	for _, current := range lock.WildcardSelectors {
		if current.Repo != repository.Repo || current.Repository != repository.Repository ||
			current.Ref != repository.Ref || current.Path != selector {
			continue
		}
		if strings.TrimSpace(current.Pin) == repoPin {
			return true
		}
		if repoPin != "" {
			if strings.TrimSpace(current.Commit) != "" {
				if strings.TrimSpace(current.Commit) == repoPin {
					return true
				}
				continue
			}
			// Backward compatibility for locks created before WildcardSelectors
			// recorded Commit: accept if all lock entries for this selector (or,
			// when the selector matched 0 skills, all entries for this repo
			// matching Repository and Ref) are at repoPin.
			matched := false
			allAtPin := true
			for _, entry := range lock.Entries {
				if entry.Repo != repository.Repo || entry.ConfiguredPath != selector {
					continue
				}
				matched = true
				if entry.Repository != repository.Repository || entry.Ref != repository.Ref || strings.TrimSpace(entry.Commit) != repoPin {
					allAtPin = false
					break
				}
			}
			if matched && allAtPin {
				return true
			}
			if !matched {
				repoMatched := false
				repoAllAtPin := true
				for _, entry := range lock.Entries {
					if entry.Repo != repository.Repo {
						continue
					}
					if entry.Repository != repository.Repository || entry.Ref != repository.Ref || strings.TrimSpace(entry.Commit) != repoPin {
						repoAllAtPin = false
						break
					}
					repoMatched = true
				}
				if repoMatched && repoAllAtPin {
					return true
				}
			}
		}
	}
	return false
}

func exactRemoteLockEntryMatches(entry RemoteSkillLockEntry, repository ForeignSkillRepository, name, selector string) bool {
	return entry.Repo == repository.Repo && entry.Name == name &&
		entry.Repository == repository.Repository && entry.Ref == repository.Ref &&
		remoteLockPinMatches(entry.Pin, entry.Commit, repository.Pin) &&
		entry.Path == selector &&
		(entry.ConfiguredPath == "" || entry.ConfiguredPath == selector)
}

func readResolverRemoteSkillsLock() (RemoteSkillsLock, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return RemoteSkillsLock{}, err
	}
	return readResolverRemoteSkillsLockForHome(home)
}

func readResolverRemoteSkillsLockForHome(home string) (RemoteSkillsLock, error) {
	path := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return RemoteSkillsLock{}, remoteSkillsUpdateRequired("remote skills lock is missing")
		}
		return RemoteSkillsLock{}, err
	}
	lock, err := readRemoteSkillsLock(path)
	if err != nil {
		return RemoteSkillsLock{}, remoteSkillsUpdateRequired(err.Error())
	}
	if err := validateRemoteSkillsLock(lock); err != nil {
		return RemoteSkillsLock{}, remoteSkillsUpdateRequired(err.Error())
	}
	return lock, nil
}

func validWildcardLockEntry(entry RemoteSkillLockEntry, selector string) bool {
	if !validPathSegment(entry.Name) {
		return false
	}
	parent := strings.TrimSuffix(selector, "/*")
	expectedPath := filepath.ToSlash(filepath.Join(filepath.FromSlash(parent), entry.Name))
	return entry.Path == expectedPath && filepath.Base(filepath.FromSlash(entry.Path)) == entry.Name
}

func remoteSkillsUpdateRequired(reason string) error {
	return fmt.Errorf("%s; run `%s update remote-skills`", reason, appName)
}

func remoteSkillMatch(root, repo, name string) skillMatch {
	return skillMatch{
		path:      filepath.Join(root, repo, name),
		qualified: filepath.ToSlash(filepath.Join("third-party", repo, name)),
		group:     filepath.ToSlash(filepath.Join("third-party", repo)),
		remote:    true,
	}
}

func remoteSkillsRootForHome(home string) string {
	return filepath.Join(home, configDirName, "skills", "third-party")
}

func globalRemoteSkillsRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return remoteSkillsRootForHome(home), nil
}

func requireCachedRemoteSkill(match skillMatch) error {
	if !match.remote {
		return nil
	}
	info, err := os.Stat(match.path)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("remote skill %s is configured but not synchronized; run `%s update remote-skills`", match.qualified, appName)
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("remote skill cache is not a directory: %s; run `%s update remote-skills`", match.path, appName)
	}
	return nil
}

func isSkillGroupDir(dir string) (bool, error) {
	if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	hasChildDir := false
	for _, e := range entries {
		if shouldSkipName(e.Name()) {
			continue
		}
		if e.IsDir() {
			hasChildDir = true
		}
	}
	return hasChildDir, nil
}

func resolveSkillCategory(sourceRoot, targetRoot, group, dir string) ([]LinkItem, error) {
	skillsRoot := filepath.Join(sourceRoot, "skills")
	out, err := collectSkillsUnder(skillsRoot, targetRoot, dir)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("skill category %s has no linkable children", group)
	}
	return out, nil
}

// collectSkillsUnder recursively discovers leaf skills beneath dir using
// SKILL.md-aware group detection: subcategory containers are descended into
// instead of linked directly, and leaf skill directories are linked whole
// without expanding their internal SKILL.md files.
func collectSkillsUnder(skillsRoot, targetRoot, dir string) ([]LinkItem, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []LinkItem
	for _, e := range entries {
		if shouldSkipName(e.Name()) {
			continue
		}
		if filepath.Clean(dir) == filepath.Clean(skillsRoot) && e.Name() == "third-party" {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			isGroup, err := isSkillGroupDir(p)
			if err != nil {
				return nil, err
			}
			if isGroup {
				nested, err := collectSkillsUnder(skillsRoot, targetRoot, p)
				if err != nil {
					return nil, err
				}
				out = append(out, nested...)
				continue
			}
			out = append(out, skillItem(targetRoot, p, skillGroupRel(skillsRoot, p)))
			continue
		}
		if isFile(p) {
			out = append(out, skillItem(targetRoot, p, skillGroupRel(skillsRoot, p)))
		}
	}
	return out, nil
}

func skillGroupRel(skillsRoot, skillPath string) string {
	rel, err := filepath.Rel(skillsRoot, filepath.Dir(skillPath))
	if err != nil || rel == "." || rel == "" {
		return ""
	}
	return filepath.ToSlash(rel)
}

func skillItem(targetRoot, src, group string) LinkItem {
	name := filepath.Base(src)
	return LinkItem{Kind: "skills", Name: name, Group: group, Source: filepath.Clean(src), Target: filepath.Join(targetRoot, "skills", name)}
}

func findSkillByName(skillsRoot, name string) ([]string, error) {
	matches, err := findSkillMatches(skillsRoot, name)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		paths = append(paths, match.path)
	}
	return paths, nil
}

func findSkillMatches(skillsRoot, name string) ([]skillMatch, error) {
	if _, err := os.Stat(skillsRoot); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var matches []skillMatch
	var walkGroups func(string) error
	walkGroups = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if shouldSkipName(entry.Name()) {
				continue
			}
			if dir == skillsRoot && entry.Name() == "third-party" {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			isGroup := false
			if entry.IsDir() {
				isGroup, err = isSkillGroupDir(path)
				if err != nil {
					return err
				}
			}
			if isGroup {
				if err := walkGroups(path); err != nil {
					return err
				}
				continue
			}
			if entry.Name() != name {
				continue
			}
			rel, err := filepath.Rel(skillsRoot, path)
			if err != nil {
				return err
			}
			parts := splitLinkArg(filepath.ToSlash(rel))
			matches = append(matches, skillMatch{
				path:      path,
				qualified: filepath.ToSlash(rel),
				group:     strings.Join(parts[:len(parts)-1], "/"),
			})
		}
		return nil
	}
	err := walkGroups(skillsRoot)
	sort.Slice(matches, func(i, j int) bool { return matches[i].qualified < matches[j].qualified })
	return matches, err
}

func splitLinkArg(arg string) []string {
	arg = strings.ReplaceAll(arg, "\\", "/")
	arg = strings.Trim(arg, "/")
	if arg == "" {
		return nil
	}
	raw := strings.Split(arg, "/")
	parts := make([]string, 0, len(raw))
	for _, part := range raw {
		part = strings.TrimSpace(part)
		if part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func resolveGenericKind(sourceRoot, targetRoot, kind, arg string) ([]LinkItem, error) {
	if err := validateKindName(kind); err != nil {
		return nil, err
	}
	if strings.TrimSpace(sourceRoot) != "" {
		var err error
		sourceRoot, err = absoluteCleanPath(sourceRoot)
		if err != nil {
			return nil, err
		}
	}
	if err := requireSourceRoot(sourceRoot); err != nil {
		return nil, err
	}
	arg = cleanArg(arg)
	parts, isAll, err := parseRelativeSelectorSegments(arg, true)
	if err != nil {
		return nil, err
	}
	base := filepath.Join(sourceRoot, kind)
	if isAll {
		items, err := resolveAllUnderKind(base, targetRoot, kind)
		if err != nil {
			return nil, err
		}
		if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return items, nil
	}

	rel := filepath.Join(parts...)
	direct := filepath.Join(base, rel)
	if _, err := os.Stat(direct); err == nil {
		items := []LinkItem{simpleItem(targetRoot, kind, direct, rel)}
		if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return items, nil
	}

	matches, err := findDirectChild(base, arg)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("%s item not found: %s", kind, arg)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("multiple %s items match %q: %s", kind, arg, strings.Join(matches, ", "))
	}
	rel, err = filepath.Rel(base, matches[0])
	if err != nil {
		return nil, err
	}
	items := []LinkItem{simpleItem(targetRoot, kind, matches[0], rel)}
	if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
		return nil, err
	}
	return items, nil
}

func resolveAllUnderKind(base, targetRoot, kind string) ([]LinkItem, error) {
	if _, err := os.Stat(base); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []LinkItem
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == base {
			return nil
		}
		if shouldSkipName(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			// For agents/commands, link top-level directories as one symlink and skip their children.
			rel, _ := filepath.Rel(base, p)
			if !strings.Contains(rel, string(os.PathSeparator)) {
				out = append(out, simpleItem(targetRoot, kind, p, rel))
				return filepath.SkipDir
			}
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(base, p)
			out = append(out, simpleItem(targetRoot, kind, p, rel))
		}
		return nil
	})
	return out, err
}

func simpleItem(targetRoot, kind, src, rel string) LinkItem {
	rel = filepath.Clean(rel)
	name := filepath.ToSlash(rel)
	return LinkItem{Kind: kind, Name: name, Source: filepath.Clean(src), Target: filepath.Join(targetRoot, kind, rel)}
}

func immediateDirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if shouldSkipName(e.Name()) {
			continue
		}
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}

func findDirectChild(base, arg string) ([]string, error) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	clean := filepath.Base(filepath.FromSlash(arg))
	var matches []string
	for _, e := range entries {
		n := e.Name()
		if n == clean || strings.TrimSuffix(n, filepath.Ext(n)) == clean {
			matches = append(matches, filepath.Join(base, n))
		}
	}
	return matches, nil
}

func cleanArg(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	return s
}

func isAllArg(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "*" || s == "all" || s == "."
}

func shouldSkipName(name string) bool {
	return name == "" || strings.HasPrefix(name, ".") || name == "node_modules" || name == "__pycache__"
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func dedupeItems(items []LinkItem) ([]LinkItem, error) {
	byTarget := map[string]LinkItem{}
	for _, it := range items {
		cleanTarget := filepath.Clean(it.Target)
		key := strings.ToLower(filepath.ToSlash(cleanTarget))
		if old, ok := byTarget[key]; ok {
			if filepath.Clean(old.Target) != cleanTarget || filepath.Clean(old.Source) != filepath.Clean(it.Source) {
				return nil, fmt.Errorf("target conflict: %s from both %s and %s", cleanTarget, old.Source, it.Source)
			}
			merged := old
			merged.DirectOwner = old.DirectOwner || it.DirectOwner
			merged.OwnerGroups = appendUnique(append([]string(nil), old.OwnerGroups...), it.OwnerGroups...)
			sort.Strings(merged.OwnerGroups)
			byTarget[key] = merged
			continue
		}
		copied := it
		if len(it.OwnerGroups) > 0 {
			copied.OwnerGroups = appendUnique(nil, it.OwnerGroups...)
			sort.Strings(copied.OwnerGroups)
		}
		byTarget[key] = copied
	}
	out := make([]LinkItem, 0, len(byTarget))
	for _, it := range byTarget {
		out = append(out, it)
	}
	// Detect parent/child target path collisions (e.g. agents/sub and agents/sub/a.md).
	type targetKeyItem struct {
		norm string
		item LinkItem
	}
	sortedTargets := make([]targetKeyItem, len(out))
	for i, it := range out {
		sortedTargets[i] = targetKeyItem{
			norm: strings.ToLower(filepath.ToSlash(filepath.Clean(it.Target))),
			item: it,
		}
	}
	sort.Slice(sortedTargets, func(i, j int) bool {
		return sortedTargets[i].norm < sortedTargets[j].norm
	})
	for i := 0; i < len(sortedTargets); i++ {
		prefix := sortedTargets[i].norm + "/"
		for j := i + 1; j < len(sortedTargets); j++ {
			if strings.HasPrefix(sortedTargets[j].norm, prefix) {
				return nil, fmt.Errorf("target path collision: %s is an ancestor of %s", filepath.Clean(sortedTargets[i].item.Target), filepath.Clean(sortedTargets[j].item.Target))
			}
			if !strings.HasPrefix(sortedTargets[j].norm, sortedTargets[i].norm) {
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}
