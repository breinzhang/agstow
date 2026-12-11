package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func isCaseInsensitiveFS(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, ".CaseProbe")
	if err := os.MkdirAll(probe, 0755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	stUpper, errU := os.Stat(probe)
	stLower, errL := os.Stat(filepath.Join(dir, ".caseprobe"))
	return errU == nil && errL == nil && os.SameFile(stUpper, stLower)
}

// Round 5 #1: Existing leaf casing must be normalized without dereferencing
// leaf symlinks so Item.md and item.md share a single canonical lock key.
func TestLeafCaseAliasSingleLockEntryWithoutDereferencingSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	src := t.TempDir()
	proj := t.TempDir()
	if !isCaseInsensitiveFS(t, proj) {
		t.Skip("filesystem is case-sensitive")
	}

	writeFileContent(t, filepath.Join(src, "agents", "Item.md"), "# item\n")
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}

	withWorkingDir(t, proj, func() {
		if err := cmdLink([]string{"agents", "Item.md"}); err != nil {
			t.Fatalf("cmdLink Item.md failed: %v", err)
		}

		// Verify canonicalLinkPath resolves both Item.md and item.md to the
		// exact same canonical key WITHOUT dereferencing the leaf symlink.
		upperTarget := filepath.Join(proj, ".claude", "agents", "Item.md")
		lowerTarget := filepath.Join(proj, ".claude", "agents", "item.md")
		canonUpper, err := canonicalLinkPath(upperTarget)
		if err != nil {
			t.Fatalf("canonicalLinkPath(Item.md) failed: %v", err)
		}
		canonLower, err := canonicalLinkPath(lowerTarget)
		if err != nil {
			t.Fatalf("canonicalLinkPath(item.md) failed: %v", err)
		}
		if canonUpper != canonLower {
			t.Fatalf("expected identical canonical keys for Item.md and item.md, got %q vs %q", canonUpper, canonLower)
		}
		if filepath.Base(canonLower) != "Item.md" {
			t.Fatalf("expected on-disk leaf casing Item.md, got %q", canonLower)
		}
		// Must NOT dereference symlink to source root! proj and src live in
		// separate temp roots, so escaping proj means the leaf symlink was
		// dereferenced. (A bare substring check on the source dir name is
		// flaky: numeric t.TempDir() suffixes can collide, e.g. "002".)
		// canonicalLinkPath resolves /var -> /private/var on macOS, so the
		// project root must go through the same canonicalization first.
		projCanon, canonErr := canonicalTargetRootPath(proj)
		if canonErr != nil {
			t.Fatalf("canonicalTargetRootPath(proj) failed: %v", canonErr)
		}
		if rel, relErr := filepath.Rel(projCanon, canonLower); relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Fatalf("canonicalLinkPath dereferenced leaf symlink into source: %q (proj: %q)", canonLower, projCanon)
		}

		// Re-linking with lowercase spelling must reuse the single lock entry
		// instead of creating a duplicate entry.
		if err := cmdLink([]string{"agents", "item.md"}); err != nil {
			t.Fatalf("cmdLink item.md failed: %v", err)
		}
		lock, err := readLock(".claude")
		if err != nil {
			t.Fatalf("readLock failed: %v", err)
		}
		if len(lock.Entries) != 1 {
			t.Fatalf("expected exactly 1 lock entry, got %d: %+v", len(lock.Entries), lock.Entries)
		}
		if filepath.Base(lock.Entries[0].Target) != "Item.md" {
			t.Fatalf("expected canonical target basename Item.md, got %q", lock.Entries[0].Target)
		}
		if got := inspectLockEntryStatus(".claude", lock.Entries[0]); got != "ok" {
			t.Fatalf("expected status ok, got %q", got)
		}

		// Dangling symlink leaf must STILL normalize casing without dereferencing.
		t.Run("dangling symlink leaf casing", func(t *testing.T) {
			danglingPath := filepath.Join(proj, ".claude", "agents", "BrokenLink.md")
			createTestSymlinkOrSkip(t, filepath.Join(src, "agents", "DoesNotExist.md"), danglingPath)
			defer os.Remove(danglingPath)

			canonDangling, err := canonicalLinkPath(filepath.Join(proj, ".claude", "agents", "brokenlink.md"))
			if err != nil {
				t.Fatalf("canonicalLinkPath(brokenlink.md) failed: %v", err)
			}
			if filepath.Base(canonDangling) != "BrokenLink.md" {
				t.Fatalf("expected dangling symlink casing BrokenLink.md, got %q", canonDangling)
			}
		})

		// Unlinking by lowercase target path must remove the single managed entry cleanly.
		if err := cmdUnlink([]string{"agents", lowerTarget}); err != nil {
			t.Fatalf("cmdUnlink lowercase target path failed: %v", err)
		}
		lockAfter, err := readLock(".claude")
		if err != nil {
			t.Fatalf("readLock after unlink failed: %v", err)
		}
		if len(lockAfter.Entries) != 0 {
			t.Fatalf("expected 0 lock entries after unlink, got %+v", lockAfter.Entries)
		}
	})
}

