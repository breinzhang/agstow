package cli

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	appName           = "agstow"
	configDirName     = ".agstow"
	configFileName    = "agstow.json"
	projectsDirName   = "projects"
	projectLocksDir   = "locks"
	defaultTargetRoot = ".claude"
)

var errSourceRootNotConfigured = errors.New("sourceRoot is not configured")

// stdoutWriter is the single sink for link-operation chatter (LINK/UNLINK/
// SKIP/MISSING lines). It defaults to the process stdout and can be swapped
// (e.g. to io.Discard by `doctor --fix --json`) without ever mutating the
// global os.Stdout, which other code paths and tests may rely on.
var stdoutWriter io.Writer = os.Stdout

func printLine(a ...interface{}) {
	fmt.Fprintln(stdoutWriter, a...)
}

type Config struct {
	ProjectRoot   string                   `json:"projectRoot,omitempty"`
	SkillGroups   []string                 `json:"skillGroups,omitempty"`
	SourceRoot    string                   `json:"sourceRoot,omitempty"`
	TargetRoot    string                   `json:"targetRoot,omitempty"`
	Proxy         string                   `json:"proxy,omitempty"`
	Links         map[string][]string      `json:"links,omitempty"`
	ForeignSkills []ForeignSkillRepository `json:"foreignSkills,omitempty"`
}

type projectConfigRecord struct {
	ProjectRoot string              `json:"projectRoot,omitempty"`
	SkillGroups []string            `json:"skillGroups,omitempty"`
	SourceRoot  string              `json:"sourceRoot,omitempty"`
	TargetRoot  string              `json:"targetRoot,omitempty"`
	Proxy       string              `json:"proxy,omitempty"`
	Links       map[string][]string `json:"links,omitempty"`
}

type globalConfigRecord struct {
	ProjectRoot   string                   `json:"projectRoot,omitempty"`
	SkillGroups   []string                 `json:"skillGroups,omitempty"`
	SourceRoot    string                   `json:"sourceRoot,omitempty"`
	TargetRoot    string                   `json:"targetRoot,omitempty"`
	Proxy         string                   `json:"proxy,omitempty"`
	Links         map[string][]string      `json:"links,omitempty"`
	ForeignSkills []ForeignSkillRepository `json:"foreignSkills"`
}

type Options struct {
	SourceRoot string
	TargetRoot string
	ConfigPath string
	DryRun     bool
	Force      bool
	Prune      bool
}

type LinkItem struct {
	Kind        string
	Name        string
	Group       string
	Source      string
	Target      string
	OwnerGroups []string
	DirectOwner bool
}

type Lock struct {
	Version    int         `json:"version"`
	UpdatedAt  string      `json:"updatedAt"`
	TargetRoot string      `json:"targetRoot,omitempty"`
	Entries    []LockEntry `json:"entries"`
}

type LockEntry struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	Group       string   `json:"group,omitempty"`
	Source      string   `json:"source"`
	Target      string   `json:"target"`
	LinkType    string   `json:"linkType,omitempty"`
	OwnerGroups []string `json:"ownerGroups,omitempty"`
	DirectOwner bool     `json:"directOwner,omitempty"`
	CreatedAt   string   `json:"createdAt"`
}

func Main() {
	// Hidden dynamic-completion helper used by the generated shell scripts:
	// `agstow __complete <groups|repos|kinds>` prints one word per line.
	// It is read-only and silent on failure, so shells never show errors.
	if len(os.Args) >= 3 && os.Args[1] == "__complete" {
		completionCandidates(os.Args[2])
		return
	}
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "init":
		err = cmdInit(os.Args[2:])
	case "apply":
		err = cmdApply(os.Args[2:])
	case "import":
		err = cmdImport(os.Args[2:])
	case "unimport":
		err = cmdUnimport(os.Args[2:])
	case "sync":
		err = cmdSync(os.Args[2:])
	case "link", "add":
		err = cmdLink(os.Args[2:])
	case "unlink", "remove", "rm", "clean":
		err = cmdUnlink(os.Args[2:])
	case "status", "list", "ls":
		err = cmdStatus(os.Args[2:])
	case "catalog", "browse":
		err = cmdCatalog(os.Args[2:])
	case "projects":
		err = cmdProjects(os.Args[2:])
	case "doctor":
		err = cmdDoctor(os.Args[2:])
	case "completion":
		err = cmdCompletion(os.Args[2:])
	case "remote":
		err = cmdRemote(os.Args[2:])
	case "group":
		err = cmdGroup(os.Args[2:])
	case "update":
		err = cmdUpdate(os.Args[2:])
	case "help", "-h", "--help":
		printUsage()
		return
	case "version", "--version":
		fmt.Println(appName + " v0.2.0")
		return
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`%s - stow and link shared AI coding agent assets into project workspaces.

Usage:
  %[1]s init --src <library-src-root> [--target .claude] [--proxy <url>]
  %[1]s apply [--all] [--config <path>] [--src <root>] [--target .claude] [--force] [--dry-run] [--prune]
  %[1]s import [--config <path>] [--src <root>] [--target .claude] [--force] [--dry-run] <group>
  %[1]s unimport [--target .claude] [--dry-run] <group>
  %[1]s sync [--dry-run] <group>
  %[1]s link [--config <path>] [--src <root>] [--target .claude] [--force] [--dry-run] <skills|kind|all> [name...]
  %[1]s unlink [--config <path>] [--src <root>] [--target .claude] [--dry-run] <skills|kind|all> [--all] [name...]
  %[1]s status|list|ls [--config <path>] [--target .claude]
  %[1]s catalog|browse [kind] [--query <keyword>] [--json] [--src <root>] [--config <path>]
  %[1]s projects [--json]
  %[1]s projects prune [--dry-run] [--json]
  %[1]s projects forget [<project-path>] [--dry-run] [--json]
  %[1]s doctor [--all-projects] [--fix] [--json] [--config <path>]
  %[1]s completion <bash|zsh|fish|powershell>
  %[1]s remote list|ls
  %[1]s remote add <repo-alias> [<git-url>] [--ref <ref>] --path <path> [--path <path>...] [--name <name>] [--sync]
  %[1]s remote remove|rm <repo-alias> [--path <path>]
  %[1]s group list|ls
  %[1]s group show <group>
  %[1]s group add [--no-validate] <group> [selector...]
  %[1]s group remove|rm <group> <selector...>
  %[1]s group delete|del <group>
  %[1]s update remote-skills

Examples:
  %[1]s init --src "/path/to/agent-assets"
  %[1]s init --src "/path/to/agent-assets" --proxy http://127.0.0.1:8080
  %[1]s remote add acme https://github.com/example/skills.git --path "skills/*" --sync
  %[1]s update remote-skills
  %[1]s group add dev example/refactor third-party/acme/review
  %[1]s import dev
  %[1]s sync --dry-run dev
  %[1]s unimport dev
  %[1]s link skills example/refactor
  %[1]s link agents reviewer.md
  %[1]s link commands git/commit.md
  %[1]s link rules style-guide.md
  %[1]s unlink skills example
  %[1]s apply --all
  %[1]s apply --config /path/to/agstow.json --prune

Notes:
  - The target root defaults to .claude under the current working directory.
  - Project metadata is stored centrally under ~/.agstow/projects/<sha256>/.
  - A configured global proxy (http, https, socks5, socks5h) is injected only for remote-skills Git sync.
  - Skills are flattened: skills/example/<skill> or skills/team/frontend/<skill> -> .claude/skills/<skill>.
  - Other kinds are mapped directly: rules/x.md -> .claude/rules/x.md.
  - Existing real files/directories are never overwritten. --force only replaces existing symlinks.
`, appName)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	src := fs.String("src", "", "library src root, e.g. /path/to/agent-assets")
	target := fs.String("target", defaultTargetRoot, "default target root")
	proxy := fs.String("proxy", "", "proxy URL for remote-skills sync, e.g. http://127.0.0.1:8080")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*src) == "" {
		return errors.New("--src is required")
	}
	proxyProvided := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "proxy" {
			proxyProvided = true
		}
	})
	normalizedProxy := ""
	if proxyProvided {
		var err error
		normalizedProxy, err = normalizeProxy(*proxy)
		if err != nil {
			return fmt.Errorf("invalid --proxy: %w", err)
		}
	}
	absSrc, err := absoluteCleanPath(expandVars(*src))
	if err != nil {
		return err
	}
	cfg := Config{SourceRoot: absSrc, TargetRoot: filepath.Clean(expandVars(*target))}
	if err := validateSourceRoot(cfg.SourceRoot); err != nil {
		return err
	}
	p, err := globalConfigPath()
	if err != nil {
		return err
	}
	if err := withStateLock(globalConfigStateLockFileName, func() error {
		if existing, ok, err := readConfigIfExists(p); err != nil {
			return err
		} else if ok {
			existing.SourceRoot = cfg.SourceRoot
			existing.TargetRoot = cfg.TargetRoot
			cfg = existing
		}
		if proxyProvided {
			cfg.Proxy = normalizedProxy
		}
		return writeGlobalConfigFile(p, cfg)
	}); err != nil {
		return err
	}
	fmt.Println("wrote global config:", p)
	return createDefaultSkillGroups()
}

func cmdApply(args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	opts := newCommonOptions(fs)
	allFlag := fs.Bool("all", false, "link all available kinds from sourceRoot and configured remote skills")
	fs.BoolVar(&opts.Prune, "prune", false, "remove symlinks created by this tool but not present in the config")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Pre-lock read-only checks BEFORE taking the project state lock so
	// rejected commands (external --config aliasing managed state/lock files or
	// affected link targets, or bare `apply` on an unconfigured project) have
	// zero side effects and do not even create ~/.agstow/projects/<id>/.state.lock.
	// P0 cleanup: run the external --config safety preflight before any config
	// read, even in --dry-run mode, so configs aliasing managed state are
	// rejected with the unified alias error instead of a JSON parse error.
	if err := preflightExternalConfigBeforeLock(*opts, false); err != nil {
		return err
	}
	if !opts.DryRun {
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		hasConfigured := !isEmptyLinks(preCfg.Links) || len(preCfg.SkillGroups) > 0
		if !hasConfigured && !*allFlag {
			return fmt.Errorf("no links or skill groups configured for this project; run `%s link ...`, `%s import <group>`, or `%s apply --all`", appName, appName, appName)
		}
		if opts.ConfigPath != "" {
			if hasConfigured && *allFlag {
				return fmt.Errorf("cannot use --all when links or skillGroups are already configured for this project")
			}
			preResolveCfg := preCfg
			if !hasConfigured {
				kinds, err := allAvailableKinds(preResolveCfg)
				if err != nil {
					return err
				}
				preResolveCfg.Links = map[string][]string{}
				for _, kind := range kinds {
					preResolveCfg.Links[kind] = []string{"*"}
				}
			}
			preItems, err := resolveConfiguredLinks(preResolveCfg)
			if err != nil {
				return err
			}
			affected, err := applyAffectedTargets(preResolveCfg.TargetRoot, preItems, opts.Prune)
			if err != nil {
				return err
			}
			if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, affected); err != nil {
				return err
			}
		}
	}

	run := func() error {
		readOpts := *opts
		readOpts.DryRun = true
		cfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		if opts.ConfigPath == "" {
			if err := ensureCurrentProjectTargetCompatible(cfg.TargetRoot); err != nil {
				return err
			}
		} else {
			if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, cfg.TargetRoot); err != nil {
				return err
			}
		}
		hasConfigured := !isEmptyLinks(cfg.Links) || len(cfg.SkillGroups) > 0
		if !hasConfigured {
			if !*allFlag {
				return fmt.Errorf("no links or skill groups configured for this project; run `%s link ...`, `%s import <group>`, or `%s apply --all`", appName, appName, appName)
			}
			kinds, err := allAvailableKinds(cfg)
			if err != nil {
				return err
			}
			cfg.Links = map[string][]string{}
			for _, kind := range kinds {
				cfg.Links[kind] = []string{"*"}
			}
		} else if *allFlag {
			return fmt.Errorf("cannot use --all when links or skillGroups are already configured for this project")
		}
		items, err := resolveConfiguredLinks(cfg)
		if err != nil {
			return err
		}
		if opts.ConfigPath != "" {
			// Overlay-only skill groups must NOT be persisted into LockEntry.OwnerGroups
			// because central project agstow.json never subscribed to them. Likewise,
			// if the overlay targets a different targetRoot than the project's persisted
			// subscribed targetRoot, that target is not subscribed to managed.SkillGroups,
			// so overlay group links there record OwnerGroups: nil and DirectOwner: true.
			persistedCfg, managed, managedExists, err := loadPersistedProjectConfig()
			if err != nil {
				return err
			}
			var persistedGroupsForTarget []string
			if managedExists && len(managed.SkillGroups) > 0 && sameTargetPath(persistedCfg.TargetRoot, cfg.TargetRoot) {
				persistedGroupsForTarget = managed.SkillGroups
			}
			filterOverlayOnlyGroupOwnership(items, persistedGroupsForTarget)
		}
		opts.TargetRoot = cfg.TargetRoot
		if opts.ConfigPath != "" {
			affected, err := applyAffectedTargets(cfg.TargetRoot, items, opts.Prune)
			if err != nil {
				return err
			}
			if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, affected); err != nil {
				return err
			}
		}
		if err := preflightLinkItems(items, *opts); err != nil {
			return err
		}
		if opts.Prune {
			if err := preflightPrune(cfg.TargetRoot, linkTargetSet(items)); err != nil {
				return err
			}
		}
		if opts.DryRun {
			linkedTargets, err := linkItemsDryRun(items, *opts)
			if err != nil {
				return err
			}
			if opts.Prune {
				return pruneNotInSet(cfg.TargetRoot, linkedTargets, true)
			}
			return nil
		}

		priorLockSnap, err := snapshotLockFile(cfg.TargetRoot)
		if err != nil {
			return err
		}
		lock, err := readLock(cfg.TargetRoot)
		if err != nil {
			return err
		}
		opLog := &linkOpLog{}
		linkedTargets, err := applyLinksToLock(items, *opts, &lock, opLog, ownershipRefreshKeepDirect)
		if err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
		if opts.Prune {
			if err := pruneLockTargetsWithLog(cfg.TargetRoot, &lock, linkedTargets, opLog); err != nil {
				rbErr := opLog.rollback()
				return errors.Join(err, rbErr)
			}
		}
		if len(items) > 0 || opts.Prune {
			if err := writeLock(cfg.TargetRoot, lock); err != nil {
				rbErr := opLog.rollback()
				return errors.Join(err, rbErr)
			}
		}
		if err := recordCurrentProjectRoot(); err != nil {
			lockRbErr := restoreLockSnapshot(priorLockSnap)
			linkRbErr := opLog.rollback()
			return errors.Join(err, lockRbErr, linkRbErr)
		}
		return opLog.commit()
	}

	if opts.DryRun {
		return run()
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return withProjectStateLock(cwd, run)
}

