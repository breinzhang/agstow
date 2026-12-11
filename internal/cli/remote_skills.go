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
	Path       string `json:"path"`
}

type RemoteSkillLockEntry struct {
	Repo           string `json:"repo"`
	Name           string `json:"name"`
	Repository     string `json:"repository"`
	Ref            string `json:"ref,omitempty"`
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
	if len(args) != 1 || args[0] != "remote-skills" {
		return fmt.Errorf("usage: %s update remote-skills", appName)
	}
	return cmdUpdateRemoteSkills()
}

func cmdUpdateRemoteSkills() error {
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
	return updateRemoteSkillsWithEnv(home, cfg.ForeignSkills, env)
}

func cmdRemote(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: %s remote <list|add|remove> ...", appName)
	}
	switch args[0] {
	case "list", "ls":
		return cmdRemoteList(args[1:])
	case "add":
		return cmdRemoteAdd(args[1:])
	case "remove", "rm":
		return cmdRemoteRemove(args[1:])
	default:
		return fmt.Errorf("unknown remote subcommand %q; usage: %s remote <list|add|remove> ...", args[0], appName)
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
		if lockErr != nil {
			fmt.Printf("%s  %s  ref=%s  status=invalid-lock (needs-resync)\n", repo.Repo, sanitizeRepositoryURL(repo.Repository), refText)
		} else {
			syncedCount, staleCount, status := remoteRepoSyncSummary(home, repo, lock)
			if staleCount > 0 {
				fmt.Printf("%s  %s  ref=%s  status=%s (%d synced, %d stale)\n", repo.Repo, sanitizeRepositoryURL(repo.Repository), refText, status, syncedCount, staleCount)
			} else {
				fmt.Printf("%s  %s  ref=%s  status=%s (%d synced)\n", repo.Repo, sanitizeRepositoryURL(repo.Repository), refText, status, syncedCount)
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
			if !currentWildcardSelector(lock.WildcardSelectors, repo, selector) {
				missingLock = true
				continue
			}
			for _, entry := range lock.Entries {
				if entry.Repo != repo.Repo || entry.Repository != repo.Repository || entry.Ref != repo.Ref {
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
		if ws.Repository != repo.Repository || ws.Ref != repo.Ref {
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
		return fmt.Errorf("usage: %s remote add <repo-alias> [<git-url>] [--ref <ref>] --path <path> [--path <path>...] [--name <name>] [--sync]", appName)
	}
	repoAlias := strings.TrimSpace(rest[0])
	gitURL := ""
	if len(rest) == 2 {
		gitURL = strings.TrimSpace(rest[1])
	}
	if len(paths.values) == 0 {
		return errors.New("at least one --path is required")
	}
	nameVal := strings.TrimSpace(*nameFlag)
	if nameProvided && len(paths.values) > 1 {
		return errors.New("--name cannot be used with multiple --path values")
	}
	if nameProvided && nameVal == "" {
		return errors.New("--name must not be empty")
	}

	newSkills := make([]ForeignSkill, 0, len(paths.values))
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
			skillName = filepath.Base(cleanPath)
		}
		newSkills = append(newSkills, ForeignSkill{
			Name: skillName,
			Path: normalizedForeignSkillPath(rawPath, false),
		})
	}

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
			if refProvided && strings.TrimSpace(*refFlag) != existing.Ref {
				return fmt.Errorf("remote repo %q already exists with ref %q (refusing to overwrite with %q)", repoAlias, existing.Ref, strings.TrimSpace(*refFlag))
			}
			existing.Skills = append(existing.Skills, newSkills...)
		} else {
			if gitURL == "" {
				return fmt.Errorf("remote repo %q does not exist yet; <git-url> is required when adding a new repo", repoAlias)
			}
			nextRepos = append(nextRepos, ForeignSkillRepository{
				Repo:       repoAlias,
				Repository: gitURL,
				Ref:        strings.TrimSpace(*refFlag),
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
	fmt.Printf("saved remote repo %q (%d selector(s) added)\n", repoAlias, len(newSkills))
	if *syncFlag {
		return cmdUpdateRemoteSkills()
	}
	fmt.Printf("run `%s update remote-skills` to synchronize remote skills\n", appName)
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
	if err := validateForeignSkills(repositories); err != nil {
		return err
	}
	gitPath, err := exec.LookPath("git")
	if err != nil && len(repositories) > 0 {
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
	wildcardSelectors := configuredRemoteWildcardSelectors(repositories)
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

	var entries []RemoteSkillLockEntry
	desired := map[string]struct{}{}
	for i, repository := range repositories {
		cloneDir := filepath.Join(workDir, fmt.Sprintf("repo-%d", i))
		if err := shallowClone(gitPath, repository, cloneDir, cmdEnv); err != nil {
			return err
		}
		commit, err := gitOutputWithEnv(gitPath, cmdEnv, "-C", cloneDir, "rev-parse", "HEAD")
		if err != nil {
			return fmt.Errorf("resolve commit for repo %q: %w", repository.Repo, err)
		}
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
			entries = append(entries, RemoteSkillLockEntry{
				Repo: repository.Repo, Name: skill.Name, Repository: repository.Repository,
				Ref: repository.Ref, Path: filepath.ToSlash(filepath.Clean(skill.Path)),
				ConfiguredPath: skill.ConfiguredPath, Commit: commit, Target: target,
			})
		}
	}

	for _, entry := range oldLock.Entries {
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

	for _, entry := range entries {
		fmt.Printf("UPDATED remote skill %s/%s\n", entry.Repo, entry.Name)
	}
	for _, entry := range oldLock.Entries {
		oldKey := remoteSkillOwnershipKey(entry.Repo, entry.Name)
		if _, ok := desired[oldKey]; ok {
			continue
		}
		if _, ok := managedAliases[oldKey]; ok {
			continue
		}
		fmt.Printf("REMOVED remote skill %s/%s\n", entry.Repo, entry.Name)
	}
	return nil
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

func configuredRemoteWildcardSelectors(repositories []ForeignSkillRepository) []RemoteWildcardSelectorLock {
	var selectors []RemoteWildcardSelectorLock
	for _, repository := range repositories {
		for _, skill := range repository.Skills {
			if _, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path)); !wildcard {
				continue
			}
			selectors = append(selectors, RemoteWildcardSelectorLock{
				Repo: repository.Repo, Repository: repository.Repository, Ref: repository.Ref,
				Path: normalizedForeignSkillPath(skill.Path, true),
			})
		}
	}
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
	return selectors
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
	args := []string{"clone", "--depth", "1"}
	if strings.TrimSpace(repository.Ref) != "" {
		args = append(args, "--branch", repository.Ref, "--single-branch")
	}
	args = append(args, "--", repository.Repository, target)
	cmd := exec.Command(gitPath, args...)
	if len(cmdEnv) > 0 {
		cmd.Env = cmdEnv
	} else {
		cmd.Env = os.Environ()
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("clone repo %q from %s: %w: %s", repository.Repo, sanitizeRepositoryURL(repository.Repository), err, sanitizeOutputCredentials(strings.TrimSpace(string(output))))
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
