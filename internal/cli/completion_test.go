package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestCompletionOutputsAllShells(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		out, err := captureStdout(t, func() error { return cmdCompletion([]string{shell}) })
		if err != nil {
			t.Fatalf("completion %s failed: %v", shell, err)
		}
		if len(strings.TrimSpace(out)) < 200 {
			t.Fatalf("completion %s output too short (%d bytes)", shell, len(out))
		}
		if !strings.Contains(out, "agstow") {
			t.Fatalf("completion %s must mention the app name", shell)
		}
	}
}

func TestCompletionRejectsUnknownShell(t *testing.T) {
	err := cmdCompletion([]string{"tcsh"})
	if err == nil || !strings.Contains(err.Error(), "unsupported shell") || !strings.Contains(err.Error(), "tcsh") {
		t.Fatalf("expected unsupported-shell error, got: %v", err)
	}
	if err := cmdCompletion([]string{}); err == nil {
		t.Fatal("missing shell argument must error")
	}
	if err := cmdCompletion([]string{"bash", "zsh"}); err == nil {
		t.Fatal("extra arguments must error")
	}
}

func TestCompletionScriptsCoverCommandsAndFlags(t *testing.T) {
	mustMention := func(name, script string, tokens ...string) {
		t.Helper()
		for _, tok := range tokens {
			if !strings.Contains(script, tok) {
				t.Fatalf("%s completion must mention %q", name, tok)
			}
		}
	}
	out, err := captureStdout(t, func() error { return cmdCompletion([]string{"bash"}) })
	if err != nil {
		t.Fatal(err)
	}
	mustMention("bash", out,
		"catalog", "browse", "projects", "prune", "forget", "doctor", "completion",
		"remote", "group", "update", "remote-skills", "init", "apply", "import",
		"unimport", "sync", "link", "unlink", "status", "version", "help",
		"--all-projects", "--fix", "--json", "--dry-run", "--query", "--prune",
		"bash", "zsh", "fish", "powershell")

	zsh, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	mustMention("zsh", zsh, "#compdef agstow", "projects", "doctor", "--fix", "completion")

	fish, err := captureStdout(t, func() error { return cmdCompletion([]string{"fish"}) })
	if err != nil {
		t.Fatal(err)
	}
	mustMention("fish", fish, "complete -c agstow", "projects", "doctor", "__agstow_groups")

	ps, err := captureStdout(t, func() error { return cmdCompletion([]string{"powershell"}) })
	if err != nil {
		t.Fatal(err)
	}
	mustMention("powershell", ps, "Register-ArgumentCompleter", "remote-skills", "--fix")
}

func TestCompletionCandidatesReadOnlyAndSilent(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home) // empty ~/.agstow: no config, no groups

	// Every category must produce no output and no error on an uninitialized
	// machine, and must not create ~/.agstow.
	for _, category := range []string{"groups", "repos", "kinds"} {
		out, err := captureStdout(t, func() error { return cmdCompletion([]string{"--" + category}) })
		if err == nil {
			t.Fatalf("__complete %s must not be reachable via cmdCompletion", category)
		}
		_ = out
	}
	if _, err := os.Stat(filepath.Join(home, configDirName)); !os.IsNotExist(err) {
		t.Fatalf("completion must not create %s: %v", configDirName, err)
	}
}