func cmdLink(args []string) error {
	fs := flag.NewFlagSet("link", flag.ContinueOnError)
	opts := newCommonOptions(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cliSource := opts.SourceRoot
	rest := fs.Args()
	if len(rest) < 1 {
		return errors.New("missing kind: skills, agents, commands or all")
	}
	kind := normalizeKind(rest[0])
	names := rest[1:]

	run := func() error {
		cfg, err := loadEffectiveConfig(*opts)
		if err != nil {
			return err
		}
		if opts.ConfigPath == "" {
			if err := ensureCurrentProjectTargetCompatible(cfg.TargetRoot); err != nil {
				return err
			}
		} else {
			if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, cfg.TargetRoot); err != nil {
				return err
			}
		}
		spec, items, err := resolveLinkCommandSpecAndItems(cfg, kind, names)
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
		if opts.ConfigPath != "" {
			if err := recordCurrentProjectRoot(); err != nil {
				lockRbErr := restoreLockSnapshot(priorLockSnap)
				linkRbErr := opLog.rollback()
				return errors.Join(err, lockRbErr, linkRbErr)
			}
			return opLog.commit()
		}
		configSourceRoot := ""
		if cliSource != "" {
			configSourceRoot = cfg.SourceRoot
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			lockRbErr := restoreLockSnapshot(priorLockSnap)
			linkRbErr := opLog.rollback()
			return errors.Join(err, lockRbErr, linkRbErr)
		}
		if err := mergeProjectConfigLinks(statePath, spec, configSourceRoot, cfg.TargetRoot); err != nil {
			lockRbErr := restoreLockSnapshot(priorLockSnap)
			linkRbErr := opLog.rollback()
			return errors.Join(err, lockRbErr, linkRbErr)
		}
		return opLog.commit()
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
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		_, preItems, err := resolveLinkCommandSpecAndItems(preCfg, kind, names)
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
	return withProjectStateLock(cwd, run)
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

func applyAffectedTargets(targetRoot string, items []LinkItem, prune bool) ([]string, error) {
	affected := linkTargetsFromItems(items)
	if prune {
		preLock, err := readLock(targetRoot)
		if err != nil {
			return nil, err
		}
		keepSet := linkTargetSet(items)
		for _, entry := range preLock.Entries {
			if _, ok := keepSet[lockTargetKey(entry.Target)]; !ok {
				affected = append(affected, entry.Target)
			}
		}
	}
	return affected, nil
}

func cmdUnlink(args []string) error {
	fs := flag.NewFlagSet("unlink", flag.ContinueOnError)
	opts := newCommonOptions(fs)
	allFlag := fs.Bool("all", false, "unlink all symlinks of the selected kind")
	reordered, err := reorderFlags(args, map[string]bool{
		"src":    true,
		"target": true,
		"config": true,
	})
	if err != nil {
		return err
	}
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 1 {
		return errors.New("missing kind: skills, agents, commands or all")
	}
	kind := normalizeKind(rest[0])
	names := rest[1:]
	if kind == "all" {
		*allFlag = true
	}
	if !*allFlag && len(names) == 0 {
		return errors.New("missing name; use --all to remove all symlinks of this kind")
	}

	run := func() error {
		cfg, err := loadEffectiveConfig(*opts)
		if err != nil {
			if !errors.Is(err, errSourceRootNotConfigured) {
				return err
			}
			cfg = Config{TargetRoot: pickTargetRoot(opts.TargetRoot, "")}
		}
		return unlinkItems(cfg, *opts, kind, names, *allFlag)
	}

	// P0 cleanup: preflight external --config before reading it, even in
	// --dry-run mode, so aliasing configs fail with zero side effects.
	if err := preflightExternalConfigBeforeLock(*opts, true); err != nil {
		return err
	}
	if opts.DryRun {
		return run()
	}
	if opts.ConfigPath != "" {
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			if !errors.Is(err, errSourceRootNotConfigured) {
				return err
			}
			preCfg = Config{TargetRoot: pickTargetRoot(opts.TargetRoot, "")}
		}
		preLock, err := readLock(preCfg.TargetRoot)
		if err != nil {
			return err
		}
		preCandidates, _, err := selectLockEntries(preLock, kind, names, *allFlag)
		if err != nil {
			return err
		}
		if len(preCandidates) > 0 {
			targets := make([]string, 0, len(preCandidates))
			for _, e := range preCandidates {
				targets = append(targets, e.Target)
			}
			if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, targets); err != nil {
				return err
			}
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return withProjectStateLock(cwd, run)
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	opts := newCommonOptions(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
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
	lock, err := readLock(cfg.TargetRoot)
	if err != nil {
		return err
	}
	if len(lock.Entries) == 0 {
		fmt.Println("no symlinks recorded by", appName)
		return nil
	}
	sort.Slice(lock.Entries, func(i, j int) bool {
		if lock.Entries[i].Kind != lock.Entries[j].Kind {
			return lock.Entries[i].Kind < lock.Entries[j].Kind
		}
		return lock.Entries[i].Name < lock.Entries[j].Name
	})
	for _, e := range lock.Entries {
		state := inspectLockEntryStatus(cfg.TargetRoot, e)
		group := ""
		if e.Group != "" {
			group = " group=" + e.Group
		}
		fmt.Printf("%-8s %-32s %-8s%s\n  %s -> %s\n", e.Kind, e.Name, state, group, e.Target, e.Source)
	}
	return nil
}

func inspectLockEntryStatus(targetRoot string, e LockEntry) string {
	exists, checkErr := checkLinkRemoval(targetRoot, e)
	if checkErr != nil {
		// For a recorded hardlink whose target is still a regular file inside
		// targetRoot, checkLinkRemoval refuses removal if the recorded source
		// is missing (cannot prove inode identity via os.SameFile). In status,
		// report that condition accurately as "broken" (source missing) while
		// leaving unlink's os.SameFile safety guard untouched.
		if e.LinkType == "hardlink" {
			if err := rejectTargetSymlinkAncestors(targetRoot, e.Target); err == nil {
				if st, lerr := os.Lstat(e.Target); lerr == nil && st.Mode().IsRegular() {
					if _, srcErr := os.Stat(e.Source); os.IsNotExist(srcErr) {
						return "broken"
					}
				}
			}
		}
		return "changed"
	}
	if !exists {
		return "missing"
	}
	if _, srcErr := os.Stat(e.Source); srcErr != nil {
		if os.IsNotExist(srcErr) {
			return "broken"
		}
		return "changed"
	}
	if _, tgtErr := os.Stat(e.Target); tgtErr != nil {
		if os.IsNotExist(tgtErr) {
			return "broken"
		}
		return "changed"
	}
	return "ok"
}

func newCommonOptions(fs *flag.FlagSet) *Options {
	opts := &Options{}
	fs.StringVar(&opts.SourceRoot, "src", "", "library src root")
	fs.StringVar(&opts.TargetRoot, "target", "", "target root; defaults to .claude")
	fs.StringVar(&opts.ConfigPath, "config", "", "optional config file to overlay; managed project state stays under ~/.agstow")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "print actions without changing files")
	fs.BoolVar(&opts.Force, "force", false, "replace existing symlinks when they point to a different source")
	return opts
}

func loadEffectiveConfig(opts Options) (Config, error) {
	cfg := Config{TargetRoot: defaultTargetRoot}

	globalPath, err := globalConfigPath()
	if err != nil {
		return cfg, err
	}
	if c, ok, err := readConfigIfExists(globalPath); err != nil {
		return cfg, err
	} else if ok {
		cfg = mergeConfig(cfg, c)
		cfg.ForeignSkills = append([]ForeignSkillRepository(nil), c.ForeignSkills...)
	}

	projectPath, err := currentProjectConfigPath()
	if err != nil {
		return cfg, err
	}
	if c, ok, err := readConfigIfExists(projectPath); err != nil {
		return cfg, err
	} else if ok {
		cfg = mergeConfig(cfg, c)
	}
	if opts.ConfigPath != "" {
		explicitPath := strings.TrimSpace(expandVars(opts.ConfigPath))
		if c, ok, err := readConfigIfExists(explicitPath); err != nil {
			return cfg, err
		} else if !ok {
			return cfg, fmt.Errorf("config not found: %s", explicitPath)
		} else {
			if c.SourceRoot != "" {
				c.SourceRoot = strings.TrimSpace(expandVars(c.SourceRoot))
			}
			if c.TargetRoot != "" {
				c.TargetRoot = strings.TrimSpace(expandVars(c.TargetRoot))
			}
			cfg = mergeConfig(cfg, c)
		}
	}

	if opts.SourceRoot != "" {
		cfg.SourceRoot = strings.TrimSpace(expandVars(opts.SourceRoot))
	}
	if opts.TargetRoot != "" {
		cfg.TargetRoot = strings.TrimSpace(expandVars(opts.TargetRoot))
	}

	cfg.SourceRoot = strings.TrimSpace(cfg.SourceRoot)
	if cfg.SourceRoot != "" {
		cfg.SourceRoot, err = absoluteCleanPath(cfg.SourceRoot)
		if err != nil {
			return cfg, err
		}
	}
	cfg.TargetRoot = filepath.Clean(cfg.TargetRoot)
	if cfg.TargetRoot == "." || cfg.TargetRoot == "" {
		cfg.TargetRoot = defaultTargetRoot
	}

	return cfg, nil
}

func pickTargetRoot(cliTarget, cfgTarget string) string {
	if cliTarget != "" {
		return filepath.Clean(expandVars(cliTarget))
	}
	if cfgTarget != "" {
		return filepath.Clean(cfgTarget)
	}
	return defaultTargetRoot
}

func filterOverlayOnlyGroupOwnership(items []LinkItem, persistedGroups []string) {
	for i := range items {
		if len(items[i].OwnerGroups) == 0 {
			continue
		}
		var kept []string
		for _, g := range items[i].OwnerGroups {
			if stringSliceContains(persistedGroups, g) {
				kept = append(kept, g)
			}
		}
		items[i].OwnerGroups = kept
		if len(kept) == 0 {
			items[i].DirectOwner = true
		}
	}
}

func linkTargetsFromItems(items []LinkItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Target)
	}
	return out
}

func preflightExternalConfigBeforeLock(opts Options, allowMissingSource bool) error {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, pickTargetRoot(opts.TargetRoot, "")); err != nil {
		return err
	}
	readOpts := opts
	readOpts.DryRun = true
	preCfg, err := loadEffectiveConfig(readOpts)
	if err != nil {
		if allowMissingSource && errors.Is(err, errSourceRootNotConfigured) {
			return ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, pickTargetRoot(opts.TargetRoot, ""))
		}
		return err
	}
	return ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, preCfg.TargetRoot)
}

