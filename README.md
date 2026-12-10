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
- **Multi-kind asset linking**: Link `skills`, `agents`, `commands`, or any custom top-level kind directory into `.claude` (default) or any `--target` directory (e.g., `.agents`), with isolated lock tracking per target root.
- **Remote Git skills**: Pull curated skills from third-party Git repositories via shallow `git clone --depth 1` (requires `git` on `PATH`) into `~/.agstow/skills/third-party/<repo>/` and manage them with `agstow remote`.
- **Functional skill groups**: Organize skills into reusable groups (`~/.agstow/skill-groups.json`), subscribe projects with `agstow import`, unsubscribe cleanly with `agstow unimport`, and propagate updates across all subscribed projects with `agstow sync`.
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

Place the compiled `agstow` binary somewhere on your `PATH`.

## Quick Start

1. **Initialize global configuration** pointing to your shared library:

   ```sh
   agstow init --src /path/to/my-agent-library
   ```

   This creates `~/.agstow/agstow.json` (with `"foreignSkills": []`) and an empty `~/.agstow/skill-groups.json` (`{"groups": {}}`).

2. **Link selected assets into a project**:

   ```sh
   cd /path/to/your-project
   agstow link skills custom/code-review
   agstow link agents reviewer.md
   ```

3. **Check managed link status**:

   ```sh
   agstow status
   ```

   (`agstow list` and `agstow ls` are aliases of `agstow status`.)

## Command Reference

| Command | Description |
| --- | --- |
| `agstow init --src <dir> [--proxy <url>] [--target <dir>]` | Write global `~/.agstow/agstow.json` and initialize `~/.agstow/skill-groups.json` if missing (preserves existing `foreignSkills`, `proxy`, and groups). |
| `agstow link \| add [flags] <kind> <name...>` | Link assets into the target directory and record selections in managed project config (unless `--config` is used). |
| `agstow unlink \| remove \| rm \| clean [flags] <kind> [name...]` | Safely remove managed links (use `--all` or `kind=all` to remove all of a kind) and sync managed project config. |
| `agstow apply [flags] [--prune] [--all]` | Apply configured project `links` and `skillGroups`. Use `--all` only on an unconfigured project to link all available kinds. |
| `agstow status \| list \| ls [flags]` | Show all links tracked in the project+target lock file and report each entry's verified state (`ok`, `missing`, `broken`, or `changed`). |
| `agstow remote list \| ls` | List configured remote Git skill repositories and their sync/cache status. |
| `agstow remote add <alias> [<git-url>] [--ref <ref>] --path <p>... [--name <n>] [--sync]` | Add a remote skill repository or append skill paths to an existing alias; pass `--sync` to fetch immediately. |
| `agstow remote remove \| rm <alias> [--path <p>]` | Remove an entire remote repository or a single configured skill path. |
| `agstow update remote-skills` | Synchronize all configured remote Git skills into `~/.agstow/skills/third-party/` (requires `git`). |
| `agstow group list \| ls` | List all functional skill groups and their member counts. |
| `agstow group show <group>` | Display selectors in `<group>` and all registered projects subscribed to it. |
| `agstow group add [--no-validate] <group> [selector...]` | Create a group or append deduplicated skill selectors (validates selectors and flattened target conflicts unless `--no-validate` is set). |
| `agstow group remove \| rm <group> <selector...>` | Remove one or more selectors from an existing group. |
| `agstow group delete \| del <group>` | Delete a group (refuses if any registered project still subscribes to it). |
| `agstow import [flags] <group>` | Subscribe the current project to `<group>` and link its skills. |
| `agstow unimport [--target <dir>] [--dry-run] <group>` | Unsubscribe the current project from `<group>` and prune skills no longer needed by other groups or explicit links. |
| `agstow sync [--dry-run] <group>` | Reconcile links across all registered projects subscribed to `<group>`. |

Common flags supported across linking commands (`link`, `unlink`, `apply`, `status`, `import`):
- `--src <dir>`: Override the asset library root.
- `--target <dir>`: Target directory inside the project (defaults to `.claude`).
- `--config <file>`: Read-only external JSON config overlay (see contract below).
- `--dry-run`: Preview actions without modifying links, config, or lock files.
- `--force`: Replace existing symlinks that point to a different source (`apply`, `link`, `import`).
- `--prune`: Remove previously managed links no longer in the desired set (`apply`).

