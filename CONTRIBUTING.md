# Contributing

The most useful contribution is a tool manifest. Adding a tool needs no Go: it is one YAML file.

Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md). Report security problems privately, as [SECURITY.md](SECURITY.md) describes, not in an issue. For a larger change, open an issue first so we can agree on the approach.

## Add a tool

1. Copy a manifest of the same kind from [`internal/registry/manifests`](internal/registry/manifests) and name it `<tool>.yaml`:
   - a prebuilt binary on GitHub releases: `subfinder.yaml`
   - a Python package on PyPI: `sherlock.yaml`
   - a Python tool installed from git: `theharvester.yaml`
   - a system package: `nmap.yaml`
2. Fill it in (fields below).
3. Check it:

   ```console
   go build -o bin/ot ./cmd/ot
   bin/ot registry check <tool>    # every platform's download exists upstream
   bin/ot install <tool>           # a real install on your machine
   bin/ot doctor                   # the tool starts
   go test ./...
   ```

   While you iterate you can skip the rebuild: a manifest in `~/.ot/registry/` is picked up immediately.
4. Open a pull request. CI runs `registry check` for all platforms and installs every tool on Linux, macOS and Windows.

   A new tool also gets a page on otinstaller.com. The site is kept in a separate repository, so the maintainers write that page after your pull request is merged; you do not need to do anything for it.

## What qualifies

- Open source, with a licence in its repository.
- Useful for open-source intelligence: collecting or analysing public information.
- Installable without a manual build: a release binary, a PyPI package or a system package.

Tools built to deceive or track a person, such as phishing kits and location grabbers, are not accepted.

## Manifest fields

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | Lowercase id, also the file name. |
| `description` | yes | One line saying what the tool finds. Quote it if it contains `: `. |
| `homepage`, `license` | yes | Project URL and SPDX licence id. |
| `categories` | yes | Free-form tags used by `ot search` and `ot list -c`. |
| `inputs` | no | Target kinds the tool accepts: `username`, `email`, `domain`, `phone`, `ip`, `url`, `file`, ... |
| `status` | no | `unmaintained` when upstream has stopped; `ot install` warns. |
| `active_scan` | no | `true` if the tool sends traffic to the target (port scans, crawling, brute force). ot shows an authorisation notice and the MCP server refuses it by default. |
| `version_args` | no | Arguments that print the version, used by `ot doctor`. |
| `version_exit` | no | The exit status that command ends with, if it is not 0. masscan prints its version and exits 1. |
| `notes` | no | One or two sentences a user must know before first use. |
| `env` | no | API-key environment variables the tool reads (`name`, `description`). `ot keys` stores them and passes them to this tool only. |
| `install` | yes | Install methods, in order of preference. |

### Install methods

Every method needs `method`, `bin` (the executable name without `.exe`) and, except `system`, a pinned `version`.

**`github`**: a release binary or archive.

- `repo`: `owner/name`; `tag_prefix`: text before the version in the tag (often `v`).
- `assets`: one line per platform, keyed `os/arch` (`windows/amd64`, `linux/arm64`, `darwin/arm64`, ...). `{version}` is replaced.
- `checksums`: the release's SHA-256 list. If the release has none, pin a `sha256` per platform instead. One of the two is required: ot never installs an unverified download.
- `archive_bin`: only if the executable inside the archive is not named `bin`.

**`uv`**: a Python tool, installed into its own environment.

- `package`: the PyPI project.
- `with`: extra packages the tool needs but does not declare.
- `spec`: a full requirement such as `git+https://github.com/owner/repo@{version}`, for tools not on PyPI. Set `repo` too, so `ot update --latest` can find releases.
- `platforms`: restrict to some systems, such as `[linux, darwin]`.
- `python`: the Python version to run the tool on, such as `"3.12"`, for a tool that pins a dependency with no build for newer Pythons. uv downloads that Python if the machine does not have it.

**`source`**: a Python tool published only as source code, with a requirements file and a script to run but no package (spiderfoot, recon-ng).