func ensureExternalConfigSafeForProjectOutputs(configPath, targetRoot string) error {
	if strings.TrimSpace(configPath) == "" {
		return nil
	}
	agstowDir, err := agstowRootDir()
	if err != nil {
		return err
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	targetLockPath, err := lockPath(targetRoot)
	if err != nil {
		return err
	}
	globalPath, err := globalConfigPath()
	if err != nil {
		return err
	}
	stateLockPath := filepath.Join(filepath.Dir(statePath), ".state.lock")
	skillGroupsPath := filepath.Join(agstowDir, skillGroupsFileName)
	remoteSkillsLockPath := filepath.Join(agstowDir, remoteSkillsLockFileName)
	return ensureExternalConfigNotAliasing(configPath, statePath, targetLockPath, globalPath, stateLockPath, skillGroupsPath, remoteSkillsLockPath)
}

type traversedConfigPath struct {
	canonLink string
	hasCanon  bool
	lstat     os.FileInfo
}

const maxConfigSymlinkHops = 40

func splitPathRootAndComponents(absPath string) (string, []string) {
	clean := filepath.Clean(absPath)
	vol := filepath.VolumeName(clean)
	rest := clean[len(vol):]
	root := vol
	if strings.HasPrefix(rest, string(filepath.Separator)) {
		root += string(filepath.Separator)
		rest = strings.TrimLeft(rest, string(filepath.Separator))
	}
	if rest == "" {
		return root, nil
	}
	parts := strings.Split(rest, string(filepath.Separator))
	var out []string
	for _, p := range parts {
		if p != "" && p != "." {
			out = append(out, p)
		}
	}
	return root, out
}

// splitRawPathRootAndSegments splits a raw path into its root and un-cleaned
// path segments WITHOUT collapsing ".." so callers can evaluate symlinks and
// parent traversals in exact POSIX kernel (namei) order.
func splitRawPathRootAndSegments(raw string) (bool, string, []string) {
	vol := filepath.VolumeName(raw)
	rest := raw[len(vol):]
	isAbs := filepath.IsAbs(raw)
	hasLeadingSep := len(rest) > 0 && os.IsPathSeparator(rest[0])
	root := ""
	if isAbs {
		root = vol + string(filepath.Separator)
		for len(rest) > 0 && os.IsPathSeparator(rest[0]) {
			rest = rest[1:]
		}
	} else if hasLeadingSep {
		// Rooted path without a drive letter on Windows (e.g. `\foo\bar`).
		root = string(filepath.Separator)
		for len(rest) > 0 && os.IsPathSeparator(rest[0]) {
			rest = rest[1:]
		}
	}
	var segs []string
	start := 0
	for i := 0; i <= len(rest); i++ {
		if i == len(rest) || os.IsPathSeparator(rest[i]) {
			part := rest[start:i]
			if part != "" && part != "." {
				segs = append(segs, part)
			}
			start = i + 1
		}
	}
	return isAbs, root, segs
}

// collectTraversedConfigPaths walks an external --config path component by
// component in POSIX kernel (namei) order without pre-cleaning "..", following
// every intermediate directory or file symlink (up to maxConfigSymlinkHops) and
// recording every traversed path before any subsequent ".." is applied.
func collectTraversedConfigPaths(configPath string) ([]traversedConfigPath, error) {
	rawExplicit := strings.TrimSpace(expandVars(configPath))
	if rawExplicit == "" {
		return nil, nil
	}

	isAbs, root, rawSegs := splitRawPathRootAndSegments(rawExplicit)
	var cur string
	var remaining []string
	if isAbs {
		cur = root
		remaining = rawSegs
	} else {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		if vol := filepath.VolumeName(rawExplicit); vol != "" {
			// Windows drive-relative path (e.g. C:foo\..\bar).
			driveBase, err := filepath.Abs(vol + ".")
			if err != nil {
				return nil, err
			}
			_, driveRoot, driveSegs := splitRawPathRootAndSegments(driveBase)
			cur = driveRoot
			remaining = append(driveSegs, rawSegs...)
		} else if root != "" {
			// Rooted path without drive letter on Windows (e.g. \foo\..\bar).
			cur = filepath.VolumeName(cwd) + root
			remaining = rawSegs
		} else {
			_, cwdRoot, cwdSegs := splitRawPathRootAndSegments(cwd)
			cur = cwdRoot
			remaining = make([]string, 0, len(cwdSegs)+len(rawSegs))
			remaining = append(remaining, cwdSegs...)
			remaining = append(remaining, rawSegs...)
		}
	}

	var out []traversedConfigPath
	seen := map[string]struct{}{}
	record := func(p string) {
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		tp := traversedConfigPath{}
		if cl, cerr := canonicalLinkPath(clean); cerr == nil {
			tp.canonLink = cl
			tp.hasCanon = true
		}
		if st, serr := os.Lstat(clean); serr == nil {
			tp.lstat = st
		}
		out = append(out, tp)
	}

	record(cur)
	hops := 0
	for len(remaining) > 0 {
		comp := remaining[0]
		remaining = remaining[1:]
		if comp == "" || comp == "." {
			continue
		}
		if comp == ".." {
			// Because cur has already had every traversed component resolved,
			// popping one segment here obeys exact POSIX namei semantics and
			// never collapses ".." over an unresolved symlink.
			cur = filepath.Dir(cur)
			record(cur)
			continue
		}
		next := filepath.Join(cur, comp)
		record(next)
		st, lerr := os.Lstat(next)
		isLink := lerr == nil && st.Mode()&os.ModeSymlink != 0
		var dst string
		var rerr error
		if isLink {
			dst, rerr = os.Readlink(next)
		} else if lerr == nil && runtime.GOOS == "windows" && st.IsDir() {
			if target, err := os.Readlink(next); err == nil && target != "" {
				isLink = true
				dst = target
			}
		}
		if isLink {
			hops++
			if hops > maxConfigSymlinkHops {
				return nil, fmt.Errorf("external --config %s exceeded symlink traversal limit (%d hops)", rawExplicit, maxConfigSymlinkHops)
			}
			if rerr != nil {
				return nil, fmt.Errorf("readlink external --config component %s: %w", next, rerr)
			}
			dstIsAbs, dstRoot, dstSegs := splitRawPathRootAndSegments(dst)
			if dstIsAbs {
				cur = dstRoot
				record(cur)
			} else if dstRoot != "" {
				cur = filepath.VolumeName(cur) + dstRoot
				record(cur)
			}
			nextRem := make([]string, 0, len(dstSegs)+len(remaining))
			nextRem = append(nextRem, dstSegs...)
			nextRem = append(nextRem, remaining...)
			remaining = nextRem
			continue
		}
		cur = next
	}
	return out, nil
}

func ensureExternalConfigNotAliasing(configPath string, outputPaths ...string) error {
	if strings.TrimSpace(configPath) == "" {
		return nil
	}
	explicitPath := strings.TrimSpace(expandVars(configPath))
	traversed, err := collectTraversedConfigPaths(configPath)
	if err != nil {
		return err
	}
	explicitInfo, explicitStatErr := os.Stat(explicitPath)

	for _, outPath := range outputPaths {
		if strings.TrimSpace(outPath) == "" {
			continue
		}
		canonOutLink, outLinkErr := canonicalLinkPath(outPath)
		canonOutAbs, outAbsErr := canonicalTargetRootPath(outPath)
		outLstat, outLstatErr := os.Lstat(outPath)
		for _, tp := range traversed {
			if tp.hasCanon {
				if outLinkErr == nil && sameCleanPath(tp.canonLink, canonOutLink) {
					return fmt.Errorf("external --config %s must not alias managed output file %s", explicitPath, outPath)
				}
				if outAbsErr == nil && sameCleanPath(tp.canonLink, canonOutAbs) {
					return fmt.Errorf("external --config %s must not alias managed output file %s", explicitPath, outPath)
				}
			}
			if tp.lstat != nil && outLstatErr == nil && os.SameFile(tp.lstat, outLstat) {
				return fmt.Errorf("external --config %s must not alias managed output file %s", explicitPath, outPath)
			}
		}
		if explicitStatErr == nil {
			if outInfo, outErr := os.Stat(outPath); outErr == nil && os.SameFile(explicitInfo, outInfo) {
				return fmt.Errorf("external --config %s must not alias managed output file %s", explicitPath, outPath)
			}
		}
	}

	// Reject any external --config path that itself or via any intermediate
	// symlink/.. step along its POSIX traversal aliases or resides anywhere
	// inside ~/.agstow/ (covering agstow.json, skill-groups.json,
	// remote-skills.lock.json, .state.lock, .skill-groups.lock,
	// .global-config.lock, projects/*/agstow.json, and projects/*/locks/*.lock.json).
	if agstowDir, dirErr := agstowRootDir(); dirErr == nil && strings.TrimSpace(agstowDir) != "" {
		canonAgstowLink, agstowLinkErr := canonicalLinkPath(agstowDir)
		canonAgstowAbs, agstowAbsErr := canonicalTargetRootPath(agstowDir)
		agstowLstat, agstowLstatErr := os.Lstat(agstowDir)
		agstowStat, agstowStatErr := os.Stat(agstowDir)
		for _, tp := range traversed {
			if tp.hasCanon {
				if agstowLinkErr == nil && (sameCleanPath(tp.canonLink, canonAgstowLink) || pathWithin(canonAgstowLink, tp.canonLink)) {
					return fmt.Errorf("external --config %s must not alias or reside inside managed state directory %s", explicitPath, agstowDir)
				}
				if agstowAbsErr == nil && (sameCleanPath(tp.canonLink, canonAgstowAbs) || pathWithin(canonAgstowAbs, tp.canonLink)) {
					return fmt.Errorf("external --config %s must not alias or reside inside managed state directory %s", explicitPath, agstowDir)
				}
			}
			if tp.lstat != nil {
				if agstowLstatErr == nil && os.SameFile(tp.lstat, agstowLstat) {
					return fmt.Errorf("external --config %s must not alias or reside inside managed state directory %s", explicitPath, agstowDir)
				}
				if agstowStatErr == nil && os.SameFile(tp.lstat, agstowStat) {
					return fmt.Errorf("external --config %s must not alias or reside inside managed state directory %s", explicitPath, agstowDir)
				}
			}
		}

		// Also reject any external hardlink (or symlink-to-hardlink) outside
		// ~/.agstow/ that shares an inode with any regular file inside ~/.agstow/
		// (e.g., another project's agstow.json, another lock file, or
		// .global-config.lock). Never follow symlinks inside ~/.agstow/.
		if explicitStatErr == nil && explicitInfo.Mode().IsRegular() {
			if agstowStatErr != nil && !os.IsNotExist(agstowStatErr) {
				return fmt.Errorf("cannot verify external --config %s against managed state directory %s: %w", explicitPath, agstowDir, agstowStatErr)
			}
			if agstowStatErr == nil && agstowStat.IsDir() {
				walkRoot := agstowDir
				if agstowLstatErr == nil && agstowLstat.Mode()&os.ModeSymlink != 0 && agstowAbsErr == nil {
					walkRoot = canonAgstowAbs
				}
				var matchedManagedPath string
				walkErr := filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
					if err != nil {
						if os.IsNotExist(err) {
							return nil
						}
						return fmt.Errorf("cannot verify external --config %s against managed state directory %s: %w", explicitPath, p, err)
					}
					if d.IsDir() {
						return nil
					}
					typ := d.Type()
					if typ&os.ModeSymlink != 0 {
						return nil
					}
					if typ != 0 && !typ.IsRegular() {
						return nil
					}
					info, infoErr := d.Info()
					if infoErr != nil {
						if os.IsNotExist(infoErr) {
							return nil
						}
						return fmt.Errorf("cannot verify external --config %s against managed state directory %s: %w", explicitPath, p, infoErr)
					}
					if !info.Mode().IsRegular() {
						return nil
					}
					if os.SameFile(explicitInfo, info) {
						matchedManagedPath = p
						return filepath.SkipAll
					}
					return nil
				})
				if walkErr != nil {
					return walkErr
				}
				if matchedManagedPath != "" {
					return fmt.Errorf("external --config %s must not alias managed state file %s", explicitPath, matchedManagedPath)
				}
			}
		}
	}
	return nil
}

// ensureExternalConfigNotAliasingTargets rejects any external --config file
// whose POSIX path traversal (stepping component-by-component through
// intermediate directory/file symlinks and ".." up to 40 hops) aliases or lies
// inside any link target being created, replaced, pruned, or unlinked.
func ensureExternalConfigNotAliasingTargets(configPath string, targets []string) error {
	if strings.TrimSpace(configPath) == "" || len(targets) == 0 {
		return nil
	}
	explicitPath := strings.TrimSpace(expandVars(configPath))
	traversed, err := collectTraversedConfigPaths(configPath)
	if err != nil {
		return err
	}

	for _, target := range targets {
		if strings.TrimSpace(target) == "" {
			continue
		}
		canonTargetLink, tgtLinkErr := canonicalLinkPath(target)
		targetLstat, targetLstatErr := os.Lstat(target)

		for _, tp := range traversed {
			if tp.hasCanon && tgtLinkErr == nil {
				if sameCleanPath(tp.canonLink, canonTargetLink) || pathWithin(canonTargetLink, tp.canonLink) {
					return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, target)
				}
			}
			if tp.lstat != nil && targetLstatErr == nil && os.SameFile(tp.lstat, targetLstat) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, target)
			}
		}
	}
	return nil
}

func agstowRootDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, configDirName), nil
}

func globalConfigPath() (string, error) {
	dir, err := agstowRootDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, configFileName), nil
}

func currentProjectConfigPath() (string, error) {
	root, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir, err := projectStateDir(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, configFileName), nil
}

func projectStateDir(projectRoot string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	root, err := canonicalTargetRootPath(projectRoot)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(root)))
	return filepath.Join(home, configDirName, projectsDirName, fmt.Sprintf("%x", sum)), nil
}

func loadPersistedProjectConfig() (Config, Config, bool, error) {
	cfg := Config{TargetRoot: defaultTargetRoot}
	globalPath, err := globalConfigPath()
	if err != nil {
		return cfg, Config{}, false, err
	}
	if c, ok, err := readConfigIfExists(globalPath); err != nil {
		return cfg, Config{}, false, err
	} else if ok {
		cfg = mergeConfig(cfg, c)
		cfg.ForeignSkills = append([]ForeignSkillRepository(nil), c.ForeignSkills...)
	}

	projectPath, err := currentProjectConfigPath()
	if err != nil {
		return cfg, Config{}, false, err
	}
	managed, exists, err := readConfigIfExists(projectPath)
	if err != nil {
		return cfg, Config{}, false, err
	}
	if exists {
		cfg = mergeConfig(cfg, managed)
	}
	cfg.SourceRoot = strings.TrimSpace(cfg.SourceRoot)
	if cfg.SourceRoot != "" {
		cfg.SourceRoot, err = absoluteCleanPath(cfg.SourceRoot)
		if err != nil {
			return cfg, managed, exists, err
		}
	}
	cfg.TargetRoot = filepath.Clean(cfg.TargetRoot)
	if cfg.TargetRoot == "." || cfg.TargetRoot == "" {
		cfg.TargetRoot = defaultTargetRoot
	}
	return cfg, managed, exists, nil
}

func ensureCurrentProjectTargetCompatible(effectiveTargetRoot string) error {
	persistedCfg, managed, exists, err := loadPersistedProjectConfig()
	if err != nil {
		return err
	}
	if !exists || (isEmptyLinks(managed.Links) && len(managed.SkillGroups) == 0) {
		return nil
	}
	boundTarget := persistedCfg.TargetRoot
	if !sameTargetPath(boundTarget, effectiveTargetRoot) {
		return fmt.Errorf(
			"project is already configured for targetRoot %q; refusing to mix targets with %q (use %q, pass --config, or unlink/unimport existing links first)",
			boundTarget, effectiveTargetRoot, boundTarget,
		)
	}
	return nil
}

func canonicalAbsolutePath(path string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	if evaluated, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(evaluated), nil
	}
	// Resolve symlinks on the deepest existing ancestor so non-existent leaves
	// (e.g. a not-yet-created .claude directory under macOS /var -> /private/var)
	// produce the exact same canonical path before and after creation.
	var missing []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
		if evaluated, err := filepath.EvalSymlinks(cur); err == nil {
			out := evaluated
			for i := len(missing) - 1; i >= 0; i-- {
				out = filepath.Join(out, missing[i])
			}
			return filepath.Clean(out), nil
		}
	}
	return filepath.Clean(abs), nil
}

// canonicalTargetRootPath returns the canonical absolute path with on-disk
// directory entry casing normalized for all existing path segments. On
// case-insensitive filesystems (macOS APFS / Windows NTFS), aliases like
// .Mixed and .mixed resolve to the exact same canonical identity in O(1)
// without recursively scanning ancestor directories.
func canonicalTargetRootPath(path string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	var missing []string
	cur := abs
	for {
		st, lerr := os.Lstat(cur)
		if lerr == nil {
			var canon string
			if eval, eerr := filepath.EvalSymlinks(cur); eerr == nil {
				eval = filepath.Clean(eval)
				if est, serr := os.Stat(eval); serr == nil && est.IsDir() {
					canon = canonicalExistingDir(eval)
				} else {
					parent := filepath.Dir(eval)
					if parent == eval {
						canon = eval
					} else {
						canonParent := canonicalExistingDir(parent)
						canon = filepath.Join(canonParent, canonicalExistingLeaf(canonParent, filepath.Base(eval)))
					}
				}
			} else if st.IsDir() {
				canon = canonicalExistingDir(cur)
			} else {
				parent := filepath.Dir(cur)
				if parent == cur {
					canon = cur
				} else {
					canonParent := canonicalExistingDir(parent)
					canon = filepath.Join(canonParent, canonicalExistingLeaf(canonParent, filepath.Base(cur)))
				}
			}
			for i := len(missing) - 1; i >= 0; i-- {
				canon = filepath.Join(canon, missing[i])
			}
			canon = filepath.Clean(canon)
			if runtime.GOOS == "windows" && len(canon) >= 2 && canon[1] == ':' && canon[0] >= 'a' && canon[0] <= 'z' {
				canon = strings.ToUpper(canon[:1]) + canon[1:]
			}
			return canon, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
	out := filepath.Clean(abs)
	if runtime.GOOS == "windows" && len(out) >= 2 && out[1] == ':' && out[0] >= 'a' && out[0] <= 'z' {
		out = strings.ToUpper(out[:1]) + out[1:]
	}
	return out, nil
}

func resolveDirEntryCasing(dir, name string) string {
	f, err := os.Open(dir)
	if err != nil {
		return name
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return name
	}
	for _, entry := range names {
		if entry == name {
			return name
		}
	}
	wantInfo, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return name
	}
	for _, entry := range names {
		if !strings.EqualFold(entry, name) {
			continue
		}
		if entryInfo, err := os.Lstat(filepath.Join(dir, entry)); err == nil && os.SameFile(wantInfo, entryInfo) {
			return entry
		}
	}
	return name
}

func sameTargetPath(a, b string) bool {
	ca, errA := canonicalTargetRootPath(a)
	cb, errB := canonicalTargetRootPath(b)
	if errA == nil && errB == nil {
		return sameCleanPath(ca, cb)
	}
	return sameCleanPath(a, b)
}

// canonicalLinkPath canonicalizes the parent directory of a link path and,
// when the leaf already exists on disk, normalizes the leaf's on-disk casing
// WITHOUT dereferencing a leaf symlink.
func canonicalLinkPath(path string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(abs)
	if dir == abs {
		return abs, nil
	}
	canonDir, err := canonicalTargetRootPath(dir)
	if err != nil {
		return "", err
	}
	base := canonicalExistingLeaf(canonDir, filepath.Base(abs))
	return filepath.Join(canonDir, base), nil
}

func recordCurrentProjectRoot() error {
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	canonRoot, err := canonicalAbsolutePath(root)
	if err != nil {
		return err
	}
	raw := map[string]json.RawMessage{}
	data, err := os.ReadFile(statePath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
	} else {
		if err := json.Unmarshal(data, &raw); err != nil {
			return fmt.Errorf("invalid config %s: %w", statePath, err)
		}
		if raw == nil {
			return fmt.Errorf("invalid config %s: expected JSON object", statePath)
		}
	}
	marshaledRoot, err := json.Marshal(canonRoot)
	if err != nil {
		return err
	}
	raw["projectRoot"] = marshaledRoot
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(statePath, append(out, '\n'), 0600)
}

func readConfigIfExists(path string) (Config, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, false, nil
		}
		return Config{}, false, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, true, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return cfg, true, nil
}

