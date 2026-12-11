package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// doctor levels, matching the roadmap contract.
const (
	doctorLevelOK    = "OK"
	doctorLevelWarn  = "WARN"
	doctorLevelError = "ERROR"
)

// doctorCheck is a single diagnostic result. SuggestedFix carries a hint for
// items the doctor refuses to fix automatically (e.g. changed targets).
type doctorCheck struct {
	Category     string `json:"category"`
	Level        string `json:"level"`
	Message      string `json:"message"`
	Fixed        bool   `json:"fixed,omitempty"`
	SuggestedFix string `json:"suggestedFix,omitempty"`
}

// doctorProjectScope reports the project a group of checks applies to.
type doctorProjectScope struct {
	ProjectRoot string        `json:"projectRoot,omitempty"`
	StateDir    string        `json:"stateDir,omitempty"`
	Note        string        `json:"note,omitempty"`
	sourceRoot  string        `json:"-"`
	Checks      []doctorCheck `json:"checks"`
}

// doctorReport is the full structured doctor output.
type doctorReport struct {
	Global   doctorProjectScope   `json:"global"`
	Projects []doctorProjectScope `json:"projects"`
}

func (r *doctorReport) hasError() bool {
	if scopeHasError(r.Global) {
		return true
	}
	for i := range r.Projects {
		if scopeHasError(r.Projects[i]) {
			return true
		}
	}
	return false
}

func scopeHasError(s doctorProjectScope) bool {
	for _, c := range s.Checks {
		if c.Level == doctorLevelError {
			return true
		}
	}
	return false
}

// displayUserPath renders an absolute path with the home prefix abbreviated
// to ~ when possible so reports never leak the local absolute home path.
// sanitizeProxyForDoctor renders a proxy URL for diagnostics without ever
// exposing embedded credentials; it is only used for the "valid" path since
// normalizeProxy rejects credential-bearing URLs outright.
func sanitizeProxyForDoctor(proxy string) string {
	if u, err := url.Parse(strings.TrimSpace(proxy)); err == nil && u.User != nil {
		u.User = url.User("<redacted>")
		return u.String()
	}
	return proxy
}

func displayUserPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if path == home {
		return "~"
	}
	// Case-insensitive prefix comparison keeps the abbreviation working on
	// case-variant spellings (macOS /Users vs /users, Windows drive casing).
	if len(path) > len(home) && strings.EqualFold(path[:len(home)+1], home+string(filepath.Separator)) {
		return "~" + path[len(home):]
	}
	return path
}

func cmdDoctor(args []string) error {
	reordered, err := reorderFlags(args, map[string]bool{
		"config": true,
	})
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	allProjects := fs.Bool("all-projects", false, "check every registered project instead of only the current one")
	fix := fs.Bool("fix", false, "apply safe lossless repairs; never touches changed targets")
	jsonOut := fs.Bool("json", false, "output structured JSON")
	configPath := fs.String("config", "", "read-only external config overlay; conflicts with --all-projects")
	gitExclude := fs.Bool("git-exclude", false, "force-enable managed info/exclude repairs")
	noGitExclude := fs.Bool("no-git-exclude", false, "disable managed info/exclude repairs")
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("usage: %s doctor [--all-projects] [--fix] [--json] [--git-exclude|--no-git-exclude] [--config <path>]", appName)
	}
	if *allProjects && strings.TrimSpace(*configPath) != "" {
		return errors.New("--all-projects and --config are mutually exclusive; pass only one")
	}
	// A fix run writes project state, locks and links; mixing it with a
	// read-only external overlay is ambiguous and forbidden (C2).
	if *fix && strings.TrimSpace(*configPath) != "" {
		return errors.New("--fix and --config cannot be combined; external configs are read-only")
	}
	gitOverride, err := parseGitExcludeFlags(*gitExclude, *noGitExclude)
	if err != nil {
		return err
	}

	opts := Options{ConfigPath: *configPath, GitExcludeOverride: gitOverride}
	if *configPath != "" {
		// External --config is always read-only and must be validated before
		// any lock is taken (same contract as the apply/link commands).
		if err := preflightExternalConfigBeforeLock(opts, true); err != nil {
			return err
		}
	}

	doctor := &doctorRunner{
		allProjects:        *allProjects,
		fix:                *fix,
		gitExcludeOverride: gitOverride,
		externalConfigPath: *configPath,
	}
	if *fix && *jsonOut {
		// Repair helpers (ensureLink/removeLink/applyLinksToLock) print their
		// LINK/UNLINK/SKIP action log through the shared stdoutWriter; in
		// --json mode that must never pollute the structured output, so swap
		// only that writer for the duration of the run — never the global
		// os.Stdout, which concurrent readers/tests may rely on.
		saved := stdoutWriter
		stdoutWriter = io.Discard
		// Restore the shared writer even when run panics or a later stage of
		// this function returns early — never leak io.Discard into the process.
		defer func() { stdoutWriter = saved }()
		runErr := doctor.run(opts)
		if runErr != nil {
			return runErr
		}
	} else if err := doctor.run(opts); err != nil {
		return err
	}

	report := doctor.report
	if *jsonOut {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
	} else {
		printDoctorReport(report)
	}
	if report.hasError() {
		return errors.New("doctor found errors; see the report above")
	}
	return nil
}

type doctorRunner struct {
	allProjects        bool
	fix                bool
	sourceRoot         string
	report             doctorReport
	gitExcludeOverride *bool
	externalConfigPath string
}

// checkProjectStateLocked inspects a single project under the doctor lock
// discipline (C1): acquire the global skill-groups lock first, then the
// per-project .state.lock, re-read the project state INSIDE the locks, and
// only then run the checks (with fixes enabled). Read-only doctor runs never
// call this and never take any lock.
func (d *doctorRunner) checkProjectStateLocked(entry projectStateEntry) doctorProjectScope {
	var scope doctorProjectScope
	// Lock order is global first, then the project lock — same invariant as
	// apply/import (withStateLock documents it).
	err := withStateLock(skillGroupsStateLockFileName, func() error {
		return withProjectStateLock(entry.cfg.ProjectRoot, func() error {
			// Re-read the persisted project state under the locks so fixes are
			// based on fresh data, not on the earlier unlocked scan. A missing
			// config file must be reported as an unregistered project, not
			// silently treated as a valid empty config.
			fresh, ok, readErr := readConfigIfExists(filepath.Join(entry.stateDir, configFileName))
			recheck := entry
			if readErr != nil {
				recheck.cfgErr = readErr
			} else if !ok {
				recheck.cfg = Config{}
				recheck.cfgErr = nil
				recheck.exists = false
			} else {
				recheck.cfg = fresh
				recheck.cfgErr = nil
				recheck.exists = true
			}
			// Low-1 TOCTOU guard: the safety gate was verified BEFORE the
			// locks were taken, but the on-disk layout may have changed in
			// between (state dir swapped for a symlink, projectRoot
			// re-registered elsewhere, ...). Re-verify under the lock; any
			// failure downgrades this run to the read-only path so a fix run
			// can never write through an unsafe state directory.
			if !d.projectStateSafeToLock(&recheck) || rejectUnsafeProjectStateDir(recheck.stateDir) != nil {
				ro := *d
				ro.fix = false
				scope = ro.checkProjectState(recheck)
				return nil
			}
			scope = d.checkProjectState(recheck)
			return nil
		})
	})
	if err != nil {
		scope = doctorProjectScope{
			StateDir: entry.stateDir,
			Checks: []doctorCheck{{
				Category: "orphan-state",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("could not acquire project locks: %v", err),
			}},
		}
	}
	return scope
}

// projectStateSafeToLock is the read-only pre-lock safety gate for
// --all-projects --fix. It verifies that entry.cfg.ProjectRoot is an absolute
// path, hashes EXACTLY to entry.stateDir, and passes the state-directory
// safety rejection. A forged projectRoot or a hash mismatch must never be
// locked (withProjectStateLock would create the forged directory out of thin
// air); those are reported as orphan-state findings by checkProjectState.
func (d *doctorRunner) projectStateSafeToLock(entry *projectStateEntry) bool {
	root := strings.TrimSpace(entry.cfg.ProjectRoot)
	if root == "" || !filepath.IsAbs(root) {
		return false
	}
	expected, err := projectStateDir(root)
	if err != nil || !sameCleanPath(expected, entry.stateDir) {
		return false
	}
	if err := rejectUnsafeProjectStateDir(entry.stateDir); err != nil {
		return false
	}
	return true
}