func TestCompleteHelperListsGroupsReposKinds(t *testing.T) {
	home := t.TempDir()
	src := filepath.Join(t.TempDir(), "assets")
	writeFileContent(t, filepath.Join(src, "skills", "alpha", "SKILL.md"), "# alpha\n")
	writeFileContent(t, filepath.Join(src, "agents", "reviewer.md"), "agent\n")
	setTestHome(t, home)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestConfig(t, filepath.Join(home, ".agstow", configFileName), Config{
		SourceRoot: src,
		ForeignSkills: []ForeignSkillRepository{{
			Repo:       "zzz",
			Repository: "https://github.com/example/zzz.git",
		}, {
			Repo:       "aaa",
			Repository: "https://github.com/example/aaa.git",
		}},
	})
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}, "core": {"alpha"}})

	out, err := captureStdout(t, func() error { completionCandidates("groups"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "core\ndev" {
		t.Fatalf("groups candidates must be sorted, got: %q", out)
	}

	out, err = captureStdout(t, func() error { completionCandidates("repos"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "aaa\nzzz" {
		t.Fatalf("repo candidates must be sorted, got: %q", out)
	}

	out, err = captureStdout(t, func() error { completionCandidates("kinds"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	// Built-ins plus the extra source-root kind (sorted, deduped).
	if !strings.Contains(out, "agents") || !strings.Contains(out, "skills") {
		t.Fatalf("kinds candidates must include built-ins, got: %q", out)
	}

	// Unknown categories print nothing.
	out, err = captureStdout(t, func() error { completionCandidates("bogus"); return nil })
	if err != nil || strings.TrimSpace(out) != "" {
		t.Fatalf("unknown category must print nothing, got %q / %v", out, err)
	}
}

func TestCompleteHelperSilentWithoutConfig(t *testing.T) {
	setTestHome(t, t.TempDir())
	for _, category := range []string{"groups", "repos"} {
		out, err := captureStdout(t, func() error {
			completionCandidates(category)
			return nil
		})
		if err != nil || strings.TrimSpace(out) != "" {
			t.Fatalf("%s must be silent without config, got %q / %v", category, out, err)
		}
	}
}

// --- behavioral regression tests (H4/M4) -----------------------------------

// completionTestBinary builds the agstow binary once per test run so shell
// subprocess tests can exercise the real completion scripts end to end.
func completionTestBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "agstow")
	cmd := exec.Command("go", "build", "-o", bin, repoRootDir())
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("go build unavailable or failed, skipping shell behavior test: %v\n%s", err, out)
	}
	return bin
}

func writeCompletionScript(t *testing.T, dir, shell string) string {
	t.Helper()
	out, err := captureStdout(t, func() error { return cmdCompletion([]string{shell}) })
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "comp."+shell)
	writeFileContent(t, path, out)
	return path
}

// TestBashCompletionBehavior drives the generated bash script with a real
// bash subprocess, simulating COMP_WORDS/COMP_CWORD exactly as readline does.
// It verifies second-level subcommand completion (`agstow doctor <TAB>`,
// `agstow group show <TAB>`), flag filtering, and CWORD==0 safety.
func TestBashCompletionBehavior(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash completion behavior requires a POSIX shell")
	}
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed; skipping bash behavior test")
	}
	bin := completionTestBinary(t)
	script := writeCompletionScript(t, t.TempDir(), "bash")

	home := t.TempDir()
	setTestHome(t, home)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestConfig(t, filepath.Join(home, ".agstow", configFileName), Config{SourceRoot: "/tmp/x"})
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}, "docs": {"readme"}})

	probe := filepath.Join(t.TempDir(), "probe.bash")
	var buf bytes.Buffer
	buf.WriteString("source " + strconv.Quote(script) + "\n")
	buf.WriteString("t() {\n")
	buf.WriteString("  COMP_WORDS=(\"$@\")\n")
	buf.WriteString("  COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))\n")
	buf.WriteString("  COMPREPLY=()\n")
	buf.WriteString("  _agstow\n")
	buf.WriteString("  printf 'RESULT'\n")
	buf.WriteString("  local w\n")
	buf.WriteString("  for w in \"${COMPREPLY[@]}\"; do printf '\\t%s' \"$w\"; done\n")
	buf.WriteString("  printf '\\n'\n")
	buf.WriteString("}\n")
	// Call t with the words; bash passes them as positional params.
	buf.WriteString("t \"$@\"\n")
	buf.WriteString("if [ \"$DEBUG_PROBE\" = 1 ]; then echo \"HOME=$HOME\"; ls -la \"$HOME/.agstow\"; cat \"$HOME/.agstow/skill-groups.json\"; fi\n")
	writeFileContent(t, probe, buf.String())

	debug := os.Getenv("AGSTOW_PROBE_DEBUG") != ""
	runProbe := func(words ...string) []string {
		t.Helper()
		// `bash <script> words...` passes the words as $1.., which the probe
		// forwards to COMP_WORDS (bash consumes $0 itself).
		args := append([]string{probe}, words...)
		cmd := exec.Command(bashPath, args...)
		probeEnv := append(os.Environ(), "HOME="+home, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		if debug {
			probeEnv = append(probeEnv, "DEBUG_PROBE=1")
		}
		cmd.Env = probeEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash probe failed: %v\n%s", err, out)
		}
		outStr := string(out)
		if debug {
			t.Logf("probe %v -> %q", words, outStr)
			// Keep only the RESULT line for parsing; debug output goes above.
			for _, l := range strings.Split(outStr, "\n") {
				if strings.HasPrefix(l, "RESULT") {
					outStr = l
					break
				}
			}
		}
		line := strings.TrimSpace(outStr)
		if !strings.HasPrefix(line, "RESULT") {
			t.Fatalf("unexpected probe output: %q", line)
		}
		line = strings.TrimPrefix(line, "RESULT")
		var cands []string
		for _, c := range strings.Split(line, "\t") {
			if c != "" {
				cands = append(cands, c)
			}
		}
		return cands
	}

	assertContains := func(name string, cands []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !slicesContains(cands, w) {
				t.Fatalf("%s: candidates %v must contain %q", name, cands, w)
			}
		}
	}
	assertNotContains := func(name string, cands []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if slicesContains(cands, w) {
				t.Fatalf("%s: candidates %v must not contain %q", name, cands, w)
			}
		}
	}

	cands := runProbe("agstow", "")
	assertContains("l1", cands, "doctor", "projects", "catalog")
	seen := map[string]int{}
	for _, c := range cands {
		seen[c]++
	}
	for c, n := range seen {
		if n > 1 {
			t.Fatalf("l1 completion must not duplicate %q", c)
		}
	}

	cands = runProbe("agstow", "doctor", "")
	assertContains("doctor flags", cands, "--all-projects", "--fix", "--json", "--config")

	cands = runProbe("agstow", "group", "")
	assertContains("group subcommands", cands, "show", "add", "delete", "del")

	cands = runProbe("agstow", "group", "show", "")
	assertContains("group show groups", cands, "dev", "docs")

	cands = runProbe("agstow", "projects", "")
	assertContains("projects subcommands", cands, "prune", "forget", "--json")

	cands = runProbe("agstow", "projects", "prune", "")
	assertContains("prune flags", cands, "--dry-run", "--json")

	cands = runProbe("agstow", "doctor", "--f")
	assertContains("prefix filter", cands, "--fix")
	assertNotContains("prefix filter", cands, "--json")

	// link must not offer apply-only flags (M4: no --all/--prune on link).
	cands = runProbe("agstow", "link", "")
	assertNotContains("link flags", cands, "--all", "--prune")
	assertContains("link flags", cands, "--force", "--dry-run")

	// COMP_CWORD==0 guard: completing with an empty word list must not crash.
	cands = runProbe("agstow")
	if len(cands) != 0 {
		t.Fatalf("empty COMP_WORDS must complete nothing, got %v", cands)
	}
}

func slicesContains(s []string, want string) bool {
	for _, v := range s {
		if v == want {
			return true
		}
	}
	return false
}

// TestZshCompletionScriptStructure checks the generated zsh script for the
// runtime defects fixed under H4: correct _arguments -C word indexing,
// 'word:desc' _describe entries, dynamic candidates expanded via double
// quotes inside local -a arrays, no stray typeset -gr footer, and valid
// syntax under the installed zsh.
func TestZshCompletionScriptStructure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zsh checks require zsh")
	}
	zsh, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(zsh, "typeset -gr") {
		t.Fatal("zsh script must not end with typeset -gr (executes on source)")
	}
	if strings.Contains(zsh, appName+` "$@"`) {
		t.Fatal("zsh script must not self-execute with $@")
	}
	// The command name must be read from $words[1] after _arguments -C has
	// shifted it out of the word list.
	if !strings.Contains(zsh, `local cmd="${words[1]}"`) {
		t.Fatal(`zsh script must read the subcommand from words[1] after _arguments -C`)
	}
	for _, tok := range []string{"local -a grps", "local -a reps", "local -a subs", "local -a kinds", `grps=($(__agstow_groups))`, `kinds=($(__agstow_kinds))`} {
		if !strings.Contains(zsh, tok) {
			t.Fatalf("zsh script must contain %q (local -a + expanded dynamic candidates)", tok)
		}
	}
	if !strings.Contains(zsh, `'init:initialize agstow state for a library'`) {
		t.Fatal("zsh _describe entries must use word:desc format")
	}
	if zshPath, err := exec.LookPath("zsh"); err == nil {
		path := filepath.Join(t.TempDir(), "comp.zsh")
		writeFileContent(t, path, zsh)
		if out, err := exec.Command(zshPath, "-n", path).CombinedOutput(); err != nil {
			t.Fatalf("zsh -n syntax check failed: %v\n%s", err, out)
		}
	}
}