func mergeConfig(base, override Config) Config {
	if override.SkillGroups != nil {
		base.SkillGroups = append([]string{}, override.SkillGroups...)
	}
	if override.SourceRoot != "" {
		base.SourceRoot = override.SourceRoot
	}
	if override.TargetRoot != "" {
		base.TargetRoot = override.TargetRoot
	}
	if override.Proxy != "" {
		base.Proxy = override.Proxy
	}
	if len(override.Links) > 0 {
		if base.Links == nil {
			base.Links = map[string][]string{}
		}
		for kind, args := range override.Links {
			if len(args) > 0 {
				base.Links[kind] = args
			}
		}
	}
	return base
}

func mergeProjectConfigLinks(path string, links map[string][]string, sourceRoot, targetRoot string) error {
	cfg, ok, err := readConfigIfExists(path)
	if err != nil {
		return err
	}
	if !ok {
		cfg = Config{}
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	cfg.ProjectRoot, err = canonicalAbsolutePath(root)
	if err != nil {
		return err
	}
	if cfg.Links == nil {
		cfg.Links = map[string][]string{}
	}
	if sourceRoot != "" {
		cfg.SourceRoot = sourceRoot
	}
	if targetRoot != "" {
		cfg.TargetRoot = targetRoot
	}
	var kinds []string
	for kind := range links {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		cfg.Links[kind] = appendUnique(cfg.Links[kind], links[kind]...)
	}
	return writeConfigFile(path, cfg)
}

func writeConfigFile(path string, cfg Config) error {
	rec := projectConfigRecord{
		ProjectRoot: cfg.ProjectRoot,
		SkillGroups: cfg.SkillGroups,
		SourceRoot:  cfg.SourceRoot,
		TargetRoot:  cfg.TargetRoot,
		Proxy:       cfg.Proxy,
		Links:       cfg.Links,
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0600)
}

func writeGlobalConfigFile(path string, cfg Config) error {
	foreign := cfg.ForeignSkills
	if foreign == nil {
		foreign = []ForeignSkillRepository{}
	}
	rec := globalConfigRecord{
		ProjectRoot:   cfg.ProjectRoot,
		SkillGroups:   cfg.SkillGroups,
		SourceRoot:    cfg.SourceRoot,
		TargetRoot:    cfg.TargetRoot,
		Proxy:         cfg.Proxy,
		Links:         cfg.Links,
		ForeignSkills: foreign,
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0600)
}

func appendUnique(values []string, add ...string) []string {
	seen := map[string]struct{}{}
	for _, v := range values {
		seen[v] = struct{}{}
	}
	for _, v := range add {
		if _, ok := seen[v]; ok {
			continue
		}
		values = append(values, v)
		seen[v] = struct{}{}
	}
	return values
}

func validateSourceRoot(src string) error {
	if src == "" {
		return errors.New("sourceRoot is empty")
	}
	st, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("sourceRoot not found: %s", src)
	}
	if !st.IsDir() {
		return fmt.Errorf("sourceRoot is not a directory: %s", src)
	}
	for _, d := range []string{"skills", "agents", "commands"} {
		p := filepath.Join(src, d)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return fmt.Errorf("%s exists but is not a directory", p)
		}
	}
	return nil
}

func validateKindName(kind string) error {
	if kind == "" || strings.TrimSpace(kind) != kind {
		return fmt.Errorf("invalid link kind %q", kind)
	}
	if kind == "." || kind == ".." || strings.ContainsAny(kind, `/\:`) {
		return fmt.Errorf("invalid link kind %q: must be a single relative directory name", kind)
	}
	for _, r := range kind {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid link kind %q: contains control character", kind)
		}
	}
	return nil
}

// parseRelativeSelectorSegments normalizes and validates a relative selector
// in a single canonical pass so whitespace-padded "." or ".." segments are
// always rejected before any path join.
func parseRelativeSelectorSegments(raw string, allowAll bool) ([]string, bool, error) {
	if raw == "" {
		return nil, false, errors.New("selector must not be empty")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return nil, false, errors.New("selector must not contain control characters")
		}
	}
	if allowAll && isAllArg(raw) {
		return nil, true, nil
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) || strings.Contains(raw, ":") {
		return nil, false, fmt.Errorf("selector %q must be a relative path without drive prefix", raw)
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	trimmed := strings.Trim(normalized, "/")
	if trimmed == "" {
		return nil, false, fmt.Errorf("invalid selector %q", raw)
	}
	rawSegments := strings.Split(trimmed, "/")
	parts := make([]string, 0, len(rawSegments))
	for _, rawSeg := range rawSegments {
		seg := strings.TrimSpace(rawSeg)
		if seg == "" || seg == "." || seg == ".." {
			return nil, false, fmt.Errorf("selector %q contains forbidden path segment %q", raw, rawSeg)
		}
		if seg != rawSeg {
			return nil, false, fmt.Errorf("selector %q contains segment with surrounding whitespace %q", raw, rawSeg)
		}
		parts = append(parts, seg)
	}
	return parts, false, nil
}

func validateRelativeSelectorPath(raw string, allowAll bool) error {
	_, _, err := parseRelativeSelectorSegments(raw, allowAll)
	return err
}

func validateTargetRootBoundary(targetRoot string) error {
	absTargetRoot, err := absoluteCleanPath(targetRoot)
	if err != nil {
		return err
	}
	// For a relative targetRoot, ALWAYS enforce containment within the project
	// root and check every component from projectRoot downward so neither `..`
	// nor a symlink ancestor above targetRoot can escape the project root.
	// The external-target branch is strictly reserved for explicit absolute paths.
	if !filepath.IsAbs(targetRoot) {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		absProjectRoot, err := absoluteCleanPath(cwd)
		if err != nil {
			return err
		}
		canonProjectRoot, err := canonicalTargetRootPath(cwd)
		if err != nil {
			return err
		}
		cleanedRel := filepath.Clean(targetRoot)
		relToProj, relErr := filepath.Rel(absProjectRoot, absTargetRoot)
		if relErr != nil || relToProj == ".." || strings.HasPrefix(relToProj, ".."+string(filepath.Separator)) {
			return fmt.Errorf("relative targetRoot %q escapes project root %s", cleanedRel, canonProjectRoot)
		}
		cur := absProjectRoot
		for _, seg := range strings.Split(filepath.ToSlash(relToProj), "/") {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			info, err := os.Lstat(cur)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("targetRoot path has symbolic link component %s", cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("targetRoot path component is not a directory: %s", cur)
			}
		}
		canonTargetRoot, err := canonicalTargetRootPath(absTargetRoot)
		if err != nil {
			return err
		}
		if !pathWithin(canonProjectRoot, canonTargetRoot) {
			return fmt.Errorf("relative targetRoot %q escapes project root %s", cleanedRel, canonProjectRoot)
		}
		return nil
	}
	if info, err := os.Lstat(absTargetRoot); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("targetRoot must not be a symbolic link: %s", absTargetRoot)
		}
		if !info.IsDir() {
			return fmt.Errorf("targetRoot exists and is not a directory: %s", absTargetRoot)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func validateLinkItemsContainment(items []LinkItem, sourceRoot, targetRoot string) error {
	if len(items) == 0 {
		return nil
	}
	if err := validateTargetRootBoundary(targetRoot); err != nil {
		return err
	}
	canonTargetRoot, err := canonicalTargetRootPath(targetRoot)
	if err != nil {
		return err
	}
	canonSourceRoot := ""
	if strings.TrimSpace(sourceRoot) != "" {
		canonSourceRoot, err = canonicalAbsolutePath(sourceRoot)
		if err != nil {
			return err
		}
	}
	canonRemoteRoot := ""
	if remoteRoot, rerr := globalRemoteSkillsRoot(); rerr == nil {
		if cr, cerr := canonicalAbsolutePath(remoteRoot); cerr == nil {
			canonRemoteRoot = cr
		}
	}
	for _, it := range items {
		canonTarget, err := canonicalLinkPath(it.Target)
		if err != nil {
			return err
		}
		if !pathWithin(canonTargetRoot, canonTarget) || canonTarget == canonTargetRoot {
			return fmt.Errorf("target path escapes targetRoot %s: %s", canonTargetRoot, it.Target)
		}
		canonSource, err := canonicalAbsolutePath(it.Source)
		if err != nil {
			return err
		}
		sourceOK := false
		if canonSourceRoot != "" && pathWithin(canonSourceRoot, canonSource) && canonSource != canonSourceRoot {
			sourceOK = true
		}
		if !sourceOK && canonRemoteRoot != "" && pathWithin(canonRemoteRoot, canonSource) && canonSource != canonRemoteRoot {
			sourceOK = true
		}
		if !sourceOK {
			return fmt.Errorf("source path escapes configured root: %s", it.Source)
		}
	}
	return nil
}

func rejectTargetSymlinkAncestors(targetRoot, target string) error {
	if err := validateTargetRootBoundary(targetRoot); err != nil {
		return err
	}
	canonTargetRoot, err := canonicalTargetRootPath(targetRoot)
	if err != nil {
		return err
	}
	absTargetRoot, err := absoluteCleanPath(targetRoot)
	if err != nil {
		return err
	}

	absTarget, err := absoluteCleanPath(target)
	if err != nil {
		return err
	}
	canonTarget, err := canonicalLinkPath(target)
	if err != nil {
		return err
	}
	if !pathWithin(canonTargetRoot, canonTarget) || canonTarget == canonTargetRoot {
		return fmt.Errorf("target path escapes targetRoot %s: %s", canonTargetRoot, target)
	}

	// Walk lexical ancestors between targetRoot and filepath.Dir(absTarget)
	// using Lstat so even a symlink pointing elsewhere inside targetRoot is caught.
	// On platforms like macOS where /var -> /private/var, entry.Target may be
	// canonicalized while targetRoot is lexical (or vice versa); pick the root
	// prefix that lexically contains filepath.Dir(absTarget).
	walkRoot := absTargetRoot
	rel, err := filepath.Rel(absTargetRoot, filepath.Dir(absTarget))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		walkRoot = canonTargetRoot
		rel, err = filepath.Rel(canonTargetRoot, filepath.Dir(absTarget))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			// Fallback: canonicalize targetRoot prefix against canonicalized target.
			rel, err = filepath.Rel(canonTargetRoot, filepath.Dir(canonTarget))
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("target path escapes targetRoot %s: %s", canonTargetRoot, target)
			}
		}
	}
	if rel != "." && rel != "" {
		cur := walkRoot
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			info, err := os.Lstat(cur)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("target path has symbolic link ancestor inside targetRoot: %s", cur)
			}
			if !info.IsDir() {
				return fmt.Errorf("target path ancestor is not a directory: %s", cur)
			}
		}
	}
	return nil
}

func validateKindRoot(sourceRoot, kind string) error {
	if err := validateKindName(kind); err != nil {
		return err
	}
	if err := requireSourceRoot(sourceRoot); err != nil {
		return err
	}
	p := filepath.Join(sourceRoot, kind)
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("link kind %q not found under sourceRoot: %s", kind, p)
		}
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("link kind %q is not a directory: %s", kind, p)
	}
	return nil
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

func requireSourceRoot(sourceRoot string) error {
	if strings.TrimSpace(sourceRoot) == "" {
		return sourceRootRequiredError()
	}
	return validateSourceRoot(sourceRoot)
}

func sourceRootRequiredError() error {
	return fmt.Errorf("%w; run `%s init --src <path>` or pass --src", errSourceRootNotConfigured, appName)
}

func isEmptyLinks(links map[string][]string) bool {
	for _, args := range links {
		if len(args) > 0 {
			return false
		}
	}
	return true
}

func stringSliceContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func resolveLinkSpec(cfg Config) ([]LinkItem, error) {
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
				xs, err = resolveSkillsWithForeign(cfg.SourceRoot, cfg.TargetRoot, n, cfg.ForeignSkills)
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
			if err := validateLinkItemsContainment(local, sourceRoot, targetRoot); err != nil {
				return nil, err
			}
			return local, nil
		}
		remote, err := resolveRemoteSkills(targetRoot, []string{"third-party"}, repositories)
		if err != nil {
			return nil, err
		}
		all := append(local, remote...)
		if err := validateLinkItemsContainment(all, sourceRoot, targetRoot); err != nil {
			return nil, err
		}
		return all, nil
	}

	if len(parts) > 0 && parts[0] == "third-party" {
		items, err := resolveRemoteSkills(targetRoot, parts, repositories)
		if err != nil {
			return nil, err
		}
		if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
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
					if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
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
		remoteMatches, err := findRemoteSkillsByName(parts[0], repositories)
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
		if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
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
				if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
					return nil, err
				}
				return items, nil
			}
		}
		items := []LinkItem{skillItem(targetRoot, direct, strings.Join(parts[:len(parts)-1], "/"))}
		if err := validateLinkItemsContainment(items, sourceRoot, targetRoot); err != nil {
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
	if len(parts) < 1 || len(parts) > 3 || parts[0] != "third-party" {
		return nil, fmt.Errorf("remote skill argument must be third-party, third-party/repo or third-party/repo/name: %s", strings.Join(parts, "/"))
	}
	catalog, err := buildRemoteSkillCatalog(repositories)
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
	catalog, err := buildRemoteSkillCatalog(repositories)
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
	if err := validateForeignSkills(repositories); err != nil {
		return nil, err
	}
	if len(repositories) == 0 {
		return nil, nil
	}
	root, err := globalRemoteSkillsRoot()
	if err != nil {
		return nil, err
	}

	lock, err := readResolverRemoteSkillsLock()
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
			if !currentWildcardSelector(lock.WildcardSelectors, repository, selector) {
				return nil, remoteSkillsUpdateRequired(fmt.Sprintf("wildcard %s/%s has not been synchronized", repository.Repo, selector))
			}
			for _, entry := range lock.Entries {
				if entry.Repo != repository.Repo || entry.Repository != repository.Repository || entry.Ref != repository.Ref {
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

func currentWildcardSelector(selectors []RemoteWildcardSelectorLock, repository ForeignSkillRepository, selector string) bool {
	for _, current := range selectors {
		if current.Repo == repository.Repo && current.Repository == repository.Repository &&
			current.Ref == repository.Ref && current.Path == selector {
			return true
		}
	}
	return false
}

func exactRemoteLockEntryMatches(entry RemoteSkillLockEntry, repository ForeignSkillRepository, name, selector string) bool {
	return entry.Repo == repository.Repo && entry.Name == name &&
		entry.Repository == repository.Repository && entry.Ref == repository.Ref && entry.Path == selector &&
		(entry.ConfiguredPath == "" || entry.ConfiguredPath == selector)
}

func readResolverRemoteSkillsLock() (RemoteSkillsLock, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return RemoteSkillsLock{}, err
	}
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

func globalRemoteSkillsRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, configDirName, "skills", "third-party"), nil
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

type linkOpKind int

const (
	linkOpCreated linkOpKind = iota + 1
	linkOpReplaced
	linkOpRemoved
)

type linkOpEntry struct {
	kind        linkOpKind
	target      string
	stagedPath  string
	createdDirs []string
}

type linkOpLog struct {
	ops []linkOpEntry
}

func (l *linkOpLog) recordCreated(target string, createdDirs []string) {
	l.ops = append(l.ops, linkOpEntry{
		kind:        linkOpCreated,
		target:      target,
		createdDirs: createdDirs,
	})
}

func (l *linkOpLog) recordReplaced(target, stagedPath string) {
	l.ops = append(l.ops, linkOpEntry{
		kind:       linkOpReplaced,
		target:     target,
		stagedPath: stagedPath,
	})
}

func (l *linkOpLog) recordRemoved(target, stagedPath string) {
	l.ops = append(l.ops, linkOpEntry{
		kind:       linkOpRemoved,
		target:     target,
		stagedPath: stagedPath,
	})
}

// commit deletes temporary staged link backups after all state writes succeed.
// If removing any staged backup fails, commit returns an error naming every
// leftover staged path without rolling back the already-committed state.
func (l *linkOpLog) commit() error {
	var errs []error
	for _, op := range l.ops {
		if op.stagedPath != "" {
			if err := os.Remove(op.stagedPath); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("committed changes but failed to remove staged backup %s: %w", op.stagedPath, err))
			}
		}
	}
	l.ops = nil
	return errors.Join(errs...)
}

