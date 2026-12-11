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

// projectView is the per-project listing entry for `agstow projects`.
type projectView struct {
	ProjectRoot   string   `json:"projectRoot"`
	StateDir      string   `json:"stateDir"`
	DirectoryID   string   `json:"directoryId"`
	TargetRoots   []string `json:"targetRoots"`
	Groups        []string `json:"groups"`
	ManagedLinks  int      `json:"managedLinks"`
	Health        string   `json:"health"`
	HealthyLinks  int      `json:"healthyLinks"`
	MissingLinks  int      `json:"missingLinks"`
	BrokenLinks   int      `json:"brokenLinks"`
	ChangedLinks  int      `json:"changedLinks"`
	ProjectOnDisk bool     `json:"projectOnDisk"`
	ProjectValid  bool     `json:"projectValid"`
	Note          string   `json:"note,omitempty"`
}

// projectViewReport is the structured output of `agstow projects`.
type projectViewReport struct {
	Projects []projectView `json:"projects"`
}

// projectPrunePlan is the structured output of `agstow projects prune`.
type projectPrunePlan struct {
	Removed []string `json:"removed"`
	Kept    []string `json:"kept"`
}

// projectForgetPlan is the structured output of `agstow projects forget --json`.
type projectForgetPlan struct {
	ProjectRoot string `json:"projectRoot"`
	StateDir    string `json:"stateDir"`
	Removed     bool   `json:"removed"`
}

func cmdProjects(args []string) error {
	if len(args) > 0 {
		switch {
		case strings.HasPrefix(args[0], "-"):
			// flags belong to the default listing mode
		case args[0] == "prune":
			return cmdProjectsPrune(args[1:])
		case args[0] == "forget":
			return cmdProjectsForget(args[1:])
		case args[0] == "help", args[0] == "-h", args[0] == "--help":
			printProjectsUsage()
			return nil
		default:
			return fmt.Errorf("unknown projects command %q; usage: %s projects|projects prune|projects forget [--dry-run] [--json]", args[0], appName)
		}
	}
	return cmdProjectsList(args)
}

func printProjectsUsage() {
	fmt.Printf("Usage:\n  %s projects [--json]\n  %s projects prune [--dry-run] [--json]\n  %s projects forget [<project-path>] [--dry-run] [--json]\n", appName, appName, appName)
}

// cmdProjectsList scans ~/.agstow/projects/ read-only and prints one block per
// registered project sorted by projectRoot (anomalous entries last by dir id).
func cmdProjectsList(args []string) error {
	fs := flag.NewFlagSet("projects", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output structured JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: %s projects [--json]", appName)
	}
	views, err := collectProjectViews()
	if err != nil {
		return err
	}
	if *jsonOut {
		data, err := json.MarshalIndent(projectViewReport{Projects: views}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	printProjectViews(views)
	return nil
}

// projectsRoot returns ~/.agstow/projects.
func projectsRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return projectsRootForHome(home), nil
}

func projectsRootForHome(home string) string {
	return filepath.Join(home, configDirName, projectsDirName)
}

// projectStateEntry is one directory under ~/.agstow/projects.
type projectStateEntry struct {
	dirID    string
	stateDir string
	cfg      Config
	exists   bool
	cfgErr   error
}

// collectProjectStateEntries scans ~/.agstow/projects read-only. Config and
// lock errors are captured per entry, not fatal: `projects` must surface the
// anomaly instead of hiding it.
func collectProjectStateEntries() ([]projectStateEntry, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return collectProjectStateEntriesForHome(home)
}

func collectProjectStateEntriesForHome(home string) ([]projectStateEntry, error) {
	root := projectsRootForHome(home)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []projectStateEntry
	for _, dirEntry := range entries {
		if !dirEntry.IsDir() {
			continue
		}
		stateDir := filepath.Join(root, dirEntry.Name())
		item := projectStateEntry{dirID: dirEntry.Name(), stateDir: stateDir}
		cfg, exists, err := readConfigIfExists(filepath.Join(stateDir, configFileName))
		if err != nil {
			item.cfgErr = err
		} else {
			item.cfg = cfg
			item.exists = exists
		}
		out = append(out, item)
	}
	return out, nil
}

// collectProjectViews builds the read-only per-project views.
// mergeViewTargetGroups collects the union of all target-level skillGroups
// declared in a v2 project state file (empty when absent or unreadable).
func mergeViewTargetGroups(statePath string) ([]string, error) {
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return nil, err
	}
	var groups []string
	for i := range view.Targets {
		groups = appendUniqueStrings(groups, view.Targets[i].SkillGroups...)
	}
	return groups, nil
}

