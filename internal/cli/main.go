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
	ProjectRoot    string                   `json:"projectRoot,omitempty"`
	SkillGroups    []string                 `json:"skillGroups,omitempty"`
	SourceRoot     string                   `json:"sourceRoot,omitempty"`
	TargetRoot     string                   `json:"targetRoot,omitempty"`
	Proxy          string                   `json:"proxy,omitempty"`
	Links          map[string][]string      `json:"links,omitempty"`
	ForeignSkills  []ForeignSkillRepository `json:"foreignSkills,omitempty"`
	DefaultTargets []string                 `json:"defaultTargets,omitempty"`
	GitExclude     *bool                    `json:"gitExclude,omitempty"`
	// TargetRoots lists the configured target roots (P2 multi-target).
	// For project configs this mirrors the v2 targets map keys; for
	// global configs it mirrors defaultTargets. It is derived on read
	// and never serialized directly (json:"-").
	TargetRoots []string `json:"-"`
}

type projectConfigRecord struct {
	ProjectRoot   string                         `json:"projectRoot,omitempty"`
	SkillGroups   []string                       `json:"skillGroups,omitempty"`
	SourceRoot    string                         `json:"sourceRoot,omitempty"`
	TargetRoot    string                         `json:"targetRoot,omitempty"`
	Proxy         string                         `json:"proxy,omitempty"`
	Links         map[string][]string            `json:"links,omitempty"`
	GitExclude    *bool                          `json:"gitExclude,omitempty"`
	SchemaVersion int                            `json:"schemaVersion,omitempty"`
	Targets       map[string]projectTargetConfig `json:"targets,omitempty"`
}

type globalConfigRecord struct {
	ProjectRoot    string                   `json:"projectRoot,omitempty"`
	SkillGroups    []string                 `json:"skillGroups,omitempty"`
	SourceRoot     string                   `json:"sourceRoot,omitempty"`
	TargetRoot     string                   `json:"targetRoot,omitempty"`
	Proxy          string                   `json:"proxy,omitempty"`
	Links          map[string][]string      `json:"links,omitempty"`
	ForeignSkills  []ForeignSkillRepository `json:"foreignSkills"`
	DefaultTargets []string                 `json:"defaultTargets,omitempty"`
	GitExclude     *bool                    `json:"gitExclude,omitempty"`
}

type Options struct {
	SourceRoot string
	TargetRoot string
	// TargetRoots is the resolved explicit CLI target set (--agent merged
	// with --target); empty when the command did not select targets.
	TargetRoots []string
	ConfigPath  string
	DryRun      bool
	Force       bool
	Prune       bool
	Agents      []string
	// GitExcludeOverride is the tri-state --git-exclude/--no-git-exclude
	// override (nil = inherit global/project configuration).
	GitExcludeOverride *bool
	// gitExcludeInclude/gitExcludeOmit hold the raw flag pointers created
	// by newCommonOptions so the conflict check can inspect both flags.
	gitExcludeInclude *bool
	gitExcludeOmit    *bool
	// agentFlag points at the repeatable --agent flag value populated by
	// fs.Parse (the slice header cannot be copied before Parse runs).
	agentFlag *stringSliceFlag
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
		fmt.Println(appName + " v0.3.0")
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
  %[1]s init --src <library-src-root> [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--proxy <url>]
  %[1]s apply [--all] [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--force] [--dry-run] [--prune]
  %[1]s import [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--force] [--dry-run] <group>
  %[1]s unimport [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--dry-run] <group>
  %[1]s sync [--dry-run] [--git-exclude|--no-git-exclude] <group>
  %[1]s link [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--force] [--dry-run] <skills|kind|all> [name...]
  %[1]s unlink [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--dry-run] <skills|kind|all> [--all] [name...]
  %[1]s status|list|ls [--config <path>] [--target .claude | --agent <name>...]
  %[1]s catalog|browse [kind] [--query <keyword>] [--json] [--src <root>] [--config <path>]
  %[1]s projects [--json]
  %[1]s projects prune [--dry-run] [--json]
  %[1]s projects forget [<project-path>] [--dry-run] [--json]
  %[1]s doctor [--all-projects] [--fix] [--json] [--git-exclude|--no-git-exclude] [--config <path>]
  %[1]s completion <bash|zsh|fish|powershell>
  %[1]s remote list|ls
  %[1]s remote add <repo-alias> [<git-url>] [--ref <ref>] --path <path> [--path <path>...] [--name <name>] [--sync]
  %[1]s remote remove|rm <repo-alias> [--path <path>]
  %[1]s group list|ls
  %[1]s group show <group>
  %[1]s group add [--kind <kind>] [--no-validate] <group> [selector...]
  %[1]s group remove|rm [--kind <kind>] <group> <selector...>
  %[1]s group delete|del <group>
  %[1]s update remote-skills

Examples:
  %[1]s init --src "/path/to/agent-assets"
  %[1]s init --src "/path/to/agent-assets" --proxy http://127.0.0.1:8080
  %[1]s remote add acme https://github.com/example/skills.git --path "skills/*" --sync
  %[1]s update remote-skills
  %[1]s group add dev example/refactor third-party/acme/review
  %[1]s group add --kind rules go-style go-style.md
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
  %[1]s link --agent claude,cursor skills example/refactor
  %[1]s link --agent codex rules style-guide.md

Notes:
  - Agent presets map to target roots: claude -> .claude, agents/codex -> .agents,
    cursor -> .cursor, gemini -> .gemini, copilot -> .github/copilot.
  - --agent may repeat or take a comma-separated list; --agent and --target merge and dedupe.
  - Without --target/--agent, apply/status/sync cover every target already configured for the project.
  - The target root defaults to .claude under the current working directory.
  - Project metadata is stored centrally under ~/.agstow/projects/<sha256>/ (schema v2, per-target locks).
  - --git-exclude/--no-git-exclude manage a dedicated block in <git-common-dir>/info/exclude
    (git worktree aware); the global default comes from 'agstow init --git-exclude'.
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
	var agents stringSliceFlag
	fs.Var(&agents, "agent", "default agent(s), repeatable or comma-separated: claude, agents, codex, cursor, gemini, copilot")
	gitExclude := fs.Bool("git-exclude", false, "manage linked targets via <gitdir>/info/exclude by default")
	noGitExclude := fs.Bool("no-git-exclude", false, "disable default info/exclude management")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*src) == "" {
		return errors.New("--src is required")
	}
	proxyProvided := false
	targetProvided := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "proxy":
			proxyProvided = true
		case "target":
			targetProvided = true
		}
	})
	gitOverride, err := parseGitExcludeFlags(*gitExclude, *noGitExclude)
	if err != nil {
		return err
	}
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
	// P2/H4: --agent and --target MERGE (dedup, agent presets expand first)
	// instead of --agent discarding an explicit --target. Bare init keeps
	// the historical single-target default (targetRoot=".claude") so
	// existing installs stay byte-compatible.
	defaultTargets, err := expandAgentFlag(agents.values)
	if err != nil {
		return err
	}
	cfg := Config{SourceRoot: absSrc, GitExclude: gitOverride}
	// M3: bare init (no --agent/--target) keeps the historical single-target
	// default (targetRoot=".claude", byte-compatible with existing
	// installs); only --target/--agent produce DefaultTargets. Clean(expandVars(*target))
	// is the bare-init projection that lands in the global config record
	// (writeGlobalConfigFile); the re-init branch below recomputes the
	// cleaned target itself instead of reading it back from cfg.
	cfg.TargetRoot = filepath.Clean(expandVars(*target))
	if targetProvided {
		cleanedTarget := filepath.Clean(expandVars(*target))
		if cleanedTarget == "." || cleanedTarget == "" {
			cleanedTarget = defaultTargetRoot
		}
		defaultTargets = mergeTargetRoots(defaultTargets, []string{cleanedTarget})
	}
	if len(defaultTargets) > 0 {
		cfg.DefaultTargets = defaultTargets
	}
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
			if len(cfg.DefaultTargets) > 0 {
				existing.DefaultTargets = cfg.DefaultTargets
				existing.TargetRoot = ""
			} else if targetProvided {
				// M3: with --agent absent and only --target given, the cleaned
				// target becomes the legacy single default (TargetRoot). Bare
				// init keeps whatever targets the existing config already had.
				cleanedTarget := filepath.Clean(expandVars(*target))
				if cleanedTarget == "." || cleanedTarget == "" {
					cleanedTarget = defaultTargetRoot
				}
				existing.TargetRoot = cleanedTarget
				existing.DefaultTargets = nil
			}
			cfg = existing
		}
		if proxyProvided {
			cfg.Proxy = normalizedProxy
		}
		if gitOverride != nil {
			cfg.GitExclude = gitOverride
		}
		return writeGlobalConfigFile(p, cfg)
	}); err != nil {
		return err
	}
	fmt.Println("wrote global config:", p)
	return createDefaultSkillGroups()
}