### External `--config` Contract

- External `--config` files are **always strictly read-only overlays** and are never modified by `agstow`. Across all commands that accept `--config` (`apply`, `link`, `unlink`, `import`, `status`), passing a path that aliases, traverses, or resides anywhere inside `~/.agstow/` (covering global `agstow.json`, `skill-groups.json`, `remote-skills.lock.json`, central project `agstow.json`, `.state.lock`, and target lock files) or any link target being replaced, pruned, or unlinked is rejected read-only before acquiring any project state lock—with zero side effects (not even `.state.lock` is created)—and re-verified inside the lock on write commands.
- `apply --config <file>` and `link --config <file>` never modify the external `--config` file, never write overlay `links` or `skillGroups` into managed `~/.agstow/projects/<id>/agstow.json`, and never persist overlay-only `skillGroups` into lock `ownerGroups` (links installed solely via an overlay are recorded as direct links so they remain cleanly unlinkable); when not in `--dry-run` mode, they update that target root's lock file and patch only canonical `projectRoot` in managed project state (preserving all existing keys, unknown keys, and explicit empty arrays such as `"skillGroups": []`).
- Environment variable expansion (`$VAR`, `${VAR}`, `%VAR%`) is performed in a single pass on raw CLI flags and external `--config` overlays only; persisted global and project config files are read literally without re-expansion.
- `unlink --config <file>` removes matching managed links and updates that target root's lock file (unless `--dry-run` is also passed), never modifies the external `--config` file, and never modifies managed `~/.agstow/projects/<id>/agstow.json`.
- `unlink` fails closed on group protection: it checks lock-recorded group ownership provenance and resolves subscribed `skillGroups` against both persisted project config and any overlay config, aborting before modifying files if either resolution fails or detects membership.
- `import --config <file> <group>` records the imported group, roots, and `projectRoot` in managed project state without modifying the external `--config` file.
- Without `--config`, a project's managed config binds to a single `targetRoot` once it has active `links` or `skillGroups`: write commands (`link`, `apply`, `import`) targeting a different `--target` without `--config` are rejected until you use the bound target, pass `--config`, or unlink/unimport first. `unlink` targets the specified `--target` lock file and only updates managed project `links` when `--config` is omitted and `--target` matches the managed `targetRoot`. Relative `--target` paths must stay inside the project root; targeting a directory outside the project requires an explicit absolute path. On case-insensitive filesystems (macOS APFS, Windows, and case-insensitive Linux mounts), case variants of the same existing target directory (such as `.Mixed` and `.mixed`) resolve to and reuse a single lock file.

## Remote Skills

Manage third-party Git skill repositories directly from the CLI (backed by `~/.agstow/agstow.json`). Syncing uses shallow `git clone --depth 1` and requires `git` on `PATH`. Embedded credentials in repository URLs are rejected—use SSH keys or a Git credential helper instead.

```sh
# Add a remote repository with one or more skill paths (supports --ref and quoted wildcards like --path "skills/*")
agstow remote add acme https://github.com/example/skills.git --ref main --path skills/lint --path skills/test

# Append another skill to an existing alias with a custom name and sync immediately
agstow remote add acme --path packs/release --name release-helper --sync

# List configured remote repositories and sync/cache status
agstow remote list

# Synchronize all configured remote repositories at any time
agstow update remote-skills

# Remove a single path or an entire repository alias
agstow remote remove acme --path skills/test
agstow remote remove acme
```

Synced remote skills are exposed under the `third-party/<repo-alias>/<skill-name>` namespace and can be linked or added to groups just like local skills:

```sh
agstow link skills third-party/acme/lint
```

### Proxy Configuration

Remote Git sync supports `http`, `https`, `socks5`, and `socks5h` proxies configured in global `~/.agstow/agstow.json`:

```sh
agstow init --src /path/to/my-agent-library --proxy socks5://127.0.0.1:1080
```

Proxy environment variables are passed **only** to `git` subprocesses during `agstow update remote-skills` and `agstow remote add ... --sync`, and are read exclusively from global `~/.agstow/agstow.json`.

