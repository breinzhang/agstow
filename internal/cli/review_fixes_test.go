package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w

	var buf bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&buf, r)
		_ = r.Close()
		done <- copyErr
	}()

	var copyErr error
	var waited bool
	cleanup := func() {
		if !waited {
			_ = w.Close()
			copyErr = <-done
			waited = true
		}
		os.Stdout = old
	}
	defer cleanup()

	runErr := fn()
	cleanup()
	if copyErr != nil {
		t.Fatalf("captureStdout copy failed: %v", copyErr)
	}
	return buf.String(), runErr
}

func createTestSymlinkOrSkip(t *testing.T, target, linkPath string) {
	t.Helper()
	if err := os.Symlink(target, linkPath); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("unprivileged symlink creation unavailable on Windows: %v", err)
		}
		t.Fatal(err)
	}
}

// #3 + Round 3 #4: Project + Target-root lock isolation and cross-target protection.
func TestLockIsolationAcrossTargetRootsInSameProject(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "alpha", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "beta", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	externalCfg := filepath.Join(tmp, "agents-overlay.json")
	writeTestConfig(t, externalCfg, Config{SourceRoot: sourceRoot, TargetRoot: ".agents"})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"--target", ".claude", "skills", "custom/alpha"}); err != nil {
			t.Fatal(err)
		}
		// Without --config, linking into a different targetRoot on a project
		// already bound to .claude must be rejected to prevent config pollution.
		if err := cmdLink([]string{"--target", ".agents", "skills", "custom/beta"}); err == nil || !strings.Contains(err.Error(), "already configured for targetRoot") {
			t.Fatalf("expected cross-target rejection without --config, got %v", err)
		}
		// With --config, linking into .agents succeeds and uses an isolated lock.
		if err := cmdLink([]string{"--config", externalCfg, "skills", "custom/beta"}); err != nil {
			t.Fatal(err)
		}

		// Verify two distinct lock files exist and do not collide.
		claudeLock := readTestLock(t, filepath.Join(projectRoot, ".claude"))
		agentsLock := readTestLock(t, filepath.Join(projectRoot, ".agents"))
		if len(claudeLock.Entries) != 1 || claudeLock.Entries[0].Name != "alpha" {
			t.Fatalf(".claude lock = %#v, want [alpha]", claudeLock.Entries)
		}
		if len(agentsLock.Entries) != 1 || agentsLock.Entries[0].Name != "beta" {
			t.Fatalf(".agents lock = %#v, want [beta]", agentsLock.Entries)
		}

		// Unlinking all in .claude must NOT touch .agents.
		if err := cmdUnlink([]string{"--target", ".claude", "all"}); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "alpha"))
		assertPathExists(t, filepath.Join(projectRoot, ".agents", "skills", "beta"))

		agentsLockAfter := readTestLock(t, filepath.Join(projectRoot, ".agents"))
		if len(agentsLockAfter.Entries) != 1 || agentsLockAfter.Entries[0].Name != "beta" {
			t.Fatalf(".agents lock after .claude unlink = %#v, want [beta]", agentsLockAfter.Entries)
		}
	})
}