// errPruneWithoutDeclarations rejects `apply --prune` over a project/config
// that declares nothing: prune would delete every managed link instead.
var errPruneWithoutDeclarations = errors.New("apply --prune requires links or skillGroups to be configured; nothing would be kept")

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
	// P2: resolve the effective target selection once BEFORE the preflight so
	// the preflight fan-out already sees the exact CLI-selected target set
	// (--agent/--target) instead of a superset (Low-2). P0: the external
	// --config safety preflight then runs before any config read, even in
	// --dry-run mode, so configs aliasing managed state are rejected with the
	// unified alias error instead of a JSON parse error.
	explicitTargets, err := opts.resolveCommandTargets()
	if err != nil {
		return err
	}
	if err := preflightExternalConfigBeforeLock(*opts, false); err != nil {
		return err
	}
	gitOverride, err := opts.resolveGitExcludeOverride()
	if err != nil {
		return err
	}
	opts.GitExcludeOverride = gitOverride

	// High-3: one unified pre-lock pass over EVERY affected target — the
	// ~/.agstow tree/lock-path preflight plus, per target, every link target
	// path this apply will create/modify/delete (prune unions the target's
	// existing lock entries). Nothing is written until all targets pass.
	// High-2: with an external --config, the whole order of the run is settled
	// up front — `--prune` without any declarations (nothing to keep), the
	// --all/unconfigured conflict, the alias guard, and only then the
	// per-target resolution — so an aliasing overlay is rejected before any
	// other diagnostic can mask it.
	preflightAllTargets := func(preCfg Config) error {
		return preflightExternalConfigForAllTargets(*opts, false, func(targetRoot string) ([]string, error) {
			if opts.ConfigPath == "" {
				return nil, nil
			}
			return overlayPerTargetApplyPaths(*opts, preCfg, targetRoot, *allFlag)
		})
	}
	if !opts.DryRun && opts.ConfigPath == "" {
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		hasConfigured := !isEmptyLinks(preCfg.Links) || len(preCfg.SkillGroups) > 0
		statePath, err := currentProjectConfigPath()
		if err != nil {
			return err
		}
		if configuredTargets := sortedConfiguredTargets(statePath); len(configuredTargets) > 0 {
			hasConfigured = true
		}
		if !hasConfigured && !*allFlag {
			return fmt.Errorf("no links or skill groups configured for this project; run `%s link ...`, `%s import <group>`, or `%s apply --all`", appName, appName, appName)
		}
		if err := preflightAllTargets(preCfg); err != nil {
			return err
		}
	} else if !opts.DryRun {
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfig(readOpts)
		if err != nil {
			return err
		}
		preTargets, err := applyTargetRoots(*opts, preCfg, explicitTargets)
		if err != nil {
			return err
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			return err
		}
		hasConfigured := false
		for _, targetRoot := range preTargets {
			tcfg, tErr := resolveOverlayTargetConfig(readOpts, statePath, targetRoot)
			if tErr != nil {
				return tErr
			}
			if !isEmptyLinks(tcfg.Links) || len(tcfg.SkillGroups) > 0 {
				hasConfigured = true
				break
			}
		}
		if opts.Prune && !hasConfigured {
			return errPruneWithoutDeclarations
		}
		if *allFlag && hasConfigured {
			return fmt.Errorf("cannot use --all when links or skillGroups are already configured for this project")
		}
		// High-2/High-3: the overlay must live outside every affected link
		// target of EVERY target root (the target's own lock path included),
		// whatever that target declares — so an overlay hidden inside an
		// undeclared sibling target is still rejected before the write.
		guardErr := ensureOverlayItemsOutsideConfigTargets(*opts, func(targetRoot string) ([]string, error) {
			return overlayPerTargetApplyPaths(*opts, preCfg, targetRoot, *allFlag)
		})
		if guardErr == nil {
			guardErr = preflightAllTargets(preCfg)
		}
		// An unconfigured project yields no affected paths from the item
		// resolution; its "no links or skill groups configured" rejection is
		// still reported as such unless the alias guard already failed.
		if guardErr != nil {
			return guardErr
		}
		if !hasConfigured && !*allFlag {
			return fmt.Errorf("no links or skill groups configured for this project; run `%s link ...`, `%s import <group>`, or `%s apply --all`", appName, appName, appName)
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
				// P2: native multi-target apply is allowed to address any
				// target already registered in the project state view; the
				// compatibility check only guards single-target drift.
				statePath, stateErr := currentProjectConfigPath()
				if stateErr != nil {
					return stateErr
				}
				view, viewErr := readProjectConfigView(statePath)
				if viewErr != nil {
					return err
				}
				if !viewTargetCompatible(view, explicitTargets, cfg.TargetRoot) {
					return err
				}
			}
		}
		if *allFlag && projectHasAnyConfiguredDeclarations(cfg) {
			return fmt.Errorf("cannot use --all when links or skillGroups are already configured for this project")
		}
		targetRoots, err := applyTargetRoots(*opts, cfg, explicitTargets)
		if err != nil {
			return err
		}
		if opts.ConfigPath != "" {
			for _, targetRoot := range targetRoots {
				if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, targetRoot); err != nil {
					return err
				}
			}
		}
		// High-3 step 5: with the lock held, re-verify the alias guard against
		// every target's FINAL resolved items before the first target writes
		// anything.
		if err := ensureExternalConfigNotAliasingAllTargets(*opts, targetRoots, func(targetRoot string) ([]string, error) {
			paths, err := overlayPerTargetApplyPaths(*opts, cfg, targetRoot, *allFlag)
			if err != nil {
				return nil, err
			}
			return paths, nil
		}); err != nil {
			return err
		}
		for _, targetRoot := range targetRoots {
			if err := applyTargetRoot(*opts, cfg, targetRoot, *allFlag); err != nil {
				return err
			}
		}
		projectRoot := "."
		if cfg.ProjectRoot != "" {
			projectRoot = cfg.ProjectRoot
		}
		if cwdAbs, cwdErr := filepath.Abs(projectRoot); cwdErr == nil {
			projectRoot = cwdAbs
		}
		return applyGitExcludeAfter(*opts, projectRoot, targetRoots)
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

// appendLinksMap appends names to cfg.Links[kind] without duplicates.
func appendLinksMap(links map[string][]string, kind string, names []string) map[string][]string {
	if links == nil {
		links = map[string][]string{}
	}
	links[kind] = appendUnique(links[kind], names...)
	return links
}

// linkTargetRoot picks the target root for a single-target write command.
// Explicit --agent/--target wins; otherwise the effective single target is
// used (first registered project target, global default, or .claude).
func linkTargetRoot(opts Options, cfg Config, explicitTargets []string) (string, error) {
	if len(explicitTargets) > 0 {
		roots := mergeTargetRoots(explicitTargets)
		if len(roots) > 0 {
			return roots[0], nil
		}
	}
	return cfg.TargetRoot, nil
}

// explicitTargetRegistered reports whether every explicitly selected target
// is already registered in the project state view (or is the default when
// nothing is registered yet).
func explicitTargetRegistered(explicitTargets []string, effectiveTarget string) bool {
	if len(explicitTargets) == 0 {
		return false
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return false
	}
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return false
	}
	if len(view.Targets) == 0 {
		return sameTargetPath(effectiveTarget, defaultTargetRoot)
	}
	for _, t := range explicitTargets {
		if viewTarget(view, t) == nil && !sameTargetPath(t, effectiveTarget) {
			return false
		}
	}
	return true
}

