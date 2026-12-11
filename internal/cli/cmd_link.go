package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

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
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return cmdApplyWithContext(ctx, args)
}

func cmdApplyWithContext(ctx AppContext, args []string) error {
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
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
	if err := preflightExternalConfigBeforeLockForContext(ctx, *opts, false); err != nil {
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
		return preflightExternalConfigForAllTargetsForContext(ctx, *opts, false, func(targetRoot string) ([]string, error) {
			if opts.ConfigPath == "" {
				return nil, nil
			}
			return overlayPerTargetApplyPathsForContext(ctx, *opts, preCfg, targetRoot, *allFlag)
		})
	}
	if !opts.DryRun && opts.ConfigPath == "" {
		readOpts := *opts
		readOpts.DryRun = true
		preCfg, err := loadEffectiveConfigForContext(ctx, readOpts)
		if err != nil {
			return err
		}
		hasConfigured := !isEmptyLinks(preCfg.Links) || len(preCfg.SkillGroups) > 0
		statePath, err := ctx.projectConfigPath()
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
		preCfg, err := loadEffectiveConfigForContext(ctx, readOpts)
		if err != nil {
			return err
		}
		preTargets, err := applyTargetRootsForContext(ctx, *opts, preCfg, explicitTargets)
		if err != nil {
			return err
		}
		statePath, err := ctx.projectConfigPath()
		if err != nil {
			return err
		}
		hasConfigured := false
		for _, targetRoot := range preTargets {
			tcfg, tErr := resolveOverlayTargetConfigForContext(ctx, readOpts, statePath, targetRoot)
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
		guardErr := ensureOverlayItemsOutsideConfigTargetsForContext(ctx, *opts, func(targetRoot string) ([]string, error) {
			return overlayPerTargetApplyPathsForContext(ctx, *opts, preCfg, targetRoot, *allFlag)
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
		cfg, err := loadEffectiveConfigForContext(ctx, readOpts)
		if err != nil {
			return err
		}
		if opts.ConfigPath == "" {
			if err := ensureProjectTargetCompatible(ctx, cfg.TargetRoot); err != nil {
				// P2: native multi-target apply is allowed to address any
				// target already registered in the project state view; the
				// compatibility check only guards single-target drift.
				statePath, stateErr := ctx.projectConfigPath()
				if stateErr != nil {
					return stateErr
				}
				view, viewErr := readProjectConfigView(statePath)
				if viewErr != nil {
					return err
				}
				if !viewTargetCompatibleForProject(view, ctx.ProjectRoot, explicitTargets, cfg.TargetRoot) {
					return err
				}
			}
		}
		if *allFlag && projectHasAnyConfiguredDeclarationsForContext(ctx, cfg) {
			return fmt.Errorf("cannot use --all when links or skillGroups are already configured for this project")
		}
		targetRoots, err := applyTargetRootsForContext(ctx, *opts, cfg, explicitTargets)
		if err != nil {
			return err
		}
		if opts.ConfigPath != "" {
			for _, targetRoot := range targetRoots {
				if err := ensureExternalConfigSafeForProjectOutputsForContext(ctx, opts.ConfigPath, targetRoot); err != nil {
					return err
				}
			}
		}
		// High-3 step 5: with the lock held, re-verify the alias guard against
		// every target's FINAL resolved items before the first target writes
		// anything.
		if err := ensureExternalConfigNotAliasingAllTargets(*opts, targetRoots, func(targetRoot string) ([]string, error) {
			paths, err := overlayPerTargetApplyPathsForContext(ctx, *opts, cfg, targetRoot, *allFlag)
			if err != nil {
				return nil, err
			}
			return paths, nil
		}); err != nil {
			return err
		}
		for _, targetRoot := range targetRoots {
			if err := applyTargetRootWithContext(ctx, *opts, cfg, targetRoot, *allFlag); err != nil {
				return err
			}
		}
		return applyGitExcludeAfterForContext(ctx, *opts, targetRoots)
	}

	if opts.DryRun {
		return run()
	}
	return withProjectStateLockForHome(ctx.HomeDir, ctx.ProjectRoot, run)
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

// applyTargetRootsForContext computes the target roots a single apply invocation
// covers. Explicit --agent/--target win; otherwise all configured targets
// of the project (v2) or the effective single target are used. Bare apply
// on an unconfigured project errors before any write (handled by callers).
func applyTargetRootsForContext(ctx AppContext, opts Options, cfg Config, explicitTargets []string) ([]string, error) {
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
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return nil, err
	}
	if configured := sortedConfiguredTargets(statePath); len(configured) > 0 {
		return configured, nil
	}
	// H4: a fresh project (no registered targets) honors the global
	// defaultTargets/targetRoot before falling back to .claude.
	if defaults, defaultsErr := defaultTargetSelectionAt(ctx.globalConfigPath()); defaultsErr != nil {
		return nil, defaultsErr
	} else if len(defaults) > 0 {
		return defaults, nil
	}
	return []string{cfg.TargetRoot}, nil
}

// projectHasAnyConfiguredDeclarationsForContext reports whether the project state
// view (or the effective config) carries any declarations for any target.
func projectHasAnyConfiguredDeclarationsForContext(ctx AppContext, cfg Config) bool {
	if !isEmptyLinks(cfg.Links) || len(cfg.SkillGroups) > 0 {
		return true
	}
	statePath, err := ctx.projectConfigPath()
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

// applyGitExcludeAfterForContext refreshes the managed info/exclude block after a
// successful (or dry-run-verified) apply. Dry runs never touch the file.
func applyGitExcludeAfterForContext(ctx AppContext, opts Options, targetRoots []string) error {
	if len(targetRoots) == 0 {
		return nil
	}
	// M4: unified --config policy — external overlay runs never touch
	// info/exclude (same contract as linkGitExcludeAfter).
	if opts.ConfigPath != "" {
		return nil
	}
	globalEnabled := globalGitExcludeEnabledAt(ctx.globalConfigPath())
	override := opts.GitExcludeOverride
	if override != nil {
		globalEnabled = *override
	}
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return err
	}
	var projectOverride *bool
	if cfg, ok, err := readConfigIfExists(statePath); err == nil && ok {
		projectOverride = cfg.GitExclude
	}
	return syncProjectGitExcludeForHome(ctx.HomeDir, ctx.ProjectRoot, targetRoots, projectOverride, globalEnabled, opts.DryRun, opts.GitExcludeOverride)
}

func persistedSubscriptionForTargetInProject(statePath, projectRoot, targetRoot string) []string {
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return nil
	}
	if t := viewTargetForProject(view, projectRoot, targetRoot); t != nil {
		return append([]string(nil), t.SkillGroups...)
	}
	return nil
}

func applyTargetRootWithContext(ctx AppContext, opts Options, cfg Config, targetRoot string, allFlag bool) error {
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	if err := validateTargetRootBoundaryForProject(ctx.ProjectRoot, targetRoot); err != nil {
		return err
	}
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return err
	}
	execTargetRoot := ctx.resolveTargetRoot(targetRoot)
	var targetCfg Config
	if opts.ConfigPath != "" {
		// Unified 4-layer per-target external overlay merge: global baseline ->
		// registered project metadata + THIS targetRoot's persisted view ->
		// external overlay (v1 full or v2 matching target) -> CLI overrides.
		targetCfg, err = resolveOverlayTargetConfigForContext(ctx, opts, statePath, targetRoot)
		if err != nil {
			return err
		}
		targetCfg.TargetRoot = execTargetRoot
	} else {
		// P2: never reuse the first-target projection for a sibling target.
		// Start from the global baseline (SourceRoot, ForeignSkills, Proxy,
		// GitExclude) and deep-copy this target's persisted view on top, so
		// .agents and .claude can never bleed into each other.
		baseCfg, baseErr := globalBaselineConfigAt(ctx.globalConfigPath())
		if baseErr != nil {
			return baseErr
		}
		targetCfg = baseCfg
		targetCfg.TargetRoot = execTargetRoot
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
		if vt := viewTargetForProject(view, ctx.ProjectRoot, targetRoot); vt != nil {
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
	items, err := resolveConfiguredLinksForContext(ctx, targetCfg)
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
		persistedGroupsForTarget := persistedSubscriptionForTargetInProject(statePath, ctx.ProjectRoot, targetRoot)
		reattachPersistedOwnershipForContext(ctx, items, targetRoot, persistedGroupsForTarget)
		filterOverlayOnlyGroupOwnership(items, persistedGroupsForTarget)
	}
	opts.TargetRoot = targetRoot
	if opts.ConfigPath != "" {
		// High-3: the all-target alias guard runs post-lock in cmdApply via
		// ensureExternalConfigNotAliasingAllTargets; this hook only surfaces
		// prune lock-read errors before this target mutates anything.
		if _, err := applyAffectedTargetsForContext(ctx, targetRoot, items, opts.Prune); err != nil {
			return err
		}
	}
	if err := preflightLinkItemsForContext(ctx, items, opts); err != nil {
		return err
	}
	if opts.Prune {
		if err := preflightPruneForContext(ctx, targetRoot, linkTargetSet(items)); err != nil {
			return err
		}
	}
	if opts.DryRun {
		linkedTargets, err := linkItemsDryRunForContext(ctx, items, opts)
		if err != nil {
			return err
		}
		if opts.Prune {
			return pruneNotInSetForContext(ctx, targetRoot, linkedTargets, true)
		}
		return nil
	}

	priorLockSnap, err := snapshotLockFileForContext(ctx, targetRoot)
	if err != nil {
		return err
	}
	lock, err := readLockForContext(ctx, targetRoot)
	if err != nil {
		return err
	}
	opLog := &linkOpLog{}
	linkedTargets, err := applyLinksToLockForContext(ctx, items, opts, &lock, opLog, ownershipRefreshKeepDirect)
	if err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	if opts.Prune {
		if err := pruneLockTargetsWithLogForContext(ctx, targetRoot, &lock, linkedTargets, opLog); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}
	if len(items) > 0 || opts.Prune {
		if err := writeLockForContext(ctx, targetRoot, lock); err != nil {
			rbErr := opLog.rollback()
			return errors.Join(err, rbErr)
		}
	}
	if err := recordProjectRootForContext(ctx); err != nil {
		lockRbErr := restoreLockSnapshot(priorLockSnap)
		linkRbErr := opLog.rollback()
		return errors.Join(err, lockRbErr, linkRbErr)
	}
	return opLog.commit()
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

func applyAffectedTargets(targetRoot string, items []LinkItem, prune bool) ([]string, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return applyAffectedTargetsForContext(ctx, targetRoot, items, prune)
}

func applyAffectedTargetsForContext(ctx AppContext, targetRoot string, items []LinkItem, prune bool) ([]string, error) {
	affected := linkTargetsFromItems(items)
	if prune {
		preLock, err := readLockForContext(ctx, targetRoot)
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