func (d *doctorRunner) run(opts Options) error {
	// P1 JSON contract: start Projects as a non-nil empty slice so an
	// --all-projects scan with zero registered projects serializes
	// "projects": [] instead of "projects": null.
	d.report.Projects = []doctorProjectScope{}
	// Global checks run first; their findings (bad global config etc.) must
	// not abort project checks so the report stays complete.
	globalScope, err := d.checkGlobal(opts)
	if err != nil {
		return err
	}
	d.report.Global = *globalScope
	d.sourceRoot = strings.TrimSpace(globalScope.sourceRoot)

	if d.allProjects {
		entries, err := collectProjectStateEntries()
		if err != nil {
			return err
		}
		for _, entry := range entries {
			var scope doctorProjectScope
			if d.fix && entry.cfgErr == nil && strings.TrimSpace(entry.cfg.ProjectRoot) != "" &&
				d.projectStateSafeToLock(&entry) {
				// C1: writes are serialized under the global skill-groups lock
				// plus the per-project .state.lock, and the state is re-read
				// inside the locks before any fix decision. The project must
				// pass the safety gate above BEFORE any lock is taken.
				scope = d.checkProjectStateLocked(entry)
			} else {
				// C1 hard rule: a project that failed the safety gate (corrupt
				// config, forged/unsafe projectRoot, symlinked state dir, ...) is
				// diagnosed READ-ONLY. Falling back to d.checkProjectState with
				// d.fix still true would let disk repairs run with no lock held
				// and no verified state directory, so --fix must be stripped
				// before entering the unguarded path.
				ro := *d
				ro.fix = false
				scope = ro.checkProjectState(entry)
			}
			d.report.Projects = append(d.report.Projects, scope)
		}
		return nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if d.fix {
		// C1: single-project fix runs take the same global→project lock
		// order as --all-projects --fix. But a directory that is not
		// registered (no state dir / no valid agstow.json) must never be
		// locked: withProjectStateLock would mint ~/.agstow/projects/<sha>/
		// .state.lock for an unregistered project out of thin air. Fall back
		// to the read-only path instead.
		stateDir, dirErr := projectStateDir(cwd)
		if dirErr != nil {
			return dirErr
		}
		cfg, ok, cfgErr := readConfigIfExists(filepath.Join(stateDir, configFileName))
		if cfgErr != nil {
			// Corrupt project config: the ProjectRoot is untrusted, so the
			// fix path (which locks via withProjectStateLock) must never run —
			// locking here could mint a stray ~/.agstow/projects/<sha>/
			// .state.lock out of thin air. Diagnose read-only instead, with
			// --fix stripped: an unguarded run must never repair anything.
			entry := projectStateEntry{stateDir: stateDir, exists: true, cfgErr: cfgErr}
			ro := *d
			ro.fix = false
			scope := ro.checkProjectState(entry)
			d.report.Projects = append(d.report.Projects, scope)
			return nil
		}
		if !ok || strings.TrimSpace(cfg.ProjectRoot) == "" {
			// Unregistered or broken-registration directory: read-only
			// diagnosis, no locks, no state-dir creation.
			scope, err := d.checkCurrentProject(opts, cwd)
			if err != nil {
				return err
			}
			d.report.Projects = append(d.report.Projects, scope)
			return nil
		}
		entry := projectStateEntry{stateDir: stateDir, exists: true, cfg: cfg}
		if !d.projectStateSafeToLock(&entry) {
			// Forged or otherwise unsafe projectRoot (empty/relative path,
			// hash mismatch, unsafe state dir): report it read-only as an
			// orphan-state error. Never lock it and never let
			// withProjectStateLock create a state dir under the forged root.
			// Strip --fix too: repairs on the unguarded path are forbidden.
			ro := *d
			ro.fix = false
			scope := ro.checkProjectState(entry)
			d.report.Projects = append(d.report.Projects, scope)
			return nil
		}
		scope := d.checkProjectStateLocked(entry)
		d.report.Projects = append(d.report.Projects, scope)
		return nil
	}
	scope, err := d.checkCurrentProject(opts, cwd)
	if err != nil {
		return err
	}
	d.report.Projects = append(d.report.Projects, scope)
	return nil
}

// checkGlobal validates ~/.agstow/agstow.json, the sourceRoot, proxy, the
// skill-groups file and remote cache consistency.
func (d *doctorRunner) checkGlobal(opts Options) (*doctorProjectScope, error) {
	scope := &doctorProjectScope{Checks: []doctorCheck{}}

	// Read the GLOBAL config file directly. loadPersistedProjectConfig must
	// NOT be used here: it folds in the current process CWD's project config,
	// polluting global diagnostics with project-specific values, and it can
	// double-report a broken global config as two separate ERRORs.
	cfg := Config{TargetRoot: pickTargetRoot("", "")}
	globalPath, err := globalConfigPath()
	if err != nil {
		return scope, err
	}
	globalCfg, ok, readErr := readConfigIfExists(globalPath)
	if readErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "global-config",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("global configuration could not be loaded: %v", readErr),
		})
	} else if ok {
		cfg = mergeConfig(cfg, globalCfg)
		cfg.ForeignSkills = append([]ForeignSkillRepository(nil), globalCfg.ForeignSkills...)
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "global-config",
			Level:    doctorLevelOK,
			Message:  fmt.Sprintf("global config %s parses cleanly", displayUserPath(globalPath)),
		})
	} else {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "global-config",
			Level:    doctorLevelWarn,
			Message:  fmt.Sprintf("global config %s is missing; run `%s init --src <path>`", displayUserPath(globalPath), appName),
		})
	}
	if opts.ConfigPath != "" {
		external, err := loadExternalConfigOnly(opts.ConfigPath)
		if err != nil {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "global-config",
				Level:    doctorLevelError,
				Message:  err.Error(),
			})
			cfg = Config{TargetRoot: pickTargetRoot("", cfg.TargetRoot)}
		} else {
			cfg = mergeConfig(cfg, external)
		}
	}

	// Resolve the sourceRoot to an absolute path (CWD-relative external
	// configs stay usable), exactly like loadEffectiveConfig does.
	cfg.SourceRoot = strings.TrimSpace(cfg.SourceRoot)
	if cfg.SourceRoot != "" {
		if abs, absErr := absoluteCleanPath(cfg.SourceRoot); absErr == nil {
			cfg.SourceRoot = abs
		}
	}
	// sourceRoot configured and present.
	srcRoot := strings.TrimSpace(cfg.SourceRoot)
	scope.sourceRoot = srcRoot
	if srcRoot == "" {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "global-config",
			Level:    doctorLevelError,
			Message:  sourceRootRequiredError().Error(),
		})
	} else {
		info, statErr := os.Stat(srcRoot)
		switch {
		case statErr == nil && info.IsDir():
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "global-config",
				Level:    doctorLevelOK,
				Message:  fmt.Sprintf("source root exists: %s", displayUserPath(srcRoot)),
			})
		case statErr == nil:
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "global-config",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("source root is not a directory: %s", displayUserPath(srcRoot)),
			})
		default:
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "global-config",
				Level:        doctorLevelError,
				Message:      fmt.Sprintf("source root is missing on disk: %s", displayUserPath(srcRoot)),
				SuggestedFix: "run `agstow init --src <path>` with the correct library location",
			})
		}
	}

	// Proxy validity. Error text is sanitized: normalizeProxy's errors are
	// fixed messages that never echo the (possibly credential-bearing) URL.
	if proxy := strings.TrimSpace(cfg.Proxy); proxy != "" {
		if _, err := normalizeProxy(proxy); err != nil {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "global-config",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("invalid proxy: %v", err),
			})
		} else {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "global-config",
				Level:    doctorLevelOK,
				Message:  fmt.Sprintf("proxy configuration is valid: %s", sanitizeProxyForDoctor(proxy)),
			})
		}
	}

	// Skill-groups file syntax + resolvable members.
	if err := d.checkSkillGroups(&cfg, scope); err != nil {
		return scope, err
	}
	if err := d.checkRemoteCache(cfg.ForeignSkills, scope); err != nil {
		return scope, err
	}
	return scope, nil
}

// loadExternalConfigOnly reads a single external config file (already
// preflighted) without touching managed state.
func loadExternalConfigOnly(path string) (Config, error) {
	expanded := expandVars(path)
	cfg, ok, err := readConfigIfExists(expanded)
	if err != nil {
		return Config{}, err
	}
	if !ok {
		return Config{}, fmt.Errorf("config not found: %s", expanded)
	}
	// External overlay values get the same single-pass variable expansion as
	// the regular --config loading path (loadEffectiveConfig); persisted
	// configs stay literal.
	cfg.SourceRoot = strings.TrimSpace(expandVars(cfg.SourceRoot))
	cfg.TargetRoot = strings.TrimSpace(expandVars(cfg.TargetRoot))
	// H2b/H2d: an external v2 config's full target set drives doctor's
	// per-target scoping too; expand each key like loadEffectiveConfig.
	if len(cfg.TargetRoots) > 0 {
		expanded := make([]string, 0, len(cfg.TargetRoots))
		for _, t := range cfg.TargetRoots {
			expanded = append(expanded, strings.TrimSpace(expandVars(t)))
		}
		cfg.TargetRoots = expanded
	}
	return cfg, nil
}

// checkSkillGroups validates skill-groups.json and that every configured
// member resolves to a local or remote skill.
func (d *doctorRunner) checkSkillGroups(cfg *Config, scope *doctorProjectScope) error {
	store, exists, storeErr := readSkillGroupStoreIfExists()
	if storeErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "skill-groups",
			Level:    doctorLevelError,
			Message:  storeErr.Error(),
		})
		return nil
	}
	if exists {
		return d.checkSkillGroupStore(cfg, store, scope)
	}
	if len(cfg.SkillGroups) > 0 {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "skill-groups",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("project subscribes to skill groups %s but %s does not exist", strings.Join(cfg.SkillGroups, ", "), displayUserPath(mustSkillGroupsPath())),
		})
	}
	return nil
}

// checkSkillGroupStore validates every defined group across every asset kind.
// Subscribed groups downgrade nothing: a broken selector in a subscribed group
// is an ERROR, while unsubscribed groups downgrade failures to WARN.
func (d *doctorRunner) checkSkillGroupStore(cfg *Config, store *skillGroupStore, scope *doctorProjectScope) error {
	scope.Checks = append(scope.Checks, doctorCheck{
		Category: "skill-groups",
		Level:    doctorLevelOK,
		Message:  fmt.Sprintf("skill groups file parses cleanly (%d group(s))", len(store.groups)),
	})
	srcRoot := strings.TrimSpace(cfg.SourceRoot)
	for _, name := range cfg.SkillGroups {
		if _, ok := store.groups[name]; !ok {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "skill-groups",
				Level:        doctorLevelError,
				Message:      fmt.Sprintf("subscribed skill group %q is not defined in skill-groups.json", name),
				SuggestedFix: fmt.Sprintf("run `%s group add %s <skill>` or `%s unimport %s`", appName, name, appName, name),
			})
		}
	}
	names := make([]string, 0, len(store.groups))
	for name := range store.groups {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		kinds := store.groups[name]
		subscribed := stringSliceContains(cfg.SkillGroups, name)
		for _, kind := range kinds.kindNames() {
			for _, selector := range kinds.get(kind) {
				if !doctorGenericSelectorResolves(srcRoot, cfg.ForeignSkills, kind, selector) {
					level := doctorLevelWarn
					if subscribed {
						level = doctorLevelError
					}
					scope.Checks = append(scope.Checks, doctorCheck{
						Category:     "skill-groups",
						Level:        level,
						Message:      fmt.Sprintf("group %q member %q (%s) does not resolve to a local source item", name, selector, kind),
						SuggestedFix: fmt.Sprintf("run `%s group remove %s --kind %s %s`", appName, name, kind, selector),
					})
				}
			}
		}
	}
	return nil
}

func mustSkillGroupsPath() string {
	p, err := skillGroupsPath()
	if err != nil {
		return filepath.Join("~", configDirName, skillGroupsFileName)
	}
	return p
}

// doctorSelectorResolves reports whether a skill selector names an existing
// local skill or a remote skill that is configured and synchronized.
// doctorGenericSelectorResolves reports whether a group member of the given
// kind resolves: skills go through the full skill hierarchy (including remote
// third-party skills), while every other kind resolves against the source
// library exactly like the generic link resolver.
func doctorGenericSelectorResolves(srcRoot string, repositories []ForeignSkillRepository, kind, selector string) bool {
	if isAllArg(selector) {
		return true
	}
	if kind == "skills" || normalizeKind(kind) == "skills" {
		return doctorSelectorResolves(srcRoot, repositories, selector)
	}
	if srcRoot == "" || validateKindName(kind) != nil {
		return false
	}
	// P2: reuse the generic resolver verbatim so doctor, catalog grouping
	// and real link resolution can never disagree on what resolves (same
	// bare-leaf shorthand "reviewer" -> "reviewer.md" and identical
	// file/directory precedence).
	_, err := resolveGenericKind(srcRoot, defaultTargetRoot, kind, selector)
	return err == nil
}

func doctorSelectorResolves(srcRoot string, repositories []ForeignSkillRepository, selector string) bool {
	if isAllArg(selector) {
		return true
	}
	trimmed := strings.Trim(strings.ReplaceAll(strings.TrimSpace(selector), "\\", "/"), "/")
	if trimmed == "" {
		return false
	}
	if trimmed == "third-party" || trimmed == "third-party/*" {
		return len(repositories) > 0
	}
	if strings.HasPrefix(trimmed, "third-party/") {
		return doctorRemoteSelectorResolves(repositories, trimmed)
	}
	if srcRoot == "" {
		return false
	}
	// Direct qualified path.
	path := filepath.Join(srcRoot, "skills", filepath.FromSlash(trimmed))
	if _, err := os.Stat(path); err == nil {
		return true
	}
	// Bare skill name: resolve uniquely through the same hierarchy the link
	// command uses (e.g. "alpha" -> "custom/alpha").
	if !strings.Contains(trimmed, "/") {
		skillsRoot := filepath.Join(srcRoot, "skills")
		matches, err := findSkillMatches(skillsRoot, trimmed)
		return err == nil && len(matches) == 1
	}
	return false
}

