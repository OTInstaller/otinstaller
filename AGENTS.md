# AGENTS.md

Notes for coding agents working on `ot` (module `github.com/otinstaller/otinstaller`). The README is the user guide and CONTRIBUTING.md the manifest and adapter reference; read them before changing behaviour either describes.

## Layout

- `cmd/ot/main.go`: entry point. `main.version` is set with `-ldflags "-X main.version=..."`; a plain build is `dev`.
- `internal/cli`: the cobra commands (`root.go` registers them), usage reporting (`usage.go`, `telemetry.go`), install-failure handling (`failures.go`), proxy flags (`proxy.go`), MCP case tools (`mcpcases.go`), registry index fetch (`regindex.go`).
- `internal/registry`: manifest types (`registry.go`), the built-in manifests in `manifests/*.yaml` (embedded; 66 tools plus `uv`, which `ot` installs for Python tools), and the signed remote index (`index.go`).
- `internal/backend`: install methods `github`, `uv`, `source`, `system`, `docker`; archive extraction, PATH lookup, error classification (`errors.go`).
- `internal/scan`: scan adapters and parsers (`adapters.go`), merging, `--pivot` (`pivot.go`). Fuzz corpus in `testdata/fuzz`.
- `internal/proxy`: which tools may run through a proxy, and how.
- `internal/mcp`: the stdio MCP server. `internal/cases`, `internal/export`: saved scans and HTML/Markdown/JSON/CSV reports.
- `internal/sign`, `internal/selfupdate`: release signatures (public keys in `sign/keys.go`) and `ot self-update`.
- `internal/secrets`: `ot keys` storage (DPAPI on Windows, mode 0600 file elsewhere). `internal/telemetry`: usage reports.
- `internal/paths`, `internal/state`, `internal/shim`, `internal/ui`: `~/.ot` layout, install state, launchers in `~/.ot/bin`, terminal output and the picker.
- `tools/`: maintainer programs run with `go run`: `release` (reproducible, signed release builds), `sitedata` (data for the separate website repo), `pins` (bump manifest pins), `canary` (real scans against safe targets), `proxycheck` (local proxy for checking a tool's proxy rule).
- `install.sh`, `install.ps1`: the published installers. `dist/` and `bin/` are build output and git-ignored.

## Commands

```console
go build -o bin/ot ./cmd/ot                 # bin/ot.exe on Windows
go test ./...
go vet ./...
gofmt -l .                                  # CI fails if this prints anything
go test -race ./...
GOOS=linux staticcheck ./...                # CI runs it for linux, darwin and windows
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
go test ./internal/scan -run '^$' -fuzz FuzzParsers -fuzztime 2m
bin/ot registry check [tool]                # every download a manifest names exists upstream
go run ./tools/canary -ot ./bin/ot          # real scans; installs missing tools
go run ./tools/pins                         # pins behind upstream; -write moves them
go run ./tools/release -version 0.0.0-dev -out dist   # all six targets, unsigned without -key
```

Go version: the `go` line of `go.mod` (CI uses `go-version-file`). `tools/release` re-runs itself under exactly that Go release.

## Conventions

- Few dependencies: cobra, yaml.v3, x/term, x/sys. Discuss before adding one.
- A tool is a YAML manifest, not Go code. Every install is pinned to a version and verified by checksum (`checksums` or `sha256` for `github`, `source_sha256` for `source`); never add an unverified download.
- A scan parser returns an error, not zero findings, when output is not in the expected form. New adapters need a test with real output in `scan_test.go`, an entry in `fuzzParsers`/`fuzzSeeds` in `fuzz_test.go`, and a check in `tools/canary`; tests enforce the last two. An `active_scan` tool may be a default only for the `url` kind.
- A tool runs through `--proxy`/`--tor` only if it has a rule in `internal/proxy/proxy.go`, checked with `tools/proxycheck`, not taken from upstream docs.
- User-visible changes get a line under "Unreleased" in CHANGELOG.md. Don't invent version numbers.
- Comments and docs use plain, short sentences that say what happens; match the existing style.

## Gotchas

- Tests read README.md: every usage-report event and field must be described under "What ot reports", and the proxy table must match the proxy rules exactly. Changing either side without the other fails `go test`.
- Adding a usage-report field also needs updating the allow-list in `internal/telemetry/usage_test.go` and the privacy page (separate site repo).
- The release key in `install.sh` and `install.ps1` must match the first key in `internal/sign/keys.go`; a test in `internal/sign` checks it.
- `install.sh` must keep LF line endings (`.gitattributes`).
- Set `OT_HOME` to a temporary directory when running `ot` by hand, so you do not touch the real `~/.ot`. A copy built from source (without the release `-ldflags`) sends no usage reports unless `OT_TELEMETRY_URL` is set, and never uses the remote registry index in place of its built-in manifests.
- `OT_INSTALL_BASE_URL`, `OT_REGISTRY_URL` and `OT_TELEMETRY_URL` point `ot` and the install scripts at another server, for testing.
- Platform-specific code uses `_windows.go`/`_other.go` pairs (`backend`, `secrets`, `ui`); keep both sides building, since staticcheck runs per GOOS.
- Never put a signing key or other secret in the repository; `tools/release` and `tools/sitedata` read the key file path from `-key` or `OT_RELEASE_KEY`.
