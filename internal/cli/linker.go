package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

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

func validateTargetRootBoundary(targetRoot string) error {
	if filepath.IsAbs(targetRoot) {
		absTargetRoot, err := absoluteCleanPath(targetRoot)
		if err != nil {
			return err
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
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return validateTargetRootBoundaryForProject(cwd, targetRoot)
}

func validateTargetRootBoundaryInProject(projectRoot, targetRoot string) error {
	return validateTargetRootBoundaryForProject(projectRoot, targetRoot)
}

func validateLinkItemsContainment(items []LinkItem, sourceRoot, targetRoot string) error {
	home, _ := os.UserHomeDir()
	return validateLinkItemsContainmentForHome(home, items, sourceRoot, targetRoot)
}

func validateLinkItemsContainmentForHome(home string, items []LinkItem, sourceRoot, targetRoot string) error {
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
	if strings.TrimSpace(home) != "" {
		if cr, cerr := canonicalAbsolutePath(remoteSkillsRootForHome(home)); cerr == nil {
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
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	return rejectTargetSymlinkAncestorsForProject(cwd, targetRoot, target)
}

func rejectTargetSymlinkAncestorsForProject(projectRoot, targetRoot, target string) error {
	if err := validateTargetRootBoundaryInProject(projectRoot, targetRoot); err != nil {
		return err
	}
	canonTargetRoot, err := resolveTargetRootForProject(projectRoot, targetRoot)
	if err != nil {
		return err
	}
	absProjectRoot, err := absoluteCleanPath(projectRoot)
	if err != nil {
		return err
	}
	var absTargetRoot string
	if filepath.IsAbs(targetRoot) {
		absTargetRoot = filepath.Clean(targetRoot)
	} else {
		absTargetRoot = filepath.Join(absProjectRoot, filepath.Clean(targetRoot))
	}

	var absTarget string
	if filepath.IsAbs(target) {
		absTarget = filepath.Clean(target)
	} else {
		absTarget = filepath.Join(absProjectRoot, filepath.Clean(target))
	}
	canonTarget, err := canonicalLinkPath(absTarget)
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
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return linkItemsDryRunForContext(ctx, items, opts)
}

func linkItemsDryRunForContext(ctx AppContext, items []LinkItem, opts Options) (map[string]struct{}, error) {
	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		targetRoot = targetRootFromItems(items)
	}
	lock, err := readLockForContext(ctx, targetRoot)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		printLineTo(ctx.out(), "nothing to link")
		return map[string]struct{}{}, nil
	}
	opts.DryRun = true
	targetSet := map[string]struct{}{}
	lockIdx := lock.targetIndex()
	for _, it := range items {
		key := lockTargetKey(it.Target)
		targetSet[key] = struct{}{}
		if _, err := ensureLinkWithLogForContext(ctx, it, opts, lock.entryByKey(lockIdx, key), nil); err != nil {
			return nil, err
		}
	}
	return targetSet, nil
}

func applyLinksToLock(items []LinkItem, opts Options, lock *Lock, opLog *linkOpLog, mode ownershipUpdateMode) (map[string]struct{}, error) {
	ctx, err := defaultAppContext()
	if err != nil {
		return nil, err
	}
	return applyLinksToLockForContext(ctx, items, opts, lock, opLog, mode)
}

func applyLinksToLockForContext(ctx AppContext, items []LinkItem, opts Options, lock *Lock, opLog *linkOpLog, mode ownershipUpdateMode) (map[string]struct{}, error) {
	if len(items) == 0 {
		printLineTo(ctx.out(), "nothing to link")
		return map[string]struct{}{}, nil
	}
	targetSet := map[string]struct{}{}
	lockIdx := lock.targetIndex()
	now := time.Now().Format(time.RFC3339)
	for _, it := range items {
		key := lockTargetKey(it.Target)
		prev := lock.entryByKey(lockIdx, key)
		linkType, err := ensureLinkWithLogForContext(ctx, it, opts, prev, opLog)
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
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return preflightLinkItemsForContext(ctx, items, opts)
}

func preflightLinkItemsForContext(ctx AppContext, items []LinkItem, opts Options) error {
	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		targetRoot = targetRootFromItems(items)
	}
	opts.TargetRoot = targetRoot
	lock, err := readLockForContext(ctx, targetRoot)
	if err != nil {
		return err
	}
	lockIdx := lock.targetIndex()
	for _, it := range items {
		key := lockTargetKey(it.Target)
		if _, _, err := inspectLinkForProject(ctx.ProjectRoot, it, opts, lock.entryByKey(lockIdx, key)); err != nil {
			return err
		}
	}
	return nil
}

// inspectLink returns an existing matching link type, or whether a different
// symlink needs replacing. It never writes to disk.
func inspectLink(it LinkItem, opts Options, existing *LockEntry) (string, bool, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", false, err
	}
	return inspectLinkForProject(cwd, it, opts, existing)
}

func inspectLinkForProject(projectRoot string, it LinkItem, opts Options, existing *LockEntry) (string, bool, error) {
	if opts.TargetRoot != "" {
		if err := rejectTargetSymlinkAncestorsForProject(projectRoot, opts.TargetRoot, it.Target); err != nil {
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
	// Windows reports junctions as reparse points, without ModeSymlink.
	// Only replace a junction that still matches the recorded link.
	if opts.Force && existing != nil && existing.LinkType == "junction" && st.Mode()&os.ModeIrregular != 0 {
		entry := *existing
		entry.Target = it.Target
		if ok, err := checkLinkRemovalForProject(projectRoot, opts.TargetRoot, entry); err == nil && ok {
			return "", true, nil
		}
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
	ctx, err := defaultAppContext()
	if err != nil {
		return "", err
	}
	return ensureLinkWithLogForContext(ctx, it, opts, existing, opLog)
}

func ensureLinkWithLogForContext(ctx AppContext, it LinkItem, opts Options, existing *LockEntry, opLog *linkOpLog) (string, error) {
	linkType, replace, err := inspectLinkForProject(ctx.ProjectRoot, it, opts, existing)
	if err != nil {
		return "", err
	}
	if linkType != "" {
		printLineTo(ctx.out(), "SKIP", it.Target, "already linked")
		return linkType, nil
	}
	action := fmt.Sprintf("LINK %s %-32s %s -> %s", it.Kind, it.Name, it.Target, it.Source)
	if opts.DryRun {
		if replace {
			printLineTo(ctx.out(), "REPLACE", it.Target, "->", it.Source)
		} else {
			printLineTo(ctx.out(), action)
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
	printLineTo(ctx.out(), action)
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
	cwd, err := os.Getwd()
	if err != nil {
		return false, err
	}
	return checkLinkRemovalForProject(cwd, targetRoot, entry)
}

func checkLinkRemovalForProject(projectRoot, targetRoot string, entry LockEntry) (bool, error) {
	if targetRoot != "" {
		if err := rejectTargetSymlinkAncestorsForProject(projectRoot, targetRoot, entry.Target); err != nil {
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
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return removeLinkForContext(ctx, targetRoot, entry, dryRun)
}

func removeLinkForContext(ctx AppContext, targetRoot string, entry LockEntry, dryRun bool) error {
	exists, err := checkLinkRemovalForProject(ctx.ProjectRoot, targetRoot, entry)
	if err != nil {
		return err
	}
	if !exists {
		printLineTo(ctx.out(), "MISSING", entry.Target)
		return nil
	}
	if dryRun {
		printLineTo(ctx.out(), "UNLINK", entry.Target)
		return nil
	}
	if err := os.Remove(entry.Target); err != nil {
		return err
	}
	printLineTo(ctx.out(), "UNLINK", entry.Target)
	return nil
}

func stageRemoveLinkWithLog(targetRoot string, entry LockEntry, opLog *linkOpLog) error {
	ctx, err := defaultAppContext()
	if err != nil {
		return err
	}
	return stageRemoveLinkWithLogForContext(ctx, targetRoot, entry, opLog)
}

func stageRemoveLinkWithLogForContext(ctx AppContext, targetRoot string, entry LockEntry, opLog *linkOpLog) error {
	exists, err := checkLinkRemovalForProject(ctx.ProjectRoot, targetRoot, entry)
	if err != nil {
		return err
	}
	if !exists {
		printLineTo(ctx.out(), "MISSING", entry.Target)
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
	printLineTo(ctx.out(), "UNLINK", entry.Target)
	return nil
}

func preflightPruneForContext(ctx AppContext, targetRoot string, keep map[string]struct{}) error {
	lock, err := readLockForContext(ctx, targetRoot)
	if err != nil {
		return err
	}
	for _, entry := range lock.Entries {
		if _, ok := keep[lockTargetKey(entry.Target)]; !ok {
			if _, err := checkLinkRemovalForProject(ctx.ProjectRoot, targetRoot, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

func pruneLockTargetsWithLogForContext(ctx AppContext, targetRoot string, lock *Lock, keep map[string]struct{}, opLog *linkOpLog) error {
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
		if err := stageRemoveLinkWithLogForContext(ctx, targetRoot, e, opLog); err != nil {
			return err
		}
		removed[lockTargetKey(e.Target)] = struct{}{}
	}
	lock.removeTargets(removed)
	return nil
}

func pruneNotInSetForContext(ctx AppContext, targetRoot string, keep map[string]struct{}, dryRun bool) error {
	lock, err := readLockForContext(ctx, targetRoot)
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
			if err := removeLinkForContext(ctx, targetRoot, e, true); err != nil {
				return err
			}
		}
		return nil
	}
	opLog := &linkOpLog{}
	if err := pruneLockTargetsWithLogForContext(ctx, targetRoot, &lock, keep, opLog); err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	if err := writeLockForContext(ctx, targetRoot, lock); err != nil {
		rbErr := opLog.rollback()
		return errors.Join(err, rbErr)
	}
	return opLog.commit()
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
					if runtime.GOOS == "darwin" && (p == "/var" || p == "/tmp" || p == "/etc") {
						continue
					}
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
			return fmt.Errorf("targetRoot path has symbolic link component %s", cur)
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
