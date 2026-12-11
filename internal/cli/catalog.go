package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// catalogEntry is one mountable asset listed by the catalog command.
type catalogEntry struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	Groups []string `json:"groups,omitempty"`
	Source string   `json:"source"`
	Target string   `json:"target,omitempty"`
	Remote bool     `json:"remote,omitempty"`
}

// catalogKind is one top-level asset kind with its mountable entries.
type catalogKind struct {
	Kind    string         `json:"kind"`
	Entries []catalogEntry `json:"entries"`
}

// catalogPending is a configured-but-not-synchronized remote repository or
// wildcard selector reported by the catalog command.
type catalogPending struct {
	Repo     string `json:"repo"`
	Selector string `json:"selector,omitempty"`
	Reason   string `json:"reason"`
}

// catalogReport is the structured output of the catalog command.
type catalogReport struct {
	SourceRoot string           `json:"sourceRoot,omitempty"`
	Kinds      []catalogKind    `json:"kinds"`
	Pending    []catalogPending `json:"pending"`
}

// catalogKindOrder defines the stable display order for well-known kinds.
var catalogKindOrder = map[string]int{
	"skills":   0,
	"agents":   1,
	"commands": 2,
}

// catalogKindWeight ranks kinds for display: built-in kinds keep their fixed
// order; custom kinds (rules, prompts, ...) sort after every built-in kind.
func catalogKindWeight(kind string) int {
	if w, ok := catalogKindOrder[kind]; ok {
		return w
	}
	return len(catalogKindOrder) + 100
}

func cmdCatalog(args []string) error {
	fs := flag.NewFlagSet("catalog", flag.ContinueOnError)
	opts := newCommonOptions(fs)
	query := fs.String("query", "", "case-insensitive fuzzy filter over kind, name, group and source")
	jsonOut := fs.Bool("json", false, "output structured JSON")
	reordered, err := reorderFlags(args, map[string]bool{"src": true, "target": true, "config": true, "query": true})
	if err != nil {
		return err
	}
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: %s catalog [kind] [--query <keyword>] [--json] [--src <root>] [--config <path>]", appName)
	}

	kindFilter := ""
	if fs.NArg() == 1 {
		kindFilter = normalizeKind(fs.Arg(0))
		if err := validateKindName(kindFilter); err != nil {
			return err
		}
	}

	// Read-only command: preflight external --config safety before reading it,
	// and never acquire any state lock or create ~/.agstow/ directories.
	if opts.ConfigPath != "" {
		if err := preflightExternalConfigBeforeLock(*opts, true); err != nil {
			return err
		}
	}
	cfg, err := loadEffectiveConfig(*opts)
	if err != nil {
		if !errors.Is(err, errSourceRootNotConfigured) {
			return err
		}
		cfg = Config{TargetRoot: pickTargetRoot(opts.TargetRoot, "")}
	}

	report, err := buildCatalogReport(cfg, kindFilter, *query)
	if err != nil {
		return err
	}
	if *jsonOut {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	printCatalogReport(report)
	return nil
}

