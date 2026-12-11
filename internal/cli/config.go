package cli

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

var errSourceRootNotConfigured = errors.New("sourceRoot is not configured")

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

// appendLinksMap appends names to cfg.Links[kind] without duplicates.
func appendLinksMap(links map[string][]string, kind string, names []string) map[string][]string {
	if links == nil {
		links = map[string][]string{}
	}
	links[kind] = appendUnique(links[kind], names...)
	return links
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

func viewTargetCompatibleForProject(view projectViewState, projectRoot string, explicitTargets []string, effectiveTarget string) bool {
	if len(explicitTargets) > 0 {
		for _, t := range explicitTargets {
			if viewTargetForProject(view, projectRoot, t) != nil || sameTargetPathForProject(projectRoot, t, effectiveTarget) {
				return true
			}
		}
		return false
	}
	if viewTargetForProject(view, projectRoot, effectiveTarget) != nil {
		return true
	}
	return sameTargetPathForProject(projectRoot, defaultTargetRoot, effectiveTarget) && len(view.Targets) == 1 && view.Targets[0].TargetRoot == defaultTargetRoot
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
	globalPath, err := globalConfigPath()
	if err != nil {
		return nil, err
	}
	return defaultTargetSelectionAt(globalPath)
}

func defaultTargetSelectionAt(globalPath string) ([]string, error) {
	defaults, globalTarget, err := readGlobalDefaultTargetsAt(globalPath)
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
	ctx, err := defaultAppContext()
	if err != nil {
		return Config{}, err
	}
	return resolveOverlayTargetConfigForContext(ctx, opts, statePath, targetRoot)
}

func resolveOverlayTargetConfigForContext(ctx AppContext, opts Options, statePath, targetRoot string) (Config, error) {
	ctx, err := ctx.normalized()
	if err != nil {
		return Config{}, err
	}
	// Layer 1: global baseline.
	cfg, err := globalBaselineConfigAt(ctx.globalConfigPath())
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
				if vt, vtOK := configForViewTargetForProject(view, ctx.ProjectRoot, targetRoot); vtOK {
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
			if vt, ok := configForViewTargetForProject(extView, ctx.ProjectRoot, targetRoot); ok {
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
	// targetRoot has already undergone single-pass expansion by callers; do not
	// invoke expandVars a second time.
	cfg.TargetRoot = filepath.Clean(strings.TrimSpace(targetRoot))
	if cfg.TargetRoot == "." || cfg.TargetRoot == "" {
		cfg.TargetRoot = defaultTargetRoot
	}
	cfg.SourceRoot = strings.TrimSpace(cfg.SourceRoot)
	if cfg.SourceRoot != "" {
		cfg.SourceRoot = ctx.resolvePath(cfg.SourceRoot)
	}
	return cfg, nil
}

func loadEffectiveConfig(opts Options) (Config, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return Config{}, err
	}
	return loadEffectiveConfigForContext(ctx, opts)
}

func loadEffectiveConfigForContext(ctx AppContext, opts Options) (Config, error) {
	ctx, err := ctx.normalized()
	if err != nil {
		return Config{}, err
	}
	projectPath, err := ctx.projectConfigPath()
	if err != nil {
		return Config{}, err
	}
	if strings.TrimSpace(opts.ConfigPath) != "" {
		ext, extView, isV2, err := readExternalOverlay(opts.ConfigPath)
		if err != nil {
			return Config{}, err
		}
		globalBase, err := globalBaselineConfigAt(ctx.globalConfigPath())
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

		cfg, err := resolveOverlayTargetConfigForContext(ctx, opts, projectPath, effectiveTarget)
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

	globalPath := ctx.globalConfigPath()
	if c, ok, err := readConfigIfExists(globalPath); err != nil {
		return cfg, err
	} else if ok {
		cfg = mergeConfig(cfg, c)
		cfg.ForeignSkills = append([]ForeignSkillRepository(nil), c.ForeignSkills...)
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
		cfg.SourceRoot = ctx.resolvePath(cfg.SourceRoot)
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

// reattachPersistedOwnershipForContext copies OwnerGroups from the current lock onto
// overlay-resolved items whose target already carries that ownership and whose
// groups are all still part of the target's persisted subscription. Without
// this, an overlay re-link (items resolved from plain links carry no
// OwnerGroups) would silently demote subscribed links during the
// ownershipRefreshKeepDirect lock write in applyTargetRootWithContext.
func reattachPersistedOwnershipForContext(ctx AppContext, items []LinkItem, targetRoot string, persistedGroups []string) {
	if len(persistedGroups) == 0 {
		return
	}
	lock, err := readLockForContext(ctx, targetRoot)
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
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return preflightExternalConfigBeforeLockForContext(ctx, opts, allowMissingSource)
}

func preflightExternalConfigBeforeLockForContext(ctx AppContext, opts Options, allowMissingSource bool) error {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	// Guard ~/.agstow/ (including .state.lock, global config, project state,
	// and default target lock) BEFORE any attempt to read or parse --config.
	if err := ensureExternalConfigSafeForProjectOutputsForContext(ctx, opts.ConfigPath, defaultTargetRoot); err != nil {
		return err
	}
	if err := ensureExternalConfigOutsideEveryTargetForContext(ctx, opts); err != nil {
		return err
	}
	// H5: expand EVERY target the command can touch — explicit --agent/--target
	// selections, or the overlay's / project's targets — and preflight each
	// one's lock path BEFORE any write.
	allTargets, err := preflightAffectedTargetRootsForContext(ctx, opts)
	if err != nil {
		return err
	}
	for _, targetRoot := range allTargets {
		if err := ensureExternalConfigSafeForProjectOutputsForContext(ctx, opts.ConfigPath, targetRoot); err != nil {
			return err
		}
	}
	readOpts := opts
	readOpts.DryRun = true
	if _, err := loadEffectiveConfigForContext(ctx, readOpts); err != nil {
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
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return preflightAffectedTargetRootsForContext(ctx, opts)
}

func preflightAffectedTargetRootsForContext(ctx AppContext, opts Options) ([]string, error) {
	ctx, err := ctx.normalized()
	if err != nil {
		return nil, err
	}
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
		if extCfg, extErr := loadEffectiveConfigForContext(ctx, preflightOpts); extErr == nil {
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
	statePath, err := ctx.projectConfigPath()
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
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return ensureExternalConfigOutsideEveryTargetForContext(ctx, opts)
}

func ensureExternalConfigOutsideEveryTargetForContext(ctx AppContext, opts Options) error {
	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath == "" {
		return nil
	}
	ctx, err := ctx.normalized()
	if err != nil {
		return err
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
	targets, err := preflightAffectedTargetRootsForContext(ctx, opts)
	if err != nil {
		return err
	}
	for _, targetRoot := range targets {
		execTarget := ctx.resolveTargetRoot(targetRoot)
		canonTarget, canonErr := canonicalLinkPath(execTarget)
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
		if realTarget, rtErr := filepath.EvalSymlinks(execTarget); rtErr == nil {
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
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return ensureExternalConfigSafeForProjectOutputsForContext(ctx, configPath, targetRoot)
}

func ensureExternalConfigSafeForProjectOutputsForContext(ctx AppContext, configPath, targetRoot string) error {
	if strings.TrimSpace(configPath) == "" {
		return nil
	}
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	agstowDir := ctx.agstowRootDir()
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return err
	}
	targetLockPath, err := lockPathForContext(ctx, targetRoot)
	if err != nil {
		return err
	}
	globalPath := ctx.globalConfigPath()
	stateLockPath := filepath.Join(filepath.Dir(statePath), ".state.lock")
	skillGroupsPath := filepath.Join(agstowDir, skillGroupsFileName)
	remoteSkillsLockPath := filepath.Join(agstowDir, remoteSkillsLockFileName)
	return ensureExternalConfigNotAliasingInAgstowDir(agstowDir, configPath, statePath, targetLockPath, globalPath, stateLockPath, skillGroupsPath, remoteSkillsLockPath)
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
	agstowDir, _ := agstowRootDir()
	return ensureExternalConfigNotAliasingInAgstowDir(agstowDir, configPath, outputPaths...)
}

func ensureExternalConfigNotAliasingInAgstowDir(agstowDir, configPath string, outputPaths ...string) error {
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
	if strings.TrimSpace(agstowDir) != "" {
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
			// Reachability through the link: the config itself lives at or below
			// the affected real location.
			if pathWithin(realCandidate, canonConfig) {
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
	// filepath.EvalSymlinks skips Windows junctions when they do not
	// carry ModeSymlink. Readlink can still resolve the junction itself.
	if runtime.GOOS == "windows" {
		if target, linkErr := os.Readlink(canonical); linkErr == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(canonical), target)
			}
			variants = append(variants, target)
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
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return ensureOverlayItemsOutsideConfigTargetsForContext(ctx, opts, affected)
}

func ensureOverlayItemsOutsideConfigTargetsForContext(ctx AppContext, opts Options, affected func(targetRoot string) ([]string, error)) error {
	configPath := strings.TrimSpace(opts.ConfigPath)
	if configPath == "" {
		return nil
	}
	ctx, err := ctx.normalized()
	if err != nil {
		return err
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
	targets, err := preflightAffectedTargetRootsForContext(ctx, opts)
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
		lockFile, lockErr := lockPathForContext(ctx, targetRoot)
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
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return preflightExternalConfigForAllTargetsForContext(ctx, opts, allowMissingSource, affected)
}

func preflightExternalConfigForAllTargetsForContext(ctx AppContext, opts Options, allowMissingSource bool, affected func(targetRoot string) ([]string, error)) error {
	if strings.TrimSpace(opts.ConfigPath) == "" {
		return nil
	}
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	if affected == nil {
		affected = func(string) ([]string, error) { return nil, nil }
	}
	// H3-1: the non-target-specific preflight (whole ~/.agstow tree plus
	// every affected target's lock path) runs first, read-only.
	if err := preflightExternalConfigBeforeLockForContext(ctx, opts, allowMissingSource); err != nil {
		return err
	}
	// H3-2: resolve every target this command can touch.
	allTargets, err := preflightAffectedTargetRootsForContext(ctx, opts)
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
	return projectStateDirForHome(home, projectRoot)
}

func projectStateDirForHome(home, projectRoot string) (string, error) {
	if strings.TrimSpace(home) == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	root, err := canonicalTargetRootPath(projectRoot)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(root)))
	return filepath.Join(home, configDirName, projectsDirName, fmt.Sprintf("%x", sum)), nil
}

func loadPersistedProjectConfig() (Config, Config, bool, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return Config{TargetRoot: defaultTargetRoot}, Config{}, false, err
	}
	return loadPersistedProjectConfigForContext(ctx)
}

func loadPersistedProjectConfigForContext(ctx AppContext) (Config, Config, bool, error) {
	ctx, err := ctx.normalized()
	if err != nil {
		return Config{TargetRoot: defaultTargetRoot}, Config{}, false, err
	}
	cfg := Config{TargetRoot: defaultTargetRoot}
	globalPath := ctx.globalConfigPath()
	if c, ok, err := readConfigIfExists(globalPath); err != nil {
		return cfg, Config{}, false, err
	} else if ok {
		cfg = mergeConfig(cfg, c)
		cfg.ForeignSkills = append([]ForeignSkillRepository(nil), c.ForeignSkills...)
	}

	projectPath, err := ctx.projectConfigPath()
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
		cfg.SourceRoot = ctx.resolvePath(cfg.SourceRoot)
	}
	cfg.TargetRoot = filepath.Clean(cfg.TargetRoot)
	if cfg.TargetRoot == "." || cfg.TargetRoot == "" {
		cfg.TargetRoot = defaultTargetRoot
	}
	return cfg, managed, exists, nil
}

func ensureCurrentProjectTargetCompatible(effectiveTargetRoot string) error {
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return ensureProjectTargetCompatible(ctx, effectiveTargetRoot)
}

func ensureProjectTargetCompatible(ctx AppContext, effectiveTargetRoot string) error {
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return err
	}
	// P2: v2 projects bind declarations per target; mixing targets is the
	// intended workflow, so only v1 legacy state keeps the single-target
	// invariant.
	if view, viewErr := readProjectConfigView(statePath); viewErr == nil && view.SchemaVersion >= schemaVersion2 {
		return nil
	}
	persistedCfg, managed, exists, err := loadPersistedProjectConfigForContext(ctx)
	if err != nil {
		return err
	}
	if !exists || (isEmptyLinks(managed.Links) && len(managed.SkillGroups) == 0) {
		return nil
	}
	boundTarget := persistedCfg.TargetRoot
	if !sameTargetPathForProject(ctx.ProjectRoot, boundTarget, effectiveTargetRoot) {
		return fmt.Errorf(
			"project is already configured for targetRoot %q; refusing to mix targets with %q (use %q, pass --config, or unlink/unimport existing links first)",
			boundTarget, effectiveTargetRoot, boundTarget,
		)
	}
	return nil
}

func recordCurrentProjectRoot() error {
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return recordProjectRootForContext(ctx)
}

func recordProjectRootForContext(ctx AppContext) error {
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	statePath, err := ctx.projectConfigPath()
	if err != nil {
		return err
	}
	canonRoot, err := canonicalAbsolutePath(ctx.ProjectRoot)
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
	path, err := globalConfigPath()
	if err != nil {
		return Config{TargetRoot: defaultTargetRoot}, err
	}
	return globalBaselineConfigAt(path)
}

func globalBaselineConfigAt(path string) (Config, error) {
	cfg := Config{TargetRoot: defaultTargetRoot}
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
