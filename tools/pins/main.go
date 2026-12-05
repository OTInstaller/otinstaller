// Command pins finds the tools whose pinned version is behind upstream's
// newest release and, with -write, moves the pins in the manifests.
//
//	go run ./tools/pins                 # report only
//	go run ./tools/pins -write          # rewrite the manifests that are behind
//	go run ./tools/pins -write sherlock # only these tools
//
// It changes text, not YAML structure, so a manifest keeps its comments and
// layout. A pinned SHA-256 is replaced by the hash of the new download. It
// does not decide that a bump is good: `ot registry check` and the install
// test do that, and a person reads the pull request.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/registry"
)

func main() {
	dir := flag.String("dir", "internal/registry/manifests", "directory of manifests")
	write := flag.Bool("write", false, "rewrite the manifests that are behind")
	summary := flag.String("summary", "", "also write the report, as Markdown, to this file")
	flag.Parse()

	env := backend.NewEnv()
	bumps, problems, err := run(context.Background(), env, *dir, flag.Args(), *write)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pins:", err)
		os.Exit(1)
	}
	report := markdown(bumps, problems, *write)
	fmt.Print(report)
	if *summary != "" {
		if err := os.WriteFile(*summary, []byte(report), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "pins:", err)
			os.Exit(1)
		}
	}
}

// bump is one pin that is behind.
type bump struct {
	Tool, Method, From, To string
	// Source is where the new release can be read about.
	Source string
}

// run looks every manifest up and returns the pins that are behind, and
// the tools that could not be looked up or rewritten.
func run(ctx context.Context, env *backend.Env, dir string, only []string, write bool) (bumps []bump, problems []string, err error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(files)
	wanted := map[string]bool{}
	for _, name := range only {
		wanted[name] = true
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		tool, err := registry.Parse(data)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		if len(wanted) > 0 && !wanted[tool.Name] {
			continue
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		changed := false
		// A version shared by two methods (a release and its Docker image) is moved once.
		moved := map[string]bool{}
		for i := range tool.Install {
			m := &tool.Install[i]
			if m.Version == "" || moved[m.Version] {
				continue
			}
			b, err := backend.For(m.Method, env)
			if err != nil {
				return nil, nil, err
			}
			latest, err := b.Latest(ctx, m)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: could not find the newest %s release: %v", tool.Name, m.Method, err))
				continue
			}
			if latest == "" || !plainVersion(latest) || !registry.VersionLess(m.Version, latest) {
				continue
			}
			bp := bump{Tool: tool.Name, Method: m.Method, From: m.Version, To: latest, Source: source(env, m)}
			if write {
				next, err := rewrite(ctx, env, text, m, latest)
				if err != nil {
					problems = append(problems, fmt.Sprintf("%s: %s → %s was not written: %v", tool.Name, m.Version, latest, err))
					continue
				}
				text, changed = next, true
			}
			moved[m.Version] = true
			bumps = append(bumps, bp)
		}
		if !changed {
			continue
		}
		// What is written must still be a manifest ot accepts.
		if _, err := registry.Parse([]byte(text)); err != nil {
			problems = append(problems, fmt.Sprintf("%s: the rewritten manifest is not valid, so it was left alone: %v", tool.Name, err))
			bumps = dropTool(bumps, tool.Name)
			continue
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return nil, nil, err
		}
	}
	return bumps, problems, nil
}

func dropTool(bumps []bump, tool string) []bump {
	kept := bumps[:0]
	for _, b := range bumps {
		if b.Tool != tool {
			kept = append(kept, b)
		}
	}
	return kept
}

var plainRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// plainVersion reports whether v is only numbers and dots. A release
// candidate or a tag in another scheme is never moved to automatically.
func plainVersion(v string) bool { return plainRE.MatchString(v) }

// source is the page that describes a method's releases.
func source(env *backend.Env, m *registry.Method) string {
	switch {
	case m.Repo != "":
		return "https://github.com/" + m.Repo + "/releases"
	case m.Package != "":
		return "https://pypi.org/project/" + m.Package + "/#history"
	}
	return ""
}

// rewrite returns the manifest text with one method's pin moved to latest.
func rewrite(ctx context.Context, env *backend.Env, text string, m *registry.Method, latest string) (string, error) {
	// Every `version:` line that holds the old pin, quoted or not.
	line := regexp.MustCompile(`(?m)^(\s*version:\s*"?)` + regexp.QuoteMeta(m.Version) + `("?\s*(#.*)?)$`)
	if !line.MatchString(text) {
		return "", fmt.Errorf("found no `version: %s` line", m.Version)
	}
	text = line.ReplaceAllString(text, "${1}"+latest+"${2}")

	// A source install pins the hash of the tag's archive.
	if m.SourceSHA256 != "" {
		sum, err := hashOf(ctx, env.HTTP, backend.SourceURL(env.GitHubURL, m, latest))
		if err != nil {
			return "", err
		}
		if strings.Count(text, m.SourceSHA256) != 1 {
			return "", fmt.Errorf("the pinned source hash appears %d times", strings.Count(text, m.SourceSHA256))
		}
		text = strings.Replace(text, m.SourceSHA256, sum, 1)
	}

	// A hash pinned for the old version says nothing about the new one.
	for platform, old := range m.SHA256 {
		asset, ok := m.Assets[platform]
		if !ok {
			return "", fmt.Errorf("sha256 is pinned for %s, which has no asset", platform)
		}
		url := fmt.Sprintf("%s/%s/releases/download/%s%s/%s", env.GitHubURL, m.Repo, m.TagPrefix, latest, registry.Expand(asset, latest))
		sum, err := hashOf(ctx, env.HTTP, url)
		if err != nil {
			return "", err
		}
		if strings.Count(text, old) != 1 {
			return "", fmt.Errorf("the pinned hash for %s appears %d times", platform, strings.Count(text, old))
		}
		text = strings.Replace(text, old, sum, 1)
	}
	return text, nil
}

// hashOf downloads url and returns its SHA-256.
func hashOf(ctx context.Context, client *http.Client, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ot-pins")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	h := sha256.New()
	if _, err := io.Copy(h, resp.Body); err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// markdown is the report, for the terminal and for a pull request.
func markdown(bumps []bump, problems []string, wrote bool) string {
	var b strings.Builder
	switch {
	case len(bumps) == 0:
		b.WriteString("Every pinned version is the newest release.\n")
	default:
		verb := "behind"
		if wrote {
			verb = "moved"
		}
		fmt.Fprintf(&b, "%d pinned version(s) %s:\n\n| Tool | Method | From | To | Releases |\n|---|---|---|---|---|\n", len(bumps), verb)
		for _, x := range bumps {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", x.Tool, x.Method, x.From, x.To, x.Source)
		}
	}
	if len(problems) > 0 {
		b.WriteString("\nNot done:\n\n")
		for _, p := range problems {
			b.WriteString("- " + p + "\n")
		}
	}
	return b.String()
}