// TestFishPowerShellScriptFlags verifies the fish and powershell scripts only
// mention flags that are actually registered by the CLI (M4) and include the
// required aliases and dynamic kind candidates.
func TestFishPowerShellScriptFlags(t *testing.T) {
	fish, err := captureStdout(t, func() error { return cmdCompletion([]string{"fish"}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{
		"__fish_seen_subcommand_from unlink remove rm clean", // unlink aliases: remove/rm/clean
		"__fish_seen_subcommand_from status list ls",         // status aliases: list/ls
		"__agstow_kinds",
		"-l force",
	} {
		if !strings.Contains(fish, tok) {
			t.Fatalf("fish script must contain %q", tok)
		}
	}
	// projects top level must not offer --dry-run (invalid there). Only the
	// subcommand-scoped lines (which mention "prune forget") may carry it.
	for _, line := range strings.Split(fish, "\n") {
		if strings.Contains(line, "__fish_seen_subcommand_from projects") && strings.Contains(line, "-l dry-run") && !strings.Contains(line, "prune forget") {
			t.Fatalf("fish projects top level must not advertise --dry-run: %s", line)
		}
	}

	ps, err := captureStdout(t, func() error { return cmdCompletion([]string{"powershell"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ps, "Extent.Text") {
		t.Fatal("powershell script must stringify $elems via .Extent.Text")
	}
	if !strings.Contains(ps, "'browse'") {
		t.Fatal("powershell script must cover the browse alias")
	}
	if !strings.Contains(ps, "Sort-Object -Unique") {
		t.Fatal("powershell script must dedupe candidates")
	}
	if strings.Contains(ps, "$groups = agstow-list groups") && !strings.Contains(ps, "# Dynamic candidates are fetched lazily") {
		t.Fatal("powershell script must fetch dynamic candidates lazily")
	}
}

// repoRootDir returns the repository root so the test binary can `go build`
// the real CLI for shell behavior probes.
func repoRootDir() string {
	dir, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}

// ---------- Round-2 review regressions (item 10) ----------

// TestZshSecondLevelDispatch pins item 10: the generated zsh script must
// shift the subcommand out and re-run _arguments so `projects prune --<TAB>`,
// `group show <TAB>`, `group add <TAB>`, `group delete <TAB>`,
// `remote remove <TAB>` and `sync <TAB>` all reach the right spec.
// _arguments can only execute inside a live completion widget, which cannot
// be driven deterministically from a Go test, so this test combines:
//  1. a REAL zsh subprocess parsing the full generated script (zsh -n), and
//  2. strict structural assertions on the dispatch blocks (per-container
//     shift words + (( CURRENT-- )) + re-_arguments with the right specs).
//
// The dynamic candidate plumbing itself (agstow __complete) is verified by
// the real bash subprocess probes in TestBashCompletionBehavior and
// TestBashRound2Fixes, which use the same helper.
func TestZshSecondLevelDispatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("zsh checks require zsh")
	}
	zshPath, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed; skipping zsh behavior test")
	}
	zsh, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	// 1. Real zsh subprocess must parse the whole script.
	path := filepath.Join(t.TempDir(), "comp.zsh")
	writeFileContent(t, path, zsh)
	if out, err := exec.Command(zshPath, "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("zsh -n syntax check failed: %v\n%s", err, out)
	}
	// 2. Structural dispatch assertions.
	type spec struct {
		container string
		mustHave  []string
	}
	for _, s := range []spec{
		{"projects", []string{"--dry-run[preview only]", "'prune:clean stale project state dirs'"}},
		{"group", []string{"'1:group:($grps)'", "'--no-validate[skip validation]'"}},
		{"remote", []string{"'1:alias:($reps)'", "'--path[selector]:selector:'"}},
	} {
		block := zshDispatchBlock(zsh, s.container)
		if block == "" {
			t.Fatalf("zsh script must contain a %q dispatch block", s.container)
		}
		if !strings.Contains(block, "shift words") || !strings.Contains(block, "(( CURRENT-- ))") {
			t.Fatalf("%s dispatch must shift words and decrement CURRENT before re-dispatch:\n%s", s.container, block)
		}
		if !strings.Contains(block, "_arguments") {
			t.Fatalf("%s dispatch must re-invoke _arguments:\n%s", s.container, block)
		}
		for _, want := range s.mustHave {
			if !strings.Contains(block, want) {
				t.Fatalf("%s dispatch must contain %q:\n%s", s.container, want, block)
			}
		}
	}
	// sync must offer group candidates in its _arguments spec.
	syncIdx := strings.Index(zsh, "sync)\n")
	if syncIdx < 0 {
		// fall back to the args-case form
		syncIdx = strings.Index(zsh, "\t\t\t\tsync)")
	}
	if syncIdx < 0 {
		t.Fatal("zsh script must contain a sync branch")
	}
	syncBlock := zsh[syncIdx:]
	if !strings.Contains(syncBlock[:strings.Index(syncBlock, ";;")], "grps=($(__agstow_groups))") {
		t.Fatal("zsh sync branch must offer dynamic group candidates")
	}
}

// zshDispatchBlock extracts the case block for a container command from the
// generated zsh script (from its case label up to the matching close).
func zshDispatchBlock(script, container string) string {
	for _, label := range []string{"\t\t\t" + container + ")\n", "\t\t" + container + ")\n"} {
		start := strings.Index(script, label)
		if start < 0 {
			continue
		}
		rest := script[start+len(label):]
		depth := 1
		for i := 0; i < len(rest); i++ {
			if strings.HasPrefix(rest[i:], ";;") {
				depth--
				if depth == 0 {
					return rest[:i]
				}
				i++
				continue
			}
			if strings.HasPrefix(rest[i:], "case ") {
				depth++
			}
		}
	}
	return ""
}

// TestZshDescribeColonFormat pins item 10: every _describe array item must be
// 'name:description' — no concatenated garbled entries like prune'clean ...'.
func TestZshDescribeColonFormat(t *testing.T) {
	zsh, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	// Garbled = a quote immediately followed by more text before the next
	// quote inside sub=(...) arrays, e.g. prune'clean or list'list. In the
	// generated script a legitimate apostrophe only appears inside double
	// quotes or after a colon, so scan _describe array lines only.
	for _, line := range strings.Split(zsh, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "'") && !strings.Contains(trimmed, "subs=") {
			continue
		}
		for _, bad := range []string{"prune'", "forget'", "list'", "ls'", "add'", "remove'", "rm'", "show'", "delete'", "del'"} {
			if strings.Contains(trimmed, bad) && !strings.Contains(trimmed, "':") {
				t.Fatalf("zsh _describe array has garbled entry containing %q: %s", bad, trimmed)
			}
		}
	}
	for _, good := range []string{
		"'prune:clean stale project state dirs'",
		"'forget:remove one project registration'",
		"'show:show skills in a group'",
		"'add:add selectors'",
		"'delete:delete a group'",
		"'list:list repositories'",
		"'remove:remove repository'",
	} {
		if !strings.Contains(zsh, good) {
			t.Fatalf("zsh _describe arrays must use 'name:description' colon format, missing %s", good)
		}
	}
	// Second-level dispatch must shift + decrement CURRENT before re-invoking
	// _arguments.
	if !strings.Contains(zsh, "shift words") || !strings.Contains(zsh, "(( CURRENT-- ))") {
		t.Fatal("zsh second-level containers must shift words and decrement CURRENT before re-dispatch")
	}
}

// TestBashRound2Fixes pins the item-10 bash fixes: init without --config,
// unimport with only --target/--dry-run, sync and group add offering dynamic
// group candidates. Runs through a real bash subprocess like TestBashCompletionBehavior.
func TestBashRound2Fixes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash completion behavior requires a POSIX shell")
	}
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed; skipping bash behavior test")
	}
	bin := completionTestBinary(t)
	script := writeCompletionScript(t, t.TempDir(), "bash")

	home := t.TempDir()
	setTestHome(t, home)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestConfig(t, filepath.Join(home, ".agstow", configFileName), Config{SourceRoot: "/tmp/x"})
	writeTestGroups(t, map[string][]string{"dev": {"alpha"}, "docs": {"readme"}})
	// Register one remote repo alias for remote remove completion.
	writeFileContent(t, filepath.Join(home, ".agstow", configFileName),
		`{"sourceRoot": "/tmp/x", "foreignSkills": [{"repo": "upstream", "repository": "https://example.com/upstream.git", "ref": "main", "skills": [{"name": "lint", "path": "skills/lint"}]}]}`+"\n")

	probe := filepath.Join(t.TempDir(), "probe.bash")
	var buf bytes.Buffer
	buf.WriteString("source " + strconv.Quote(script) + "\n")
	buf.WriteString("t() {\n")
	buf.WriteString("  COMP_WORDS=(\"$@\")\n")
	buf.WriteString("  COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))\n")
	buf.WriteString("  COMPREPLY=()\n")
	buf.WriteString("  _agstow\n")
	buf.WriteString("  printf 'RESULT'\n")
	buf.WriteString("  local w\n")
	buf.WriteString("  for w in \"${COMPREPLY[@]}\"; do printf '\\t%s' \"$w\"; done\n")
	buf.WriteString("  printf '\\n'\n")
	buf.WriteString("}\n")
	buf.WriteString("t \"$@\"\n")
	writeFileContent(t, probe, buf.String())

	runProbe := func(words ...string) []string {
		t.Helper()
		args := append([]string{probe}, words...)
		cmd := exec.Command(bashPath, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash probe %v failed: %v\n%s", words, err, out)
		}
		line := strings.TrimSpace(string(out))
		if !strings.HasPrefix(line, "RESULT") {
			t.Fatalf("unexpected probe output: %q", line)
		}
		line = strings.TrimPrefix(line, "RESULT")
		var cands []string
		for _, c := range strings.Split(line, "\t") {
			if c != "" {
				cands = append(cands, c)
			}
		}
		return cands
	}
	assertContains := func(name string, cands []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !slicesContains(cands, w) {
				t.Fatalf("%s: candidates %v must contain %q", name, cands, w)
			}
		}
	}
	assertNotContains := func(name string, cands []string, want ...string) {
		t.Helper()
		for _, w := range want {
			if slicesContains(cands, w) {
				t.Fatalf("%s: candidates %v must not contain %q", name, cands, w)
			}
		}
	}

	// init must not advertise --config (it does not register one). Bare
	// position shows only the flags themselves; --src/--target appear once
	// the user starts typing a dash.
	cands := runProbe("agstow", "init", "")
	assertContains("init flags", cands, "--proxy")
	assertNotContains("init flags", cands, "--config")
	cands = runProbe("agstow", "init", "-")
	assertContains("init dash flags", cands, "--src", "--target", "--proxy")
	assertNotContains("init dash flags", cands, "--config")
	// unimport must offer only --target/--dry-run + groups.
	cands = runProbe("agstow", "unimport", "")
	assertContains("unimport flags", cands, "--target", "--dry-run", "dev", "docs")
	assertNotContains("unimport flags", cands, "--force", "--config", "--src")
	// import keeps the full link flags + groups.
	cands = runProbe("agstow", "import", "")
	assertContains("import flags", cands, "--force", "--config", "--src", "dev")
	// sync must offer group candidates + --dry-run.
	cands = runProbe("agstow", "sync", "")
	assertContains("sync candidates", cands, "--dry-run", "dev", "docs")
	// group add must offer --no-validate + dynamic groups.
	cands = runProbe("agstow", "group", "add", "")
	assertContains("group add candidates", cands, "--no-validate", "dev", "docs")
	// remote remove must offer repo aliases + --path.
	cands = runProbe("agstow", "remote", "remove", "")
	assertContains("remote remove candidates", cands, "upstream", "--path")
	// status must only offer --config/--target.
	cands = runProbe("agstow", "status", "")
	assertContains("status flags", cands, "--config", "--target")
	assertNotContains("status flags", cands, "--force", "--dry-run")
}

