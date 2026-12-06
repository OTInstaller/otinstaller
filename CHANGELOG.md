# Changelog

What changed in each release of `ot`, newest first. This file starts after 0.5.0.

## Unreleased

Nothing yet.

## 0.6.0

Released on 6 December 2026.

### Scanning

- `ot scan` takes two more kinds of target, an IP address and a URL, and seven more tools: dnsx, checkdmarc, ipinfo, cdncheck, httpx, tlsx and wafw00f. A domain scan now reads DNS records, SPF, DMARC and DNSSEC.
- The kind is read from the target's form, so `ot scan jane@example.com` works as it is. Naming the kind first still works, and settles a form that fits two.
- Several targets in one run, from the command line or from `--file`.
- `--pivot` also scans the email addresses, IP addresses and related host names a scan found, and marks each such scan with the one that led to it.
- `ot case diff` shows what changed between two scans of a target.
- Reports can be written as Markdown: `-o report.md`, and `ot case export`.
- Tools that connect to the target (httpx, tlsx, wafw00f) are defaults only for a URL.
- A scan drops a finding that has no value, and a tool whose output could not be read is marked `unreadable` in the JSON report.

### Through a proxy or Tor

- `ot run`, `ot scan` and `ot mcp` take `--proxy <url>` and `--tor`; `OT_PROXY` sets the same. With a proxy set, `ot` starts a tool only if it has checked how that tool takes a proxy. Any other tool is refused or left out of the scan, as is one installed with Docker, so nothing goes around the proxy unnoticed. The README lists the tools that run through one.
- holehe is installed with the package it needs for SOCKS. A copy installed by an earlier `ot` lacks it: `ot install holehe --force`.

### MCP

- Four more tools: `save_to_case`, `list_cases`, `get_case` and `case_changes`. A scan returns a `scan_id` that `save_to_case` takes.
- Tools carry a title and hints (read-only, additive, reaches the network) for clients that use them, long scans report progress, and results are also returned as structured content. The newest protocol revision offered is 2025-11-25.
- **Changed:** `list_tools` returns an object, `{"tools": [...]}`, where it returned a bare list. A client that read the list directly needs the one-line change.

### Installing tools

- `ot install tool@version` gives one tool a version.
- `ot install --category <name>` installs every tool of a category.
- `ot list --lock` prints the installed tools with their versions, and `ot install --from <file>` installs from such a list: the same tools at the same versions on another machine.
- `ot list --names` prints the names alone.

### Usage reports

- **Changed:** `ot` now reports how it is used from its other commands too, where only `ot mcp` did: which commands ran and whether they worked, which tools were installed, updated and removed, how each tool did in a scan, which installed tools no longer start, and where `ot` itself crashed. A report never holds a target, an argument, a flag's value, a path, any output or an error message. The README's "What ot reports" lists every field.
- **Changed:** every report, those of `ot mcp` included, carries a random id for this copy of `ot`, so that installs can be counted and told apart. It is made of random bits alone, is kept in `~/.ot/telemetry.json` and shown by `ot telemetry`, and `ot telemetry off` deletes it. Reports up to 0.5.0 carried only an id that lasted one conversation.
- The first run after this change says so once, on stderr, and reports nothing itself. `ot telemetry off`, `OT_TELEMETRY=off` and `DO_NOT_TRACK=1` turn reports off as before, and a choice already made with `ot telemetry off` still holds.
- A run asked to use a proxy or Tor reports nothing, and that now includes `ot mcp`.
- `ot telemetry show` prints the reports that are waiting to be sent.
- `ot telemetry off` holds for an `ot mcp` server that is already running.

### Releases and installing `ot`

- `ot` is built with Go 1.27.4. Releases up to 0.5.0 were built with Go 1.27.0, which has known vulnerabilities in parts of the standard library that `ot` uses (`net/http`, `crypto/tls`, `crypto/x509`, `html/template`).
- A release is built from a commit and is the same files on every system. `go run ./tools/release -version <v> -verify <checksums.txt>` builds a version again and compares it with the published checksums, so anyone can check a release against its source. This holds for releases after 0.5.0.
- `install.sh` and `install.ps1` check the signature on a release's checksum list where minisign is installed. `OT_REQUIRE_SIGNATURE=1` makes them install nothing unless it was checked.

### For contributors

- CI runs `staticcheck` for each platform's code and `govulncheck`, builds every release target on Linux, macOS and Windows, and fails if the three differ.
- `FuzzParsers` fuzzes every scan parser, and `tools/canary` runs real scans against safe targets. A weekly workflow runs both.