func TestReadLockRejectsMismatchedTargetRootAndEscapingEntry(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	projectRoot := filepath.Join(tmp, "project")
	targetRoot := filepath.Join(projectRoot, ".claude")
	otherRoot := filepath.Join(projectRoot, ".agents")
	mkdirTestDir(t, targetRoot)
	mkdirTestDir(t, otherRoot)

	withWorkingDir(t, projectRoot, func() {
		p, err := lockPath(targetRoot)
		if err != nil {
			t.Fatal(err)
		}
		// Tamper lock TargetRoot to mismatch.
		badRootLock := Lock{Version: 1, TargetRoot: otherRoot}
		data, _ := json.Marshal(badRootLock)
		if err := atomicWriteFile(p, data, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := readLock(targetRoot); err == nil || !strings.Contains(err.Error(), "belongs to targetRoot") {
			t.Fatalf("expected targetRoot mismatch error, got %v", err)
		}

		// Tamper lock entry target to escape targetRoot.
		canonTarget, _ := canonicalAbsolutePath(targetRoot)
		escapingLock := Lock{
			Version:    1,
			TargetRoot: canonTarget,
			Entries: []LockEntry{{
				Kind:   "rules",
				Name:   "escape.md",
				Source: filepath.Join(tmp, "src", "rules", "escape.md"),
				Target: filepath.Join(projectRoot, "outside.md"),
			}},
		}
		data, _ = json.Marshal(escapingLock)
		if err := atomicWriteFile(p, data, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := readLock(targetRoot); err == nil || !strings.Contains(err.Error(), "escapes targetRoot") {
			t.Fatalf("expected escaping lock entry error, got %v", err)
		}
	})
}

// #4: Path containment, symlink ancestors, parent/child target collisions.
func TestPathTraversalAndSymlinkAncestorAndParentChildCollisions(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "custom", "one", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "agents", "sub", "a.md"))
	mkdirTestDir(t, projectRoot)

	// Reject escaping kinds & selectors.
	for _, badKind := range []string{"../escape", "a/b", `a\b`, "C:bad", "bad\x00kind", "."} {
		if _, err := resolveGenericKind(sourceRoot, filepath.Join(projectRoot, ".claude"), badKind, "*"); err == nil {
			t.Fatalf("expected bad kind %q to fail", badKind)
		}
	}
	for _, badSel := range []string{"../secret", "/abs/path", `C:\abs`, "custom/../one", "bad\nname"} {
		if _, err := resolveSkillsWithForeign(sourceRoot, filepath.Join(projectRoot, ".claude"), badSel, nil); err == nil {
			t.Fatalf("expected bad skill selector %q to fail", badSel)
		}
		if _, err := resolveGenericKind(sourceRoot, filepath.Join(projectRoot, ".claude"), "agents", badSel); err == nil {
			t.Fatalf("expected bad generic selector %q to fail", badSel)
		}
	}

	// Reject parent/child target collision in dedupeItems.
	parentTarget := filepath.Join(projectRoot, ".claude", "agents", "sub")
	childTarget := filepath.Join(projectRoot, ".claude", "agents", "sub", "a.md")
	_, err := dedupeItems([]LinkItem{
		{Kind: "agents", Name: "sub", Source: filepath.Join(sourceRoot, "agents", "sub"), Target: parentTarget},
		{Kind: "agents", Name: "sub/a.md", Source: filepath.Join(sourceRoot, "agents", "sub", "a.md"), Target: childTarget},
	})
	if err == nil || !strings.Contains(err.Error(), "collision") {
		t.Fatalf("expected parent/child collision error, got %v", err)
	}

	// Reject symlink ancestor inside targetRoot before creating links (Unix/symlink-capable).
	if runtime.GOOS != "windows" {
		outsideDir := filepath.Join(tmp, "outside")
		mkdirTestDir(t, outsideDir)
		targetRoot := filepath.Join(projectRoot, ".claude")
		mkdirTestDir(t, targetRoot)
		if err := os.Symlink(outsideDir, filepath.Join(targetRoot, "skills")); err != nil {
			t.Fatal(err)
		}
		withWorkingDir(t, projectRoot, func() {
			if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
				t.Fatal(err)
			}
			if err := cmdLink([]string{"skills", "custom/one"}); err == nil {
				t.Fatal("expected symlink ancestor escaping targetRoot to be rejected")
			}
			// Also reject symlink ancestor pointing inside targetRoot itself.
			insideDir := filepath.Join(targetRoot, "real-skills")
			mkdirTestDir(t, insideDir)
			_ = os.Remove(filepath.Join(targetRoot, "skills"))
			if err := os.Symlink(insideDir, filepath.Join(targetRoot, "skills")); err != nil {
				t.Fatal(err)
			}
			if err := cmdLink([]string{"skills", "custom/one"}); err == nil || !strings.Contains(err.Error(), "symbolic link ancestor") {
				t.Fatalf("expected symlink ancestor rejection, got %v", err)
			}
		})
	}
}

