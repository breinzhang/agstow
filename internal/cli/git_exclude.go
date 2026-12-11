package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// gitExcludeBegin/End bracket the agstow-managed region of
	// <gitdir>/info/exclude. Only this block is ever touched; user rules
	// outside the block are preserved byte-for-byte.
	gitExcludeBegin = "# >>> agstow managed (do not edit manually) >>>"
	gitExcludeEnd   = "# <<< agstow managed <<<"
)

// gitExcludeInfo captures the resolved git metadata for a project root.
// CommonDir is what Git actually reads info/exclude from (for worktrees this
// is the shared common git dir).
type gitExcludeInfo struct {
	TopLevel    string // repository working-tree root
	GitDir      string // per-worktree git dir
	CommonDir   string // common git dir (owns info/exclude)
	ExcludePath string // <commondir>/info/exclude
}

// findGitInfo walks up from projectRoot looking for a .git entry.
//   - .git directory: gitdir = commondir = that directory.
//   - .git file (worktree/submodule): parse "gitdir: <path>" (relative to
//     the .git file's directory), then resolve <gitdir>/commondir when
//     present (relative to gitdir) — Git reads info/exclude from the common
//     dir in worktrees.
//
// Returns (nil, nil) when projectRoot is not inside a git repository.
func findGitInfo(projectRoot string) (*gitExcludeInfo, error) {
	root := projectRoot
	if canon, err := canonicalTargetRootPath(projectRoot); err == nil {
		root = canon
	}
	for {
		entryPath := filepath.Join(root, ".git")
		info, err := os.Lstat(entryPath)
		if err != nil && !os.IsNotExist(err) {
			// L1: a non-NotExists Lstat failure (permission, I/O) on a .git
			// probe is surfaced, never silently treated as "no .git here".
			return nil, err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf(".git at %s is a symbolic link", displayUserPath(entryPath))
		}
		if err == nil {
			if info.IsDir() {
				commonDir := filepath.Join(root, ".git")
				// H3: verify this is a real git directory (HEAD present, not a
				// symlink) before treating it as a repository.
				if err := validateGitDirLayout(commonDir); err != nil {
					return nil, err
				}
				return &gitExcludeInfo{
					TopLevel:    root,
					GitDir:      commonDir,
					CommonDir:   commonDir,
					ExcludePath: filepath.Join(commonDir, "info", "exclude"),
				}, nil
			}
			if info.Mode().IsRegular() {
				return resolveGitFile(root, entryPath)
			}
			return nil, fmt.Errorf(".git at %s is not a directory or regular file", displayUserPath(entryPath))
		}
		parent := filepath.Dir(root)
		if parent == root {
			// Not inside a git repository: silent skip (no error).
			return nil, nil
		}
		root = parent
	}
}