// rollback reverses all filesystem link operations in LIFO order using
// privilege-free os.Rename for staged links and removes any empty parent
// directories newly created during link creation.
func (l *linkOpLog) rollback() error {
	var errs []error
	for i := len(l.ops) - 1; i >= 0; i-- {
		op := l.ops[i]
		switch op.kind {
		case linkOpCreated:
			if err := os.Remove(op.target); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback remove link %s: %w", op.target, err))
			}
			for j := len(op.createdDirs) - 1; j >= 0; j-- {
				if err := os.Remove(op.createdDirs[j]); err != nil && !os.IsNotExist(err) {
					// Ignore non-empty directory errors cleanly; only empty newly-created parents are cleaned up.
					if entries, rerr := os.ReadDir(op.createdDirs[j]); rerr == nil && len(entries) > 0 {
						continue
					}
					errs = append(errs, fmt.Errorf("rollback remove created dir %s: %w", op.createdDirs[j], err))
				}
			}
		case linkOpReplaced:
			if err := os.Remove(op.target); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback remove replaced link %s: %w", op.target, err))
				continue
			}
			if err := os.Rename(op.stagedPath, op.target); err != nil {
				errs = append(errs, fmt.Errorf("rollback restore staged link %s -> %s: %w", op.stagedPath, op.target, err))
			}
		case linkOpRemoved:
			if err := os.Rename(op.stagedPath, op.target); err != nil {
				errs = append(errs, fmt.Errorf("rollback restore removed link %s -> %s: %w", op.stagedPath, op.target, err))
			}
		}
	}
	l.ops = nil
	return errors.Join(errs...)
}

func stagePathAside(target string) (string, error) {
	dir := filepath.Dir(target)
	for attempt := 0; attempt < 32; attempt++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", err
		}
		// Short fixed-length name (30 bytes) independent of the original
		// basename so valid long filenames (up to NAME_MAX) never hit ENAMETOOLONG.
		candidate := filepath.Join(dir, ".agstow-stage-"+hex.EncodeToString(rnd[:]))
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			if err := os.Rename(target, candidate); err != nil {
				return "", err
			}
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not allocate staging name in %s for %s", dir, target)
}

func mkdirAllTracked(dir string) ([]string, error) {
	cleanDir := filepath.Clean(dir)
	var missing []string
	cur := cleanDir
	for {
		if _, err := os.Stat(cur); err == nil {
			break
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	var created []string
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0755); err != nil {
			if os.IsExist(err) {
				continue
			}
			var cleanupErrs []error
			for j := len(created) - 1; j >= 0; j-- {
				if rmErr := os.Remove(created[j]); rmErr != nil && !os.IsNotExist(rmErr) {
					cleanupErrs = append(cleanupErrs, fmt.Errorf("rollback remove created dir %s: %w", created[j], rmErr))
				}
			}
			return nil, errors.Join(append([]error{err}, cleanupErrs...)...)
		}
		created = append(created, missing[i])
	}
	return created, nil
}

type ownershipUpdateMode int

const (
	ownershipMerge ownershipUpdateMode = iota
	ownershipRefreshKeepDirect
)

type lockFileSnapshot struct {
	path   string
	exists bool
	data   []byte
	perm   os.FileMode
}

func snapshotLockFile(targetRoot string) (lockFileSnapshot, error) {
	p, err := lockPath(targetRoot)
	if err != nil {
		return lockFileSnapshot{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return lockFileSnapshot{path: p, exists: false, perm: 0600}, nil
		}
		return lockFileSnapshot{}, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return lockFileSnapshot{}, err
	}
	return lockFileSnapshot{path: p, exists: true, data: data, perm: st.Mode().Perm()}, nil
}

func restoreLockSnapshot(snap lockFileSnapshot) error {
	if snap.path == "" {
		return nil
	}
	if !snap.exists {
		if err := os.Remove(snap.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("rollback remove lock %s: %w", snap.path, err)
		}
		return nil
	}
	if err := atomicWriteFile(snap.path, snap.data, snap.perm); err != nil {
		return fmt.Errorf("rollback restore lock %s: %w", snap.path, err)
	}
	return nil
}

func mergeLockEntryOwnership(prev *LockEntry, it LinkItem, mode ownershipUpdateMode) ([]string, bool) {
	var groups []string
	var direct bool
	switch mode {
	case ownershipMerge:
		if prev != nil {
			groups = appendUnique(groups, prev.OwnerGroups...)
			direct = prev.DirectOwner
		}
		groups = appendUnique(groups, it.OwnerGroups...)
		direct = direct || it.DirectOwner
	case ownershipRefreshKeepDirect:
		groups = appendUnique(groups, it.OwnerGroups...)
		direct = it.DirectOwner
		if prev != nil && prev.DirectOwner {
			direct = true
		}
	}
	sort.Strings(groups)
	if len(groups) == 0 {
		groups = nil
	}
	return groups, direct
}

func linkItems(items []LinkItem, opts Options) (map[string]struct{}, error) {
	if opts.DryRun {
		return linkItemsDryRun(items, opts)
	}
	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		targetRoot = targetRootFromItems(items)
	}
	lock, err := readLock(targetRoot)
	if err != nil {
		return nil, err
	}
	opLog := &linkOpLog{}
	targets, err := applyLinksToLock(items, opts, &lock, opLog, ownershipMerge)
	if err != nil {
		rbErr := opLog.rollback()
		return nil, errors.Join(err, rbErr)
	}
	if len(items) > 0 {
		if err := writeLock(targetRoot, lock); err != nil {
			rbErr := opLog.rollback()
			return nil, errors.Join(err, rbErr)
		}
	}
	if err := opLog.commit(); err != nil {
		return targets, err
	}
	return targets, nil
}

func linkItemsDryRun(items []LinkItem, opts Options) (map[string]struct{}, error) {
	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		targetRoot = targetRootFromItems(items)
	}
	lock, err := readLock(targetRoot)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		printLine("nothing to link")
		return map[string]struct{}{}, nil
	}
	opts.DryRun = true
	targetSet := map[string]struct{}{}
	lockIdx := lock.targetIndex()
	for _, it := range items {
		key := lockTargetKey(it.Target)
		targetSet[key] = struct{}{}
		if _, err := ensureLinkWithLog(it, opts, lock.entryByKey(lockIdx, key), nil); err != nil {
			return nil, err
		}
	}
	return targetSet, nil
}

func applyLinksToLock(items []LinkItem, opts Options, lock *Lock, opLog *linkOpLog, mode ownershipUpdateMode) (map[string]struct{}, error) {
	if len(items) == 0 {
		printLine("nothing to link")
		return map[string]struct{}{}, nil
	}
	targetSet := map[string]struct{}{}
	lockIdx := lock.targetIndex()
	now := time.Now().Format(time.RFC3339)
	for _, it := range items {
		key := lockTargetKey(it.Target)
		prev := lock.entryByKey(lockIdx, key)
		linkType, err := ensureLinkWithLog(it, opts, prev, opLog)
		if err != nil {
			return nil, err
		}
		// Recompute canonical key after link creation so a newly created leaf
		// (or pre-existing case-alias on case-insensitive FS) records its exact
		// on-disk canonical target key consistently.
		finalKey := lockTargetKey(it.Target)
		targetSet[finalKey] = struct{}{}
		if finalKey != key {
			if existingFinal := lock.entryByKey(lockIdx, finalKey); existingFinal != nil {
				prev = existingFinal
			}
		}
		ownerGroups, directOwner := mergeLockEntryOwnership(prev, it, mode)
		lock.upsertIndexed(lockIdx, LockEntry{
			Kind:        it.Kind,
			Name:        it.Name,
			Group:       it.Group,
			Source:      filepath.Clean(it.Source),
			Target:      finalKey,
			LinkType:    linkType,
			OwnerGroups: ownerGroups,
			DirectOwner: directOwner,
			CreatedAt:   now,
		}, finalKey)
	}
	return targetSet, nil
}

func targetRootFromItems(items []LinkItem) string {
	if len(items) == 0 {
		return defaultTargetRoot
	}
	// target = targetRoot/kind/name; go two levels up from target parent.
	return filepath.Dir(filepath.Dir(items[0].Target))
}

func preflightLinkItems(items []LinkItem, opts Options) error {
	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		targetRoot = targetRootFromItems(items)
	}
	opts.TargetRoot = targetRoot
	lock, err := readLock(targetRoot)
	if err != nil {
		return err
	}
	lockIdx := lock.targetIndex()
	for _, it := range items {
		key := lockTargetKey(it.Target)
		if _, _, err := inspectLink(it, opts, lock.entryByKey(lockIdx, key)); err != nil {
			return err
		}
	}
	return nil
}

// inspectLink returns an existing matching link type, or whether a different
// symlink needs replacing. It never writes to disk.
func inspectLink(it LinkItem, opts Options, existing *LockEntry) (string, bool, error) {
	if opts.TargetRoot != "" {
		if err := rejectTargetSymlinkAncestors(opts.TargetRoot, it.Target); err != nil {
			return "", false, err
		}
	}
	if _, err := os.Stat(it.Source); err != nil {
		return "", false, fmt.Errorf("source missing: %s", it.Source)
	}
	st, err := os.Lstat(it.Target)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		dst, err := os.Readlink(it.Target)
		if err != nil {
			return "", false, err
		}
		if samePathOrSameEval(dst, it.Source, filepath.Dir(it.Target)) {
			if existing != nil && existing.LinkType == "junction" {
				return "junction", false, nil
			}
			return "symlink", false, nil
		}
		if !opts.Force {
			return "", false, fmt.Errorf("target symlink exists but points elsewhere: %s -> %s; use --force to replace", it.Target, dst)
		}
		return "", true, nil
	}
	if managedNonSymlinkLink(existing, it, st) {
		return existing.LinkType, false, nil
	}
	return "", false, fmt.Errorf("target exists and is not a symlink: %s", it.Target)
}

func ensureLink(it LinkItem, opts Options, existing *LockEntry) (string, error) {
	opLog := &linkOpLog{}
	linkType, err := ensureLinkWithLog(it, opts, existing, opLog)
	if err != nil {
		rbErr := opLog.rollback()
		return "", errors.Join(err, rbErr)
	}
	if err := opLog.commit(); err != nil {
		return linkType, err
	}
	return linkType, nil
}

func ensureLinkWithLog(it LinkItem, opts Options, existing *LockEntry, opLog *linkOpLog) (string, error) {
	linkType, replace, err := inspectLink(it, opts, existing)
	if err != nil {
		return "", err
	}
	if linkType != "" {
		printLine("SKIP", it.Target, "already linked")
		return linkType, nil
	}
	action := fmt.Sprintf("LINK %s %-32s %s -> %s", it.Kind, it.Name, it.Target, it.Source)
	if opts.DryRun {
		if replace {
			printLine("REPLACE", it.Target, "->", it.Source)
		} else {
			printLine(action)
		}
		return "symlink", nil
	}
	var stagedPath string
	if replace {
		stagedPath, err = stagePathAside(it.Target)
		if err != nil {
			return "", err
		}
	}
	createdDirs, err := mkdirAllTracked(filepath.Dir(it.Target))
	if err != nil {
		if replace {
			restoreErr := os.Rename(stagedPath, it.Target)
			return "", errors.Join(err, restoreErr)
		}
		return "", err
	}
	linkType, err = createLink(it, opts)
	if err != nil {
		var cleanupErrs []error
		if replace {
			if restoreErr := os.Rename(stagedPath, it.Target); restoreErr != nil {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("restore staged link %s: %w", it.Target, restoreErr))
			}
		} else {
			for j := len(createdDirs) - 1; j >= 0; j-- {
				if rmErr := os.Remove(createdDirs[j]); rmErr != nil && !os.IsNotExist(rmErr) {
					if entries, rerr := os.ReadDir(createdDirs[j]); rerr == nil && len(entries) > 0 {
						continue
					}
					cleanupErrs = append(cleanupErrs, fmt.Errorf("rollback remove created dir %s: %w", createdDirs[j], rmErr))
				}
			}
		}
		return "", errors.Join(append([]error{err}, cleanupErrs...)...)
	}
	printLine(action)
	if opLog != nil {
		if replace {
			opLog.recordReplaced(it.Target, stagedPath)
		} else {
			opLog.recordCreated(it.Target, createdDirs)
		}
	} else if replace {
		if rmErr := os.Remove(stagedPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return linkType, fmt.Errorf("replaced link %s but failed to remove staged backup %s: %w", it.Target, stagedPath, rmErr)
		}
	}
	return linkType, nil
}

func managedNonSymlinkLink(existing *LockEntry, it LinkItem, st os.FileInfo) bool {
	if existing == nil || st == nil {
		return false
	}
	if !sameCanonicalPath(existing.Target, it.Target) || !sameCanonicalPath(existing.Source, it.Source) {
		return false
	}
	switch existing.LinkType {
	case "junction":
		dst, err := os.Readlink(it.Target)
		if err != nil {
			return false
		}
		if samePathOrSameEval(dst, it.Source, filepath.Dir(it.Target)) {
			return true
		}
		sourceInfo, srcErr := os.Stat(it.Source)
		targetInfo, tgtErr := os.Stat(it.Target)
		return srcErr == nil && tgtErr == nil && os.SameFile(sourceInfo, targetInfo)
	case "hardlink":
		sourceInfo, err := os.Stat(it.Source)
		return err == nil && st.Mode().IsRegular() && os.SameFile(sourceInfo, st)
	default:
		return false
	}
}

func sameCanonicalPath(a, b string) bool {
	ca, errA := canonicalLinkPath(a)
	cb, errB := canonicalLinkPath(b)
	if errA == nil && errB == nil {
		return sameCleanPath(ca, cb)
	}
	return sameCleanPath(a, b)
}

func sameCleanPath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	if ca == cb {
		return true
	}
	if ia, errA := os.Lstat(ca); errA == nil {
		if ib, errB := os.Lstat(cb); errB == nil {
			return os.SameFile(ia, ib)
		}
	}
	return false
}