// linkGitExcludeAfter refreshes the managed info/exclude block after a
// successful link/unlink-style write. Dry runs never touch the file.
func linkGitExcludeAfter(opts Options, targetRoot string, linkTargets []string) error {
	if opts.ConfigPath != "" {
		return nil
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	projectRoot, err := os.Getwd()
	if err != nil {
		return err
	}
	var projectOverride *bool
	if cfg, ok, err := readConfigIfExists(statePath); err == nil && ok {
		projectOverride = cfg.GitExclude
	}
	globalEnabled := globalGitExcludeEnabled()
	if opts.GitExcludeOverride != nil {
		globalEnabled = *opts.GitExcludeOverride
	}
	targets := mergeTargetRoots(linkTargets)
	if len(targets) == 0 {
		// No explicit --agent/--target on this command: scope the refresh to
		// the effective target only, so entries belonging to other registered
		// targets (possibly disabled separately) stay untouched.
		targets = []string{targetRoot}
	}
	return syncProjectGitExclude(projectRoot, targets, projectOverride, globalEnabled, opts.DryRun, opts.GitExcludeOverride)
}

// linkSingleTarget performs the legacy single-target link body (lock write +
// state declaration merge) for exactly one target root; the P2 fan-out calls
// it once per selected target.
func linkSingleTarget(opts Options, cfg Config, kind string, names []string, cliSource, targetRoot string) error {
	targetCfg := cfg
	targetCfg.TargetRoot = targetRoot
	spec, items, err := resolveLinkCommandSpecAndItems(targetCfg, kind, names)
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
	if opts.ConfigPath != "" {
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
	if err := mergeProjectConfigLinks(statePath, spec, configSourceRoot, targetRoot); err != nil {
		lockRbErr := restoreLockSnapshot(priorLockSnap)
		linkRbErr := opLog.rollback()
		return errors.Join(err, lockRbErr, linkRbErr)
	}
	return opLog.commit()
}

// viewTargetCompatible reports whether the effective single target matches
// the persisted single-target binding or is one of the v2 targets.
func viewTargetCompatible(view projectViewState, explicitTargets []string, effectiveTarget string) bool {
	if len(explicitTargets) > 0 {
		for _, t := range explicitTargets {
			if viewTarget(view, t) != nil || sameTargetPath(t, effectiveTarget) {
				return true
			}
		}
		return false
	}
	if viewTarget(view, effectiveTarget) != nil {
		return true
	}
	return sameTargetPath(defaultTargetRoot, effectiveTarget) && len(view.Targets) == 1 && view.Targets[0].TargetRoot == defaultTargetRoot
}

// applyTargetRoots computes the target roots a single apply invocation
// covers. Explicit --agent/--target win; otherwise all configured targets
// of the project (v2) or the effective single target are used. Bare apply
// on an unconfigured project errors before any write (handled by callers).
func applyTargetRoots(opts Options, cfg Config, explicitTargets []string) ([]string, error) {
	if len(explicitTargets) > 0 {
		return mergeTargetRoots(explicitTargets), nil
	}
	if opts.ConfigPath != "" {
		// H2b: an external v2 config must drive apply across ALL of its
		// configured targets, not only the first one.
		if len(cfg.TargetRoots) > 0 {
			return mergeTargetRoots(cfg.TargetRoots), nil
		}
		return []string{cfg.TargetRoot}, nil
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return nil, err
	}
	if configured := sortedConfiguredTargets(statePath); len(configured) > 0 {
		return configured, nil
	}
	// H4: a fresh project (no registered targets) honors the global
	// defaultTargets/targetRoot before falling back to .claude.
	if defaults, defaultsErr := defaultTargetSelection(); defaultsErr != nil {
		return nil, defaultsErr
	} else if len(defaults) > 0 {
		return defaults, nil
	}
	return []string{cfg.TargetRoot}, nil
}

// projectHasAnyConfiguredDeclarations reports whether the project state
// view (or the effective config) carries any declarations for any target.
func projectHasAnyConfiguredDeclarations(cfg Config) bool {
	if !isEmptyLinks(cfg.Links) || len(cfg.SkillGroups) > 0 {
		return true
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return false
	}
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return false
	}
	for _, t := range view.Targets {
		if !isEmptyLinks(t.Links) || len(t.SkillGroups) > 0 {
			return true
		}
	}
	return false
}

// applyGitExcludeAfter refreshes the managed info/exclude block after a
// successful (or dry-run-verified) apply. Dry runs never touch the file.
func applyGitExcludeAfter(opts Options, projectRoot string, targetRoots []string) error {
	if len(targetRoots) == 0 {
		return nil
	}
	// M4: unified --config policy — external overlay runs never touch
	// info/exclude (same contract as linkGitExcludeAfter).
	if opts.ConfigPath != "" {
		return nil
	}
	globalEnabled := globalGitExcludeEnabled()
	override := opts.GitExcludeOverride
	if override != nil {
		globalEnabled = *override
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	var projectOverride *bool
	if cfg, ok, err := readConfigIfExists(statePath); err == nil && ok {
		projectOverride = cfg.GitExclude
	}
	return syncProjectGitExclude(projectRoot, targetRoots, projectOverride, globalEnabled, opts.DryRun, opts.GitExcludeOverride)
}

// applyTargetRoot performs the legacy single-target apply body for one
// target root (v2 fan-out unit).
// persistedSubscriptionForTarget reports the persisted SkillGroups that the
// given target is subscribed to, read through the multi-target state view
// (configForViewTarget). v1 records project onto their single bound target.
func persistedSubscriptionForTarget(statePath, targetRoot string) []string {
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return nil
	}
	if t := viewTarget(view, targetRoot); t != nil {
		return append([]string(nil), t.SkillGroups...)
	}
	return nil
}

func applyTargetRoot(opts Options, cfg Config, targetRoot string, allFlag bool) error {
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	var targetCfg Config
	if opts.ConfigPath != "" {
		// Unified 4-layer per-target external overlay merge: global baseline ->
		// registered project metadata + THIS targetRoot's persisted view ->
		// external overlay (v1 full or v2 matching target) -> CLI overrides.
		targetCfg, err = resolveOverlayTargetConfig(opts, statePath, targetRoot)
		if err != nil {
			return err
		}
	} else {
		// P2: never reuse the first-target projection for a sibling target.
		// Start from the global baseline (SourceRoot, ForeignSkills, Proxy,
		// GitExclude) and deep-copy this target's persisted view on top, so
		// .agents and .claude can never bleed into each other.
		baseCfg, baseErr := globalBaselineConfig()
		if baseErr != nil {
			return baseErr
		}
		targetCfg = baseCfg
		targetCfg.TargetRoot = targetRoot
		// Project/CLI-level scalars (source root, proxy, git-exclude) apply to
		// every target; only per-target Links/SkillGroups stay target-scoped.
		if cfg.SourceRoot != "" {
			targetCfg.SourceRoot = cfg.SourceRoot
		}
		if len(cfg.ForeignSkills) > 0 {
			targetCfg.ForeignSkills = append([]ForeignSkillRepository(nil), cfg.ForeignSkills...)
		}
		if cfg.Proxy != "" {
			targetCfg.Proxy = cfg.Proxy
		}
		if cfg.GitExclude != nil {
			gitEx := *cfg.GitExclude
			targetCfg.GitExclude = &gitEx
		}
	}
	hasConfigured := !isEmptyLinks(targetCfg.Links) || len(targetCfg.SkillGroups) > 0
	view, viewErr := readProjectConfigView(statePath)
	if viewErr == nil && opts.ConfigPath == "" {
		if vt := viewTarget(view, targetRoot); vt != nil {
			// merge persisted per-target declarations into the effective config
			if len(vt.SkillGroups) > 0 {
				targetCfg.SkillGroups = appendUnique(targetCfg.SkillGroups, vt.SkillGroups...)
				hasConfigured = true
			}
			for kind, names := range vt.Links {
				if len(names) > 0 {
					targetCfg.Links = appendLinksMap(targetCfg.Links, kind, names)
					hasConfigured = true
				}
			}
		}
	} else if viewErr != nil && !errors.Is(viewErr, os.ErrNotExist) && opts.ConfigPath == "" {
		return viewErr
	}
	if !hasConfigured {
		if !allFlag {
			if len(opts.Agents) > 0 || opts.TargetRoot != "" {
				return fmt.Errorf("no links or skill groups configured for target %q; run `%s link --target %s ...`, `%s import --target %s <group>`, or pass --all on an unconfigured project", targetRoot, appName, targetRoot, appName, targetRoot)
			}
			return fmt.Errorf("no links or skill groups configured for this project; run `%s link ...`, `%s import <group>`, or `%s apply --all`", appName, appName, appName)
		}
		kinds, err := allAvailableKinds(targetCfg)
		if err != nil {
			return err
		}
		targetCfg.Links = map[string][]string{}
		for _, kind := range kinds {
			targetCfg.Links[kind] = []string{"*"}
		}
	}
	items, err := resolveConfiguredLinks(targetCfg)
	if err != nil {
		return err
	}
	if opts.ConfigPath != "" {
		// Overlay-only skill groups must NOT be persisted into LockEntry.OwnerGroups
		// because central project agstow.json never subscribed to them. H2c:
		// subscription ownership is resolved PER TARGET via the persisted
		// multi-target view — the old check compared only the first-target
		// projection (persistedCfg.TargetRoot) and stripped OwnerGroups on
		// every sibling target. An overlay re-link of an already group-owned
		// target must also RE-ATTACH the persisted ownership before the
		// refresh-mode lock write, otherwise ownershipRefreshKeepDirect
		// demotes a subscribed link to direct ownership.
		persistedGroupsForTarget := persistedSubscriptionForTarget(statePath, targetRoot)
		reattachPersistedOwnership(items, targetRoot, persistedGroupsForTarget)
		filterOverlayOnlyGroupOwnership(items, persistedGroupsForTarget)
	}
	opts.TargetRoot = targetRoot
	if opts.ConfigPath != "" {
		// High-3: the all-target alias guard runs post-lock in cmdApply via
		// ensureExternalConfigNotAliasingAllTargets; this hook only surfaces
		// prune lock-read errors before this target mutates anything.
		if _, err := applyAffectedTargets(targetRoot, items, opts.Prune); err != nil {
			return err
		}
	}
	if err := preflightLinkItems(items, opts); err != nil {
		return err
	}
	if opts.Prune {
		if err := preflightPrune(targetRoot, linkTargetSet(items)); err != nil {
			return err
		}
	}
	if opts.DryRun {
		linkedTargets, err := linkItemsDryRun(items, opts)
		if err != nil {
			return err
		}
		if opts.Prune {
			return pruneNotInSet(targetRoot, linkedTargets, true)
		}
		return nil
	}

	priorLockSnap, err := snapshotLockFile(targetRoot)
	if err != nil {
		return err
	}
	lock, err := readLock(targetRoot)
	if err != nil {
		return err
	}
	opLog := &linkOpLog{}
	linkedTargets, err := applyLinksToLock(items, opts, &lock, opLog, ownershipRefreshKeepDirect)
	if err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	if opts.Prune {
		if err := pruneLockTargetsWithLog(targetRoot, &lock, linkedTargets, opLog); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}
	if len(items) > 0 || opts.Prune {
		if err := writeLock(targetRoot, lock); err != nil {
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

// overlayPerTargetApplyItems resolves, for one target root of an external
// --config apply run, exactly the item set applyTargetRoot will act on using
// the unified 4-layer merge model, with --all expanding to */* kinds.
func overlayPerTargetApplyItems(opts Options, _ Config, targetRoot string, allFlag bool) ([]LinkItem, error) {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil, nil
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return nil, err
	}
	targetCfg, err := resolveOverlayTargetConfig(opts, statePath, targetRoot)
	if err != nil {
		return nil, err
	}
	return overlayApplyItems(opts, targetCfg, allFlag)
}

// overlayPerTargetApplyPaths is the affected-path view the alias guards use
// for ONE target of an external --config apply run.
func overlayPerTargetApplyPaths(opts Options, cfg Config, targetRoot string, allFlag bool) ([]string, error) {
	items, err := overlayPerTargetApplyItems(opts, cfg, targetRoot, allFlag)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && !allFlag && !opts.Prune {
		return nil, nil
	}
	affected, err := applyAffectedTargets(targetRoot, items, opts.Prune)
	if err != nil {
		return nil, err
	}
	lockFile, lockErr := lockPath(targetRoot)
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
	if !isEmptyLinks(targetCfg.Links) || len(targetCfg.SkillGroups) > 0 {
		items, err := resolveConfiguredLinks(targetCfg)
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
	return resolveConfiguredLinks(targetCfg)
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

	explicitTargets, err := opts.resolveCommandTargets()
	if err != nil {
		return err
	}
	gitOverride, err := opts.resolveGitExcludeOverride()
	if err != nil {
		return err
	}
	opts.GitExcludeOverride = gitOverride

	run := func() error {
		cfg, err := loadEffectiveConfig(*opts)
		if err != nil {
			return err
		}
		targetRoot, err := linkTargetRoot(*opts, cfg, explicitTargets)
		if err != nil {
			return err
		}
		cfg.TargetRoot = targetRoot
		if opts.ConfigPath == "" {
			if err := ensureCurrentProjectTargetCompatible(targetRoot); err != nil {
				// P2: explicit multi-target selection is allowed when the
				// target is already registered in the project view.
				if !explicitTargetRegistered(explicitTargets, targetRoot) {
					return err
				}
			}
		} else {
			if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, targetRoot); err != nil {
				return err
			}
		}
		opts.TargetRoot = targetRoot
		// P2: an explicit multi-target selection fans the link out across
		// every selected target; each target gets its own lock and its own
		// declarations in the v2 project state.
		linkTargets := explicitTargets
		// H4: a fresh project (no registered targets, no explicit selection)
		// honors the global defaultTargets/targetRoot before .claude.
		if len(linkTargets) == 0 && opts.ConfigPath == "" {
			statePath, spErr := currentProjectConfigPath()
			if spErr == nil && len(sortedConfiguredTargets(statePath)) == 0 {
				if defaults, derr := defaultTargetSelection(); derr == nil && len(defaults) > 0 {
					linkTargets = defaults
				}
			}
		}
		// H2b: an external v2 config with no explicit --agent/--target fans
		// out across its own target set, mirroring apply.
		if len(linkTargets) == 0 && opts.ConfigPath != "" && len(cfg.TargetRoots) > 1 {
			linkTargets = mergeTargetRoots(cfg.TargetRoots)
		}
		if len(linkTargets) == 0 {
			linkTargets = []string{targetRoot}
		}
		// High-3 step 5: with the lock held, re-verify the alias guard against
		// every target's final resolved items before the first target writes
		// anything.
		if err := ensureExternalConfigNotAliasingAllTargets(*opts, linkTargets, func(linkTarget string) ([]string, error) {
			targetCfg := cfg
			targetCfg.TargetRoot = linkTarget
			_, items, err := resolveLinkCommandSpecAndItems(targetCfg, kind, names)
			if err != nil {
				return nil, err
			}
			return linkTargetsFromItems(items), nil
		}); err != nil {
			return err
		}
		for _, linkTarget := range linkTargets {
			if err := linkSingleTarget(*opts, cfg, kind, names, cliSource, linkTarget); err != nil {
				return err
			}
		}
		if opts.ConfigPath != "" {
			if err := recordCurrentProjectRoot(); err != nil {
				return err
			}
			return nil
		}
		return linkGitExcludeAfter(*opts, targetRoot, linkTargets)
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
		// High-3: one unified pre-lock pass over EVERY affected target — the
		// ~/.agstow tree/lock-path preflight plus, per target, the link target
		// paths this command will create/modify. Nothing is written (and no
		// .state.lock is created) until all targets pass.
		if err := preflightExternalConfigForAllTargets(*opts, false, func(targetRoot string) ([]string, error) {
			targetCfg := preCfg
			targetCfg.TargetRoot = targetRoot
			_, items, err := resolveLinkCommandSpecAndItems(targetCfg, kind, names)
			if err != nil {
				return nil, err
			}
			return linkTargetsFromItems(items), nil
		}); err != nil {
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
		"agent":  true,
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
	explicitTargets, err := opts.resolveCommandTargets()
	if err != nil {
		return err
	}
	gitOverride, err := opts.resolveGitExcludeOverride()
	if err != nil {
		return err
	}
	opts.GitExcludeOverride = gitOverride

	run := func() error {
		cfg, err := loadEffectiveConfig(*opts)
		if err != nil {
			if !errors.Is(err, errSourceRootNotConfigured) {
				return err
			}
			cfg = Config{TargetRoot: pickTargetRoot(opts.TargetRoot, "")}
		}
		// P2: an explicit --agent/--target selection fans the unlink across
		// every selected target; without one only the effective single
		// target is consulted. Targets where nothing matches are skipped
		// (when several targets were selected) and the match error only
		// surfaces when no selected target held a matching link.
		targets := mergeTargetRoots(explicitTargets)
		if len(targets) == 0 {
			targets = []string{cfg.TargetRoot}
		}
		// High-3 step 5: with the lock held, re-verify the alias guard against
		// every target's final resolved deletion set before the first target
		// deletes anything.
		if opts.ConfigPath != "" {
			var affected []string
			for _, targetRoot := range targets {
				preLock, err := readLock(targetRoot)
				if err != nil {
					if errors.Is(err, os.ErrNotExist) {
						continue
					}
					return err
				}
				candidates, _, err := selectLockEntries(preLock, kind, names, *allFlag)
				if err != nil {
					return err
				}
				for _, e := range candidates {
					affected = append(affected, e.Target)
				}
			}
			if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, affected); err != nil {
				return err
			}
		}
		var matchErr error
		acted := false
		for _, targetRoot := range targets {
			targetCfg := cfg
			targetCfg.TargetRoot = targetRoot
			if err := unlinkItems(targetCfg, *opts, kind, names, *allFlag); err != nil {
				if len(targets) > 1 && strings.Contains(err.Error(), "no managed") {
					matchErr = err
					continue
				}
				return err
			}
			acted = true
		}
		if !acted && matchErr != nil {
			return matchErr
		}
		// P2 (M4): refresh the managed info/exclude block after removals,
		// covering the union of configured targets, this operation's targets,
		// and every target that actually has a lock file — without swallowing
		// refresh errors.
		if opts.ConfigPath == "" && !opts.DryRun {
			statePath, spErr := currentProjectConfigPath()
			if spErr != nil {
				return spErr
			}
			refresh := mergeTargetRoots(targets, sortedConfiguredTargets(statePath))
			// L1: a failing lock-directory scan is surfaced, not silently
			// swallowed — the refresh set would otherwise silently shrink.
			lockTargets, ltErr := projectLockTargetRoots(statePath)
			if ltErr != nil {
				return ltErr
			}
			refresh = mergeTargetRoots(refresh, lockTargets)
			projectRoot, prErr := os.Getwd()
			if prErr != nil {
				return prErr
			}
			return syncProjectGitExclude(projectRoot, refresh, gitExcludeOverrideForStatePath(statePath, opts.GitExcludeOverride), globalGitExcludeEnabled(), false, opts.GitExcludeOverride)
		}
		return nil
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
		// High-3: one unified pre-lock pass over EVERY affected target — the
		// ~/.agstow tree/lock-path preflight plus, per target, the link
		// target paths this unlink will delete (the target's lock entries
		// matching the kind/selector). Nothing is deleted (and no .state.lock
		// is created) until all targets pass. allowMissingSource mirrors the
		// unlink contract (unlinks may run without a configured source root).
		if err := preflightExternalConfigForAllTargets(*opts, true, func(targetRoot string) ([]string, error) {
			preLock, err := readLock(targetRoot)
			if err != nil {
				// A fresh target has no lock file yet; nothing to delete there.
				if errors.Is(err, os.ErrNotExist) {
					return nil, nil
				}
				return nil, err
			}
			preCandidates, _, err := selectLockEntries(preLock, kind, names, *allFlag)
			if err != nil {
				return nil, err
			}
			if len(preCandidates) == 0 {
				return nil, nil
			}
			targets := make([]string, 0, len(preCandidates))
			for _, e := range preCandidates {
				targets = append(targets, e.Target)
			}
			return targets, nil
		}); err != nil {
			return err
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
	// Low-3: resolve the explicit --agent/--target selection BEFORE the
	// external --config preflight, exactly like apply/link/unlink/import, so
	// the preflight fan-out sees the CLI-selected target set — including the
	// same pre-lock alias guard those commands run.
	if _, err := opts.resolveCommandTargets(); err != nil {
		return err
	}
	if opts.ConfigPath != "" {
		// High-4: preflightExternalConfigBeforeLock runs FIRST so an external
		// --config aliasing ~/.agstow/ (e.g. .state.lock) is rejected with the
		// unified "must not alias" error before any JSON parse. status is
		// strictly read-only and must never call resolveConfiguredLinks (which
		// requires sourceRoot/sources to exist); it only checks lock files and
		// existing lock entry targets.
		if err := preflightExternalConfigBeforeLock(*opts, true); err != nil {
			return err
		}
		if err := ensureOverlayItemsOutsideConfigTargets(*opts, func(targetRoot string) ([]string, error) {
			lock, lockErr := readLock(targetRoot)
			if lockErr != nil {
				if errors.Is(lockErr, os.ErrNotExist) {
					return nil, nil
				}
				return nil, lockErr
			}
			paths := make([]string, 0, len(lock.Entries))
			for _, e := range lock.Entries {
				if strings.TrimSpace(e.Target) != "" {
					paths = append(paths, e.Target)
				}
			}
			return paths, nil
		}); err != nil {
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
	// status is read-only: when no target was selected explicitly, show
	// every configured/locked target of the project instead of only the
	// effective single target.
	targetRoots, err := statusTargetRoots(*opts, cfg)
	if err != nil {
		return err
	}
	for i, targetRoot := range targetRoots {
		lock, err := readLock(targetRoot)
		if err != nil {
			return err
		}
		if i > 0 {
			fmt.Println()
		}
		if len(targetRoots) > 1 {
			fmt.Printf("target %s:\n", displayUserPath(targetRoot))
		}
		if err := printLockEntries(lock, targetRoot); err != nil {
			return err
		}
	}
	return nil
}

// statusTargetRoots chooses the targets status reports on: an explicit
// --agent/--target wins, otherwise every configured/locked target of the
// project is listed; external --config keeps the legacy single-target view.
func statusTargetRoots(opts Options, cfg Config) ([]string, error) {
	explicit, err := opts.resolveCommandTargets()
	if err != nil {
		return nil, err
	}
	// H4: an explicit --agent/--target selection must be reported exactly,
	// never collapsed back to the first/effective single target.
	if len(explicit) > 0 {
		return mergeTargetRoots(explicit), nil
	}
	if opts.ConfigPath != "" {
		return []string{cfg.TargetRoot}, nil
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return nil, err
	}
	if configured := sortedConfiguredTargets(statePath); len(configured) > 0 {
		return configured, nil
	}
	// M3: unregistered projects follow the global defaultTargets just like
	// link/apply do, instead of silently reporting the effective single
	// target root.
	if defaults, err := defaultTargetSelection(); err == nil && len(defaults) > 0 {
		return defaults, nil
	}
	return []string{cfg.TargetRoot}, nil
}

func printLockEntries(lock Lock, targetRoot string) error {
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
		state := inspectLockEntryStatus(targetRoot, e)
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
	var agents stringSliceFlag
	fs.Var(&agents, "agent", "target agent(s), repeatable or comma-separated: claude, agents, codex, cursor, gemini, copilot")
	opts.agentFlag = &agents
	gitExclude := fs.Bool("git-exclude", false, "manage linked targets via <gitdir>/info/exclude")
	noGitExclude := fs.Bool("no-git-exclude", false, "disable info/exclude management for this run")
	opts.gitExcludeInclude = gitExclude
	opts.gitExcludeOmit = noGitExclude
	return opts
}

// resolveGitExcludeOverride validates the --git-exclude/--no-git-exclude
// pair captured by newCommonOptions and returns the tri-state override.
func (o *Options) resolveGitExcludeOverride() (*bool, error) {
	return parseGitExcludeFlags(*o.gitExcludeInclude, *o.gitExcludeOmit)
}

// resolveCommandTargets expands the explicit --agent/--target selection
// (empty result means "not specified").
func (o *Options) resolveCommandTargets() ([]string, error) {
	var rawAgents []string
	if o.agentFlag != nil {
		rawAgents = o.agentFlag.values
	}
	o.Agents = rawAgents
	cliTargets, err := expandAgentFlag(rawAgents)
	if err != nil {
		return nil, err
	}
	o.TargetRoots = cliTargets
	if o.TargetRoot != "" {
		cleaned := filepath.Clean(expandVars(o.TargetRoot))
		if cleaned == "." {
			cleaned = defaultTargetRoot
		}
		cliTargets = mergeTargetRoots(cliTargets, []string{cleaned})
	}
	o.TargetRoots = cliTargets
	return cliTargets, nil
}

// defaultTargetSelection reports the fallback target roots for a command
// that got no explicit --agent/--target: the global defaultTargets, then the
// global targetRoot, then .claude. Project-registered targets always win
// and are resolved by the callers (H4).
func defaultTargetSelection() ([]string, error) {
	defaults, globalTarget, err := readGlobalDefaultTargets()
	if err != nil {
		return nil, err
	}
	if len(defaults) > 0 {
		return defaults, nil
	}
	if globalTarget != "" {
		cleaned := filepath.Clean(expandVars(globalTarget))
		if cleaned == "." || cleaned == "" {
			cleaned = defaultTargetRoot
		}
		return []string{cleaned}, nil
	}
	return nil, nil
}

// readExternalOverlay reads an external --config file, applies single-pass
// environment variable expansion, and returns the parsed Config, normalized
// projectViewState (with expanded target roots), and whether it is a v2 config.
func readExternalOverlay(path string) (Config, projectViewState, bool, error) {
	expandedPath := strings.TrimSpace(expandVars(path))
	ext, ok, err := readConfigIfExists(expandedPath)
	if err != nil {
		return Config{}, projectViewState{}, false, err
	}
	if !ok {
		return Config{}, projectViewState{}, false, fmt.Errorf("config not found: %s", expandedPath)
	}
	if ext.SourceRoot != "" {
		ext.SourceRoot = strings.TrimSpace(expandVars(ext.SourceRoot))
	}
	if ext.TargetRoot != "" {
		ext.TargetRoot = strings.TrimSpace(expandVars(ext.TargetRoot))
	}
	if len(ext.TargetRoots) > 0 {
		expandedTargets := make([]string, 0, len(ext.TargetRoots))
		for _, t := range ext.TargetRoots {
			expandedTargets = append(expandedTargets, strings.TrimSpace(expandVars(t)))
		}
		ext.TargetRoots = expandedTargets
	}
	view, viewErr := readProjectConfigView(expandedPath)
	isV2 := false
	if viewErr == nil && view.SchemaVersion >= schemaVersion2 {
		isV2 = true
		for i := range view.Targets {
			tr := filepath.Clean(strings.TrimSpace(expandVars(view.Targets[i].TargetRoot)))
			if tr == "." || tr == "" {
				tr = defaultTargetRoot
			}
			view.Targets[i].TargetRoot = tr
		}
		sortTargetsStable(view.Targets)
	}
	return ext, view, isV2, nil
}

// resolveOverlayTargetConfig builds the effective Config for ONE targetRoot
// using the unified 4-layer merge model shared by apply, apply --prune,
// doctor --config, and loadEffectiveConfig:
//
//  1. Global baseline (~/.agstow/agstow.json: SourceRoot, ForeignSkills, Proxy, GitExclude).
//  2. Registered project metadata (ProjectRoot, SourceRoot, Proxy, non-nil GitExclude)
//     plus THIS targetRoot's persisted declarations via readProjectConfigView
//     (v1 or v2, no schemaVersion >= 2 gate). If targetRoot is not registered
//     in the project view, its persisted Links and SkillGroups remain empty.
//  3. External --config (after single-pass env expansion):
//     - v1: overlays SourceRoot, Proxy, ForeignSkills, non-nil GitExclude, and
//     the full external Links (all kinds, including skills) + SkillGroups via
//     mergeConfig (same kind overrides, other kinds preserved).
//     - v2: overlays SourceRoot, Proxy, ForeignSkills, non-nil GitExclude, and
//     ONLY configForViewTarget(extView, targetRoot)'s Links + SkillGroups via
//     mergeConfig.
//  4. Explicit CLI overrides (opts.SourceRoot, targetRoot, opts.GitExcludeOverride).
func resolveOverlayTargetConfig(opts Options, statePath, targetRoot string) (Config, error) {
	// Layer 1: global baseline.
	cfg, err := globalBaselineConfig()
	if err != nil {
		return Config{}, err
	}

	// Layer 2: registered project metadata + matching target's persisted declarations.
	if strings.TrimSpace(statePath) != "" {
		stateCfg, ok, stateErr := readConfigIfExists(statePath)
		if stateErr != nil {
			return Config{}, stateErr
		}
		if ok {
			cfg = mergeConfig(cfg, Config{
				SourceRoot: stateCfg.SourceRoot,
				Proxy:      stateCfg.Proxy,
				GitExclude: stateCfg.GitExclude,
			})
			cfg.ProjectRoot = stateCfg.ProjectRoot
			if view, viewErr := readProjectConfigView(statePath); viewErr == nil {
				if vt, vtOK := configForViewTarget(view, targetRoot); vtOK {
					cfg = mergeConfig(cfg, Config{
						Links:       vt.Links,
						SkillGroups: vt.SkillGroups,
					})
				}
			}
		}
	}

	// Layer 3: external --config overlay (single-pass env expansion).
	if strings.TrimSpace(opts.ConfigPath) != "" {
		ext, extView, isV2, err := readExternalOverlay(opts.ConfigPath)
		if err != nil {
			return Config{}, err
		}
		extLayer := Config{
			SourceRoot: ext.SourceRoot,
			Proxy:      ext.Proxy,
			GitExclude: ext.GitExclude,
		}
		if isV2 {
			if vt, ok := configForViewTarget(extView, targetRoot); ok {
				extLayer.Links = vt.Links
				extLayer.SkillGroups = vt.SkillGroups
			}
		} else {
			extLayer.Links = ext.Links
			extLayer.SkillGroups = ext.SkillGroups
		}
		cfg = mergeConfig(cfg, extLayer)
		if len(ext.ForeignSkills) > 0 {
			cfg.ForeignSkills = append([]ForeignSkillRepository(nil), ext.ForeignSkills...)
		}
	}

	// Layer 4: explicit CLI overrides.
	if strings.TrimSpace(opts.SourceRoot) != "" {
		cfg.SourceRoot = strings.TrimSpace(expandVars(opts.SourceRoot))
	}
	if opts.GitExcludeOverride != nil {
		v := *opts.GitExcludeOverride
		cfg.GitExclude = &v
	}
	cfg.TargetRoot = filepath.Clean(strings.TrimSpace(expandVars(targetRoot)))
	if cfg.TargetRoot == "." || cfg.TargetRoot == "" {
		cfg.TargetRoot = defaultTargetRoot
	}
	cfg.SourceRoot = strings.TrimSpace(cfg.SourceRoot)
	if cfg.SourceRoot != "" {
		if cfg.SourceRoot, err = absoluteCleanPath(cfg.SourceRoot); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

func loadEffectiveConfig(opts Options) (Config, error) {
	if strings.TrimSpace(opts.ConfigPath) != "" {
		ext, extView, isV2, err := readExternalOverlay(opts.ConfigPath)
		if err != nil {
			return Config{}, err
		}
		globalBase, err := globalBaselineConfig()
		if err != nil {
			return Config{}, err
		}
		projectPath, err := currentProjectConfigPath()
		if err != nil {
			return Config{}, err
		}

		// Determine effective target & targetRoots:
		// CLI explicit selection > external overlay target(s) > global default target.
		cliTargetRoots := mergeTargetRoots(opts.TargetRoots)
		cliTarget := strings.TrimSpace(expandVars(opts.TargetRoot))
		hasCLITargets := len(cliTargetRoots) > 0 || cliTarget != ""

		var effectiveTarget string
		var targetRoots []string
		switch {
		case hasCLITargets:
			targetRoots = cliTargetRoots
			if cliTarget != "" {
				effectiveTarget = cliTarget
				if !stringSliceContains(targetRoots, cliTarget) {
					targetRoots = mergeTargetRoots(targetRoots, []string{cliTarget})
				}
			} else if len(targetRoots) > 0 {
				effectiveTarget = targetRoots[0]
			}
		case isV2:
			targetRoots = viewTargetsSorted(extView)
			if len(targetRoots) > 0 {
				effectiveTarget = targetRoots[0]
			} else {
				effectiveTarget = globalBase.TargetRoot
			}
		default:
			if ext.TargetRoot != "" {
				effectiveTarget = ext.TargetRoot
			} else {
				effectiveTarget = globalBase.TargetRoot
			}
		}
		if effectiveTarget == "" || filepath.Clean(effectiveTarget) == "." {
			effectiveTarget = defaultTargetRoot
		}

		cfg, err := resolveOverlayTargetConfig(opts, projectPath, effectiveTarget)
		if err != nil {
			return Config{}, err
		}
		if len(targetRoots) > 0 {
			cfg.TargetRoots = targetRoots
		} else if cfg.TargetRoot != defaultTargetRoot {
			cfg.TargetRoots = []string{cfg.TargetRoot}
		}
		return cfg, nil
	}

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
		cfg.ProjectRoot = c.ProjectRoot
		if len(cfg.TargetRoots) == 0 && cfg.TargetRoot != defaultTargetRoot {
			cfg.TargetRoots = []string{cfg.TargetRoot}
		}
	}
	// P2: the v2 project state view (targets map) owns per-target
	// declarations. Mirror the registered target keys into TargetRoots and
	// keep the effective single target on the first registered entry so
	// legacy single-target flows stay coherent.
	if view, viewErr := readProjectConfigView(projectPath); viewErr == nil && view.SchemaVersion >= 2 {
		keys := viewTargetsSorted(view)
		if len(keys) > 0 {
			cfg.TargetRoots = keys
			if len(opts.TargetRoot) == 0 && len(opts.Agents) == 0 {
				cfg.TargetRoot = keys[0]
			}
		}
	}

	if opts.SourceRoot != "" {
		cfg.SourceRoot = strings.TrimSpace(expandVars(opts.SourceRoot))
	}
	if opts.GitExcludeOverride != nil {
		v := *opts.GitExcludeOverride
		cfg.GitExclude = &v
	}
	// H2a: the CLI --target is the last (highest-priority) effective-target
	// layer; keep the derived TargetRoots in lockstep with it.
	if opts.TargetRoot != "" {
		cfg.TargetRoot = strings.TrimSpace(expandVars(opts.TargetRoot))
		if !stringSliceContains(cfg.TargetRoots, cfg.TargetRoot) {
			cfg.TargetRoots = mergeTargetRoots(cfg.TargetRoots, []string{cfg.TargetRoot})
		}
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
	if len(cfg.TargetRoots) == 0 && cfg.TargetRoot != defaultTargetRoot {
		cfg.TargetRoots = []string{cfg.TargetRoot}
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

// reattachPersistedOwnership copies OwnerGroups from the current lock onto
// overlay-resolved items whose target already carries that ownership and whose
// groups are all still part of the target's persisted subscription. Without
// this, an overlay re-link (items resolved from plain links carry no
// OwnerGroups) would silently demote subscribed links during the
// ownershipRefreshKeepDirect lock write in applyTargetRoot.
func reattachPersistedOwnership(items []LinkItem, targetRoot string, persistedGroups []string) {
	if len(persistedGroups) == 0 {
		return
	}
	lock, err := readLock(targetRoot)
	if err != nil {
		return
	}
	for i := range items {
		if len(items[i].OwnerGroups) > 0 {
			continue
		}
		prev := lock.entryForTarget(items[i].Target)
		if prev == nil || len(prev.OwnerGroups) == 0 {
			continue
		}
		owned := true
		for _, g := range prev.OwnerGroups {
			if !stringSliceContains(persistedGroups, g) {
				owned = false
				break
			}
		}
		if owned {
			items[i].OwnerGroups = append([]string(nil), prev.OwnerGroups...)
			items[i].DirectOwner = false
		}
	}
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

// pathsAliasOrContain reports whether two canonical paths are equal or either
// resides inside the other (bidirectional containment).
func pathsAliasOrContain(a, b string) bool {
	return sameCleanPath(a, b) || pathWithin(b, a) || pathWithin(a, b)
}

func preflightExternalConfigBeforeLock(opts Options, allowMissingSource bool) error {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	// Guard ~/.agstow/ (including .state.lock, global config, project state,
	// and default target lock) BEFORE any attempt to read or parse --config.
	if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, defaultTargetRoot); err != nil {
		return err
	}
	if err := ensureExternalConfigOutsideEveryTarget(opts); err != nil {
		return err
	}
	// H5: expand EVERY target the command can touch — explicit --agent/--target
	// selections, or the overlay's / project's targets — and preflight each
	// one's lock path BEFORE any write.
	allTargets, err := preflightAffectedTargetRoots(opts)
	if err != nil {
		return err
	}
	for _, targetRoot := range allTargets {
		if err := ensureExternalConfigSafeForProjectOutputs(opts.ConfigPath, targetRoot); err != nil {
			return err
		}
	}
	readOpts := opts
	readOpts.DryRun = true
	if _, err := loadEffectiveConfig(readOpts); err != nil {
		if allowMissingSource && errors.Is(err, errSourceRootNotConfigured) {
			return nil
		}
		return err
	}
	return nil
}

// preflightAffectedTargetRoots returns the candidate target roots an external
// --config command can touch. When the command line explicitly selects targets
// via --agent/--target, ONLY that exact selection is returned.
func preflightAffectedTargetRoots(opts Options) ([]string, error) {
	targets := mergeTargetRoots(opts.TargetRoots)
	if _, err := opts.resolveCommandTargets(); err != nil {
		return nil, err
	}
	targets = mergeTargetRoots(targets, opts.TargetRoots)
	if opts.TargetRoot != "" {
		cleaned := filepath.Clean(expandVars(opts.TargetRoot))
		if cleaned == "." || cleaned == "" {
			cleaned = defaultTargetRoot
		}
		targets = mergeTargetRoots(targets, []string{cleaned})
	}
	// Medium-2: when --agent/--target is explicitly specified on the command
	// line, strictly return ONLY the explicitly selected targets — never pull
	// in unselected v1Decl or other configured targets.
	if len(targets) > 0 {
		return targets, nil
	}
	if strings.TrimSpace(opts.ConfigPath) != "" {
		preflightOpts := opts
		preflightOpts.DryRun = true
		if extCfg, extErr := loadEffectiveConfig(preflightOpts); extErr == nil {
			if len(extCfg.TargetRoots) > 0 {
				targets = mergeTargetRoots(targets, extCfg.TargetRoots)
			}
			if extCfg.TargetRoot != "" && filepath.Clean(extCfg.TargetRoot) != "." {
				targets = mergeTargetRoots(targets, []string{extCfg.TargetRoot})
			}
			if len(targets) > 0 {
				return targets, nil
			}
		}
	}
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return nil, err
	}
	if configured := sortedConfiguredTargets(statePath); len(configured) > 0 {
		targets = mergeTargetRoots(targets, configured)
	}
	if len(targets) == 0 {
		targets = []string{defaultTargetRoot}
	}
	return targets, nil
}

var (
	evalSymlinksRuntime        = filepath.EvalSymlinks
	canonicalTargetRootRuntime = canonicalTargetRootPath
)

// ensureExternalConfigOutsideEveryTarget rejects an external --config that
// aliases or resides inside ANY affected project target directory (or vice
// versa), checking both canonical link paths and symlink-resolved real paths
// bidirectionally.
func ensureExternalConfigOutsideEveryTarget(opts Options) error {
	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath == "" {
		return nil
	}
	explicitPath := expandVars(configPath)
	canonConfig, err := canonicalLinkPath(explicitPath)
	if err != nil {
		return nil
	}
	traversed, _ := collectTraversedConfigPaths(configPath)
	var canonReal string
	hasCanonReal := false
	if realConfig, realErr := filepath.EvalSymlinks(explicitPath); realErr == nil {
		if cr, crErr := canonicalLinkPath(realConfig); crErr == nil {
			canonReal = cr
			hasCanonReal = true
		}
	}
	targets, err := preflightAffectedTargetRoots(opts)
	if err != nil {
		return err
	}
	for _, targetRoot := range targets {
		canonTarget, canonErr := canonicalLinkPath(targetRoot)
		if canonErr != nil {
			continue
		}
		if pathsAliasOrContain(canonConfig, canonTarget) {
			return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, targetRoot)
		}
		if hasCanonReal && pathsAliasOrContain(canonReal, canonTarget) {
			return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, targetRoot)
		}
		lastIdx := len(traversed) - 1
		for tpIdx, tp := range traversed {
			if !tp.hasCanon {
				continue
			}
			if sameCleanPath(tp.canonLink, canonTarget) ||
				pathWithin(canonTarget, tp.canonLink) ||
				(tpIdx == lastIdx && pathWithin(tp.canonLink, canonTarget)) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, targetRoot)
			}
		}
		if realTarget, rtErr := filepath.EvalSymlinks(targetRoot); rtErr == nil {
			if canonRealTarget, crtErr := canonicalLinkPath(realTarget); crtErr == nil {
				if pathsAliasOrContain(canonConfig, canonRealTarget) || (hasCanonReal && pathsAliasOrContain(canonReal, canonRealTarget)) {
					return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, targetRoot)
				}
			}
		}
	}
	return nil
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
	canonConfig, canonConfigErr := canonicalLinkPath(explicitPath)
	var canonReal string
	hasCanonReal := false
	if realConfig, realErr := filepath.EvalSymlinks(explicitPath); realErr == nil {
		if cr, crErr := canonicalLinkPath(realConfig); crErr == nil {
			canonReal = cr
			hasCanonReal = true
		}
	}

	for _, target := range targets {
		if strings.TrimSpace(target) == "" {
			continue
		}
		canonTargetLink, tgtLinkErr := canonicalLinkPath(target)
		targetLstat, targetLstatErr := os.Lstat(target)

		if tgtLinkErr == nil {
			if canonConfigErr == nil && pathsAliasOrContain(canonConfig, canonTargetLink) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, target)
			}
			if hasCanonReal && pathsAliasOrContain(canonReal, canonTargetLink) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, target)
			}
		}

		// The config path ITSELF (final traversal component) is the only
		// candidate for the "target inside the config's own subtree" clause;
		// intermediate ANCESTOR components would otherwise reject everything
		// that merely shares a shallow ancestor (e.g. /tmp) with the target.
		lastIdx := len(traversed) - 1

		for tpIdx, tp := range traversed {
			if tp.hasCanon && tgtLinkErr == nil {
				if sameCleanPath(tp.canonLink, canonTargetLink) ||
					pathWithin(canonTargetLink, tp.canonLink) ||
					(tpIdx == lastIdx && pathWithin(tp.canonLink, canonTargetLink)) {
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

// configReachableWithinTarget reports whether the external config can be
// reached through a link target: its REAL location (every symbolic link
// resolved) lies at or below targetPath, or below a managed link of that
// target's subtree (a config file stored in a symlinked source subtree is
// reachable as <target>/skills/x/file).
func configReachableWithinTarget(configPath, targetPath string) bool {
	resolved, err := reachablePathVariants(targetPath)
	if err != nil {
		return false
	}
	configVariants := []string{configPath}
	if realConfig, realErr := evalSymlinksRuntime(configPath); realErr == nil {
		configVariants = append(configVariants, realConfig)
	}
	for _, configVariant := range configVariants {
		canonConfig, canonErr := realPathOf(configVariant)
		if canonErr != nil {
			continue
		}
		for _, candidate := range resolved {
			realCandidate, candErr := realPathOf(candidate)
			if candErr != nil {
				continue
			}
			// Aliasing: the config IS an affected path.
			if sameCleanPath(canonConfig, realCandidate) {
				return true
			}
			// Reachability through the link: the config itself (or an existing
			// ancestor of it) lives at or below the affected real location.
			if pathWithin(realCandidate, canonConfig) || pathWithin(realCandidate, filepath.Dir(canonConfig)) {
				return true
			}
		}
	}
	return false
}

// reachablePathVariants lists every real location an affected path can
// designate: its lexical form (relative to the current directory), its
// canonical form, and — for a path that is itself a symbolic link — the
// location its link points at. Canonical link paths deliberately keep the
// leaf component unresolved, so a config stored inside a symlinked source
// subtree is only reachable through the variant that follows the link.
func reachablePathVariants(path string) ([]string, error) {
	canonical, err := canonicalLinkPath(path)
	if err != nil {
		return nil, err
	}
	variants := []string{canonical}
	if abs, absErr := filepath.Abs(filepath.Clean(path)); absErr == nil && !sameCleanPath(abs, canonical) {
		variants = append(variants, abs)
	}
	if resolved, resolveErr := evalSymlinksRuntime(canonical); resolveErr == nil {
		if real, realErr := realPathOf(resolved); realErr == nil && !sameCleanPath(real, canonical) {
			variants = append(variants, real)
		}
	}
	if target, targetErr := evalSymlinksRuntime(path); targetErr == nil {
		if realTarget, realErr := realPathOf(target); realErr == nil && !sameCleanPath(realTarget, canonical) {
			variants = append(variants, realTarget)
		}
	}
	return variants, nil
}

// realPathOf canonicalizes a path that already has every symbolic link
// resolved.
func realPathOf(path string) (string, error) {
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	return canonicalTargetRootRuntime(abs)
}

// ensureOverlayItemsOutsideConfigTargets rejects the run when the external
// --config resolves to a path inside the target of ANY affected target root
// (the command's own lock path included): that overlay would be read back as
// management state of the very links it declares.
//
// affected is the per-target path view of the command body (nil for commands
// without a declaration model).
func ensureOverlayItemsOutsideConfigTargets(opts Options, affected func(targetRoot string) ([]string, error)) error {
	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath == "" {
		return nil
	}
	explicitPath := expandVars(configPath)
	canonConfig, err := canonicalLinkPath(explicitPath)
	if err != nil {
		return nil
	}
	var canonReal string
	hasCanonReal := false
	if realConfig, realErr := filepath.EvalSymlinks(explicitPath); realErr == nil {
		if cr, crErr := canonicalLinkPath(realConfig); crErr == nil {
			canonReal = cr
			hasCanonReal = true
		}
	}
	targets, err := preflightAffectedTargetRoots(opts)
	if err != nil {
		return err
	}
	for _, targetRoot := range targets {
		var rootPaths []string
		if affected != nil {
			paths, pathErr := affected(targetRoot)
			if pathErr != nil {
				return pathErr
			}
			rootPaths = paths
		}
		lockFile, lockErr := lockPath(targetRoot)
		if lockErr != nil {
			return lockErr
		}
		rootPaths = append(rootPaths, lockFile)
		for _, affectedPath := range rootPaths {
			canonAffected, canonErr := canonicalLinkPath(affectedPath)
			if canonErr != nil {
				continue
			}
			if pathsAliasOrContain(canonConfig, canonAffected) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, affectedPath)
			}
			if hasCanonReal && pathsAliasOrContain(canonReal, canonAffected) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, affectedPath)
			}
			if configReachableWithinTarget(explicitPath, canonAffected) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, affectedPath)
			}
		}
	}
	return nil
}

// preflightExternalConfigForAllTargets is the High-3 unified pre-lock
// guard shared by every write command (apply/link/unlink/import) in
// external --config mode. Before ANY project state is created or written:
//
//  1. the ~/.agstow/ tree + symlink/hardlink preflight runs for EVERY
//     affected target root (lock file paths included);
//  2. the full set of targets this command can touch is resolved
//     (--agent/--target, the external v2 config's own targets, configured
//     project targets, and the effective single target);
//  3. each target is preflighted read-only: its lock path against the
//     external config, and every link target path the command will
//     create/modify/delete (computed per target the same way the
//     post-lock body computes it — apply --prune unions existing lock
//     entries, unlink unions its lock candidates, link/import resolve
//     their command items).
//
// Only when every target passes do the callers proceed to
// withProjectStateLock. A mid-fan-out half-write (first target written,
// second rejected) must be impossible.
func preflightExternalConfigForAllTargets(opts Options, allowMissingSource bool, affected func(targetRoot string) ([]string, error)) error {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	if affected == nil {
		affected = func(string) ([]string, error) { return nil, nil }
	}
	// H3-1: the non-target-specific preflight (whole ~/.agstow tree plus
	// every affected target's lock path) runs first, read-only.
	if err := preflightExternalConfigBeforeLock(opts, allowMissingSource); err != nil {
		return err
	}
	// H3-2: resolve every target this command can touch.
	allTargets, err := preflightAffectedTargetRoots(opts)
	if err != nil {
		return err
	}
	// H3-3: per-target read-only affected-path preflight.
	for _, targetRoot := range allTargets {
		affectedPaths, err := affected(targetRoot)
		if err != nil {
			// A target that cannot yield its affected paths (e.g. corrupt
			// lock file) must still fail the command pre-lock.
			return err
		}
		if err := ensureExternalConfigNotAliasingTargets(opts.ConfigPath, affectedPaths); err != nil {
			return err
		}
	}
	return nil
}

// ensureExternalConfigNotAliasingAllTargets re-verifies the alias guard for
// the FINAL resolved items of every target right after the project state
// lock has been acquired and before the first target writes anything
// (High-3 step 5). The callback resolves the same per-target affected sets
// the post-lock body uses; a failing target (corrupt lock etc.) fails the
// command before any write.
func ensureExternalConfigNotAliasingAllTargets(opts Options, targets []string, affected func(targetRoot string) ([]string, error)) error {
	if strings.TrimSpace(opts.ConfigPath) == "" || affected == nil {
		return nil
	}
	var affectedPaths []string
	for _, targetRoot := range targets {
		paths, err := affected(targetRoot)
		if err != nil {
			return err
		}
		affectedPaths = append(affectedPaths, paths...)
	}
	return ensureExternalConfigNotAliasingTargets(opts.ConfigPath, affectedPaths)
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
	statePath, err := currentProjectConfigPath()
	if err != nil {
		return err
	}
	// P2: v2 projects bind declarations per target; mixing targets is the
	// intended workflow, so only v1 legacy state keeps the single-target
	// invariant.
	if view, viewErr := readProjectConfigView(statePath); viewErr == nil && view.SchemaVersion >= schemaVersion2 {
		return nil
	}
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

// globalBaselineConfig returns the global-level baseline (SourceRoot,
// ForeignSkills, Proxy, GitExclude, DefaultTargets, TargetRoot) without any
// project overlay. Multi-target writers start from this baseline and then
// overlay exactly one target's persisted view, so sibling targets never
// bleed into each other.
func globalBaselineConfig() (Config, error) {
	cfg := Config{TargetRoot: defaultTargetRoot}
	path, err := globalConfigPath()
	if err != nil {
		return cfg, err
	}
	c, ok, err := readConfigIfExists(path)
	if err != nil {
		return cfg, err
	}
	if ok {
		cfg = mergeConfig(cfg, c)
		cfg.ForeignSkills = append([]ForeignSkillRepository(nil), c.ForeignSkills...)
	}
	if cfg.SourceRoot != "" {
		if cfg.SourceRoot, err = absoluteCleanPath(cfg.SourceRoot); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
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
	// P2: schemaVersion >= 2 project records carry per-target declarations in
	// the targets map; project the first (lowest) target's links and skill
	// groups into the legacy top-level fields so v1-era readers (tests and
	// single-target code paths) observe the same values. A view error on a
	// genuine v2 record is fatal: silently pretending the file were empty
	// would let writers clobber valid multi-target state.
	var probe struct {
		SchemaVersion *int `json:"schemaVersion"`
	}
	var probeTargets struct {
		Targets map[string]json.RawMessage `json:"targets"`
	}
	if err := json.Unmarshal(data, &probeTargets); err != nil {
		// L2: a non-object "targets" field (e.g. an array or a string) must
		// be reported, not silently treated as an empty v1 config.
		var probeNonObject struct {
			Targets json.RawMessage `json:"targets"`
		}
		if json.Unmarshal(data, &probeNonObject) == nil && len(probeNonObject.Targets) > 0 {
			trimmed := strings.TrimSpace(string(probeNonObject.Targets))
			if trimmed != "" && trimmed != "null" && !strings.HasPrefix(trimmed, "{") {
				return Config{}, true, fmt.Errorf("invalid config %s: targets must be an object", path)
			}
		}
	}
	hasTargets := len(probeTargets.Targets) > 0
	if json.Unmarshal(data, &probe) == nil && probe.SchemaVersion != nil && *probe.SchemaVersion >= 2 || hasTargets {
		view, viewErr := readProjectConfigView(path)
		if viewErr != nil {
			return Config{}, true, viewErr
		}
		if len(view.Targets) > 0 {
			first := view.Targets[0]
			cfg.TargetRoot = first.TargetRoot
			// C2: expose every configured target so multi-target readers
			// (exclude collection, doctor, multi-target writers) see the full
			// picture, not just the first target's projection.
			cfg.TargetRoots = viewTargetsSorted(view)
			if len(first.SkillGroups) > 0 {
				cfg.SkillGroups = append([]string(nil), first.SkillGroups...)
			}
			if len(first.Links) > 0 {
				links := make(map[string][]string, len(first.Links))
				for kind, sels := range first.Links {
					links[kind] = append([]string(nil), sels...)
				}
				cfg.Links = links
			} else {
				cfg.Links = nil
			}
		}
	}
	return cfg, true, nil
}

func mergeConfig(base, override Config) Config {
	if override.SkillGroups != nil {
		base.SkillGroups = append([]string{}, override.SkillGroups...)
	}
	if len(override.DefaultTargets) > 0 {
		base.DefaultTargets = append([]string{}, override.DefaultTargets...)
	}
	// H2b: carry the configured target set across merges; dropping it here
	// is what previously stranded multi-target external configs on the
	// first-target projection.
	if len(override.TargetRoots) > 0 {
		base.TargetRoots = append([]string{}, override.TargetRoots...)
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
	if override.GitExclude != nil {
		v := *override.GitExclude
		base.GitExclude = &v
	}
	if len(override.Links) > 0 {
		merged := make(map[string][]string, len(base.Links)+len(override.Links))
		for kind, args := range base.Links {
			merged[kind] = append([]string(nil), args...)
		}
		for kind, args := range override.Links {
			if len(args) > 0 {
				merged[kind] = append([]string(nil), args...)
			}
		}
		base.Links = merged
	}
	return base
}

func mergeProjectConfigLinks(path string, links map[string][]string, sourceRoot, targetRoot string) error {
	// A missing state file starts a fresh v2 project record (first link in a
	// project must persist, not fail).
	view, err := readProjectConfigViewOrNew(path)
	if err != nil {
		return err
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	view.ProjectRoot, err = canonicalAbsolutePath(root)
	if err != nil {
		return err
	}
	if sourceRoot != "" {
		view.SourceRoot = sourceRoot
	}
	if targetRoot == "" {
		targetRoot = defaultTargetRoot
	}
	view.SchemaVersion = schemaVersion2
	target := viewTarget(view, targetRoot)
	if target == nil {
		view.Targets = append(view.Targets, targetState{TargetRoot: filepath.Clean(targetRoot)})
		sortTargetsStable(view.Targets)
		target = viewTarget(view, targetRoot)
	}
	if target.Links == nil {
		target.Links = map[string][]string{}
	}
	var kinds []string
	for kind := range links {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		target.Links[kind] = appendUnique(target.Links[kind], links[kind]...)
	}
	return writeProjectConfigView(path, view)
}

func writeConfigFile(path string, cfg Config) error {
	rec := projectConfigRecord{
		ProjectRoot: cfg.ProjectRoot,
		SkillGroups: cfg.SkillGroups,
		SourceRoot:  cfg.SourceRoot,
		TargetRoot:  cfg.TargetRoot,
		Proxy:       cfg.Proxy,
		Links:       cfg.Links,
		GitExclude:  cfg.GitExclude,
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
		ProjectRoot:    cfg.ProjectRoot,
		SkillGroups:    cfg.SkillGroups,
		SourceRoot:     cfg.SourceRoot,
		TargetRoot:     cfg.TargetRoot,
		Proxy:          cfg.Proxy,
		Links:          cfg.Links,
		ForeignSkills:  foreign,
		DefaultTargets: cfg.DefaultTargets,
		GitExclude:     cfg.GitExclude,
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
	// P2: for schemaVersion >= 2 project records, scope declarations and the
	// persisted resolution config to exactly the target being unlinked so
	// multi-target projects isolate their per-target state.
	if view, viewErr := readProjectConfigView(statePath); viewErr == nil && view.SchemaVersion >= 2 {
		if targetCfg, found := configForViewTarget(view, cfg.TargetRoot); found {
			managed = targetCfg
			persistedCfg.TargetRoot = cfg.TargetRoot
			persistedCfg.SkillGroups = append([]string(nil), targetCfg.SkillGroups...)
		}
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
		// writeManagedTargetState scopes the update to this target inside the
		// v2 project record and transparently migrates v1 records on write.
		if err := writeManagedTargetState(statePath, plannedManaged); err != nil {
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
		store, err := readSkillGroupStore()
		if err != nil {
			return err
		}
		addGroupTargets := func(resolveCfg Config, groupName string) error {
			items, err := resolveGroupItemsStore(resolveCfg, store, groupName)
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

type stringSliceFlag struct {
	values []string
}

func (s *stringSliceFlag) String() string {
	return strings.Join(s.values, ",")
}

func (s *stringSliceFlag) Set(value string) error {
	s.values = append(s.values, value)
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

// projectLockTargetRoots returns the target roots of every lock file under
// the project's locks/ directory (M4: git-exclude refreshes must also cover
// targets that only exist as lock residue). Read errors surface as errors,
// never as a silently empty set.
func projectLockTargetRoots(statePath string) ([]string, error) {
	stateDir := filepath.Dir(statePath)
	locksDir := filepath.Join(stateDir, projectLocksDir)
	entries, err := os.ReadDir(locksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	projectRoot := ""
	if cfg, ok, cfgErr := readConfigIfExists(statePath); cfgErr == nil && ok {
		projectRoot = cfg.ProjectRoot
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lock.json") {
			continue
		}
		lock, ok, readErr := readLockFileIfExists(filepath.Join(locksDir, e.Name()))
		if readErr != nil {
			return nil, readErr
		}
		if !ok || strings.TrimSpace(lock.TargetRoot) == "" {
			continue
		}
		root := lock.TargetRoot
		if projectRoot != "" && !filepath.IsAbs(root) {
			root = filepath.Join(projectRoot, root)
		}
		out = append(out, root)
	}
	return out, nil
}