// doctorRemoteSelectorResolves validates a third-party/... selector against
// the actual remote skills lock and on-disk cache: a configured-but-never-
// synchronized exact skill must NOT count as resolved.
func doctorRemoteSelectorResolves(repositories []ForeignSkillRepository, trimmed string) bool {
	rest := strings.TrimPrefix(trimmed, "third-party/")
	parts := strings.Split(rest, "/")
	// "third-party" alone or an over-long path like third-party/<repo>/a/b
	// are never valid selectors.
	if len(parts) < 1 || len(parts) > 2 || (len(parts) == 1 && parts[0] == "") {
		return false
	}
	repo := parts[0]
	name := parts[len(parts)-1]
	var configured *ForeignSkillRepository
	for i := range repositories {
		if repositories[i].Repo == repo {
			configured = &repositories[i]
			break
		}
	}
	if configured == nil {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock, lockErr := readRemoteSkillsLock(lockPath)
	if lockErr != nil {
		return false
	}
	if err := validateRemoteSkillsLock(lock); err != nil {
		return false
	}
	if len(parts) == 1 {
		// Repo-level selector third-party/<repo>: resolved only when at least
		// one CONFIGURED skill of that repo is both present in the synced
		// remote lock (with matching Repository/Ref) and present in the
		// on-disk cache.
		for _, skill := range configured.Skills {
			path := strings.TrimSpace(skill.Path)
			_, wildcard := foreignSkillWildcardParent(path)
			sel := normalizedForeignSkillPath(path, wildcard)
			if wildcard {
				if !currentWildcardSelectorInLock(lock, *configured, sel) {
					continue
				}
				for _, entry := range lock.Entries {
					if entry.Repo != configured.Repo || entry.ConfiguredPath != sel || !validWildcardLockEntry(entry, sel) {
						continue
					}
					if entry.Repository == configured.Repository && entry.Ref == configured.Ref &&
						remoteLockPinMatches(entry.Pin, entry.Commit, configured.Pin) &&
						cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
						return true
					}
				}
				continue
			}
			sel = normalizedForeignSkillPath(path, false)
			for _, entry := range lock.Entries {
				if exactRemoteLockEntryMatches(entry, *configured, skill.Name, sel) && cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
					return true
				}
			}
		}
		return false
	}
	if name == "*" {
		for _, skill := range configured.Skills {
			if _, wildcard := foreignSkillWildcardParent(strings.TrimSpace(skill.Path)); wildcard {
				return true
			}
		}
		return false
	}
	for _, skill := range configured.Skills {
		path := strings.TrimSpace(skill.Path)
		_, wildcard := foreignSkillWildcardParent(path)
		if wildcard {
			sel := normalizedForeignSkillPath(path, true)
			if !currentWildcardSelectorInLock(lock, *configured, sel) {
				continue
			}
			for _, entry := range lock.Entries {
				if entry.Repo != configured.Repo || entry.ConfiguredPath != sel || !validWildcardLockEntry(entry, sel) {
					continue
				}
				// Consistency with the exact branch: the lock entry must also
				// match the currently configured Repository, Ref, and Pin, or a
				// stale entry from a previous checkout would count as resolved.
				if entry.Repository != configured.Repository || entry.Ref != configured.Ref ||
					!remoteLockPinMatches(entry.Pin, entry.Commit, configured.Pin) {
					continue
				}
				if entry.Name == name && cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
					return true
				}
			}
			continue
		}
		if skill.Name != name {
			continue
		}
		// The lock comparison must use the CONFIGURED skill's own path as the
		// selector, never the bare "repo/name" search term: exactRemoteLock-
		// EntryMatches compares entry.Path against the selector, and entry.Path
		// records the configured skill path (e.g. "skills/lint"), so passing
		// "repo/name" here made every exact-path skill permanently unresolvable.
		sel := normalizedForeignSkillPath(path, false)
		for _, entry := range lock.Entries {
			if exactRemoteLockEntryMatches(entry, *configured, name, sel) && cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
				return true
			}
		}
	}
	return false
}

// checkRemoteCache compares foreignSkills, remote-skills.lock.json and the
// local third-party cache directories. It runs even with zero configured
// repositories so orphaned lock entries and orphaned cache directories still
// surface.
func (d *doctorRunner) checkRemoteCache(repositories []ForeignSkillRepository, scope *doctorProjectScope) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	remoteRoot := filepath.Join(home, configDirName, "skills", "third-party")
	entries, readErr := os.ReadDir(remoteRoot)
	hasCache := readErr == nil && len(entries) > 0
	if len(repositories) == 0 {
		// Inspect lock and cache state explicitly. readRemoteSkillsLock maps
		// ENOENT to an empty lock, so existence must be checked directly.
		lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
		_, statErr := os.Stat(lockPath)
		lockExists := statErr == nil
		lock, lockErr := readRemoteSkillsLock(lockPath)
		if lockErr == nil {
			lockErr = validateRemoteSkillsLock(lock)
		}
		if lockErr != nil {
			// A corrupt or invalid lock is an ERROR even with no configured
			// repositories and even with no cache directories.
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelError,
				Message:      fmt.Sprintf("remote skills lock is missing or invalid: %v", lockErr),
				SuggestedFix: fmt.Sprintf("fix or remove %s, or run `%s update remote-skills` to resynchronize", displayUserPath(lockPath), appName),
			})
		} else if !lockExists && !hasCache {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "remote-cache",
				Level:    doctorLevelOK,
				Message:  "no remote skill repositories configured; no remote lock or cache present",
			})
			return nil
		} else if !lockExists {
			// Cache directories exist but the lock is gone entirely.
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelError,
				Message:      "remote skills lock is missing while remote cache directories still exist",
				SuggestedFix: fmt.Sprintf("run `%s update remote-skills` to resynchronize, or remove stale cache directories", appName),
			})
		} else if len(lock.Entries) == 0 && !hasCache {
			// An empty but valid lock with nothing on disk: still an explicit
			// OK so the doctor always reports a remote-cache verdict.
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "remote-cache",
				Level:    doctorLevelOK,
				Message:  "no remote skill repositories configured; remote lock has no entries",
			})
			return nil
		}
		if lockExists && lockErr == nil && len(lock.Entries) > 0 {
			// Orphaned lock entries with no configured repo.
			for _, entry := range lock.Entries {
				if !cachedRemoteSkillExists(home, entry.Repo, entry.Name) {
					scope.Checks = append(scope.Checks, doctorCheck{
						Category:     "remote-cache",
						Level:        doctorLevelWarn,
						Message:      fmt.Sprintf("orphaned remote lock entry with missing cache: %s/%s", entry.Repo, entry.Name),
						SuggestedFix: fmt.Sprintf("run `%s update remote-skills` to resync, or `%s remote add` to re-configure the repository", appName, appName),
					})
				} else {
					scope.Checks = append(scope.Checks, doctorCheck{
						Category: "remote-cache",
						Level:    doctorLevelWarn,
						Message:  fmt.Sprintf("orphaned remote lock entry (repo no longer configured): %s/%s", entry.Repo, entry.Name),
					})
				}
			}
		}
		if hasCache {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "remote-cache",
					Level:        doctorLevelWarn,
					Message:      fmt.Sprintf("orphaned remote cache directory: %s", displayUserPath(filepath.Join(remoteRoot, entry.Name()))),
					SuggestedFix: fmt.Sprintf("remove it manually if %s is no longer needed", entry.Name()),
				})
			}
		}
		return nil
	}
	if err := validateForeignSkills(repositories); err != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "remote-cache",
			Level:    doctorLevelError,
			Message:  err.Error(),
		})
		// Keep going: a misconfigured repo must not hide the rest of the
		// remote-cache diagnostics.
	}
	lockPath := filepath.Join(home, configDirName, remoteSkillsLockFileName)
	lock, lockErr := readRemoteSkillsLock(lockPath)
	if lockErr == nil {
		lockErr = validateRemoteSkillsLock(lock)
	}
	if lockErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category:     "remote-cache",
			Level:        doctorLevelError,
			Message:      fmt.Sprintf("remote skills lock is missing or invalid: %v", lockErr),
			SuggestedFix: fmt.Sprintf("run `%s update remote-skills` to resynchronize", appName),
		})
		return nil
	}

	for _, repo := range repositories {
		synced, stale, status := remoteRepoSyncSummary(home, repo, lock)
		switch status {
		case "synced":
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "remote-cache",
				Level:    doctorLevelOK,
				Message:  fmt.Sprintf("remote repository %s is synchronized (%d skill(s))", repo.Repo, synced),
			})
		case "stale-cache":
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelWarn,
				Message:      fmt.Sprintf("remote repository %s has %d stale cache %s no longer configured", repo.Repo, stale, pluralEntries(stale)),
				SuggestedFix: fmt.Sprintf("run `%s unlink skills <name>` for each stale %s, then `%s update remote-skills` to refresh", appName, pluralEntries(stale), appName),
			})
		case "missing-cache":
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelError,
				Message:      fmt.Sprintf("remote repository %s has lock entries whose local cache is missing", repo.Repo),
				SuggestedFix: fmt.Sprintf("run `%s update remote-skills` to re-download", appName),
			})
		case "out-of-sync":
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelError,
				Message:      fmt.Sprintf("remote repository %s is out of sync with its configured skills", repo.Repo),
				SuggestedFix: fmt.Sprintf("run `%s update remote-skills`", appName),
			})
		default: // not-synced
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelError,
				Message:      fmt.Sprintf("remote repository %s has never been synchronized", repo.Repo),
				SuggestedFix: fmt.Sprintf("run `%s update remote-skills`", appName),
			})
		}
	}

	// Orphaned cache directories on disk: a repo alias counts as known ONLY
	// when it is still configured. Lock entries must never widen the known
	// set, or cache dirs of removed repos silently escape orphan checks.
	knownRepos := map[string]bool{}
	for _, repo := range repositories {
		knownRepos[repo.Repo] = true
	}
	// Lock entries whose repo is no longer configured are orphans too.
	for _, entry := range lock.Entries {
		if !knownRepos[entry.Repo] {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category:     "remote-cache",
				Level:        doctorLevelWarn,
				Message:      fmt.Sprintf("orphaned remote lock entry (repo no longer configured): %s/%s", entry.Repo, entry.Name),
				SuggestedFix: fmt.Sprintf("run `%s update remote-skills`, or remove the stale lock entry manually", appName),
			})
		}
	}
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	for _, entry := range entries {
		if !entry.IsDir() || knownRepos[entry.Name()] {
			continue
		}
		scope.Checks = append(scope.Checks, doctorCheck{
			Category:     "remote-cache",
			Level:        doctorLevelWarn,
			Message:      fmt.Sprintf("orphaned remote cache directory: %s", displayUserPath(filepath.Join(remoteRoot, entry.Name()))),
			SuggestedFix: fmt.Sprintf("remove it manually if %s is no longer needed", entry.Name()),
		})
	}
	return nil
}