// buildCatalogReport assembles the full catalog report: local source kinds,
// synchronized third-party skills and pending remote repositories/selectors.
func buildCatalogReport(cfg Config, kindFilter, query string) (catalogReport, error) {
	report := catalogReport{
		SourceRoot: cfg.SourceRoot,
		Kinds:      []catalogKind{},
		Pending:    []catalogPending{},
	}

	store, _, storeErr := readSkillGroupStoreIfExists()
	if storeErr != nil {
		return report, storeErr
	}

	remoteEntries, pending, err := catalogRemoteEntries(cfg.ForeignSkills)
	if err != nil {
		return report, err
	}

	localKinds, localErr := catalogLocalKinds(cfg)
	if localErr != nil && !errors.Is(localErr, errSourceRootNotConfigured) {
		return report, localErr
	}

	seen := map[string]bool{}
	byKind := map[string][]catalogEntry{}
	for _, kind := range localKinds {
		seen[kind] = true
		var entries []catalogEntry
		if kind == "skills" {
			entries, err = catalogSkillsEntries(cfg)
		} else {
			entries, err = catalogGenericEntries(cfg, kind)
		}
		if err != nil {
			return report, err
		}
		byKind[kind] = append(byKind[kind], entries...)
	}
	if len(remoteEntries) > 0 || len(cfg.ForeignSkills) > 0 {
		seen["skills"] = true
	}
	byKind["skills"] = append(byKind["skills"], remoteEntries...)

	kinds := make([]string, 0, len(seen))
	for kind := range seen {
		kinds = append(kinds, kind)
	}
	sort.SliceStable(kinds, func(i, j int) bool {
		// Built-in kinds (skills/agents/commands) first in their fixed order;
		// custom kinds follow in alphabetical order.
		pi, pj := catalogKindWeight(kinds[i]), catalogKindWeight(kinds[j])
		if pi != pj {
			return pi < pj
		}
		return kinds[i] < kinds[j]
	})

	lowerQuery := strings.ToLower(strings.TrimSpace(query))
	for _, kind := range kinds {
		if kindFilter != "" && kind != kindFilter {
			continue
		}
		entries := sortCatalogEntries(byKind[kind])
		entries = filterCatalogEntries(entries, store, lowerQuery, kind)
		// When an explicit --query is given, drop kind sections that match
		// nothing instead of printing empty "kind (0):" headings.
		if lowerQuery != "" && len(entries) == 0 {
			continue
		}
		report.Kinds = append(report.Kinds, catalogKind{Kind: kind, Entries: entries})
	}
	if kindFilter != "" && len(report.Kinds) == 0 {
		// Keep the filtered kind visible with an empty entry list so callers
		// can distinguish "kind exists but nothing matched" from "no kind".
		report.Kinds = append(report.Kinds, catalogKind{Kind: kindFilter, Entries: []catalogEntry{}})
	}

	// Pending remote repositories/selectors are filtered by --query too.
	for _, p := range pending {
		if !catalogPendingMatches(p, lowerQuery) {
			continue
		}
		if kindFilter != "" && kindFilter != "skills" {
			continue
		}
		report.Pending = append(report.Pending, p)
	}
	return report, nil
}

// catalogLocalKinds lists the top-level kinds mountable from the sourceRoot.
func catalogLocalKinds(cfg Config) ([]string, error) {
	if strings.TrimSpace(cfg.SourceRoot) == "" {
		return nil, errSourceRootNotConfigured
	}
	kinds, err := allSourceKinds(cfg.SourceRoot)
	if err != nil {
		return nil, err
	}
	if len(cfg.ForeignSkills) > 0 && !stringSliceContains(kinds, "skills") {
		kinds = append(kinds, "skills")
	}
	return kinds, nil
}

// catalogSkillsEntries lists every mountable local skill using the same
// SKILL.md-aware hierarchy as the link command. The displayed name is the
// hierarchical qualified name relative to the skills root (e.g. custom/my-skill).
func catalogSkillsEntries(cfg Config) ([]catalogEntry, error) {
	base := filepath.Join(cfg.SourceRoot, "skills")
	if _, err := os.Stat(base); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	items, err := collectSkillsUnder(base, cfg.TargetRoot, base)
	if err != nil {
		return nil, err
	}
	out := make([]catalogEntry, 0, len(items))
	for _, item := range items {
		rel, relErr := filepath.Rel(base, item.Source)
		if relErr != nil {
			return out, relErr
		}
		out = append(out, catalogEntry{
			Kind:   "skills",
			Name:   filepath.ToSlash(rel),
			Source: item.Source,
			Target: item.Target,
		})
	}
	return out, nil
}

// catalogGenericEntries lists mountable items of a non-skill kind, mirroring
// resolveAllUnderKind: top-level directories are linked whole, files are
// linked with their slash-normalized relative path.
func catalogGenericEntries(cfg Config, kind string) ([]catalogEntry, error) {
	items, err := resolveAllUnderKind(filepath.Join(cfg.SourceRoot, kind), cfg.TargetRoot, kind)
	if err != nil {
		return nil, err
	}
	out := make([]catalogEntry, 0, len(items))
	for _, item := range items {
		out = append(out, catalogEntry{
			Kind:   kind,
			Name:   item.Name,
			Source: item.Source,
			Target: item.Target,
		})
	}
	return out, nil
}