// appendUniqueStrings appends values not yet present, keeping order.
func appendUniqueStrings(dst []string, values ...string) []string {
	for _, v := range values {
		if !stringSliceContains(dst, v) {
			dst = append(dst, v)
		}
	}
	return dst
}

// collectProjectViews builds the read-only per-project views.
func collectProjectViews() ([]projectView, error) {
	stateEntries, err := collectProjectStateEntries()
	if err != nil {
		return nil, err
	}
	views := make([]projectView, 0, len(stateEntries))
	for _, item := range stateEntries {
		view := projectView{
			StateDir:     item.stateDir,
			DirectoryID:  item.dirID,
			TargetRoots:  []string{},
			Groups:       []string{},
			Health:       "unknown",
			ProjectValid: true,
		}
		if item.cfgErr != nil {
			view.Note = item.cfgErr.Error()
			view.Health = "invalid"
			view.ProjectValid = false
			views = append(views, view)
			continue
		}
		if !item.exists {
			view.Note = "state directory has no " + configFileName
			view.Health = "invalid"
			view.ProjectValid = false
			views = append(views, view)
			continue
		}

		cfg := item.cfg
		root := strings.TrimSpace(cfg.ProjectRoot)
		if root == "" {
			view.Note = "config has no projectRoot"
			view.Health = "invalid"
			view.ProjectValid = false
			views = append(views, view)
			continue
		}
		view.ProjectRoot = root
		// P1 JSON contract: appending onto an EMPTY (non-nil) slice keeps
		// "groups": [] for projects with no subscribed groups; appending onto
		// nil (append([]string(nil), ...)) would serialize "groups": null.
		view.Groups = append([]string{}, cfg.SkillGroups...)
		sort.Strings(view.Groups)
		// v2 projects subscribe per target; surface every target's groups
		// (deduplicated, sorted) so multi-kind declarations stay visible.
		statePath := filepath.Join(item.stateDir, configFileName)
		if viewTargetGroups, mergeErr := mergeViewTargetGroups(statePath); mergeErr == nil && len(viewTargetGroups) > 0 {
			view.Groups = appendUniqueStrings(view.Groups, viewTargetGroups...)
			sort.Strings(view.Groups)
		}

		// projectRoot hash must match the state directory name <project-sha256>.
		expected, dirErr := projectStateDir(root)
		if dirErr != nil {
			view.Note = dirErr.Error()
			view.Health = "invalid"
			view.ProjectValid = false
			views = append(views, view)
			continue
		}
		if filepath.Clean(expected) != filepath.Clean(item.stateDir) {
			view.Note = "projectRoot hash does not match its registered state directory"
			view.Health = "invalid"
			view.ProjectValid = false
			views = append(views, view)
			continue
		}

		if info, statErr := os.Stat(root); statErr != nil {
			if os.IsNotExist(statErr) {
				view.ProjectOnDisk = false
				view.Note = "projectRoot is missing on disk"
			} else {
				// Permission errors etc. must not be misreported as a missing
				// project root: fail closed as "invalid" with the real error.
				view.ProjectOnDisk = true // unknown, assume present
				view.Note = fmt.Sprintf("cannot stat projectRoot: %v", statErr)
				view.Health = "invalid"
				view.ProjectValid = false
				views = append(views, view)
				continue
			}
			view.Health = "orphan"
		} else if !info.IsDir() {
			view.ProjectOnDisk = false
			view.Note = "projectRoot is not a directory"
			view.Health = "orphan"
		} else {
			view.ProjectOnDisk = true
		}

		locks, lockErr := collectProjectLocks(item.stateDir, root)
		if lockErr != nil {
			view.Note = joinNote(view.Note, lockErr.Error())
			view.Health = "invalid"
			view.ProjectValid = false
			views = append(views, view)
			continue
		}

		view.TargetRoots = append(view.TargetRoots, locks.order...)
		view.ManagedLinks = locks.totalEntries
		for targetRoot, lock := range locks.byTarget {
			for _, entry := range lock.Entries {
				switch inspectLockEntryStatus(targetRoot, entry) {
				case "missing":
					view.MissingLinks++
				case "broken":
					view.BrokenLinks++
				case "changed":
					view.ChangedLinks++
				default:
					view.HealthyLinks++
				}
			}
		}
		// A project whose root vanished from disk is an orphan regardless of
		// how its stale links classify; the orphan check must win over the
		// degraded classification.
		switch {
		case !view.ProjectOnDisk:
			view.Health = "orphan"
		case view.MissingLinks+view.BrokenLinks+view.ChangedLinks > 0:
			view.Health = "degraded"
		default:
			view.Health = "ok"
		}
		views = append(views, view)
	}

	sort.SliceStable(views, func(i, j int) bool {
		a, b := views[i], views[j]
		aRoot, bRoot := strings.TrimSpace(a.ProjectRoot), strings.TrimSpace(b.ProjectRoot)
		if (aRoot == "") != (bRoot == "") {
			return bRoot == ""
		}
		if aRoot != bRoot {
			return aRoot < bRoot
		}
		return a.DirectoryID < b.DirectoryID
	})
	return views, nil
}