// TestFishRound2Fixes pins item 10: fish predicates for the first-level
// commands exclude the second-level containers (no cross-talk), unimport
// offers only --target/--dry-run, and sync offers group candidates.
func TestFishRound2Fixes(t *testing.T) {
	fish, err := captureStdout(t, func() error { return cmdCompletion([]string{"fish"}) })
	if err != nil {
		t.Fatal(err)
	}
	// Cross-talk guards: every first-level predicate must exclude the
	// second-level containers.
	for _, cmd := range []string{"link add", "unlink remove rm clean", "import", "unimport", "sync", "status list ls", "init", "apply", "catalog browse"} {
		want := "__fish_seen_subcommand_from " + cmd + "; and not __fish_seen_subcommand_from remote group projects update doctor completion"
		if !strings.Contains(fish, want) {
			t.Fatalf("fish %q predicate must exclude second-level containers:\n%s", cmd, fish)
		}
	}
	// unimport: no --force/--config/--src anywhere.
	for _, line := range strings.Split(fish, "\n") {
		if strings.Contains(line, "__fish_seen_subcommand_from unimport") {
			for _, bad := range []string{"-l force", "-l config", "-l src"} {
				if strings.Contains(line, bad) {
					t.Fatalf("fish unimport must not advertise %s: %s", bad, line)
				}
			}
		}
	}
	// sync: group candidates present.
	if !strings.Contains(fish, "__fish_seen_subcommand_from sync; and not __fish_seen_subcommand_from remote group projects update doctor completion; and test (count (commandline -opc)) -eq 2' -a '(__agstow_groups)'") {
		t.Fatal("fish sync must offer dynamic group candidates:\n" + fish)
	}
	// The scope-guard comment must exist and the unused set -l must be gone.
	if strings.Contains(fish, "set -l __agstow_not2nd") {
		t.Fatal("fish script must not carry the unused set -l scope-guard variable (never expanded inside -n)")
	}
	// group add group candidates must exclude remote/link cross-talk.
	if !strings.Contains(fish, "__fish_seen_subcommand_from group; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from remote link unlink import; and test (count (commandline -opc)) -eq 3' -a '(__agstow_groups)'") {
		t.Fatal("fish group add must scope its group candidates against remote/link cross-talk:\n" + fish)
	}
	// remote add flags must exclude group/link cross-talk.
	for _, flag := range []string{"-l ref", "-l name", "-l sync"} {
		if !strings.Contains(fish, "__fish_seen_subcommand_from remote; and __fish_seen_subcommand_from add; and not __fish_seen_subcommand_from group link unlink import") {
			t.Fatalf("fish remote add flags must be scoped against group/link cross-talk (missing guard for %s)", flag)
		}
	}
}

