package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	remoteSkillsLockFileName       = "remote-skills.lock.json"
	remoteSkillsUpdateLockFileName = ".remote-skills.update.lock"
	remoteSkillsLockVersion        = 1
)

var (
	errRemoteSkillsUpdateLocked = errors.New("remote skills update lock is held")
	remoteSkillsRename          = os.Rename
	remoteSkillsRemoveAll       = os.RemoveAll
)

type remoteSkillsUpdateLock struct {
	file *os.File
}

type ForeignSkillRepository struct {
	Repo       string         `json:"repo"`
	Repository string         `json:"repository"`
	Ref        string         `json:"ref,omitempty"`
	Pin        string         `json:"pin,omitempty"`
	Skills     []ForeignSkill `json:"skills"`
}

type ForeignSkill struct {
	Name string `json:"name,omitempty"`
	Path string `json:"path"`
}

type RemoteSkillsLock struct {
	Version           int                          `json:"version"`
	UpdatedAt         string                       `json:"updatedAt"`
	Entries           []RemoteSkillLockEntry       `json:"entries"`
	WildcardSelectors []RemoteWildcardSelectorLock `json:"wildcardSelectors,omitempty"`
}

type RemoteWildcardSelectorLock struct {
	Repo       string `json:"repo"`
	Repository string `json:"repository"`
	Ref        string `json:"ref,omitempty"`
	Pin        string `json:"pin,omitempty"`
	Path       string `json:"path"`
	Commit     string `json:"commit,omitempty"`
}

type RemoteSkillLockEntry struct {
	Repo           string `json:"repo"`
	Name           string `json:"name"`
	Repository     string `json:"repository"`
	Ref            string `json:"ref,omitempty"`
	Pin            string `json:"pin,omitempty"`
	Path           string `json:"path"`
	ConfiguredPath string `json:"configuredPath,omitempty"`
	Commit         string `json:"commit"`
	Target         string `json:"target"`
}

type expandedForeignSkill struct {
	ForeignSkill
	ConfiguredPath string
}

func cmdUpdate(args []string) error {
	if len(args) == 0 || args[0] != "remote-skills" {
		return fmt.Errorf("usage: %s update remote-skills [repo-alias...]", appName)
	}
	return cmdUpdateRemoteSkillsForRepos(args[1:])
}

func cmdUpdateRemoteSkills() error {
	return cmdUpdateRemoteSkillsForRepos(nil)
}

func cmdUpdateRemoteSkillsForRepos(repoAliases []string) error {
	aliases, err := parseUpdateRepoAliases(repoAliases)
	if err != nil {
		return err
	}
	env, err := proxyCommandEnv()
	if err != nil {
		return err
	}
	configPath, err := globalConfigPath()
	if err != nil {
		return err
	}
	cfg, ok, err := readConfigIfExists(configPath)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("global config not found: %s; run `%s init --src <path>` first", configPath, appName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return updateRemoteSkillsFilteredWithEnv(home, cfg.ForeignSkills, aliases, env)
}

func parseUpdateRepoAliases(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if item == "" || strings.TrimSpace(item) != item {
			return nil, fmt.Errorf("invalid repo alias %q: must not be empty or contain surrounding whitespace", item)
		}
		if strings.HasPrefix(item, "-") {
			return nil, fmt.Errorf("invalid repo alias %q: must not start with '-'", item)
		}
		if !validPathSegment(item) {
			return nil, fmt.Errorf("invalid repo alias %q", item)
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out, nil
}

func resolveTargetRemoteRepos(repositories []ForeignSkillRepository, aliases []string) ([]ForeignSkillRepository, map[string]struct{}, error) {
	if len(aliases) == 0 {
		return repositories, nil, nil
	}
	byRepo := make(map[string]ForeignSkillRepository, len(repositories))
	configured := make([]string, 0, len(repositories))
	for _, r := range repositories {
		byRepo[r.Repo] = r
		configured = append(configured, r.Repo)
	}
	sort.Strings(configured)

	var unknown []string
	targetSet := make(map[string]struct{}, len(aliases))
	for _, alias := range aliases {
		if _, ok := byRepo[alias]; !ok {
			unknown = append(unknown, alias)
			continue
		}
		targetSet[alias] = struct{}{}
	}
	if len(unknown) > 0 {
		available := "(none)"
		if len(configured) > 0 {
			available = strings.Join(configured, ", ")
		}
		return nil, nil, fmt.Errorf("unknown remote repo alias(es): %s; configured repositories: %s", strings.Join(unknown, ", "), available)
	}

	selected := make([]ForeignSkillRepository, 0, len(targetSet))
	added := make(map[string]struct{}, len(targetSet))
	for _, alias := range aliases {
		if _, dup := added[alias]; dup {
			continue
		}
		added[alias] = struct{}{}
		selected = append(selected, byRepo[alias])
	}
	return selected, targetSet, nil
}

func cmdRemote(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: %s remote <list|add|remove|pin|unpin> ...", appName)
	}
	switch args[0] {
	case "list", "ls":
		return cmdRemoteList(args[1:])
	case "add":
		return cmdRemoteAdd(args[1:])
	case "remove", "rm":
		return cmdRemoteRemove(args[1:])
	case "pin":
		return cmdRemotePin(args[1:])
	case "unpin":
		return cmdRemoteUnpin(args[1:])
	default:
		return fmt.Errorf("unknown remote subcommand %q; usage: %s remote <list|add|remove|pin|unpin> ...", args[0], appName)
	}
}

func cmdRemoteList(args []string) error {
	fs := flag.NewFlagSet("remote list", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: %s remote list", appName)
	}
	configPath, err := globalConfigPath()
	if err != nil {
		return err
	}
	cfg, ok, err := readConfigIfExists(configPath)
	if err != nil {
		return err
	}
	if !ok || len(cfg.ForeignSkills) == 0 {
		fmt.Printf("no remote skill repositories configured; add one with `%s remote add <repo-alias> <git-url> --path <path>`\n", appName)
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock, lockErr := readRemoteSkillsLock(lockPath)
	if lockErr == nil {
		lockErr = validateRemoteSkillsLock(lock)
	}
	if lockErr != nil {
		fmt.Printf("warning: remote skills lock is invalid (%v); run `%s update remote-skills` to resync\n", lockErr, appName)
	}

	for _, repo := range cfg.ForeignSkills {
		refText := repo.Ref
		if strings.TrimSpace(refText) == "" {
			refText = "(default)"
		}
		pinPart := ""
		if strings.TrimSpace(repo.Pin) != "" {
			pinPart = "  pin=" + strings.TrimSpace(repo.Pin)
		}
		if lockErr != nil {
			fmt.Printf("%s  %s  ref=%s%s  status=invalid-lock (needs-resync)\n", repo.Repo, sanitizeRepositoryURL(repo.Repository), refText, pinPart)
		} else {
			syncedCount, staleCount, status := remoteRepoSyncSummary(home, repo, lock)
			if staleCount > 0 {
				fmt.Printf("%s  %s  ref=%s%s  status=%s (%d synced, %d stale)\n", repo.Repo, sanitizeRepositoryURL(repo.Repository), refText, pinPart, status, syncedCount, staleCount)
			} else {
				fmt.Printf("%s  %s  ref=%s%s  status=%s (%d synced)\n", repo.Repo, sanitizeRepositoryURL(repo.Repository), refText, pinPart, status, syncedCount)
			}
		}
		for _, skill := range repo.Skills {
			if skill.Name != "" {
				fmt.Printf("  - %s (name: %s)\n", skill.Path, skill.Name)
			} else {
				fmt.Printf("  - %s\n", skill.Path)
			}
		}
	}
	return nil
}

func cachedRemoteSkillExists(home, repoAlias, skillName string) bool {
	if !validPathSegment(repoAlias) || !validPathSegment(skillName) {
		return false
	}
	stateDir := filepath.Join(home, configDirName)
	skillDir := filepath.Join(stateDir, "skills", "third-party", repoAlias, skillName)
	if err := rejectSymlinkAncestors(stateDir, skillDir); err != nil {
		return false
	}
	info, err := os.Lstat(skillDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	skillFile, err := os.Lstat(filepath.Join(skillDir, "SKILL.md"))
	return err == nil && skillFile.Mode()&os.ModeSymlink == 0 && skillFile.Mode().IsRegular()
}

func remoteRepoSyncSummary(home string, repo ForeignSkillRepository, lock RemoteSkillsLock) (int, int, string) {
	matchedEntries := map[string]struct{}{}
	syncedCount := 0
	missingLock := false
	missingCache := false

	configuredWildcards := map[string]struct{}{}
	for _, skill := range repo.Skills {
		_, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path))
		if wildcard {
			selector := normalizedForeignSkillPath(skill.Path, true)
			configuredWildcards[selector] = struct{}{}
			if !currentWildcardSelectorInLock(lock, repo, selector) {
				missingLock = true
				continue
			}
			for _, entry := range lock.Entries {
				if entry.Repo != repo.Repo || entry.Repository != repo.Repository ||
					entry.Ref != repo.Ref || !remoteLockPinMatches(entry.Pin, entry.Commit, repo.Pin) {
					continue
				}
				if entry.ConfiguredPath != selector || !validWildcardLockEntry(entry, selector) {
					continue
				}
				key := remoteSkillOwnershipKey(entry.Repo, entry.Name)
				if _, seen := matchedEntries[key]; !seen {
					matchedEntries[key] = struct{}{}
					if cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
						syncedCount++
					} else {
						missingCache = true
					}
				}
			}
			continue
		}
		selector := normalizedForeignSkillPath(skill.Path, false)
		found := false
		for _, entry := range lock.Entries {
			if exactRemoteLockEntryMatches(entry, repo, skill.Name, selector) {
				found = true
				key := remoteSkillOwnershipKey(entry.Repo, entry.Name)
				if _, seen := matchedEntries[key]; !seen {
					matchedEntries[key] = struct{}{}
					if cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
						syncedCount++
					} else {
						missingCache = true
					}
				}
				break
			}
		}
		if !found {
			missingLock = true
		}
	}

	staleCount := 0
	for _, entry := range lock.Entries {
		if entry.Repo != repo.Repo {
			continue
		}
		key := remoteSkillOwnershipKey(entry.Repo, entry.Name)
		if _, ok := matchedEntries[key]; !ok {
			staleCount++
		}
	}
	staleWildcards := false
	for _, ws := range lock.WildcardSelectors {
		if ws.Repo != repo.Repo {
			continue
		}
		if ws.Repository != repo.Repository || ws.Ref != repo.Ref || !currentWildcardSelectorInLock(lock, repo, ws.Path) {
			staleWildcards = true
			continue
		}
		if _, ok := configuredWildcards[ws.Path]; !ok {
			staleWildcards = true
		}
	}

	if len(repo.Skills) == 0 {
		if staleCount > 0 || staleWildcards {
			return 0, staleCount, "stale-cache"
		}
		return 0, 0, "not-synced"
	}
	if !missingLock && !missingCache {
		if staleCount > 0 || staleWildcards {
			return syncedCount, staleCount, "stale-cache"
		}
		return syncedCount, 0, "synced"
	}
	if !missingLock && missingCache {
		return syncedCount, staleCount, "missing-cache"
	}
	if syncedCount > 0 || staleCount > 0 || missingCache {
		return syncedCount, staleCount, "out-of-sync"
	}
	return 0, 0, "not-synced"
}