func samePathOrSameEval(linkDest, source, targetDir string) bool {
	if !filepath.IsAbs(linkDest) {
		linkDest = filepath.Join(targetDir, linkDest)
	}
	a := filepath.Clean(linkDest)
	b := filepath.Clean(source)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(a, b) {
			return true
		}
	} else if a == b {
		return true
	}
	ea, erra := filepath.EvalSymlinks(a)
	eb, errb := filepath.EvalSymlinks(b)
	if erra == nil && errb == nil {
		cea := filepath.Clean(ea)
		ceb := filepath.Clean(eb)
		if runtime.GOOS == "windows" {
			if strings.EqualFold(cea, ceb) {
				return true
			}
		} else if cea == ceb {
			return true
		}
	}
	if ia, errA := os.Stat(a); errA == nil {
		if ib, errB := os.Stat(b); errB == nil {
			return os.SameFile(ia, ib)
		}
	}
	return false
}

func cloneLock(l Lock) Lock {
	out := l
	if l.Entries != nil {
		out.Entries = make([]LockEntry, len(l.Entries))
		for i, e := range l.Entries {
			copied := e
			if e.OwnerGroups != nil {
				copied.OwnerGroups = append([]string(nil), e.OwnerGroups...)
			}
			out.Entries[i] = copied
		}
	}
	return out
}

func unlinkItems(cfg Config, opts Options, kind string, names []string, all bool) error {
	if opts.ConfigPath != "" {
		if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, cfg.TargetRoot); err != nil {
			return err
		}
	}
	lock, err := readLock(cfg.TargetRoot)
	if err != nil {
		return err
	}
	// The lock file is the sole source of link ownership for unlink so we never
	// delete unmanaged user symlinks.
	candidates, unmatched, err := selectLockEntries(lock, kind, names, all)
	if err != nil {
		return err
	}
	if !all && kind != "all" && len(unmatched) > 0 {
		return fmt.Errorf("no managed %s links matched: %s", kind, strings.Join(unmatched, ", "))
	}
	if len(candidates) == 0 {
		printLine("nothing to unlink")
		return nil
	}

	if opts.ConfigPath != "" {
		candidateTargets := make([]string, 0, len(candidates))
		for _, e := range candidates {
			candidateTargets = append(candidateTargets, e.Target)
		}
		if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, candidateTargets); err != nil {
			return err
		}
	}

	// Preflight 1: verify every candidate passes checkLinkRemoval (including
	// target containment and symlink-ancestor checks) before modifying anything.
	for _, e := range candidates {
		if _, err := checkLinkRemoval(cfg.TargetRoot, e); err != nil {
			return err
		}
	}

	// Load managed central project config for persisted group protection and
	// pre-deletion config update planning.
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	persistedCfg, managed, managedExists, err := loadPersistedProjectConfig()
	if err != nil {
		return err
	}

	// Preflight 2: ensure no candidate belongs to any active overlay OR
	// persisted subscribed skill group (cannot be bypassed by passing --config).
	if err := checkUnlinkGroupConflicts(cfg, persistedCfg, managed, opts, candidates); err != nil {
		return err
	}

	removedTargets := map[string]struct{}{}
	for _, e := range candidates {
		removedTargets[lockTargetKey(e.Target)] = struct{}{}
	}

	// Preflight 3: compute and validate updated lock AND project agstow.json
	// links against PERSISTED project config BEFORE touching any links on disk.
	// Only update managed project links when not using --config AND the target
	// root matches the project's managed target root.
	var plannedManaged Config
	var managedChanged bool
	var splitNotes []string
	updateManaged := opts.ConfigPath == "" && managedExists && len(managed.Links) > 0 && sameTargetPath(persistedCfg.TargetRoot, cfg.TargetRoot)
	if updateManaged {
		plannedManaged, managedChanged, splitNotes, err = planManagedLinksAfterUnlink(persistedCfg, managed, lock, removedTargets)
		if err != nil {
			return err
		}
	}

	nextLock := cloneLock(lock)
	nextLock.removeTargets(removedTargets)
	if err := prepareLockForWrite(cfg.TargetRoot, &nextLock); err != nil {
		return err
	}

	if opts.DryRun {
		for _, e := range candidates {
			if err := removeLink(cfg.TargetRoot, e, true); err != nil {
				return err
			}
		}
		for _, note := range splitNotes {
			fmt.Println(note)
		}
		return nil
	}

	priorLockSnap, err := snapshotLockFile(cfg.TargetRoot)
	if err != nil {
		return err
	}

	opLog := &linkOpLog{}
	for _, e := range candidates {
		if err := stageRemoveLinkWithLog(cfg.TargetRoot, e, opLog); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}
	for _, note := range splitNotes {
		fmt.Println(note)
	}
	if err := writeLock(cfg.TargetRoot, nextLock); err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	if updateManaged && managedChanged {
		if err := writeConfigFile(statePath, plannedManaged); err != nil {
			lockRbErr := restoreLockSnapshot(priorLockSnap)
			linkRbErr := opLog.rollback()
			return errors.Join(err, lockRbErr, linkRbErr)
		}
	}
	return opLog.commit()
}

func checkUnlinkGroupConflicts(cfg Config, persistedCfg Config, managed Config, opts Options, candidates []LockEntry) error {
	targetToGroups := map[string][]string{}
	// Always honor lock-recorded group ownership provenance first.
	for _, c := range candidates {
		if len(c.OwnerGroups) > 0 {
			key := lockTargetKey(c.Target)
			targetToGroups[key] = appendUnique(targetToGroups[key], c.OwnerGroups...)
		}
	}

	var explicitOverlayGroups []string
	if strings.TrimSpace(opts.ConfigPath) != "" {
		overlayPath := strings.TrimSpace(expandVars(opts.ConfigPath))
		overlayCfg, ok, err := readConfigIfExists(overlayPath)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("config not found: %s", overlayPath)
		}
		explicitOverlayGroups = append([]string(nil), overlayCfg.SkillGroups...)
	}

	sameTarget := sameTargetPath(cfg.TargetRoot, persistedCfg.TargetRoot)
	hasManagedGroupsForTarget := sameTarget && len(managed.SkillGroups) > 0
	var extraOverlayGroups []string
	// Skill groups explicitly declared in the external --config overlay file
	// ALWAYS protect their resolved targets during THAT `unlink --config` call,
	// even when targeting a different targetRoot than persisted managed config.
	for _, groupName := range explicitOverlayGroups {
		if !hasManagedGroupsForTarget || !stringSliceContains(managed.SkillGroups, groupName) {
			extraOverlayGroups = appendUnique(extraOverlayGroups, groupName)
		}
	}

	if hasManagedGroupsForTarget || len(extraOverlayGroups) > 0 {
		groups, err := readSkillGroups()
		if err != nil {
			return err
		}
		addGroupTargets := func(resolveCfg Config, groupName string) error {
			items, err := resolveGroupItems(resolveCfg, groups, groupName)
			if err != nil {
				return err
			}
			for _, it := range items {
				key := lockTargetKey(it.Target)
				targetToGroups[key] = appendUnique(targetToGroups[key], groupName)
			}
			return nil
		}

		// Fail closed on the project's persisted subscribed targetRoot: BOTH
		// persisted project resolution AND any overlay with a differing
		// sourceRoot must succeed when evaluating subscribed skill groups so a
		// broken selector or overlay sourceRoot can never silently bypass group
		// protection. Groups subscribed to another targetRoot do NOT block
		// direct links in an unrelated targetRoot unless explicitly declared in
		// the current --config overlay.
		if hasManagedGroupsForTarget {
			for _, groupName := range managed.SkillGroups {
				if err := addGroupTargets(persistedCfg, groupName); err != nil {
					return fmt.Errorf("cannot verify persisted skill group %q protection: %w", groupName, err)
				}
				if !sameTargetPath(cfg.SourceRoot, persistedCfg.SourceRoot) {
					if err := addGroupTargets(cfg, groupName); err != nil {
						return fmt.Errorf("cannot verify overlay skill group %q protection: %w", groupName, err)
					}
				}
			}
		}
		for _, groupName := range extraOverlayGroups {
			if err := addGroupTargets(cfg, groupName); err != nil {
				return fmt.Errorf("cannot verify skill group %q protection: %w", groupName, err)
			}
		}
	}

	var conflictGroups []string
	var conflictNames []string
	for _, c := range candidates {
		key := lockTargetKey(c.Target)
		if gs, ok := targetToGroups[key]; ok && len(gs) > 0 {
			conflictNames = appendUnique(conflictNames, c.Name)
			conflictGroups = appendUnique(conflictGroups, gs...)
		}
	}
	if len(conflictGroups) == 0 {
		return nil
	}
	sort.Strings(conflictGroups)
	sort.Strings(conflictNames)
	return fmt.Errorf(
		"cannot unlink %s because it belongs to imported skill group(s): %s; run `%s unimport <group>` or edit the group and run `%s sync <group>`",
		strings.Join(conflictNames, ", "),
		strings.Join(conflictGroups, ", "),
		appName,
		appName,
	)
}

func skillMatchesCategorySelector(group, normSel string) bool {
	normGroup := strings.Trim(strings.ReplaceAll(group, "\\", "/"), "/")
	return normGroup != "" && (normGroup == normSel || strings.HasPrefix(normGroup, normSel+"/"))
}

func isHistoricalSkillCategory(preLock Lock, normSel string) bool {
	if normSel == "" || isAllArg(normSel) {
		return false
	}
	for _, e := range preLock.Entries {
		if e.Kind != "skills" {
			continue
		}
		if skillMatchesCategorySelector(e.Group, normSel) {
			return true
		}
	}
	return false
}

func persistedSelectorLockEntries(preLock Lock, kind, rawSelector string, resolved []LinkItem, resolvedTargets map[string]struct{}, sourceResolved bool) []LockEntry {
	sel := cleanArg(rawSelector)
	if sel == "" {
		return nil
	}
	normSel := strings.Trim(strings.ReplaceAll(sel, "\\", "/"), "/")

	// Determine whether a skills selector represents a category (e.g. "team" or
	// "third-party/repo") rather than a single skill. A category selector must
	// NEVER pull in an unrelated skill in another category that merely happens
	// to share the same leaf name (e.g. "other/team").
	isSkillCategory := false
	if kind == "skills" && !isAllArg(sel) {
		isSkillCategory = isHistoricalSkillCategory(preLock, normSel)
		if !isSkillCategory {
			for _, it := range resolved {
				if skillMatchesCategorySelector(it.Group, normSel) {
					isSkillCategory = true
					break
				}
			}
		}
	}

	var matched []LockEntry
	selKey := lockTargetKey(sel)
	for _, e := range preLock.Entries {
		if e.Kind != kind {
			continue
		}
		if kind == "skills" && isSkillCategory {
			if skillMatchesCategorySelector(e.Group, normSel) {
				matched = append(matched, e)
			}
			continue
		}
		key := lockTargetKey(e.Target)
		if _, inResolved := resolvedTargets[key]; inResolved {
			matched = append(matched, e)
			continue
		}
		if isAllArg(sel) {
			matched = append(matched, e)
			continue
		}
		normName := strings.Trim(strings.ReplaceAll(e.Name, "\\", "/"), "/")
		normGroup := strings.Trim(strings.ReplaceAll(e.Group, "\\", "/"), "/")
		if kind == "skills" {
			if sameCleanPath(key, selKey) {
				matched = append(matched, e)
				continue
			}
			if strings.Contains(normSel, "/") {
				if (normGroup != "" && normGroup+"/"+normName == normSel) || (normGroup == "" && normName == normSel) {
					matched = append(matched, e)
				}
				continue
			}
			if normName == normSel {
				matched = append(matched, e)
			}
			continue
		}
		if sameCleanPath(key, selKey) || normName == normSel {
			matched = append(matched, e)
			continue
		}
		if strings.HasPrefix(normName, normSel+"/") {
			matched = append(matched, e)
			continue
		}
		// Only infer extensionless shorthand against preLock when source
		// resolution itself failed (temporarily missing source file); when
		// source resolution succeeded, resolvedTargets already captured the
		// exact file that resolveGenericKind resolved.
		if !sourceResolved {
			baseName := filepath.Base(normName)
			if strings.TrimSuffix(normName, filepath.Ext(normName)) == normSel ||
				strings.TrimSuffix(baseName, filepath.Ext(baseName)) == normSel {
				matched = append(matched, e)
				continue
			}
		}
	}
	return matched
}

func planManagedLinksAfterUnlink(persistedCfg Config, managed Config, preLock Lock, removedTargets map[string]struct{}) (Config, bool, []string, error) {
	nextManaged := managed
	nextLinks := make(map[string][]string, len(managed.Links))
	var kinds []string
	for kind := range managed.Links {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)

	changed := false
	var notes []string
	for _, kind := range kinds {
		selectors := managed.Links[kind]
		var updated []string
		for _, sel := range selectors {
			var resolved []LinkItem
			var rerr error
			if kind == "skills" {
				resolved, rerr = resolveSkillsWithForeign(persistedCfg.SourceRoot, persistedCfg.TargetRoot, sel, persistedCfg.ForeignSkills)
				normSel := strings.Trim(strings.ReplaceAll(cleanArg(sel), "\\", "/"), "/")
				if isHistoricalSkillCategory(preLock, normSel) && rerr == nil {
					// Once a persisted selector is historically recorded as a
					// category in the lock file, strictly scope any live
					// resolved candidates to that category so a temporarily
					// missing category directory can NEVER fall back to an
					// unrelated skill sharing the same leaf name in another
					// category (e.g. rewriting "team" to "other/team").
					var scoped []LinkItem
					for _, it := range resolved {
						if skillMatchesCategorySelector(it.Group, normSel) {
							scoped = append(scoped, it)
						}
					}
					if len(scoped) == 0 {
						resolved = nil
						rerr = fmt.Errorf("historical skill category %q no longer resolves to any skills in category %q", sel, normSel)
					} else {
						resolved = scoped
					}
				}
			} else {
				resolved, rerr = resolveGenericKind(persistedCfg.SourceRoot, persistedCfg.TargetRoot, kind, sel)
			}

			srcRemovedCount := 0
			var srcRemaining []LinkItem
			srcRemainingKeys := map[string]struct{}{}
			resolvedTargets := map[string]struct{}{}
			if rerr == nil {
				for _, it := range resolved {
					key := lockTargetKey(it.Target)
					resolvedTargets[key] = struct{}{}
					if _, ok := removedTargets[key]; ok {
						srcRemovedCount++
					} else {
						srcRemaining = append(srcRemaining, it)
						srcRemainingKeys[key] = struct{}{}
					}
				}
			}

			// Always inspect preLock coverage unconditionally using dedicated
			// persisted-selector matching (not direct-unlink exact-priority
			// matching, which could let an exact entry shadow a category's
			// lock entries).
			lockRemoved := map[string]struct{}{}
			lockRemaining := map[string]LockEntry{}
			matchedPre := persistedSelectorLockEntries(preLock, kind, sel, resolved, resolvedTargets, rerr == nil)
			for _, e := range matchedPre {
				key := lockTargetKey(e.Target)
				if _, ok := removedTargets[key]; ok {
					lockRemoved[key] = struct{}{}
				} else {
					lockRemaining[key] = e
				}
			}

			if len(lockRemoved) == 0 && srcRemovedCount == 0 {
				updated = appendUnique(updated, sel)
				continue
			}
			changed = true

			if rerr != nil {
				if len(lockRemaining) > 0 {
					return Config{}, false, nil, fmt.Errorf("cannot safely split unresolvable %s selector %q while %d matched link(s) remain (%v)", kind, sel, len(lockRemaining), rerr)
				}
				continue
			}

			// Verify every remaining locked link covered by this selector is also
			// present in persisted source resolution so we do not drop a live remaining item.
			for key, e := range lockRemaining {
				if _, ok := srcRemainingKeys[key]; !ok {
					return Config{}, false, nil, fmt.Errorf("cannot safely split %s selector %q: remaining managed link %q is not resolvable from persisted source", kind, sel, e.Name)
				}
			}

			if len(srcRemaining) == 0 {
				continue
			}
			var replacements []string
			for _, it := range srcRemaining {
				replacements = appendUnique(replacements, qualifiedSelectorForItem(it))
			}
			sort.Strings(replacements)
			// Verify split replacements cleanly re-resolve under persistedCfg to
			// the exact remaining target set and do not re-include any removed target.
			expectedTargets := linkTargetSet(srcRemaining)
			var checkItems []LinkItem
			for _, r := range replacements {
				var xs []LinkItem
				var err error
				if kind == "skills" {
					xs, err = resolveSkillsWithForeign(persistedCfg.SourceRoot, persistedCfg.TargetRoot, r, persistedCfg.ForeignSkills)
				} else {
					xs, err = resolveGenericKind(persistedCfg.SourceRoot, persistedCfg.TargetRoot, kind, r)
				}
				if err != nil {
					return Config{}, false, nil, fmt.Errorf("cannot split %s selector %q: replacement %q failed to resolve under persisted config: %w", kind, sel, r, err)
				}
				checkItems = append(checkItems, xs...)
			}
			actualTargets := linkTargetSet(checkItems)
			for key := range removedTargets {
				if _, ok := actualTargets[key]; ok {
					return Config{}, false, nil, fmt.Errorf("cannot safely split %s selector %q: replacement selectors would re-include removed target", kind, sel)
				}
			}
			if !equalTargetSets(expectedTargets, actualTargets) {
				return Config{}, false, nil, fmt.Errorf("cannot safely split %s selector %q: replacement selectors %s do not resolve to the exact remaining targets", kind, sel, strings.Join(replacements, ", "))
			}
			for _, r := range replacements {
				updated = appendUnique(updated, r)
			}
			notes = append(notes, fmt.Sprintf("NOTE %s selector %q split into %s", kind, sel, strings.Join(replacements, ", ")))
		}
		if len(updated) == 0 {
			changed = true
		} else {
			nextLinks[kind] = updated
		}
	}
	if len(nextLinks) == 0 {
		nextManaged.Links = nil
	} else {
		nextManaged.Links = nextLinks
	}
	return nextManaged, changed, notes, nil
}