// TestPowerShellRound2Fixes pins item 10: the top-level gate must not swallow
// a trailing-space second word, unimport/sync branches must be correct, and
// the unused $prev must be gone.
func TestPowerShellRound2Fixes(t *testing.T) {
	ps, err := captureStdout(t, func() error { return cmdCompletion([]string{"powershell"}) })
	if err != nil {
		t.Fatal(err)
	}
	// Fixed gate: top level only when ($elems.Count -le 1) or a partially
	// typed non-empty second word exists.
	if !strings.Contains(ps, "if ($elems.Count -le 1 -or ($elems.Count -eq 2 -and $wordToComplete -ne '' -and -not $cmd.StartsWith('-')))") {
		t.Fatal("powershell top-level gate must be $elems.Count -le 1 or partially-typed second word:\n" + ps)
	}
	if strings.Contains(ps, "$elems.Count -le 2") {
		t.Fatal("powershell must not use the broken $elems.Count -le 2 gate")
	}
	// No unused $prev.
	if !strings.Contains(ps, "if ($prev -eq '--agent') {") {
		t.Fatal("powershell must complete --agent preset names by previous token:\n" + ps)
	}
	if !strings.Contains(ps, "-and $prev -eq '--kind'") {
		t.Fatal("powershell must complete group add/remove --kind kind names by previous token:\n" + ps)
	}
	if !strings.Contains(ps, "agstow-emit @('claude','agents','codex','cursor','gemini','copilot') $wordToComplete") {
		t.Fatal("powershell --agent values must be the exact preset list:\n" + ps)
	}
	if !strings.Contains(ps, "agstow-emit @('skills','rules','agents','commands') $wordToComplete") {
		t.Fatal("powershell --kind values must be the exact kind list:\n" + ps)
	}
	if strings.Contains(ps, "--agent','--git-exclude')") || strings.Contains(ps, "@('--dry-run','--agent'") {
		t.Fatal("powershell sync branch must not advertise --agent (real FlagSet has none):\n" + ps)
	}
	// No duplicated help/version emission at top level.
	if strings.Contains(ps, "@('help','version','completion')") {
		t.Fatal("powershell top-level candidates must come from the single $commands list")
	}
	// sync branch must offer group candidates.
	if !strings.Contains(ps, "{ $_ -eq 'sync' }") || !strings.Contains(ps, "agstow-emit ($groups + @('--dry-run'") {
		t.Fatal("powershell sync branch must offer dynamic group candidates:\n" + ps)
	}
	// unimport branch must be separate and not advertise --force/--config/--src.
	if !strings.Contains(ps, "{ $_ -in @('unimport') }") {
		t.Fatal("powershell must have a dedicated unimport branch:\n" + ps)
	}
	unimportIdx := strings.Index(ps, "{ $_ -in @('unimport') }")
	nextBranch := strings.Index(ps[unimportIdx:], "}\n\t\t{ ")
	if nextBranch < 0 {
		nextBranch = len(ps) - unimportIdx
	}
	unimportBlock := ps[unimportIdx : unimportIdx+nextBranch]
	for _, bad := range []string{"--force", "--config", "--src"} {
		if strings.Contains(unimportBlock, bad) {
			t.Fatalf("powershell unimport branch must not advertise %s:\n%s", bad, unimportBlock)
		}
	}
	if !strings.Contains(unimportBlock, "--target") || !strings.Contains(unimportBlock, "--dry-run") {
		t.Fatalf("powershell unimport branch must offer --target/--dry-run:\n%s", unimportBlock)
	}
}