func cmdRemoteAdd(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{
		"ref":  true,
		"path": true,
		"name": true,
	})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("remote add", flag.ContinueOnError)
	refFlag := fs.String("ref", "", "optional git branch or tag")
	var paths stringSliceFlag
	fs.Var(&paths, "path", "skill path or wildcard (e.g. skills/review or skills/*); repeatable")
	nameFlag := fs.String("name", "", "optional local skill name override (single non-wildcard --path only)")
	discoverFlag := fs.Bool("discover", false, "automatically scan the repository for SKILL.md directories")
	syncFlag := fs.Bool("sync", false, "synchronize remote skills immediately after saving")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	refProvided := false
	nameProvided := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "ref":
			refProvided = true
		case "name":
			nameProvided = true
		}
	})

	rest := fs.Args()
	if len(rest) < 1 || len(rest) > 2 {
		return fmt.Errorf("usage: %s remote add <repo-alias> [<git-url>] [--ref <ref>] (--path <path> [--path <path>...] [--name <name>] | --discover) [--sync]", appName)
	}
	repoAlias := strings.TrimSpace(rest[0])
	if !validPathSegment(repoAlias) || strings.HasPrefix(repoAlias, "-") {
		return fmt.Errorf("invalid remote repo alias %q", repoAlias)
	}
	gitURL := ""
	if len(rest) == 2 {
		gitURL = strings.TrimSpace(rest[1])
		if err := validateRepositoryURL(gitURL); err != nil {
			return err
		}
	}
	refVal := strings.TrimSpace(*refFlag)
	if refProvided {
		if refVal != *refFlag {
			return errors.New("--ref must not have surrounding whitespace")
		}
		if refVal != "" {
			if err := validateGitRefValue(refVal, "--ref"); err != nil {
				return err
			}
		}
	}
	if *discoverFlag && len(paths.values) > 0 {
		return errors.New("--discover cannot be used together with --path")
	}
	if *discoverFlag && nameProvided {
		return errors.New("--name cannot be used with --discover")
	}
	if !*discoverFlag && len(paths.values) == 0 {
		return errors.New("at least one --path is required (or pass --discover to scan the repository)")
	}
	nameVal := strings.TrimSpace(*nameFlag)
	if nameProvided && len(paths.values) > 1 {
		return errors.New("--name cannot be used with multiple --path values")
	}
	if nameProvided && nameVal == "" {
		return errors.New("--name must not be empty")
	}

	var newSkills []ForeignSkill
	if *discoverFlag {
		// Pre-check global config and resolve repository/ref BEFORE cloning so
		// invalid arguments fail fast with zero network activity.
		configPath, err := globalConfigPath()
		if err != nil {
			return err
		}
		preCfg, ok, err := readConfigIfExists(configPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("global config not found: %s; run `%s init --src <path>` first", configPath, appName)
		}
		discoverURL := gitURL
		discoverRef := refVal
		discoverPin := ""
		for _, r := range preCfg.ForeignSkills {
			if r.Repo == repoAlias {
				if gitURL != "" && gitURL != r.Repository {
					return fmt.Errorf("remote repo %q already exists with repository %q (refusing to overwrite with %q)", repoAlias, sanitizeRepositoryURL(r.Repository), sanitizeRepositoryURL(gitURL))
				}
				if refProvided && refVal != r.Ref {
					return fmt.Errorf("remote repo %q already exists with ref %q (refusing to overwrite with %q)", repoAlias, r.Ref, refVal)
				}
				discoverURL = r.Repository
				discoverRef = r.Ref
				discoverPin = r.Pin
				break
			}
		}
		if discoverURL == "" {
			return fmt.Errorf("remote repo %q does not exist yet; <git-url> is required when adding a new repo", repoAlias)
		}
		if err := validateRepositoryURL(discoverURL); err != nil {
			return err
		}
		discovered, err := discoverRemoteRepositorySkills(repoAlias, discoverURL, discoverRef, discoverPin)
		if err != nil {
			return err
		}
		newSkills = discovered
	} else {
		newSkills = make([]ForeignSkill, 0, len(paths.values))
		for _, raw := range paths.values {
			rawPath := strings.TrimSpace(raw)
			if rawPath == "" {
				return errors.New("--path must not be empty")
			}
			_, wildcard := foreignSkillWildcardParent(rawPath)
			if wildcard {
				if nameProvided {
					return fmt.Errorf("--name cannot be used with wildcard path %q", rawPath)
				}
				newSkills = append(newSkills, ForeignSkill{
					Path: normalizedForeignSkillPath(rawPath, true),
				})
				continue
			}
			if strings.Contains(rawPath, "*") {
				// Pass through so validateForeignSkills produces the canonical wildcard error.
				newSkills = append(newSkills, ForeignSkill{
					Name: nameVal,
					Path: rawPath,
				})
				continue
			}
			cleanPath := filepath.Clean(rawPath)
			skillName := nameVal
			if skillName == "" {
				if cleanPath == "." {
					skillName = repoAlias
				} else {
					skillName = filepath.Base(cleanPath)
				}
			}
			newSkills = append(newSkills, ForeignSkill{
				Name: skillName,
				Path: normalizedForeignSkillPath(rawPath, false),
			})
		}
	}

	addedCount := len(newSkills)
	skippedByWildcard := 0
	if err := withStateLock(globalConfigStateLockFileName, func() error {
		configPath, err := globalConfigPath()
		if err != nil {
			return err
		}
		cfg, ok, err := readConfigIfExists(configPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("global config not found: %s; run `%s init --src <path>` first", configPath, appName)
		}

		nextRepos := make([]ForeignSkillRepository, len(cfg.ForeignSkills))
		for i, r := range cfg.ForeignSkills {
			r.Skills = append([]ForeignSkill(nil), r.Skills...)
			nextRepos[i] = r
		}

		existingIdx := -1
		for i, r := range nextRepos {
			if r.Repo == repoAlias {
				existingIdx = i
				break
			}
		}

		if existingIdx >= 0 {
			existing := &nextRepos[existingIdx]
			if gitURL != "" && gitURL != existing.Repository {
				return fmt.Errorf("remote repo %q already exists with repository %q (refusing to overwrite with %q)", repoAlias, sanitizeRepositoryURL(existing.Repository), sanitizeRepositoryURL(gitURL))
			}
			if refProvided && refVal != existing.Ref {
				return fmt.Errorf("remote repo %q already exists with ref %q (refusing to overwrite with %q)", repoAlias, existing.Ref, refVal)
			}
			if *discoverFlag {
				existingPaths := make(map[string]struct{}, len(existing.Skills))
				existingNames := make(map[string]struct{}, len(existing.Skills))
				existingWildcardParents := make(map[string]struct{})
				existingWildcardSelectors := make(map[string]struct{})
				for _, s := range existing.Skills {
					rawPath := strings.TrimSpace(s.Path)
					if parent, wildcard := foreignSkillWildcardParent(rawPath); wildcard {
						normParent := filepath.ToSlash(filepath.Clean(parent))
						existingWildcardParents[portableNameKey(normParent)] = struct{}{}
						existingWildcardSelectors[portableNameKey(normalizedForeignSkillPath(rawPath, true))] = struct{}{}
						continue
					}
					if rawPath == "*" {
						existingWildcardParents[portableNameKey(".")] = struct{}{}
						existingWildcardSelectors[portableNameKey("./*")] = struct{}{}
						continue
					}
					existingPaths[normalizedForeignSkillPath(rawPath, false)] = struct{}{}
					if s.Name != "" {
						existingNames[portableNameKey(s.Name)] = struct{}{}
					}
				}
				toAppend := make([]ForeignSkill, 0, len(newSkills))
				skippedByWildcard = 0
				for _, s := range newSkills {
					normPath := normalizedForeignSkillPath(s.Path, false)
					if _, exists := existingPaths[normPath]; exists {
						continue
					}
					if normPath != "." {
						parentDir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(normPath)))
						parentWildcard := normalizedForeignSkillPath(parentDir+"/*", true)
						if _, covered := existingWildcardParents[portableNameKey(parentDir)]; covered {
							skippedByWildcard++
							continue
						}
						if _, covered := existingWildcardSelectors[portableNameKey(parentWildcard)]; covered {
							skippedByWildcard++
							continue
						}
					}
					if s.Name != "" {
						if _, exists := existingNames[portableNameKey(s.Name)]; exists {
							continue
						}
					}
					toAppend = append(toAppend, s)
				}
				addedCount = len(toAppend)
				existing.Skills = append(existing.Skills, toAppend...)
			} else {
				existing.Skills = append(existing.Skills, newSkills...)
			}
		} else {
			if gitURL == "" {
				return fmt.Errorf("remote repo %q does not exist yet; <git-url> is required when adding a new repo", repoAlias)
			}
			nextRepos = append(nextRepos, ForeignSkillRepository{
				Repo:       repoAlias,
				Repository: gitURL,
				Ref:        refVal,
				Skills:     newSkills,
			})
		}

		if err := validateForeignSkills(nextRepos); err != nil {
			return err
		}
		cfg.ForeignSkills = nextRepos
		return writeGlobalConfigFile(configPath, cfg)
	}); err != nil {
		return err
	}
	fmt.Printf("saved remote repo %q (%d selector(s) added)\n", repoAlias, addedCount)
	if skippedByWildcard > 0 {
		fmt.Printf("skipped %d discovered skill(s) already covered by existing wildcard selector(s)\n", skippedByWildcard)
	}
	if *syncFlag {
		return cmdUpdateRemoteSkillsForRepos([]string{repoAlias})
	}
	fmt.Printf("run `%s update remote-skills` to synchronize remote skills\n", appName)
	return nil
}

