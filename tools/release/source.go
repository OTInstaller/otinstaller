package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// What makes a release the same files wherever it is built.
//
// A release is built from a commit, not from the directory it is run in:
// the commit is unpacked into an empty directory and built there, with the
// Go release that go.mod names and with settings of ours, not the
// machine's. So two people who build the same version of the same commit,
// on any system, get the same archives and the same checksums.txt, and
// anyone can check a published release against its source with -verify.

// commit is the commit a release is built from.
type commit struct {
	// hash is the full commit id.
	hash string
	// time is when it was made, in seconds since 1970.
	time string
	// changed lists what the directory holds that the commit does not:
	// edited files and new ones. None of it is built.
	changed []string
}

// exportCommit unpacks the commit checked out in repo into dir.
//
// It asks git for the files as they are stored, so a checkout that turned
// line endings into CRLF, as Git for Windows does by default, still builds
// the bytes every other machine builds. That matters for more than the
// README: the tool manifests are compiled into ot.
func exportCommit(repo, dir string) (commit, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
	out, err := git("log", "-1", "--format=%H %ct")
	if err != nil {
		return commit{}, fmt.Errorf("finding the commit to release: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 || len(f[0]) < 40 || strings.Trim(f[1], "0123456789") != "" {
		return commit{}, fmt.Errorf("git gave %q as the commit being released", strings.TrimSpace(string(out)))
	}
	c := commit{hash: f[0], time: f[1]}

	status, err := git("status", "--porcelain")
	if err != nil {
		return commit{}, err
	}
	for _, line := range strings.Split(string(status), "\n") {
		if len(line) > 3 {
			c.changed = append(c.changed, strings.TrimSpace(line[3:]))
		}
	}

	src, err := git("-c", "core.autocrlf=false", "-c", "core.eol=lf", "archive", "--format=tar", c.hash)
	if err != nil {
		return commit{}, err
	}
	tr := tar.NewReader(bytes.NewReader(src))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return commit{}, fmt.Errorf("reading the commit's files: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if !filepath.IsLocal(h.Name) {
			return commit{}, fmt.Errorf("the commit holds a file outside the repository: %q", h.Name)
		}
		to := filepath.Join(dir, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(to, 0o755); err != nil {
				return commit{}, err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				return commit{}, err
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				return commit{}, err
			}
			if err := os.WriteFile(to, data, 0o644); err != nil {
				return commit{}, err
			}
		default:
			// A link would be followed on one system and not on another.
			return commit{}, fmt.Errorf("%s is neither a file nor a directory; a release cannot be built from it", h.Name)
		}
	}
	return c, nil
}

// toolchain is the Go release a go.mod file asks for, as GOTOOLCHAIN names
// it: "go1.27.4". A toolchain line wins over the go line.
func toolchain(gomod []byte) (string, error) {
	var fromGo string
	sc := bufio.NewScanner(bytes.NewReader(gomod))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		switch f[0] {
		case "toolchain":
			return f[1], nil
		case "go":
			fromGo = "go" + f[1]
		}
	}
	// "go 1.27" names a language version, which more than one release has.
	if strings.Count(fromGo, ".") < 2 {
		return "", fmt.Errorf("go.mod does not name one Go release (its go line gives %q); a release needs one, such as go 1.27.4", strings.TrimPrefix(fromGo, "go"))
	}
	return fromGo, nil
}

// kept are the settings that say where Go fetches modules from and where it
// keeps them. They cannot change what is built, since go.sum fixes every
// module's contents, and a machine may need its own.
var kept = []string{"GOPATH", "GOMODCACHE", "GOCACHE", "GOPROXY", "GOSUMDB", "GOPRIVATE", "GONOPROXY", "GONOSUMDB", "GOINSECURE"}

// goSettings reads the kept settings from the go command, which knows the
// ones set in its configuration file as well as in the environment.
func goSettings() (map[string]string, error) {
	out, err := exec.Command("go", append([]string{"env", "-json"}, kept...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("asking go for its settings: %w", err)
	}
	settings := map[string]string{}
	if err := json.Unmarshal(out, &settings); err != nil {
		return nil, fmt.Errorf("reading go's settings: %w", err)
	}
	return settings, nil
}

// buildEnv is the environment one platform's build runs in. Every Go
// setting that reaches the compiled program is given here, so none is taken
// from the machine: base is the machine's environment, settings its kept
// ones.
func buildEnv(base []string, settings map[string]string, goos, goarch, toolchain string) []string {
	var env []string
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		if strings.HasPrefix(name, "GO") || strings.HasPrefix(name, "CGO_") {
			continue
		}
		env = append(env, kv)
	}
	names := make([]string, 0, len(settings))
	for name := range settings {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if settings[name] != "" {
			env = append(env, name+"="+settings[name])
		}
	}
	return append(env,
		// No configuration file: `go env -w GOFLAGS=...` on one machine
		// must not reach a release.
		"GOENV=off",
		"GOFLAGS=-mod=readonly",
		"GOWORK=off",
		"GOTOOLCHAIN="+toolchain,
		"GOOS="+goos,
		"GOARCH="+goarch,
		"CGO_ENABLED=0",
		// The oldest processors Go supports, which are its defaults.
		"GOAMD64=v1",
		"GOARM64=v8.0",
	)
}

// buildArgs are the arguments of one platform's build. -trimpath keeps the
// directory out of the program and -buildvcs=false the state of the
// checkout; the commit is the one that was unpacked.
func buildArgs(version, serial, serialVar, out string) []string {
	return []string{"build", "-trimpath", "-buildvcs=false",
		"-ldflags", "-s -w -X main.version=" + version + " -X " + serialVar + "=" + serial,
		"-o", out, "./cmd/ot"}
}

// checksumList reads a checksums.txt: file name to SHA-256.
func checksumList(list []byte) map[string]string {
	sums := map[string]string{}
	for _, line := range strings.Split(string(list), "\n") {
		if f := strings.Fields(line); len(f) == 2 && len(f[0]) == 64 {
			sums[strings.TrimPrefix(f[1], "*")] = strings.ToLower(f[0])
		}
	}
	return sums
}

// fetchList reads a checksums.txt from a file or an https address.
func fetchList(from string) ([]byte, error) {
	if !strings.HasPrefix(from, "https://") && !strings.HasPrefix(from, "http://") {
		return os.ReadFile(from)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(from)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", from, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// compare sets what was built beside a published list and returns one line
// per file, and how many files are not the same.
func compare(built, published map[string]string) (lines []string, differ int) {
	names := make([]string, 0, len(built))
	for name := range built {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		switch want, ok := published[name]; {
		case !ok:
			lines = append(lines, "missing  "+name+": the published list does not have it")
			differ++
		case want != built[name]:
			lines = append(lines, "differs  "+name+": built "+built[name]+", published "+want)
			differ++
		default:
			lines = append(lines, "same     "+name)
		}
	}
	// A file that was published and cannot be built is as much a difference.
	extra := make([]string, 0)
	for name := range published {
		if _, ok := built[name]; !ok {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		lines = append(lines, "extra    "+name+": published, and not something this source builds")
		differ++
	}
	return lines, differ
}