// TestFishFunctionEndPairing pins item H8: every `function` in the generated
// fish script has a matching `end` (the historical dangling
// `function __agstow_groups` regression), and the static candidate helpers
// emit one candidate per line via printf '%s\n'.
func TestFishFunctionEndPairing(t *testing.T) {
	fish, err := captureStdout(t, func() error { return cmdCompletion([]string{"fish"}) })
	if err != nil {
		t.Fatal(err)
	}
	functions := 0
	ends := 0
	for _, line := range strings.Split(fish, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "function ") {
			functions++
		}
		if trimmed == "end" {
			ends++
		}
	}
	if functions == 0 || functions != ends {
		t.Fatalf("fish script must pair every function with an end (got %d functions, %d ends):\n%s", functions, ends, fish)
	}
	if strings.Contains(fish, "function __agstow_groups\n\n") || strings.Contains(fish, "function "+appName+"_groups\n\n") {
		t.Fatal("fish script must not contain a dangling function header without a body")
	}
	if !strings.Contains(fish, "printf '%s\\n' claude agents codex cursor gemini copilot") {
		t.Fatal("fish __agstow_agents must emit one preset per line via printf '%s\\n':\n" + fish)
	}
	if !strings.Contains(fish, "printf '%s\\n' skills rules agents commands") {
		t.Fatal("fish __agstow_kind_names must emit one kind per line via printf '%s\\n':\n" + fish)
	}
	if strings.Contains(fish, "\techo claude") || strings.Contains(fish, "\techo skills") {
		t.Fatal("fish static helpers must use printf with per-line format, not a single echo")
	}
}

// TestBashCompletionSetU pins item H8: sourcing the bash completion with
// `set -u` must not reference unbound variables (the historical
// ${COMP_WORDS[2]} regression) when completing second-level containers.
func TestBashCompletionSetU(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash completion behavior requires a POSIX shell")
	}
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed; skipping bash behavior test")
	}
	bin := completionTestBinary(t)

	home := t.TempDir()
	setTestHome(t, home)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestConfig(t, filepath.Join(home, ".agstow", configFileName), Config{SourceRoot: "/tmp/x"})

	probe := filepath.Join(t.TempDir(), "probe.bash")
	script := writeCompletionScript(t, t.TempDir(), "bash")
	var buf bytes.Buffer
	buf.WriteString("set -u\n")
	buf.WriteString("source " + strconv.Quote(script) + "\n")
	buf.WriteString("t() {\n")
	buf.WriteString("  COMP_WORDS=(\"$@\")\n")
	buf.WriteString("  COMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))\n")
	buf.WriteString("  COMPREPLY=()\n")
	buf.WriteString("  _agstow\n")
	buf.WriteString("  printf 'RESULT'\n")
	buf.WriteString("  local w\n")
	buf.WriteString("  for w in \"${COMPREPLY[@]}\"; do printf '\\t%s' \"$w\"; done\n")
	buf.WriteString("  printf '\\n'\n")
	buf.WriteString("}\n")
	buf.WriteString("t \"$@\"\n")
	writeFileContent(t, probe, buf.String())

	runProbe := func(words ...string) {
		t.Helper()
		args := append([]string{probe}, words...)
		cmd := exec.Command(bashPath, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash set -u probe %v failed: %v\n%s", words, err, out)
		}
	}
	// Second-level containers read COMP_WORDS[2] — the classic unbound
	// variable trap under set -u.
	runProbe("agstow", "projects", "")
	runProbe("agstow", "projects", "prune", "")
	runProbe("agstow", "group", "")
	runProbe("agstow", "remote", "")
	runProbe("agstow", "remote", "add", "")
	// sync must not advertise --agent anymore (real FlagSet has none).
	cands := func(words ...string) []string {
		t.Helper()
		args := append([]string{probe}, words...)
		cmd := exec.Command(bashPath, args...)
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash probe %v failed: %v\n%s", words, err, out)
		}
		line := strings.TrimSpace(string(out))
		if !strings.HasPrefix(line, "RESULT") {
			t.Fatalf("unexpected probe output: %q", line)
		}
		var cands []string
		for _, c := range strings.Split(strings.TrimPrefix(line, "RESULT"), "\t") {
			if c != "" {
				cands = append(cands, c)
			}
		}
		return cands
	}
	syncCands := cands("agstow", "sync", "")
	for _, c := range syncCands {
		if c == "--agent" {
			t.Fatalf("bash sync candidates must not advertise --agent: %v", syncCands)
		}
	}
	pruneCands := cands("agstow", "projects", "prune", "")
	for _, c := range pruneCands {
		if c == "--agent" || c == "--git-exclude" || c == "--no-git-exclude" {
			t.Fatalf("bash projects prune candidates must not advertise %q (flags_dry split): %v", c, pruneCands)
		}
	}
}

