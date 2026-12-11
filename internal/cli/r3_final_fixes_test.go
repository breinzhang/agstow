package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// High-1: validateTargetKey relative-path handling must be POSIX-clean
// (path.Clean), not OS-dependent (filepath.Clean), so multi-segment relative
// keys such as .github/copilot stay valid on Windows while every unsafe shape
// is still rejected on every platform.
// ---------------------------------------------------------------------------

func TestValidateTargetKeyAcceptsRelativeSubdirKeys(t *testing.T) {
	good := []string{".github/copilot", ".claude", "sub/dir/target"}
	for _, key := range good {
		if err := validateTargetKey(key); err != nil {
			t.Fatalf("validateTargetKey(%q) = %v, want nil", key, err)
		}
	}
	bad := []string{
		`a\..\..\escape`,    // backslash traversal escape
		".github//copilot",  // duplicate slash
		".github/./copilot", // internal dot segment
		"/tmp/foo ",         // trailing space on absolute path
		"/tmp/a/../b",       // internal .. on absolute path
	}
	for _, key := range bad {
		if err := validateTargetKey(key); err == nil {
			t.Fatalf("validateTargetKey(%q) = nil, want error", key)
		}
	}
}

// ---------------------------------------------------------------------------
// Shared helpers.
// ---------------------------------------------------------------------------

// writeRawOverlayAt writes an external --config JSON at an exact path (used
// when the config must deliberately live inside an affected link target).
func writeRawOverlayAt(t *testing.T, path string, cfg map[string]any) {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, path, string(data))
}

// writeProjectTestLock seeds a per-target lock file for projectRoot/targetRoot
// without ever creating the project .state.lock, so High-3 tests can prove a
// rejected command never reached the state lock at all. Returns the lock path.
func writeProjectTestLock(t *testing.T, projectRoot, targetRoot, kind, name, source string) string {
	t.Helper()
	lock := Lock{
		Version:    1,
		TargetRoot: filepath.Join(projectRoot, targetRoot),
		Entries: []LockEntry{{
			Kind:      kind,
			Name:      name,
			Source:    source,
			Target:    filepath.Join(projectRoot, targetRoot, kind, name),
			CreatedAt: "2024-01-01T00:00:00Z",
		}},
	}
	path, err := lockPathForProject(projectRoot, targetRoot)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, path, string(data)+"\n")
	return path
}

// assertHigh3Rejected asserts the shared High-3 post-conditions: an aliasing
// rejection error, the first target (.claude) completely untouched, and no
// project .state.lock file ever created.
func assertHigh3Rejected(t *testing.T, proj, claudeLockPath string, claudeLockBytes []byte, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected external-config aliasing rejection, got nil error")
	}
	if !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
		t.Fatalf("expected pre-lock aliasing rejection, got: %v", err)
	}
	// First target (.claude) untouched: the symlink still exists as a symlink.
	link := filepath.Join(proj, ".claude", "skills", "alpha")
	info, lerr := os.Lstat(link)
	if lerr != nil {
		t.Fatalf(".claude link must survive a rejected command: %v", lerr)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf(".claude link was replaced or rewritten: mode=%v", info.Mode())
	}
	// And its lock file is byte-identical to the seeded one.
	now, rerr := os.ReadFile(claudeLockPath)
	if rerr != nil {
		t.Fatalf("reading .claude lock after rejection: %v", rerr)
	}
	if !bytes.Equal(now, claudeLockBytes) {
		t.Fatalf(".claude lock must stay byte-identical after a rejected command")
	}
	// No .state.lock was ever created for the project.
	stateLockPath := filepath.Join(projectStateDirMust(t, proj), projectStateLockFileName)
	if _, serr := os.Lstat(stateLockPath); !os.IsNotExist(serr) {
		t.Fatalf("rejected command must not create %s: %v", stateLockPath, serr)
	}
}