// Round 5 #2: Overlay group links applied to a different targetRoot (e.g. .alt
// when dev is subscribed in .claude) must record OwnerGroups: nil and
// DirectOwner: true, and remain cleanly unlinkable from .alt.
func TestCrossTargetOverlayGroupStaysDirectAndUnlinkable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	src := t.TempDir()
	proj := t.TempDir()
	writeFileContent(t, filepath.Join(src, "skills", "custom", "skill-a", "SKILL.md"), "# a\n")

	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}
	if err := cmdGroup([]string{"add", "dev", "custom/skill-a"}); err != nil {
		t.Fatalf("cmdGroup add failed: %v", err)
	}

	withWorkingDir(t, proj, func() {
		if err := cmdImport([]string{"dev"}); err != nil {
			t.Fatalf("cmdImport dev failed: %v", err)
		}

		overlayPath := filepath.Join(t.TempDir(), "alt-overlay.json")
		overlayCfg := map[string]any{
			"targetRoot":  ".alt",
			"skillGroups": []string{"dev"},
		}
		data, _ := json.Marshal(overlayCfg)
		writeFileContent(t, overlayPath, string(data))

		if err := cmdApply([]string{"--config", overlayPath}); err != nil {
			t.Fatalf("cmdApply --config alt-overlay failed: %v", err)
		}

		altLock, err := readLock(".alt")
		if err != nil {
			t.Fatalf("readLock(.alt) failed: %v", err)
		}
		if len(altLock.Entries) != 1 {
			t.Fatalf("expected 1 entry in .alt lock, got %+v", altLock.Entries)
		}
		if len(altLock.Entries[0].OwnerGroups) != 0 || !altLock.Entries[0].DirectOwner {
			t.Fatalf("expected .alt overlay link to have OwnerGroups=nil and DirectOwner=true, got %+v", altLock.Entries[0])
		}

		// Unlinking from .alt must succeed because .alt is not subscribed to dev.
		if err := cmdUnlink([]string{"--target", ".alt", "skills", "skill-a"}); err != nil {
			t.Fatalf("expected unlink from .alt to succeed, got: %v", err)
		}

		// Meanwhile .claude remains subscribed to dev and blocks direct unlink.
		claudeLock, err := readLock(".claude")
		if err != nil {
			t.Fatalf("readLock(.claude) failed: %v", err)
		}
		if len(claudeLock.Entries) != 1 || !stringSliceContains(claudeLock.Entries[0].OwnerGroups, "dev") {
			t.Fatalf("expected .claude lock to keep OwnerGroups=[dev], got %+v", claudeLock.Entries)
		}
		if err := cmdUnlink([]string{"skills", "skill-a"}); err == nil || !strings.Contains(err.Error(), "imported skill group") {
			t.Fatalf("expected unlink on .claude to remain blocked by dev group, got: %v", err)
		}
	})
}

