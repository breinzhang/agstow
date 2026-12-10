package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Round 6 #2: External --config traversal must evaluate symlinks and ".." in
// POSIX kernel (namei) order without pre-cleaning ".." across symlinks.
func TestExternalConfigPOSIXNameiDotDotAcrossSymlinkRejected(t *testing.T) {
	t.Run("raw managed_skill/../outside.json traverses managed skill symlink", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		src := t.TempDir()
		proj := t.TempDir()
		writeFileContent(t, filepath.Join(src, "skills", "custom", "my-skill", "SKILL.md"), "# skill\n")
		// Outside config lives in the PARENT of the symlink's real target directory
		// (<src>/skills/custom/outside.json), so `.claude/skills/my-skill/../outside.json`
		// resolves via POSIX namei through the managed skill link!
		writeFileContent(t, filepath.Join(src, "skills", "custom", "outside.json"), `{"targetRoot":".claude"}`)

		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("cmdInit failed: %v", err)
		}

		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"skills", "custom/my-skill"}); err != nil {
				t.Fatalf("cmdLink failed: %v", err)
			}
			stateDir, err := projectStateDir(proj)
			if err != nil {
				t.Fatalf("projectStateDir failed: %v", err)
			}
			stateLockPath := filepath.Join(stateDir, projectStateLockFileName)
			_ = os.Remove(stateLockPath)

			rawOverlay := filepath.Join(".claude", "skills", "my-skill") + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside.json"
			err = cmdUnlink([]string{"--config", rawOverlay, "skills", "my-skill"})
			if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
				t.Fatalf("expected POSIX namei symlink+.. traversal rejection, got: %v", err)
			}
			if _, serr := os.Lstat(stateLockPath); !os.IsNotExist(serr) {
				t.Fatalf("expected pre-lock rejection to leave no .state.lock, lstat err=%v", serr)
			}
			if _, lerr := os.Lstat(filepath.Join(proj, ".claude", "skills", "my-skill")); lerr != nil {
				t.Fatalf("expected managed skill link to remain untouched: %v", lerr)
			}
		})
	})

	t.Run("symlink with raw relative .. target traverses intermediate managed symlink", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)

		src := t.TempDir()
		proj := t.TempDir()
		writeFileContent(t, filepath.Join(src, "skills", "custom", "my-skill", "SKILL.md"), "# skill\n")
		writeFileContent(t, filepath.Join(src, "skills", "custom", "outside.json"), `{"targetRoot":".claude"}`)

		if err := cmdInit([]string{"--src", src}); err != nil {
			t.Fatalf("cmdInit failed: %v", err)
		}

		withWorkingDir(t, proj, func() {
			if err := cmdLink([]string{"skills", "custom/my-skill"}); err != nil {
				t.Fatalf("cmdLink failed: %v", err)
			}
			// Create a symlink whose raw target itself traverses .claude/skills/my-skill/../outside.json
			// so Readlink returns an un-cleaned path with ".." across a symlink.
			cfgLink := filepath.Join(proj, "sneaky-overlay.json")
			rawTarget := filepath.Join(".claude", "skills", "my-skill") + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside.json"
			createTestSymlinkOrSkip(t, rawTarget, cfgLink)

			stateDir, err := projectStateDir(proj)
			if err != nil {
				t.Fatalf("projectStateDir failed: %v", err)
			}
			stateLockPath := filepath.Join(stateDir, projectStateLockFileName)
			_ = os.Remove(stateLockPath)

			err = cmdUnlink([]string{"--config", cfgLink, "skills", "my-skill"})
			if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside affected link target") {
				t.Fatalf("expected rejection for symlink target with .. across managed skill, got: %v", err)
			}
			if _, serr := os.Lstat(stateLockPath); !os.IsNotExist(serr) {
				t.Fatalf("expected pre-lock rejection to leave no .state.lock, lstat err=%v", serr)
			}
			if _, lerr := os.Lstat(filepath.Join(proj, ".claude", "skills", "my-skill")); lerr != nil {
				t.Fatalf("expected managed skill link to remain untouched: %v", lerr)
			}
		})
	})
}

