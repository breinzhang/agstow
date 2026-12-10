//go:build !darwin && !windows

package cli

import (
	"os"
	"path/filepath"
	"sync"
	"unicode"
)

type cachedDirEntryCasing struct {
	canonical string
	dirModNs  int64
}

var otherDirCasingCache sync.Map // key: canonDir + "\x00" + base -> cachedDirEntryCasing

func canonicalExistingDir(absDir string) string {
	target := filepath.Clean(absDir)
	if eval, err := filepath.EvalSymlinks(target); err == nil {
		target = filepath.Clean(eval)
	}
	root, comps := splitPathRootAndComponents(target)
	if len(comps) == 0 {
		return target
	}
	cur := root
	for _, comp := range comps {
		next := filepath.Join(cur, comp)
		if _, err := os.Lstat(next); err != nil {
			// Remaining components don't exist; append verbatim.
			cur = next
			continue
		}
		resolved := canonicalExistingLeaf(cur, comp)
		cur = filepath.Join(cur, resolved)
	}
	return filepath.Clean(cur)
}

func canonicalExistingLeaf(canonDir, base string) string {
	joined := filepath.Join(canonDir, base)
	st, err := os.Lstat(joined)
	if err != nil {
		return base
	}
	// Fast O(1) case-sensitivity check: flip one case-foldable letter and Lstat.
	// - If base contains no case-foldable letters (e.g. digits/CJK), no alternate
	//   casing can exist on disk, so base is already exact.
	// - On standard case-sensitive Linux filesystems (ext4/xfs), the flipped name
	//   does not refer to the same file, proving base already matches the exact
	//   on-disk entry name without calling ReadDir.
	flipped, ok := flipOneCaseFoldableRune(base)
	if !ok {
		return base
	}
	altSt, altErr := os.Lstat(filepath.Join(canonDir, flipped))
	if altErr != nil || !os.SameFile(st, altSt) {
		return base
	}

	// Either a case-insensitive mount (e.g. CIFS/vfat/ext4+casefold) or two
	// case-differing hardlinks to the same inode on a case-sensitive filesystem.
	// Key by exact (canonDir, base) (never lowercased) so distinct hardlinks
	// ("Foo.md" and "foo.md") never alias each other in the cache, and rely on
	// resolveDirEntryCasing checking exact entry name matches first.
	cacheKey := canonDir + "\x00" + base
	var dirModNs int64
	if dirSt, derr := os.Stat(canonDir); derr == nil {
		dirModNs = dirSt.ModTime().UnixNano()
		if raw, loaded := otherDirCasingCache.Load(cacheKey); loaded {
			cached := raw.(cachedDirEntryCasing)
			if cached.dirModNs == dirModNs {
				if cachedSt, cerr := os.Lstat(filepath.Join(canonDir, cached.canonical)); cerr == nil && os.SameFile(st, cachedSt) {
					return cached.canonical
				}
			}
		}
	}
	resolved := resolveDirEntryCasing(canonDir, base)
	if dirModNs != 0 {
		otherDirCasingCache.Store(cacheKey, cachedDirEntryCasing{
			canonical: resolved,
			dirModNs:  dirModNs,
		})
	}
	return resolved
}

func flipOneCaseFoldableRune(s string) (string, bool) {
	// Fast path for ASCII letters.
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			b := []byte(s)
			b[i] = c - ('a' - 'A')
			return string(b), true
		}
		if c >= 'A' && c <= 'Z' {
			b := []byte(s)
			b[i] = c + ('a' - 'A')
			return string(b), true
		}
	}
	// Non-ASCII Unicode fallback (e.g. accented Latin/Greek/Cyrillic).
	runes := []rune(s)
	for i, r := range runes {
		if folded := unicode.SimpleFold(r); folded != r {
			runes[i] = folded
			return string(runes), true
		}
	}
	return "", false
}
