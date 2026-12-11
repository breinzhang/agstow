package cli

// Regression tests for the round-9 final-review fixes:
//
//  1. doctor --fix must fall back to the READ-ONLY path whenever the safety
//     gate fails (symlinked ~/.agstow), for both the single-project and the
//     --all-projects --fix flows, and checkProjectState must itself reject
//     unsafe state directories instead of diagnosing/repairing through them.
//  2. validateTargetRootBoundaryForProject must classify absolute targetRoots
//     on the RAW path's lexical containment, so a corridor that leaves the
//     project through one symlink and re-enters it through another can never
//     skip the ancestor symlink walk.
//  3. degradedEntryDeclared must protect lock entries declared through
//     multi-level skills-category selectors and through subscriptions to
//     groups whose definition is missing from skill-groups.json.
//  4. The declared changed-target guidance must point at `apply` (not
//     `apply --prune`, which is reserved for undeclared residue).

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// symlinkedAgstowHome redirects <home>/.agstow to <home>/real-agstow through
// a symbolic link and returns the real state root.
func symlinkedAgstowHome(t *testing.T, home string) string {
	t.Helper()
	realAgstow := filepath.Join(home, "real-agstow")
	if err := os.Rename(filepath.Join(home, ".agstow"), realAgstow); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realAgstow, filepath.Join(home, ".agstow")); err != nil {
		t.Fatal(err)
	}
	return realAgstow
}

// firstProjectLockFile locates the single project lock file under the real
// (post-rename) agstow state tree.
func firstProjectLockFile(t *testing.T, realAgstow string) string {
	t.Helper()
	projectsDir := filepath.Join(realAgstow, "projects")
	entries, err := os.ReadDir(projectsDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected registered project state dirs under %s: %v", projectsDir, err)
	}
	for _, e := range entries {
		locksDir := filepath.Join(projectsDir, e.Name(), "locks")
		files, lerr := os.ReadDir(locksDir)
		if lerr == nil && len(files) > 0 {
			return filepath.Join(locksDir, files[0].Name())
		}
	}
	t.Fatal("expected a project lock file under the real state tree")
	return ""
}

func assertUnsafeStateError(t *testing.T, checks []doctorCheck, out string) {
	t.Helper()
	if doctorLevelCount(checks, doctorLevelError) == 0 {
		t.Fatalf("expected at least one ERROR after the safety gate, got:\n%s", out)
	}
	for _, c := range checks {
		if c.Category == "orphan-state" &&
			strings.Contains(c.Message, "unsafe project state directory") &&
			strings.Contains(c.Message, "symbolic link") {
			return
		}
	}
	t.Fatalf("expected an unsafe-state orphan ERROR mentioning the symbolic link, got: %+v\n%s", checks, out)
}

// Item 1: single-project `doctor --fix` with a symlinked ~/.agstow must be
// diagnosed read-only: the missing declared link is never recreated through
// the redirected state root and the project lock file stays byte-identical.
func TestDoctorFixSymlinkedAgstowHomeNeverRepairs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	home, _, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()

	// Break a declared link: the target disappears while the source
	// survives, so a d.fix=true run would recreate it on disk.
	linkPath := filepath.Join(projectDir, ".claude", "skills", "alpha")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}

	realAgstow := symlinkedAgstowHome(t, home)
	lockFile := firstProjectLockFile(t, realAgstow)
	before, err := os.ReadFile(lockFile)
	if err != nil {
		t.Fatal(err)
	}

	report, out, err := doctorJSONTolerant(t, "--fix")
	if err == nil {
		t.Fatal("doctor --fix must exit non-zero when the state root fails the safety gate")
	}
	if len(report.Projects) == 0 {
		t.Fatalf("expected a project scope in the report:\n%s", out)
	}
	assertUnsafeStateError(t, report.Projects[0].Checks, out)

	// Disk zero-change assertions: no link recreated, lock untouched.
	if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
		t.Fatal("doctor --fix must not recreate the missing link through a symlinked state root")
	}
	after, readErr := os.ReadFile(lockFile)
	if readErr != nil || !bytes.Equal(before, after) {
		t.Fatalf("project lock file must stay byte-identical (err=%v)", readErr)
	}
}

