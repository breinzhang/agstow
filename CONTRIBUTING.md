# Contributing to `agstow`

Thank you for considering contributing to `agstow`!

## Guiding Principles

- **Zero external dependencies**: `agstow` intentionally relies solely on the Go standard library (`go 1.22+`). Do not add third-party packages to `go.mod`.
- **Safe by default**: Operations must preflight before mutating links, configs, or lock files, and must never delete or overwrite files that `agstow` does not manage.
- **Cross-platform**: Changes must work on macOS, Linux, and Windows (including Windows symlink/junction/hardlink fallback behavior).
- **Clean project repositories**: Project metadata lives strictly under `~/.agstow/projects/<sha256>/`, keeping user repositories free of extra config files.

## Development Setup

1. Install Go 1.22 or later and Git.
2. Clone the repository:
   ```sh
   git clone https://github.com/breinzhang/agstow.git
   cd agstow
   ```
3. Run the verification suite:
   ```sh
   gofmt -l .
   go vet ./...
   go test -race -v ./...
   ```
4. Check cross-compilation targets:
   ```sh
   GOOS=windows GOARCH=amd64 go build ./...
   GOOS=linux GOARCH=amd64 go build ./...
   ```

## Submitting Changes

1. Open an issue first for substantial features or CLI behavior changes.
2. Create a focused feature or fix branch.
3. Add or update unit tests covering the new behavior and edge cases.
4. Keep `README.md`, `README.zh-CN.md`, and `CHANGELOG.md` in sync for user-facing changes.
5. Ensure CI checks pass before requesting review.

## License

By contributing to `agstow`, you agree that your contributions will be licensed under the [Apache License 2.0](LICENSE).
