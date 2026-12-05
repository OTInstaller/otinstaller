package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otinstaller/otinstaller/internal/backend"
)

const oldHash = "1111111111111111111111111111111111111111111111111111111111111111"

// One manifest of each kind the tool has to rewrite.
var manifests = map[string]string{
	// A release with a checksum file, and its Docker image at the same version.
	"probe.yaml": `name: probe
description: A release with a checksum file
homepage: https://example.com/probe
license: MIT
categories: [test]
install:
  - method: github
    repo: acme/probe
    version: "1.2.0" # pinned
    tag_prefix: v
    bin: probe
    checksums: "checksums.txt"
    assets:
      linux/amd64: "probe_{version}_linux_amd64.zip"
  - method: docker
    image: acme/probe
    version: "1.2.0"
`,
	// A release with no checksum file: the hash is pinned and must follow.
	"hashed.yaml": `name: hashed
description: A release whose hash is pinned
homepage: https://example.com/hashed
license: MIT
categories: [test]
install:
  - method: github
    repo: acme/hashed
    version: 3.0
    bin: hashed
    assets:
      linux/amd64: "hashed-{version}-linux"
    sha256:
      linux/amd64: ` + oldHash + `
`,
	"python.yaml": `name: python
description: A Python package
homepage: https://example.com/python
license: MIT
categories: [test]
install:
  - method: uv
    package: pythontool
    version: "0.9.1"
    bin: pythontool
`,
	// Upstream's newest is a release candidate: never moved to on its own.
	"candidate.yaml": `name: candidate
description: Upstream's newest release is a candidate
homepage: https://example.com/candidate
license: MIT
categories: [test]
install:
  - method: uv
    package: candidate
    version: "1.0.0"
    bin: candidate
`,
	"current.yaml": `name: current
description: Already at the newest release
homepage: https://example.com/current
license: MIT
categories: [test]
install:
  - method: uv
    package: current
    version: "2.0.0"
    bin: current
`,
	// Upstream cannot be reached for this one.
	"gone.yaml": `name: gone
description: Its repository is gone
homepage: https://example.com/gone
license: MIT
categories: [test]
install:
  - method: github
    repo: acme/gone
    version: "1.0.0"
    tag_prefix: v
    bin: gone
    checksums: "checksums.txt"
    assets:
      linux/amd64: "gone.zip"
`,
}

var newHashedAsset = []byte("the 3.1 build of hashed")

func setup(t *testing.T) (dir string, env *backend.Env) {
	t.Helper()
	dir = t.TempDir()
	for name, body := range manifests {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	latest := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) })
	}
	latest("/repos/acme/probe/releases/latest", `{"tag_name":"v1.10.0"}`)
	latest("/repos/acme/hashed/releases/latest", `{"tag_name":"3.1"}`)
	latest("/pypi/pythontool/json", `{"info":{"version":"0.10.0"}}`)
	latest("/pypi/candidate/json", `{"info":{"version":"1.1.0rc1"}}`)
	latest("/pypi/current/json", `{"info":{"version":"2.0.0"}}`)
	mux.HandleFunc("/acme/hashed/releases/download/3.1/hashed-3.1-linux", func(w http.ResponseWriter, _ *http.Request) { w.Write(newHashedAsset) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	env = backend.NewEnv()
	env.GitHubURL, env.GitHubAPI, env.PyPIURL = srv.URL, srv.URL, srv.URL
	env.Stderr = &bytes.Buffer{}
	env.RetryWait = 0
	return dir, env
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReportChangesNothing(t *testing.T) {
	dir, env := setup(t)
	bumps, problems, err := run(context.Background(), env, dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range bumps {
		got = append(got, b.Tool+" "+b.From+"→"+b.To)
	}
	if strings.Join(got, ", ") != "hashed 3.0→3.1, probe 1.2.0→1.10.0, python 0.9.1→0.10.0" {
		t.Errorf("bumps = %v", got)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "gone") {
		t.Errorf("problems = %v; want one, about gone", problems)
	}
	for name, body := range manifests {
		if read(t, dir, name) != body {
			t.Errorf("%s was changed by a report", name)
		}
	}
}

func TestWriteMovesThePins(t *testing.T) {
	dir, env := setup(t)
	if _, _, err := run(context.Background(), env, dir, nil, true); err != nil {
		t.Fatal(err)
	}

	// Both methods move, the comment and the quoting stay, nothing else changes.
	want := strings.ReplaceAll(manifests["probe.yaml"], `"1.2.0"`, `"1.10.0"`)
	if got := read(t, dir, "probe.yaml"); got != want {
		t.Errorf("probe.yaml:\n%s\nwant:\n%s", got, want)
	}

	// The pinned hash is the hash of the new download.
	h := sha256.Sum256(newHashedAsset)
	want = strings.Replace(strings.Replace(manifests["hashed.yaml"], "version: 3.0", "version: 3.1", 1), oldHash, hex.EncodeToString(h[:]), 1)
	if got := read(t, dir, "hashed.yaml"); got != want {
		t.Errorf("hashed.yaml:\n%s\nwant:\n%s", got, want)
	}

	if got := read(t, dir, "python.yaml"); !strings.Contains(got, `version: "0.10.0"`) {
		t.Errorf("python.yaml was not moved:\n%s", got)
	}
	for _, name := range []string{"candidate.yaml", "current.yaml", "gone.yaml"} {
		if read(t, dir, name) != manifests[name] {
			t.Errorf("%s was changed", name)
		}
	}
}

func TestWriteOnlyTheToolsNamed(t *testing.T) {
	dir, env := setup(t)
	bumps, _, err := run(context.Background(), env, dir, []string{"python"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(bumps) != 1 || bumps[0].Tool != "python" {
		t.Errorf("bumps = %+v", bumps)
	}
	if read(t, dir, "probe.yaml") != manifests["probe.yaml"] {
		t.Error("probe.yaml was changed though only python was named")
	}
}

func TestAHashThatCannotBeFetchedLeavesTheManifest(t *testing.T) {
	dir, env := setup(t)
	// The new download is missing: the version must not move without its hash.
	os.WriteFile(filepath.Join(dir, "hashed.yaml"), []byte(strings.Replace(manifests["hashed.yaml"], "hashed-{version}-linux", "renamed-{version}-linux", 1)), 0o644)
	before := read(t, dir, "hashed.yaml")
	bumps, problems, err := run(context.Background(), env, dir, []string{"hashed"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(bumps) != 0 || len(problems) != 1 || !strings.Contains(problems[0], "was not written") {
		t.Errorf("bumps = %v, problems = %v", bumps, problems)
	}
	if read(t, dir, "hashed.yaml") != before {
		t.Error("the manifest was changed")
	}
}

func TestReportText(t *testing.T) {
	out := markdown([]bump{{Tool: "probe", Method: "github", From: "1.2.0", To: "1.10.0", Source: "https://github.com/acme/probe/releases"}}, []string{"gone: no"}, true)
	for _, want := range []string{"1 pinned version(s) moved", "| probe | github | 1.2.0 | 1.10.0 |", "- gone: no"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if out := markdown(nil, nil, false); !strings.Contains(out, "newest release") {
		t.Errorf("empty report = %q", out)
	}
}