// checkCurrentProject inspects the project for the working directory, or
// reports an informative WARN when it is not registered.
func (d *doctorRunner) checkCurrentProject(opts Options, cwd string) (doctorProjectScope, error) {
	stateDir, err := projectStateDir(cwd)
	if err != nil {
		return doctorProjectScope{}, err
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, configFileName)); statErr != nil {
		if !os.IsNotExist(statErr) {
			return doctorProjectScope{}, statErr
		}
		note := fmt.Sprintf("current directory is not a registered agstow project; run `%s import` to register it", appName)
		if opts.ConfigPath != "" {
			// --config on an unregistered directory: run the full READ-ONLY
			// global/link-health checks against the merged external config.
			// No state dir is created, no locks are taken, nothing is written.
			note = fmt.Sprintf("no registered project at the current directory; checking external config %s only", displayUserPath(opts.ConfigPath))
			external, extErr := loadExternalConfigOnly(opts.ConfigPath)
			if extErr != nil {
				return doctorProjectScope{
					Note: note,
					Checks: []doctorCheck{{
						Category: "global-config",
						Level:    doctorLevelError,
						Message:  extErr.Error(),
					}},
				}, nil
			}
			// Same merge rule as loadEffectiveConfig: the global config is the
			// base, the external overlay wins. A project with no global config
			// (e.g. a fresh checkout on a new machine) must still inherit the
			// global sourceRoot instead of failing with a bogus "source root is
			// not configured" error.
			cfg := Config{TargetRoot: pickTargetRoot("", "")}
			if globalPath, gErr := globalConfigPath(); gErr == nil {
				if globalCfg, ok, readErr := readConfigIfExists(globalPath); readErr == nil && ok {
					cfg = mergeConfig(cfg, globalCfg)
					cfg.ForeignSkills = append([]ForeignSkillRepository(nil), globalCfg.ForeignSkills...)
				}
			}
			cfg = mergeConfig(cfg, external)
			cfg.SourceRoot = strings.TrimSpace(cfg.SourceRoot)
			if cfg.SourceRoot != "" {
				if abs, absErr := absoluteCleanPath(cfg.SourceRoot); absErr == nil {
					cfg.SourceRoot = abs
				}
			}
			scope := doctorProjectScope{Note: note, Checks: []doctorCheck{}}
			scope.sourceRoot = cfg.SourceRoot
			if cfg.SourceRoot == "" {
				// The global scope already reported "source root is not
				// configured" for the merged config; link diagnostics are
				// impossible without a source root, so stop here quietly.
				return scope, nil
			}
			// The global scope already merged the external config and reported
			// the source root / skill-groups / remote-cache checks. The project
			// scope must not repeat those global-scope checks: it only runs the
			// link-health diagnostics for the external targetRoot below.
			targetWasRelative := strings.TrimSpace(cfg.TargetRoot) != "" && !filepath.IsAbs(cfg.TargetRoot)
			// Low: a relative target root (e.g. a multi-segment .github/copilot)
			// is resolved against the cwd, so the project root IS the cwd — never
			// a single filepath.Dir truncation of the resolved target path. Use
			// the canonical absolute cwd so the resolved target carries no
			// symlink ancestors and matches lock entries seeded the same way.
			if strings.TrimSpace(cfg.ProjectRoot) == "" && targetWasRelative {
				if cwd, cwdErr := os.Getwd(); cwdErr == nil {
					if canon, canonErr := canonicalAbsolutePath(cwd); canonErr == nil {
						cfg.ProjectRoot = canon
					} else {
						cfg.ProjectRoot = filepath.Clean(cwd)
					}
				}
			}
			// Resolve the target root exactly the way project locks do
			// (resolveTargetRootForProject against the canonical project root)
			// so the boundary validation anchors at the project root and never
			// flags canonical system aliases (macOS /var -> /private/var) as
			// symlink ancestors of the target.
			if strings.TrimSpace(cfg.ProjectRoot) != "" && strings.TrimSpace(cfg.TargetRoot) != "" && targetWasRelative {
				if resolved, resErr := resolveTargetRootForProject(cfg.ProjectRoot, cfg.TargetRoot); resErr == nil {
					cfg.TargetRoot = resolved
				} else if abs, absErr := absoluteCleanPath(cfg.TargetRoot); absErr == nil {
					cfg.TargetRoot = abs
				}
			} else if strings.TrimSpace(cfg.TargetRoot) != "" {
				if abs, absErr := absoluteCleanPath(cfg.TargetRoot); absErr == nil {
					cfg.TargetRoot = abs
				}
			}
			if strings.TrimSpace(cfg.ProjectRoot) == "" && filepath.IsAbs(cfg.TargetRoot) {
				cfg.ProjectRoot = filepath.Dir(cfg.TargetRoot)
			}
			if strings.TrimSpace(cfg.ProjectRoot) != "" && filepath.IsAbs(cfg.ProjectRoot) {
				stateDir, sdErr := projectStateDir(cfg.ProjectRoot)
				if sdErr != nil {
					return scope, sdErr
				}
				locks, lockErr := collectProjectLocks(stateDir, cfg.ProjectRoot)
				if lockErr != nil {
					scope.Checks = append(scope.Checks, doctorCheck{
						Category: "orphan-state",
						Level:    doctorLevelError,
						Message:  fmt.Sprintf("project lock files are corrupt: %v", lockErr),
					})
				} else if len(locks.order) > 0 {
					d.checkProjectLinksMultiTarget(cfg, locks, &scope, filepath.Join(stateDir, configFileName))
				}
			}
			return scope, nil
		}
		return doctorProjectScope{
			Note:   note,
			Checks: []doctorCheck{},
		}, nil
	}
	entry := projectStateEntry{stateDir: stateDir, exists: true}
	statePath := filepath.Join(stateDir, configFileName)
	cfg, _, cfgErr := readConfigIfExists(statePath)
	entry.cfg = cfg
	entry.cfgErr = cfgErr
	// Merge the external --config overlay read-only for diagnostics using the
	// unified 4-layer merge model shared with apply / loadEffectiveConfig.
	if opts.ConfigPath != "" && cfgErr == nil {
		ext, extView, isV2, extErr := readExternalOverlay(opts.ConfigPath)
		if extErr != nil {
			return doctorProjectScope{}, extErr
		}
		globalBase, gErr := globalBaselineConfig()
		if gErr != nil {
			return doctorProjectScope{}, gErr
		}
		var effectiveTarget string
		var targetRoots []string
		if isV2 {
			targetRoots = viewTargetsSorted(extView)
			if len(targetRoots) > 0 {
				effectiveTarget = targetRoots[0]
			} else {
				effectiveTarget = globalBase.TargetRoot
			}
		} else {
			if ext.TargetRoot != "" {
				effectiveTarget = ext.TargetRoot
			} else {
				effectiveTarget = globalBase.TargetRoot
			}
			if effectiveTarget == "" || filepath.Clean(effectiveTarget) == "." {
				effectiveTarget = defaultTargetRoot
			}
			targetRoots = []string{effectiveTarget}
		}
		rebuilt, rErr := resolveOverlayTargetConfig(opts, statePath, effectiveTarget)
		if rErr != nil {
			return doctorProjectScope{}, rErr
		}
		rebuilt.TargetRoots = targetRoots
		entry.cfg = rebuilt
	}
	return d.checkProjectState(entry), nil
}

// checkProjectState validates one project's links, declaration drift and
// orphan-state conditions.
func (d *doctorRunner) checkProjectState(entry projectStateEntry) doctorProjectScope {
	scope := doctorProjectScope{
		StateDir: entry.stateDir,
		Checks:   []doctorCheck{},
	}
	statePath := filepath.Join(entry.stateDir, configFileName)
	// Guard the state directory itself BEFORE any diagnostics or repairs:
	// a state dir that is a symlink, or that sits under a symlinked
	// ~/.agstow ancestor, redirects every lock write and link repair to an
	// attacker-chosen location. This path is only ever reached unguarded
	// (checkProjectStateLocked re-verifies it before locking), so reporting
	// and returning is always safe and never silently skips a real check.
	if err := rejectUnsafeProjectStateDir(entry.stateDir); err != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("unsafe project state directory %s: %v", displayUserPath(entry.stateDir), err),
		})
		return scope
	}
	if entry.cfgErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("project state config is corrupt: %v", entry.cfgErr),
		})
		return scope
	}
	if !entry.exists {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("project state directory %s has no %s", displayUserPath(entry.stateDir), configFileName),
		})
		return scope
	}
	cfg := entry.cfg
	if strings.TrimSpace(cfg.ProjectRoot) == "" {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("project state %s records no projectRoot; re-run `%s import` inside the project", displayUserPath(statePath), appName),
		})
		return scope
	}
	scope.ProjectRoot = cfg.ProjectRoot

	// A normally linked project never writes SourceRoot/TargetRoot/ForeignSkills
	// into its own agstow.json; those live in the global config. Merge the
	// GLOBAL config values as the base (project values win) so legitimate
	// setups do not produce phantom drift warnings. The current process CWD's
	// project config (loadPersistedProjectConfig) must NEVER leak into a
	// target project's diagnostics.
	base := Config{TargetRoot: defaultTargetRoot}
	globalPath, gErr := globalConfigPath()
	if gErr == nil {
		if globalCfg, ok, readErr := readConfigIfExists(globalPath); readErr == nil && ok {
			base = mergeConfig(base, globalCfg)
			base.ForeignSkills = append([]ForeignSkillRepository(nil), globalCfg.ForeignSkills...)
		}
	}
	merged := base
	if strings.TrimSpace(cfg.SourceRoot) != "" {
		merged.SourceRoot = cfg.SourceRoot
	}
	if strings.TrimSpace(cfg.TargetRoot) != "" {
		merged.TargetRoot = cfg.TargetRoot
	}
	if len(cfg.ForeignSkills) > 0 {
		merged.ForeignSkills = cfg.ForeignSkills
	}
	if cfg.GitExclude != nil {
		v := *cfg.GitExclude
		merged.GitExclude = &v
	}
	merged.ProjectRoot = cfg.ProjectRoot
	merged.Links = cfg.Links
	merged.SkillGroups = cfg.SkillGroups
	overlayActive := strings.TrimSpace(d.externalConfigPath) != ""
	// P2: scope the doctor's declaration view to each configured target of
	// schemaVersion >= 2 records so multi-target projects check every
	// target's declarations against their own lock (no false "undeclared
	// residue" for the second target).
	if view, viewErr := readProjectConfigView(statePath); viewErr == nil && view.SchemaVersion >= schemaVersion2 {
		// H5: a registered project run with an external --config keeps the
		// merged overlay declarations; the state view only scopes per-target
		// checks and must NOT clobber the overlay's own target selection.
		viewKeys := viewTargetsSorted(view)
		overlayTargets := cfg.TargetRoots
		if overlayActive && len(overlayTargets) > 0 {
			merged.TargetRoots = overlayTargets
			merged.TargetRoot = overlayTargets[0]
			// High-2: the overlay's own declarations must win even when the
			// overlay's first target coincides with a persisted state target —
			// the state view describes the registered project, not the
			// external config being diagnosed. checkProjectLinksMultiTarget
			// re-scopes per-target declarations from the external view.
			merged.Links = cfg.Links
			merged.SkillGroups = cfg.SkillGroups
		} else if overlayActive {
			// H1f: a v1 external overlay that omits targetRoot drives the
			// project's effective single target. The rebuilt overlay config
			// already carries exactly that target's declarations — keep them
			// and never project the state view's first-target snapshot or
			// multi-target key list into the diagnosis.
			merged.TargetRoots = nil
			merged.Links = cfg.Links
			merged.SkillGroups = cfg.SkillGroups
		} else {
			merged.TargetRoots = viewKeys
			if len(merged.TargetRoots) > 0 {
				merged.TargetRoot = merged.TargetRoots[0]
				if first, ok := configForViewTarget(view, merged.TargetRoot); ok {
					merged.Links = first.Links
					merged.SkillGroups = first.SkillGroups
				}
			}
		}
	}
	cfg = merged

	// Validate the recorded projectRoot BEFORE touching the filesystem: a
	// relative or forged path must be reported as a registration defect, not
	// masked by a misleading "missing on disk" stat error.
	if !filepath.IsAbs(cfg.ProjectRoot) {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category:     "orphan-state",
			Level:        doctorLevelError,
			Message:      fmt.Sprintf("registered projectRoot is not an absolute path: %s", displayUserPath(cfg.ProjectRoot)),
			SuggestedFix: fmt.Sprintf("run `%s import` inside the project again", appName),
		})
		return scope
	}

	// projectRoot hash must match the state directory name (checked before
	// any stat so forged hashes are diagnosed even when the path is absent).
	expectedDir, err := projectStateDir(cfg.ProjectRoot)
	if err != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  err.Error(),
		})
		return scope
	}
	if !sameCleanPath(expectedDir, entry.stateDir) {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category:     "orphan-state",
			Level:        doctorLevelError,
			Message:      fmt.Sprintf("projectRoot %s does not match its registered project directory %s", displayUserPath(cfg.ProjectRoot), displayUserPath(entry.stateDir)),
			SuggestedFix: fmt.Sprintf("run `%s import` inside the project again", appName),
		})
		return scope
	}

	// projectRoot existence. A stat failure that is not a clean "does not
	// exist" (permission denied, EIO, ...) must be reported as such and not
	// misdiagnosed as a missing projectRoot.
	info, statErr := os.Stat(cfg.ProjectRoot)
	if statErr != nil && !os.IsNotExist(statErr) {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("could not inspect registered projectRoot %s: %v", displayUserPath(cfg.ProjectRoot), statErr),
		})
		return scope
	}
	if statErr != nil || !info.IsDir() {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category:     "orphan-state",
			Level:        doctorLevelError,
			Message:      fmt.Sprintf("registered projectRoot is missing on disk: %s", displayUserPath(cfg.ProjectRoot)),
			SuggestedFix: fmt.Sprintf("run `%s projects prune` if the project is gone for good", appName),
		})
		return scope
	}

	// Lock file health.
	locks, lockErr := collectProjectLocks(entry.stateDir, cfg.ProjectRoot)
	if lockErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "orphan-state",
			Level:    doctorLevelError,
			Message:  fmt.Sprintf("project lock files are corrupt: %v", lockErr),
		})
		return scope
	}
	if strings.TrimSpace(scope.sourceRoot) == "" {
		scope.sourceRoot = strings.TrimSpace(cfg.SourceRoot)
	}
	d.checkProjectLinksMultiTarget(cfg, locks, &scope, statePath)
	if overlayActive {
		// H2d: overlay mode on a registered project keeps the external
		// config's declarations — re-scoping targets from the persisted state
		// view (or folding in its per-target declarations) would replace what
		// the overlay declares with unrelated persisted state. Targets and
		// declarations stay exactly as merged above.
	} else {
		d.checkProjectGitExclude(cfg, &scope, statePath)
	}
	return scope
}

