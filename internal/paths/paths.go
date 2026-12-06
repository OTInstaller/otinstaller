// Package paths resolves where ot keeps its files.
package paths

import (
	"os"
	"path/filepath"
)

// Home is the root of everything ot writes. OT_HOME overrides the default
// of ~/.ot.
func Home() string {
	if v := os.Getenv("OT_HOME"); v != "" {
		return filepath.Clean(v)
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ".ot"
	}
	return filepath.Join(h, ".ot")
}

// Tools holds one directory per tool installed from a release archive.
func Tools() string { return filepath.Join(Home(), "tools") }

// ToolDir is the install directory for one version of one tool.
func ToolDir(name, version string) string { return filepath.Join(Tools(), name, version) }

// Bin holds the shims users can put on PATH.
func Bin() string { return filepath.Join(Home(), "bin") }

// UVTools and UVBin isolate Python tools from the user's own uv tools.
func UVTools() string { return filepath.Join(Home(), "uv", "tools") }
func UVBin() string   { return filepath.Join(Home(), "uv", "bin") }

// Cache holds in-flight downloads.
func Cache() string { return filepath.Join(Home(), "cache") }

// Registry holds user-supplied manifests that add to or override the built-in ones.
func Registry() string { return filepath.Join(Home(), "registry") }

// RegistryIndex keeps the newest registry fetched from otinstaller.com,
// with its signature and when it was last looked for.
func RegistryIndex() string { return filepath.Join(Home(), "registry-index") }

// State is the record of what is installed.
func State() string { return filepath.Join(Home(), "state.json") }

// Keys is the file holding stored API keys.
func Keys() string { return filepath.Join(Home(), "keys.json") }

// Telemetry holds the choice made with `ot telemetry`.
func Telemetry() string { return filepath.Join(Home(), "telemetry.json") }

// TelemetryQueue holds the usage reports that have not been sent yet, one
// to a line. `ot telemetry show` prints it.
func TelemetryQueue() string { return filepath.Join(Home(), "telemetry-queue.jsonl") }

// UpdateCheck remembers the newest release of ot seen, so it is looked up
// at most once a day.
func UpdateCheck() string { return filepath.Join(Home(), "update-check.json") }

// Cases holds saved scan reports, one directory per case.
func Cases() string { return filepath.Join(Home(), "cases") }