// high3Fixture builds a fresh project with both targets (.claude and .cursor)
// already linked via symlinks and seeded per-target locks, plus an external
// v1 config that lives INSIDE the second target's affected link subtree
// (.cursor/skills/beta/, reached through the beta directory symlink). Nothing
// creates the project .state.lock, so any command touching it must fail the
// pre-lock preflight first.
func high3Fixture(t *testing.T) (src, proj, ext2, claudeLockPath string, claudeLockBytes []byte) {
	t.Helper()
	home := t.TempDir()
	setTestHome(t, home)
	src = filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	proj = filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	mkdirTestDir(t, filepath.Join(proj, ".claude", "skills"))
	mkdirTestDir(t, filepath.Join(proj, ".cursor", "skills"))
	createTestSymlinkOrSkip(t, filepath.Join(src, "skills", "alpha"), filepath.Join(proj, ".claude", "skills", "alpha"))
	createTestSymlinkOrSkip(t, filepath.Join(src, "skills", "beta"), filepath.Join(proj, ".cursor", "skills", "beta"))
	claudeLockPath = writeProjectTestLock(t, proj, ".claude", "skills", "alpha", filepath.Join(src, "skills", "alpha"))
	writeProjectTestLock(t, proj, ".cursor", "skills", "beta", filepath.Join(src, "skills", "beta"))
	// Low: the overlay is written strictly INSIDE the affected link target
	// subtree (proj/.cursor/skills/beta/ -> src/skills/beta/), no longer
	// relying on the dropped same-parent-directory sibling rule.
	ext2 = filepath.Join(proj, ".cursor", "skills", "beta", "overlay.json")
	writeRawOverlayAt(t, ext2, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".cursor",
		"links":      map[string][]string{"skills": {"beta"}},
	})
	data, err := os.ReadFile(claudeLockPath)
	if err != nil {
		t.Fatal(err)
	}
	claudeLockBytes = data
	return src, proj, ext2, claudeLockPath, claudeLockBytes
}

// ---------------------------------------------------------------------------
// High-3: apply / link / unlink / import must reject an external --config that
// aliases or resides inside ANY affected link target BEFORE taking the project
// state lock — so the first target (.claude) is never half-written and no
// .state.lock file appears.
// ---------------------------------------------------------------------------

func TestApplyConfigAliasingSecondTargetRejectedBeforeAnyWrite(t *testing.T) {
	_, proj, ext2, claudeLockPath, claudeLockBytes := high3Fixture(t)
	var err error
	withWorkingDir(t, proj, func() {
		err = cmdApply([]string{"--config", ext2, "--agent", "claude,cursor"})
	})
	assertHigh3Rejected(t, proj, claudeLockPath, claudeLockBytes, err)
}

func TestLinkConfigAliasingSecondTargetRejectedBeforeAnyWrite(t *testing.T) {
	_, proj, ext2, claudeLockPath, claudeLockBytes := high3Fixture(t)
	var err error
	withWorkingDir(t, proj, func() {
		err = cmdLink([]string{"--config", ext2, "--agent", "claude,cursor", "skills", "beta"})
	})
	assertHigh3Rejected(t, proj, claudeLockPath, claudeLockBytes, err)
}

func TestUnlinkConfigAliasingSecondTargetRejectedBeforeAnyWrite(t *testing.T) {
	_, proj, ext2, claudeLockPath, claudeLockBytes := high3Fixture(t)
	var err error
	withWorkingDir(t, proj, func() {
		err = cmdUnlink([]string{"--config", ext2, "--agent", "claude,cursor", "skills", "beta"})
	})
	assertHigh3Rejected(t, proj, claudeLockPath, claudeLockBytes, err)
}

func TestImportConfigAliasingSecondTargetRejectedBeforeAnyWrite(t *testing.T) {
	src, proj, ext2, claudeLockPath, claudeLockBytes := high3Fixture(t)
	writeTestGroupStore(t, map[string]skillGroupKinds{
		"g1": testKinds(map[string][]string{"skills": {"beta"}}),
	})
	var err error
	withWorkingDir(t, proj, func() {
		err = cmdImport([]string{"--config", ext2, "--agent", "claude,cursor", "g1"})
	})
	assertHigh3Rejected(t, proj, claudeLockPath, claudeLockBytes, err)
	_ = src
}

// ---------------------------------------------------------------------------
// High-2 regression 1: a registered v2 project declares .claude (alpha); an
// external v1 --config declares only beta. doctor --config must diagnose the
// external beta declaration (linked, reported OK) and must never re-scope to
// the statePath-declared alpha (which previously silenced beta entirely).
// ---------------------------------------------------------------------------