// checkProjectGitExclude verifies the managed block in the project's
// git repository matches the current managed links when the project has
// gitExclude enabled, and warns about a stale block when it is disabled.
// --fix safely refreshes (or removes) this project's share of the block.
func (d *doctorRunner) checkProjectGitExclude(cfg Config, scope *doctorProjectScope, statePath string) {
	if strings.TrimSpace(cfg.ProjectRoot) == "" {
		return
	}
	info, err := findGitInfo(cfg.ProjectRoot)
	if err != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "git-exclude",
			Level:    doctorLevelWarn,
			Message:  fmt.Sprintf("could not inspect git metadata for %s: %v", displayUserPath(cfg.ProjectRoot), err),
		})
		return
	}
	if info == nil {
		return
	}
	targets := cfg.TargetRoots
	if len(targets) == 0 {
		targets = []string{cfg.TargetRoot}
	}
	var projectOverride *bool
	if stored, ok, err := readConfigIfExists(statePath); err == nil && ok {
		projectOverride = stored.GitExclude
	}
	enabled := effectiveGitExclude(projectOverride, globalGitExcludeEnabled())
	// H7: an explicit --git-exclude/--no-git-exclude flag outranks both the
	// project config and the global config (CLI > project > global).
	if d.gitExcludeOverride != nil {
		enabled = *d.gitExcludeOverride
	}
	var existing []string
	if lines, err := readGitExcludeBlock(info.ExcludePath); err == nil {
		existing = lines
	}
	var expected []string
	if enabled {
		// C3: expected content is the full union of every enabled project
		// mapping to this common dir (including this one), not just this
		// project's own links — the block is shared across worktrees.
		expected, err = collectCommonDirExcludePaths(info.CommonDir, "", cfg.ProjectRoot, targets)
		if err != nil {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "git-exclude",
				Level:    doctorLevelWarn,
				Message:  fmt.Sprintf("could not collect managed paths for info/exclude: %v", err),
			})
			return
		}
	} else {
		// M2: this repo keeping exclude management off must NOT flag the
		// sibling-enabled union as drift; the shared block legitimately
		// carries whatever every enabled worktree still owns.
		expected, err = collectCommonDirExcludePaths(info.CommonDir, cfg.ProjectRoot, "", nil)
		if err != nil {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "git-exclude",
				Level:    doctorLevelWarn,
				Message:  fmt.Sprintf("could not collect managed paths for info/exclude: %v", err),
			})
			return
		}
	}
	var current []string
	for _, line := range existing {
		if strings.TrimSpace(line) != "" {
			current = append(current, line)
		}
	}
	drift := !equalStringSlices(current, expected)
	if !drift {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "git-exclude",
			Level:    doctorLevelOK,
			Message:  "managed info/exclude block matches this project's links",
		})
		return
	}
	scope.Checks = append(scope.Checks, doctorCheck{
		Category: "git-exclude",
		Level:    doctorLevelWarn,
		Message:  fmt.Sprintf("managed info/exclude block is out of sync with this project's links (gitExclude=%t)", enabled),
	})
	if d.fix {
		fixOverride := projectOverride
		if d.gitExcludeOverride != nil {
			fixOverride = d.gitExcludeOverride
		}
		if err := syncProjectGitExclude(cfg.ProjectRoot, targets, fixOverride, globalGitExcludeEnabled(), false, d.gitExcludeOverride); err != nil {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "git-exclude",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("could not refresh info/exclude: %v", err),
			})
			return
		}
		// L1: a successful repair reports exactly one entry — OK (Fixed:
		// true) — never a preceding WARN for the same defect.
		scope.Checks = scope.Checks[:len(scope.Checks)-1]
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "git-exclude",
			Level:    doctorLevelOK,
			Message:  "refreshed managed info/exclude block",
			Fixed:    true,
		})
	}
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// checkProjectLinksMultiTarget runs the single-target link checks once per
// configured target of a project. For v1 records and single-target projects
// it delegates unchanged; for schemaVersion >= 2 records each target's
// declarations (links + subscribed groups) are checked against that target's
// lock so the second target is never misreported as undeclared residue.
func (d *doctorRunner) checkProjectLinksMultiTarget(cfg Config, locks projectLocks, scope *doctorProjectScope, statePath string) {
	// High-2/High-3: the same pre-lock alias guard apply runs — the external
	// --config may not live inside an affected link target of ANY target root
	// (nor inside any project target directory). A config that does cannot be
	// diagnosed as an overlay at all.
	if aliasErr := d.externalConfigAliasError(cfg, statePath, locks); aliasErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "project-links",
			Level:    doctorLevelError,
			Message:  aliasErr.Error(),
		})
		return
	}
	overlayActive := strings.TrimSpace(d.externalConfigPath) != ""
	var view projectViewState
	haveView := false
	stateView, stateViewErr := readProjectConfigView(statePath)
	if !overlayActive {
		if stateViewErr == nil && stateView.SchemaVersion >= 2 {
			view = stateView
			haveView = true
		}
	}
	var extView projectViewState
	haveExtView := false
	if overlayActive {
		if _, v, isV2, extErr := readExternalOverlay(d.externalConfigPath); extErr == nil && isV2 {
			extView = v
			haveExtView = true
		}
	}
	targets := []string{}
	if cfg.TargetRoot != "" && filepath.Clean(cfg.TargetRoot) != "." {
		targets = append(targets, cfg.TargetRoot)
	}
	if haveView {
		targets = viewTargetsSorted(view)
	}
	if overlayActive {
		switch {
		case haveExtView:
			targets = viewTargetsSorted(extView)
		case len(cfg.TargetRoots) > 0:
			targets = append([]string(nil), cfg.TargetRoots...)
		}
	}
	stateClaimed := []string(nil)
	if overlayActive && stateViewErr == nil {
		stateClaimed = viewTargetsSorted(stateView)
		if stateView.SchemaVersion < schemaVersion2 && len(cfg.TargetRoots) == 1 {
			stateClaimed = mergeTargetRoots(stateClaimed, cfg.TargetRoots)
		}
	}
	if len(targets) == 0 {
		targets = []string{cfg.TargetRoot}
	}
	overlayOpts := Options{
		ConfigPath:         d.externalConfigPath,
		GitExcludeOverride: d.gitExcludeOverride,
	}
	claimedRoots := make([]string, 0, len(targets))
	for _, targetRoot := range targets {
		targetCfg := cfg
		targetCfg.TargetRoot = targetRoot
		if overlayActive {
			if scoped, err := resolveOverlayTargetConfig(overlayOpts, statePath, targetRoot); err == nil {
				targetCfg = scoped
				if strings.TrimSpace(targetCfg.ProjectRoot) == "" {
					targetCfg.ProjectRoot = cfg.ProjectRoot
				}
			}
		} else if haveView {
			if own, ok := configForViewTarget(view, targetRoot); ok {
				targetCfg.Links = own.Links
				targetCfg.SkillGroups = own.SkillGroups
				if strings.TrimSpace(own.SourceRoot) != "" {
					targetCfg.SourceRoot = own.SourceRoot
				}
			}
		} else if stateViewErr == nil {
			if own, ok := configForViewTarget(stateView, targetRoot); ok {
				targetCfg.Links = own.Links
				targetCfg.SkillGroups = own.SkillGroups
				if strings.TrimSpace(own.SourceRoot) != "" {
					targetCfg.SourceRoot = own.SourceRoot
				}
			}
		}
		_ = d.checkProjectLinks(targetCfg, locks.forTarget(cfg.ProjectRoot, targetRoot), scope)
		claimedRoots = append(claimedRoots, targetRoot)
	}
	claimedRoots = append(claimedRoots, stateClaimed...)
	if orphans := orphanTargetLocks(locks, cfg.ProjectRoot, claimedRoots); len(orphans.order) > 0 {
		sweepCfg := cfg
		sweepCfg.Links = nil
		sweepCfg.SkillGroups = nil
		_ = d.checkProjectLinks(sweepCfg, orphans, scope)
	}
}

// orphanTargetLocks returns the subset of locks whose target roots are not
// claimed by any of the configured target roots (CWD-independent matching).
func orphanTargetLocks(locks projectLocks, projectRoot string, claimed []string) projectLocks {
	out := projectLocks{order: []string{}, byTarget: map[string]Lock{}, totalEntries: 0}
	for _, key := range locks.order {
		claimedHere := false
		for _, targetRoot := range claimed {
			requested, err := resolveTargetRootForProject(projectRoot, targetRoot)
			if err != nil {
				requested = targetRoot
			}
			if sameTargetPath(key, requested) {
				claimedHere = true
				break
			}
		}
		if !claimedHere {
			lock := locks.byTarget[key]
			out.order = append(out.order, key)
			out.byTarget[key] = lock
			out.totalEntries += len(lock.Entries)
		}
	}
	return out
}