// resolveGitFile handles the "gitdir: <path>" dot-git file variant
// (worktrees, submodules). H3 hardening: only a single "gitdir: <path>"
// line is accepted; the resolved gitDir (and commondir) must be existing,
// non-symlink directories that look like real git dirs (HEAD present).
// Relative gitdir/commondir paths are validated segment by segment anchored
// at the referencing directory, so the resolver never MkdirAlls an
// arbitrary path an attacker may have planted in the .git file.
func resolveGitFile(worktree, gitFile string) (*gitExcludeInfo, error) {
	raw, err := os.ReadFile(gitFile)
	if err != nil {
		return nil, err
	}
	content := strings.TrimSpace(string(raw))
	if len(strings.Split(content, "\n")) != 1 {
		return nil, fmt.Errorf("unrecognized .git file at %s: expected a single \"gitdir: <path>\" line", displayUserPath(gitFile))
	}
	rel := strings.TrimPrefix(content, "gitdir:")
	rel = strings.TrimSpace(rel)
	if !strings.HasPrefix(content, "gitdir:") || rel == "" {
		return nil, fmt.Errorf("unrecognized .git file at %s", displayUserPath(gitFile))
	}
	gitDirRelative := !filepath.IsAbs(rel)
	if gitDirRelative {
		rel = filepath.Join(worktree, rel)
	}
	gitDir := filepath.Clean(rel)
	if gitDirRelative {
		// Anchor segment checks at the .git file's directory: every
		// intermediate component must be an existing, non-symlink directory.
		if err := lstatRelativeDirChain(worktree, gitDir); err != nil {
			return nil, err
		}
	} else if err := lstatExistingDir(gitDir); err != nil {
		// Absolute gitdir: refuse missing directories and symlinks so a
		// crafted .git file can never cause writes outside a real git dir.
		return nil, fmt.Errorf("invalid .git file at %s: %v", displayUserPath(gitFile), err)
	}
	if err := validateGitDirLayout(gitDir); err != nil {
		return nil, fmt.Errorf("invalid .git file at %s: %v", displayUserPath(gitFile), err)
	}
	commonDir := gitDir
	commondirFile := filepath.Join(gitDir, "commondir")
	if fi, err := os.Lstat(commondirFile); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing %s: it is a symbolic link", displayUserPath(commondirFile))
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("refusing %s: it is not a regular file", displayUserPath(commondirFile))
		}
		rawCommon, err := os.ReadFile(commondirFile)
		if err != nil {
			return nil, err
		}
		common := strings.TrimSpace(string(rawCommon))
		if common != "" {
			commonRelative := !filepath.IsAbs(common)
			if commonRelative {
				common = filepath.Join(gitDir, common)
			}
			commonDir = filepath.Clean(common)
			if commonRelative {
				if err := lstatRelativeDirChain(gitDir, commonDir); err != nil {
					return nil, err
				}
			} else if err := lstatExistingDir(commonDir); err != nil {
				return nil, fmt.Errorf("invalid commondir for %s: %v", displayUserPath(gitDir), err)
			}
			if err := validateGitDirLayout(commonDir); err != nil {
				return nil, fmt.Errorf("invalid commondir for %s: %v", displayUserPath(gitDir), err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return &gitExcludeInfo{
		TopLevel:    worktree,
		GitDir:      gitDir,
		CommonDir:   commonDir,
		ExcludePath: filepath.Join(commonDir, "info", "exclude"),
	}, nil
}

// lstatExistingDir requires path to exist as a real directory (Lstat: a
// symbolic link to a directory is rejected).
func lstatExistingDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s is unavailable: %v", displayUserPath(path), err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link", displayUserPath(path))
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", displayUserPath(path))
	}
	return nil
}

// lstatRelativeDirChain anchors at base (already validated) and Lstats every
// path segment down to joined, refusing symbolic links anywhere along the
// chain and requiring every component to be an existing directory.
func lstatRelativeDirChain(base, joined string) error {
	rel, err := filepath.Rel(base, joined)
	if err != nil {
		return fmt.Errorf("invalid git path %s: %v", displayUserPath(joined), err)
	}
	cur := base
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, filepath.FromSlash(seg))
		fi, err := os.Lstat(cur)
		if err != nil {
			return fmt.Errorf("invalid git path %s: %v", displayUserPath(joined), err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing git path %s: %s is a symbolic link", displayUserPath(joined), displayUserPath(cur))
		}
		if !fi.IsDir() {
			return fmt.Errorf("invalid git path %s: %s is not a directory", displayUserPath(joined), displayUserPath(cur))
		}
	}
	return nil
}

// validateGitDirLayout verifies a directory looks like a real git dir (its
// HEAD entry exists as a non-symlink file or directory).
func validateGitDirLayout(gitDir string) error {
	fi, err := os.Lstat(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return fmt.Errorf("%s is not a git directory (missing HEAD): %v", displayUserPath(gitDir), err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s has a symbolic-link HEAD", displayUserPath(gitDir))
	}
	return nil
}

// checkExcludeAncestorsSymlink verifies every path segment from commonDir
// down to excludePath (inclusive) with Lstat, refusing symbolic links.
// H3: the check is anchored at the (already canonical) commonDir, so
// legitimate system prefixes such as macOS /tmp -> /private/tmp are never
// inspected and cannot cause false rejections. This is the safety net that
// prevents symlink hijack of arbitrary files through commondir/info/exclude.
func checkExcludeAncestorsSymlink(commonDir, excludePath string) error {
	if err := lstatExistingDir(commonDir); err != nil {
		return fmt.Errorf("refusing to manage %s: %v", displayUserPath(excludePath), err)
	}
	rel, err := filepath.Rel(commonDir, excludePath)
	if err != nil || rel == "." || rel == "" {
		return nil
	}
	cur := commonDir
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, filepath.FromSlash(seg))
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				// Remaining segments (including the exclude file itself) do
				// not exist yet; they are created under the already-checked
				// prefix by ensureExcludeParentDir.
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to manage %s: %s is a symbolic link", displayUserPath(excludePath), displayUserPath(cur))
		}
	}
	return nil
}

