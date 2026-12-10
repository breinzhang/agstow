//go:build !darwin && !windows

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFlipOneCaseFoldableRune(t *testing.T) {
	if got, ok := flipOneCaseFoldableRune("item.md"); !ok || got != "Item.md" {
		t.Fatalf("expected Item.md, got %q ok=%v", got, ok)
	}
	if got, ok := flipOneCaseFoldableRune("Item.md"); !ok || got != "item.md" {
		t.Fatalf("expected item.md, got %q ok=%v", got, ok)
	}
	if _, ok := flipOneCaseFoldableRune("001"); ok {
		t.Fatalf("expected digits-only name to have no case-foldable rune")
	}
	if got, ok := flipOneCaseFoldableRune("Über"); !ok || got == "Über" {
		t.Fatalf("expected Unicode case-foldable rune flip, got %q ok=%v", got, ok)
	}
}

func TestCanonicalExistingDirWalksComponents(t *testing.T) {
	base := t.TempDir()
	nested := filepath.Join(base, "Alpha", "Beta")
	if err := os.MkdirAll(nested, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	got := canonicalExistingDir(nested)
	if got != filepath.Clean(nested) {
		t.Fatalf("expected %q, got %q", filepath.Clean(nested), got)
	}
}

func TestCanonicalExistingLeafPreservesCaseDifferingHardlinks(t *testing.T) {
	dir := t.TempDir()
	upper := filepath.Join(dir, "Foo.md")
	lower := filepath.Join(dir, "foo.md")
	if err := os.WriteFile(upper, []byte("same inode"), 0644); err != nil {
		t.Fatalf("write Foo.md failed: %v", err)
	}
	if err := os.Link(upper, lower); err != nil {
		if errors.Is(err, os.ErrExist) {
			t.Skip("skipping case-differing hardlink test on case-insensitive filesystem")
		}
		t.Fatalf("link foo.md failed: %v", err)
	}
	stUpper, err := os.Lstat(upper)
	if err != nil {
		t.Fatalf("lstat Foo.md failed: %v", err)
	}
	stLower, err := os.Lstat(lower)
	if err != nil {
		t.Fatalf("lstat foo.md failed: %v", err)
	}
	if !os.SameFile(stUpper, stLower) {
		t.Fatalf("expected Foo.md and foo.md to share the same inode")
	}

	// Verify both cold and warm-cache lookups return each hardlink's own spelling.
	for i := 0; i < 3; i++ {
		if got := canonicalExistingLeaf(dir, "Foo.md"); got != "Foo.md" {
			t.Fatalf("iteration %d: expected Foo.md, got %q", i, got)
		}
		if got := canonicalExistingLeaf(dir, "foo.md"); got != "foo.md" {
			t.Fatalf("iteration %d: expected foo.md, got %q", i, got)
		}
		if got := resolveDirEntryCasing(dir, "Foo.md"); got != "Foo.md" {
			t.Fatalf("iteration %d: resolveDirEntryCasing(Foo.md) = %q, want Foo.md", i, got)
		}
		if got := resolveDirEntryCasing(dir, "foo.md"); got != "foo.md" {
			t.Fatalf("iteration %d: resolveDirEntryCasing(foo.md) = %q, want foo.md", i, got)
		}
	}
}