// externalConfigAliasError mirrors apply's pre-lock alias guard for doctor,
// checking every diagnosed target root and every affected link target path.
func (d *doctorRunner) externalConfigAliasError(cfg Config, statePath string, locks projectLocks) error {
	if strings.TrimSpace(d.externalConfigPath) == "" {
		return nil
	}
	explicitPath := strings.TrimSpace(expandVars(d.externalConfigPath))
	if err := ensureExternalConfigOutsideEveryTarget(Options{ConfigPath: d.externalConfigPath}); err != nil {
		return err
	}
	affected, targetRoots, err := d.externalConfigAffected(cfg, statePath, locks)
	if err != nil {
		return err
	}
	canonConfig, canonErr := canonicalLinkPath(explicitPath)
	var canonReal string
	hasCanonReal := false
	if realConfig, realErr := filepath.EvalSymlinks(explicitPath); realErr == nil {
		if cr, crErr := canonicalLinkPath(realConfig); crErr == nil {
			canonReal = cr
			hasCanonReal = true
		}
	}
	for _, tr := range targetRoots {
		resolved := tr
		if strings.TrimSpace(cfg.ProjectRoot) != "" && !filepath.IsAbs(tr) {
			if r, rErr := resolveTargetRootForProject(cfg.ProjectRoot, tr); rErr == nil {
				resolved = r
			} else {
				resolved = filepath.Join(cfg.ProjectRoot, tr)
			}
		}
		if canonTarget, ctErr := canonicalLinkPath(resolved); ctErr == nil {
			if canonErr == nil && pathsAliasOrContain(canonConfig, canonTarget) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, tr)
			}
			if hasCanonReal && pathsAliasOrContain(canonReal, canonTarget) {
				return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, tr)
			}
		}
	}
	if err := ensureExternalConfigNotAliasingTargets(d.externalConfigPath, affected); err != nil {
		return err
	}
	for _, affectedPath := range affected {
		canonAffected, caErr := canonicalLinkPath(affectedPath)
		if caErr != nil {
			continue
		}
		if canonErr == nil && pathsAliasOrContain(canonConfig, canonAffected) {
			return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, affectedPath)
		}
		if hasCanonReal && pathsAliasOrContain(canonReal, canonAffected) {
			return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, affectedPath)
		}
		if configReachableWithinTarget(explicitPath, canonAffected) {
			return fmt.Errorf("external --config %s must not alias or reside inside affected link target %s", explicitPath, affectedPath)
		}
	}
	return nil
}

// externalConfigAffected returns all affected link target paths (and lock
// paths) across EVERY target diagnosed by the external --config overlay.
func (d *doctorRunner) externalConfigAffected(cfg Config, statePath string, locks projectLocks) ([]string, []string, error) {
	targets := []string{}
	if _, extView, isV2, extErr := readExternalOverlay(d.externalConfigPath); extErr == nil && isV2 {
		targets = viewTargetsSorted(extView)
	} else if len(cfg.TargetRoots) > 0 {
		targets = append([]string(nil), cfg.TargetRoots...)
	}
	if len(targets) == 0 && strings.TrimSpace(cfg.TargetRoot) != "" && filepath.Clean(cfg.TargetRoot) != "." {
		targets = []string{cfg.TargetRoot}
	}
	if len(targets) == 0 {
		targets = []string{defaultTargetRoot}
	}

	overlayOpts := Options{
		ConfigPath:         d.externalConfigPath,
		GitExcludeOverride: d.gitExcludeOverride,
	}
	var allAffected []string
	for _, targetRoot := range targets {
		scoped := cfg
		scoped.TargetRoot = targetRoot
		if resolvedCfg, err := resolveOverlayTargetConfig(overlayOpts, statePath, targetRoot); err == nil {
			scoped = resolvedCfg
			if strings.TrimSpace(scoped.ProjectRoot) == "" {
				scoped.ProjectRoot = cfg.ProjectRoot
			}
		}
		items, err := resolveConfiguredLinks(scoped)
		if err != nil {
			items = unresolvedLinkItems(scoped)
		}
		for i := range items {
			if strings.TrimSpace(cfg.ProjectRoot) != "" && !filepath.IsAbs(items[i].Target) {
				items[i].Target = filepath.Join(cfg.ProjectRoot, items[i].Target)
			}
			allAffected = append(allAffected, items[i].Target)
		}
		targetLocks := locks.forTarget(cfg.ProjectRoot, targetRoot)
		for _, k := range targetLocks.order {
			for _, e := range targetLocks.byTarget[k].Entries {
				if strings.TrimSpace(e.Target) != "" {
					allAffected = append(allAffected, e.Target)
				}
			}
		}
		if lf, lfErr := lockPath(targetRoot); lfErr == nil {
			allAffected = append(allAffected, lf)
		}
	}
	return allAffected, targets, nil
}

// checkProjectLinks compares declared links (config + subscribed groups)
// against lock entries: broken/missing/changed plus declaration drift.
func (d *doctorRunner) checkProjectLinks(cfg Config, locks projectLocks, scope *doctorProjectScope) error {
	// H2: validate EVERY target root against the project boundary BEFORE any
	// status inspection or repair runs. A targetRoot spelled through a
	// symbolic link (ws-link/proj, proj/linkdir/reenter, ...) must never
	// reach inspectLockEntryStatus, repairMissing, repairBroken or
	// declareMissing: those would follow the link and create or re-point
	// links OUTSIDE the project, and the boundary error would only surface
	// later in checkLockResidue — after the damage was already done. Unsafe
	// roots are reported once here, fully skipped below, and excluded from
	// checkLockResidue so the same defect is never double-reported.
	unsafeTargetRoots := map[string]bool{}
	for _, targetRoot := range locks.order {
		lock := locks.byTarget[targetRoot]
		if err := validateTargetRootBoundaryForProject(cfg.ProjectRoot, lock.TargetRoot); err != nil {
			unsafeTargetRoots[targetRoot] = true
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "links",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("target root %s is unsafe for this project: %v", displayUserPath(lock.TargetRoot), err),
			})
		}
	}
	store, _, groupErr := readSkillGroupStoreIfExists()
	if groupErr != nil {
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "links",
			Level:    doctorLevelError,
			Message:  groupErr.Error(),
		})
		return nil
	}
	declared, err := resolveLinksWithGroupsStore(cfg, store)
	if err != nil {
		// A declared selector whose source is temporarily gone must not
		// mask the per-entry checks below: degrade to the lock-only view
		// and keep the resolution failure as a WARN hint. Entries whose
		// names still appear verbatim in the config declaration are then
		// treated as declared-but-unresolvable (ERROR, never fixed and
		// never silently pruned as undeclared residue).
		scope.Checks = append(scope.Checks, doctorCheck{
			Category: "links",
			Level:    doctorLevelWarn,
			Message:  fmt.Sprintf("declared links could not be fully resolved: %v", err),
		})
		declared = nil
	}
	// Declared items carry target paths relative to the project root; the
	// lock stores absolute ones. Normalize per project so comparisons do
	// not depend on the process working directory.
	for i := range declared {
		if !filepath.IsAbs(declared[i].Target) {
			declared[i].Target = filepath.Join(cfg.ProjectRoot, declared[i].Target)
		}
	}

	declaredByKey := map[string]LinkItem{}
	for _, item := range declared {
		declaredByKey[lockTargetKey(item.Target)] = item
	}
	// Fallback declaredness for degraded resolution (resolveErr != nil): a
	// lock entry whose Kind-qualified name/group still matches a selector
	// written in the config or a subscribed group counts as declared even
	// though resolution failed. Selectors are bucketed by Kind so a skills
	// selector can never rescue an agents or commands entry, and only entries
	// under the config's own target root are considered. This keeps a broken
	// source an ERROR (repairable) instead of silently reclassifying it as
	// undeclared residue after a transient library hiccup. When resolution
	// fully succeeded this matcher is never consulted: declaredByKey is the
	// single source of truth.
	degradedSelectors := buildDegradedSelectorSetsStore(cfg, store)
	degradeActive := err != nil
	lockedKeys := map[string]bool{}

	// cfgTargetUnsafe records whether the project's own configured target
	// root fails the same boundary validation; declareMissing drift repairs
	// below must never write through an unsafe root.
	cfgTargetUnsafe := false
	if strings.TrimSpace(cfg.TargetRoot) != "" {
		if err := validateTargetRootBoundaryForProject(cfg.ProjectRoot, cfg.TargetRoot); err != nil {
			cfgTargetUnsafe = true
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "links",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("configured target root %s is unsafe for this project: %v", displayUserPath(cfg.TargetRoot), err),
			})
		}
	}

	for _, targetRoot := range locks.order {
		if unsafeTargetRoots[targetRoot] {
			continue
		}
		lock := locks.byTarget[targetRoot]
		for _, entry := range lock.Entries {
			key := lockTargetKey(entry.Target)
			lockedKeys[key] = true
			// Undeclared entries are handled exclusively by checkLockResidue
			// (H3 split): the main loop only reports entries that some
			// declaration still claims, so undeclared broken/missing/changed
			// links are never double-reported or revived here.
			item, declaredHere := declaredByKey[key]
			if !declaredHere && degradeActive {
				if d.degradedEntryDeclared(entry, cfg, targetRoot, degradedSelectors) {
					// Degraded resolution: declared by name but unresolvable.
					item = LinkItem{
						Kind:        entry.Kind,
						Name:        entry.Name,
						Source:      entry.Source,
						Target:      entry.Target,
						OwnerGroups: entry.OwnerGroups,
						DirectOwner: entry.DirectOwner,
					}
					declaredHere = true
				}
			}
			if !declaredHere {
				continue
			}
			status := inspectLockEntryStatus(targetRoot, entry)
			switch status {
			case "ok":
				scope.Checks = append(scope.Checks, doctorCheck{
					Category: "links",
					Level:    doctorLevelOK,
					Message:  fmt.Sprintf("link ok: %s -> %s", displayUserPath(entry.Target), displayUserPath(entry.Source)),
				})
			case "missing":
				// A degraded-declared item carries only the stale lock source;
				// only a properly resolved declaration (present in
				// declaredByKey) may be auto-recreated.
				_, fullyResolved := declaredByKey[key]
				if d.fix && fullyResolved && doctorSourceUsable(item.Source) && doctorTargetAbsentOrEmpty(targetRoot, entry.Target) {
					if d.repairMissing(cfg.ProjectRoot, targetRoot, entry, item, scope) {
						scope.Checks = append(scope.Checks, doctorCheck{
							Category: "links",
							Level:    doctorLevelOK,
							Message:  fmt.Sprintf("recreated missing link: %s -> %s", displayUserPath(entry.Target), displayUserPath(item.Source)),
							Fixed:    true,
						})
						continue
					}
				}
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelError,
					Message:      fmt.Sprintf("missing link: %s (declared source %s)", displayUserPath(entry.Target), displayUserPath(item.Source)),
					SuggestedFix: fmt.Sprintf("run `%s apply` inside the project to recreate it", appName),
				})
			case "broken":
				brokenSource := entry.Source
				if !doctorSourceUsable(brokenSource) {
					// The recorded path is gone; if the skill still exists in
					// the project's effective library, relink against its new
					// location. Use the PROJECT-merged sourceRoot, never the
					// global-only d.sourceRoot.
					if fresh := doctorFindLockedSource(entry.Kind, entry.Name, cfg.SourceRoot); fresh != "" {
						brokenSource = fresh
					}
				}
				if d.fix && doctorSourceUsable(brokenSource) {
					if d.repairBroken(cfg.ProjectRoot, targetRoot, entry, brokenSource, scope) {
						scope.Checks = append(scope.Checks, doctorCheck{
							Category: "links",
							Level:    doctorLevelOK,
							Message:  fmt.Sprintf("repaired broken link: %s -> %s", displayUserPath(entry.Target), displayUserPath(brokenSource)),
							Fixed:    true,
						})
						continue
					}
				}
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelError,
					Message:      fmt.Sprintf("broken link: %s (source missing: %s)", displayUserPath(entry.Target), displayUserPath(entry.Source)),
					SuggestedFix: fmt.Sprintf("restore the source in the library; or back up the file, remove it, then run `%s unlink %s %s` and `%s apply` to relink", appName, entry.Kind, entry.Name, appName),
				})
			default: // changed: user replaced the target with a real file/dir.
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelWarn,
					Message:      fmt.Sprintf("changed target (user-modified, left untouched): %s", displayUserPath(entry.Target)),
					SuggestedFix: fmt.Sprintf("the lock entry stays; back up the replaced file or directory, remove it yourself, then run `%s apply` to re-establish the managed link (`%s unlink` is refused for changed targets; `apply --prune` is for undeclared residue only)", appName, appName),
				})
			}
		}
	}

	// Declaration drift: declared but not locked.
	for _, item := range declared {
		key := lockTargetKey(item.Target)
		if lockedKeys[key] {
			continue
		}
		fixed := false
		resolvedTargetRoot := cfg.TargetRoot
		if r, rerr := resolveTargetRootForProject(cfg.ProjectRoot, cfg.TargetRoot); rerr == nil {
			resolvedTargetRoot = r
		}
		// An unsafe configured target root must never receive drift repairs:
		// declareMissing would follow the symlinked root and create links
		// outside the project. Report the drift as an ERROR without writing.
		if !cfgTargetUnsafe && d.fix && doctorSourceUsable(item.Source) && doctorTargetAbsentOrEmpty(resolvedTargetRoot, item.Target) {
			fixed = d.declareMissing(cfg.ProjectRoot, cfg.TargetRoot, item, scope)
		}
		if fixed {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "links",
				Level:    doctorLevelOK,
				Message:  fmt.Sprintf("resynced declared-missing link: %s -> %s", displayUserPath(item.Target), displayUserPath(item.Source)),
				Fixed:    true,
			})
			continue
		}
		scope.Checks = append(scope.Checks, doctorCheck{
			Category:     "links",
			Level:        doctorLevelError,
			Message:      fmt.Sprintf("declared link missing from lock: %s -> %s", displayUserPath(item.Target), displayUserPath(item.Source)),
			SuggestedFix: fmt.Sprintf("run `%s apply` inside the project to bring the lock back in sync", appName),
		})
	}

	// Lock residue: locked but nothing declares it anymore. Roots already
	// reported as unsafe above are skipped so the defect is not reported
	// twice (checkLockResidue would otherwise repeat the boundary error).
	d.checkLockResidue(cfg, locks, declaredByKey, degradeActive, degradedSelectors, unsafeTargetRoots, scope)
	return nil
}