// Round 6 #3: Explicitly specified overlay skillGroups MUST protect their
// resolved targets during `unlink --config`, while staying out of persistent
// LockEntry.OwnerGroups so a subsequent plain `unlink --target <alt>` succeeds.
func TestUnlinkConfigHonorsExplicitOverlaySkillGroups(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	src := t.TempDir()
	proj := t.TempDir()
	writeFileContent(t, filepath.Join(src, "skills", "custom", "one", "SKILL.md"), "# one\n")

	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}
	if err := cmdGroup([]string{"add", "dev", "custom/one"}); err != nil {
		t.Fatalf("cmdGroup add failed: %v", err)
	}

	withWorkingDir(t, proj, func() {
		// Subscribe .claude to dev as well so persisted managed config has dev on .claude.
		if err := cmdImport([]string{"dev"}); err != nil {
			t.Fatalf("cmdImport dev failed: %v", err)
		}

		overlayDir := t.TempDir()
		altOverlayWithGroup := filepath.Join(overlayDir, "alt-overlay.json")
		data, _ := json.Marshal(map[string]any{
			"targetRoot":  ".alt",
			"skillGroups": []string{"dev"},
		})
		writeFileContent(t, altOverlayWithGroup, string(data))

		altOverlayNoGroup := filepath.Join(overlayDir, "alt-no-group.json")
		dataNoGroup, _ := json.Marshal(map[string]any{
			"targetRoot": ".alt",
		})
		writeFileContent(t, altOverlayNoGroup, string(dataNoGroup))

		// 1. apply --config alt-overlay.json creates .alt/skills/one with DirectOwner=true, OwnerGroups=nil.
		if err := cmdApply([]string{"--config", altOverlayWithGroup}); err != nil {
			t.Fatalf("cmdApply --config alt-overlay.json failed: %v", err)
		}
		altLock, err := readLock(".alt")
		if err != nil {
			t.Fatalf("readLock(.alt) failed: %v", err)
		}
		if len(altLock.Entries) != 1 || len(altLock.Entries[0].OwnerGroups) != 0 || !altLock.Entries[0].DirectOwner {
			t.Fatalf("expected .alt lock to have OwnerGroups=nil, DirectOwner=true, got %+v", altLock.Entries)
		}

		// 2. unlink --config alt-overlay.json skills one MUST be blocked by explicitly declared group "dev".
		err = cmdUnlink([]string{"--config", altOverlayWithGroup, "skills", "one"})
		if err == nil || !strings.Contains(err.Error(), "imported skill group") || !strings.Contains(err.Error(), "dev") {
			t.Fatalf("expected unlink --config alt-overlay.json to be blocked by dev, got: %v", err)
		}
		if _, lerr := os.Lstat(filepath.Join(proj, ".alt", "skills", "one")); lerr != nil {
			t.Fatalf("expected .alt/skills/one to remain intact after blocked unlink: %v", lerr)
		}

		// 3. Plain unlink --target .alt skills one (without --config) MUST succeed.
		if err := cmdUnlink([]string{"--target", ".alt", "skills", "one"}); err != nil {
			t.Fatalf("expected plain unlink --target .alt to succeed, got: %v", err)
		}
		if _, lerr := os.Lstat(filepath.Join(proj, ".alt", "skills", "one")); !os.IsNotExist(lerr) {
			t.Fatalf("expected .alt/skills/one to be removed, lstat err=%v", lerr)
		}

		// 4. Re-apply via overlay and verify an overlay targeting .alt WITHOUT
		// declaring skillGroups does NOT spuriously block unlink using .claude's persisted dev group.
		if err := cmdApply([]string{"--config", altOverlayWithGroup}); err != nil {
			t.Fatalf("re-apply --config alt-overlay.json failed: %v", err)
		}
		if err := cmdUnlink([]string{"--config", altOverlayNoGroup, "skills", "one"}); err != nil {
			t.Fatalf("expected unlink --config alt-no-group.json (no explicit groups) to succeed, got: %v", err)
		}
	})
}