// Round 5 #3: When a persisted category selector (e.g. "team") has its source
// category directory removed while another category contains a skill named
// "team" (e.g. "other/team"), unlinking must NEVER rewrite "team" to "other/team".
func TestMissingHistoricalCategoryNeverRewritesToOtherCategorySkill(t *testing.T) {
	t.Run("fails before modifying when sibling category link remains", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		src := t.TempDir()
		proj := t.TempDir()
		writeFileContent(t, filepath.Join(src, "skills", "team", "alpha", "SKILL.md"), "# alpha\n")
		writeFileContent(t, filepath.Join(src, "skills", "team", "beta", "SKILL.md"), "# beta\n")
		writeFileContent(t, filepath.Join(src, "skills", "other", "team", "SKILL.md"), "# unrelated other/team\n")

		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("cmdInit failed: %v", err)
		}
		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"skills", "team"}); err != nil {
				t.Fatalf("cmdLink skills team failed: %v", err)
			}
			// Remove the source "team" category directory while "other/team" still exists.
			if err := os.RemoveAll(filepath.Join(src, "skills", "team")); err != nil {
				t.Fatalf("remove team category failed: %v", err)
			}

			err := cmdUnlink([]string{"skills", "alpha"})
			if err == nil {
				t.Fatalf("expected unlink to fail rather than rewriting missing category team to other/team")
			}

			// Verify zero modifications: alpha link still exists and config still has ["team"].
			if _, lerr := os.Lstat(filepath.Join(proj, ".claude", "skills", "alpha")); lerr != nil {
				t.Fatalf("expected alpha link to remain untouched after rejected unlink: %v", lerr)
			}
			statePath, err := currentProjectConfigPath()
			if err != nil {
				t.Fatalf("currentProjectConfigPath failed: %v", err)
			}
			managed, ok, err := readConfigIfExists(statePath)
			if err != nil || !ok {
				t.Fatalf("readConfigIfExists failed: ok=%v err=%v", ok, err)
			}
			if len(managed.Links["skills"]) != 1 || managed.Links["skills"][0] != "team" {
				t.Fatalf("expected links.skills to remain [team], got %+v", managed.Links["skills"])
			}
		})
	})

	t.Run("removes category selector cleanly when last link unlinked instead of rewriting to other/team", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		src := t.TempDir()
		proj := t.TempDir()
		writeFileContent(t, filepath.Join(src, "skills", "team", "alpha", "SKILL.md"), "# alpha\n")
		writeFileContent(t, filepath.Join(src, "skills", "other", "team", "SKILL.md"), "# unrelated other/team\n")

		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("cmdInit failed: %v", err)
		}
		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"skills", "team"}); err != nil {
				t.Fatalf("cmdLink skills team failed: %v", err)
			}
			if err := os.RemoveAll(filepath.Join(src, "skills", "team")); err != nil {
				t.Fatalf("remove team category failed: %v", err)
			}

			if err := cmdUnlink([]string{"skills", "alpha"}); err != nil {
				t.Fatalf("expected unlink of last link in missing category to succeed, got: %v", err)
			}
			statePath, err := currentProjectConfigPath()
			if err != nil {
				t.Fatalf("currentProjectConfigPath failed: %v", err)
			}
			managed, ok, err := readConfigIfExists(statePath)
			if err != nil || !ok {
				t.Fatalf("readConfigIfExists failed: ok=%v err=%v", ok, err)
			}
			if len(managed.Links["skills"]) != 0 {
				t.Fatalf("expected links.skills to be empty (NOT rewritten to other/team), got %+v", managed.Links["skills"])
			}
		})
	})
}

