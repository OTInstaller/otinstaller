# Changelog

What changed in each release of `ot`, newest first. This file starts after 0.5.0.

## 0.6.3

Released on 28 December 2026.

### Installing tools

- On Windows, `ot` asks only winget's own source for a package. winget also asked the Microsoft Store, and on a network where that connection is inspected, the store's error (0x8A15005E) failed installs of nmap, whois and ExifTool.
- When a winget install is cancelled, for example by answering No to the Windows permission prompt, `ot` says so and how to go on. It is no longer reported as a fault.

## 0.6.2

Released on 25 December 2026.

### Scanning

- An email address that holehe finds no account for is reported as nothing found. holehe ends with an error status each time, also when all went well, and `ot` took that for a failure when there were no findings.

### Installing tools

- When a package has no ready-made build for the Python `uv` chose and cannot be compiled, `ot` tries again with Python 3.13. On Windows on ARM it then tries a Python for x86-64, which Windows runs too: sherlock could not be installed there without a C compiler.
- theHarvester no longer needs `git` to install, and is installed on Python 3.13. A package it needs has no ready-made build for 3.15.
- When the system kills `uv`, `ot` tries once more with less at a time, and if that fails says what can be behind it.
- A download that antivirus software blocks, as Microsoft Defender does with httpx, is named as that, with what to do. It was an error about opening a file.
- `ot install` installs a tool again when its files are missing or empty. It said the tool was already installed, while `ot run` could not start it. `ot run` now also says how to repair a tool that will not start.
- When a system package manager fails, `ot` says what it often needs: a terminal run as administrator for Chocolatey, an `apt-get update` for apt. When there is none, `ot` says where to get the tool.

### Usage reports

- **New:** when a tool fails in a scan, the report has one word for why, worked out on your machine, and the exit code. What the tool printed is still never reported.
- **Changed:** a file that could not be opened, written or started is reported as what it is: `permission`, `in_use`, `disk_full`, `blocked` by antivirus software or a policy, or `bad_program`. These were reported as `network`. A `uv` that a signal ended is `killed`, with the signal's number, and a failed system package manager `package_manager`, with its name.
- A case that does not exist, `ot case export` without a file, and updating or running a tool that is not installed are no longer reported as faults.

## 0.6.1

Released on 24 December 2026.

### Installing tools

- When a server cannot be reached at all (no route, a name that does not resolve, a refused connection, a dead proxy), `ot install` says so once, with the server's name and what to check, and leaves alone the tools that need the same server. It used to try every tool, wait through three attempts for each, and try to install `uv` again for every Python tool.
- The same when `uv` cannot connect to the Python package index: the first Python tool says so, and the rest are not tried.
- When `uv` fails, `ot` says why in plain words under what `uv` printed: no connection, a certificate `uv` does not trust, no Python to run the tool on, a package that had to be compiled, a `uv` older than `ot` expects, a file in use, a full disk.
- sherlock is installed on Python 3.13. On a machine without Python, `uv` chose 3.15, for which a package sherlock needs has no ready-made build, so the install tried to compile it and failed where there is no C compiler.
- An install of several tools ends with one line that names the ones that failed and one that names the ones not tried, where it ended with `error:` and the same names again.

### Usage reports

- **Changed:** a failure has the same `error_type` every time. It was worked out from the words of the error message, which for a failed install hold what `uv` printed: the same failed build was `network` when `uv` had downloaded a package on the way and `subprocess` when it had not. It is now worked out from what the error is.
- **Changed:** a failed `uv` is reported with one word for why, worked out on your machine from what `uv` printed: `network`, `tls`, `python_missing`, `build_failed`, `unsatisfiable`, `permission`, `in_use`, `disk_full`, `uv_usage`, or `subprocess`. `error_chain` also names the step, such as `uv-tool-install` or `uv-venv`. What `uv` printed is still never reported.
- **Changed:** one cause is reported once. A run that could not reach GitHub reported a failure for every tool, one for `uv` for every Python tool, and one more for the command. It now reports the first.
- A command that failed because of how it was called (`ot scan` with no target or one `ot` cannot read, a tool that does not scan that kind, `ot install` with no names and no terminal, a category or a list file that does not exist) is reported as `usage`, and a name `ot` does not know as `validation`. These were reported as `Error`, with nothing to tell them from a fault of `ot`'s.
- `ot install` of names `ot` does not know reported that the command failed and not why. It now does.

### Releases and installing `ot`

- `ot` is built with Go 1.27.5. Go 1.27.4, which 0.6.0 was built with, has two known vulnerabilities in `net/http` (GO-2026-7051 and GO-2026-7052), which `ot` uses.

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