// Item 1: the same guarantee for `doctor --all-projects --fix`.
func TestDoctorFixAllProjectsSymlinkedAgstowHomeNeverRepairs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	home, _, projectDir := doctorEnv(t)

	// Break a declared link so a d.fix=true run would recreate it.
	linkPath := filepath.Join(projectDir, ".claude", "skills", "alpha")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}

	realAgstow := symlinkedAgstowHome(t, home)
	lockFile := firstProjectLockFile(t, realAgstow)
	before, err := os.ReadFile(lockFile)
	if err != nil {
		t.Fatal(err)
	}

	report, out, err := doctorJSONTolerant(t, "--all-projects", "--fix")
	if err == nil {
		t.Fatal("doctor --all-projects --fix must exit non-zero when the state root fails the safety gate")
	}
	if len(report.Projects) == 0 {
		t.Fatalf("expected a project scope in the report:\n%s", out)
	}
	assertUnsafeStateError(t, report.Projects[0].Checks, out)

	if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
		t.Fatal("doctor --all-projects --fix must not recreate the missing link through a symlinked state root")
	}
	after, readErr := os.ReadFile(lockFile)
	if readErr != nil || !bytes.Equal(before, after) {
		t.Fatalf("project lock file must stay byte-identical (err=%v)", readErr)
	}
}

// Item 2: an absolute targetRoot that leaves the project through a symlinked
// directory (linkdir) and re-enters it through another (back) must be
// rejected — in both its raw lexical spellings.
func TestValidateTargetRootBoundarySymlinkRoundTripRejected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	base := t.TempDir()
	realWS := filepath.Join(base, "real-ws")
	projectRoot := filepath.Join(realWS, "proj")
	outside := filepath.Join(base, "outside")
	mkdirTestDir(t, projectRoot)
	mkdirTestDir(t, outside)
	mkdirTestDir(t, filepath.Join(projectRoot, "real", "deep"))
	// The hostile corridor: proj/linkdir -> outside, outside/back -> proj/real.
	createTestSymlinkOrSkip(t, outside, filepath.Join(projectRoot, "linkdir"))
	if err := os.Symlink(filepath.Join(projectRoot, "real"), filepath.Join(outside, "back")); err != nil {
		t.Fatal(err)
	}
	wsLink := filepath.Join(base, "ws-link")
	if err := os.Symlink(realWS, wsLink); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{
		filepath.Join(wsLink, "proj", "linkdir", "back", "deep"),
		filepath.Join(realWS, "proj", "linkdir", "back", "deep"),
	} {
		err := validateTargetRootBoundaryForProject(projectRoot, p)
		if err == nil {
			t.Fatalf("symlink round-trip targetRoot %s must be rejected", p)
		}
		if !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("expected explicit symlink rejection for %s, got: %v", p, err)
		}
	}
}

// Item 2: legitimate absolute targetRoots inside the project keep working,
// including the macOS /tmp -> /private/tmp style alias where the registered
// projectRoot is spelled through the alias but the raw target path is the
// dereferenced one.
func TestValidateTargetRootBoundaryInProjectAbsoluteAccepted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ on Windows")
	}
	base := t.TempDir()
	projectRoot := filepath.Join(base, "proj")
	mkdirTestDir(t, filepath.Join(projectRoot, ".claude"))
	mkdirTestDir(t, filepath.Join(projectRoot, ".claude", "skills"))

	if err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, ".claude")); err != nil {
		t.Fatalf("legitimate in-project absolute targetRoot rejected: %v", err)
	}
	if err := validateTargetRootBoundaryForProject(projectRoot, filepath.Join(projectRoot, ".claude", "skills")); err != nil {
		t.Fatalf("legitimate nested in-project absolute targetRoot rejected: %v", err)
	}

	// Alias project root (the macOS /tmp -> /private/tmp scenario): the
	// registered projectRoot is spelled through the alias prefix and the
	// raw absolute targetRoot keeps the same alias spelling, so the raw
	// path stays lexically inside the raw project root and must pass.
	aliasBase := filepath.Join(base, "alias-root")
	mkdirTestDir(t, filepath.Join(aliasBase, "proj2", ".claude"))
	linkBase := filepath.Join(base, "alias-link")
	if err := os.Symlink(aliasBase, linkBase); err != nil {
		t.Fatal(err)
	}
	if err := validateTargetRootBoundaryForProject(filepath.Join(linkBase, "proj2"), filepath.Join(linkBase, "proj2", ".claude")); err != nil {
		t.Fatalf("alias-prefixed projectRoot with alias-spelled targetRoot rejected: %v", err)
	}
}

func lockEntryCount(lock Lock, kind, name string) int {
	n := 0
	for _, e := range lock.Entries {
		if e.Kind == kind && e.Name == name {
			n++
		}
	}
	return n
}