func discoverRemoteRepositorySkills(repoAlias, gitURL, ref, pin string) ([]ForeignSkill, error) {
	env, err := proxyCommandEnv()
	if err != nil {
		return nil, err
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("git executable not found")
	}
	tmpDir, err := os.MkdirTemp("", "agstow-discover-*")
	if err != nil {
		return nil, fmt.Errorf("create discover temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	cloneDir := filepath.Join(tmpDir, "repo")
	discoverRepo := ForeignSkillRepository{
		Repo:       repoAlias,
		Repository: gitURL,
		Ref:        ref,
		Pin:        pin,
	}
	if err := shallowClone(gitPath, discoverRepo, cloneDir, env); err != nil {
		return nil, err
	}
	paths, err := discoverSkillPathsInRepo(cloneDir)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no SKILL.md found in repository %s", sanitizeRepositoryURL(gitURL))
	}
	return buildDiscoveredForeignSkills(repoAlias, paths)
}

// discoverSkillPathsInRepo safely scans cloneDir for directories containing a
// regular (non-symlink) SKILL.md file, skipping .git and refusing to traverse
// symbolic links or escape cloneDir. Returned paths are slash-normalized,
// deduplicated, and sorted; the repository root itself is represented as ".".
func discoverSkillPathsInRepo(cloneDir string) ([]string, error) {
	canonRoot, err := filepath.EvalSymlinks(cloneDir)
	if err != nil {
		return nil, err
	}
	var found []string
	seen := map[string]struct{}{}

	var walk func(relDir string) error
	walk = func(relDir string) error {
		absDir := cloneDir
		if relDir != "" {
			absDir = filepath.Join(cloneDir, relDir)
		}
		info, err := os.Lstat(absDir)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil
		}
		realDir, err := filepath.EvalSymlinks(absDir)
		if err != nil || !pathWithin(canonRoot, realDir) {
			return nil
		}

		skillFile := filepath.Join(absDir, "SKILL.md")
		if sfInfo, err := os.Lstat(skillFile); err == nil {
			if sfInfo.Mode()&os.ModeSymlink == 0 && sfInfo.Mode().IsRegular() {
				selector := "."
				if relDir != "" {
					selector = filepath.ToSlash(filepath.Clean(relDir))
				}
				if _, ok := seen[selector]; !ok {
					seen[selector] = struct{}{}
					found = append(found, selector)
				}
			}
		} else if !os.IsNotExist(err) {
			return err
		}

		entries, err := os.ReadDir(absDir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == ".git" {
				continue
			}
			childRel := name
			if relDir != "" {
				childRel = filepath.Join(relDir, name)
			}
			childAbs := filepath.Join(cloneDir, childRel)
			childInfo, err := os.Lstat(childAbs)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if childInfo.Mode()&os.ModeSymlink != 0 || !childInfo.IsDir() {
				continue
			}
			if err := walk(childRel); err != nil {
				return err
			}
		}
		return nil
	}

	if err := walk(""); err != nil {
		return nil, err
	}
	sort.Strings(found)
	return found, nil
}

func buildDiscoveredForeignSkills(repoAlias string, paths []string) ([]ForeignSkill, error) {
	baseCounts := map[string]int{}
	for _, p := range paths {
		base := repoAlias
		if p != "." {
			base = filepath.Base(filepath.FromSlash(p))
		}
		baseCounts[portableNameKey(base)]++
	}
	usedNames := map[string]struct{}{}
	skills := make([]ForeignSkill, 0, len(paths))
	for _, p := range paths {
		name := repoAlias
		if p != "." {
			base := filepath.Base(filepath.FromSlash(p))
			if baseCounts[portableNameKey(base)] > 1 {
				// Disambiguate duplicate basenames across different subdirectories.
				name = strings.ReplaceAll(p, "/", "-")
			} else {
				name = base
			}
		}
		if !validPathSegment(name) {
			return nil, fmt.Errorf("discovered skill path %q yields non-portable skill name %q", p, name)
		}
		key := portableNameKey(name)
		if _, exists := usedNames[key]; exists {
			return nil, fmt.Errorf("discovered skills have conflicting portable skill name %q (path %q)", name, p)
		}
		usedNames[key] = struct{}{}
		skills = append(skills, ForeignSkill{
			Name: name,
			Path: p,
		})
	}
	return skills, nil
}

func cmdRemotePin(args []string) error {
	fs := flag.NewFlagSet("remote pin", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 || len(rest) > 2 {
		return fmt.Errorf("usage: %s remote pin <repo-alias> [<commit-or-tag>]", appName)
	}
	repoAlias := strings.TrimSpace(rest[0])
	if !validPathSegment(repoAlias) || strings.HasPrefix(repoAlias, "-") {
		return fmt.Errorf("invalid remote repo alias %q", repoAlias)
	}

	explicitPin := ""
	if len(rest) == 2 {
		explicitPin = rest[1]
		if err := validateGitRefValue(explicitPin, "pin"); err != nil {
			return err
		}
	}

	var pinnedVal string
	var lockCommit string
	if err := withStateLock(globalConfigStateLockFileName, func() error {
		configPath, err := globalConfigPath()
		if err != nil {
			return err
		}
		cfg, ok, err := readConfigIfExists(configPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("global config not found: %s; run `%s init --src <path>` first", configPath, appName)
		}
		idx := -1
		configured := make([]string, 0, len(cfg.ForeignSkills))
		for i, r := range cfg.ForeignSkills {
			configured = append(configured, r.Repo)
			if r.Repo == repoAlias {
				idx = i
			}
		}
		if idx < 0 {
			sort.Strings(configured)
			available := "(none)"
			if len(configured) > 0 {
				available = strings.Join(configured, ", ")
			}
			return fmt.Errorf("remote repo %q not found; configured repositories: %s", repoAlias, available)
		}

		targetRepo := cfg.ForeignSkills[idx]
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
		lock, lockErr := readRemoteSkillsLock(lockPath)
		if lockErr == nil {
			lockErr = validateRemoteSkillsLock(lock)
		}
		lockDrifted := false
		lockInconsistent := false
		if lockErr == nil {
			recordCommit := func(c string) {
				c = strings.TrimSpace(c)
				if c == "" {
					return
				}
				if lockCommit == "" {
					lockCommit = c
				} else if lockCommit != c {
					lockInconsistent = true
				}
			}
			for _, entry := range lock.Entries {
				if entry.Repo != targetRepo.Repo {
					continue
				}
				if entry.Repository != targetRepo.Repository || entry.Ref != targetRepo.Ref ||
					!remoteLockPinMatches(entry.Pin, entry.Commit, targetRepo.Pin) {
					lockDrifted = true
					continue
				}
				recordCommit(entry.Commit)
			}
			for _, ws := range lock.WildcardSelectors {
				if ws.Repo != targetRepo.Repo {
					continue
				}
				if ws.Repository != targetRepo.Repository || ws.Ref != targetRepo.Ref ||
					!remoteLockPinMatches(ws.Pin, ws.Commit, targetRepo.Pin) {
					lockDrifted = true
					continue
				}
				recordCommit(ws.Commit)
			}
			if lockDrifted || lockInconsistent {
				lockCommit = ""
			}
		}

		if explicitPin != "" {
			pinnedVal = explicitPin
		} else {
			if lockErr != nil {
				return fmt.Errorf("cannot auto-pin %q because remote skills lock is invalid (%v); run `%s update remote-skills %s` or pass an explicit <commit-or-tag>", repoAlias, lockErr, appName, repoAlias)
			}
			if lockDrifted {
				return fmt.Errorf("remote repo %q lock does not match current repository/ref/pin; run `%s update remote-skills %s` first or pass an explicit <commit-or-tag>", repoAlias, appName, repoAlias)
			}
			if lockInconsistent {
				return fmt.Errorf("remote repo %q has inconsistent commits in %s; run `%s update remote-skills %s` or pass an explicit <commit-or-tag>", repoAlias, remoteSkillsLockFileName, appName, repoAlias)
			}
			if lockCommit == "" {
				return fmt.Errorf("remote repo %q has not been synchronized yet; run `%s update remote-skills %s` first or pass an explicit <commit-or-tag>", repoAlias, appName, repoAlias)
			}
			if err := validateGitRefValue(lockCommit, "pin"); err != nil {
				return fmt.Errorf("invalid commit %q in remote skills lock for %q: %w", lockCommit, repoAlias, err)
			}
			pinnedVal = lockCommit
		}

		nextRepos := make([]ForeignSkillRepository, len(cfg.ForeignSkills))
		for i, r := range cfg.ForeignSkills {
			r.Skills = append([]ForeignSkill(nil), r.Skills...)
			if i == idx {
				r.Pin = pinnedVal
			}
			nextRepos[i] = r
		}
		if err := validateForeignSkills(nextRepos); err != nil {
			return err
		}
		cfg.ForeignSkills = nextRepos
		return writeGlobalConfigFile(configPath, cfg)
	}); err != nil {
		return err
	}

	fmt.Printf("pinned remote repo %q to %s\n", repoAlias, pinnedVal)
	if lockCommit == "" || lockCommit != pinnedVal {
		fmt.Printf("run `%s update remote-skills %s` to synchronize\n", appName, repoAlias)
	}
	return nil
}

func cmdRemoteUnpin(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{
		"ref": true,
	})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("remote unpin", flag.ContinueOnError)
	refFlag := fs.String("ref", "", "optional git branch or tag to restore/update when unpinning")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	refProvided := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "ref" {
			refProvided = true
		}
	})
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s remote unpin <repo-alias> [--ref <ref>]", appName)
	}
	repoAlias := strings.TrimSpace(fs.Arg(0))
	if !validPathSegment(repoAlias) || strings.HasPrefix(repoAlias, "-") {
		return fmt.Errorf("invalid remote repo alias %q", repoAlias)
	}
	if refProvided {
		if err := validateGitRefValue(*refFlag, "--ref"); err != nil {
			return err
		}
	}

	var restoredRef string
	if err := withStateLock(globalConfigStateLockFileName, func() error {
		configPath, err := globalConfigPath()
		if err != nil {
			return err
		}
		cfg, ok, err := readConfigIfExists(configPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("global config not found: %s; run `%s init --src <path>` first", configPath, appName)
		}
		idx := -1
		configured := make([]string, 0, len(cfg.ForeignSkills))
		for i, r := range cfg.ForeignSkills {
			configured = append(configured, r.Repo)
			if r.Repo == repoAlias {
				idx = i
			}
		}
		if idx < 0 {
			sort.Strings(configured)
			available := "(none)"
			if len(configured) > 0 {
				available = strings.Join(configured, ", ")
			}
			return fmt.Errorf("remote repo %q not found; configured repositories: %s", repoAlias, available)
		}

		nextRepos := make([]ForeignSkillRepository, len(cfg.ForeignSkills))
		for i, r := range cfg.ForeignSkills {
			r.Skills = append([]ForeignSkill(nil), r.Skills...)
			if i == idx {
				r.Pin = ""
				if refProvided {
					r.Ref = *refFlag
				}
				restoredRef = r.Ref
			}
			nextRepos[i] = r
		}
		if err := validateForeignSkills(nextRepos); err != nil {
			return err
		}
		cfg.ForeignSkills = nextRepos
		return writeGlobalConfigFile(configPath, cfg)
	}); err != nil {
		return err
	}

	if refProvided {
		fmt.Printf("unpinned remote repo %q (ref=%s)\n", repoAlias, restoredRef)
	} else if restoredRef != "" {
		fmt.Printf("unpinned remote repo %q (restored ref=%s)\n", repoAlias, restoredRef)
	} else {
		fmt.Printf("unpinned remote repo %q\n", repoAlias)
	}
	fmt.Printf("run `%s update remote-skills %s` to synchronize\n", appName, repoAlias)
	return nil
}