// #6: unlink --config contract & persisted group protection cannot be bypassed.
func TestUnlinkWithExternalConfigRespectsPersistedGroupsAndDoesNotMutateConfigs(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "grouped", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "manual", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		writeTestGroups(t, map[string][]string{"dev": {"local/grouped"}})
		if err := cmdImport([]string{"dev"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "local/manual"}); err != nil {
			t.Fatal(err)
		}

		// External overlay config with empty skillGroups must NOT bypass persisted group protection.
		extCfgPath := filepath.Join(tmp, "overlay.json")
		writeTestConfig(t, extCfgPath, Config{SourceRoot: sourceRoot, SkillGroups: []string{}})
		extBefore, err := os.ReadFile(extCfgPath)
		if err != nil {
			t.Fatal(err)
		}
		statePath, err := currentProjectConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		managedBefore, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}

		if err := cmdUnlink([]string{"--config", extCfgPath, "skills", "grouped"}); err == nil || !strings.Contains(err.Error(), "dev") {
			t.Fatalf("expected persisted group protection error, got %v", err)
		}

		// Unlinking the manual skill via --config removes the link & updates lock,
		// but leaves BOTH external config and managed central agstow.json untouched.
		if err := cmdUnlink([]string{"--config", extCfgPath, "skills", "manual"}); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "manual"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "grouped"))

		extAfter, _ := os.ReadFile(extCfgPath)
		if !bytes.Equal(extBefore, extAfter) {
			t.Fatalf("external --config file was modified")
		}
		managedAfter, _ := os.ReadFile(statePath)
		if !bytes.Equal(managedBefore, managedAfter) {
			t.Fatalf("managed project agstow.json was modified during unlink --config")
		}
	})
}

// #7: Recursive SKILL.md-aware skill discovery and clean partial unlink split.
func TestRecursiveNestedAndDirectSkillsAndPartialUnlinkSplit(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "standalone", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "team", "frontend", "react-ui", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "team", "backend", "go-api", "SKILL.md"))
	mkdirTestDir(t, projectRoot)

	// resolveAllLocalSkills discovers both direct and deeply nested leaf skills.
	items, err := resolveAllLocalSkills(sourceRoot, filepath.Join(projectRoot, ".claude"))
	if err != nil {
		t.Fatal(err)
	}
	var gotNames []string
	for _, it := range items {
		gotNames = append(gotNames, qualifiedSelectorForItem(it))
	}
	wantNames := []string{"standalone", "team/backend/go-api", "team/frontend/react-ui"}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("resolveAllLocalSkills = %v, want %v", gotNames, wantNames)
	}

	// Linking category "team" links leaf skills react-ui and go-api (not frontend/backend containers).
	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "team"}); err != nil {
			t.Fatal(err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "react-ui"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "go-api"))
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "frontend"))

		// Partial unlink splits "team" into "team/backend/go-api" which re-resolves cleanly.
		if err := cmdUnlink([]string{"skills", "react-ui"}); err != nil {
			t.Fatal(err)
		}
		statePath, _ := currentProjectConfigPath()
		managed, _, err := readConfigIfExists(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(managed.Links["skills"], []string{"team/backend/go-api"}) {
			t.Fatalf("managed links after nested partial unlink = %v, want [team/backend/go-api]", managed.Links["skills"])
		}
		if err := cmdApply(nil); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "react-ui"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "go-api"))
	})
}