func joinNote(existing, extra string) string {
	switch {
	case existing == "":
		return extra
	case existing == extra:
		return existing
	default:
		return existing + "; " + extra
	}
}

// projectLocks aggregates a project's lock files across its state locks dir.
type projectLocks struct {
	order        []string
	byTarget     map[string]Lock
	totalEntries int
}

// forTarget returns a view of the locks containing only the given target
// root's lock (used by doctor to scope per-target checks). H6: targetRoot is
// resolved against the EXPLICIT projectRoot (never the CWD), so running
// doctor --all-projects from another directory cannot mis-scope locks.
func (l projectLocks) forTarget(projectRoot, targetRoot string) projectLocks {
	out := projectLocks{order: []string{}, byTarget: map[string]Lock{}, totalEntries: 0}
	requested, err := resolveTargetRootForProject(projectRoot, targetRoot)
	if err != nil {
		requested = targetRoot
	}
	for _, key := range l.order {
		if sameTargetPath(key, requested) {
			lock := l.byTarget[key]
			out.order = append(out.order, key)
			out.byTarget[key] = lock
			out.totalEntries += len(lock.Entries)
		}
	}
	return out
}

// collectProjectLocks reads every <sha256>.lock.json under
// ~/.agstow/projects/<id>/locks/. Each lock stores its own TargetRoot, so the
// file is validated against the target root it records (relative target roots
// resolve against the project root). Validation reports the real error for
// the offending file instead of an unrelated earlier failure, and lock files
// describing the same target root (case variants on case-insensitive
// filesystems) are deduplicated on the canonical target root.
func collectProjectLocks(stateDir, projectRoot string) (projectLocks, error) {
	var out projectLocks
	out.byTarget = map[string]Lock{}
	locksDir := filepath.Join(stateDir, projectLocksDir)
	entries, err := os.ReadDir(locksDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	canonProjectRoot, err := canonicalTargetRootPath(projectRoot)
	if err != nil {
		return out, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lock.json") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		path := filepath.Join(locksDir, name)
		lock, ok, err := readLockFileIfExists(path)
		if err != nil {
			return out, fmt.Errorf("invalid lock file %s: %w", path, err)
		}
		if !ok {
			continue
		}
		// Validate against the target root recorded IN the lock (relative
		// target roots resolve against the project root), so a broken file
		// yields its own precise error instead of a misleading fallback.
		recorded := strings.TrimSpace(lock.TargetRoot)
		targetRootForValidation := recorded
		if !filepath.IsAbs(targetRootForValidation) {
			targetRootForValidation = filepath.Join(canonProjectRoot, targetRootForValidation)
		}
		canonTarget, terr := canonicalTargetRootPath(targetRootForValidation)
		if terr != nil {
			return out, fmt.Errorf("invalid lock file %s: %w", path, terr)
		}
		if err := validateLockForTargetRoot(lock, canonTarget, path); err != nil {
			return out, err
		}
		key := filepath.Clean(canonTarget)
		if _, dup := out.byTarget[key]; dup {
			return out, fmt.Errorf("duplicate lock files for target root %s in %s", lock.TargetRoot, locksDir)
		}
		out.byTarget[key] = lock
		out.order = append(out.order, key)
		out.totalEntries += len(lock.Entries)
	}
	return out, nil
}

// printProjectViews renders the human-readable projects listing.
func printProjectViews(views []projectView) {
	if len(views) == 0 {
		fmt.Printf("no registered projects; run `%s import` in a project to register it\n", appName)
		return
	}
	fmt.Printf("%d registered project(s):\n", len(views))
	for _, v := range views {
		fmt.Printf("- %s\n", displayProjectRoot(v))
		fmt.Printf("    health=%s", v.Health)
		if v.ProjectOnDisk {
			fmt.Print(", projectRoot on disk")
		} else {
			fmt.Print(", projectRoot missing on disk")
		}
		if len(v.TargetRoots) > 0 {
			fmt.Printf(", targets=[%s]", strings.Join(v.TargetRoots, ", "))
		}
		if len(v.Groups) > 0 {
			fmt.Printf(", groups=[%s]", strings.Join(v.Groups, ", "))
		}
		fmt.Printf(", links=%d (ok=%d missing=%d broken=%d changed=%d)\n",
			v.ManagedLinks, v.HealthyLinks, v.MissingLinks, v.BrokenLinks, v.ChangedLinks)
		if v.Note != "" {
			fmt.Printf("    note: %s\n", v.Note)
		}
	}
}

func displayProjectRoot(v projectView) string {
	if strings.TrimSpace(v.ProjectRoot) == "" {
		return v.StateDir + " (no projectRoot)"
	}
	return v.ProjectRoot
}

// rejectUnsafeProjectStateDir refuses any state directory that is not an
// immediate child of ~/.agstow/projects/ or that sits under a symbolic-link
// path component (checked without dereferencing). All prune/forget writes go
// through this guard so a hostile or mislabeled directory can never cause
// agstow to create .state.lock files in, or delete, external locations.
func rejectUnsafeProjectStateDir(stateDir string) error {
	root, err := projectsRoot()
	if err != nil {
		return err
	}
	cleanState := filepath.Clean(stateDir)
	cleanRoot := filepath.Clean(root)
	if !pathWithin(cleanRoot, cleanState) {
		return fmt.Errorf("state directory %s escapes %s", cleanState, cleanRoot)
	}
	rel, err := filepath.Rel(cleanRoot, cleanState)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.Contains(rel, string(filepath.Separator)) {
		return fmt.Errorf("state directory %s is not a direct child of %s", cleanState, cleanRoot)
	}
	// Refuse a symlinked home directory, ~/.agstow or ~/.agstow/projects:
	// the ancestor walk below starts at the projects dir, so the top-level
	// home + agstow tree itself must be verified explicitly.
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		return homeErr
	}
	agstowDir := filepath.Dir(cleanRoot)
	for _, top := range []string{filepath.Clean(home), agstowDir, cleanRoot} {
		info, lerr := os.Lstat(top)
		if lerr != nil {
			// Fail closed: an unreadable ancestor (permission denied, EIO,
			// ...) is exactly the situation where an undetected symlink
			// swap could redirect project state, so it must never be
			// silently ignored.
			return fmt.Errorf("could not inspect agstow state root %s: %w", top, lerr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("agstow state root %s is a symbolic link", top)
		}
	}
	if err := rejectSymlinkAncestors(filepath.Dir(cleanRoot), cleanState); err != nil {
		return err
	}
	info, err := os.Lstat(cleanState)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("state directory %s does not exist", cleanState)
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("state directory %s is not a directory", cleanState)
	}
	return nil
}