func cmdRemoteRemove(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{
		"path": true,
	})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("remote remove", flag.ContinueOnError)
	pathFlag := fs.String("path", "", "optional skill path selector to remove from the repo")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	pathProvided := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "path" {
			pathProvided = true
		}
	})
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: %s remote remove <repo-alias> [--path <path>]", appName)
	}
	repoAlias := strings.TrimSpace(fs.Arg(0))

	if err := withStateLock(globalConfigStateLockFileName, func() error {
		configPath, err := globalConfigPath()
		if err != nil {
			return err
		}
		cfg, ok, err := readConfigIfExists(configPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("global config not found: %s; run `%s init --src <path>` first", configPath, appName)
		}

		idx := -1
		for i, r := range cfg.ForeignSkills {
			if r.Repo == repoAlias {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("remote repo %q not found", repoAlias)
		}

		nextRepos := make([]ForeignSkillRepository, 0, len(cfg.ForeignSkills))
		if !pathProvided {
			nextRepos = append(nextRepos, cfg.ForeignSkills[:idx]...)
			nextRepos = append(nextRepos, cfg.ForeignSkills[idx+1:]...)
		} else {
			rawTarget := strings.TrimSpace(*pathFlag)
			if rawTarget == "" {
				return errors.New("--path must not be empty")
			}
			_, targetWild := foreignSkillWildcardParent(rawTarget)
			normTarget := normalizedForeignSkillPath(rawTarget, targetWild)

			repo := cfg.ForeignSkills[idx]
			remaining := make([]ForeignSkill, 0, len(repo.Skills))
			matched := false
			for _, skill := range repo.Skills {
				rawSkillPath := strings.TrimSpace(skill.Path)
				_, skillWild := foreignSkillWildcardParent(rawSkillPath)
				if normalizedForeignSkillPath(rawSkillPath, skillWild) == normTarget {
					matched = true
					continue
				}
				remaining = append(remaining, skill)
			}
			if !matched {
				return fmt.Errorf("path %q not found in remote repo %q", rawTarget, repoAlias)
			}
			if len(remaining) == 0 {
				return fmt.Errorf("cannot remove the last skill path from remote repo %q; remove the whole repository with `%s remote remove %s`", repoAlias, appName, repoAlias)
			}
			for i, r := range cfg.ForeignSkills {
				if i == idx {
					r.Skills = remaining
				}
				nextRepos = append(nextRepos, r)
			}
		}

		if err := validateForeignSkills(nextRepos); err != nil {
			return err
		}
		cfg.ForeignSkills = nextRepos
		return writeGlobalConfigFile(configPath, cfg)
	}); err != nil {
		return err
	}
	if pathProvided {
		fmt.Printf("removed path %q from remote repo %q\n", strings.TrimSpace(*pathFlag), repoAlias)
	} else {
		fmt.Printf("removed remote repo %q\n", repoAlias)
	}
	fmt.Printf("run `%s update remote-skills` to clean cached files\n", appName)
	return nil
}

func updateRemoteSkills(home string, repositories []ForeignSkillRepository) error {
	return updateRemoteSkillsWithEnv(home, repositories, nil)
}

func updateRemoteSkillsWithEnv(home string, repositories []ForeignSkillRepository, cmdEnv []string) error {
	return updateRemoteSkillsFilteredWithEnv(home, repositories, nil, cmdEnv)
}

func updateRemoteSkillsFilteredWithEnv(home string, repositories []ForeignSkillRepository, filterAliases []string, cmdEnv []string) error {
	if err := validateForeignSkills(repositories); err != nil {
		return err
	}
	aliases, err := parseUpdateRepoAliases(filterAliases)
	if err != nil {
		return err
	}
	selectedRepos, targetRepoSet, err := resolveTargetRemoteRepos(repositories, aliases)
	if err != nil {
		return err
	}
	gitPath, err := exec.LookPath("git")
	if err != nil && len(selectedRepos) > 0 {
		return errors.New("git executable not found")
	}

	stateDir := filepath.Join(home, configDirName)
	root := filepath.Join(stateDir, "skills", "third-party")
	lockPath := filepath.Join(stateDir, remoteSkillsLockFileName)
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		return err
	}
	updateLock, err := acquireRemoteSkillsUpdateLock(stateDir)
	if err != nil {
		return err
	}
	defer updateLock.release()

	oldLock, err := readRemoteSkillsLock(lockPath)
	if err != nil {
		return err
	}
	if err := validateRemoteSkillsLock(oldLock); err != nil {
		return err
	}
	managed := remoteSkillEntrySet(oldLock.Entries)
	managedPortable := remoteSkillCollisionEntries(oldLock.Entries)
	managedAliases := map[string]struct{}{}

	if err := rejectSymlinkAncestors(stateDir, root); err != nil {
		return err
	}
	if info, err := os.Lstat(root); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("remote skills root is not a directory: %s", root)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	workDir, err := os.MkdirTemp(stateDir, ".remote-skills-update-")
	if err != nil {
		return err
	}
	preserveWorkDir := false
	defer func() {
		if !preserveWorkDir {
			_ = os.RemoveAll(workDir)
		}
	}()

	snapshot := filepath.Join(workDir, "snapshot")
	if err := copyDirectoryIfExists(root, snapshot); err != nil {
		return fmt.Errorf("stage current remote skills: %w", err)
	}
	if err := os.MkdirAll(snapshot, 0755); err != nil {
		return err
	}

	entries := make([]RemoteSkillLockEntry, 0)
	updatedEntries := make([]RemoteSkillLockEntry, 0)
	repoCommits := make(map[string]string, len(selectedRepos))
	desired := map[string]struct{}{}
	for i, repository := range selectedRepos {
		cloneDir := filepath.Join(workDir, fmt.Sprintf("repo-%d", i))
		if err := shallowClone(gitPath, repository, cloneDir, cmdEnv); err != nil {
			return err
		}
		commit, err := gitOutputWithEnv(gitPath, cmdEnv, "-C", cloneDir, "rev-parse", "HEAD")
		if err != nil {
			return fmt.Errorf("resolve commit for repo %q: %w", repository.Repo, err)
		}
		repoCommits[repository.Repo] = commit
		skills, err := expandForeignSkills(cloneDir, repository)
		if err != nil {
			return fmt.Errorf("repo %q: %w", repository.Repo, err)
		}
		for _, skill := range skills {
			key := remoteSkillOwnershipKey(repository.Repo, skill.Name)
			desired[key] = struct{}{}
			target := filepath.Join(root, repository.Repo, skill.Name)
			stagedTarget := filepath.Join(snapshot, repository.Repo, skill.Name)
			if err := rejectSymlinkAncestors(snapshot, stagedTarget); err != nil {
				return err
			}
			if _, err := os.Lstat(target); err == nil {
				if _, ok := managed[key]; !ok {
					oldKey, alias, err := managedRemoteSkillAlias(root, target, repository.Repo, skill.Name, managedPortable)
					if err != nil {
						return err
					}
					if !alias {
						return fmt.Errorf("remote skill target exists but is not managed by %s: %s", appName, target)
					}
					managedAliases[oldKey] = struct{}{}
				}
			} else if !os.IsNotExist(err) {
				return err
			}

			source, err := validatedSkillSource(cloneDir, skill.Path)
			if err != nil {
				return fmt.Errorf("repo %q skill %q: %w", repository.Repo, skill.Name, err)
			}
			if err := os.RemoveAll(stagedTarget); err != nil {
				return err
			}
			if err := copySkillDirectory(source, stagedTarget); err != nil {
				return fmt.Errorf("stage repo %q skill %q: %w", repository.Repo, skill.Name, err)
			}
			lockEntry := RemoteSkillLockEntry{
				Repo: repository.Repo, Name: skill.Name, Repository: repository.Repository,
				Ref: repository.Ref, Pin: repository.Pin, Path: filepath.ToSlash(filepath.Clean(skill.Path)),
				ConfiguredPath: skill.ConfiguredPath, Commit: commit, Target: target,
			}
			entries = append(entries, lockEntry)
			updatedEntries = append(updatedEntries, lockEntry)
		}
	}

	var removedEntries []RemoteSkillLockEntry
	for _, entry := range oldLock.Entries {
		if targetRepoSet != nil {
			if _, updating := targetRepoSet[entry.Repo]; !updating {
				// Preserve untouched repositories verbatim in lock and cache.
				entries = append(entries, entry)
				continue
			}
		}
		oldKey := remoteSkillOwnershipKey(entry.Repo, entry.Name)
		if _, ok := desired[oldKey]; ok {
			continue
		}
		if _, ok := managedAliases[oldKey]; ok {
			continue
		}
		stagedTarget := filepath.Join(snapshot, entry.Repo, entry.Name)
		if err := rejectSymlinkAncestors(snapshot, stagedTarget); err != nil {
			return err
		}
		if err := os.RemoveAll(stagedTarget); err != nil {
			return fmt.Errorf("stage removal of %s/%s: %w", entry.Repo, entry.Name, err)
		}
		removeEmptyParents(snapshot, filepath.Join(snapshot, entry.Repo))
		removedEntries = append(removedEntries, entry)
	}

	var wildcardSelectors []RemoteWildcardSelectorLock
	if targetRepoSet == nil {
		wildcardSelectors = configuredRemoteWildcardSelectorsWithCommits(repositories, repoCommits)
	} else {
		for _, ws := range oldLock.WildcardSelectors {
			if _, updating := targetRepoSet[ws.Repo]; !updating {
				wildcardSelectors = append(wildcardSelectors, ws)
			}
		}
		wildcardSelectors = append(wildcardSelectors, configuredRemoteWildcardSelectorsWithCommits(selectedRepos, repoCommits)...)
		sortRemoteWildcardSelectors(wildcardSelectors)
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Repo != entries[j].Repo {
			return entries[i].Repo < entries[j].Repo
		}
		return entries[i].Name < entries[j].Name
	})
	newLock := RemoteSkillsLock{
		Version: remoteSkillsLockVersion, UpdatedAt: time.Now().Format(time.RFC3339),
		Entries: entries, WildcardSelectors: wildcardSelectors,
	}
	lockTemp := filepath.Join(workDir, remoteSkillsLockFileName)
	if err := writeRemoteSkillsLock(lockTemp, newLock); err != nil {
		return err
	}
	preserveWorkDir, err = replaceRemoteSkillsState(root, snapshot, lockPath, lockTemp, filepath.Join(workDir, "previous"))
	if err != nil {
		return err
	}

	printRemoteSkillsUpdateSummary(home, selectedRepos, oldLock, updatedEntries, removedEntries, managedAliases, repoCommits)
	return nil
}

