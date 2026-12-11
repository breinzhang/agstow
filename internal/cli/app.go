package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
)

const (
	appName           = "agstow"
	configDirName     = ".agstow"
	configFileName    = "agstow.json"
	projectsDirName   = "projects"
	projectLocksDir   = "locks"
	defaultTargetRoot = ".claude"
)

// Version, Commit, and BuildDate are build-time metadata variables.
// Release builds inject them via:
//
//	-ldflags "-X github.com/breinzhang/agstow/internal/cli.Version=... -X github.com/breinzhang/agstow/internal/cli.Commit=... -X github.com/breinzhang/agstow/internal/cli.BuildDate=..."
var (
	Version   = ""
	Commit    = "none"
	BuildDate = "unknown"
)

// AppContext carries explicit execution context (home directory, project root,
// and output streams) so commands and internal helpers can operate against any
// project directory without mutating the process working directory.
type AppContext struct {
	HomeDir     string
	ProjectRoot string
	Stdout      io.Writer
	Stderr      io.Writer
}

func defaultAppContext() (AppContext, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return AppContext{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return AppContext{}, err
	}
	return AppContext{
		HomeDir:     home,
		ProjectRoot: cwd,
		Stdout:      stdoutWriter,
		Stderr:      os.Stderr,
	}, nil
}

func newAppContextForProject(projectRoot string) (AppContext, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return AppContext{}, err
	}
	absRoot, err := absoluteCleanPath(projectRoot)
	if err != nil {
		return AppContext{}, err
	}
	return AppContext{
		HomeDir:     home,
		ProjectRoot: absRoot,
		Stdout:      stdoutWriter,
		Stderr:      os.Stderr,
	}, nil
}

func (ctx AppContext) normalized() (AppContext, error) {
	if strings.TrimSpace(ctx.HomeDir) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return AppContext{}, err
		}
		ctx.HomeDir = home
	}
	if strings.TrimSpace(ctx.ProjectRoot) == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return AppContext{}, err
		}
		ctx.ProjectRoot = cwd
	} else {
		absRoot, err := absoluteCleanPath(ctx.ProjectRoot)
		if err != nil {
			return AppContext{}, err
		}
		ctx.ProjectRoot = absRoot
	}
	if ctx.Stdout == nil {
		ctx.Stdout = stdoutWriter
	}
	if ctx.Stderr == nil {
		ctx.Stderr = os.Stderr
	}
	return ctx, nil
}

func (ctx AppContext) out() io.Writer {
	if ctx.Stdout != nil {
		return ctx.Stdout
	}
	return stdoutWriter
}

func (ctx AppContext) agstowRootDir() string {
	return filepath.Join(ctx.HomeDir, configDirName)
}

func (ctx AppContext) globalConfigPath() string {
	return filepath.Join(ctx.agstowRootDir(), configFileName)
}

func (ctx AppContext) projectStateDir() (string, error) {
	return projectStateDirForHome(ctx.HomeDir, ctx.ProjectRoot)
}

func (ctx AppContext) projectConfigPath() (string, error) {
	dir, err := ctx.projectStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, configFileName), nil
}

// resolveTargetRoot returns the clean absolute path of targetRoot anchored at
// ctx.ProjectRoot (never os.Getwd). Relative paths are joined with ProjectRoot.
func (ctx AppContext) resolveTargetRoot(targetRoot string) string {
	cleaned := filepath.Clean(targetRoot)
	if filepath.IsAbs(cleaned) {
		return cleaned
	}
	return filepath.Join(ctx.ProjectRoot, cleaned)
}

func (ctx AppContext) resolvePath(p string) string {
	cleaned := filepath.Clean(p)
	if filepath.IsAbs(cleaned) {
		return cleaned
	}
	return filepath.Join(ctx.ProjectRoot, cleaned)
}

func cmdVersion(args []string) error {
	return writeVersion(os.Stdout, args)
}