// ensureExcludeParentDir creates the single missing <commondir>/info
// component when it is needed. H3: it never MkdirAlls an arbitrary chain
// and refuses to create through symbolic links, so a planted info symlink
// can never redirect the exclude write.
func ensureExcludeParentDir(excludePath string) error {
	parent := filepath.Dir(excludePath)
	if info, err := os.Lstat(parent); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing %s: it is a symbolic link", displayUserPath(parent))
		}
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("refusing to create %s: exists and is not a directory", displayUserPath(parent))
	} else if !os.IsNotExist(err) {
		return err
	}
	// Single level creation only: parent (<commondir>/info) must hang off
	// the already validated commondir; anything deeper is refused by
	// checkExcludeAncestorsSymlink before this point.
	if err := os.Mkdir(parent, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", displayUserPath(parent), err)
	}
	return nil
}

// parseGitExcludeBlock extracts the sorted agstow-managed paths from an
// info/exclude file. Returns nil when there is no managed block.
func parseGitExcludeBlock(content string) []string {
	var block []string
	inBlock := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inBlock {
			if trimmed == gitExcludeBegin {
				inBlock = true
			}
			continue
		}
		if trimmed == gitExcludeEnd {
			inBlock = false
			break
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		block = append(block, trimmed)
	}
	if inBlock {
		// Unterminated block: treat as absent rather than half-managed.
		return nil
	}
	return block
}

// readGitExcludeBlock reads the managed paths currently recorded in the
// exclude file. A missing file yields nil.
func readGitExcludeBlock(excludePath string) ([]string, error) {
	raw, err := os.ReadFile(excludePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return parseGitExcludeBlock(string(raw)), nil
}

// extractGitExcludeBlockLines splits content into (before, blockLines,
// after) around the managed block. before/after keep their original
// spelling (including trailing newline structure) so untouched regions are
// preserved byte-for-byte. M2: an unclosed managed block (begin marker
// without end marker) is an error — silently swallowing user rules below
// the dangling marker is never acceptable.
func extractGitExcludeBlockLines(content string) (before []string, block []string, after []string, err error) {
	// M1: strip the single trailing newline before splitting so the final
	// empty element produced by strings.Split never lands in `after` —
	// otherwise renderGitExcludeContent re-adds glue on every refresh and
	// the file grows one blank line per run whenever user rules follow the
	// managed block.
	normalized := strings.TrimSuffix(content, "\n")
	lines := strings.Split(normalized, "\n")
	inBlock := false
	swallow := false
	closed := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if inBlock {
			block = append(block, line)
			if trimmed == gitExcludeEnd {
				inBlock = false
				closed = true
			}
			continue
		}
		if swallow {
			// A stale duplicate managed block: drop it wholesale.
			if trimmed == gitExcludeEnd {
				swallow = false
			}
			continue
		}
		if trimmed == gitExcludeBegin {
			if closed {
				swallow = true
			} else {
				inBlock = true
				block = append(block, line)
			}
			continue
		}
		if closed {
			after = append(after, line)
		} else {
			before = append(before, line)
		}
	}
	if inBlock || swallow {
		return nil, nil, nil, fmt.Errorf("info/exclude has an unclosed %s marker; refusing to rewrite it (add the %s marker or remove the block manually)", gitExcludeBegin, gitExcludeEnd)
	}
	return before, block, after, nil
}