// multiLevelCategoryEnv registers a project that declares the whole
// multi-level classification path skills/team/frontend and imports it via a
// subscribed group, so the lock holds an ui-web entry from
// skills/team/frontend/ui/web with Group "team/frontend/ui".
func multiLevelCategoryEnv(t *testing.T) (home, src, projectDir string) {
	t.Helper()
	home = t.TempDir()
	src = filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "team", "frontend", "ui", "web", "SKILL.md"), "# ui-web\n")
	projectDir = filepath.Join(t.TempDir(), "project")
	mkdirTestDir(t, projectDir)
	setTestHome(t, home)
	restore := chdirForTest(t, projectDir)
	t.Cleanup(restore)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestGroups(t, map[string][]string{"ui": {"team/frontend"}})
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if err := cmdImport([]string{"ui"}); err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if err := cmdLink([]string{"skills", "team/frontend"}); err != nil {
		t.Fatalf("link failed: %v", err)
	}
	return home, src, projectDir
}

// Item 3a: under GENUINE degraded resolution (skill-groups.json stays
// VALID, but a declared selector's source is gone so resolveLinksWithGroups
// fails), the multi-level selector "team/frontend" must still protect the
// skills/team/frontend/ui/web lock entry from doctor --fix removal and from
// false "undeclared" warnings. (The previous version of this test corrupted
// skill-groups.json, which made doctor bail out long before the degraded
// sets were ever built — the protection code was never executed.)
func TestDoctorFixProtectsMultiLevelCategoryOnDegrade(t *testing.T) {
	home, src, projectDir := multiLevelCategoryEnv(t)
	_ = home
	_ = src
	restore := chdirForTest(t, projectDir)
	defer restore()

	// Delete the target link so an unprotected --fix run would remove the
	// stale undeclared missing entry. The entry name is the basename of
	// the source directory (.../ui/web -> "web").
	linkPath := filepath.Join(projectDir, ".claude", "skills", "web")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(projectDir, ".claude")
	before := readTestLock(t, lockPath)
	if lockEntryCount(before, "skills", "web") == 0 {
		t.Fatalf("precondition: expected web lock entries, got %+v", before.Entries)
	}

	// Force GENUINE degraded resolution while keeping skill-groups.json
	// fully valid: additionally declare a selector whose source directory
	// does not exist, so resolveLinksWithGroups fails and the doctor run
	// takes the degradeActive = true path (buildDegradedSelectorSets +
	// degradedEntryDeclared) instead of bailing out early on a corrupt
	// groups file.
	cfgPath := filepath.Join(projectStateDirMust(t, projectDir), configFileName)
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		ProjectRoot string              `json:"projectRoot"`
		SkillGroups []string            `json:"skillGroups,omitempty"`
		SourceRoot  string              `json:"sourceRoot,omitempty"`
		TargetRoot  string              `json:"targetRoot,omitempty"`
		Proxy       string              `json:"proxy,omitempty"`
		Links       map[string][]string `json:"links,omitempty"`
		Targets     map[string]struct {
			SkillGroups []string            `json:"skillGroups,omitempty"`
			Links       map[string][]string `json:"links,omitempty"`
		} `json:"targets,omitempty"`
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatalf("registered project config is not valid JSON: %v", err)
	}
	if rec.Targets != nil {
		for key, tgt := range rec.Targets {
			if tgt.Links == nil {
				tgt.Links = map[string][]string{}
			} else {
				tgt.Links = map[string][]string{}
				for k, v := range rec.Targets[key].Links {
					tgt.Links[k] = v
				}
			}
			tgt.Links["skills"] = []string{"team/frontend", "broken/gone"}
			rec.Targets[key] = tgt
		}
	} else {
		rec.Links = map[string][]string{}
		if rec.Links == nil {
			rec.Links = map[string][]string{}
		}
		rec.Links["skills"] = []string{"team/frontend", "broken/gone"}
	}
	out, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, append(out, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	// Precondition: skill-groups.json must still be VALID JSON — the
	// degrade must come from resolution, not from a corrupt groups file.
	groupsData, readErr := os.ReadFile(mustSkillGroupsPath())
	if readErr != nil {
		t.Fatal(readErr)
	}
	var groupsCheck map[string]json.RawMessage
	if err := json.Unmarshal(groupsData, &groupsCheck); err != nil {
		t.Fatalf("precondition broken: skill-groups.json must stay valid: %v", err)
	}

	docOut, docErr := tolerantDoctorRun(t, "--fix")
	if docErr == nil {
		t.Fatalf("doctor --fix must exit non-zero for the unfixed missing link:\n%s", docOut)
	}
	// Proof that the degrade path was genuinely taken (resolution failed
	// while the groups file stayed readable).
	if !strings.Contains(docOut, "declared links could not be fully resolved") {
		t.Fatalf("expected the genuine degraded-resolution warning:\n%s", docOut)
	}
	after := readTestLock(t, lockPath)
	if got := lockEntryCount(after, "skills", "web"); got != lockEntryCount(before, "skills", "web") {
		t.Fatalf("multi-level declared lock entry must survive degraded --fix (before=%d after=%d):\n%s", lockEntryCount(before, "skills", "web"), got, docOut)
	}
	if _, lstatErr := os.Lstat(linkPath); !os.IsNotExist(lstatErr) {
		t.Fatal("degraded --fix must not recreate anything on disk")
	}
	// No false "undeclared" complaint for the protected multi-level entry.
	if strings.Contains(docOut, "stale undeclared") || strings.Contains(docOut, "no longer declared") {
		t.Fatalf("protected multi-level entry must not be reported as undeclared residue:\n%s", docOut)
	}
}

