// Command sitedata prepares what the website, otinstaller.com, is built
// from: the registry as JSON, the install scripts, the signed registry index
// that copies of ot fetch and, when given a release directory, the
// downloadable release files. It lives here because it reads the registry
// with ot's own packages; the site itself is kept in a separate repository,
// checked out next to this one, and -web points at its Next.js directory.
//
//	go run ./tools/release -version 0.1.0 -license Apache-2.0 -key ~/.ot-release/release.key
//	go run ./tools/sitedata -web ../site/web -dist dist -version 0.1.0 -key ~/.ot-release/release.key
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/scan"
	"github.com/otinstaller/otinstaller/internal/sign"
)

func main() {
	web := flag.String("web", "web", "directory of the Next.js site")
	baseURL := flag.String("base-url", "https://otinstaller.com", "public URL of the site, used for links, install commands and the sitemap")
	dist := flag.String("dist", "", "directory written by tools/release; its files are published under /releases")
	version := flag.String("version", "", "version of the release in -dist, without a leading v")
	carry := flag.Bool("carry", true, "fetch the earlier releases (with -dist) and, without -key, the registry index from the live site and publish them again")
	key := flag.String("key", os.Getenv("OT_RELEASE_KEY"), "secret key file that signs the registry index (default: $OT_RELEASE_KEY); without one the live index is kept")
	carryFrom := flag.String("carry-from", "", "where the earlier releases are fetched from (default: <base-url>/releases)")
	allowUnsigned := flag.Bool("allow-unsigned", false, "with -dist: publish a release whose checksums.txt is not signed")
	flag.Parse()
	if (*dist == "") != (*version == "") {
		fmt.Fprintln(os.Stderr, "sitedata: pass -dist and -version together")
		os.Exit(1)
	}
	site := strings.TrimRight(*baseURL, "/")
	rel := releaseOpts{allowUnsigned: *allowUnsigned, keys: sign.ReleaseKeys(), http: &http.Client{}}
	idx := indexOpts{keyPath: *key, loadKey: sign.LoadSecretKey, keys: sign.ReleaseKeys(), http: rel.http, now: time.Now}
	if *carry {
		rel.carryFrom = site + "/releases"
		idx.carryFrom = site + "/registry"
		if *carryFrom != "" {
			rel.carryFrom = strings.TrimRight(*carryFrom, "/")
		}
	}
	if err := run(*web, site, *dist, *version, rel, idx); err != nil {
		fmt.Fprintln(os.Stderr, "sitedata:", err)
		os.Exit(1)
	}
}