// Round 6 #4: Single-label SSH host aliases in Git diagnostics must have query
// and fragment stripped/redacted while preserving log prefixes and Windows paths.
func TestSanitizeOutputCredentialsSingleLabelSSHHostAlias(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "single-label SSH host alias with query token",
			in:   "fatal: repository 'workgit:team/skills?token=secret123' not found",
			want: "fatal: repository 'workgit:team/skills' not found",
		},
		{
			name: "single-label SSH host alias with fragment",
			in:   "fatal: unable to access myhost:org/repo#frag",
			want: "fatal: unable to access myhost:org/repo",
		},
		{
			name: "prefixed without space before single-label SSH host alias",
			in:   "remote:workgit:team/skills?token=secret",
			want: "remote:workgit:team/skills",
		},
		{
			name: "single-label SSH host alias with empty path before query",
			in:   "fatal: bad remote workgit:?token=secret",
			want: "fatal: bad remote <invalid-url>",
		},
		{
			name: "excluded log and scheme prefixes with slashes preserved",
			in:   "fatal:/tmp/a/b\nerror:dir/file.txt\nwarning:path/to/item\nhint:docs/help\nremote:origin/main\nfile:local/path",
			want: "fatal:/tmp/a/b\nerror:dir/file.txt\nwarning:path/to/item\nhint:docs/help\nremote:origin/main\nfile:local/path",
		},
		{
			name: "windows forward-slash drive path preserved",
			in:   "fatal: cannot open C:/path/file.txt",
			want: "fatal: cannot open C:/path/file.txt",
		},
		{
			name: "windows backslash drive path preserved",
			in:   `error: cannot open C:\path\file.txt`,
			want: `error: cannot open C:\path\file.txt`,
		},
		{
			name: "single-char SSH host alias sanitized",
			in:   "fatal: repository 'g:team/repo.git?token=secret' not found",
			want: "fatal: repository 'g:team/repo.git' not found",
		},
		{
			name: "single-char SSH host alias with absolute path and query sanitized",
			in:   "fatal: unable to access g:/srv/repo.git?token=secret",
			want: "fatal: unable to access g:/srv/repo.git",
		},
		{
			name: "single-char SSH host alias with absolute path and fragment sanitized",
			in:   "fatal: unable to access 'g:/srv/repo.git#frag' and remote:g:/srv/repo.git#secret",
			want: "fatal: unable to access 'g:/srv/repo.git' and remote:g:/srv/repo.git",
		},
		{
			name: "quoted reserved-word git SSH host alias sanitized",
			in:   "fatal: could not read from 'git:team/repo.git?token=secret'",
			want: "fatal: could not read from 'git:team/repo.git'",
		},
		{
			name: "reserved-word remote SSH host alias with query and fragment sanitized",
			in:   `fatal: unable to access remote:org/repo?secret=1 and "remote:org/repo#frag"`,
			want: `fatal: unable to access remote:org/repo and "remote:org/repo"`,
		},
		{
			name: "compact remote prefix wrapping single-char and https URLs sanitized",
			in:   "remote:g:team/repo.git?token=secret\nremote:https://user:pass@example.com/org/repo.git?token=secret",
			want: "remote:g:team/repo.git\nremote:https://***@example.com/org/repo.git",
		},
		{
			name: "plain fatal message and windows paths remain intact",
			in:   "fatal: repository not found\nC:/Work/demo/file.txt\nC:\\work\\file.txt",
			want: "fatal: repository not found\nC:/Work/demo/file.txt\nC:\\work\\file.txt",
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

	// End-to-end check with a fake git binary emitting single-label SSH host aliases on stderr.
	t.Run("fake git stderr strips query and fragment from single-label SSH host aliases", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("shell script fake git test runs on unix")
		}
		fakeBinDir := t.TempDir()
		fakeGit := filepath.Join(fakeBinDir, "git")
		script := "#!/bin/sh\n" +
			"echo \"fatal: unable to access 'workgit:team/skills?token=secret' and myhost:org/repo#frag (ref C:/path/file)\" >&2\n" +
			"exit 128\n"
		if err := os.WriteFile(fakeGit, []byte(script), 0755); err != nil {
			t.Fatalf("write fake git failed: %v", err)
		}
		err := shallowClone(fakeGit, ForeignSkillRepository{
			Repo:       "work",
			Repository: "workgit:team/skills",
		}, filepath.Join(t.TempDir(), "clone"), os.Environ())
		if err == nil {
			t.Fatalf("expected shallowClone to fail with fake git error")
		}
		msg := err.Error()
		if strings.Contains(msg, "secret") || strings.Contains(msg, "#frag") || strings.Contains(msg, "?token") {
			t.Fatalf("expected query/fragment to be stripped from git error, got: %s", msg)
		}
		if !strings.Contains(msg, "workgit:team/skills") || !strings.Contains(msg, "myhost:org/repo") {
			t.Fatalf("expected sanitized repo identifiers to remain readable, got: %s", msg)
		}
		if !strings.Contains(msg, "fatal:") || !strings.Contains(msg, "C:/path/file") {
			t.Fatalf("expected fatal: prefix and C:/path/file to remain intact, got: %s", msg)
		}
	})
}