// catalogRemoteEntries lists synchronized third-party skills plus pending
// (configured but not synchronized) repositories and wildcard selectors.
// A missing or invalid remote skills lock degrades to pending hints instead
// of failing the whole catalog.
func catalogRemoteEntries(repositories []ForeignSkillRepository) ([]catalogEntry, []catalogPending, error) {
	var entries []catalogEntry
	var pending []catalogPending

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, err
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock, lockErr := readRemoteSkillsLock(lockPath)
	if lockErr == nil {
		lockErr = validateRemoteSkillsLock(lock)
	}
	remoteRoot := filepath.Join(home, configDirName, "skills", "third-party")

	// Even with no repositories configured, an existing lock file may hold
	// orphaned entries (a repo was removed from config without unimporting);
	// those must still surface below instead of silently vanishing.
	if len(repositories) == 0 && lockErr != nil {
		if _, statErr := os.Stat(lockPath); os.IsNotExist(statErr) {
			return entries, pending, nil
		}
	}

	if lockErr != nil {
		for _, repo := range repositories {
			pending = append(pending, catalogPending{
				Repo:   repo.Repo,
				Reason: fmt.Sprintf("remote skills lock is invalid (%v); run `%s update remote-skills` to resync", lockErr, appName),
			})
		}
		if len(repositories) == 0 {
			// Orphan-only lock that fails validation: surface it as pending so
			// the user learns about the broken lock file.
			pending = append(pending, catalogPending{
				Repo:   "(orphaned lock)",
				Reason: fmt.Sprintf("remote skills lock is invalid (%v); run `%s update remote-skills` to resync or remove it", lockErr, appName),
			})
		}
		return entries, pending, nil
	}

	configured := map[string]bool{}
	for _, repo := range repositories {
		configured[repo.Repo] = true
		summary, entryErr := catalogRemoteRepoEntries(home, repo, lock, remoteRoot)
		if entryErr != nil {
			return nil, nil, entryErr
		}
		entries = append(entries, summary.entries...)
		for _, selector := range summary.missingSelectors {
			pending = append(pending, catalogPending{
				Repo:     repo.Repo,
				Selector: selector,
				Reason:   "not synchronized; run `" + appName + " update remote-skills`",
			})
		}
	}
	// Orphaned lock entries (repo no longer configured) are listed so the
	// catalog reflects everything physically synchronized on disk; entries
	// whose cache directory is gone are reported as stale pending hints.
	for _, entry := range lock.Entries {
		if configured[entry.Repo] {
			continue
		}
		if cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
			entries = append(entries, catalogEntry{
				Kind:   "skills",
				Name:   filepath.ToSlash(filepath.Join("third-party", entry.Repo, entry.Name)),
				Source: filepath.Join(remoteRoot, entry.Repo, entry.Name),
				Remote: true,
			})
			continue
		}
		pending = append(pending, catalogPending{
			Repo:     entry.Repo,
			Selector: filepath.ToSlash(filepath.Join("third-party", entry.Repo, entry.Name)),
			Reason:   "orphaned lock entry with missing cache; run `" + appName + " update remote-skills` to resync",
		})
	}
	return entries, pending, nil
}

type catalogRemoteRepoSummary struct {
	entries          []catalogEntry
	missingSelectors []string
}

// catalogRemoteRepoEntries lists lock-backed third-party skills of one repo
// and reports the selectors that still need `update remote-skills`.
func catalogRemoteRepoEntries(home string, repo ForeignSkillRepository, lock RemoteSkillsLock, remoteRoot string) (catalogRemoteRepoSummary, error) {
	var summary catalogRemoteRepoSummary
	newEntry := func(repoAlias, name string) catalogEntry {
		return catalogEntry{
			Kind:   "skills",
			Name:   filepath.ToSlash(filepath.Join("third-party", repoAlias, name)),
			Source: filepath.Join(remoteRoot, repoAlias, name),
			Remote: true,
		}
	}
	for _, skill := range repo.Skills {
		_, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path))
		if wildcard {
			selector := normalizedForeignSkillPath(skill.Path, true)
			if !currentWildcardSelectorInLock(lock, repo, selector) {
				summary.missingSelectors = append(summary.missingSelectors, selector)
				continue
			}
			matched := false
			cacheMissing := false
			for _, entry := range lock.Entries {
				if entry.Repo != repo.Repo || entry.Repository != repo.Repository ||
					entry.Ref != repo.Ref || !remoteLockPinMatches(entry.Pin, entry.Commit, repo.Pin) {
					continue
				}
				if entry.ConfiguredPath != selector || !validWildcardLockEntry(entry, selector) {
					continue
				}
				matched = true
				if cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
					summary.entries = append(summary.entries, newEntry(entry.Repo, entry.Name))
				} else {
					cacheMissing = true
				}
			}
			if !matched || cacheMissing {
				summary.missingSelectors = append(summary.missingSelectors, selector)
			}
			continue
		}
		selector := normalizedForeignSkillPath(skill.Path, false)
		found := false
		for _, entry := range lock.Entries {
			if !exactRemoteLockEntryMatches(entry, repo, skill.Name, selector) {
				continue
			}
			found = true
			if cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
				summary.entries = append(summary.entries, newEntry(entry.Repo, entry.Name))
			} else {
				summary.missingSelectors = append(summary.missingSelectors, selector)
			}
			break
		}
		if !found {
			summary.missingSelectors = append(summary.missingSelectors, selector)
		}
	}
	return summary, nil
}