type remoteSkillChangeRef struct {
	Repo string
	Name string
}

func shortCommitSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func printRemoteSkillsUpdateSummary(
	home string,
	selectedRepos []ForeignSkillRepository,
	oldLock RemoteSkillsLock,
	updatedEntries []RemoteSkillLockEntry,
	removedEntries []RemoteSkillLockEntry,
	managedAliases map[string]struct{},
	repoCommits map[string]string,
) {
	oldByRepo := map[string]map[string]RemoteSkillLockEntry{}
	for _, entry := range oldLock.Entries {
		if _, ok := oldByRepo[entry.Repo]; !ok {
			oldByRepo[entry.Repo] = map[string]RemoteSkillLockEntry{}
		}
		oldByRepo[entry.Repo][entry.Name] = entry
	}
	oldWildcardsByRepo := map[string][]RemoteWildcardSelectorLock{}
	for _, ws := range oldLock.WildcardSelectors {
		oldWildcardsByRepo[ws.Repo] = append(oldWildcardsByRepo[ws.Repo], ws)
	}
	newByRepo := map[string]map[string]RemoteSkillLockEntry{}
	for _, entry := range updatedEntries {
		if _, ok := newByRepo[entry.Repo]; !ok {
			newByRepo[entry.Repo] = map[string]RemoteSkillLockEntry{}
		}
		newByRepo[entry.Repo][entry.Name] = entry
	}

	changedRepos := map[string]struct{}{}
	var changedSkills []remoteSkillChangeRef
	selectedRepoSet := make(map[string]struct{}, len(selectedRepos))

	for _, repo := range selectedRepos {
		selectedRepoSet[repo.Repo] = struct{}{}
		oldMap := oldByRepo[repo.Repo]
		oldWildcards := oldWildcardsByRepo[repo.Repo]
		newMap := newByRepo[repo.Repo]

		var added []string
		var removed []string
		var oldCommit string
		commitChanged := false

		for name, newEntry := range newMap {
			oldEntry, existed := oldMap[name]
			if !existed {
				added = append(added, name)
				continue
			}
			if oldCommit == "" && oldEntry.Commit != "" {
				oldCommit = oldEntry.Commit
			}
			if oldEntry.Commit != newEntry.Commit {
				commitChanged = true
			}
		}
		for name, oldEntry := range oldMap {
			if oldCommit == "" && oldEntry.Commit != "" {
				oldCommit = oldEntry.Commit
			}
			if _, stillPresent := newMap[name]; stillPresent {
				continue
			}
			if _, aliased := managedAliases[remoteSkillOwnershipKey(repo.Repo, name)]; aliased {
				continue
			}
			removed = append(removed, name)
		}
		if oldCommit == "" {
			for _, ws := range oldWildcards {
				if strings.TrimSpace(ws.Commit) != "" {
					oldCommit = strings.TrimSpace(ws.Commit)
					break
				}
			}
		}
		sort.Strings(added)
		sort.Strings(removed)

		newCommit := repoCommits[repo.Repo]
		if oldCommit != "" && newCommit != "" && oldCommit != newCommit {
			commitChanged = true
		}

		sanitizedURL := sanitizeRepositoryURL(repo.Repository)
		hadOldState := len(oldMap) > 0 || len(oldWildcards) > 0
		if hadOldState && len(added) == 0 && len(removed) == 0 && !commitChanged {
			fmt.Printf("UNCHANGED %s (%s, %s)\n", repo.Repo, sanitizedURL, shortCommitSHA(newCommit))
			continue
		}

		if commitChanged {
			fmt.Printf("UPDATED %s (%s): %s -> %s\n", repo.Repo, sanitizedURL, shortCommitSHA(oldCommit), shortCommitSHA(newCommit))
			changedRepos[repo.Repo] = struct{}{}
			for name := range newMap {
				changedSkills = append(changedSkills, remoteSkillChangeRef{Repo: repo.Repo, Name: name})
			}
		}
		for _, name := range added {
			fmt.Printf("ADDED third-party/%s/%s\n", repo.Repo, name)
			changedRepos[repo.Repo] = struct{}{}
			changedSkills = append(changedSkills, remoteSkillChangeRef{Repo: repo.Repo, Name: name})
		}
		for _, name := range removed {
			fmt.Printf("REMOVED third-party/%s/%s\n", repo.Repo, name)
			changedRepos[repo.Repo] = struct{}{}
			changedSkills = append(changedSkills, remoteSkillChangeRef{Repo: repo.Repo, Name: name})
		}
	}

	// Report skills removed from repositories deleted from config entirely.
	sort.Slice(removedEntries, func(i, j int) bool {
		if removedEntries[i].Repo != removedEntries[j].Repo {
			return removedEntries[i].Repo < removedEntries[j].Repo
		}
		return removedEntries[i].Name < removedEntries[j].Name
	})
	for _, entry := range removedEntries {
		if _, handled := selectedRepoSet[entry.Repo]; handled {
			continue
		}
		fmt.Printf("REMOVED third-party/%s/%s\n", entry.Repo, entry.Name)
		changedRepos[entry.Repo] = struct{}{}
		changedSkills = append(changedSkills, remoteSkillChangeRef{Repo: entry.Repo, Name: entry.Name})
	}

	if len(changedRepos) == 0 && len(changedSkills) == 0 {
		return
	}
	affected := affectedSkillGroupsForRemoteChanges(home, changedRepos, changedSkills)
	if len(affected) == 0 {
		return
	}
	fmt.Printf("affected groups: %s\n", strings.Join(affected, ", "))
	if len(affected) == 1 {
		fmt.Printf("hint: run `%s sync %s` to propagate updates to subscribed projects\n", appName, affected[0])
	} else {
		fmt.Printf("hint: run `%s sync <group>` (e.g. `%s sync %s`) to propagate updates to subscribed projects\n", appName, appName, affected[0])
	}
}

func affectedSkillGroupsForRemoteChanges(home string, changedRepos map[string]struct{}, changedSkills []remoteSkillChangeRef) []string {
	groupsPath := filepath.Join(home, configDirName, skillGroupsFileName)
	if _, err := os.Stat(groupsPath); err != nil {
		return nil
	}
	store, err := readSkillGroupStoreFromPath(groupsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not inspect %s for affected groups: %v\n", skillGroupsFileName, err)
		return nil
	}

	changedExact := make(map[string]struct{}, len(changedSkills))
	changedSkillNames := make(map[string]struct{}, len(changedSkills))
	for _, ref := range changedSkills {
		changedExact["third-party/"+ref.Repo+"/"+ref.Name] = struct{}{}
		changedSkillNames[ref.Name] = struct{}{}
	}

	var affected []string
	for groupName, kinds := range store.groups {
		selectors := kinds.get("skills")
		if groupReferencesRemoteChanges(selectors, changedRepos, changedExact, changedSkillNames) {
			affected = append(affected, groupName)
		}
	}
	sort.Strings(affected)
	return affected
}

func groupReferencesRemoteChanges(selectors []string, changedRepos map[string]struct{}, changedExact map[string]struct{}, changedSkillNames map[string]struct{}) bool {
	for _, raw := range selectors {
		sel := strings.Trim(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "/")
		if sel == "" {
			continue
		}
		if isAllArg(sel) || sel == "third-party" || sel == "third-party/*" {
			return true
		}
		if _, ok := changedExact[sel]; ok {
			return true
		}
		if strings.HasPrefix(sel, "third-party/") {
			rest := strings.TrimPrefix(sel, "third-party/")
			parts := strings.Split(rest, "/")
			if len(parts) == 1 || (len(parts) == 2 && parts[1] == "*") {
				if _, ok := changedRepos[parts[0]]; ok {
					return true
				}
			}
			continue
		}
		if !strings.Contains(sel, "/") {
			if _, ok := changedSkillNames[sel]; ok {
				return true
			}
		}
	}
	return false
}

func acquireRemoteSkillsUpdateLock(stateDir string) (*remoteSkillsUpdateLock, error) {
	path := filepath.Join(stateDir, remoteSkillsUpdateLockFileName)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, fmt.Errorf("open remote skills update lock: %w", err)
	}
	if err := tryLockRemoteSkillsFile(file); err != nil {
		_ = file.Close()
		if errors.Is(err, errRemoteSkillsUpdateLocked) {
			return nil, fmt.Errorf("remote skills update already in progress; lock is held: %s", path)
		}
		return nil, fmt.Errorf("lock remote skills update file: %w", err)
	}
	lock := &remoteSkillsUpdateLock{file: file}
	if err := file.Truncate(0); err != nil {
		_ = lock.release()
		return nil, fmt.Errorf("truncate remote skills update lock: %w", err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		_ = lock.release()
		return nil, fmt.Errorf("seek remote skills update lock: %w", err)
	}
	if _, err := fmt.Fprintf(file, "%d\n", os.Getpid()); err != nil {
		_ = lock.release()
		return nil, fmt.Errorf("write remote skills update lock: %w", err)
	}
	return lock, nil
}

func (lock *remoteSkillsUpdateLock) release() error {
	if lock == nil || lock.file == nil {
		return nil
	}
	unlockErr := unlockRemoteSkillsFile(lock.file)
	closeErr := lock.file.Close()
	lock.file = nil
	return errors.Join(unlockErr, closeErr)
}