// renderGitExcludeContent reassembles exclude content from user lines
// (before/after) and the desired managed block. M2: user blank lines are
// preserved verbatim — only the newline glue between regions is managed,
// and the glue never stacks on top of blank lines already present in the
// user content (so repeated updates never accumulate empty lines).
func renderGitExcludeContent(before []string, block []string, after []string) string {
	head := trimGlueBlankLines(before, true)
	tail := trimGlueBlankLines(after, false)

	var out []string
	out = append(out, head...)
	if len(block) > 0 {
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		out = append(out, block...)
	}
	if len(tail) > 0 {
		if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
			out = append(out, "")
		}
		out = append(out, tail...)
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// trimGlueBlankLines removes only the blank lines adjacent to the managed
// block seam (trailing when dropTrailing, leading otherwise). Interior
// blank runs in the user's own content are kept untouched.
func trimGlueBlankLines(lines []string, dropTrailing bool) []string {
	kept := append([]string(nil), lines...)
	if dropTrailing {
		for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
			kept = kept[:len(kept)-1]
		}
	} else {
		for len(kept) > 0 && strings.TrimSpace(kept[0]) == "" {
			kept = kept[1:]
		}
	}
	return kept
}

// updateGitExclude atomically refreshes the managed block in
// <commondir>/info/exclude. relPaths=="" (empty slice) removes the block.
// User content outside the block is preserved; blank-line glue is managed
// so the file never accumulates stray empty lines.
func updateGitExclude(info *gitExcludeInfo, relPaths []string) error {
	if info == nil || info.CommonDir == "" {
		return fmt.Errorf("cannot update info/exclude outside a git repository")
	}
	return rewriteGitExcludeBlock(info, relPaths)
}

// rewriteGitExcludeBlock is the shared write path: it validates the
// commondir chain, extracts the managed block (refusing an unclosed one)
// and atomically replaces it with the desired full line set. The lines
// passed in are the COMPLETE set of managed paths that must live in the
// block — no per-project ownership filtering happens here.
func rewriteGitExcludeBlock(info *gitExcludeInfo, relPaths []string) error {
	// Nothing managed and no file on disk yet: stay leaf-silent (do not
	// materialize info/exclude just to say nothing).
	if len(relPaths) == 0 {
		if _, err := os.Lstat(info.ExcludePath); err != nil {
			// L1: only a genuinely absent exclude file stays silent; any other
			// Lstat failure (permission, I/O) is surfaced, never swallowed.
			if !os.IsNotExist(err) {
				return err
			}
			return nil
		}
	}
	if err := checkExcludeAncestorsSymlink(info.CommonDir, info.ExcludePath); err != nil {
		return err
	}
	var existing string
	if raw, err := os.ReadFile(info.ExcludePath); err == nil {
		existing = string(raw)
	} else if !os.IsNotExist(err) {
		return err
	}
	before, _, after, extractErr := extractGitExcludeBlockLines(existing)
	if extractErr != nil {
		return extractErr
	}
	var block []string
	if len(relPaths) > 0 {
		block = append(block, gitExcludeBegin)
		block = append(block, relPaths...)
		block = append(block, gitExcludeEnd)
	}
	content := renderGitExcludeContent(before, block, after)
	if content == existing {
		return nil
	}
	if err := ensureExcludeParentDir(info.ExcludePath); err != nil {
		return err
	}
	return atomicWriteFile(info.ExcludePath, []byte(content), 0o644)
}

// gitExcludeManagedPathsForLockEntry converts a lock entry target to the
// repo-root-relative, slash-separated exclude line when the target lies
// inside the repository; ok=false otherwise.
func gitExcludeManagedPathsForLockEntry(repoRoot, targetRoot, target string) (line string, ok bool) {
	absRepoRoot, err := canonicalTargetRootPath(repoRoot)
	if err != nil {
		absRepoRoot, err = filepath.Abs(repoRoot)
		if err != nil {
			return "", false
		}
	}
	absTarget := target
	if !filepath.IsAbs(absTarget) {
		absTarget = filepath.Join(targetRoot, target)
	}
	if absTarget, err = canonicalLinkPath(absTarget); err != nil {
		absTarget = filepath.Clean(absTarget)
	}
	relToRepo, err := filepath.Rel(absRepoRoot, absTarget)
	if err != nil {
		return "", false
	}
	relSlash := filepath.ToSlash(relToRepo)
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return "", false
	}
	if relSlash == "." || relSlash == "" {
		return "", false
	}
	return "/" + relSlash, true
}