## Functional Skill Groups

Group skills by role or workflow in `~/.agstow/skill-groups.json` and manage them with `agstow group`:

```sh
# Create a group and add validated skill selectors
agstow group add backend custom/code-review third-party/acme/lint

# Add a selector ahead of syncing/creating the skill
agstow group add backend custom/upcoming-skill --no-validate

# Inspect group members and subscribed projects
agstow group show backend

# Subscribe the current project to the group
cd /path/to/your-project
agstow import backend

# Update group membership and propagate changes to all subscribed projects
agstow group remove backend custom/upcoming-skill
agstow sync backend

# Unsubscribe a project from the group (preserves skills still required by other groups or explicit links)
agstow unimport backend

# Delete a group once no projects subscribe to it
agstow group delete backend
```

## Apply & Unlink

### Tightened `apply` and `apply --all`

- Running bare `agstow apply` on a project with **no configured `links` and no `skillGroups`** refuses to guess and exits with guidance (`link`, `import`, or `apply --all`), with zero side effects (no links, target directories, lock files, or project state files are created).
- To explicitly stow every available kind from your library and configured remote skills into a fresh project, pass `--all`:

  ```sh
  agstow apply --all
  ```

- Passing `--all` on a project that already defines `links` or `skillGroups` is rejected to prevent accidentally widening an explicit configuration.

### Drift-Free `unlink` & Rollback Guarantees

- `agstow status` verifies each lock entry and reports `ok`, `missing`, `broken` (dangling symlinks/junctions or hard links whose recorded source no longer exists), or `changed`.
- Before changing any files, `agstow unlink` verifies every candidate target is tracked in the project+target lock file (never deleting unmanaged user symlinks; broken managed symlinks can still be unlinked cleanly, while hard links whose source is missing remain protected by `os.SameFile`), matches selectors in strict priority order (exact target/name > group/category > unique shorthand, rejecting ambiguous shorthand), and fails closed on group-membership checks (honoring both lock-recorded group ownership provenance and persisted/overlay `skillGroups`). If a skill is owned by a group, `unlink` aborts before making changes and instructs you to use `agstow unimport <group>` or edit the group and run `agstow sync <group>`.
- When unlinking an explicitly configured item (without `--config` on the project's managed target root), `agstow` pre-computes and validates the updated lock and `~/.agstow/projects/<id>/agstow.json` against persisted project configuration before deleting links:
  - If all targets resolved by a selector are removed, that selector is dropped.
  - If a category selector (e.g., `custom`) or `*` is partially unlinked, `agstow` replaces it with the remaining qualified selectors and prints a notice so future `agstow apply` runs never resurrect removed links. Historical skill category selectors stay strictly scoped to their category `Group` (never falling back to an unrelated skill with the same name in another category if the category directory is missing; unverifiable splits abort before modifying anything).
- For commands that accept `--config` (`apply`, `link`, `unlink`, `import`, and `status`), external `--config` overlays are checked read-only before acquiring `.state.lock` (and re-verified inside the lock on write commands) via POSIX kernel-order (`namei`) component-by-component symlink and `..` traversal (never pre-collapsing `..` across symlinks): if the overlay path aliases, traverses, or resides anywhere inside `~/.agstow/` or any affected link target, the command aborts with zero side effects.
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
├── agstow.json                         # Global config (sourceRoot, targetRoot, proxy, foreignSkills)
├── skill-groups.json                   # Functional skill group definitions
├── remote-skills.lock.json             # Lock file for synced third-party Git skills
├── skills/
│   └── third-party/
│       └── <repo-alias>/
│           └── <skill-name>/SKILL.md   # Cached remote skills
└── projects/
    └── <sha256-of-project-root>/
        ├── agstow.json                 # Managed project config (projectRoot, targetRoot, skillGroups, links)
        └── locks/
            └── <sha256-of-target-root>.lock.json  # Per-target managed link ledger
```

See [`agstow.example.json`](agstow.example.json) (minimal `init` output) and [`skill-groups.example.json`](skill-groups.example.json) for starter files. Optional `proxy` and default `links` can also be set in `~/.agstow/agstow.json`:

```json
{
  "sourceRoot": "/path/to/my-agent-library",
  "targetRoot": ".claude",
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