// sortCatalogEntries orders entries deterministically by qualified name.
func sortCatalogEntries(entries []catalogEntry) []catalogEntry {
	sorted := append([]catalogEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		left, right := portableNameKey(sorted[i].Name), portableNameKey(sorted[j].Name)
		if left != right {
			return left < right
		}
		return sorted[i].Name < sorted[j].Name
	})
	return sorted
}

// filterCatalogEntries applies the case-insensitive --query filter over kind,
// name, group and source, and annotates every kind with its multi-kind group
// memberships (skills match through the skill hierarchy, other kinds through
// exact/prefix selectors).
func filterCatalogEntries(entries []catalogEntry, store *skillGroupStore, lowerQuery, kind string) []catalogEntry {
	// Collect every known skill name once so bare-leaf selectors can be
	// matched against the full population (unique-leaf resolution).
	var allSkills []string
	if kind == "skills" {
		for _, entry := range entries {
			allSkills = append(allSkills, entry.Name)
		}
	}
	out := make([]catalogEntry, 0, len(entries))
	for _, entry := range entries {
		ownerGroups := catalogGroupsFor(store, entry, allSkills)
		entry.Groups = ownerGroups
		if lowerQuery != "" && !catalogEntryMatches(entry, ownerGroups, lowerQuery) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// catalogGroupsFor returns the sorted group names whose selectors match the
// entry. Skills match through catalogSelectorCovers (qualified/category/
// wildcard/unique-leaf); every other kind matches a group exactly like
// resolveGenericKind resolves the selector: "all" matches everything, an
// exact relative selector covers its own subtree, and a bare-leaf shorthand
// covers the resolved file ("reviewer" covers "reviewer.md" and a same-named
// directory wins only when no sibling file shares the stem).
func catalogGroupsFor(store *skillGroupStore, entry catalogEntry, allSkills []string) []string {
	var matched []string
	for name, kinds := range store.groups {
		covered := false
		if entry.Kind == "skills" {
			for _, selector := range kinds.get("skills") {
				if isAllArg(selector) || stringSliceContains(kinds.get("skills"), "*") {
					covered = true
					break
				}
				if catalogSelectorCovers(selector, entry.Kind, entry.Name, allSkills) {
					covered = true
					break
				}
			}
		} else {
			covered = genericSelectorCoversName(kinds.get(entry.Kind), entry.Name)
		}
		if covered {
			matched = append(matched, name)
		}
	}
	sort.Strings(matched)
	return matched
}

// genericSelectorCoversName reports whether any selector in the list names a
// non-skill asset, mirroring resolveGenericKind's resolution rules: "all"
// matches everything, a qualified selector covers its own subtree, a bare
// leaf covers the direct child file with the extension stripped, and a bare
// directory selector covers entries under it.
func genericSelectorCoversName(selectors []string, name string) bool {
	nameNorm := strings.Trim(strings.ReplaceAll(name, "\\", "/"), "/")
	if nameNorm == "" {
		return false
	}
	for _, selector := range selectors {
		selector = strings.Trim(strings.ReplaceAll(strings.TrimSpace(selector), "\\", "/"), "/")
		if selector == "" {
			continue
		}
		if isAllArg(selector) {
			return true
		}
		// Qualified selector covers its own subtree (selector "git/commit"
		// matches entry "git/commit", "git/commit/msg.md").
		if selector == nameNorm || strings.HasPrefix(nameNorm, selector+"/") {
			return true
		}
		// A selector pointing at a directory covers entries under it.
		if strings.HasSuffix(selector, "/*") {
			if p := strings.TrimSuffix(selector, "/*"); p != "" && strings.HasPrefix(nameNorm, p+"/") {
				return true
			}
		}
		// Bare-leaf shorthand: a selector without "/" covers a top-level
		// entry whose name equals it or whose extension-stripped stem
		// equals it ("reviewer" covers "reviewer.md"); a directory entry
		// under the same stem is covered too.
		if !strings.Contains(selector, "/") {
			if !strings.Contains(nameNorm, "/") && (selector == nameNorm || selector == strings.TrimSuffix(nameNorm, filepath.Ext(nameNorm))) {
				return true
			}
			if strings.HasPrefix(nameNorm, selector+"/") {
				return true
			}
		}
	}
	return false
}

// catalogSelectorCovers reports whether a skill-groups selector matches a
// catalog entry. Skill-group ownership applies ONLY to skills assets:
// selectors must never tag agents, commands, rules or other kinds, even when
// a selector happens to share their name. Supported forms: "*" (all), exact
// slash-normalized qualified name, category prefix ("team" matches
// "team/foo"), and a unique bare leaf name ("alpha" resolves to
// "custom/alpha" when it is the only skill with that leaf).
func catalogSelectorCovers(selector, kind, name string, allSkills []string) bool {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return false
	}
	if kind != "skills" {
		// Non-skill kinds are matched through genericSelectorCoversName in
		// catalogGroupsFor; this function stays skills-specific.
		return false
	}
	if isAllArg(selector) {
		return true
	}
	name = strings.Trim(strings.ReplaceAll(name, "\\", "/"), "/")
	selector = strings.Trim(strings.ReplaceAll(selector, "\\", "/"), "/")
	if selector == name || strings.HasPrefix(name, selector+"/") {
		return true
	}
	// third-party/* wildcard selector: tags every synchronized remote skill
	// (whose qualified name starts with third-party/).
	if selector == "third-party/*" && strings.HasPrefix(name, "third-party/") {
		return true
	}
	// Bare leaf shorthand: resolve to the unique skill carrying that leaf
	// name ("alpha" -> "custom/alpha") and match only that skill.
	if !strings.Contains(selector, "/") {
		var resolved string
		matches := 0
		for _, candidate := range allSkills {
			candidate = strings.Trim(strings.ReplaceAll(candidate, "\\", "/"), "/")
			if candidate == selector || strings.HasSuffix(candidate, "/"+selector) {
				matches++
				resolved = candidate
			}
		}
		return matches == 1 && resolved == name
	}
	return false
}

func catalogEntryMatches(entry catalogEntry, ownerGroups []string, lowerQuery string) bool {
	fields := []string{entry.Kind, entry.Name, entry.Source}
	fields = append(fields, ownerGroups...)
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), lowerQuery) {
			return true
		}
	}
	return false
}

