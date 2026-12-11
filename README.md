<div align="center">
  <img src="assets/logo.svg" alt="agstow logo" width="96" height="96" />
  <h1>agstow</h1>
  <p><strong>Stow and link shared AI coding agent assets (skills, agents, commands) cleanly into project workspaces.</strong></p>
  <p>
    <strong>English</strong> | <a href="README.zh-CN.md">简体中文</a>
  </p>
  <p>
    <a href="https://github.com/breinzhang/agstow/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/breinzhang/agstow/ci.yml?branch=main&label=CI" alt="CI" /></a>
    <img src="https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.22+" />
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-blue.svg" alt="Apache-2.0 License" /></a>
    <img src="https://img.shields.io/badge/Platform-macOS%20%7C%20Linux%20%7C%20Windows-lightgrey" alt="macOS | Linux | Windows" />
  </p>
</div>

---

`agstow` is a single-binary, zero-dependency Go CLI inspired by GNU Stow for managing reusable AI coding assistant assets—such as **skills**, **agents**, and **commands**—across multiple repositories without copying files or polluting project directories with tool metadata.

## Features

- **Zero external dependencies**: Built strictly with the Go 1.22+ standard library.
- **Clean project repositories**: All per-project configuration and per-target lock files live under `~/.agstow/projects/<project-sha256>/`, never cluttering your Git repos.
- **Multi-kind asset linking**: Link `skills`, `agents`, `commands`, or any custom top-level kind directory into `.claude` (default), any `--target` directory (e.g., `.agents`), or several **agent targets at once** via `--agent claude,agents`, with isolated lock tracking per target root and per-target declarations in project state v2.
- **Remote Git skills**: Pull curated skills from third-party Git repositories via shallow `git clone --depth 1` (requires `git` on `PATH`) into `~/.agstow/skills/third-party/<repo>/`, auto-discover `SKILL.md` directories with `remote add --discover`, pin/unpin exact commits or tags with `remote pin`/`unpin`, and selectively sync one or more repos with `update remote-skills [repo...]` plus readable diff summaries and affected-group sync hints.
- **Functional skill groups → asset bundles**: Organize skills plus rules, agents, and commands into reusable groups (`~/.agstow/skill-groups.json`), subscribe projects with `agstow import`, unsubscribe cleanly with `agstow unimport`, and propagate updates across all subscribed projects (and every configured target) with `agstow sync`.
- **Optional `.git/info/exclude` hosting**: With `gitExclude` enabled, agstow keeps managed links hidden from `git status` by atomically maintaining a marker block in the repository's `info/exclude` — including shared common dirs across `git worktree`s — while leaving all other ignore rules untouched.
- **Asset catalog**: `agstow catalog` (alias `browse`) gives a read-only inventory of every mountable asset across the source library, synced third-party skills, and pending remote repositories, with fuzzy search and JSON output.
- **Global project view & cleanup**: `agstow projects` lists every registered project with health summary; `projects prune` and `projects forget` clean stale central state without ever touching project files.
- **One-shot diagnostics**: `agstow doctor` checks global config, remote cache consistency, project link health, and orphaned state, and can apply safe non-destructive fixes with `--fix` (user-modified targets are always left untouched).
- **Shell completion**: `agstow completion <bash|zsh|fish|powershell>` emits ready-to-source completion scripts with dynamic group/repo/kind suggestions.
- **Safe, preflight-checked operations**: Preflight validation protects unmanaged files, symlink ancestors, and group-owned skills before mutating disk state, with atomic single-file state replacement, exclusive file locks, and rollback on state write failures; `unlink` stays in sync with managed project config to prevent drift.
- **Scoped proxy support**: Supports `http`, `https`, `socks5`, and `socks5h` proxies configured globally and passed strictly to `git` subprocesses during remote skill sync.
- **Cross-platform**: Works on macOS, Linux, and Windows (native NTFS directory junctions for directories and hard links for files on Windows, with symbolic link fallback).

## Source Layout

Organize your shared local asset library (`--src`) by top-level asset kind:

```text
my-agent-library/
├── skills/
│   ├── custom/
│   │   ├── code-review/
│   │   │   └── SKILL.md
│   │   └── release-notes/
│   │       └── SKILL.md
│   └── workflow/
│       └── refactor/
│           └── SKILL.md
├── agents/
│   └── reviewer.md
└── commands/
    └── audit.md
```