// #8: Relative --src resolves to an absolute symlink that actually reads the source file.
func TestRelativeSourceRootCreatesWorkingAbsoluteSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink target check")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	projectRoot := filepath.Join(tmp, "project")
	relSrcDir := filepath.Join(projectRoot, "shared-assets")
	writeTestFile(t, filepath.Join(relSrcDir, "skills", "local", "demo", "SKILL.md"))

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", "./shared-assets"}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "local/demo"}); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(projectRoot, ".claude", "skills", "demo")
		dst, err := os.Readlink(target)
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(dst) {
			t.Fatalf("symlink destination %q must be absolute", dst)
		}
		data, err := os.ReadFile(filepath.Join(target, "SKILL.md"))
		if err != nil || strings.TrimSpace(string(data)) != "test" {
			t.Fatalf("reading through symlink failed: data=%q err=%v", string(data), err)
		}
	})
}

// #9 & #10: Uniform multi-arg unlink matching & never deleting unmanaged user symlinks.
func TestUnlinkUniformMultiArgAndNeverDeletesUnmanagedSymlink(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "alpha.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "beta.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "unmanaged.md"))
	mkdirTestDir(t, projectRoot)

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"rules", "alpha.md", "beta.md"}); err != nil {
			t.Fatal(err)
		}

		// Create a user-managed symlink outside the lock.
		unmanagedTarget := filepath.Join(projectRoot, ".claude", "rules", "unmanaged.md")
		createTestSymlinkOrSkip(t, filepath.Join(sourceRoot, "rules", "unmanaged.md"), unmanagedTarget)

		// Unlinking unmanaged link must fail and NEVER delete it.
		if err := cmdUnlink([]string{"rules", "unmanaged.md"}); err == nil {
			t.Fatal("expected error unlinking unmanaged symlink")
		}
		assertPathExists(t, unmanagedTarget)

		// Mixed valid + missing arg must fail before deleting anything.
		if err := cmdUnlink([]string{"rules", "alpha", "nonexistent"}); err == nil {
			t.Fatal("expected error when one of multiple unlink selectors does not match")
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "rules", "alpha.md"))

		// Extensionless generic selector + exact selector both match uniformly.
		if err := cmdUnlink([]string{"rules", "alpha", "beta.md"}); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "rules", "alpha.md"))
		assertMissing(t, filepath.Join(projectRoot, ".claude", "rules", "beta.md"))
		assertPathExists(t, unmanagedTarget)
	})
}

// #12: unimport preserves global explicit links.
func TestCmdUnimportPreservesGlobalExplicitLinks(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "grouped", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "rules", "global-rule.md"))
	mkdirTestDir(t, projectRoot)

	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot: sourceRoot,
		Links:      map[string][]string{"rules": {"global-rule.md"}},
	})
	writeTestGroups(t, map[string][]string{"dev": {"local/grouped"}})

	withWorkingDir(t, projectRoot, func() {
		if err := cmdApply(nil); err != nil {
			t.Fatal(err)
		}
		if err := cmdImport([]string{"dev"}); err != nil {
			t.Fatal(err)
		}
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "skills", "grouped"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "rules", "global-rule.md"))

		if err := cmdUnimport([]string{"dev"}); err != nil {
			t.Fatal(err)
		}
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "grouped"))
		assertPathExists(t, filepath.Join(projectRoot, ".claude", "rules", "global-rule.md"))
	})
}

// #13: cmdLink runs preflight before creating any links.
func TestCmdLinkPreflightPreventsPartialLinkCreation(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	projectRoot := filepath.Join(tmp, "project")
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "aaa", "SKILL.md"))
	writeTestFile(t, filepath.Join(sourceRoot, "skills", "local", "zzz", "SKILL.md"))
	// Pre-create blocking non-symlink file at second target.
	writeTestFile(t, filepath.Join(projectRoot, ".claude", "skills", "zzz"))

	withWorkingDir(t, projectRoot, func() {
		if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
			t.Fatal(err)
		}
		if err := cmdLink([]string{"skills", "local/aaa", "local/zzz"}); err == nil {
			t.Fatal("expected preflight conflict error on zzz")
		}
		// aaa must NOT have been created before zzz failed!
		assertMissing(t, filepath.Join(projectRoot, ".claude", "skills", "aaa"))
	})
}