// checkLockResidue reports (and optionally cleans) lock entries that no
// declaration claims anymore. Each undeclared entry is classified exactly
// once: changed targets are kept untouched with a single WARN; dead broken
// links are removed by --fix; missing entries are stale artifacts cleaned by
// --fix and NEVER revived; everything else warns about apply --prune.
// While resolution is degraded, entries whose Kind-qualified names still
// match live config selectors are skipped: they stay declared, so they must
// never be pruned as residue.
func (d *doctorRunner) checkLockResidue(cfg Config, locks projectLocks, declaredByKey map[string]LinkItem, degradeActive bool, degradedSets degradedSelectorSets, unsafeTargetRoots map[string]bool, scope *doctorProjectScope) {
	for _, targetRoot := range locks.order {
		lock := locks.byTarget[targetRoot]
		// Roots whose boundary validation already failed in checkProjectLinks
		// were reported there; skip them here so the same defect is never
		// double-reported (and so their residue is never inspected through
		// the hostile symlinked root).
		if unsafeTargetRoots[targetRoot] {
			continue
		}
		// Validate the target boundary against the project root without
		// consulting the process CWD (C2), then derive the resolved absolute
		// root from the PROJECT layout so every status inspection and repair
		// below is independent of the process working directory.
		if err := validateTargetRootBoundaryForProject(cfg.ProjectRoot, lock.TargetRoot); err != nil {
			scope.Checks = append(scope.Checks, doctorCheck{
				Category: "links",
				Level:    doctorLevelError,
				Message:  fmt.Sprintf("target root %s is unsafe for this project: %v", displayUserPath(lock.TargetRoot), err),
			})
			continue
		}
		resolvedRoot := lock.TargetRoot
		if r, rerr := resolveTargetRootForProject(cfg.ProjectRoot, lock.TargetRoot); rerr == nil && r != "" {
			resolvedRoot = r
		}
		var residue []LockEntry
		for _, entry := range lock.Entries {
			key := lockTargetKey(entry.Target)
			if _, declared := declaredByKey[key]; declared {
				continue
			}
			// Degraded-resolution safety: if the entry still matches a live
			// Kind-bucketed config/group selector, it is DECLARED but
			// unresolvable — never treat it as undeclared residue (no
			// pruning, no double reporting; the main loop already flagged it
			// as an ERROR).
			if degradeActive && d.degradedEntryDeclared(entry, cfg, lock.TargetRoot, degradedSets) {
				continue
			}
			residue = append(residue, entry)
		}
		if len(residue) == 0 {
			continue
		}
		for _, entry := range residue {
			status := inspectLockEntryStatus(resolvedRoot, entry)
			switch status {
			case "changed":
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelWarn,
					Message:      fmt.Sprintf("undeclared target kept untouched (user-modified): %s", displayUserPath(entry.Target)),
					SuggestedFix: fmt.Sprintf("back up the replaced file or directory, remove it, then run `%s apply --prune` to drop the stale lock entry (`%s unlink` is refused for changed targets)", appName, appName),
				})
				continue
			case "broken":
				if doctorSourceUsable(entry.Source) {
					// The source still exists: this link moved out of every
					// declaration. Re-pointing is safe and lossless.
					if d.fix {
						if d.repairBroken(cfg.ProjectRoot, resolvedRoot, entry, "", scope) {
							scope.Checks = append(scope.Checks, doctorCheck{
								Category: "links",
								Level:    doctorLevelOK,
								Message:  fmt.Sprintf("resynced undeclared link to current source: %s -> %s", displayUserPath(entry.Target), displayUserPath(entry.Source)),
								Fixed:    true,
							})
							continue
						}
					}
					scope.Checks = append(scope.Checks, doctorCheck{
						Category:     "links",
						Level:        doctorLevelWarn,
						Message:      fmt.Sprintf("undeclared link points at a missing target: %s", displayUserPath(entry.Target)),
						SuggestedFix: fmt.Sprintf("run `%s apply --prune` inside the project to reconcile", appName),
					})
					continue
				}
				if fresh := doctorFindLockedSource(entry.Kind, entry.Name, cfg.SourceRoot); fresh != "" {
					if d.fix {
						if d.repairBroken(cfg.ProjectRoot, resolvedRoot, entry, fresh, scope) {
							scope.Checks = append(scope.Checks, doctorCheck{
								Category: "links",
								Level:    doctorLevelOK,
								Message:  fmt.Sprintf("resynced undeclared link to current source: %s -> %s", displayUserPath(entry.Target), displayUserPath(fresh)),
								Fixed:    true,
							})
							continue
						}
					}
					scope.Checks = append(scope.Checks, doctorCheck{
						Category:     "links",
						Level:        doctorLevelWarn,
						Message:      fmt.Sprintf("undeclared link source moved: %s (now %s)", displayUserPath(entry.Source), displayUserPath(fresh)),
						SuggestedFix: fmt.Sprintf("run `%s apply --prune` inside the project to reconcile", appName),
					})
					continue
				}
				// Dead undeclared link: source is gone and cannot be re-resolved.
				if d.fix {
					if d.repairResidue(cfg.ProjectRoot, resolvedRoot, entry, scope) {
						scope.Checks = append(scope.Checks, doctorCheck{
							Category: "links",
							Level:    doctorLevelOK,
							Message:  fmt.Sprintf("removed dead undeclared link: %s", displayUserPath(entry.Target)),
							Fixed:    true,
						})
						continue
					}
				}
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelWarn,
					Message:      fmt.Sprintf("undeclared dead link remains: %s (source missing)", displayUserPath(entry.Target)),
					SuggestedFix: fmt.Sprintf("run `%s unlink %s %s` to remove it", appName, entry.Kind, entry.Name),
				})
				continue
			case "missing":
				// Undeclared AND missing: nothing on disk and nothing declares
				// it. Never resurrect the link; just clean the stale entry.
				if d.fix {
					if d.repairResidue(cfg.ProjectRoot, resolvedRoot, entry, scope) {
						scope.Checks = append(scope.Checks, doctorCheck{
							Category: "links",
							Level:    doctorLevelOK,
							Message:  fmt.Sprintf("removed stale undeclared missing entry: %s", displayUserPath(entry.Target)),
							Fixed:    true,
						})
						continue
					}
				}
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelWarn,
					Message:      fmt.Sprintf("undeclared missing lock entry remains: %s", displayUserPath(entry.Target)),
					SuggestedFix: fmt.Sprintf("run `%s apply --prune` inside the project to reconcile", appName),
				})
				continue
			default:
				scope.Checks = append(scope.Checks, doctorCheck{
					Category:     "links",
					Level:        doctorLevelWarn,
					Message:      fmt.Sprintf("lock entry is no longer declared by config or groups: %s -> %s", displayUserPath(entry.Target), displayUserPath(entry.Source)),
					SuggestedFix: fmt.Sprintf("run `%s apply --prune` inside the project to reconcile", appName),
				})
			}
		}
	}
}

// buildDegradedSelectorSets buckets the config's link selectors and
// subscribed skill-group selectors by target Kind. It is consulted ONLY when
// full link resolution degraded, so a skills selector can never rescue an
// agents or commands entry and undeclared entries under a different target
// root stay residue.
func buildDegradedSelectorSetsStore(cfg Config, store *skillGroupStore) degradedSelectorSets {
	sets := degradedSelectorSets{
		exact:    map[string]map[string]bool{},
		prefixes: map[string][]string{},
		all:      map[string]bool{},
		groups:   map[string]bool{},
	}
	add := func(kind, sel string) {
		normSel := strings.Trim(strings.ReplaceAll(cleanArg(sel), "\\", "/"), "/")
		if normSel == "" {
			return
		}
		if isAllArg(normSel) {
			sets.all[kind] = true
			return
		}
		if strings.HasSuffix(normSel, "/*") {
			// Wildcard selector like "third-party/*" or "custom/*": treat the
			// category prefix as the match key ("custom" matches "custom/a").
			if p := strings.TrimSuffix(normSel, "/*"); p != "" {
				sets.prefixes[kind] = append(sets.prefixes[kind], p)
			}
			return
		}
		if kind == "skills" {
			// Any non-wildcard skills selector may reference a category
			// directory — a bare name ("custom" matches "custom/a") or a
			// multi-level classification path ("team/frontend" matches the
			// whole "team/frontend/..." subtree, e.g. group "team/frontend/ui")
			// — so record every one of them as a prefix as well as an exact
			// selector. Without the prefix recording, degraded resolution
			// after a skill-groups.json corruption would treat entries under
			// such a category as undeclared residue and let --fix remove them.
			sets.prefixes[kind] = append(sets.prefixes[kind], normSel)
		}
		if sets.exact[kind] == nil {
			sets.exact[kind] = map[string]bool{}
		}
		sets.exact[kind][normSel] = true
	}
	for kind, selectors := range cfg.Links {
		for _, sel := range selectors {
			add(kind, sel)
		}
	}
	for _, groupName := range cfg.SkillGroups {
		// Record the subscription BEFORE looking the group up: if the group
		// definition is missing from skill-groups.json (corruption or
		// deletion), its lock entries carry OwnerGroups that must stay
		// protected from --fix residue removal even though no selectors
		// can be expanded for the missing definition.
		sets.groups[groupName] = true
		if store == nil {
			continue
		}
		kinds, ok := store.groups[groupName]
		if !ok {
			continue
		}
		// P2: expand every kind of the group, not only skills, so degraded
		// resolution still protects rules/agents/commands/custom members.
		for _, kind := range kinds.kindNames() {
			for _, sel := range kinds.get(kind) {
				add(kind, sel)
			}
		}
	}
	return sets
}

// degradedSelectorSets is the Kind-bucketed degraded fallback matcher.
// empty sets mean "nothing is declared" — never a blanket rescue.
type degradedSelectorSets struct {
	exact    map[string]map[string]bool
	prefixes map[string][]string
	all      map[string]bool
	groups   map[string]bool
}

