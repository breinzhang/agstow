package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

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

func sameTargetPathForProject(projectRoot, a, b string) bool {
	ca, errA := resolveTargetRootForProject(projectRoot, a)
	cb, errB := resolveTargetRootForProject(projectRoot, b)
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
	return snapshotLockFileAt(p)
}

func snapshotLockFileForContext(ctx AppContext, targetRoot string) (lockFileSnapshot, error) {
	p, err := lockPathForContext(ctx, targetRoot)
	if err != nil {
		return lockFileSnapshot{}, err
	}
	return snapshotLockFileAt(p)
}

func snapshotLockFileAt(p string) (lockFileSnapshot, error) {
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
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return writeLockForContext(AppContext{HomeDir: home, ProjectRoot: projectRoot}, targetRoot, lock)
}

func writeLockForContext(ctx AppContext, targetRoot string, lock Lock) error {
	ctx, err := ctx.normalized()
	if err != nil {
		return err
	}
	canonTargetRoot, err := resolveTargetRootForProject(ctx.ProjectRoot, targetRoot)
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
	p, err := lockPathForContext(ctx, targetRoot)
	if err != nil {
		return err
	}
	return atomicWriteFile(p, append(data, '\n'), 0600)
}

// readLockForProject is the process-CWD-independent twin of readLock: the
// targetRoot is always resolved against projectRoot, never against os.Getwd.
func readLockForProject(projectRoot, targetRoot string) (Lock, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Lock{}, err
	}
	return readLockForContext(AppContext{HomeDir: home, ProjectRoot: projectRoot}, targetRoot)
}

func readLockForContext(ctx AppContext, targetRoot string) (Lock, error) {
	ctx, err := ctx.normalized()
	if err != nil {
		return Lock{}, err
	}
	canonTargetRoot, err := resolveTargetRootForProject(ctx.ProjectRoot, targetRoot)
	if err != nil {
		return Lock{}, err
	}
	p, err := lockPathForContext(ctx, targetRoot)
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

func lockPath(targetRoot string) (string, error) {
	projectRoot, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return lockPathForProject(projectRoot, targetRoot)
}

func lockPathForProject(projectRoot, targetRoot string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return lockPathForContext(AppContext{HomeDir: home, ProjectRoot: projectRoot}, targetRoot)
}

func lockPathForContext(ctx AppContext, targetRoot string) (string, error) {
	ctx, err := ctx.normalized()
	if err != nil {
		return "", err
	}
	dir, err := ctx.projectStateDir()
	if err != nil {
		return "", err
	}
	// Resolve targetRoot against ctx.ProjectRoot — NEVER against the process
	// working directory — so batch tools running in an unrelated CWD hit the
	// right project's lock files.
	canonTargetRoot, err := resolveTargetRootForProject(ctx.ProjectRoot, targetRoot)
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