func writeVersion(w io.Writer, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("usage: %s version", appName)
	}
	if w == nil {
		w = os.Stdout
	}
	version := Version
	if version == "" {
		version = "(devel)"
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
			version = info.Main.Version
		}
	}
	_, err := fmt.Fprintf(w, "%s %s (commit: %s, built: %s)\n", appName, version, Commit, BuildDate)
	return err
}

// stdoutWriter is the single sink for link-operation chatter (LINK/UNLINK/
// SKIP/MISSING lines). It defaults to the process stdout and can be swapped
// (e.g. to io.Discard by `doctor --fix --json`) without ever mutating the
// global os.Stdout, which other code paths and tests may rely on.
var stdoutWriter io.Writer = os.Stdout

func printLine(a ...interface{}) {
	printLineTo(stdoutWriter, a...)
}

func printLineTo(w io.Writer, a ...interface{}) {
	if w == nil {
		w = stdoutWriter
	}
	fmt.Fprintln(w, a...)
}

func Main() {
	// Hidden dynamic-completion helper used by the generated shell scripts:
	// `agstow __complete <groups|repos|kinds>` prints one word per line.
	// It is read-only and silent on failure, so shells never show errors.
	if len(os.Args) >= 3 && os.Args[1] == "__complete" {
		completionCandidates(os.Args[2])
		return
	}
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "init":
		err = cmdInit(os.Args[2:])
	case "apply":
		err = cmdApply(os.Args[2:])
	case "import":
		err = cmdImport(os.Args[2:])
	case "unimport":
		err = cmdUnimport(os.Args[2:])
	case "sync":
		err = cmdSync(os.Args[2:])
	case "link", "add":
		err = cmdLink(os.Args[2:])
	case "unlink", "remove", "rm", "clean":
		err = cmdUnlink(os.Args[2:])
	case "status", "list", "ls":
		err = cmdStatus(os.Args[2:])
	case "catalog", "browse":
		err = cmdCatalog(os.Args[2:])
	case "projects":
		err = cmdProjects(os.Args[2:])
	case "doctor":
		err = cmdDoctor(os.Args[2:])
	case "completion":
		err = cmdCompletion(os.Args[2:])
	case "remote":
		err = cmdRemote(os.Args[2:])
	case "group":
		err = cmdGroup(os.Args[2:])
	case "update":
		err = cmdUpdate(os.Args[2:])
	case "help", "-h", "--help":
		printUsage()
		return
	case "version", "--version", "-v":
		err = cmdVersion(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`%s - stow and link shared AI coding agent assets into project workspaces.

Usage:
  %[1]s init --src <library-src-root> [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--proxy <url>]
  %[1]s apply [--all] [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--force] [--dry-run] [--prune]
  %[1]s import [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--force] [--dry-run] <group>
  %[1]s unimport [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--dry-run] <group>
  %[1]s sync [--dry-run] [--git-exclude|--no-git-exclude] <group>
  %[1]s link [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--force] [--dry-run] <skills|kind|all> [name...]
  %[1]s unlink [--config <path>] [--src <root>] [--target .claude | --agent <name>...] [--git-exclude|--no-git-exclude] [--dry-run] <skills|kind|all> [--all] [name...]
  %[1]s status|list|ls [--config <path>] [--target .claude | --agent <name>...]
  %[1]s catalog|browse [kind] [--query <keyword>] [--json] [--src <root>] [--config <path>]
  %[1]s projects [--json]
  %[1]s projects prune [--dry-run] [--json]
  %[1]s projects forget [<project-path>] [--dry-run] [--json]
  %[1]s doctor [--all-projects] [--fix] [--json] [--git-exclude|--no-git-exclude] [--config <path>]
  %[1]s completion <bash|zsh|fish|powershell>
  %[1]s remote list|ls
  %[1]s remote add <repo-alias> [<git-url>] [--ref <ref>] (--path <path> [--path <path>...] [--name <name>] | --discover) [--sync]
  %[1]s remote remove|rm <repo-alias> [--path <path>]
  %[1]s remote pin <repo-alias> [<commit-or-tag>]
  %[1]s remote unpin <repo-alias> [--ref <ref>]
  %[1]s group list|ls
  %[1]s group show <group>
  %[1]s group add [--kind <kind>] [--no-validate] <group> [selector...]
  %[1]s group remove|rm [--kind <kind>] <group> <selector...>
  %[1]s group delete|del <group>
  %[1]s update remote-skills [repo-alias...]
  %[1]s version | --version | -v

Examples:
  %[1]s init --src "/path/to/agent-assets"
  %[1]s init --src "/path/to/agent-assets" --proxy http://127.0.0.1:8080
  %[1]s remote add acme https://github.com/example/skills.git --path "skills/*" --sync
  %[1]s remote add acme https://github.com/example/skills.git --discover --sync
  %[1]s remote pin acme v1.2.0
  %[1]s update remote-skills [repo-alias...]
  %[1]s group add dev example/refactor third-party/acme/review
  %[1]s group add --kind rules go-style go-style.md
  %[1]s import dev
  %[1]s sync --dry-run dev
  %[1]s unimport dev
  %[1]s link skills example/refactor
  %[1]s link agents reviewer.md
  %[1]s link commands git/commit.md
  %[1]s link rules style-guide.md
  %[1]s unlink skills example
  %[1]s apply --all
  %[1]s apply --config /path/to/agstow.json --prune
  %[1]s link --agent claude,cursor skills example/refactor
  %[1]s link --agent codex rules style-guide.md

Notes:
  - Agent presets map to target roots: claude -> .claude, agents/codex -> .agents,
    cursor -> .cursor, gemini -> .gemini, copilot -> .github/copilot.
  - --agent may repeat or take a comma-separated list; --agent and --target merge and dedupe.
  - Without --target/--agent, apply/status/sync cover every target already configured for the project.
  - The target root defaults to .claude under the current working directory.
  - Project metadata is stored centrally under ~/.agstow/projects/<sha256>/ (schema v2, per-target locks).
  - --git-exclude/--no-git-exclude manage a dedicated block in <git-common-dir>/info/exclude
    (git worktree aware); the global default comes from 'agstow init --git-exclude'.
  - A configured global proxy (http, https, socks5, socks5h) is injected only for remote-skills Git sync.
  - Skills are flattened: skills/example/<skill> or skills/team/frontend/<skill> -> .claude/skills/<skill>.
  - Other kinds are mapped directly: rules/x.md -> .claude/rules/x.md.
  - Existing real files/directories are never overwritten. --force only replaces existing symlinks.
`, appName)
}