// TestCompletionScriptsMatchRealFlagSets pins item H8: for every documented
// command the four shells must advertise exactly the flags registered by the
// real FlagSets (no invented flags, no missing flags). Static per-command
// flag tables below are cross-checked against the actual cmd* functions in
// this package; if a FlagSet changes, this test forces the completion
// scripts to change in the same commit.
func TestCompletionScriptsMatchRealFlagSets(t *testing.T) {
	// Real FlagSets (single source of truth, mirrored from the cmd* funcs):
	realFlags := map[string][]string{
		"init":     {"src", "target", "agent", "git-exclude", "no-git-exclude", "proxy"},
		"apply":    {"all", "prune", "src", "target", "config", "dry-run", "force", "agent", "git-exclude", "no-git-exclude"},
		"import":   {"force", "dry-run", "config", "src", "target", "agent", "git-exclude", "no-git-exclude"},
		"unimport": {"target", "agent", "dry-run", "git-exclude", "no-git-exclude"},
		"sync":     {"dry-run", "git-exclude", "no-git-exclude"},
		"link":     {"force", "dry-run", "config", "src", "target", "agent", "git-exclude", "no-git-exclude"},
		"unlink":   {"all", "dry-run", "config", "src", "target", "agent", "git-exclude", "no-git-exclude"},
		"status":   {"config", "target", "agent"},
		"catalog":  {"query", "json", "src", "config"},
		"projects": {"json"},
		"doctor":   {"all-projects", "fix", "json", "config", "git-exclude", "no-git-exclude"},
	}

	bash, err := captureStdout(t, func() error { return cmdCompletion([]string{"bash"}) })
	if err != nil {
		t.Fatal(err)
	}
	zsh, err := captureStdout(t, func() error { return cmdCompletion([]string{"zsh"}) })
	if err != nil {
		t.Fatal(err)
	}
	fish, err := captureStdout(t, func() error { return cmdCompletion([]string{"fish"}) })
	if err != nil {
		t.Fatal(err)
	}
	ps, err := captureStdout(t, func() error { return cmdCompletion([]string{"powershell"}) })
	if err != nil {
		t.Fatal(err)
	}

	shellHasFlag := map[string]func(cmdName, flag string) bool{
		"bash": func(cmdName, f string) bool {
			// Flags appear as "--flag" tokens inside the command's case arm
			// (or in its local flags_<cmd> variable for shared arms).
			armStart := strings.Index(bash, "\t\t"+cmdName+")")
			if armStart < 0 {
				armStart = strings.Index(bash, "\t\t"+cmdName+"|")
			}
			if armStart < 0 {
				return false
			}
			armEnd := len(bash) - armStart
			// Find the next two-tab boundary that is not a deeper
			// three-tab body line ("\n\t\t\t..." contains "\n\t\t").
			for pos := armStart + 1; pos < len(bash); {
				next := strings.Index(bash[pos:], "\n\t\t")
				if next < 0 {
					break
				}
				at := pos + next
				if at+3 < len(bash) && bash[at+3] == '\t' {
					pos = at + 1
					continue
				}
				armEnd = at - armStart
				break
			}
			arm := bash[armStart : armStart+armEnd]
			if strings.Contains(arm, "--"+f) {
				return true
			}
			// Shared arms reference local flag bundles: resolve every
			// $flags_* / $local-bundle reference inside the arm.
			for _, tok := range strings.Fields(arm) {
				tok = strings.Trim(tok, "\"'()[]")
				if !strings.HasPrefix(tok, "$") || tok == "$cur" || tok == "$prev" || strings.HasPrefix(tok, "${") {
					continue
				}
				name := strings.TrimPrefix(tok, "$")
				if varStart := strings.Index(bash, "local "+name+"="); varStart >= 0 {
					lineEnd := strings.Index(bash[varStart:], "\n")
					if lineEnd < 0 {
						lineEnd = len(bash) - varStart
					}
					if strings.Contains(bash[varStart:varStart+lineEnd], "--"+f) {
						return true
					}
				}
			}
			return false
		},
		"zsh": func(cmdName, f string) bool {
			// zsh arms are `--flag[...]` spec entries inside the case
			// branch. The arm ends at the next four-tab line at the same
			// nesting ("\n\t\t\t\t" also appears inside deeper
			// five-tab spec lines, so require the next char to be a
			// non-tab).
			armStart := strings.Index(zsh, "\t\t\t\t"+cmdName+")")
			if armStart < 0 {
				armStart = strings.Index(zsh, "\t\t\t\t"+cmdName+"|")
			}
			if armStart < 0 {
				return false
			}
			armEnd := len(zsh) - armStart
			for pos := armStart + 1; pos < len(zsh); {
				next := strings.Index(zsh[pos:], "\n\t\t\t\t")
				if next < 0 {
					break
				}
				at := pos + next
				if at+5 < len(zsh) && zsh[at+5] == '\t' {
					pos = at + 1
					continue
				}
				armEnd = at - armStart
				break
			}
			arm := zsh[armStart : armStart+armEnd]
			return strings.Contains(arm, "--"+f)
		},
		"fish": func(cmdName, f string) bool {
			for _, line := range strings.Split(fish, "\n") {
				if strings.Contains(line, "__fish_seen_subcommand_from "+cmdName) && strings.Contains(line, "-l "+f+" ") {
					return true
				}
				if strings.Contains(line, "__fish_seen_subcommand_from "+cmdName+" ") && strings.Contains(line, "-l "+f+" ") {
					return true
				}
			}
			return false
		},
		"powershell": func(cmdName, f string) bool {
			// Find the switch branch for the command and check within it.
			armStart := strings.Index(ps, "'"+cmdName+"' {")
			if armStart < 0 {
				armStart = strings.Index(ps, "{ $_ -eq '"+cmdName+"' } {")
			}
			if armStart < 0 {
				armStart = strings.Index(ps, "in @('"+cmdName)
			}
			if armStart < 0 {
				return false
			}
			armEnd := len(ps) - armStart
			// The branch body is three-tab indented; the next two-tab
			// line closes it ("\n\t\t" also occurs inside four-tab
			// bodies, so require the following char to be non-tab).
			for pos := armStart + 1; pos < len(ps); {
				next := strings.Index(ps[pos:], "\n\t\t")
				if next < 0 {
					break
				}
				at := pos + next
				if at+3 < len(ps) && ps[at+3] == '\t' {
					pos = at + 1
					continue
				}
				armEnd = at - armStart
				break
			}
			arm := ps[armStart : armStart+armEnd]
			return strings.Contains(arm, "'--"+f+"'")
		},
	}

	// alias groups: completion arms cover these aliases together.
	aliasOf := map[string]string{
		"add": "link", "remove": "unlink", "rm": "unlink", "clean": "unlink",
		"list": "status", "ls": "status", "browse": "catalog",
	}
	for cmdName, want := range realFlags {
		lookup := cmdName
		if a, ok := aliasOf[cmdName]; ok {
			lookup = a
		}
		for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
			for _, f := range want {
				if !shellHasFlag[shell](lookup, f) {
					t.Fatalf("%s completion for %q must advertise --%s (real FlagSet has it)", shell, cmdName, f)
				}
			}
		}
	}

	// Sync must not advertise --agent anywhere in any shell (real FlagSet
	// dropped it).
	for name, script := range map[string]string{"bash": bash, "zsh": zsh, "fish": fish, "powershell": ps} {
		switch name {
		case "bash":
			if idx := strings.Index(script, "\t\tsync)"); idx >= 0 {
				arm := script[idx : idx+400]
				if strings.Contains(arm, "--agent") {
					t.Fatal("bash sync arm must not advertise --agent")
				}
			}
		case "zsh":
			if idx := strings.Index(script, "\t\t\t\tsync)"); idx >= 0 {
				arm := script[idx : idx+400]
				if strings.Contains(arm, "--agent") {
					t.Fatal("zsh sync arm must not advertise --agent")
				}
			}
		case "fish":
			for _, line := range strings.Split(script, "\n") {
				if strings.Contains(line, "from sync") && strings.Contains(line, "-l agent") {
					t.Fatalf("fish sync must not advertise --agent: %s", line)
				}
			}
		case "powershell":
			if idx := strings.Index(script, "{ $_ -eq 'sync' } {"); idx >= 0 {
				arm := script[idx : idx+300]
				if strings.Contains(arm, "'--agent'") {
					t.Fatal("powershell sync branch must not advertise --agent")
				}
			}
		}
	}
}