- `repo`, `version`, `tag_prefix`: the tag whose source archive is downloaded.
- `source_sha256`: the SHA-256 of `https://github.com/<repo>/archive/refs/tags/<tag>.tar.gz`. Required, because GitHub publishes no checksum for it; only the pinned version can be installed.
- `entry`: the script to run, relative to the repository root.
- `requirements`: the dependency file, if it is not `requirements.txt`.
- `python`, `with`, `platforms`: as for `uv`.
- `build_constraints`: limits on the packages used to build a dependency from source where no prebuilt one exists, such as `["cython<3"]` for an old PyYAML.

`ot registry check` downloads the archive and compares its hash, so a tag that was moved upstream is caught.

**`system`**: the OS package manager.

- `packages`: package name per manager: `winget`, `scoop`, `choco`, `brew`, `apt`, `dnf`, `pacman`, `apk`.
- `dirs`: directories to look in when a package does not put its program on `PATH`, as some Windows installers do not. `${VAR}` is replaced from the environment, as in `'${ProgramFiles}\WinHTTrack'`.

**`docker`**: an image, as a fallback.

- `image`, optional `tag` (default `{version}`) and `run_args`.

## Add a tool to `ot scan`

A scan adapter is Go code in [`internal/scan/adapters.go`](internal/scan/adapters.go): the arguments that make the tool write machine-readable output, and a parser that turns that output into findings. Add a test in `scan_test.go` using a trimmed sample of the tool's real output. A parser must return an error, not zero findings, when the output is not in the expected form, so that an upstream format change is noticed. When the tool ran and found nothing, return no findings and a note saying so.

- Add the parser, and a piece of the tool's real output, to `fuzzParsers` and `fuzzSeeds` in `fuzz_test.go`, and make sure one of the checks in [`tools/canary`](tools/canary/main.go) runs the tool. Tests enforce both.
- The kinds an adapter scans must be among the `inputs` of the tool's manifest.
- Prefer output on standard output to result files: a tool installed with Docker cannot hand files back, so an adapter with `NeedsDir` is skipped for it. A tool that reads its targets from standard input sets `Stdin`.
- A tool whose manifest says `active_scan: true` may be a default only for the `url` kind. For any other kind, give it a second entry without `Default`, as httpx and tlsx have; a test enforces this.
- Use the existing finding types where they fit. `fact` is a named detail (`Name` is the field, `Value` its value); two tools that report the same field and value are merged, so keep to the field names already in use, such as `WAF` and `CDN`.

## Let a tool run through a proxy

With `--proxy` or `--tor`, `ot` starts a tool only if it has a rule in [`internal/proxy/proxy.go`](internal/proxy/proxy.go). A rule says how the tool takes a proxy: an option, the usual environment variables, or both; which kinds of proxy it works with; and any arguments that switch off a part of it that would connect directly. A tool that cannot be proxied gets a rule that says why.

Do not write a rule from the tool's documentation. Check it, with the version the registry pins:

```console
$ go run ./tools/proxycheck             # prints every request it is asked for, and passes it on
$ go run ./tools/proxycheck -refuse     # prints every request, and refuses it
```

1. With the first, run the tool through `http://127.0.0.1:18080` and through `socks5h://127.0.0.1:18081`. It must work, and its requests must be printed.
2. With the second, run it the same way. It must find nothing. A tool that still gets results has gone around the proxy, in whole or for one of its sources.
3. If the tool takes the proxy both as an option and from the environment, try both together. Some tools then ask the proxy for the proxy, and their rule leaves `Env` out.

Say in the pull request what each run printed.

## Code changes

Run `gofmt`, `go vet ./...` and `go test ./...` before opening a pull request. Dependencies are kept to a minimum on purpose; please discuss a new one in an issue first.

Some tests read the README: a new usage-report event or field must be described under "What ot reports", and the README's proxy table must list exactly the scan tools of each kind that a proxy rule lets through.

If someone who uses `ot` would notice the change, add a line for it under "Unreleased" in [CHANGELOG.md](CHANGELOG.md).

## Licence

By contributing you agree that your contribution is licensed under the [Apache License 2.0](LICENSE), the licence of this project.
