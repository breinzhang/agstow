# Changelog

All notable changes to `agstow` are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - 2026-04-20

### Added
- Initial public release of `agstow` (Apache-2.0, zero external dependencies, Go 1.22+).
- Core linking CLI: `init`, `link` (`add`), `unlink` (`remove`/`rm`/`clean`), `apply`, `status` (`list`/`ls` reporting `ok`/`missing`/`broken`/`changed`, including `broken` for missing-source hard links), `update remote-skills`.
- Per-project and per-target-root lock isolation under `~/.agstow/projects/<project-sha256>/locks/<target-sha256>.lock.json` with fast-path case-insensitive target-root and non-dereferencing leaf casing normalization (OS native fast-path with exact-match-first directory-listing fallback for special entries such as FIFOs/sockets or case-insensitive Linux mounts, preserving distinct case-differing hardlinks on case-sensitive filesystems), indexed lock lookups, strict schema version/target validation, relative `targetRoot` project containment, symlink-ancestor checks, and target-scoped ownership provenance (`ownerGroups`, `directOwner`, preserved across `apply`/`sync`, persisting overlay `--config` groups only when matching both persisted `skillGroups` and persisted `targetRoot`).
- `agstow remote` subcommand suite (`list`/`ls`, `add`, `remove`/`rm`) for managing third-party Git skill repositories with repeatable `--path`, `--ref`, `--name`, and `--sync` (using shallow `git clone --depth 1`, rejecting embedded credentials, query strings, and fragments in URLs—including single-character SSH host aliases with relative or absolute SCP paths—and structurally sanitizing/redacting scheme, `user@host:path`, and userless `host:path` URL tokens in Git error output).
- `agstow group` subcommand suite (`list`/`ls`, `show`, `add` with `--no-validate`, `remove`/`rm`, `delete`/`del`) for managing functional skill groups in `~/.agstow/skill-groups.json` with atomic single-file state replacement (refusing non-regular targets) and exclusive file locking.
- `agstow import`, `agstow unimport`, and `agstow sync` for subscribing projects to skill groups, provenance-scoped unsubscribing with strict target matching (cleaning group-only links even after `group remove` while preserving direct `link` or `apply --all` links across `sync`), and syncing group updates across registered projects.
- `agstow apply --all` opt-in for linking all available local and remote assets into an unconfigured project while refusing unsafe bare `apply` on empty project configs with zero side effects.
- Preflight-checked `link`, `unlink`, `apply`, `apply --prune`, and `import` with fail-closed persisted/overlay group protection (honoring explicitly declared overlay `skillGroups` during `unlink --config` while keeping cross-target overlay links direct for plain `unlink --target`), pre-lock read-only POSIX `namei` symlink+`..` external `--config` rejection across the entire `~/.agstow/` state directory and affected link targets (zero side effects, re-verified under lock on write commands, and enforced on `status --config`), single-pass env expansion on raw CLI/overlay paths, privilege-free short-name staging-rename rollback (surfacing rollback and post-commit cleanup errors), and strictly category-scoped splitting of managed project `links` selectors against persisted config to prevent config drift or cross-category fallback.
- Support for `http`, `https`, `socks5`, and `socks5h` proxies read strictly from global `~/.agstow/agstow.json` and passed exclusively to remote-skill `git` subprocesses.
- Cross-platform link support for macOS, Linux, and Windows (Unix absolute symlinks; Windows native NTFS directory junctions for local directories and hard links for files first, with symlink fallback for UNC paths and cross-volume links).
- GitHub Actions CI matrix across Ubuntu, macOS, and Windows.