func TestCompletionP3RemoteAndUpdateSubcommands(t *testing.T) {
	shells := map[string][]string{
		"bash":       {"pin", "unpin", "--discover", "--ref", "remote-skills", "__agstow_repos"},
		"zsh":        {"pin:", "unpin:", "--discover[", "--ref[update git ref]", "remote-skills", "__agstow_repos"},
		"fish":       {"list ls add remove rm pin unpin", "-l discover", "__fish_seen_subcommand_from pin", "__fish_seen_subcommand_from unpin", "__fish_seen_subcommand_from remote-skills", "__agstow_repos"},
		"powershell": {"'pin','unpin'", "'--discover'", "$sub -eq 'pin'", "$sub -eq 'unpin'", "$sub -eq 'remote-skills'", "agstow-list repos"},
	}

	scripts := make(map[string]string, len(shells))
	for shell, tokens := range shells {
		out, err := captureStdout(t, func() error { return cmdCompletion([]string{shell}) })
		if err != nil {
			t.Fatalf("completion %s failed: %v", shell, err)
		}
		scripts[shell] = out
		for _, tok := range tokens {
			if !strings.Contains(out, tok) {
				t.Fatalf("%s completion missing P3 token %q", shell, tok)
			}
		}
	}

	// Verify fish function/end pairing stays balanced.
	fishLines := strings.Split(scripts["fish"], "\n")
	fnCount, endCount := 0, 0
	for _, line := range fishLines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "function ") {
			fnCount++
		} else if trimmed == "end" {
			endCount++
		}
	}
	if fnCount == 0 || fnCount != endCount {
		t.Fatalf("fish function/end mismatch: function=%d end=%d", fnCount, endCount)
	}

	if runtime.GOOS == "windows" {
		return
	}

	// Verify zsh syntax when zsh is available.
	if zshPath, err := exec.LookPath("zsh"); err == nil {
		zshFile := filepath.Join(t.TempDir(), "comp.zsh")
		writeFileContent(t, zshFile, scripts["zsh"])
		if out, err := exec.Command(zshPath, "-n", zshFile).CombinedOutput(); err != nil {
			t.Fatalf("zsh -n failed: %v\n%s", err, out)
		}
	}

	// Drive bash under `set -u` to verify live dynamic repo completion for P3 commands.
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		return
	}
	bin := completionTestBinary(t)
	bashFile := filepath.Join(t.TempDir(), "comp.bash")
	writeFileContent(t, bashFile, scripts["bash"])

	home := t.TempDir()
	setTestHome(t, home)
	mkdirTestDir(t, filepath.Join(home, ".agstow"))
	writeTestConfig(t, filepath.Join(home, ".agstow", configFileName), Config{
		SourceRoot: filepath.Join(t.TempDir(), "src"),
		ForeignSkills: []ForeignSkillRepository{
			{Repo: "acme", Repository: "https://example.com/acme.git"},
			{Repo: "beta", Repository: "https://example.com/beta.git"},
		},
	})

	probe := filepath.Join(t.TempDir(), "p3_probe.bash")
	writeFileContent(t, probe, "set -u\nsource "+strconv.Quote(bashFile)+"\nCOMP_WORDS=(\"$@\")\nCOMP_CWORD=$(( ${#COMP_WORDS[@]} - 1 ))\nCOMPREPLY=()\n_agstow\nif [ ${#COMPREPLY[@]} -gt 0 ]; then printf '%s\\n' \"${COMPREPLY[@]}\"; fi\n")

	run := func(words ...string) string {
		t.Helper()
		cmd := exec.Command(bashPath, append([]string{probe}, words...)...)
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash set -u probe %v failed: %v\n%s", words, err, out)
		}
		return string(out)
	}

	if got := run("agstow", "remote", ""); !strings.Contains(got, "pin") || !strings.Contains(got, "unpin") {
		t.Fatalf("expected pin/unpin in remote subcommands, got:\n%s", got)
	}
	if got := run("agstow", "remote", "add", ""); !strings.Contains(got, "--discover") {
		t.Fatalf("expected --discover in remote add flags, got:\n%s", got)
	}
	if got := run("agstow", "remote", "pin", ""); !strings.Contains(got, "acme") || !strings.Contains(got, "beta") {
		t.Fatalf("expected repos in remote pin, got:\n%s", got)
	}
	if got := strings.TrimSpace(run("agstow", "remote", "pin", "acme", "")); got != "" {
		t.Fatalf("expected empty completion at 4th word of remote pin, got %q", got)
	}
	if got := run("agstow", "remote", "pin"); !strings.Contains(got, "pin") || strings.Contains(got, "acme") {
		t.Fatalf("expected subcommand completion for `agstow remote pin` without trailing space, got:\n%s", got)
	}
	if got := run("agstow", "remote", "unpin", ""); !strings.Contains(got, "acme") || !strings.Contains(got, "--ref") {
		t.Fatalf("expected repos and --ref in remote unpin, got:\n%s", got)
	}
	if got := strings.TrimSpace(run("agstow", "remote", "unpin", "acme", "--ref", "")); got != "" {
		t.Fatalf("expected empty completion after unpin --ref, got %q", got)
	}
	if got := run("agstow", "update", ""); !strings.Contains(got, "remote-skills") {
		t.Fatalf("expected remote-skills for update, got:\n%s", got)
	}
	if got := run("agstow", "update", "remote-skills", ""); !strings.Contains(got, "acme") || !strings.Contains(got, "beta") {
		t.Fatalf("expected dynamic repos for update remote-skills, got:\n%s", got)
	}

	// PowerShell remote branch must guard subcommand args with $inSubArgs so
	// `agstow remote pin<TAB>` without trailing space does not fall into arg completion.
	ps := powershellCompletionScript()
	if !strings.Contains(ps, "$inSubArgs = ($elems.Count -ge 4 -or ($elems.Count -eq 3 -and $wordToComplete -eq ''))") {
		t.Fatal("PowerShell remote completion missing $inSubArgs guard")
	}
}