func TestDoctorExternalV1ConfigOverridesRegisteredStateTargets(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("init: %v", err)
		}
		if err := cmdLink([]string{"skills", "alpha"}); err != nil {
			t.Fatalf("link alpha: %v", err)
		}
		if err := cmdLink([]string{"skills", "beta"}); err != nil {
			t.Fatalf("link beta: %v", err)
		}
	})
	overlay := writeOverlay(t, map[string]any{
		"sourceRoot": src,
		"targetRoot": ".claude",
		"links":      map[string][]string{"skills": {"beta"}},
	})
	var report doctorReport
	withWorkingDir(t, proj, func() {
		var err error
		report, _, err = doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config reported errors: %v\nchecks: %+v", err, report)
		}
	})
	// The registered project is the only scope; the report canonicalizes the
	// root (macOS /var -> /private/var), so match by position, not string.
	checks := doctorScopeChecks(report, "")
	if len(checks) == 0 {
		t.Fatal("doctor must produce project-scope checks for the external v1 config")
	}
	for _, c := range checks {
		if c.Level == doctorLevelError {
			t.Fatalf("doctor must not report ERROR for the external v1 config: %+v (all: %+v)", c, checks)
		}
		if strings.Contains(c.Message, "missing link") {
			t.Fatalf("doctor must not report a missing link under the external v1 config: %+v (all: %+v)", c, checks)
		}
	}
	betaOK := false
	for _, c := range checks {
		if c.Level == doctorLevelOK && strings.Contains(c.Message, filepath.Join("skills", "beta")) {
			betaOK = true
		}
	}
	if !betaOK {
		t.Fatalf("doctor must check the external beta declaration and report it OK; checks: %+v", checks)
	}
}

// ---------------------------------------------------------------------------
// High-2 regression 2: an external v2 multi-target --config with both targets
// correctly linked must produce a completely clean diagnosis (zero WARN and
// zero ERROR) — previously the external v2 targets were collapsed to a
// single-target check producing spurious warnings.
// ---------------------------------------------------------------------------

func TestDoctorExternalV2MultiTargetConfigCleanDiagnosis(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	src := filepath.Join(home, "src")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "skills", "beta", "SKILL.md"), "# beta\n")
	proj := filepath.Join(home, "proj")
	mkdirTestDir(t, proj)
	overlay := writeOverlay(t, map[string]any{
		"schemaVersion": 2,
		"sourceRoot":    src,
		"targets": map[string]any{
			".claude": map[string]any{"links": map[string][]string{"skills": {"alpha"}}},
			".cursor": map[string]any{"links": map[string][]string{"skills": {"beta"}}},
		},
	})
	withWorkingDir(t, proj, func() {
		if err := cmdApply([]string{"--config", overlay}); err != nil {
			t.Fatalf("apply --config overlay: %v", err)
		}
		report, _, err := doctorJSONTolerant(t, "--json", "--config", overlay)
		if err != nil {
			t.Fatalf("doctor --config must be clean for a correctly linked external v2 config: %v\nchecks: %+v", err, report)
		}
		// The report canonicalizes the project root (macOS /var -> /private/var);
		// match the (only) project scope by position instead of exact string.
		checks := doctorScopeChecks(report, "")
		if len(checks) == 0 {
			t.Fatal("doctor must produce project-scope checks for the external v2 config")
		}
		if n := doctorLevelCount(checks, doctorLevelWarn); n != 0 {
			t.Fatalf("external v2 multi-target diagnosis must have zero WARN, got %d: %+v", n, checks)
		}
		if n := doctorLevelCount(checks, doctorLevelError); n != 0 {
			t.Fatalf("external v2 multi-target diagnosis must have zero ERROR, got %d: %+v", n, checks)
		}
		for _, c := range checks {
			if strings.Contains(c.Message, "missing link") || strings.Contains(c.Message, "broken link") {
				t.Fatalf("no false positives allowed for a correctly linked external v2 config: %+v", c)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Medium-1 regression 1: with gitExclude disabled (default) and a hand-written
// info/exclude that contains no agstow managed block, `agstow link` must leave
// the file byte-for-byte identical (including the trailing blank line) and
// must not even touch its mtime.
// ---------------------------------------------------------------------------

func TestLinkDefaultGitExcludeLeavesHandWrittenExcludeByteIdentical(t *testing.T) {
	requireGitT(t)
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	gitRun(t, repo, "commit", "--allow-empty", "-q", "-m", "init")
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	original := "custom-pattern\n\n"
	writeFileContent(t, exclude, original)
	beforeStat, err := os.Stat(exclude)
	if err != nil {
		t.Fatal(err)
	}
	home, source := newGitExcludeFixture(t, repo, filepath.Join(repo, "project"))
	_ = home
	proj := filepath.Join(repo, "project")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdLink([]string{"--src", source, "skills", "alpha"}); err != nil {
			t.Fatalf("link must succeed with default gitExclude=false: %v", err)
		}
		lock := readTestLock(t, ".claude")
		if len(lock.Entries) == 0 {
			t.Fatal("link must still manage the .claude target")
		}
	})
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("info/exclude must stay byte-identical, got %q want %q", string(data), original)
	}
	afterStat, err := os.Stat(exclude)
	if err != nil {
		t.Fatal(err)
	}
	if !afterStat.ModTime().Equal(beforeStat.ModTime()) {
		t.Fatalf("info/exclude mtime changed: before=%v after=%v", beforeStat.ModTime(), afterStat.ModTime())
	}
}

// ---------------------------------------------------------------------------
// Medium-1 regression 2: with gitExclude disabled and info/exclude being a
// symbolic link to an outside file, `agstow link` must succeed (no blocking
// error) and must not modify the linked external file.
// ---------------------------------------------------------------------------

func TestLinkDefaultGitExcludeToleratesSymlinkedExclude(t *testing.T) {
	requireGitT(t)
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	gitRun(t, repo, "commit", "--allow-empty", "-q", "-m", "init")
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	external := filepath.Join(t.TempDir(), "outside-exclude.txt")
	writeFileContent(t, external, "custom\n")
	if err := os.Remove(exclude); err != nil {
		t.Fatal(err)
	}
	createTestSymlinkOrSkip(t, external, exclude)
	home, source := newGitExcludeFixture(t, repo, filepath.Join(repo, "project"))
	_ = home
	proj := filepath.Join(repo, "project")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdLink([]string{"--src", source, "skills", "alpha"}); err != nil {
			t.Fatalf("link must succeed when info/exclude is a symlink: %v", err)
		}
	})
	info, err := os.Lstat(exclude)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("info/exclude must still be a symlink after link")
	}
	data, err := os.ReadFile(external)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "custom\n" {
		t.Fatalf("linked external exclude file must stay untouched, got %q", string(data))
	}
}