- **Skills** can be directories containing `SKILL.md`, leaf skill directories, or single skill files, organized directly under `skills/` or under arbitrary nested category directories (e.g., `skills/<category>/<skill-name>/SKILL.md` or `skills/team/frontend/<skill-name>/SKILL.md`), or synced remotely under `~/.agstow/skills/third-party/<repo>/<skill-name>/SKILL.md`.
- **Generic kinds** (`agents`, `commands`, `rules`, or any other top-level folder inside `--src`) contain files or subdirectories linked into `<target>/<kind>/`.

## Install

### Prebuilt Binaries (GitHub Releases)

Download the prebuilt archive (`tar.gz` on macOS/Linux, `zip` on Windows) for `amd64` or `arm64` from [GitHub Releases](https://github.com/breinzhang/agstow/releases), verify against `checksums.txt`, and place `agstow` on your `PATH`.

### Homebrew (macOS / Linux)

```sh
brew install breinzhang/tap/agstow
```

### Scoop (Windows)

```powershell
scoop bucket add breinzhang https://github.com/breinzhang/scoop-bucket
scoop install agstow
```

### Using `go install` (Go 1.22+)

```sh
go install github.com/breinzhang/agstow@latest
```

### Build from Source

```sh
git clone https://github.com/breinzhang/agstow.git
cd agstow
go build -o agstow .
```

You can also inject build metadata at link time (used by GoReleaser for release builds):

```sh
go build -ldflags "-X github.com/breinzhang/agstow/internal/cli.Version=v1.0.0 -X github.com/breinzhang/agstow/internal/cli.Commit=$(git rev-parse --short HEAD) -X github.com/breinzhang/agstow/internal/cli.BuildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o agstow .
agstow version
# agstow v1.0.0 (commit: <sha>, built: <utc-timestamp>)
```

Place the compiled `agstow` binary somewhere on your `PATH`.

## Quick Start

1. **Initialize global configuration** pointing to your shared library:

   ```sh
   agstow init --src /path/to/my-agent-library
   ```

   This creates `~/.agstow/agstow.json` (with `"foreignSkills": []`) and an empty `~/.agstow/skill-groups.json` (`{"groups": {}}`). Optional flags: `--agent claude,codex` (persist `defaultTargets`), `--target <dir>` (legacy single default), and `--git-exclude` / `--no-git-exclude` (global default for managed `info/exclude` hosting). Repeated `init` preserves existing `foreignSkills`, `proxy`, `defaultTargets`/`targetRoot`, `gitExclude`, and group data.

2. **Link selected assets into a project** (optionally into several agent targets):

   ```sh
   cd /path/to/your-project
   agstow link skills custom/code-review
   agstow link agents reviewer.md
   agstow link --agent claude,agents skills custom/release-notes
   ```

3. **Check managed link status**:

   ```sh
   agstow status
   ```

   (`agstow list` and `agstow ls` are aliases of `agstow status`.)

## Command Reference

| Command | Description |
| --- | --- |
| `agstow init --src <dir> [--proxy <url>] [--target <dir>] [--agent <a...>] [--git-exclude \| --no-git-exclude]` | Write global `~/.agstow/agstow.json` and initialize `~/.agstow/skill-groups.json` if missing (`--agent` persists `defaultTargets`; preserves existing `foreignSkills`, `proxy`, `defaultTargets`/`targetRoot`, `gitExclude`, and groups). |
| `agstow link \| add [flags] <kind> <name...>` | Link assets into the target directory and record selections in managed project config (unless `--config` is used). |
| `agstow unlink \| remove \| rm \| clean [flags] <kind> [name...]` | Safely remove managed links (use `--all` or `kind=all` to remove all of a kind) and sync managed project config. |
| `agstow apply [flags] [--prune] [--all]` | Apply configured project `links` and `skillGroups`. Use `--all` only on an unconfigured project to link all available kinds. |
| `agstow status \| list \| ls [flags]` | Show links tracked in per-target lock files and report each entry's verified state (`ok`, `missing`, `broken`, or `changed`); without `--target`/`--agent`, every configured target is shown. |
| `agstow catalog \| browse [kind] [--query <kw>] [--json] [--src <root>] [--config <path>]` | Read-only inventory of all mountable assets (skills by hierarchical qualified name, other kinds by relative path), synced `third-party/<repo>/<skill>` entries, pending remote repositories/selectors, and group membership annotations. |
| `agstow projects [--json]` | List every registered project (sorted by project root) with target roots, subscribed groups, managed link counts, and health summary. |
| `agstow projects prune [--dry-run] [--json]` | Remove zombie project state directories (project root deleted from disk, or fully empty records). Suspicious/corrupt directories are always kept. | 
| `agstow projects forget [<path>] [--dry-run] [--json]` | Unregister one project by removing only its central state directory (defaults to the current directory; never touches project files or links). |
| `agstow remote list \| ls` | List configured remote Git skill repositories, `pin=<pin>` status, and sync/cache status. |
| `agstow remote add <alias> [<git-url>] [--ref <ref>] (--path <p>... [--name <n>] \| --discover) [--sync]` | Add a remote skill repository or append skill paths to an existing alias; pass `--discover` to auto-scan `SKILL.md` directories (mutually exclusive with `--path`/`--name`), and `--sync` to fetch immediately. |
| `agstow remote pin <alias> [<commit-or-tag>]` | Pin a remote repository to an explicit commit SHA/tag, or to its currently synced lock commit when omitted (preserves `ref` for later `unpin`). |
| `agstow remote unpin <alias> [--ref <ref>]` | Clear a remote repository's `pin` (and optionally update its tracking `ref`). |
| `agstow remote remove \| rm <alias> [--path <p>]` | Remove an entire remote repository or a single configured skill path. |
| `agstow update remote-skills [repo-alias...]` | Synchronize all configured remote Git skills—or only the named repository alias(es), preserving other cached repos—into `~/.agstow/skills/third-party/` with `UNCHANGED`/`UPDATED`/`ADDED`/`REMOVED` diff summaries and affected-group hints (requires `git`). |
| `agstow group list \| ls` | List all functional groups with per-kind member counts. |
| `agstow group show <group>` | Display selectors of every kind in `<group>` and all registered projects subscribed to it. |
| `agstow group add [--no-validate] [--kind <k>] <group> <item...>` | Create a group or append deduplicated items of one kind (`--kind` defaults to `skills`; other kinds validate against the library unless `--no-validate` is set). |
| `agstow group remove \| rm [--kind <k>] <group> <selector...>` | Remove selectors of one kind (default `skills`) from an existing group. |
| `agstow group delete \| del <group>` | Delete a group (refuses if any registered project still subscribes to it). |
| `agstow import [flags] <group>` | Subscribe the current project to `<group>` and link all its assets (every kind) into the selected target(s). |
| `agstow unimport [--target .claude \| --agent <name>...] [--git-exclude\|--no-git-exclude] [--dry-run] <group>` | Unsubscribe the current project from `<group>` and prune group-owned links (all kinds) no longer needed by other groups or explicit links. |
| `agstow sync [--dry-run] [--git-exclude\|--no-git-exclude] <group>` | Reconcile links across all registered projects subscribed to `<group>`. |
| `agstow doctor [--all-projects] [--fix] [--json] [--git-exclude\|--no-git-exclude] [--config <path>]` | One-shot health diagnostics (global config, remote cache, project links, orphan state). Errors make the process exit non-zero after printing the full report. `--fix` only applies safe non-destructive repairs; user-modified (`changed`) targets are never overwritten. `--git-exclude`/`--no-git-exclude` take top precedence over project/global config during `--fix`. |
| `agstow completion <bash\|zsh\|fish\|powershell>` | Print a ready-to-source shell completion script covering all commands, flags, and dynamic group/repo/kind suggestions. |
| `agstow version \| --version \| -v` | Print version and build metadata (`agstow <Version> (commit: <Commit>, built: <BuildDate>)`). |
| `agstow help \| --help \| -h` | Print command usage summary. |

### Exit Codes

| Code | Meaning |
| --- | --- |
| `0` | Command succeeded cleanly (for `doctor`, zero `ERROR` checks; `WARN`-only reports still exit `0`). |
| `1` | Invalid arguments/flags, safety preflight rejection, Git/filesystem error, or `doctor` reported one or more `ERROR` checks (after printing the full report). |
| `2` | Invoked with no arguments (prints usage summary and exits `2`). |

Common flags supported across linking commands (`link`, `unlink`, `apply`, `status`, `import`):
- `--src <dir>`: Override the asset library root.
- `--target <dir>`: Target directory inside the project (defaults to `.claude`).
- `--agent <name...>`: Repeatable/comma-separated agent presets resolving to target directories — `claude` → `.claude`, `agents`/`codex` → `.agents`, `cursor` → `.cursor`, `gemini` → `.gemini`, `copilot` → `.github/copilot` (case-insensitive, deduped; unknown names list the presets). Merges with `--target`.
- `--git-exclude` / `--no-git-exclude`: Override the managed `info/exclude` hosting switch for this run (both together error out).
- `--config <file>`: Read-only external JSON config overlay (see contract below).
- `--dry-run`: Preview actions without modifying links, config, lock files, or `info/exclude`.
- `--force`: Replace existing symlinks that point to a different source (`apply`, `link`, `import`).
- `--prune`: Remove previously managed links no longer in the desired set (`apply`).

### External `--config` Contract

- External `--config` files are **always strictly read-only overlays** and are never modified by `agstow`. Across all commands that accept `--config` (`apply`, `link`, `unlink`, `import`, `status`, `catalog`, `doctor`), passing a path that aliases, traverses, or resides anywhere inside `~/.agstow/` (covering global `agstow.json`, `skill-groups.json`, `remote-skills.lock.json`, central project `agstow.json`, `.state.lock`, and target lock files) or any link target being replaced, pruned, or unlinked is rejected read-only before acquiring any project state lock—with zero side effects (not even `.state.lock` is created)—and re-verified inside the lock on write commands.
- `apply --config <file>` and `link --config <file>` never modify the external `--config` file, never write overlay `links` or `skillGroups` into managed `~/.agstow/projects/<id>/agstow.json`, and never persist overlay-only `skillGroups` into lock `ownerGroups` (links installed solely via an overlay are recorded as direct links so they remain cleanly unlinkable); when not in `--dry-run` mode, they update that target root's lock file and patch only canonical `projectRoot` in managed project state (preserving all existing keys, unknown keys, and explicit empty arrays such as `"skillGroups": []`).
- Environment variable expansion (`$VAR`, `${VAR}`, `%VAR%`) is performed in a single pass on raw CLI flags and external `--config` overlays only; persisted global and project config files are read literally without re-expansion.
- `unlink --config <file>` removes matching managed links and updates that target root's lock file (unless `--dry-run` is also passed), never modifies the external `--config` file, and never modifies managed `~/.agstow/projects/<id>/agstow.json`.
- `unlink` fails closed on group protection: it checks lock-recorded group ownership provenance and resolves subscribed `skillGroups` against both persisted project config and any overlay config, aborting before modifying files if either resolution fails or detects membership.
- `import --config <file> <group>` records the imported group, roots, and `projectRoot` in managed project state without modifying the external `--config` file.
- Without `--config`, a v1-era single-target binding is enforced only for legacy single-target projects: v2 projects (any project that has received native multi-target declarations) freely mix targets — `link`, `apply`, `import`, and `unlink` select targets via `--agent`/`--target`, and bare `apply` fans out over every configured target. Relative `--target` paths must stay inside the project root; targeting a directory outside the project requires an explicit absolute path. On case-insensitive filesystems (macOS APFS, Windows, and case-insensitive Linux mounts), case variants of the same existing target directory (such as `.Mixed` and `.mixed`) resolve to and reuse a single lock file.

### Multi-Target Projects (v2)

Project state files migrate losslessly to `"schemaVersion": 2` on the first non-dry-run write; each target directory keeps independent `skillGroups`/`links` and its own lock file:

```json
{
  "schemaVersion": 2,
  "projectRoot": "/path/to/my-project",
  "sourceRoot": "/path/to/src",
  "gitExclude": true,
  "targets": {
    ".claude": {
      "skillGroups": ["backend"],
      "links": {
        "rules": ["memory.md"]
      }
    },
    ".agents": {
      "skillGroups": ["backend"]
    }
  }
}
```

Default targets resolve as: explicit `--agent`/`--target` → the project's registered targets → global `defaultTargets` → global `targetRoot` → `.claude`.

### Managed `.git/info/exclude`

When `gitExclude` is on (global default via `init --git-exclude`, per-project override in project state, or per-run `--git-exclude`/`--no-git-exclude`), write commands keep a marker block in the enclosing Git repository's `info/exclude`:

```text
# >>> agstow managed (do not edit manually) >>>
/.claude/skills/my-skill
/.claude/rules/memory.md
# <<< agstow managed <<<
```

- Paths are repo-root-relative, `/`-prefixed, forward-slashed, deduplicated, and sorted; every configured target's lock entries inside the repo are collected.
- Plain repos write `<repo>/.git/info/exclude`; `git worktree`s resolve `gitdir:` and `commondir` so the **shared** `commondir/info/exclude` is updated — managed links stay hidden from `git status --porcelain` in the worktree and the main checkout alike.
- Everything outside the block is preserved verbatim; disabling the switch or losing all managed paths removes the block atomically; non-Git directories are skipped silently; `info/` is created on demand; symlinked `info/exclude` ancestors are refused.
- `doctor` warns on drift (enabled but block out of date, or disabled with a stale block) and `doctor --fix` refreshes it safely; `--dry-run` never writes.

## Asset Catalog

`agstow catalog` (alias `browse`) is a completely read-only inventory of everything `agstow` can mount. It never creates `~/.agstow/` or acquires locks, supports the external `--config` overlay under the same safety contract as other commands, and never writes to disk:

```sh
# Browse everything: source library kinds, synced third-party skills, pending remotes
agstow catalog

# Only skills, fuzzy-filtered case-insensitively across kind/name/group/source
agstow catalog skills --query review

# Structured JSON for scripts (empty lists serialize as [], never null)
agstow catalog --json
```

Skills are listed by hierarchical qualified name (e.g. `custom/code-review`), other kinds by forward-slash relative path, and synced remote skills as `third-party/<repo-alias>/<skill-name>`. Entries carry an alphabetically sorted list of owning asset bundles (across every kind the entry belongs to), and configured-but-unsynchronized remote repositories or selectors are reported in a `pending` section with a resync hint (`agstow update remote-skills`).

## Registered Projects & Cleanup

`agstow projects` is a read-only global view of every project registered under `~/.agstow/projects/`:

```sh
agstow projects
# 2 registered project(s):
# - /work/api-server
#     health=ok, projectRoot on disk, targets=[.claude], groups=[backend], links=3 (ok=3 missing=0 broken=0 changed=0)
# - /work/old-prototype
#     health=orphan, projectRoot missing on disk, targets=[.claude], groups=[], links=2 (ok=0 missing=1 broken=0 changed=1)
#     note: projectRoot is missing on disk

agstow projects --json     # structured output for scripts
```

`projects prune` removes zombie state directories: projects whose root no longer exists on disk, and fully empty records (no links, no subscribed groups, no lock entries). Suspicious directories (corrupt or missing config, no `projectRoot`) are always kept and reported:

```sh
agstow projects prune --dry-run   # preview, zero writes
agstow projects prune             # acquires the state lock, then removes
```

`projects forget` unregisters a single project (default: the current directory) by removing only its `~/.agstow/projects/<id>/` state directory — project files, links, and unmanaged content are never touched:

```sh
cd /path/to/your-project
agstow projects forget --dry-run  # preview
agstow projects forget            # remove central state only
agstow projects forget /work/old-prototype
```

Unregistered paths fail with a clear message pointing at `agstow import`.

## Health Diagnostics (`doctor`)

`agstow doctor` runs four check families and prints a per-check report with `OK`, `WARN`, and `ERROR` levels. Any error makes the process exit non-zero — after the full report is printed, so scripts and humans still see everything:

1. **Global config**: `~/.agstow/agstow.json` syntax, configured source root existence, proxy URL validity, `skill-groups.json` syntax, and whether every group member still resolves to a local or remote skill.
2. **Remote cache consistency**: `foreignSkills` configuration vs `remote-skills.lock.json` vs the `~/.agstow/skills/third-party/` cache (never-synced repositories, missing cache entries, orphaned caches or lock entries).
3. **Project link health**: `broken`, `missing`, `changed`, and declaration drift (declared in config/groups but absent from the lock, or lock entries nothing declares anymore).
4. **Orphan state**: registered projects whose root is gone from disk, `projectRoot` hashes that don't match their `<project-sha256>` directory, or corrupt project config/lock files.

```sh
agstow doctor                    # global checks + current project
agstow doctor --all-projects     # global checks + every registered project
agstow doctor --json             # structured report for CI/scripts
agstow doctor --fix              # apply safe repairs only
```

`--fix` performs only safe, non-destructive repairs — recreating missing declared links, re-pointing broken symlinks/junctions whose source still exists (including after the library was reorganized), and removing dead undeclared links plus their lock entries. **User-modified (`changed`) targets are never overwritten, deleted, or replaced**: they stay flagged as `WARN` with manual guidance — back up the replaced file or directory and remove it yourself; afterwards run `agstow apply` to relink it (or `agstow apply --prune` to drop the stale lock entry if you no longer want it managed). `agstow unlink` refuses changed targets, so removing a replaced target is always a manual step; never attempt to recreate an undeclared link with `agstow apply`. The final exit code always reflects the post-fix health.

`--all-projects` and `--config` are mutually exclusive; an external `--config` is always read-only and never modified. `--fix` and `--config` cannot be combined.

## Shell Completion

```sh
# bash: source from ~/.bashrc (macOS ships bash 3.2, where `source <(...)`
# process substitution is unavailable — use the eval form there)
source <(agstow completion bash)
eval "$(agstow completion bash)"   # macOS bash 3.2 compatible

# zsh: save to your fpath
agstow completion zsh > "${fpath[1]}/_agstow"

# fish
agstow completion fish > ~/.config/fish/completions/agstow.fish

# PowerShell
agstow completion powershell | Out-String | Invoke-Expression
```

The scripts cover every command and common flag (including `--agent`, `--git-exclude`/`--no-git-exclude`, `group add/remove --kind`, `remote add --discover`, `remote pin`, and `remote unpin --ref`), and suggest group names (`group`/`import`/`unimport`/`sync`), remote aliases (`remote remove`/`pin`/`unpin`, `update remote-skills`), and asset kinds dynamically via the hidden read-only `agstow __complete` helper, which is fast, writes nothing, and stays silent when `~/.agstow/` is not initialized.

## Remote Skills

Manage third-party Git skill repositories directly from the CLI (backed by `~/.agstow/agstow.json`). Syncing uses shallow `git clone --depth 1` and requires `git` on `PATH`. Embedded credentials, query strings, fragments, and leading `-` flags in repository URLs are rejected—use SSH keys or a Git credential helper instead.

```sh
# Add a remote repository with explicit skill paths (supports --ref and quoted wildcards like --path "skills/*")
agstow remote add acme https://github.com/example/skills.git --ref main --path skills/lint --path skills/test

# Or auto-discover all SKILL.md directories safely (skips .git and symlinks; writes nothing if none found)
agstow remote add acme https://github.com/example/skills.git --discover --sync

# Append another skill to an existing alias with a custom name and sync immediately
agstow remote add acme --path packs/release --name release-helper --sync

# Pin a repository to its currently synced commit SHA, or to a specific commit/tag
agstow remote pin acme
agstow remote pin acme v1.2.0

# Unpin a repository to resume tracking its configured ref (or switch --ref)
agstow remote unpin acme
agstow remote unpin acme --ref main

# List configured remote repositories, pin state, and sync/cache status
agstow remote list

# Synchronize all remote repositories, or selectively update one or more aliases
agstow update remote-skills
agstow update remote-skills acme

# Remove a single path or an entire repository alias
agstow remote remove acme --path skills/test
agstow remote remove acme
```

`agstow update remote-skills` prints a per-repository diff summary (`UNCHANGED`, `UPDATED <old-sha> -> <new-sha>`, `ADDED third-party/<repo>/<skill>`, `REMOVED third-party/<repo>/<skill>`). When any changed remote skill is referenced by groups in `~/.agstow/skill-groups.json`, it lists the affected groups and suggests running `agstow sync <group>`.

Synced remote skills are exposed under the `third-party/<repo-alias>/<skill-name>` namespace and can be linked or added to groups just like local skills:

```sh
agstow link skills third-party/acme/lint
```

### Proxy Configuration

Remote Git sync supports `http`, `https`, `socks5`, and `socks5h` proxies configured in global `~/.agstow/agstow.json`:

```sh
agstow init --src /path/to/my-agent-library --proxy socks5://127.0.0.1:1080
```

Proxy environment variables are passed **only** to `git` subprocesses during `agstow update remote-skills`, `agstow remote add ... --discover`, and `agstow remote add ... --sync`, and are read exclusively from global `~/.agstow/agstow.json`.

## Functional Skill Groups → Asset Bundles

Group assets by role or workflow in `~/.agstow/skill-groups.json` and manage them with `agstow group`. Legacy groups are plain arrays of skill selectors; the object form adds other kinds (`rules`, `agents`, `commands`, ...):

```json
{
  "groups": {
    "go-backend": {
      "skills": ["superpowers/test-driven-development", "third-party/example/code-review"],
      "rules": ["go-style.md"],
      "agents": ["reviewer.md"],
      "commands": ["git/commit.md"]
    },
    "docs": ["custom/writing-skill"]
  }
}
```

```sh
# Create a group and add validated skill selectors
agstow group add backend custom/code-review third-party/acme/lint

# Add a selector ahead of syncing/creating the item
agstow group add backend custom/upcoming-skill --no-validate

# Add rules and commands to the same bundle
agstow group add backend --kind rules go-style.md
agstow group add backend --kind commands git/commit.md

# Inspect group members (per kind) and subscribed projects
agstow group show backend

# Subscribe the current project to the group (links every kind)
cd /path/to/your-project
agstow import backend

# Update group membership and propagate changes to all subscribed projects
agstow group remove backend --kind rules go-style.md
agstow sync backend

# Unsubscribe a project from the group (preserves assets still required by other groups or explicit links)
agstow unimport backend

# Delete a group once no projects subscribe to it
agstow group delete backend
```

## Apply & Unlink

### Tightened `apply` and `apply --all`

- Running bare `agstow apply` on a project with **no configured `links` and no `skillGroups`** refuses to guess and exits with guidance (`link`, `import`, or `apply --all`), with zero side effects (no links, target directories, lock files, or project state files are created). On a project with several configured targets, bare `apply` applies every configured target in sequence; `--agent`/`--target` restrict it to the selected targets.
- To explicitly stow every available kind from your library and configured remote skills into a fresh project, pass `--all`:

  ```sh
  agstow apply --all
  ```

- Passing `--all` on a project that already defines `links` or `skillGroups` is rejected to prevent accidentally widening an explicit configuration.

### Drift-Free `unlink` & Rollback Guarantees

- `agstow status` verifies each lock entry and reports `ok`, `missing`, `broken` (dangling symlinks/junctions or hard links whose recorded source no longer exists), or `changed`. Without an explicit `--target`/`--agent`, it shows every configured target as a clearly labeled section; with a single target the output stays exactly as before.
- Before changing any files, `agstow unlink` verifies every candidate target is tracked in the project+target lock file (never deleting unmanaged user symlinks; broken managed symlinks can still be unlinked cleanly, while hard links whose source is missing remain protected by `os.SameFile`), matches selectors in strict priority order (exact target/name > group/category > unique shorthand, rejecting ambiguous shorthand), and fails closed on group-membership checks (honoring both lock-recorded group ownership provenance and persisted/overlay `skillGroups`). If a skill is owned by a group, `unlink` aborts before making changes and instructs you to use `agstow unimport <group>` or edit the group and run `agstow sync <group>`.
- When unlinking an explicitly configured item (without `--config` on the project's managed target root), `agstow` pre-computes and validates the updated lock and `~/.agstow/projects/<id>/agstow.json` against persisted project configuration before deleting links:
  - If all targets resolved by a selector are removed, that selector is dropped.
  - If a category selector (e.g., `custom`) or `*` is partially unlinked, `agstow` replaces it with the remaining qualified selectors and prints a notice so future `agstow apply` runs never resurrect removed links. Historical skill category selectors stay strictly scoped to their category `Group` (never falling back to an unrelated skill with the same name in another category if the category directory is missing; unverifiable splits abort before modifying anything).
- For commands that accept `--config` (`apply`, `link`, `unlink`, `import`, `status`, `catalog`, and `doctor`), external `--config` overlays are checked read-only before acquiring `.state.lock` (and re-verified inside the lock on write commands) via POSIX kernel-order (`namei`) component-by-component symlink and `..` traversal (never pre-collapsing `..` across symlinks): if the overlay path aliases, traverses, or resides anywhere inside `~/.agstow/` or any affected link target, the command aborts with zero side effects.
- Across `link`, `unlink`, `apply`, `apply --prune`, `import`, `unimport`, and `sync`, replaced or removed links are staged via same-directory `os.Rename` using short fixed-length temporary names (privilege-free on Windows for junctions, hard links, and symlinks) and state files are written via atomic replacement (refusing non-regular targets such as symlinks). If any lock write or central state update fails, `agstow` rolls back all created, replaced, and pruned/removed links, removes newly created empty parent directories, and restores the prior lock file (surfacing any rollback or post-commit cleanup error explicitly).
- `agstow unimport <group>` uses lock-recorded ownership provenance (`ownerGroups` and `directOwner`) so links owned strictly by `<group>` are removed even if previously dropped from the group definition via `group remove`, while links originally created directly (via `link` or `apply --all`) or shared with another group are preserved—including across intervening `apply` and `sync` runs, which always retain existing `directOwner` flags on kept links. Overlay `--config` group links persist `ownerGroups` only when the group is subscribed in the project's persisted `skillGroups` **and** the target root matches the project's persisted subscribed `targetRoot`; overlay group links applied to another target root stay direct (`directOwner: true`) so plain `unlink --target <alt>` works cleanly, while `unlink --config <overlay>` still honors any `skillGroups` explicitly declared in that overlay file.

## Windows Link Behavior

On macOS and Linux, `agstow` creates standard symbolic links pointing to absolute source paths.

On Windows, `agstow` prefers link types that work reliably without Developer Mode or Administrator privileges, with symbolic links as the fallback:

- **Directories** (such as skills): tries a native **NTFS directory junction** first for local paths (created directly via Windows `DeviceIoControl` / `FSCTL_SET_REPARSE_POINT`, without invoking `cmd.exe`), falling back to a symbolic link (`os.Symlink`) for UNC paths (`\\server\share\...`) or if junction creation fails.
- **Files** (such as agents or commands): tries a **hard link** (`os.Link`) first, falling back to a symbolic link (`os.Symlink`) if hard linking fails (for example, across volumes).

The actual link type (`junction`, `hardlink`, or `symlink`) is recorded in the project+target lock file so `status`, `apply`, `unlink`, and `sync` verify and manage every entry safely without touching unmanaged files.

## Configuration Layout

All state is stored cleanly outside project working trees:

```text
~/.agstow/
├── agstow.json                         # Global config (sourceRoot, targetRoot/defaultTargets, proxy, foreignSkills, gitExclude)
├── skill-groups.json                   # Asset bundle definitions (legacy arrays or per-kind objects)
├── remote-skills.lock.json             # Lock file for synced third-party Git skills
├── skills/
│   └── third-party/
│       └── <repo-alias>/
│           └── <skill-name>/SKILL.md   # Cached remote skills
└── projects/
    └── <sha256-of-project-root>/
        ├── agstow.json                 # Managed project config (schemaVersion 2: per-target skillGroups/links)
        └── locks/
            └── <sha256-of-target-root>.lock.json  # Per-target managed link ledger
```

See [`agstow.example.json`](agstow.example.json) (minimal `init` output) and [`skill-groups.example.json`](skill-groups.example.json) for starter files. Optional `proxy`, `defaultTargets` (or legacy `targetRoot`), `gitExclude`, and default `links` can also be set in `~/.agstow/agstow.json`:

```json
{
  "sourceRoot": "/path/to/my-agent-library",
  "targetRoot": ".claude",
  "defaultTargets": [".claude", ".agents"],
  "gitExclude": false,
  "proxy": "http://127.0.0.1:8080",
  "foreignSkills": [],
  "links": {
    "rules": ["style-guide.md"]
  }
}
```

## Contributing

Contributions are welcome! Please read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
