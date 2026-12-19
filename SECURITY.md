# Security policy

`ot` downloads and runs other programs, so a flaw in how it verifies or runs them matters. Please report one privately.

## Reporting a vulnerability

Use GitHub's private vulnerability reporting: on this repository, open **Security → Report a vulnerability**. Do not open a public issue or pull request for it.

Please include the version of `ot` (`ot --version`), your operating system, and the steps that show the problem. We will acknowledge the report within a few days, keep you informed while it is fixed, and credit you in the release notes unless you would rather not be named.

## What is in scope

- Verification of downloads: release checksums, pinned SHA-256s, the signature on `checksums.txt` and on the published registry index (`internal/sign`, `internal/registry/index.go`, `internal/selfupdate`).
- Anything that makes `ot` install or run something other than what a manifest pins.
- The install scripts (`install.sh`, `install.ps1`).
- How API keys are stored and passed to tools (`ot keys`).
- `--proxy` and `--tor`: a tool `ot` starts sending traffic around the proxy (`internal/proxy`).
- `ot mcp`: an agent getting past `--allow-active` or `--allow-install`, or reaching more than the listed tools.
- What `ot` reports about its own use, if a report ever holds more than the README says, or is sent when the README says none is.

A vulnerability in one of the tools `ot` installs belongs to that tool's own project. If a manifest here pins a release that is known to be malicious or vulnerable, tell us and we will move or remove the pin.

## Supported versions

Fixes go into the newest release. `ot self-update` moves an installed copy to it.