// cmdProjectsPrune removes zombie project state directories. Read-only
// discovery classifies candidates; the actual deletion re-verifies each
// decision under the global skill-groups lock plus the project .state.lock
// (lock order: global first), deletes only children of the state directory
// (never RemoveAll on the directory itself), and removes the directory only
// after the lock handle is released — keeping Windows NTFS free of
// ERROR_SHARING_VIOLATION and safe against TOCTOU races between the
// classification scan and the locked re-check.
func cmdProjectsPrune(args []string) error {
	fs := flag.NewFlagSet("projects prune", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview removals without deleting anything")
	jsonOut := fs.Bool("json", false, "output structured JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: %s projects prune [--dry-run] [--json]", appName)
	}
	stateEntries, err := collectProjectStateEntries()
	if err != nil {
		return err
	}
	plan := projectPrunePlan{Removed: []string{}, Kept: []string{}}
	for _, item := range stateEntries {
		keepReason := projectPruneDecision(item)
		if keepReason == "" {
			plan.Removed = append(plan.Removed, item.stateDir)
		} else {
			plan.Kept = append(plan.Kept, item.stateDir)
		}
		if !*jsonOut {
			if keepReason == "" {
				fmt.Printf("PRUNE %s\n", item.stateDir)
			} else {
				fmt.Printf("KEEP %s (%s)\n", item.stateDir, keepReason)
			}
		}
	}
	if !*jsonOut && len(plan.Removed) == 0 {
		fmt.Println("nothing to prune; all registered projects look alive")
	}
	if *dryRun {
		if *jsonOut {
			data, err := json.MarshalIndent(plan, "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(data))
		}
		return nil
	}
	for _, dir := range plan.Removed {
		removed, err := pruneProjectStateDir(dir)
		if err != nil {
			return err
		}
		if !removed {
			// The locked re-check classified this directory as alive; keep
			// the JSON plan consistent with what actually happened on disk.
			plan.Kept = append(plan.Kept, dir)
			plan.Removed = removeStringFromSlice(plan.Removed, dir)
		}
		if !*jsonOut {
			if removed {
				fmt.Printf("REMOVED %s\n", dir)
			} else {
				fmt.Printf("KEPT %s (state changed under lock; re-classified as alive)\n", dir)
			}
		}
	}
	if *jsonOut {
		data, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
	}
	return nil
}

// projectPruneDecision returns "" when the state directory is a prunable
// zombie (projectRoot gone from disk, or fully empty record) or a keep reason
// otherwise. Suspicious non-empty directories (invalid config, missing
// agstow.json, no projectRoot) are always kept.
func projectPruneDecision(item projectStateEntry) string {
	if item.cfgErr != nil {
		return "config invalid; keeping suspicious state directory"
	}
	if !item.exists {
		return "no " + configFileName + "; keeping suspicious state directory"
	}
	root := strings.TrimSpace(item.cfg.ProjectRoot)
	if root == "" {
		return "config has no projectRoot; keeping suspicious state directory"
	}
	if !filepath.IsAbs(root) {
		// A relative projectRoot can never match how import registers
		// projects (canonical absolute); keep it rather than guessing.
		return "projectRoot is not an absolute path; keeping suspicious state directory"
	}
	// Verify the claimed projectRoot hashes EXACTLY to this state directory
	// BEFORE touching the filesystem: a forged projectRoot must never be
	// stat'd (let alone deleted) based on its claimed path.
	expected, err := projectStateDir(root)
	if err != nil || !sameCleanPath(expected, item.stateDir) {
		return "projectRoot does not match its registered state directory; keeping suspicious state directory"
	}
	if info, err := os.Stat(root); err != nil {
		if os.IsNotExist(err) {
			return "" // projectRoot gone: prunable
		}
		// Permission errors and other stat failures fail closed.
		return fmt.Sprintf("cannot stat projectRoot %s: %v; keeping state directory", root, err)
	} else if !info.IsDir() {
		return "" // projectRoot replaced by a non-directory: prunable
	}
	// Fully empty record: no declared links, no subscribed groups, and no
	// lock entries anywhere under the state directory. v2 projects declare
	// per target, so the view (v1 or v2) decides emptiness.
	statePath := filepath.Join(item.stateDir, configFileName)
	empty, viewErr := viewHasNoDeclarations(statePath)
	if viewErr == nil && empty {
		locks, lockErr := collectProjectLocks(item.stateDir, root)
		if lockErr != nil {
			return "lock files unreadable; keeping suspicious state directory"
		}
		if locks.totalEntries == 0 {
			return "" // empty record: prunable
		}
		return "project still holds managed link lock entries; keeping state directory"
	}
	return "project still declares links or subscribes to skill groups; keeping state directory"
}

// viewHasNoDeclarations reports whether the project state file (v1 or v2)
// carries no skill group subscriptions and no link declarations at all.
func viewHasNoDeclarations(statePath string) (bool, error) {
	view, err := readProjectConfigView(statePath)
	if err != nil {
		return false, err
	}
	for i := range view.Targets {
		// L2: links carrying only empty selector lists count as no
		// declarations, matching viewIsEmptyTargets semantics.
		if len(view.Targets[i].SkillGroups) > 0 || !isEmptyLinks(view.Targets[i].Links) {
			return false, nil
		}
	}
	return true, nil
}

// pruneProjectStateDir deletes a zombie state directory under the proper lock
// order with TOCTOU re-verification and Windows-safe directory removal:
//
//  1. acquire the global skill-groups lock, then the target .state.lock;
//  2. under both locks, re-run the prune decision on freshly read state —
//     if anything changed since the unlocked scan, skip safely;
//  3. inside the callback, delete every child of the state directory except
//     .state.lock itself (which is an open lock handle);
//  4. only AFTER the callback returned and the lock handle is closed, remove
//     the .state.lock file and then the now-empty directory. If a concurrent
//     writer recreated state meanwhile, the removals are skipped instead of
//     deleting freshly written state.
func pruneProjectStateDir(stateDir string) (bool, error) {
	if err := rejectUnsafeProjectStateDir(stateDir); err != nil {
		return false, err
	}
	// TOCTOU guard: if the state directory was concurrently deleted before we
	// take the lock, treat it as removed instead of letting withLockFile's
	// MkdirAll resurrect a zombie directory containing only .state.lock.
	if info, err := os.Lstat(stateDir); err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		return false, err
	} else if !info.IsDir() {
		return false, fmt.Errorf("state directory %s is not a directory", stateDir)
	}
	removed := false
	if err := withStateLock(skillGroupsStateLockFileName, func() error {
		return withProjectStateLockFromStateDir(stateDir, func() error {
			// Zombie-resurrection guard: withLockFile created .state.lock
			// (MkdirAll + O_CREATE) even though the directory had been
			// deleted concurrently while we waited on the lock. If the ONLY
			// entry is that fresh lock file, the registration is gone —
			// proceed straight to the final lock-file/dir removal below.
			if remaining, rerr := os.ReadDir(stateDir); rerr == nil && len(remaining) == 1 && remaining[0].Name() == projectStateLockFileName {
				return nil
			}
			// TOCTOU guard: re-read the state and re-run the prune decision
			// under the locks. A concurrent import may have revived this
			// directory between the unlocked scan and now.
			entries, err := collectProjectStateEntries()
			if err != nil {
				return err
			}
			for _, item := range entries {
				if !sameCleanPath(item.stateDir, stateDir) {
					continue
				}
				if reason := projectPruneDecision(item); reason != "" {
					return errSkipPrune
				}
				break
			}
			if err := removeStateDirChildren(stateDir); err != nil {
				return err
			}
			return nil
		})
	}); err != nil {
		if errors.Is(err, errSkipPrune) {
			return false, nil
		}
		return false, err
	}
	// The .state.lock handle is closed at this point; removing the lock file
	// and the directory can no longer trigger ERROR_SHARING_VIOLATION on
	// Windows. If a concurrent writer recreated a child (e.g. a new lock or
	// config file) after our child sweep, the directory is no longer empty
	// and we skip instead of deleting fresh state.
	lockPath := filepath.Join(stateDir, projectStateLockFileName)
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("remove state lock %s: %w", lockPath, err)
	}
	if err := os.Remove(stateDir); err != nil {
		if os.IsNotExist(err) {
			return true, nil
		}
		entries, listErr := os.ReadDir(stateDir)
		if listErr == nil && len(entries) > 0 {
			// Fresh state was written concurrently after the lock was
			// released; keep it instead of deleting fresh data.
			return false, nil
		}
		// An empty-but-undeletable directory or an unreadable one must
		// surface the real error (permissions, EBUSY, ...) instead of being
		// silently swallowed.
		return false, fmt.Errorf("remove state directory %s: %w", stateDir, err)
	}
	removed = true
	return removed, nil
}