// degradedEntryDeclared decides, during degraded resolution only, whether a
// lock entry is still covered by the config declaration. The entry must be
// under the config's own target root and its Kind-bucketed selectors must
// match; a selector for one Kind never matches an entry of another Kind.
func (d *doctorRunner) degradedEntryDeclared(entry LockEntry, cfg Config, entryTargetRoot string, sets degradedSelectorSets) bool {
	// Only entries under the config's own (resolved) target root are
	// protected: an entry locked under another target root was declared by
	// a different targetRoot config and must stay residue here.
	cfgRoot, err := resolveTargetRootForProject(cfg.ProjectRoot, cfg.TargetRoot)
	if err == nil && cfgRoot != "" {
		entryRoot, eerr := resolveTargetRootForProject(cfg.ProjectRoot, entryTargetRoot)
		if eerr != nil || !sameCleanPath(cfgRoot, entryRoot) {
			return false
		}
	}
	normName := strings.Trim(strings.ReplaceAll(entry.Name, "\\", "/"), "/")
	normGroup := strings.Trim(strings.ReplaceAll(entry.Group, "\\", "/"), "/")
	if sets.all[entry.Kind] {
		return true
	}
	bucket := sets.exact[entry.Kind]
	if bucket[normName] || (normGroup != "" && (bucket[normGroup] || bucket[normGroup+"/"+normName])) {
		return true
	}
	for _, p := range sets.prefixes[entry.Kind] {
		if normGroup == p || strings.HasPrefix(normGroup, p+"/") || normName == p || strings.HasPrefix(normName, p+"/") {
			return true
		}
	}
	// Subscribed skill groups rescue entries of ANY kind carrying that
	// group in their ownership chain (P2 multi-kind: rules/agents/commands
	// and custom kinds get the same fail-closed protection as skills).
	// Checked after (not short-circuited by) the exact/prefix buckets: a
	// project subscribed only through skillGroups whose definition vanished
	// from skill-groups.json still owns entries carrying the missing group
	// in OwnerGroups, and those entries must not be dropped as undeclared
	// residue by --fix.
	if len(sets.groups) > 0 {
		for _, owner := range entry.OwnerGroups {
			if sets.groups[owner] {
				return true
			}
		}
	}
	return false
}

// doctorSourceUsable reports whether a link source still exists on disk.
func doctorSourceUsable(source string) bool {
	info, err := os.Stat(source)
	return err == nil && info.Mode() != 0
}

// doctorTargetAbsentOrEmpty reports whether the recorded target path is
// absent or an empty directory (safe to recreate into).
func doctorTargetAbsentOrEmpty(targetRoot, target string) bool {
	info, err := os.Lstat(target)
	if err != nil {
		return os.IsNotExist(err)
	}
	if !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(target)
	return err == nil && len(entries) == 0
}

// noteCommitFailure surfaces a linkOpLog.commit() failure (the repair itself
// succeeded; only staged-backup disposal failed) as a WARN check instead of
// silently discarding the error.
func (d *doctorRunner) noteCommitFailure(scope *doctorProjectScope, target string, err error) {
	if err == nil || scope == nil {
		return
	}
	scope.Checks = append(scope.Checks, doctorCheck{
		Category: "links",
		Level:    doctorLevelWarn,
		Message:  fmt.Sprintf("repaired %s but failed to discard staged backup: %v", displayUserPath(target), err),
	})
}

// repairMissing recreates a declared link whose target vanished.
func (d *doctorRunner) repairMissing(projectRoot, targetRoot string, entry LockEntry, item LinkItem, scope *doctorProjectScope) bool {
	return d.relink(projectRoot, targetRoot, entry, item, scope)
}

// repairBroken re-points a broken symlink/junction whose source is intact.
// sourceOverride lets the caller supply a freshly resolved library path
// when the recorded source has moved.
func (d *doctorRunner) repairBroken(projectRoot, targetRoot string, entry LockEntry, sourceOverride string, scope *doctorProjectScope) bool {
	source := entry.Source
	if sourceOverride != "" {
		source = sourceOverride
	}
	item := LinkItem{
		Kind:   entry.Kind,
		Name:   entry.Name,
		Source: source,
		Target: entry.Target,
	}
	return d.relink(projectRoot, targetRoot, entry, item, scope)
}

// relink removes the dead/broken recorded link and recreates it, then
// verifies the final status and updates the project lock entry's Source and
// LinkType. When the source moved, the recreated link must resolve through
// the NEW source, so the final status is checked against the item actually
// linked, not the stale lock entry. All lock IO goes through the
// project-root-aware helpers (never the process CWD).
func (d *doctorRunner) relink(projectRoot, targetRoot string, entry LockEntry, item LinkItem, scope *doctorProjectScope) bool {
	opts := Options{TargetRoot: targetRoot, Force: true}
	// Stage every filesystem mutation through the op log so a failed lock
	// write can roll the target back to its original state. existing=&entry
	// lets inspectLink recognize the recorded managed link (broken symlink
	// pointing at the stale recorded source) as the entry being repaired
	// instead of demanding --force from a repair that IS the force.
	opLog := &linkOpLog{}
	linkType, err := ensureLinkWithLog(item, opts, &entry, opLog)
	if err != nil {
		_ = opLog.rollback()
		return false
	}
	// Persist the refreshed Source and real LinkType back into the project's
	// lock file so a follow-up `agstow status` reports ok and `unlink` works.
	lock, lockErr := readLockForProject(projectRoot, targetRoot)
	if lockErr != nil {
		// A lock read failure must never be silently skipped: without the
		// lock update the recreated link would be invisible to `unlink`.
		_ = opLog.rollback()
		return false
	}
	key := lockTargetKey(item.Target)
	updated := false
	for i := range lock.Entries {
		if lockTargetKey(lock.Entries[i].Target) == key {
			lock.Entries[i].Source = filepath.Clean(item.Source)
			if linkType != "" {
				lock.Entries[i].LinkType = linkType
			}
			updated = true
			break
		}
	}
	if updated {
		if err := writeLockForProject(projectRoot, targetRoot, lock); err != nil {
			// Roll back the recreated/replaced link: leave the project
			// exactly as it was before the repair attempt.
			_ = opLog.rollback()
			return false
		}
	}
	if commitErr := opLog.commit(); commitErr != nil {
		// The repair itself succeeded; only backup disposal failed. Report it
		// instead of failing the check silently.
		d.noteCommitFailure(scope, entry.Target, commitErr)
	}
	verified := entry
	verified.Source = filepath.Clean(item.Source)
	verified.LinkType = linkType
	if verified.LinkType == "" {
		verified.LinkType = entry.LinkType
	}
	return inspectLockEntryStatus(targetRoot, verified) == "ok"
}

// doctorFindLockedSource re-resolves a lock entry's source through the
// current skill library. The locked absolute source path may have moved
// (library reorganization, or the recorded path simply vanishes); if the
// skill still exists under the configured sourceRoot it is safe to
// recreate the link pointing at the current location.
func doctorFindLockedSource(kind, name, sourceRoot string) string {
	if strings.TrimSpace(sourceRoot) == "" || kind != "skills" || name == "" {
		return ""
	}
	skillsRoot := filepath.Join(sourceRoot, "skills")
	if _, err := os.Stat(skillsRoot); err != nil {
		return ""
	}
	matches, err := findSkillMatches(skillsRoot, name)
	if err != nil || len(matches) != 1 {
		return ""
	}
	return matches[0].path
}

// declareMissing recreates a declared-but-unlocked link and records it in
// the project lock, reusing the same ownership/lock write path as apply.
// After the lock write, verification uses the ACTUAL persisted entry (with
// its real LinkType — hardlink/junction/symlink), never a hardcoded guess.
func (d *doctorRunner) declareMissing(projectRoot, targetRoot string, item LinkItem, scope *doctorProjectScope) bool {
	// Resolve targetRoot against the project root first: a relative
	// cfg.TargetRoot (e.g. ".claude") must never be interpreted against the
	// process CWD, or applyLinksToLock's containment validation rejects the
	// absolute item target as escaping the (CWD-derived) targetRoot.
	resolvedTargetRoot, err := resolveTargetRootForProject(projectRoot, targetRoot)
	if err != nil {
		return false
	}
	opts := Options{TargetRoot: resolvedTargetRoot}
	lock, err := readLockForProject(projectRoot, targetRoot)
	if err != nil {
		return false
	}
	opLog := &linkOpLog{}
	targets, err := applyLinksToLock([]LinkItem{item}, opts, &lock, opLog, ownershipMerge)
	if err != nil {
		_ = opLog.rollback()
		return false
	}
	if len(targets) == 0 {
		_ = opLog.rollback()
		return false
	}
	if err := writeLockForProject(projectRoot, targetRoot, lock); err != nil {
		// The lock write failed: restore the pre-repair filesystem state
		// (remove staged links) instead of leaving half-installed state.
		_ = opLog.rollback()
		return false
	}
	// Re-read the lock and verify with the real stored entry (real LinkType).
	reread, err := readLockForProject(projectRoot, targetRoot)
	if err != nil {
		_ = opLog.rollback()
		return false
	}
	key := lockTargetKey(item.Target)
	for i := range reread.Entries {
		if lockTargetKey(reread.Entries[i].Target) == key {
			ok := inspectLockEntryStatus(resolvedTargetRoot, reread.Entries[i]) == "ok"
			if ok {
				d.noteCommitFailure(scope, item.Target, opLog.commit())
			} else {
				_ = opLog.rollback()
			}
			return ok
		}
	}
	_ = opLog.rollback()
	return false
}

// repairResidue removes a dead undeclared link and drops its lock entry.
// The removal is staged via the op log: if the lock write fails, the removed
// link is restored; on success the staged backup is committed away.
func (d *doctorRunner) repairResidue(projectRoot, targetRoot string, entry LockEntry, scope *doctorProjectScope) bool {
	opLog := &linkOpLog{}
	if err := stageRemoveLinkWithLog(targetRoot, entry, opLog); err != nil {
		_ = opLog.rollback()
		return false
	}
	lock, err := readLockForProject(projectRoot, targetRoot)
	if err != nil {
		_ = opLog.rollback()
		return false
	}
	idx := lock.targetIndex()
	key := lockTargetKey(entry.Target)
	if i, ok := idx[key]; ok && i >= 0 && i < len(lock.Entries) {
		lock.Entries = append(lock.Entries[:i], lock.Entries[i+1:]...)
	}
	if err := writeLockForProject(projectRoot, targetRoot, lock); err != nil {
		// Restore the link: the lock still references it, so the removal
		// must not survive a failed lock write.
		_ = opLog.rollback()
		return false
	}
	d.noteCommitFailure(scope, entry.Target, opLog.commit())
	return true
}

// pluralEntries returns "entry" or "entries" for human-readable counts.
func pluralEntries(n int) string {
	if n == 1 {
		return "entry"
	}
	return "entries"
}

// printDoctorReport renders the human-readable doctor report.
func printDoctorReport(report doctorReport) {
	fmt.Println("agstow doctor report")
	fmt.Println("== global ==")
	printDoctorScope(report.Global)
	for _, project := range report.Projects {
		fmt.Println("== project ==")
		if project.Note != "" {
			fmt.Println("note:", project.Note)
		}
		if project.ProjectRoot != "" {
			fmt.Println("project:", project.ProjectRoot)
		}
		printDoctorScope(project)
	}
}

func printDoctorScope(scope doctorProjectScope) {
	if len(scope.Checks) == 0 {
		fmt.Println("  (no checks)")
		return
	}
	for _, check := range scope.Checks {
		fmt.Printf("  [%-5s] %s: %s\n", check.Level, check.Category, check.Message)
		if check.SuggestedFix != "" {
			fmt.Printf("         hint: %s\n", check.SuggestedFix)
		}
	}
}