// Round 5 #4 & #7: External --config accessed through an intermediate directory
// symlink pointing into a managed link target must be rejected BEFORE creating
// .state.lock across unlink, link, apply, and import.
func TestExternalConfigIntermediateDirSymlinkTraversalRejectedBeforeLock(t *testing.T) {
	t.Run("unlink rejects intermediate dir symlink to managed skill before creating state lock", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		src := t.TempDir()
		proj := t.TempDir()
		writeFileContent(t, filepath.Join(src, "skills", "custom", "my-skill", "SKILL.md"), "# skill\n")
		writeFileContent(t, filepath.Join(src, "skills", "custom", "my-skill", "sub", "overlay.json"), `{"targetRoot":".claude"}`)

		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("cmdInit failed: %v", err)
		}
		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"skills", "custom/my-skill"}); err != nil {
				t.Fatalf("cmdLink failed: %v", err)
			}
			// Create an intermediate directory symlink pointing to the managed skill symlink.
			dirLink := filepath.Join(proj, "dirlink")
			createTestSymlinkOrSkip(t, filepath.Join(proj, ".claude", "skills", "my-skill"), dirLink)
			stateDir, err := projectStateDir(proj)
			if err != nil {
				t.Fatalf("projectStateDir failed: %v", err)
			}
			stateLockPath := filepath.Join(stateDir, projectStateLockFileName)
			_ = os.Remove(stateLockPath)

			overlayViaSymlink := filepath.Join(dirLink, "sub", "overlay.json")
			err = cmdUnlink([]string{"--config", overlayViaSymlink, "skills", "my-skill"})
			if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
				t.Fatalf("expected intermediate dir symlink overlay rejection, got: %v", err)
			}
			if _, serr := os.Lstat(stateLockPath); !os.IsNotExist(serr) {
				t.Fatalf("expected pre-lock rejection to leave no .state.lock, lstat err=%v", serr)
			}
			if _, lerr := os.Lstat(filepath.Join(proj, ".claude", "skills", "my-skill")); lerr != nil {
				t.Fatalf("expected my-skill link to remain intact: %v", lerr)
			}
		})
	})

	t.Run("link apply and import reject target-aliasing overlay before creating state lock", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		src := t.TempDir()
		proj := t.TempDir()
		writeFileContent(t, filepath.Join(src, "skills", "custom", "my-skill", "SKILL.md"), "# skill\n")
		writeFileContent(t, filepath.Join(src, "skills", "custom", "my-skill", "overlay.json"), `{"links":{"skills":["custom/my-skill"]}}`)

		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("cmdInit failed: %v", err)
		}
		if err := cmdGroup([]string{"add", "dev", "custom/my-skill"}); err != nil {
			t.Fatalf("cmdGroup add failed: %v", err)
		}

		// Pre-create .claude/skills/my-skill -> source so dirlink traverses it cleanly,
		// while project state directory does not exist yet (no .state.lock).
		if err := os.MkdirAll(filepath.Join(proj, ".claude", "skills"), 0755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
		createTestSymlinkOrSkip(t, filepath.Join(src, "skills", "custom", "my-skill"), filepath.Join(proj, ".claude", "skills", "my-skill"))
		dirLink := filepath.Join(proj, "via-dir")
		createTestSymlinkOrSkip(t, filepath.Join(proj, ".claude", "skills", "my-skill"), dirLink)
		overlayPath := filepath.Join(dirLink, "overlay.json")

		stateDir, err := projectStateDir(proj)
		if err != nil {
			t.Fatalf("projectStateDir failed: %v", err)
		}
		stateLockPath := filepath.Join(stateDir, projectStateLockFileName)

		withWorkingDir(t, proj, func() {
			for _, tc := range []struct {
				name string
				run  func() error
			}{
				{name: "link", run: func() error { return cmdLink([]string{"--config", overlayPath, "skills", "custom/my-skill"}) }},
				{name: "apply", run: func() error { return cmdApply([]string{"--config", overlayPath}) }},
				{name: "import", run: func() error { return cmdImport([]string{"--config", overlayPath, "dev"}) }},
			} {
				err := tc.run()
				if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
					t.Fatalf("%s: expected target-alias rejection, got: %v", tc.name, err)
				}
				if _, serr := os.Lstat(stateLockPath); !os.IsNotExist(serr) {
					t.Fatalf("%s: expected zero side effects (no .state.lock), lstat err=%v", tc.name, serr)
				}
			}
		})
	})
}