func equalTargetSets(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func qualifiedSelectorForItem(it LinkItem) string {
	if it.Kind == "skills" && it.Group != "" {
		return it.Group + "/" + it.Name
	}
	return it.Name
}

func selectLockEntries(lock Lock, kind string, names []string, all bool) ([]LockEntry, []string, error) {
	if all || kind == "all" {
		var out []LockEntry
		for _, e := range lock.Entries {
			if kind != "all" && e.Kind != kind {
				continue
			}
			out = append(out, e)
		}
		return out, nil, nil
	}

	var kindEntries []LockEntry
	var kindKeys []string
	for _, e := range lock.Entries {
		if e.Kind == kind {
			kindEntries = append(kindEntries, e)
			kindKeys = append(kindKeys, lockTargetKey(e.Target))
		}
	}

	selected := map[string]struct{}{}
	var out []LockEntry
	var unmatched []string
	addMatchedIdx := func(indices []int) {
		for _, idx := range indices {
			key := kindKeys[idx]
			if _, seen := selected[key]; !seen {
				selected[key] = struct{}{}
				out = append(out, kindEntries[idx])
			}
		}
	}

	for _, rawName := range names {
		sel := cleanArg(rawName)
		if sel == "" {
			unmatched = appendUnique(unmatched, rawName)
			continue
		}
		if isAllArg(sel) {
			if len(kindEntries) == 0 {
				unmatched = appendUnique(unmatched, rawName)
			} else {
				allIdx := make([]int, len(kindEntries))
				for i := range kindEntries {
					allIdx[i] = i
				}
				addMatchedIdx(allIdx)
			}
			continue
		}
		normSel := strings.Trim(strings.ReplaceAll(sel, "\\", "/"), "/")
		selKey := lockTargetKey(sel)

		// Tier 1: exact name, qualified group/name, or exact target path match.
		var exactMatches []int
		for i, e := range kindEntries {
			normName := strings.Trim(strings.ReplaceAll(e.Name, "\\", "/"), "/")
			normGroup := strings.Trim(strings.ReplaceAll(e.Group, "\\", "/"), "/")
			if normName == normSel || (normGroup != "" && normGroup+"/"+normName == normSel) || sameCleanPath(kindKeys[i], selKey) {
				exactMatches = append(exactMatches, i)
			}
		}
		if len(exactMatches) > 0 {
			addMatchedIdx(exactMatches)
			continue
		}

		// Tier 2: exact group/category prefix match.
		var groupMatches []int
		for i, e := range kindEntries {
			normGroup := strings.Trim(strings.ReplaceAll(e.Group, "\\", "/"), "/")
			if normGroup != "" && (normGroup == normSel || strings.HasPrefix(normGroup, normSel+"/")) {
				groupMatches = append(groupMatches, i)
			}
		}
		if len(groupMatches) > 0 {
			addMatchedIdx(groupMatches)
			continue
		}

		// Tier 3: unique basename or extensionless stem shorthand.
		var shorthandMatches []int
		for i, e := range kindEntries {
			normName := strings.Trim(strings.ReplaceAll(e.Name, "\\", "/"), "/")
			baseName := filepath.Base(normName)
			matched := baseName == normSel
			if !matched && e.Kind != "skills" {
				if strings.TrimSuffix(normName, filepath.Ext(normName)) == normSel ||
					strings.TrimSuffix(baseName, filepath.Ext(baseName)) == normSel {
					matched = true
				}
			}
			if matched {
				shorthandMatches = append(shorthandMatches, i)
			}
		}
		if len(shorthandMatches) == 1 {
			addMatchedIdx(shorthandMatches)
			continue
		}
		if len(shorthandMatches) > 1 {
			var matchNames []string
			for _, idx := range shorthandMatches {
				matchNames = appendUnique(matchNames, kindEntries[idx].Name)
			}
			sort.Strings(matchNames)
			return nil, nil, fmt.Errorf("ambiguous %s selector %q matches multiple managed links: %s; specify the full name", kind, rawName, strings.Join(matchNames, ", "))
		}
		unmatched = appendUnique(unmatched, rawName)
	}
	return out, unmatched, nil
}

// A lock is evidence of past ownership, not permission to delete whatever
// happens to occupy that path now. Verify the current link before removal.
func checkLinkRemoval(targetRoot string, entry LockEntry) (bool, error) {
	if targetRoot != "" {
		if err := rejectTargetSymlinkAncestors(targetRoot, entry.Target); err != nil {
			return false, err
		}
	}
	st, err := os.Lstat(entry.Target)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch entry.LinkType {
	case "", "symlink", "junction":
		dst, err := os.Readlink(entry.Target)
		if err != nil {
			return false, fmt.Errorf("refusing to remove changed or non-link target: %s", entry.Target)
		}
		if !filepath.IsAbs(dst) {
			dst = filepath.Join(filepath.Dir(entry.Target), dst)
		}
		dst, err = canonicalAbsolutePath(dst)
		if err != nil {
			return false, err
		}
		source, err := canonicalAbsolutePath(entry.Source)
		if err != nil {
			return false, err
		}
		if !sameCleanPath(dst, source) {
			sourceInfo, sourceErr := os.Stat(source)
			targetInfo, targetErr := os.Stat(entry.Target)
			if sourceErr != nil || targetErr != nil || !os.SameFile(sourceInfo, targetInfo) {
				return false, fmt.Errorf("refusing to remove link that no longer points to its recorded source: %s", entry.Target)
			}
		}
	case "hardlink":
		sourceInfo, err := os.Stat(entry.Source)
		if err != nil || !st.Mode().IsRegular() || !os.SameFile(sourceInfo, st) {
			return false, fmt.Errorf("refusing to remove changed hardlink: %s", entry.Target)
		}
	default:
		return false, fmt.Errorf("unknown linkType %q for %s", entry.LinkType, entry.Target)
	}
	return true, nil
}

func removeLink(targetRoot string, entry LockEntry, dryRun bool) error {
	exists, err := checkLinkRemoval(targetRoot, entry)
	if err != nil {
		return err
	}
	if !exists {
		printLine("MISSING", entry.Target)
		return nil
	}
	if dryRun {
		printLine("UNLINK", entry.Target)
		return nil
	}
	if err := os.Remove(entry.Target); err != nil {
		return err
	}
	printLine("UNLINK", entry.Target)
	return nil
}

func stageRemoveLinkWithLog(targetRoot string, entry LockEntry, opLog *linkOpLog) error {
	exists, err := checkLinkRemoval(targetRoot, entry)
	if err != nil {
		return err
	}
	if !exists {
		printLine("MISSING", entry.Target)
		return nil
	}
	stagedPath, err := stagePathAside(entry.Target)
	if err != nil {
		return err
	}
	if opLog != nil {
		opLog.recordRemoved(entry.Target, stagedPath)
	} else {
		if rmErr := os.Remove(stagedPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return fmt.Errorf("removed link %s but failed to remove staged backup %s: %w", entry.Target, stagedPath, rmErr)
		}
	}
	printLine("UNLINK", entry.Target)
	return nil
}

func preflightPrune(targetRoot string, keep map[string]struct{}) error {
	lock, err := readLock(targetRoot)
	if err != nil {
		return err
	}
	for _, entry := range lock.Entries {
		if _, ok := keep[lockTargetKey(entry.Target)]; !ok {
			if _, err := checkLinkRemoval(targetRoot, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func pruneLockTargetsWithLog(targetRoot string, lock *Lock, keep map[string]struct{}, opLog *linkOpLog) error {
	var rm []LockEntry
	for _, e := range lock.Entries {
		if _, ok := keep[lockTargetKey(e.Target)]; !ok {
			rm = append(rm, e)
		}
	}
	if len(rm) == 0 {
		return nil
	}
	removed := map[string]struct{}{}
	for _, e := range rm {
		if err := stageRemoveLinkWithLog(targetRoot, e, opLog); err != nil {
			return err
		}
		removed[lockTargetKey(e.Target)] = struct{}{}
	}
	lock.removeTargets(removed)
	return nil
}

func pruneNotInSet(targetRoot string, keep map[string]struct{}, dryRun bool) error {
	lock, err := readLock(targetRoot)
	if err != nil {
		return err
	}
	var rm []LockEntry
	for _, e := range lock.Entries {
		if _, ok := keep[lockTargetKey(e.Target)]; !ok {
			rm = append(rm, e)
		}
	}
	if len(rm) == 0 {
		return nil
	}
	if dryRun {
		for _, e := range rm {
			if err := removeLink(targetRoot, e, true); err != nil {
				return err
			}
		}
		return nil
	}
	opLog := &linkOpLog{}
	if err := pruneLockTargetsWithLog(targetRoot, &lock, keep, opLog); err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	if err := writeLock(targetRoot, lock); err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	return opLog.commit()
}

func readLock(targetRoot string) (Lock, error) {
	p, err := lockPath(targetRoot)
	if err != nil {
		return Lock{}, err
	}
	canonTargetRoot, err := canonicalTargetRootPath(targetRoot)
	if err != nil {
		return Lock{}, err
	}
	lock, ok, err := readLockFileIfExists(p)
	if err != nil {
		return Lock{}, err
	}
	if !ok {
		return Lock{Version: 1, TargetRoot: canonTargetRoot}, nil
	}
	if err := validateLockForTargetRoot(lock, canonTargetRoot, p); err != nil {
		return Lock{}, err
	}
	return lock, nil
}

func validateLockForTargetRoot(lock Lock, canonTargetRoot, path string) error {
	if lock.Version != 1 {
		return fmt.Errorf("unsupported lock version %d in %s", lock.Version, path)
	}
	if strings.TrimSpace(lock.TargetRoot) == "" {
		return fmt.Errorf("lock file %s is missing targetRoot", path)
	}
	lockRoot, err := canonicalTargetRootPath(lock.TargetRoot)
	if err != nil {
		return fmt.Errorf("invalid lock file %s: %w", path, err)
	}
	if !sameTargetPath(lockRoot, canonTargetRoot) {
		return fmt.Errorf("lock file %s belongs to targetRoot %s, not %s", path, lockRoot, canonTargetRoot)
	}
	for _, entry := range lock.Entries {
		entryTarget, err := canonicalLinkPath(entry.Target)
		if err != nil {
			return fmt.Errorf("invalid lock entry target %q in %s: %w", entry.Target, path, err)
		}
		if !pathWithin(canonTargetRoot, entryTarget) || entryTarget == canonTargetRoot {
			return fmt.Errorf("lock entry target %q escapes targetRoot %s in %s", entry.Target, canonTargetRoot, path)
		}
	}
	return nil
}

func prepareLockForWrite(targetRoot string, lock *Lock) error {
	lock.Version = 1
	lock.UpdatedAt = time.Now().Format(time.RFC3339)
	canonTargetRoot, err := canonicalTargetRootPath(targetRoot)
	if err != nil {
		return err
	}
	lock.TargetRoot = canonTargetRoot
	for i := range lock.Entries {
		if lock.Entries[i].Source, err = canonicalAbsolutePath(lock.Entries[i].Source); err != nil {
			return err
		}
		if lock.Entries[i].Target, err = canonicalLinkPath(lock.Entries[i].Target); err != nil {
			return err
		}
	}
	if err := validateLockForTargetRoot(*lock, canonTargetRoot, "(new lock)"); err != nil {
		return err
	}
	sort.Slice(lock.Entries, func(i, j int) bool {
		if lock.Entries[i].Kind != lock.Entries[j].Kind {
			return lock.Entries[i].Kind < lock.Entries[j].Kind
		}
		return lock.Entries[i].Name < lock.Entries[j].Name
	})
	return nil
}

func writeLock(targetRoot string, lock Lock) error {
	if err := prepareLockForWrite(targetRoot, &lock); err != nil {
		return err
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	p, err := lockPath(targetRoot)
	if err != nil {
		return err
	}
	return atomicWriteFile(p, append(data, '\n'), 0600)
}

// writeLockForProject is the process-CWD-independent twin of writeLock: it
// resolves the lock file for targetRoot relative to projectRoot instead of
// os.Getwd, so batch operations (doctor --all-projects --fix) always write
// the TARGET project's ~/.agstow/projects/<sha>/locks/ file.
func writeLockForProject(projectRoot, targetRoot string, lock Lock) error {
	canonTargetRoot, err := resolveTargetRootForProject(projectRoot, targetRoot)
	if err != nil {
		return err
	}
	if err := prepareLockForWrite(canonTargetRoot, &lock); err != nil {
		return err
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	p, err := lockPathForProject(projectRoot, targetRoot)
	if err != nil {
		return err
	}
	return atomicWriteFile(p, append(data, '\n'), 0600)
}

// readLockForProject is the process-CWD-independent twin of readLock: the
// targetRoot is always resolved against projectRoot, never against os.Getwd.
func readLockForProject(projectRoot, targetRoot string) (Lock, error) {
	canonTargetRoot, err := resolveTargetRootForProject(projectRoot, targetRoot)
	if err != nil {
		return Lock{}, err
	}
	p, err := lockPathForProject(projectRoot, targetRoot)
	if err != nil {
		return Lock{}, err
	}
	lock, ok, err := readLockFileIfExists(p)
	if err != nil {
		return Lock{}, err
	}
	if !ok {
		return Lock{Version: 1, TargetRoot: canonTargetRoot}, nil
	}
	if err := validateLockForTargetRoot(lock, canonTargetRoot, p); err != nil {
		return Lock{}, err
	}
	return lock, nil
}

// resolveTargetRootForProject resolves targetRoot against projectRoot instead
// of the current working directory. Absolute target roots pass through
// unchanged (after canonicalization); relative target roots are interpreted
// as children of projectRoot.
func resolveTargetRootForProject(projectRoot, targetRoot string) (string, error) {
	if filepath.IsAbs(targetRoot) {
		return canonicalTargetRootPath(targetRoot)
	}
	canonProjectRoot, err := canonicalTargetRootPath(projectRoot)
	if err != nil {
		return "", err
	}
	return canonicalTargetRootPath(filepath.Join(canonProjectRoot, targetRoot))
}

// lexicalPathEqual compares two paths purely lexically: Clean both sides and
// compare strings (case-insensitively on Windows). It never touches the
// filesystem, so a symlink loop-back (two spellings resolving to the same
// inode) can never make two different paths compare equal.
func lexicalPathEqual(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

// lexicalPathWithin reports whether target is lexically inside base (strictly
// below it: base itself does not count). The check is purely lexical — a
// filepath.Rel containment test with no errno beyond the Rel itself — so it
// can never be fooled by symlinks that make two distinct spellings share an
// inode. filepath.Rel already compares volume names case-insensitively on
// Windows.
func lexicalPathWithin(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if runtime.GOOS == "windows" {
		baseVol := filepath.VolumeName(filepath.Clean(base))
		targetVol := filepath.VolumeName(filepath.Clean(target))
		if baseVol != "" && !strings.EqualFold(baseVol, targetVol) {
			return false
		}
	}
	return true
}

// validateTargetRootBoundaryForProject enforces, without consulting the
// process CWD, that a relative targetRoot stays inside projectRoot and that
// no path component from projectRoot down to targetRoot is a symbolic link.
// The absolute branch never dereferences the target before checking it: every
// segment is Lstat'ed on the RAW path (target itself, every existing ancestor,
// leaf must be a real directory), so a symlinked ancestor can never smuggle a
// target past the boundary check via EvalSymlinks.
func validateTargetRootBoundaryForProject(projectRoot, targetRoot string) error {
	absProjectRoot, err := absoluteCleanPath(projectRoot)
	if err != nil {
		return err
	}
	if filepath.IsAbs(targetRoot) {
		clean := filepath.Clean(targetRoot)
		// Reject a symlinked targetRoot itself before any dereference.
		if info, lerr := os.Lstat(clean); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("targetRoot %s is a symbolic link", clean)
		}
		// The symlink check must run on the RAW target path, never on an
		// EvalSymlinks-dereferenced canonicalization: dereferencing first
		// would silently follow a hostile symlinked ancestor (e.g.
		// <project>/linkdir -> /elsewhere) and pass a targetRoot that
		// escapes the project. Every branch below therefore walks and
		// Lstats the RAW path segments; canonical paths are only used to
		// decide the anchor, never to skip segment checks.
		canonProject, perr := canonicalTargetRootPath(absProjectRoot)
		if perr != nil {
			return perr
		}
		// All classification below is PURELY LEXICAL (lexicalPathEqual /
		// lexicalPathWithin): any inode-based equality (os.SameFile via
		// sameCleanPath) would let a symlink loop-back — e.g. ws-link ->
		// real-ws making ws-link/proj and real-ws/proj the same directory —
		// compare equal to the canonical project root and silently skip the
		// ancestor walk. Lstat'ing still happens on every RAW ancestor segment
		// below; only the decision of WHERE to start the walk is lexical.
		walkRawAncestors := func(anchor, stop string) error {
			for p := filepath.Dir(clean); ; p = filepath.Dir(p) {
				// Pure string comparison for the stop condition — never
				// os.SameFile, which the loop-back symlink could satisfy at
				// the wrong depth and cut the walk short.
				if lexicalPathEqual(p, stop) || !lexicalPathWithin(anchor, p) {
					break
				}
				info, err := os.Lstat(p)
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					return err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("targetRoot %s has symbolic link ancestor: %s", clean, p)
				}
			}
			return nil
		}
		// walkLeafAncestors validates the raw target from its own volume root
		// up: every existing ancestor segment is Lstat'ed so a raw path that
		// leaves the project through one symlink and re-enters it through
		// another (linkdir -> outside, outside/reenter -> project/proj) is
		// fully rejected. This is the fallback anchor for raw paths that are
		// lexically OUTSIDE the project; it must never be skippable via
		// inode-equality with the project or target root.
		walkLeafAncestors := func() error {
			vol := filepath.VolumeName(clean)
			anchor := vol + string(filepath.Separator)
			for p := filepath.Dir(clean); ; p = filepath.Dir(p) {
				if lexicalPathEqual(p, anchor) || !lexicalPathWithin(anchor, p) {
					break
				}
				info, err := os.Lstat(p)
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					return err
				}
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("targetRoot %s has symbolic link ancestor: %s", clean, p)
				}
			}
			return nil
		}
		switch {
		case lexicalPathEqual(canonProject, clean) || lexicalPathWithin(canonProject, clean):
			// Lexically inside the project: check every RAW path segment
			// between the canonical project root and the target. The walk
			// stops at the project root, so legitimate system prefixes such
			// as the macOS /var -> /private/var alias never produce false
			// positives while anything BELOW the project root is still
			// checked verbatim. When the raw spelling equals the project root
			// itself there are no ancestor segments, but the leaf Lstat below
			// still applies.
			if !lexicalPathEqual(canonProject, clean) {
				if err := walkRawAncestors(canonProject, canonProject); err != nil {
					return err
				}
			}
		case lexicalPathEqual(absProjectRoot, clean) || lexicalPathWithin(absProjectRoot, clean):
			// Same project subtree expressed through a raw system alias
			// (macOS /tmp -> /private/tmp): anchor the walk at the raw
			// absolute project root so alias prefixes stay compatible while
			// any symbolic link INSIDE the project (e.g.
			// <project>/linkdir/...) is still rejected.
			if !lexicalPathEqual(absProjectRoot, clean) {
				if err := walkRawAncestors(absProjectRoot, absProjectRoot); err != nil {
					return err
				}
			}
		default:
			// Target whose raw path is lexically outside the project: walk
			// the RAW path from its own volume root so EVERY ancestor segment
			// is still checked. This catches hostile layouts where the raw
			// path leaves the project through a symlinked directory and
			// re-enters it through another one (linkdir -> outside, outside/
			// reenter -> project/proj): those paths are lexically inside the
			// project prefix yet physically escape it, so the full root-up
			// walk is the only sound check. The anchor comes from the TARGET's
			// volume, not the project's — on cross-volume targets (C:\proj vs
			// D:\dir, / vs /Volumes/usb) the project-root prefix would never
			// appear in the target's parent chain and a project-anchored walk
			// would abort before checking anything.
			if err := walkLeafAncestors(); err != nil {
				return err
			}
		}
		// The leaf itself must not be a symlink and, if it exists, must be a
		// real directory — verified on the RAW path so no dereference can
		// hide either condition.
		info, serr := os.Lstat(clean)
		if serr != nil {
			if os.IsNotExist(serr) {
				return nil
			}
			return serr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("targetRoot %s is a symbolic link", clean)
		}
		if !info.IsDir() {
			return fmt.Errorf("targetRoot %s is not a directory", clean)
		}
		return nil
	}
	canonProjectRoot, err := canonicalTargetRootPath(projectRoot)
	if err != nil {
		return err
	}
	absTargetRoot := filepath.Join(absProjectRoot, filepath.Clean(targetRoot))
	relToProj, relErr := filepath.Rel(absProjectRoot, absTargetRoot)
	if relErr != nil || relToProj == ".." || strings.HasPrefix(relToProj, ".."+string(filepath.Separator)) {
		return fmt.Errorf("relative targetRoot %q escapes project root %s", filepath.Clean(targetRoot), canonProjectRoot)
	}
	cur := absProjectRoot
	for _, seg := range strings.Split(filepath.ToSlash(relToProj), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("targetRoot component %s is a symbolic link", cur)
		}
		// Every EXISTING segment — including the leaf itself — must be a
		// directory: a regular file in the middle of the path is invalid, and
		// a targetRoot that names an existing plain file is rejected too.
		if !info.IsDir() {
			if cur != absTargetRoot {
				return fmt.Errorf("targetRoot component %s is not a directory", cur)
			}
			return fmt.Errorf("targetRoot %s is not a directory", cur)
		}
	}
	// Final containment check on the canonical layout.
	canonTarget, terr := canonicalTargetRootPath(absTargetRoot)
	if terr != nil {
		return terr
	}
	if !pathWithin(canonProjectRoot, canonTarget) {
		return fmt.Errorf("relative targetRoot %q resolves outside project root %s", filepath.Clean(targetRoot), canonProjectRoot)
	}
	return nil
}

func lockPath(targetRoot string) (string, error) {
	projectRoot, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return lockPathForProject(projectRoot, targetRoot)
}

func lockPathForProject(projectRoot, targetRoot string) (string, error) {
	dir, err := projectStateDir(projectRoot)
	if err != nil {
		return "", err
	}
	// Resolve targetRoot against projectRoot — NEVER against the process
	// working directory — so batch tools running in an unrelated CWD hit the
	// right project's lock files.
	canonTargetRoot, err := resolveTargetRootForProject(projectRoot, targetRoot)
	if err != nil {
		return "", err
	}
	locksDir := filepath.Join(dir, projectLocksDir)
	sum := sha256.Sum256([]byte(filepath.ToSlash(canonTargetRoot)))
	defaultPath := filepath.Join(locksDir, fmt.Sprintf("%x.lock.json", sum))
	if _, err := os.Stat(defaultPath); err == nil {
		return defaultPath, nil
	}
	// Reuse any existing lock file in this project's locks directory whose
	// TargetRoot matches the requested targetRoot via sameTargetPath (handling
	// case-insensitive filesystem aliases like .Mixed vs .mixed consistently).
	if entries, err := os.ReadDir(locksDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock.json") {
				continue
			}
			candidate := filepath.Join(locksDir, entry.Name())
			lock, ok, rerr := readLockFileIfExists(candidate)
			if rerr != nil || !ok || strings.TrimSpace(lock.TargetRoot) == "" {
				continue
			}
			if sameTargetPath(lock.TargetRoot, canonTargetRoot) {
				return candidate, nil
			}
		}
	}
	return defaultPath, nil
}

func absoluteCleanPath(path string) (string, error) {
	return filepath.Abs(filepath.Clean(path))
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringSliceFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

// reorderFlags moves flags (and their values) before positional arguments so
// Go's flag.FlagSet accepts flags placed before or after positionals.
func reorderFlags(args []string, valueFlags map[string]bool) ([]string, error) {
	var flags []string
	var positionals []string
	var postDash []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			postDash = append(postDash, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			trimmed := strings.TrimLeft(arg, "-")
			if trimmed == "" {
				positionals = append(positionals, arg)
				continue
			}
			if strings.ContainsRune(trimmed, '=') {
				flags = append(flags, arg)
				continue
			}
			flags = append(flags, arg)
			if valueFlags[trimmed] {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("flag needs an argument: %s", arg)
				}
				next := args[i+1]
				if next == "--" || (strings.HasPrefix(next, "-") && len(next) > 1) {
					return nil, fmt.Errorf("flag needs an argument: %s (got %q; use %s=... for values starting with '-')", arg, next, arg)
				}
				i++
				flags = append(flags, next)
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	allPos := append(positionals, postDash...)
	if len(allPos) > 0 {
		flags = append(flags, "--")
		flags = append(flags, allPos...)
	}
	return flags, nil
}

func readLockFileIfExists(path string) (Lock, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Lock{}, false, nil
		}
		return Lock{}, false, err
	}
	var lock Lock
	if err := json.Unmarshal(data, &lock); err != nil {
		return Lock{}, true, fmt.Errorf("invalid lock file %s: %w", path, err)
	}
	return lock, true, nil
}

func (l *Lock) targetIndex() map[string]int {
	idx := make(map[string]int, len(l.Entries))
	for i := range l.Entries {
		idx[lockTargetKey(l.Entries[i].Target)] = i
	}
	return idx
}

func (l *Lock) entryByKey(idx map[string]int, key string) *LockEntry {
	if i, ok := idx[key]; ok && i >= 0 && i < len(l.Entries) {
		return &l.Entries[i]
	}
	return nil
}

func (l *Lock) upsertIndexed(idx map[string]int, e LockEntry, key string) {
	if i, ok := idx[key]; ok && i >= 0 && i < len(l.Entries) {
		if l.Entries[i].CreatedAt != "" {
			e.CreatedAt = l.Entries[i].CreatedAt
		}
		l.Entries[i] = e
		return
	}
	idx[key] = len(l.Entries)
	l.Entries = append(l.Entries, e)
}

func (l *Lock) entryForTarget(target string) *LockEntry {
	want := lockTargetKey(target)
	for i := range l.Entries {
		if lockTargetKey(l.Entries[i].Target) == want {
			return &l.Entries[i]
		}
	}
	return nil
}

func (l *Lock) upsert(e LockEntry) {
	want := lockTargetKey(e.Target)
	for i := range l.Entries {
		if lockTargetKey(l.Entries[i].Target) == want {
			if l.Entries[i].CreatedAt != "" {
				e.CreatedAt = l.Entries[i].CreatedAt
			}
			l.Entries[i] = e
			return
		}
	}
	l.Entries = append(l.Entries, e)
}

func (l *Lock) removeTargets(targets map[string]struct{}) {
	kept := l.Entries[:0]
	for _, e := range l.Entries {
		if _, ok := targets[lockTargetKey(e.Target)]; !ok {
			kept = append(kept, e)
		}
	}
	l.Entries = kept
}

func lockTargetKey(path string) string {
	canon, err := canonicalLinkPath(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return canon
}

func normalizeKind(s string) string {
	raw := strings.TrimSpace(s)
	lower := strings.ToLower(raw)
	switch lower {
	case "skill", "skills":
		return "skills"
	case "agent", "agents":
		return "agents"
	case "command", "commands", "cmd", "cmds":
		return "commands"
	case "all", "*":
		return "all"
	default:
		return raw
	}
}

var envVarPattern = regexp.MustCompile(`\$\{([^}]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)|%([A-Za-z_][A-Za-z0-9_]*)%`)

// expandVars performs a single-pass expansion of ${VAR}, $VAR, and %VAR% over
// the original input string so expanded values containing literal variable
// syntax (e.g. $FOO containing "%OTHER%") are never re-expanded.
func expandVars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range envVarPattern.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(s[last:loc[0]])
		switch {
		case loc[2] >= 0:
			name := s[loc[2]:loc[3]]
			b.WriteString(os.Getenv(name))
		case loc[4] >= 0:
			name := s[loc[4]:loc[5]]
			b.WriteString(os.Getenv(name))
		case loc[6] >= 0:
			name := s[loc[6]:loc[7]]
			if v, ok := os.LookupEnv(name); ok {
				b.WriteString(v)
			} else {
				b.WriteString(s[loc[0]:loc[1]])
			}
		}
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