// #14: Strict flag parsing in reorderFlags and cmdRemoteAdd --name presence.
func TestStrictFlagParsingAndRemoteAddEmptyNameRejection(t *testing.T) {
	// Value flag followed by another flag or -- must fail.
	if _, err := reorderFlags([]string{"acme", "https://github.com/example/skills.git", "--path", "--sync"}, map[string]bool{"path": true}); err == nil {
		t.Fatal("expected reorderFlags to reject --path followed by --sync")
	}
	if _, err := reorderFlags([]string{"--src", "--"}, map[string]bool{"src": true}); err == nil {
		t.Fatal("expected reorderFlags to reject --src followed by --")
	}

	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	mkdirTestDir(t, sourceRoot)
	if err := cmdInit([]string{"--src", sourceRoot}); err != nil {
		t.Fatal(err)
	}
	// Explicit --name "" with wildcard must fail.
	if err := cmdRemote([]string{"add", "acme", "https://github.com/example/skills.git", "--path", "skills/*", "--name="}); err == nil {
		t.Fatal("expected --name='' with wildcard to be rejected")
	}
	// Explicit --name "" with multiple --path flags must fail.
	if err := cmdRemote([]string{"add", "acme", "https://github.com/example/skills.git", "--path", "a", "--path", "b", "--name="}); err == nil {
		t.Fatal("expected --name='' with multiple paths to be rejected")
	}
}

// #15: Reject embedded credentials in remote repository URLs & sanitize URLs.
func TestValidateForeignSkillsRejectsEmbeddedCredentials(t *testing.T) {
	badURLs := []string{
		"https://alice:myfakeval@github.com/example/skills.git",
		"http://myfaketok@github.com/example/skills.git",
		"ssh://git:myfakeval@github.com/example/skills.git",
		"git://alice:myfakeval@github.com/example/skills.git",
		"git:myfakeval@github.com:example/skills.git",
	}
	for _, u := range badURLs {
		err := validateForeignSkills([]ForeignSkillRepository{{
			Repo:       "acme",
			Repository: u,
			Skills:     []ForeignSkill{{Name: "one", Path: "skills/one"}},
		}})
		if err == nil {
			t.Fatalf("expected credentialed URL %q to be rejected", u)
		}
		if strings.Contains(err.Error(), "myfakeval") || strings.Contains(err.Error(), "myfaketok") {
			t.Fatalf("error message leaked credentials: %v", err)
		}
	}

	// Passwordless SSH/SCP and HTTPS URLs are allowed.
	goodURLs := []string{
		"https://github.com/example/skills.git",
		"git@github.com:example/skills.git",
		"ssh://git@github.com/example/skills.git",
	}
	for _, u := range goodURLs {
		if err := validateForeignSkills([]ForeignSkillRepository{{
			Repo:       "acme",
			Repository: u,
			Skills:     []ForeignSkill{{Name: "one", Path: "skills/one"}},
		}}); err != nil {
			t.Fatalf("expected valid URL %q to pass, got %v", u, err)
		}
	}
}

// #16: Strict normalizeProxy validation.
func TestNormalizeProxyStrictValidation(t *testing.T) {
	for _, bad := range []string{
		" http://127.0.0.1:8080",
		"http://127.0.0.1:8080 ",
		"http://127.0.0.1:8080?",
		"http://127.0.0.1:8080#",
		"http://127.0.0.1:8080#frag",
		"http://127.0.0.1:8080?a=1",
		"socks5://user:pass@127.0.0.1:1080",
	} {
		if _, err := normalizeProxy(bad); err == nil {
			t.Fatalf("expected invalid proxy %q to fail", bad)
		}
	}
}