func TestSingleCharAbsoluteSCPRepositoryValidationAndSanitization(t *testing.T) {
	if runtime.GOOS != "windows" {
		if err := validateRepositoryURL("g:/srv/repo.git?token=secret"); err == nil {
			t.Fatalf("expected validateRepositoryURL to reject g:/srv/repo.git?token=secret on Unix")
		}
		if err := validateRepositoryURL("g:/srv/repo.git#frag"); err == nil {
			t.Fatalf("expected validateRepositoryURL to reject g:/srv/repo.git#frag on Unix")
		}
		if err := validateRepositoryURL("g:/srv/repo.git"); err != nil {
			t.Fatalf("expected clean g:/srv/repo.git to be accepted on Unix, got: %v", err)
		}
	}

	if got := sanitizeRepositoryURL("g:/srv/repo.git?token=secret"); got != "g:/srv/repo.git" {
		t.Fatalf("sanitizeRepositoryURL query: got %q, want %q", got, "g:/srv/repo.git")
	}
	if got := sanitizeRepositoryURL("g:/srv/repo.git#frag"); got != "g:/srv/repo.git" {
		t.Fatalf("sanitizeRepositoryURL fragment: got %q, want %q", got, "g:/srv/repo.git")
	}
	if got := sanitizeRepositoryURL("C:/Work/demo/file.txt"); got != "C:/Work/demo/file.txt" {
		t.Fatalf("sanitizeRepositoryURL windows forward path: got %q, want %q", got, "C:/Work/demo/file.txt")
	}
	if got := sanitizeRepositoryURL(`C:\work\file.txt`); got != `C:\work\file.txt` {
		t.Fatalf("sanitizeRepositoryURL windows backslash path: got %q, want %q", got, `C:\work\file.txt`)
	}
}