// effectiveGitExclude computes the gitExclude switch: the project-level
// *bool overrides the global bool when set, otherwise it inherits.
func effectiveGitExclude(projectOverride *bool, globalEnabled bool) bool {
	if projectOverride != nil {
		return *projectOverride
	}
	return globalEnabled
}

// parseGitExcludeFlags turns the --git-exclude/--no-git-exclude pair into a
// tri-state (nil = not specified). Both flags together is an error.
func parseGitExcludeFlags(include bool, exclude bool) (*bool, error) {
	if include && exclude {
		return nil, fmt.Errorf("cannot combine --git-exclude and --no-git-exclude")
	}
	if include {
		enabled := true
		return &enabled, nil
	}
	if exclude {
		disabled := false
		return &disabled, nil
	}
	return nil, nil
}

// gitExcludeLockPath derives the per-commonDir exclusion lock:
// ~/.agstow/git-exclude-<sha256(canonical commonDir)>.lock. It serializes
// every process that wants to rewrite the shared info/exclude of repos
// resolving to the same common dir (multiple worktrees, nested projects).
func gitExcludeLockPath(commonDir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return gitExcludeLockPathForHome(home, commonDir)
}

func gitExcludeLockPathForHome(home, commonDir string) (string, error) {
	canonical, err := canonicalTargetRootPath(commonDir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	fileName := fmt.Sprintf("git-exclude-%s.lock", hex.EncodeToString(sum[:]))
	return filepath.Join(home, configDirName, fileName), nil
}

// withGitExcludeLock runs fn while holding the exclusion lock for the given
// common dir. Lock-order invariant (never violated): the exclusion lock is
// always acquired LAST — after the global skill-groups lock and the
// per-project .state.lock — and released first.
func withGitExcludeLock(commonDir string, fn func() error) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return withGitExcludeLockForHome(home, commonDir, fn)
}

func withGitExcludeLockForHome(home, commonDir string, fn func() error) error {
	lockPath, err := gitExcludeLockPathForHome(home, commonDir)
	if err != nil {
		return err
	}
	return withLockFile(lockPath, fn)
}

// collectCommonDirExcludePaths computes the union of managed link paths
// that must live in the given common dir's info/exclude: every registered
// project whose gitExclude is enabled and whose repository resolves to the
// same common dir contributes all its locked link targets, plus the
// current project's just-written view (targets may not be on disk yet).
// Each contribution is made relative to that project's OWN repository root
// (its worktree top level), because exclude patterns are interpreted
// relative to whichever worktree git is running in — sibling worktrees
// with identical in-repo layout therefore share one block without erasing
// each other's entries. Results are deduplicated and sorted.
func collectCommonDirExcludePaths(commonDir, skipProjectRoot, currentProjectRoot string, currentTargets []string) ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return collectCommonDirExcludePathsForHome(home, commonDir, skipProjectRoot, currentProjectRoot, currentTargets)
}