// errSkipPrune signals "re-classified as alive under lock; keep".
var errSkipPrune = errors.New("project state is no longer prunable")

// removeStateDirChildren deletes every child of the state directory except
// .state.lock (the open lock file). Never deletes the directory itself.
func removeStateDirChildren(stateDir string) error {
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var firstErr error
	for _, entry := range entries {
		if entry.Name() == projectStateLockFileName {
			continue
		}
		if err := os.RemoveAll(filepath.Join(stateDir, entry.Name())); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return fmt.Errorf("clear state directory %s: %w", stateDir, firstErr)
	}
	return nil
}

// withProjectStateLockFromStateDir acquires the .state.lock of an existing
// state directory without needing a resolvable projectRoot.
func withProjectStateLockFromStateDir(stateDir string, fn func() error) error {
	return withLockFile(filepath.Join(stateDir, projectStateLockFileName), fn)
}

// removeStringFromSlice drops the first occurrence of want from values,
// preserving the order of the remaining elements.
func removeStringFromSlice(values []string, want string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != want {
			out = append(out, v)
		}
	}
	return out
}

// cmdProjectsForget unregisters a single project by removing only its central
// state directory. The optional project path is expanded exactly once and
// only when explicitly passed on the command line; the implicit
// current-directory default is used verbatim (no re-expansion of discovered
// paths). Deletion follows the same lock order and Windows-safe removal
// sequence as prune, re-verifying registration under the project lock.
func cmdProjectsForget(args []string) error {
	fs := flag.NewFlagSet("projects forget", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "preview removal without deleting anything")
	jsonOut := fs.Bool("json", false, "output structured JSON")
	reordered, rerr := reorderFlags(args, map[string]bool{})
	if rerr != nil {
		return rerr
	}
	if err := fs.Parse(reordered); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return fmt.Errorf("usage: %s projects forget [<project-path>] [--dry-run] [--json]", appName)
	}
	// Only an explicitly passed command-line argument undergoes environment
	// variable expansion; the discovered cwd default is used verbatim.
	var expanded string
	if fs.NArg() == 1 {
		expanded = expandVars(fs.Arg(0))
		if !filepath.IsAbs(expanded) {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			expanded = filepath.Join(cwd, expanded)
		}
	} else {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		expanded = filepath.Clean(cwd)
	}
	expanded = filepath.Clean(expanded)
	stateDir, err := projectStateDir(expanded)
	if err != nil {
		return err
	}
	// Safety gate BEFORE any stat or dry-run output: reject state directories
	// that alias, traverse, or live inside ~/.agstow itself (including a
	// symlinked ~/.agstow), so `--dry-run` can never even preview an unsafe
	// deletion and no os.Stat follows a forged path. A missing state
	// directory keeps the friendly unregistered message instead.
	if err := rejectUnsafeProjectStateDir(stateDir); err != nil {
		if os.IsNotExist(errors.Unwrap(err)) || strings.Contains(err.Error(), "does not exist") {
			return fmt.Errorf("project %s is not registered with %s (no state directory %s); run `%s import` inside the project first", expanded, appName, stateDir, appName)
		}
		return err
	}
	if _, err := os.Stat(filepath.Join(stateDir, configFileName)); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("project %s is not registered with %s (no state directory %s); run `%s import` inside the project first", expanded, appName, stateDir, appName)
		}
		return err
	}
	if *dryRun {
		if *jsonOut {
			data, err := json.MarshalIndent(projectForgetPlan{ProjectRoot: expanded, StateDir: stateDir, Removed: false}, "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(data))
			return nil
		}
		fmt.Printf("DRY-RUN would remove state directory %s (project %s); project files and links are not touched\n", stateDir, expanded)
		return nil
	}
	// Concurrent-deletion check immediately before locking: withLockFile
	// MkdirAll's the lock's parent directory, so locking a state directory
	// that a concurrent forget/prune just deleted would mint it back into
	// existence as a zombie dir holding only .state.lock. A state directory
	// that vanished is handled like any unregistered project: no lock at all.
	if info, lerr := os.Lstat(stateDir); lerr != nil {
		if os.IsNotExist(lerr) {
			return fmt.Errorf("project %s is not registered with %s (no state directory %s); run `%s import` inside the project first", expanded, appName, stateDir, appName)
		}
		return lerr
	} else if !info.IsDir() {
		return fmt.Errorf("state directory %s is not a directory", stateDir)
	}
	removed := true
	if err := withStateLock(skillGroupsStateLockFileName, func() error {
		return withProjectStateLockFromStateDir(stateDir, func() error {
			// Re-verify the project is still registered under the lock
			// (TOCTOU: a concurrent import/unimport may have raced us).
			if _, err := os.Stat(filepath.Join(stateDir, configFileName)); err != nil {
				if os.IsNotExist(err) {
					removed = false
					return nil
				}
				return err
			}
			if err := removeStateDirChildren(stateDir); err != nil {
				return err
			}
			return nil
		})
	}); err != nil {
		return err
	}
	if !removed {
		// The registration vanished under the lock (concurrent forget/prune).
		// Drop our own .state.lock and then the directory shell it created so
		// no zombie directory holding only a lock file is ever left behind.
		lockPath := filepath.Join(stateDir, projectStateLockFileName)
		if rmErr := os.Remove(lockPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return fmt.Errorf("remove state lock %s: %w", lockPath, rmErr)
		}
		if rmErr := os.Remove(stateDir); rmErr != nil && !os.IsNotExist(rmErr) {
			entries, listErr := os.ReadDir(stateDir)
			if listErr == nil && len(entries) > 0 {
				// Fresh concurrent state reappeared; keep it.
			} else {
				// Empty-but-undeletable or unreadable: surface the real error
				// instead of silently swallowing permission/busy failures.
				return fmt.Errorf("remove state directory %s: %w", stateDir, rmErr)
			}
		}
		if *jsonOut {
			data, err := json.MarshalIndent(projectForgetPlan{ProjectRoot: expanded, StateDir: stateDir, Removed: false}, "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(data))
			return nil
		}
		fmt.Printf("forget project %s: not registered anymore; nothing to do\n", expanded)
		return nil
	}
	// Lock handle closed; now remove the lock file and the directory itself
	// (see pruneProjectStateDir for the Windows-safety rationale).
	lockPath := filepath.Join(stateDir, projectStateLockFileName)
	if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove state lock %s: %w", lockPath, err)
	}
	if err := os.Remove(stateDir); err != nil && !os.IsNotExist(err) {
		entries, listErr := os.ReadDir(stateDir)
		if listErr == nil && len(entries) > 0 {
			// Fresh state appeared after the lock was released; keep it.
			removed = false
		} else {
			// Empty-but-undeletable or unreadable: surface the real error
			// instead of silently swallowing permission/busy failures.
			return fmt.Errorf("remove state directory %s: %w", stateDir, err)
		}
	}
	if *jsonOut {
		data, err := json.MarshalIndent(projectForgetPlan{ProjectRoot: expanded, StateDir: stateDir, Removed: removed}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}
	if removed {
		fmt.Printf("FORGOT %s (state directory removed)\n", stateDir)
		fmt.Printf("forget project %s: ok\n", expanded)
	} else {
		fmt.Printf("forget project %s: state changed concurrently; kept %s\n", expanded, stateDir)
	}
	return nil
}