type stringSliceFlag struct {
	values []string
}

func (s *stringSliceFlag) String() string {
	return strings.Join(s.values, ",")
}

func (s *stringSliceFlag) Set(value string) error {
	s.values = append(s.values, value)
	return nil
}

// reorderFlags moves flags (and their values) before positional arguments so
// Go's flag.FlagSet accepts flags placed before or after positionals.
func reorderFlags(args []string, valueFlags map[string]bool) ([]string, error) {
	var flags []string
	var positionals []string
	var postDash []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			postDash = append(postDash, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			trimmed := strings.TrimLeft(arg, "-")
			if trimmed == "" {
				positionals = append(positionals, arg)
				continue
			}
			if strings.ContainsRune(trimmed, '=') {
				flags = append(flags, arg)
				continue
			}
			flags = append(flags, arg)
			if valueFlags[trimmed] {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("flag needs an argument: %s", arg)
				}
				next := args[i+1]
				if next == "--" || (strings.HasPrefix(next, "-") && len(next) > 1) {
					return nil, fmt.Errorf("flag needs an argument: %s (got %q; use %s=... for values starting with '-')", arg, next, arg)
				}
				i++
				flags = append(flags, next)
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	allPos := append(positionals, postDash...)
	if len(allPos) > 0 {
		flags = append(flags, "--")
		flags = append(flags, allPos...)
	}
	return flags, nil
}