// ---------------------------------------------------------------------------
// Medium-2 regression: refreshing the git-exclude block for .cursor must keep
// the exclusion entries the same project previously claimed for .claude —
// the union of current targets, the project state view targets and the
// project lock target roots feeds the rewrite.
// ---------------------------------------------------------------------------

func TestGitExcludeRefreshPreservesPreviouslyLinkedTargets(t *testing.T) {
	requireGitT(t)
	repo := filepath.Join(t.TempDir(), "repo")
	mkdirTestDir(t, repo)
	gitInit(t, repo)
	gitRun(t, repo, "commit", "--allow-empty", "-q", "-m", "init")
	home := t.TempDir()
	setTestHome(t, home)
	// The source tree lives OUTSIDE the repository so the only repo-side
	// artifacts are the links themselves (which the exclude block must hide).
	source := filepath.Join(home, "library")
	writeFileContent(t, filepath.Join(source, "skills", "local", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(source, "rules", "style.md"), "# style\n")
	proj := filepath.Join(repo, "project")
	mkdirTestDir(t, proj)
	withWorkingDir(t, proj, func() {
		if err := cmdLink([]string{"--src", source, "--git-exclude", "skills", "local/alpha"}); err != nil {
			t.Fatalf("link claude with --git-exclude: %v", err)
		}
		if err := cmdLink([]string{"--src", source, "--agent", "cursor", "--git-exclude", "rules", "style.md"}); err != nil {
			t.Fatalf("link cursor with --git-exclude: %v", err)
		}
	})
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	data, err := os.ReadFile(exclude)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "/.claude/skills/alpha") {
		t.Fatalf("info/exclude must keep the .claude entry after the .cursor refresh, got: %q", content)
	}
	if !strings.Contains(content, "/.cursor/rules/style.md") {
		t.Fatalf("info/exclude must contain the .cursor entry, got: %q", content)
	}
	if out := gitRun(t, repo, "status", "--porcelain"); out != "" {
		t.Fatalf("git status --porcelain must be empty when links are excluded, got: %q", out)
	}
}