// Round 5 #5: Sanitize userless SCP-style host:path URL tokens in Git output
// while preserving normal log prefixes, Windows paths, and host:port text.
func TestSanitizeOutputCredentialsUserlessSCP(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "userless SCP with query token",
			in:   "fatal: repository 'example.invalid:org/repo?token=secret123' not found",
			want: "fatal: repository 'example.invalid:org/repo' not found",
		},
		{
			name: "userless SCP with fragment and trailing period",
			in:   "fatal: unable to access github.com:org/repo.git#secretfrag.",
			want: "fatal: unable to access github.com:org/repo.git.",
		},
		{
			name: "userless SCP with empty path before query",
			in:   "fatal: bad remote example.invalid:?token=secret",
			want: "fatal: bad remote <invalid-url>",
		},
		{
			name: "user SCP with password and query",
			in:   "remote: failed for user:pass@example.invalid:org/repo?token=secret",
			want: "remote: failed for ***@example.invalid:org/repo",
		},
		{
			name: "scheme URL with credentials query and fragment",
			in:   "fatal: unable to access 'https://user:pass@example.invalid/org/repo.git?token=secret#frag'",
			want: "fatal: unable to access 'https://***@example.invalid/org/repo.git'",
		},
		{
			name: "normal git log prefixes preserved",
			in:   "fatal: could not read from remote repository\nerror: authentication failed",
			want: "fatal: could not read from remote repository\nerror: authentication failed",
		},
		{
			name: "windows drive path preserved",
			in:   `error: cannot open C:\work\demo\repo\file.txt`,
			want: `error: cannot open C:\work\demo\repo\file.txt`,
		},
		{
			name: "plain host:port preserved",
			in:   "ssh: connect to host example.invalid:2222 refused",
			want: "ssh: connect to host example.invalid:2222 refused",
		},
		{
			name: "source file line numbers preserved",
			in:   "internal/cli/main.go:123: syntax error",
			want: "internal/cli/main.go:123: syntax error",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeOutputCredentials(tc.in)
			if got != tc.want {
				t.Fatalf("sanitizeOutputCredentials(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

// Round 5 #6: 100-item link + apply must complete in well under 2 seconds
// (eliminating the O(N^2) recursive ancestor directory enumeration regression).
func TestHundredItemLinkAndApplyPerformance(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	src := t.TempDir()
	proj := t.TempDir()
	for i := 0; i < 50; i++ {
		writeFileContent(t, filepath.Join(src, "skills", "batch", fmt.Sprintf("skill-%03d", i), "SKILL.md"), "# skill\n")
		writeFileContent(t, filepath.Join(src, "agents", fmt.Sprintf("agent-%03d.md", i)), "# agent\n")
	}

	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}

	withWorkingDir(t, proj, func() {
		start := time.Now()
		if err := cmdLink([]string{"all"}); err != nil {
			t.Fatalf("cmdLink all failed: %v", err)
		}
		linkDur := time.Since(start)

		applyStart := time.Now()
		if err := cmdApply(nil); err != nil {
			t.Fatalf("cmdApply failed: %v", err)
		}
		applyDur := time.Since(applyStart)
		totalDur := time.Since(start)

		t.Logf("100-item timings: link=%v apply=%v total=%v", linkDur, applyDur, totalDur)

		lock, err := readLock(".claude")
		if err != nil {
			t.Fatalf("readLock failed: %v", err)
		}
		if len(lock.Entries) != 100 {
			t.Fatalf("expected 100 lock entries, got %d", len(lock.Entries))
		}
		limit := 2 * time.Second
		if runtime.GOOS == "windows" {
			limit = 10 * time.Second
		}
		if totalDur >= limit {
			t.Fatalf("100-item link+apply too slow: %v (want < %v)", totalDur, limit)
		}
	})
}