func validateForeignSkills(repositories []ForeignSkillRepository) error {
	repos := map[string]struct{}{}
	for _, repository := range repositories {
		if !validPathSegment(repository.Repo) {
			return fmt.Errorf("invalid foreignSkills repo %q", repository.Repo)
		}
		repoKey := portableNameKey(repository.Repo)
		if _, ok := repos[repoKey]; ok {
			return fmt.Errorf("duplicate foreignSkills repo %q", repository.Repo)
		}
		repos[repoKey] = struct{}{}
		if strings.TrimSpace(repository.Repository) == "" {
			return fmt.Errorf("foreignSkills repo %q has empty repository", repository.Repo)
		}
		if err := validateRepositoryURL(repository.Repository); err != nil {
			return fmt.Errorf("foreignSkills repo %q: %w", repository.Repo, err)
		}
		if repository.Ref != "" {
			if err := validateGitRefValue(repository.Ref, "ref"); err != nil {
				return fmt.Errorf("foreignSkills repo %q: %w", repository.Repo, err)
			}
		}
		if repository.Pin != "" {
			if err := validateGitRefValue(repository.Pin, "pin"); err != nil {
				return fmt.Errorf("foreignSkills repo %q: %w", repository.Repo, err)
			}
		}
		if len(repository.Skills) == 0 {
			return fmt.Errorf("foreignSkills repo %q has no skills", repository.Repo)
		}
		skillNames := map[string]struct{}{}
		wildcardSelectors := map[string]struct{}{}
		for _, skill := range repository.Skills {
			if strings.TrimSpace(skill.Path) == "" {
				return fmt.Errorf("foreignSkills repo %q skill %q has empty path", repository.Repo, skill.Name)
			}
			rawPath := strings.TrimSpace(skill.Path)
			wildcardParent, wildcard := foreignSkillWildcardParent(rawPath)
			if strings.Contains(rawPath, "*") && !wildcard {
				return fmt.Errorf("foreignSkills repo %q skill %q has invalid wildcard path %q", repository.Repo, skill.Name, skill.Path)
			}
			if wildcard {
				if skill.Name != "" {
					return fmt.Errorf("foreignSkills repo %q wildcard path %q must not specify name %q", repository.Repo, skill.Path, skill.Name)
				}
				selectorKey := portableNameKey(normalizedForeignSkillPath(skill.Path, true))
				if _, ok := wildcardSelectors[selectorKey]; ok {
					return fmt.Errorf("foreignSkills repo %q has duplicate wildcard selector %q", repository.Repo, skill.Path)
				}
				wildcardSelectors[selectorKey] = struct{}{}
				rawPath = wildcardParent
			} else {
				if !validPathSegment(skill.Name) {
					return fmt.Errorf("foreignSkills repo %q has invalid skill name %q", repository.Repo, skill.Name)
				}
				skillKey := portableNameKey(skill.Name)
				if _, ok := skillNames[skillKey]; ok {
					return fmt.Errorf("foreignSkills repo %q has duplicate skill name %q", repository.Repo, skill.Name)
				}
				skillNames[skillKey] = struct{}{}
			}
			clean := filepath.Clean(rawPath)
			if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				return fmt.Errorf("foreignSkills repo %q skill %q has invalid path %q", repository.Repo, skill.Name, skill.Path)
			}
		}
	}
	return nil
}

func foreignSkillWildcardParent(configuredPath string) (string, bool) {
	if strings.Count(configuredPath, "*") != 1 || !strings.HasSuffix(configuredPath, "/*") {
		return "", false
	}
	parent := strings.TrimSuffix(configuredPath, "/*")
	if parent == "" {
		return "", false
	}
	return parent, true
}

func normalizedForeignSkillPath(configuredPath string, wildcard bool) string {
	configuredPath = strings.TrimSpace(configuredPath)
	if wildcard {
		parent, _ := foreignSkillWildcardParent(configuredPath)
		return filepath.ToSlash(filepath.Clean(parent)) + "/*"
	}
	return filepath.ToSlash(filepath.Clean(configuredPath))
}

func configuredRemoteWildcardSelectorsWithCommits(repositories []ForeignSkillRepository, repoCommits map[string]string) []RemoteWildcardSelectorLock {
	var selectors []RemoteWildcardSelectorLock
	for _, repository := range repositories {
		commit := strings.TrimSpace(repoCommits[repository.Repo])
		for _, skill := range repository.Skills {
			if _, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path)); !wildcard {
				continue
			}
			selectors = append(selectors, RemoteWildcardSelectorLock{
				Repo: repository.Repo, Repository: repository.Repository, Ref: repository.Ref,
				Pin: repository.Pin, Path: normalizedForeignSkillPath(skill.Path, true),
				Commit: commit,
			})
		}
	}
	sortRemoteWildcardSelectors(selectors)
	return selectors
}

func sortRemoteWildcardSelectors(selectors []RemoteWildcardSelectorLock) {
	sort.Slice(selectors, func(i, j int) bool {
		leftRepo, rightRepo := portableNameKey(selectors[i].Repo), portableNameKey(selectors[j].Repo)
		if leftRepo != rightRepo {
			return leftRepo < rightRepo
		}
		leftPath, rightPath := portableNameKey(selectors[i].Path), portableNameKey(selectors[j].Path)
		if leftPath != rightPath {
			return leftPath < rightPath
		}
		if selectors[i].Repo != selectors[j].Repo {
			return selectors[i].Repo < selectors[j].Repo
		}
		return selectors[i].Path < selectors[j].Path
	})
}

func validateGitRefValue(value, fieldName string) error {
	if value == "" || strings.TrimSpace(value) != value {
		return fmt.Errorf("%s must not be empty or have surrounding whitespace", fieldName)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s must not start with '-'", fieldName)
	}
	if strings.HasPrefix(value, "+") {
		return fmt.Errorf("%s must not start with '+'", fieldName)
	}
	if strings.HasPrefix(value, "/") || strings.HasSuffix(value, "/") {
		return fmt.Errorf("invalid %s %q", fieldName, value)
	}
	if strings.HasSuffix(value, ".lock") || strings.Contains(value, ".lock/") {
		return fmt.Errorf("invalid %s %q", fieldName, value)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("%s must not contain whitespace or control characters", fieldName)
		}
	}
	if strings.ContainsAny(value, ":~^?*\\[") || strings.Contains(value, "..") || strings.Contains(value, "@{") || strings.Contains(value, "//") {
		return fmt.Errorf("invalid %s %q", fieldName, value)
	}
	return nil
}

func expandForeignSkills(cloneRoot string, repository ForeignSkillRepository) ([]expandedForeignSkill, error) {
	var expanded []expandedForeignSkill
	for _, skill := range repository.Skills {
		parent, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path))
		if !wildcard {
			expanded = append(expanded, expandedForeignSkill{
				ForeignSkill: skill, ConfiguredPath: normalizedForeignSkillPath(skill.Path, false),
			})
			continue
		}
		parentDir, err := validatedRepositoryDirectory(cloneRoot, parent)
		if err != nil {
			return nil, fmt.Errorf("wildcard path %q: %w", skill.Path, err)
		}
		children, err := os.ReadDir(parentDir)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if !child.IsDir() {
				continue
			}
			skillFile := filepath.Join(parentDir, child.Name(), "SKILL.md")
			info, err := os.Lstat(skillFile)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if !validPathSegment(child.Name()) {
				return nil, fmt.Errorf("wildcard path %q found non-portable skill name %q", skill.Path, child.Name())
			}
			expanded = append(expanded, expandedForeignSkill{
				ForeignSkill: ForeignSkill{
					Name: child.Name(),
					Path: filepath.ToSlash(filepath.Join(filepath.Clean(parent), child.Name())),
				},
				ConfiguredPath: normalizedForeignSkillPath(skill.Path, true),
			})
		}
	}

	sort.Slice(expanded, func(i, j int) bool {
		left, right := portableNameKey(expanded[i].Name), portableNameKey(expanded[j].Name)
		if left != right {
			return left < right
		}
		if expanded[i].Name != expanded[j].Name {
			return expanded[i].Name < expanded[j].Name
		}
		return expanded[i].Path < expanded[j].Path
	})
	seen := map[string]struct{}{}
	for _, skill := range expanded {
		key := portableNameKey(skill.Name)
		if _, ok := seen[key]; ok {
			return nil, fmt.Errorf("expanded skills contain duplicate portable name %q", skill.Name)
		}
		seen[key] = struct{}{}
	}
	return expanded, nil
}

func validatedRepositoryDirectory(cloneRoot, configuredPath string) (string, error) {
	root, err := filepath.EvalSymlinks(cloneRoot)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(cloneRoot, filepath.Clean(strings.TrimSpace(configuredPath))))
	if err != nil {
		return "", fmt.Errorf("directory not found: %s", configuredPath)
	}
	if !pathWithin(root, dir) {
		return "", fmt.Errorf("directory escapes repository: %s", configuredPath)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("path is not a directory: %s", configuredPath)
	}
	return dir, nil
}