func collectCommonDirExcludePathsForHome(home, commonDir, skipProjectRoot, currentProjectRoot string, currentTargets []string) ([]string, error) {
	lines := map[string]bool{}
	globalPath := filepath.Join(home, configDirName, configFileName)
	globalExcludeDefault := globalGitExcludeEnabledAt(globalPath)
	addProject := func(projectRoot string, targets []string) {
		own, err := findGitInfo(projectRoot)
		if err != nil || own == nil {
			return
		}
		for _, targetRoot := range targets {
			resolved, err := resolveTargetRootForProject(projectRoot, targetRoot)
			if err != nil {
				continue
			}
			lock, err := readLockForContext(AppContext{HomeDir: home, ProjectRoot: projectRoot}, targetRoot)
			if err != nil {
				// An unreadable lock for a bystander project must not block
				// this project's exclude refresh; its lines are simply not
				// contributed this round (doctor surfaces lock problems).
				continue
			}
			for _, entry := range lock.Entries {
				line, ok := gitExcludeManagedPathsForLockEntry(own.TopLevel, resolved, entry.Target)
				if ok {
					lines[line] = true
				}
			}
		}
	}
	entries, err := collectProjectStateEntriesForHome(home)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.exists || entry.cfgErr != nil || strings.TrimSpace(entry.cfg.ProjectRoot) == "" {
			continue
		}
		cfg := entry.cfg
		// A project being toggled off right now must not contribute its own
		// lines even if its persisted config still says enabled.
		if strings.TrimSpace(skipProjectRoot) != "" && sameCleanPath(cfg.ProjectRoot, skipProjectRoot) {
			continue
		}
		if !effectiveGitExclude(cfg.GitExclude, globalExcludeDefault) {
			continue
		}
		info, err := findGitInfo(cfg.ProjectRoot)
		if err != nil || info == nil || !sameCleanPath(info.CommonDir, commonDir) {
			continue
		}
		// C2: the state entry only carries the first target's projection, so
		// re-read the full per-target view; every configured target of the
		// sibling project must contribute, not just the lowest one. Union in
		// targets known only from on-disk lock files (a target that has a
		// lock but no view declaration yet, e.g. right after a crash or an
		// older writer) so their entries can never be wiped by a sibling
		// refresh either.
		targets := map[string]bool{}
		statePath := filepath.Join(entry.stateDir, configFileName)
		if view, viewErr := readProjectConfigView(statePath); viewErr == nil {
			for _, t := range viewTargetsSorted(view) {
				targets[filepath.Clean(t)] = true
			}
		}
		// L1: only a truly unreadable sibling state dir falls back to the
		// first-target projection; a lock-dir scan error is surfaced, not
		// silently dropped (it would shrink the protected target set).
		lockTargets, lockErr := projectLockTargetRoots(statePath)
		if lockErr != nil && !os.IsNotExist(lockErr) {
			return nil, lockErr
		}
		for _, t := range lockTargets {
			targets[filepath.Clean(t)] = true
		}
		if len(targets) == 0 {
			targets[filepath.Clean(cfg.TargetRoot)] = true
		}
		ordered := make([]string, 0, len(targets))
		for t := range targets {
			ordered = append(ordered, t)
		}
		sort.Strings(ordered)
		addProject(cfg.ProjectRoot, ordered)
	}
	// The project being refreshed right now contributes its latest view
	// even when its state dir has not caught up (fresh links, new target).
	// Medium-2: a single --git-exclude refresh must also keep this project's
	// previously linked targets, so the current command's targets are
	// unioned with every target the project state view still declares and
	// every target that actually has a lock file — refreshing .cursor alone
	// must never erase the project's .claude exclusion lines.
	if strings.TrimSpace(currentProjectRoot) != "" && len(currentTargets) > 0 {
		targets := map[string]bool{}
		for _, t := range currentTargets {
			targets[filepath.Clean(t)] = true
		}
		if stateDir, sdErr := projectStateDirForHome(home, currentProjectRoot); sdErr == nil {
			statePath := filepath.Join(stateDir, configFileName)
			if view, viewErr := readProjectConfigView(statePath); viewErr == nil {
				for _, t := range viewTargetsSorted(view) {
					targets[filepath.Clean(t)] = true
				}
			}
			lockTargets, lockErr := projectLockTargetRoots(statePath)
			if lockErr != nil && !os.IsNotExist(lockErr) {
				return nil, lockErr
			}
			for _, t := range lockTargets {
				targets[filepath.Clean(t)] = true
			}
		}
		ordered := make([]string, 0, len(targets))
		for t := range targets {
			ordered = append(ordered, t)
		}
		sort.Strings(ordered)
		addProject(currentProjectRoot, ordered)
	}
	out := make([]string, 0, len(lines))
	for line := range lines {
		out = append(out, line)
	}
	sort.Strings(out)
	return out, nil
}

// syncProjectGitExclude is the single entry point used by write commands:
// resolve git metadata, collect locked paths, compute the effective switch
// and atomically refresh the managed block. Dry runs and non-git
// directories are no-ops.
func syncProjectGitExclude(projectRoot string, targets []string, projectOverride *bool, globalEnabled bool, dryRun bool, cliOverride *bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return syncProjectGitExcludeForHome(home, projectRoot, targets, projectOverride, globalEnabled, dryRun, cliOverride)
}