// method is one way ot can install a tool.
type method struct {
	Method  string `json:"method"`
	Label   string `json:"label"`
	Detail  string `json:"detail"`
	Version string `json:"version,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Package string `json:"package,omitempty"`
	Image   string `json:"image,omitempty"`
	// Packages maps a system package manager to its package name.
	Packages map[string]string `json:"packages,omitempty"`
}

// tool is a manifest plus what the site would otherwise have to work out.
type tool struct {
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Homepage     string            `json:"homepage"`
	License      string            `json:"license,omitempty"`
	Categories   []string          `json:"categories"`
	Inputs       []string          `json:"inputs"`
	Unmaintained bool              `json:"unmaintained"`
	ActiveScan   bool              `json:"activeScan"`
	Notes        string            `json:"notes,omitempty"`
	Env          []registry.EnvVar `json:"env"`
	// Systems are the operating systems the tool can be installed on.
	Systems []string `json:"systems"`
	// SystemOnly marks tools installed only through the OS package manager.
	SystemOnly bool     `json:"systemOnly"`
	Methods    []method `json:"methods"`
	// ScanKinds are the `ot scan` kinds the tool takes part in; ScanDefault
	// says whether it runs without being asked for with --tools.
	ScanKinds   []string `json:"scanKinds"`
	ScanDefault bool     `json:"scanDefault"`
	// Related names the tools sharing the most categories.
	Related []string `json:"related"`
}

type scanKind struct {
	Kind     string   `json:"kind"`
	Default  []string `json:"default"`
	Optional []string `json:"optional"`
}

type site struct {
	BaseURL string `json:"baseUrl"`
	// Version is the release the site offers for download; empty in a
	// build without release files.
	Version string `json:"version"`
	// ReleaseKey is the public key releases are signed with, for the page
	// that explains how to check a download by hand.
	ReleaseKey string     `json:"releaseKey"`
	ScanKinds  []scanKind `json:"scanKinds"`
	Tools      []tool     `json:"tools"`
}

var systems = []struct{ goos, name string }{{"windows", "Windows"}, {"darwin", "macOS"}, {"linux", "Linux"}}

func joinAnd(list []string) string {
	switch len(list) {
	case 0:
		return ""
	case 1:
		return list[0]
	}
	return strings.Join(list[:len(list)-1], ", ") + " and " + list[len(list)-1]
}

func view(t *registry.Tool, all []*registry.Tool) tool {
	v := tool{
		Name: t.Name, Description: t.Description, Homepage: t.Homepage, License: t.License,
		Categories: t.Categories, Inputs: orEmpty(t.Inputs), Unmaintained: t.Status == "unmaintained",
		ActiveScan: t.ActiveScan, Notes: t.Notes, Env: t.Env,
		SystemOnly: t.Install[0].Method == registry.System,
		ScanKinds:  []string{}, Related: []string{},
	}
	if v.Env == nil {
		v.Env = []registry.EnvVar{}
	}
	for _, s := range systems {
		if _, err := t.MethodFor(s.goos, "amd64", ""); err == nil {
			v.Systems = append(v.Systems, s.name)
		} else if _, err := t.MethodFor(s.goos, "arm64", ""); err == nil {
			v.Systems = append(v.Systems, s.name)
		}
	}
	for i := range t.Install {
		m := &t.Install[i]
		out := method{Method: m.Method, Version: m.Version, Repo: m.Repo, Package: m.Package, Image: m.Image, Packages: m.Packages}
		switch m.Method {
		case registry.GitHub:
			out.Label, out.Detail = "Release binary", fmt.Sprintf("version %s from github.com/%s, verified by SHA-256", m.Version, m.Repo)
		case registry.UV:
			out.Label, out.Detail = "Python package", fmt.Sprintf("%s %s, in its own isolated environment", m.Package, m.Version)
		case registry.Source:
			out.Label, out.Detail = "Python source", fmt.Sprintf("version %s from github.com/%s, verified by SHA-256, in its own isolated environment", m.Version, m.Repo)
		case registry.Docker:
			out.Label, out.Detail = "Docker image", fmt.Sprintf("%s, with --method docker", m.Image)
		case registry.System:
			var mgrs []string
			for mgr := range m.Packages {
				mgrs = append(mgrs, mgr)
			}
			sort.Strings(mgrs)
			out.Label, out.Detail = "System package", "through "+joinAnd(mgrs)
		}
		v.Methods = append(v.Methods, out)
	}
	// A tool has one adapter entry per set of kinds it treats alike.
	for _, ad := range scan.Adapters {
		if ad.Tool == t.Name {
			v.ScanKinds = append(v.ScanKinds, ad.Kinds...)
			v.ScanDefault = v.ScanDefault || ad.Default
		}
	}
	// Related: the tools sharing the most categories.
	type scored struct {
		name string
		n    int
	}
	var rel []scored
	for _, o := range all {
		if o.Name == t.Name {
			continue
		}
		n := 0
		for _, c := range o.Categories {
			for _, mine := range t.Categories {
				if c == mine {
					n++
				}
			}
		}
		if n > 0 {
			rel = append(rel, scored{o.Name, n})
		}
	}
	sort.SliceStable(rel, func(i, j int) bool { return rel[i].n > rel[j].n })
	for i := 0; i < len(rel) && i < 6; i++ {
		v.Related = append(v.Related, rel[i].name)
	}
	return v
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func run(web, baseURL, dist, version string, rel releaseOpts, idx indexOpts) error {
	if _, err := os.Stat(filepath.Join(web, "package.json")); err != nil {
		return fmt.Errorf("%s is not the site directory: %w", web, err)
	}
	reg, err := registry.Load("", nil)
	if err != nil {
		return err
	}
	var tools []*registry.Tool
	for _, t := range reg.All() {
		if t.Name != "uv" { // a runtime ot manages, not an OSINT tool
			tools = append(tools, t)
		}
	}
	data := site{BaseURL: baseURL, Version: version, ReleaseKey: sign.ReleaseKeys()[0].String()}
	for _, t := range tools {
		data.Tools = append(data.Tools, view(t, tools))
	}
	for _, kind := range scan.Kinds {
		k := scanKind{Kind: kind, Default: []string{}, Optional: []string{}}
		for _, ad := range scan.Adapters {
			switch {
			case !ad.Supports(kind):
			case ad.Default:
				k.Default = append(k.Default, ad.Tool)
			default:
				k.Optional = append(k.Optional, ad.Tool)
			}
		}
		data.ScanKinds = append(data.ScanKinds, k)
	}

	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(web, "data"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(web, "data", "registry.json"), append(encoded, '\n'), 0o644); err != nil {
		return err
	}

	// The install scripts are served from the site itself.
	public := filepath.Join(web, "public")
	for _, script := range []string{"install.sh", "install.ps1"} {
		if err := copyFile(script, filepath.Join(public, script)); err != nil {
			return err
		}
	}

	// The registry for copies of ot to fetch (index.go). Without it they keep
	// what they have, so a failure to carry the live one only warns.
	what, err := publishIndex(context.Background(), filepath.Join(public, "registry"), idx)
	if err != nil {
		if idx.keyPath != "" {
			return err
		}
		what = "no registry index: " + err.Error()
	}
	fmt.Println(what)

	// The release being published, and the earlier ones kept next to it (releases.go).
	releases := filepath.Join(public, "releases")
	if dist == "" {
		if err := os.RemoveAll(releases); err != nil {
			return err
		}
		fmt.Printf("wrote %d tools to %s\n", len(data.Tools), web)
		return nil
	}
	rel.dist, rel.version = dist, version
	released, kept, err := publishReleases(context.Background(), releases, rel)
	if err != nil {
		return err
	}
	fmt.Printf("wrote %d tools and %d release files to %s\n", len(data.Tools), released, web)
	if len(kept) > 0 {
		fmt.Printf("kept earlier releases: %s\n", strings.Join(kept, ", "))
	}
	return nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