func validPathSegment(value string) bool {
	if value == "" || value == "." || value == ".." || strings.TrimSpace(value) != value || strings.HasSuffix(value, ".") {
		return false
	}
	if filepath.Base(value) != value || strings.ContainsAny(value, `/\\<>:"|?*`) {
		return false
	}
	for _, r := range value {
		if r < 32 {
			return false
		}
	}
	base := portableNameKey(strings.SplitN(value, ".", 2)[0])
	if base == "con" || base == "prn" || base == "aux" || base == "nul" ||
		(len(base) == 4 && (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && base[3] >= '1' && base[3] <= '9') {
		return false
	}
	return true
}

func portableNameKey(value string) string {
	return strings.ToLower(value)
}

var (
	outputURLTokenPattern = regexp.MustCompile(
		`[A-Za-z][A-Za-z0-9+.-]*://[^\s'"<>]+` +
			`|[^\s'"<>@/]+@[^\s'"<>:/]+:[^\s'"<>]+` +
			`|[A-Za-z0-9][A-Za-z0-9._-]*:[^\s'"<>]*[/?#][^\s'"<>]*`,
	)
	scpPassPattern = regexp.MustCompile(`([^/@:\s]+:[^/@\s]+)@`)
)

func isDiagnosticLogPrefix(host string) bool {
	if strings.Contains(host, ".") {
		return false
	}
	switch strings.ToLower(host) {
	case "fatal", "error", "warning", "hint", "remote":
		return true
	default:
		return false
	}
}

func validateRepositoryURL(rawURL string) error {
	if strings.TrimSpace(rawURL) != rawURL || rawURL == "" {
		return errors.New("repository URL must not be empty or have surrounding whitespace")
	}
	if strings.HasPrefix(rawURL, "-") {
		return errors.New("repository URL must not start with '-'")
	}
	if strings.ContainsFunc(rawURL, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	}) {
		return errors.New("repository URL must not contain control characters")
	}
	if strings.Contains(rawURL, "://") {
		if strings.Contains(rawURL, "#") {
			return errors.New("repository URL must not contain a fragment")
		}
		parsed, err := url.Parse(rawURL)
		if err != nil {
			return fmt.Errorf("invalid repository URL: %s", sanitizeRepositoryURL(rawURL))
		}
		if parsed.ForceQuery || parsed.RawQuery != "" {
			return errors.New("repository URL must not contain a query string")
		}
		if parsed.Fragment != "" {
			return errors.New("repository URL must not contain a fragment")
		}
		if parsed.User != nil {
			scheme := strings.ToLower(parsed.Scheme)
			switch scheme {
			case "ssh", "git":
				if _, hasPass := parsed.User.Password(); hasPass {
					return errors.New("repository URL must not contain embedded password credentials; use SSH keys or a git credential helper")
				}
				if parsed.User.Username() == "" {
					return errors.New("repository URL has empty SSH username")
				}
			default:
				return errors.New("repository URL must not contain embedded credentials; use a git credential helper or SSH keys instead")
			}
		}
		return nil
	}
	// Check SCP-style [user[:pass]@]host:path (ignoring local paths, and plain
	// Windows drive paths without ?/# on Windows). On Unix, [A-Za-z]:/path is
	// an SCP single-character SSH host alias with an absolute path.
	if !strings.HasPrefix(rawURL, "/") && !strings.HasPrefix(rawURL, ".") && !strings.HasPrefix(rawURL, "~") && !isLocalWindowsDriveRepo(rawURL) {
		slashIdx := strings.IndexByte(rawURL, '/')
		colonIdx := strings.IndexByte(rawURL, ':')
		atIdx := strings.IndexByte(rawURL, '@')
		if atIdx >= 0 && (slashIdx < 0 || atIdx < slashIdx) {
			afterAt := rawURL[atIdx+1:]
			if strings.Contains(afterAt, ":") {
				userinfo := rawURL[:atIdx]
				if userinfo == "" || strings.Contains(userinfo, ":") || strings.ContainsFunc(userinfo, unicode.IsSpace) {
					return errors.New("repository URL must not contain embedded password credentials; use SSH keys instead")
				}
				if strings.Contains(rawURL, "?") {
					return errors.New("repository URL must not contain a query string")
				}
				if strings.Contains(rawURL, "#") {
					return errors.New("repository URL must not contain a fragment")
				}
			}
		} else if colonIdx > 0 && (slashIdx < 0 || colonIdx < slashIdx) {
			if strings.Contains(rawURL, "?") {
				return errors.New("repository URL must not contain a query string")
			}
			if strings.Contains(rawURL, "#") {
				return errors.New("repository URL must not contain a fragment")
			}
		}
	}
	return nil
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 3 {
		return false
	}
	c := p[0]
	return ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isLocalWindowsDriveRepo(p string) bool {
	return runtime.GOOS == "windows" && isWindowsDrivePath(p) && !strings.ContainsAny(p, "?#")
}

func sanitizeRepositoryURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "<invalid-url>"
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	}) {
		return "<invalid-url>"
	}
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil || parsed.Scheme == "" {
			return "<invalid-url>"
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "file" && parsed.Host == "" {
			return "<invalid-url>"
		}
		redactedUser := false
		if parsed.User != nil {
			_, hasPass := parsed.User.Password()
			if hasPass || (scheme != "ssh" && scheme != "git") {
				parsed.User = nil
				redactedUser = true
			}
		}
		parsed.ForceQuery = false
		parsed.RawQuery = ""
		parsed.Fragment = ""
		out := parsed.String()
		if redactedUser {
			out = strings.Replace(out, "://", "://***@", 1)
		}
		return out
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, ".") || strings.HasPrefix(trimmed, "~") || (isWindowsDrivePath(trimmed) && !strings.ContainsAny(trimmed, "?#")) {
		return trimmed
	}
	// Structurally sanitize SCP-style [user[:pass]@]host:path.
	slashIdx := strings.IndexByte(trimmed, '/')
	colonIdx := strings.IndexByte(trimmed, ':')
	atIdx := strings.IndexByte(trimmed, '@')
	if atIdx >= 0 && (slashIdx < 0 || atIdx < slashIdx) {
		afterAt := trimmed[atIdx+1:]
		hostColon := strings.IndexByte(afterAt, ':')
		if hostColon <= 0 || hostColon == len(afterAt)-1 {
			return "<invalid-url>"
		}
		userinfo := trimmed[:atIdx]
		if idx := strings.IndexAny(afterAt, "?#"); idx >= 0 {
			afterAt = afterAt[:idx]
		}
		if hostColon >= len(afterAt)-1 {
			return "<invalid-url>"
		}
		if userinfo == "" || strings.Contains(userinfo, ":") || strings.ContainsFunc(userinfo, unicode.IsSpace) {
			return "***@" + afterAt
		}
		return userinfo + "@" + afterAt
	}
	if colonIdx > 0 && (slashIdx < 0 || colonIdx < slashIdx) {
		if colonIdx == len(trimmed)-1 {
			return "<invalid-url>"
		}
		if idx := strings.IndexAny(trimmed, "?#"); idx >= 0 {
			trimmed = trimmed[:idx]
		}
		if colonIdx >= len(trimmed)-1 {
			return "<invalid-url>"
		}
		return trimmed
	}
	return "<invalid-url>"
}

func isURLTokenLeftBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\'', '"', '(', '[', '{', '<', ',', ';', '=':
		return true
	default:
		return false
	}
}

func tokenHasLeadingScheme(tok string) bool {
	schemeIdx := strings.Index(tok, "://")
	if schemeIdx <= 0 {
		return false
	}
	return strings.IndexByte(tok, ':') == schemeIdx
}

func tokenIsUserAtSCP(tok string) bool {
	slashIdx := strings.IndexByte(tok, '/')
	atIdx := strings.IndexByte(tok, '@')
	if atIdx <= 0 || (slashIdx >= 0 && atIdx >= slashIdx) {
		return false
	}
	return strings.Contains(tok[atIdx+1:], ":")
}

func sanitizeOutputCredentials(text string) string {
	matches := outputURLTokenPattern.FindAllStringIndex(text, -1)
	if len(matches) > 0 {
		var b strings.Builder
		b.Grow(len(text))
		last := 0
		for _, m := range matches {
			start, end := m[0], m[1]
			tok := text[start:end]
			// For userless host:path tokens (not starting with scheme:// or
			// user@host:), require a clean left boundary so embedded local path
			// segments (e.g. "/dir/file.d:x/y") are not misclassified, preserve
			// plain Windows drive paths (e.g. "C:/dir/file.txt" with no ?/#),
			// and unwrap compact diagnostic prefixes (e.g. "remote:https://...")
			// only when the remainder itself starts with a nested URL token.
			if !tokenHasLeadingScheme(tok) && !tokenIsUserAtSCP(tok) {
				if start > 0 && !isURLTokenLeftBoundary(text[start-1]) {
					continue
				}
				if colonIdx := strings.IndexByte(tok, ':'); colonIdx > 0 {
					host := tok[:colonIdx]
					afterColon := tok[colonIdx+1:]
					if isWindowsDrivePath(tok) && !strings.ContainsAny(afterColon, "?#") {
						continue
					}
					if isDiagnosticLogPrefix(host) && afterColon != "" {
						if nested := outputURLTokenPattern.FindStringIndex(afterColon); nested != nil && nested[0] == 0 {
							b.WriteString(text[last : start+colonIdx+1])
							b.WriteString(sanitizeOutputCredentials(afterColon))
							last = end
							continue
						}
					}
				}
			}
			b.WriteString(text[last:start])
			trimmed := strings.TrimRight(tok, ".,;)]}")
			suffix := tok[len(trimmed):]
			if trimmed == "" {
				b.WriteString(tok)
			} else {
				b.WriteString(sanitizeRepositoryURL(trimmed))
				b.WriteString(suffix)
			}
			last = end
		}
		b.WriteString(text[last:])
		text = b.String()
	}
	// Defense-in-depth for bare user:pass@host tokens without a scheme or :path.
	return scpPassPattern.ReplaceAllString(text, `***@`)
}

func shallowClone(gitPath string, repository ForeignSkillRepository, target string, cmdEnv []string) error {
	env := cmdEnv
	if len(env) == 0 {
		env = os.Environ()
	}
	pin := strings.TrimSpace(repository.Pin)
	if pin != "" {
		if err := validateGitRefValue(pin, "pin"); err != nil {
			return fmt.Errorf("repo %q: %w", repository.Repo, err)
		}
		return checkoutPinnedRepository(gitPath, repository, pin, target, env)
	}
	args := []string{"clone", "--depth", "1"}
	if strings.TrimSpace(repository.Ref) != "" {
		if err := validateGitRefValue(strings.TrimSpace(repository.Ref), "ref"); err != nil {
			return fmt.Errorf("repo %q: %w", repository.Repo, err)
		}
		args = append(args, "--branch", strings.TrimSpace(repository.Ref), "--single-branch")
	}
	args = append(args, "--", repository.Repository, target)
	cmd := exec.Command(gitPath, args...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("clone repo %q from %s: %w: %s", repository.Repo, sanitizeRepositoryURL(repository.Repository), err, sanitizeOutputCredentials(strings.TrimSpace(string(output))))
	}
	return nil
}