// Item 3b/3c: a project subscribed to a group whose definition vanished from
// skill-groups.json must keep its OwnerGroups-carrying lock entries: the
// missing subscription must not turn them into removable residue.
func TestDoctorFixProtectsMissingGroupSubscriptionOnDegrade(t *testing.T) {
	home := t.TempDir()
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	projectDir := filepath.Join(t.TempDir(), "project")
	mkdirTestDir(t, projectDir)
	setTestHome(t, home)
	restore := chdirForTest(t, projectDir)
	defer restore()
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}})
	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if err := cmdImport([]string{"dev"}); err != nil {
		t.Fatalf("import failed: %v", err)
	}

	// Delete the target link so an unprotected --fix run would remove the
	// stale undeclared missing entry.
	linkPath := filepath.Join(projectDir, ".claude", "skills", "alpha")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(projectDir, ".claude")
	before := readTestLock(t, lockPath)
	if lockEntryCount(before, "skills", "alpha") == 0 {
		t.Fatalf("precondition: expected alpha lock entries, got %+v", before.Entries)
	}

	// Drop the subscribed group definition: skill-groups.json stays valid
	// but no longer contains "dev", so resolution degrades.
	writeTestGroups(t, map[string][]string{})

	out, err := tolerantDoctorRun(t, "--fix")
	if err == nil {
		t.Fatalf("doctor --fix must exit non-zero for the unfixed missing link:\n%s", out)
	}
	after := readTestLock(t, lockPath)
	if got := lockEntryCount(after, "skills", "alpha"); got != lockEntryCount(before, "skills", "alpha") {
		t.Fatalf("lock entries carrying a missing group's OwnerGroups must survive degraded --fix (before=%d after=%d):\n%s", lockEntryCount(before, "skills", "alpha"), got, out)
	}
	found := false
	for _, e := range after.Entries {
		if e.Kind == "skills" && e.Name == "alpha" {
			for _, owner := range e.OwnerGroups {
				if owner == "dev" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("OwnerGroups [dev] must stay on the protected entry: %+v\n%s", after.Entries, out)
	}
	if _, err := os.Lstat(linkPath); !os.IsNotExist(err) {
		t.Fatal("degraded --fix must not recreate anything on disk")
	}
}

// Item 4: the declared changed-target guidance must tell the user to re-run
// `apply` after removing the replaced file — never the undeclared-residue
// `apply --prune` wording.
func TestDoctorDeclaredChangedTargetGuidanceSaysApply(t *testing.T) {
	_, _, projectDir := doctorEnv(t)
	restore := chdirForTest(t, projectDir)
	defer restore()

	// Replace the managed link with a user-owned real file.
	linkPath := filepath.Join(projectDir, ".claude", "skills", "alpha")
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	writeFileContent(t, linkPath, "user data\n")

	out, err := tolerantDoctorRun(t, "--fix")
	if err != nil {
		t.Fatalf("declared changed target is a warning, not an error: %v\n%s", err, out)
	}
	if !strings.Contains(out, "changed target (user-modified, left untouched)") {
		t.Fatalf("expected kept changed-target warning:\n%s", out)
	}
	if !strings.Contains(out, "then run `agstow apply` to re-establish the managed link") {
		t.Fatalf("declared changed-target guidance must point at `apply`:\n%s", out)
	}
	if strings.Contains(out, "drop the stale lock entry") {
		t.Fatalf("declared changed-target guidance must not use the undeclared-residue `apply --prune` wording:\n%s", out)
	}
	if !strings.Contains(out, "`agstow unlink` is refused for changed targets") {
		t.Fatalf("guidance must keep the unlink refusal note:\n%s", out)
	}
	// The user file must survive untouched.
	data, readErr := os.ReadFile(linkPath)
	if readErr != nil || string(data) != "user data\n" {
		t.Fatalf("doctor --fix must not touch user files: %v %q", readErr, data)
	}
}