func TestExternalConfigRejectsAnyManagedAgstowStatePath(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	src := filepath.Join(t.TempDir(), "src")
	writeTestFile(t, filepath.Join(src, "skills", "local", "one", "SKILL.md"))

	if err := cmdInit([]string{"--src", src}); err != nil {
		t.Fatalf("cmdInit failed: %v", err)
	}
	if err := cmdGroup([]string{"add", "dev", "local/one"}); err != nil {
		t.Fatalf("cmdGroup add failed: %v", err)
	}

	globalCfg, err := globalConfigPath()
	if err != nil {
		t.Fatalf("globalConfigPath failed: %v", err)
	}
	skillGroupsFile := filepath.Join(home, configDirName, skillGroupsFileName)

	t.Run("fresh project symlink to .state.lock and skill-groups.json have zero side effects", func(t *testing.T) {
		project := filepath.Join(t.TempDir(), "fresh-project")
		mkdirTestDir(t, project)

		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatalf("projectStateDir failed: %v", err)
		}
		stateLockPath := filepath.Join(stateDir, ".state.lock")
		linkToStateLock := filepath.Join(t.TempDir(), "state-lock-alias.json")
		createTestSymlinkOrSkip(t, stateLockPath, linkToStateLock)

		withWorkingDir(t, project, func() {
			err := cmdLink([]string{"--config", linkToStateLock, "--target", ".alt", "skills", "local/one"})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected symlink to .state.lock to be rejected, got: %v", err)
			}
			if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects (no project state dir or .state.lock), got err=%v", statErr)
			}
			if _, statErr := os.Lstat(filepath.Join(project, ".alt")); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects (no .alt dir), got err=%v", statErr)
			}

			err = cmdLink([]string{"--config", skillGroupsFile, "--target", ".alt", "skills", "local/one"})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected skill-groups.json --config to be rejected, got: %v", err)
			}
			if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects after skill-groups.json rejection, got err=%v", statErr)
			}

			err = cmdApply([]string{"--config", globalCfg})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected global agstow.json --config to be rejected on apply, got: %v", err)
			}
			if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects after global agstow.json rejection, got err=%v", statErr)
			}

			err = cmdImport([]string{"--config", skillGroupsFile, "dev"})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected skill-groups.json --config to be rejected on import, got: %v", err)
			}
			if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects after import rejection, got err=%v", statErr)
			}

			err = cmdStatus([]string{"--config", skillGroupsFile})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected skill-groups.json --config to be rejected on status, got: %v", err)
			}

			arbitraryInsideAgstow := filepath.Join(home, configDirName, ".global-config.lock")
			if err := os.WriteFile(arbitraryInsideAgstow, []byte("{}\n"), 0600); err != nil {
				t.Fatalf("write arbitrary file inside ~/.agstow failed: %v", err)
			}
			err = cmdLink([]string{"--config", arbitraryInsideAgstow, "--target", ".alt", "skills", "local/one"})
			if err == nil || !strings.Contains(err.Error(), "must not alias or reside inside managed state directory") {
				t.Fatalf("expected arbitrary file inside ~/.agstow to be rejected, got: %v", err)
			}
			if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects after arbitrary ~/.agstow file rejection, got err=%v", statErr)
			}
		})
	})

	t.Run("existing .state.lock containing JSON and lock file rejected", func(t *testing.T) {
		project := filepath.Join(t.TempDir(), "linked-project")
		mkdirTestDir(t, project)

		withWorkingDir(t, project, func() {
			if err := cmdLink([]string{"skills", "local/one"}); err != nil {
				t.Fatalf("initial cmdLink failed: %v", err)
			}
			stateDir, err := projectStateDir(project)
			if err != nil {
				t.Fatalf("projectStateDir failed: %v", err)
			}
			stateLockPath := filepath.Join(stateDir, ".state.lock")
			if err := os.WriteFile(stateLockPath, []byte("{}\n"), 0600); err != nil {
				t.Fatalf("write .state.lock failed: %v", err)
			}

			linkToStateLock := filepath.Join(t.TempDir(), "existing-state-lock.json")
			createTestSymlinkOrSkip(t, stateLockPath, linkToStateLock)

			err = cmdLink([]string{"--config", linkToStateLock, "--target", ".alt", "skills", "local/one"})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected symlink to populated .state.lock to be rejected, got: %v", err)
			}
			if _, statErr := os.Lstat(filepath.Join(project, ".alt")); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects in .alt, got err=%v", statErr)
			}

			targetLock, err := lockPath(".claude")
			if err != nil {
				t.Fatalf("lockPath failed: %v", err)
			}
			err = cmdUnlink([]string{"--config", targetLock, "skills", "one"})
			if err == nil || !strings.Contains(err.Error(), "must not alias") {
				t.Fatalf("expected unlink --config <lock-file> to be rejected, got: %v", err)
			}
			if _, statErr := os.Lstat(filepath.Join(project, ".claude", "skills", "one")); statErr != nil {
				t.Fatalf("expected existing link to remain untouched after rejection, got err=%v", statErr)
			}
		})
	})

	t.Run("external hardlink to another project agstow.json or .global-config.lock rejected with zero side effects", func(t *testing.T) {
		otherProject := filepath.Join(t.TempDir(), "other-project")
		mkdirTestDir(t, otherProject)
		withWorkingDir(t, otherProject, func() {
			if err := cmdLink([]string{"skills", "local/one"}); err != nil {
				t.Fatalf("otherProject cmdLink failed: %v", err)
			}
		})
		otherStateDir, err := projectStateDir(otherProject)
		if err != nil {
			t.Fatalf("projectStateDir(otherProject) failed: %v", err)
		}
		otherProjectConfig := filepath.Join(otherStateDir, configFileName)

		globalLockFile := filepath.Join(home, configDirName, ".global-config.lock")
		if err := os.WriteFile(globalLockFile, []byte("{}\n"), 0600); err != nil {
			t.Fatalf("write .global-config.lock failed: %v", err)
		}

		// Create external hardlinks in a temp dir outside ~/.agstow/ (same volume as home).
		extDir := filepath.Join(home, "external-hardlinks")
		mkdirTestDir(t, extDir)
		hardlinkToOtherCfg := filepath.Join(extDir, "other-cfg-hardlink.json")
		if err := os.Link(otherProjectConfig, hardlinkToOtherCfg); err != nil {
			t.Fatalf("os.Link(otherProjectConfig) failed: %v", err)
		}
		hardlinkToGlobalLock := filepath.Join(extDir, "global-lock-hardlink.json")
		if err := os.Link(globalLockFile, hardlinkToGlobalLock); err != nil {
			t.Fatalf("os.Link(globalLockFile) failed: %v", err)
		}

		project := filepath.Join(t.TempDir(), "clean-project")
		mkdirTestDir(t, project)
		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatalf("projectStateDir(project) failed: %v", err)
		}

		withWorkingDir(t, project, func() {
			for _, tc := range []struct {
				name string
				path string
			}{
				{name: "hardlink to other project agstow.json", path: hardlinkToOtherCfg},
				{name: "hardlink to .global-config.lock", path: hardlinkToGlobalLock},
			} {
				if err := cmdStatus([]string{"--config", tc.path}); err == nil || !strings.Contains(err.Error(), "must not alias") {
					t.Fatalf("%s: expected status --config to reject, got: %v", tc.name, err)
				}
				if err := cmdLink([]string{"--config", tc.path, "--target", ".alt", "skills", "local/one"}); err == nil || !strings.Contains(err.Error(), "must not alias") {
					t.Fatalf("%s: expected link --config to reject, got: %v", tc.name, err)
				}
				if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
					t.Fatalf("%s: expected zero side effects (no project state dir / .state.lock), got err=%v", tc.name, statErr)
				}
				if _, statErr := os.Lstat(filepath.Join(project, ".alt")); !os.IsNotExist(statErr) {
					t.Fatalf("%s: expected zero side effects (no .alt dir), got err=%v", tc.name, statErr)
				}
			}
		})
	})

	t.Run("unreadable managed state subdir fails closed before acquiring .state.lock", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0000 permission test requires non-root Unix")
		}

		otherProject := filepath.Join(t.TempDir(), "other-project-unreadable")
		mkdirTestDir(t, otherProject)
		withWorkingDir(t, otherProject, func() {
			if err := cmdLink([]string{"skills", "local/one"}); err != nil {
				t.Fatalf("otherProject cmdLink failed: %v", err)
			}
		})
		otherStateDir, err := projectStateDir(otherProject)
		if err != nil {
			t.Fatalf("projectStateDir(otherProject) failed: %v", err)
		}
		otherProjectConfig := filepath.Join(otherStateDir, configFileName)

		extDir := filepath.Join(home, "external-hardlinks-unreadable")
		mkdirTestDir(t, extDir)
		hardlinkToOtherCfg := filepath.Join(extDir, "other-unreadable-hardlink.json")
		if err := os.Link(otherProjectConfig, hardlinkToOtherCfg); err != nil {
			t.Fatalf("os.Link(otherProjectConfig) failed: %v", err)
		}

		if err := os.Chmod(otherStateDir, 0000); err != nil {
			t.Fatalf("chmod 0000 otherStateDir failed: %v", err)
		}
		defer func() { _ = os.Chmod(otherStateDir, 0755) }()

		project := filepath.Join(t.TempDir(), "clean-project-unreadable")
		mkdirTestDir(t, project)
		stateDir, err := projectStateDir(project)
		if err != nil {
			t.Fatalf("projectStateDir(project) failed: %v", err)
		}

		withWorkingDir(t, project, func() {
			if err := cmdStatus([]string{"--config", hardlinkToOtherCfg}); err == nil || !strings.Contains(err.Error(), "cannot verify external --config") {
				t.Fatalf("expected status --config to fail closed on unreadable managed subdir, got: %v", err)
			}
			if err := cmdLink([]string{"--config", hardlinkToOtherCfg, "--target", ".alt", "skills", "local/one"}); err == nil || !strings.Contains(err.Error(), "cannot verify external --config") {
				t.Fatalf("expected link --config to fail closed on unreadable managed subdir, got: %v", err)
			}
			if _, statErr := os.Lstat(stateDir); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects (no project state dir / .state.lock), got err=%v", statErr)
			}
			if _, statErr := os.Lstat(filepath.Join(project, ".alt")); !os.IsNotExist(statErr) {
				t.Fatalf("expected zero side effects (no .alt dir), got err=%v", statErr)
			}
		})
	})
}

func TestPrintUsageListsConfigFlagAndQuotesWildcardExample(t *testing.T) {
	out, err := captureStdout(t, func() error {
		printUsage()
		return nil
	})
	if err != nil {
		t.Fatalf("printUsage failed: %v", err)
	}

	for _, want := range []string{
		"agstow apply [--all] [--config <path>]",
		"agstow import [--config <path>]",
		"agstow link [--config <path>]",
		"agstow unlink [--config <path>]",
		"agstow status|list|ls [--config <path>]",
		`--path "skills/*" --sync`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected printUsage output to contain %q, got:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "agstow unimport ") || strings.Contains(line, "agstow sync ") {
			if strings.Contains(line, "--config") {
				t.Fatalf("unexpected --config in usage line: %s", line)
			}
		}
	}
}