func checkoutPinnedRepository(gitPath string, repository ForeignSkillRepository, pin, target string, env []string) error {
	sanitizedURL := sanitizeRepositoryURL(repository.Repository)
	runGit := func(args ...string) (string, error) {
		cmd := exec.Command(gitPath, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return sanitizeOutputCredentials(strings.TrimSpace(string(out))), err
	}

	// Fast path: shallow fetch the pinned tag or commit SHA directly.
	if err := os.MkdirAll(target, 0755); err != nil {
		return err
	}
	fastOK := false
	if _, err := runGit("-C", target, "init", "-q"); err == nil {
		if _, err := runGit("-C", target, "remote", "add", "origin", "--", repository.Repository); err == nil {
			if _, err := runGit("-C", target, "fetch", "--depth", "1", "origin", pin); err == nil {
				if _, err := runGit("-C", target, "checkout", "--detach", "FETCH_HEAD", "--"); err == nil {
					fastOK = true
				}
			}
		}
	}
	if fastOK {
		return nil
	}

	// Fallback: full clone (needed when remote/local git server does not
	// advertise arbitrary or abbreviated commit SHAs for shallow fetch), then
	// detach HEAD at the exact pinned commit/tag.
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	if out, err := runGit("clone", "--", repository.Repository, target); err != nil {
		return fmt.Errorf("clone repo %q from %s: %w: %s", repository.Repo, sanitizedURL, err, out)
	}
	if out, err := runGit("-C", target, "checkout", "--detach", pin, "--"); err != nil {
		return fmt.Errorf("checkout pin %q in repo %q (%s): %w: %s", pin, repository.Repo, sanitizedURL, err, out)
	}
	return nil
}

func gitOutputWithEnv(gitPath string, cmdEnv []string, args ...string) (string, error) {
	cmd := exec.Command(gitPath, args...)
	if len(cmdEnv) > 0 {
		cmd.Env = cmdEnv
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", sanitizeOutputCredentials(strings.Join(args, " ")), err, sanitizeOutputCredentials(strings.TrimSpace(string(output))))
	}
	return strings.TrimSpace(string(output)), nil
}

func validatedSkillSource(cloneRoot, configuredPath string) (string, error) {
	root, err := filepath.EvalSymlinks(cloneRoot)
	if err != nil {
		return "", err
	}
	source, err := filepath.EvalSymlinks(filepath.Join(cloneRoot, filepath.Clean(strings.TrimSpace(configuredPath))))
	if err != nil {
		return "", fmt.Errorf("skill path not found: %s", configuredPath)
	}
	if !pathWithin(root, source) {
		return "", fmt.Errorf("skill path escapes repository: %s", configuredPath)
	}
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("skill path is not a directory: %s", configuredPath)
	}
	skillFile := filepath.Join(source, "SKILL.md")
	info, err = os.Stat(skillFile)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("SKILL.md not found under %s", configuredPath)
		}
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("SKILL.md is not a regular file under %s", configuredPath)
	}
	return source, nil
}

func pathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func rejectSymlinkAncestors(root, target string) error {
	for path := filepath.Dir(target); path != root; path = filepath.Dir(path) {
		if !pathWithin(root, path) {
			return fmt.Errorf("remote skill target escapes managed root: %s", target)
		}
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("remote skill target has symbolic link ancestor: %s", path)
		}
	}
	return nil
}

func copyDirectoryIfExists(source, target string) error {
	if _, err := os.Lstat(source); err != nil {
		if os.IsNotExist(err) {
			return os.MkdirAll(target, 0755)
		}
		return err
	}
	return copyDirectory(source, target)
}

func copyDirectory(source, target string) error {
	return copyDirectoryContents(source, target, false)
}

func copySkillDirectory(source, target string) error {
	return copyDirectoryContents(source, target, true)
}

func copyDirectoryContents(source, target string, skillSource bool) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, rel)
		if skillSource && rel == ".git" && entry.IsDir() {
			return filepath.SkipDir
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(destination, info.Mode().Perm())
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if skillSource {
				return fmt.Errorf("symbolic links are not supported in remote skills: %s", path)
			}
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, destination)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported file type: %s", path)
		}
		return copyFile(path, destination, info.Mode().Perm())
	})
}

func copyFile(source, target string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func readRemoteSkillsLock(path string) (RemoteSkillsLock, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return RemoteSkillsLock{}, nil
		}
		return RemoteSkillsLock{}, err
	}
	var lock RemoteSkillsLock
	if err := json.Unmarshal(data, &lock); err != nil {
		return RemoteSkillsLock{}, fmt.Errorf("invalid remote skills lock %s: %w", path, err)
	}
	return lock, nil
}

func validateRemoteSkillsLock(lock RemoteSkillsLock) error {
	if lock.Version != 0 && lock.Version != remoteSkillsLockVersion {
		return fmt.Errorf("unsupported remote skills lock version %d", lock.Version)
	}
	seen := map[string]struct{}{}
	for _, entry := range lock.Entries {
		if !validPathSegment(entry.Repo) || !validPathSegment(entry.Name) {
			return fmt.Errorf("invalid remote skills lock entry %q/%q", entry.Repo, entry.Name)
		}
		key := remoteSkillCollisionKey(entry.Repo, entry.Name)
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate remote skills lock entry %s/%s", entry.Repo, entry.Name)
		}
		seen[key] = struct{}{}
	}
	selectorSeen := map[string]struct{}{}
	for _, selector := range lock.WildcardSelectors {
		if err := validateRemoteWildcardSelectorLock(selector); err != nil {
			return err
		}
		key := portableNameKey(selector.Repo) + "\x00" + portableNameKey(selector.Path)
		if _, ok := selectorSeen[key]; ok {
			return fmt.Errorf("duplicate remote wildcard selector %s/%s", selector.Repo, selector.Path)
		}
		selectorSeen[key] = struct{}{}
	}
	return nil
}

func validateRemoteWildcardSelectorLock(selector RemoteWildcardSelectorLock) error {
	if !validPathSegment(selector.Repo) {
		return fmt.Errorf("invalid remote wildcard selector repo %q", selector.Repo)
	}
	if strings.TrimSpace(selector.Repository) == "" {
		return fmt.Errorf("remote wildcard selector %s/%s has empty repository", selector.Repo, selector.Path)
	}
	parent, wildcard := foreignSkillWildcardParent(selector.Path)
	if !wildcard || normalizedForeignSkillPath(selector.Path, true) != selector.Path {
		return fmt.Errorf("remote wildcard selector %s has invalid path %q", selector.Repo, selector.Path)
	}
	clean := filepath.Clean(parent)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("remote wildcard selector %s has invalid path %q", selector.Repo, selector.Path)
	}
	return nil
}

func writeRemoteSkillsLock(path string, lock RemoteSkillsLock) error {
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0600)
}

func remoteSkillEntrySet(entries []RemoteSkillLockEntry) map[string]struct{} {
	out := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		out[remoteSkillOwnershipKey(entry.Repo, entry.Name)] = struct{}{}
	}
	return out
}

func remoteSkillCollisionEntries(entries []RemoteSkillLockEntry) map[string]RemoteSkillLockEntry {
	out := make(map[string]RemoteSkillLockEntry, len(entries))
	for _, entry := range entries {
		out[remoteSkillCollisionKey(entry.Repo, entry.Name)] = entry
	}
	return out
}

func managedRemoteSkillAlias(root, newTarget, repo, name string, entries map[string]RemoteSkillLockEntry) (string, bool, error) {
	entry, ok := entries[remoteSkillCollisionKey(repo, name)]
	if !ok {
		return "", false, nil
	}
	oldKey := remoteSkillOwnershipKey(entry.Repo, entry.Name)
	if oldKey == remoteSkillOwnershipKey(repo, name) {
		return "", false, nil
	}
	newInfo, err := os.Lstat(newTarget)
	if err != nil {
		return "", false, err
	}
	oldTarget := filepath.Join(root, entry.Repo, entry.Name)
	oldInfo, err := os.Lstat(oldTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if newInfo.Mode()&os.ModeSymlink != 0 || oldInfo.Mode()&os.ModeSymlink != 0 || !newInfo.IsDir() || !oldInfo.IsDir() {
		return "", false, nil
	}
	if !os.SameFile(newInfo, oldInfo) {
		return "", false, nil
	}
	return oldKey, true, nil
}

func remoteSkillCollisionKey(repo, name string) string {
	return portableNameKey(repo) + "\x00" + portableNameKey(name)
}

func remoteSkillOwnershipKey(repo, name string) string {
	return repo + "\x00" + name
}

func removeEmptyParents(stop, path string) {
	for path != stop && pathWithin(stop, path) {
		if err := os.Remove(path); err != nil {
			return
		}
		path = filepath.Dir(path)
	}
}

func replaceRemoteSkillsState(root, snapshot, lockPath, lockTemp, backup string) (bool, error) {
	hadRoot := false
	if _, err := os.Lstat(root); err == nil {
		hadRoot = true
		if err := remoteSkillsRename(root, backup); err != nil {
			return false, fmt.Errorf("backup current remote skills: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(root), 0755); err != nil {
		return rollbackRemoteSkillsFailure(err, backup, rollbackRemoteSkillsRoot(root, backup, hadRoot, false))
	}
	if err := remoteSkillsRename(snapshot, root); err != nil {
		primary := fmt.Errorf("install remote skills: %w", err)
		return rollbackRemoteSkillsFailure(primary, backup, rollbackRemoteSkillsRoot(root, backup, hadRoot, false))
	}
	lockBackup := backup + "-lock"
	hadLock := false
	if _, err := os.Lstat(lockPath); err == nil {
		hadLock = true
		if err := remoteSkillsRename(lockPath, lockBackup); err != nil {
			primary := fmt.Errorf("backup remote skills lock: %w", err)
			return rollbackRemoteSkillsFailure(primary, backup, rollbackRemoteSkillsRoot(root, backup, hadRoot, true))
		}
	} else if !os.IsNotExist(err) {
		return rollbackRemoteSkillsFailure(err, backup, rollbackRemoteSkillsRoot(root, backup, hadRoot, true))
	}
	if err := remoteSkillsRename(lockTemp, lockPath); err != nil {
		primary := fmt.Errorf("install remote skills lock: %w", err)
		lockRollback := error(nil)
		if hadLock {
			lockRollback = remoteSkillsRename(lockBackup, lockPath)
			if lockRollback != nil {
				lockRollback = fmt.Errorf("restore remote skills lock: %w", lockRollback)
			}
		}
		rootRollback := rollbackRemoteSkillsRoot(root, backup, hadRoot, true)
		return rollbackRemoteSkillsFailure(primary, backup, errors.Join(lockRollback, rootRollback))
	}
	return false, nil
}

func rollbackRemoteSkillsRoot(root, backup string, hadRoot, removeCurrent bool) error {
	var rollbackErrors []error
	if removeCurrent {
		if err := remoteSkillsRemoveAll(root); err != nil {
			rollbackErrors = append(rollbackErrors, fmt.Errorf("remove partially installed remote skills: %w", err))
		}
	}
	if hadRoot {
		if err := remoteSkillsRename(backup, root); err != nil {
			rollbackErrors = append(rollbackErrors, fmt.Errorf("restore previous remote skills: %w", err))
		}
	}
	return errors.Join(rollbackErrors...)
}

func rollbackRemoteSkillsFailure(primary error, backup string, rollbackErr error) (bool, error) {
	if rollbackErr == nil {
		return false, primary
	}
	recoveryDir := filepath.Dir(backup)
	return true, errors.Join(primary, fmt.Errorf("rollback failed; recovery files preserved in %s: %w", recoveryDir, rollbackErr))
}