// #17: Accurate remote list status (synced, missing-cache, stale-cache).
func TestRemoteListDistinguishesSyncedMissingCacheAndStaleCache(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	sourceRoot := filepath.Join(tmp, "src")
	mkdirTestDir(t, sourceRoot)

	repo := ForeignSkillRepository{
		Repo:       "acme",
		Repository: "https://github.com/example/skills.git",
		Skills: []ForeignSkill{
			{Name: "one", Path: "skills/one"},
		},
	}
	writeTestConfig(t, filepath.Join(home, configDirName, configFileName), Config{
		SourceRoot:    sourceRoot,
		ForeignSkills: []ForeignSkillRepository{repo},
	})

	// 1. Not synced yet (no lock).
	out, err := captureStdout(t, func() error { return cmdRemoteList(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "not-synced") {
		t.Fatalf("expected not-synced in output, got:\n%s", out)
	}

	// 2. Locked, but cache directory missing on disk -> missing-cache.
	writeResolverRemoteSkillsLock(t, home, resolverExactRemoteLockEntries([]ForeignSkillRepository{repo}))
	out, err = captureStdout(t, func() error { return cmdRemoteList(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "missing-cache") {
		t.Fatalf("expected missing-cache in output, got:\n%s", out)
	}

	// 3. Cache directory exists -> synced.
	writeTestFile(t, filepath.Join(home, configDirName, "skills", "third-party", "acme", "one", "SKILL.md"))
	out, err = captureStdout(t, func() error { return cmdRemoteList(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "synced (1 synced)") {
		t.Fatalf("expected synced (1 synced) in output, got:\n%s", out)
	}

	// 4. Extra stale lock entry remains after remote remove --path -> stale-cache.
	staleLock := resolverExactRemoteLockEntries([]ForeignSkillRepository{{
		Repo:       "acme",
		Repository: "https://github.com/example/skills.git",
		Skills: []ForeignSkill{
			{Name: "one", Path: "skills/one"},
			{Name: "two", Path: "skills/two"},
		},
	}})
	writeResolverRemoteSkillsLock(t, home, staleLock)
	out, err = captureStdout(t, func() error { return cmdRemoteList(nil) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "stale-cache") {
		t.Fatalf("expected stale-cache in output, got:\n%s", out)
	}
}

// #18: group add rejects unconfigured third-party scopes & flattened collisions.
func TestGroupAddRejectsUnconfiguredRemoteAndFlattenedCollisions(t *testing.T) {
	_, source, _ := groupFixture(t)
	writeTestFile(t, filepath.Join(source, "skills", "other", "one", "SKILL.md"))

	// Unconfigured third-party scope must fail validation.
	if err := cmdGroup([]string{"add", "rem", "third-party"}); err == nil {
		t.Fatal("expected unconfigured third-party to fail group add")
	}
	if err := cmdGroup([]string{"add", "rem", "third-party/missing"}); err == nil {
		t.Fatal("expected unconfigured third-party/missing to fail group add")
	}

	// Flattened target collision (local/one + other/one) must fail at group add time.
	if err := cmdGroup([]string{"add", "dup", "local/one", "other/one"}); err == nil || !strings.Contains(err.Error(), "target conflict") {
		t.Fatalf("expected flattened target conflict at group add time, got %v", err)
	}
}

// #23: Project config serialization never writes foreignSkills.
func TestProjectConfigSerializationNeverWritesForeignSkills(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	setTestHome(t, home)
	projectRoot := filepath.Join(tmp, "project")
	mkdirTestDir(t, projectRoot)

	stateDir, err := projectStateDir(projectRoot)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(stateDir, configFileName)
	if err := writeConfigFile(statePath, Config{
		ProjectRoot: projectRoot,
		ForeignSkills: []ForeignSkillRepository{{
			Repo:       "leaked",
			Repository: "https://github.com/example/skills.git",
			Skills:     []ForeignSkill{{Name: "a", Path: "a"}},
		}},
		Links: map[string][]string{"rules": {"a.md"}},
	}); err != nil {
		t.Fatal(err)
	}
	raw := readRawJSONMap(t, statePath)
	if _, hasForeign := raw["foreignSkills"]; hasForeign {
		t.Fatalf("project config unexpectedly serialized foreignSkills: %s", string(raw["foreignSkills"]))
	}
}