func syncProjectGitExcludeForHome(home, projectRoot string, targets []string, projectOverride *bool, globalEnabled bool, dryRun bool, cliOverride *bool) error {
	// H1: dry runs are absolute no-ops — never stat or read anything and
	// never fail on unrelated or exotic .git layouts.
	if dryRun {
		return nil
	}
	// Compute the effective switch (CLI > project > global) BEFORE resolving
	// git metadata: when exclude management stays off and no explicit
	// --no-git-exclude cleanup was requested, a broken .git (e.g. an empty
	// directory without HEAD) must never block the normal
	// link/apply/unlink/import/unimport flow.
	enabled := effectiveGitExclude(projectOverride, globalEnabled)
	if cliOverride != nil {
		enabled = *cliOverride
	}
	if !enabled && cliOverride == nil {
		// Medium-1: default-off must be ZERO-touch. Never take the git-exclude
		// lock and never rewrite info/exclude unless a historical managed
		// block actually exists in a regular file. A symlinked info/exclude,
		// a missing file, or a file without the agstow block must not block
		// (or even slow down) the normal link/apply/unlink/import flow, and
		// a user-maintained file keeps its exact bytes (trailing blank lines
		// included). Any exotic .git error is swallowed — there is nothing
		// this project owns in info/exclude anyway.
		info, err := findGitInfo(projectRoot)
		if err != nil || info == nil {
			return nil
		}
		st, lstatErr := os.Lstat(info.ExcludePath)
		if lstatErr != nil || !st.Mode().IsRegular() {
			return nil
		}
		content, readErr := os.ReadFile(info.ExcludePath)
		if readErr != nil || !strings.Contains(string(content), gitExcludeBegin) {
			return nil
		}
		// Only a genuine historical managed block triggers the locked cleanup;
		// inside the lock the block is re-confirmed before anything is written.
		return withGitExcludeLockForHome(home, info.CommonDir, func() error {
			st2, lstatErr2 := os.Lstat(info.ExcludePath)
			if lstatErr2 != nil || !st2.Mode().IsRegular() {
				return nil
			}
			fresh, readErr2 := os.ReadFile(info.ExcludePath)
			if readErr2 != nil || !strings.Contains(string(fresh), gitExcludeBegin) {
				return nil
			}
			lines, err := collectCommonDirExcludePathsForHome(home, info.CommonDir, projectRoot, "", nil)
			if err != nil {
				return err
			}
			return rewriteGitExcludeBlock(info, lines)
		})
	}
	info, err := findGitInfo(projectRoot)
	if err != nil {
		return err
	}
	if info == nil {
		return nil
	}
	// Take the per-commonDir exclusion lock. The lock is the
	// LAST one acquired in the agstow lock order, and under it the shared
	// info/exclude is rebuilt from the full union of every enabled project
	// mapping to this common dir — so concurrent or interleaved refreshes of
	// sibling worktrees can never erase each other's lines, and disabling
	// one project strips only its own stale lines.
	return withGitExcludeLockForHome(home, info.CommonDir, func() error {
		if !enabled {
			// Explicitly disabled via --no-git-exclude: drop this project's
			// contribution while keeping the union of every other enabled
			// project on this common dir. An empty union removes the managed
			// block cleanly.
			lines, err := collectCommonDirExcludePathsForHome(home, info.CommonDir, projectRoot, "", nil)
			if err != nil {
				return err
			}
			return rewriteGitExcludeBlock(info, lines)
		}
		lines, err := collectCommonDirExcludePathsForHome(home, info.CommonDir, "", projectRoot, targets)
		if err != nil {
			return err
		}
		return rewriteGitExcludeBlock(info, lines)
	})
}

// gitExcludeOverrideForStatePath reads the project's persisted gitExclude
// flag (nil when unset or unreadable). The CLI override wins when non-nil.
func gitExcludeOverrideForStatePath(statePath string, cliOverride *bool) *bool {
	if cliOverride != nil {
		return cliOverride
	}
	cfg, ok, err := readConfigIfExists(statePath)
	if err != nil || !ok {
		return nil
	}
	return cfg.GitExclude
}