func catalogPendingMatches(p catalogPending, lowerQuery string) bool {
	if lowerQuery == "" {
		return true
	}
	fields := []string{p.Repo, p.Selector, p.Reason}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), lowerQuery) {
			return true
		}
	}
	return false
}

// printCatalogReport renders the human-readable catalog view.
func printCatalogReport(report catalogReport) {
	if report.SourceRoot != "" {
		fmt.Println("source root:", report.SourceRoot)
	}
	if catalogReportEmpty(report) {
		fmt.Printf("no assets found; run `%s init --src <path>` or add remote skills with `%s remote add`\n", appName, appName)
		return
	}
	for _, kind := range report.Kinds {
		fmt.Printf("%s (%d):\n", kind.Kind, len(kind.Entries))
		for _, entry := range kind.Entries {
			line := "  " + entry.Name
			if len(entry.Groups) > 0 {
				line += "  [" + strings.Join(entry.Groups, ", ") + "]"
			}
			fmt.Println(line)
		}
	}
	if len(report.Pending) > 0 {
		fmt.Println("pendingRemote:")
		for _, p := range report.Pending {
			line := "  " + p.Repo
			if p.Selector != "" {
				line += "  " + p.Selector
			}
			line += "  (" + p.Reason + ")"
			fmt.Println(line)
		}
	}
}

func catalogReportEmpty(report catalogReport) bool {
	for _, kind := range report.Kinds {
		if len(kind.Entries) > 0 {
			return false
		}
	}
	return len(report.Pending) == 0
}
