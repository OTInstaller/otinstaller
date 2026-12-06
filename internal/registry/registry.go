// Package registry loads and queries tool manifests.
//
// A manifest is one YAML file per tool. The built-in set is embedded in the
// binary; files in the user's registry directory add to it or override it.
package registry

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed manifests/*.yaml
var embedded embed.FS

// Install method names.
const (
	GitHub = "github"
	UV     = "uv"
	Docker = "docker"
	System = "system"
	Source = "source"
)

// Tool is one manifest.
type Tool struct {
	Name        string   `yaml:"name" json:"name"`
	Description string   `yaml:"description" json:"description"`
	Homepage    string   `yaml:"homepage" json:"homepage"`
	License     string   `yaml:"license" json:"license,omitempty"`
	Categories  []string `yaml:"categories" json:"categories"`
	// Inputs are the kinds of target the tool accepts (username, email,
	// domain, ...). Phase 2 uses these to route `ot scan`.
	Inputs []string `yaml:"inputs" json:"inputs,omitempty"`
	// Status is "active" (default) or "unmaintained".
	Status string `yaml:"status" json:"status"`
	// ActiveScan marks tools that send traffic to the target, which needs
	// the target owner's permission.
	ActiveScan bool `yaml:"active_scan" json:"active_scan,omitempty"`
	// VersionArgs make the tool print its version; `ot doctor` uses them.
	VersionArgs []string `yaml:"version_args" json:"version_args,omitempty"`
	// VersionExit is the exit status the version command ends with when it
	// is not 0: a few tools print their version and exit 1.
	VersionExit int    `yaml:"version_exit" json:"version_exit,omitempty"`
	Notes       string `yaml:"notes" json:"notes,omitempty"`
	// Env lists the environment variables the tool reads API keys from.
	// `ot keys` stores them and `ot run` passes them to this tool only.
	Env []EnvVar `yaml:"env" json:"env,omitempty"`
	// Install lists the ways to install the tool, in order of preference.
	Install []Method `yaml:"install" json:"install"`
}

// EnvVar is an environment variable a tool reads.
type EnvVar struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description,omitempty"`
}

// Method is one way to install a tool.
type Method struct {
	Method string `yaml:"method" json:"method"`
	// Version is the release the registry pins.
	Version string `yaml:"version" json:"version,omitempty"`
	// Bin is the executable name, without ".exe".
	Bin string `yaml:"bin" json:"bin,omitempty"`
	// Platforms restricts the method to some operating systems.
	Platforms []string `yaml:"platforms" json:"platforms,omitempty"`

	// github: Repo is "owner/name". Assets maps "os/arch" to the release
	// asset; Checksums names the release's checksum file. All three accept
	// {version}. uv methods installed from git also set Repo, so that
	// `ot update --latest` can find new releases.
	Repo      string            `yaml:"repo" json:"repo,omitempty"`
	TagPrefix string            `yaml:"tag_prefix" json:"tag_prefix,omitempty"`
	Assets    map[string]string `yaml:"assets" json:"assets,omitempty"`
	Checksums string            `yaml:"checksums" json:"checksums,omitempty"`
	// ArchiveBin names the executable inside the archive when it differs
	// from Bin. It accepts {version}, {os} and {arch}.
	ArchiveBin string `yaml:"archive_bin" json:"archive_bin,omitempty"`
	// SHA256 pins the hash of each asset of the pinned version, keyed like
	// Assets. It is required when the release has no checksum file.
	SHA256 map[string]string `yaml:"sha256" json:"sha256,omitempty"`

	// uv: Package is the PyPI project. Spec overrides the requirement
	// passed to uv (for example a git URL) and accepts {version}.
	Package string `yaml:"package" json:"package,omitempty"`
	Spec    string `yaml:"spec" json:"spec,omitempty"`
	Python  string `yaml:"python" json:"python,omitempty"`
	// With lists extra packages installed into the tool's environment.
	With []string `yaml:"with" json:"with,omitempty"`

	// source: a Python tool published only as source. Repo and Version
	// name the tag whose archive is downloaded; SourceSHA256 is that
	// archive's hash; Entry is the script to run and Requirements the file
	// of dependencies (default requirements.txt), both relative to the
	// repository root. Python and With apply as for uv.
	SourceSHA256 string `yaml:"source_sha256" json:"source_sha256,omitempty"`
	Entry        string `yaml:"entry" json:"entry,omitempty"`
	Requirements string `yaml:"requirements" json:"requirements,omitempty"`
	// BuildConstraints limit the packages used to build a dependency from
	// source where no prebuilt one exists, such as "cython<3" for an old
	// PyYAML.
	BuildConstraints []string `yaml:"build_constraints" json:"build_constraints,omitempty"`

	// docker: Image without a tag; Tag defaults to "{version}". RunArgs are
	// added to `docker run` and accept {cwd}.
	Image   string   `yaml:"image" json:"image,omitempty"`
	Tag     string   `yaml:"tag" json:"tag,omitempty"`
	RunArgs []string `yaml:"run_args" json:"run_args,omitempty"`

	// system: Packages maps a package manager to its package name.
	Packages map[string]string `yaml:"packages" json:"packages,omitempty"`
	// Dirs are directories to look in for a package that does not put its
	// program on PATH, as some Windows installers do not. ${VAR} is replaced
	// from the environment.
	Dirs []string `yaml:"dirs" json:"dirs,omitempty"`
}

// Expand replaces {version} in a manifest template.
func Expand(tmpl, version string) string {
	return strings.ReplaceAll(tmpl, "{version}", version)
}

// managers lists the package managers ot knows per operating system, in
// order of preference.
var managers = map[string][]string{
	"windows": {"winget", "scoop", "choco"},
	"darwin":  {"brew"},
	"linux":   {"apt", "dnf", "pacman", "apk", "brew"},
}

// ManagersFor returns the package managers ot can drive on an OS.
func ManagersFor(goos string) []string { return managers[goos] }

// Supports reports whether the method can work on the platform at all. It
// does not check that prerequisites such as Docker are installed.
func (m *Method) Supports(goos, goarch string) bool {
	if len(m.Platforms) > 0 && !contains(m.Platforms, goos) {
		return false
	}
	switch m.Method {
	case GitHub:
		_, ok := m.Assets[goos+"/"+goarch]
		return ok
	case System:
		for _, mgr := range ManagersFor(goos) {
			if m.Packages[mgr] != "" {
				return true
			}
		}
		return false
	}
	return true
}

// MethodFor picks the install method for a platform. If want is empty it is
// the first method the platform supports.
func (t *Tool) MethodFor(goos, goarch, want string) (*Method, error) {
	var names []string
	for i := range t.Install {
		m := &t.Install[i]
		names = append(names, m.Method)
		if want != "" && m.Method != want {
			continue
		}
		if m.Supports(goos, goarch) {
			return m, nil
		}
		if want != "" {
			return nil, fmt.Errorf("%s cannot be installed with %s on %s/%s", t.Name, want, goos, goarch)
		}
	}
	if want != "" {
		return nil, fmt.Errorf("%s has no %q install method (available: %s)", t.Name, want, strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("%s has no install method for %s/%s", t.Name, goos, goarch)
}

var (
	nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	envRE  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// Validate checks a manifest for the mistakes that would otherwise surface
// as a confusing failure at install time.
func (t *Tool) Validate() error {
	if !nameRE.MatchString(t.Name) {
		return fmt.Errorf("name %q must be lowercase letters, digits, '.', '_' or '-'", t.Name)
	}
	if t.Description == "" {
		return errors.New("description is required")
	}
	switch t.Status {
	case "active", "unmaintained":
	default:
		return fmt.Errorf("status %q must be active or unmaintained", t.Status)
	}
	for _, e := range t.Env {
		if !envRE.MatchString(e.Name) {
			return fmt.Errorf("env name %q must be capitals, digits and underscores", e.Name)
		}
	}
	if len(t.Install) == 0 {
		return errors.New("at least one install method is required")
	}
	for i := range t.Install {
		m := &t.Install[i]
		if err := m.validate(); err != nil {
			return fmt.Errorf("install[%d] (%s): %w", i, m.Method, err)
		}
	}
	return nil
}

func (m *Method) validate() error {
	need := func(field, value string) error {
		if value == "" {
			return fmt.Errorf("%s is required", field)
		}
		return nil
	}
	switch m.Method {
	case GitHub:
		if !strings.Contains(m.Repo, "/") {
			return errors.New("repo must be owner/name")
		}
		if len(m.Assets) == 0 {
			return errors.New("assets is required")
		}
		// A release archive is executed as-is, so it is never installed
		// without something to verify it against: the release's checksum
		// file, or a hash pinned here for every asset.
		if m.Checksums == "" {
			for platform := range m.Assets {
				if len(m.SHA256[platform]) != 64 {
					return fmt.Errorf("without a checksums file, sha256 needs a 64-character hash for %s", platform)
				}
			}
		}
		return errors.Join(need("version", m.Version), need("bin", m.Bin))
	case UV:
		return errors.Join(need("version", m.Version), need("bin", m.Bin), need("package", m.Package))
	case Source:
		if !strings.Contains(m.Repo, "/") {
			return errors.New("repo must be owner/name")
		}
		if len(m.SourceSHA256) != 64 {
			return errors.New("source_sha256 needs the 64-character hash of the tag's source archive")
		}
		for _, p := range []string{m.Entry, m.RequirementsFile()} {
			if strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.Contains(p, `\`) {
				return fmt.Errorf("%q must be a path inside the repository, with forward slashes", p)
			}
		}
		return errors.Join(need("version", m.Version), need("bin", m.Bin), need("entry", m.Entry))
	case Docker:
		return errors.Join(need("version", m.Version), need("image", m.Image))
	case System:
		if len(m.Packages) == 0 {
			return errors.New("packages is required")
		}
		return need("bin", m.Bin)
	}
	return fmt.Errorf("unknown method %q", m.Method)
}

// Registry is the loaded set of tools.
type Registry struct {
	tools  map[string]*Tool
	source Origin
	// local names the tools whose manifest is the user's own.
	local map[string]bool
}

// Load reads the built-in manifests, then those of the published index if
// one is given and UsesIndex accepts it, then any in userDir. A later
// manifest with the same name replaces an earlier one, so the user's own
// manifests always win.
func Load(userDir string, idx *Index) (*Registry, error) {
	r := &Registry{tools: map[string]*Tool{}, local: map[string]bool{}}
	if err := r.loadFS(embedded, "manifests", "built-in", false); err != nil {
		return nil, err
	}
	if UsesIndex(idx) {
		r.apply(idx)
	}
	if userDir != "" {
		if _, err := os.Stat(userDir); err == nil {
			if err := r.loadFS(os.DirFS(userDir), ".", userDir, true); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

func (r *Registry) loadFS(fsys fs.FS, dir, label string, local bool) error {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		p := e.Name()
		if dir != "." {
			p = dir + "/" + e.Name()
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		t, err := Parse(data)
		if err != nil {
			return fmt.Errorf("%s manifest %s: %w", label, e.Name(), err)
		}
		r.tools[t.Name] = t
		if local {
			r.local[t.Name] = true
		}
	}
	return nil
}

// Parse decodes and validates one manifest.
func Parse(data []byte) (*Tool, error) {
	var t Tool
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, err
	}
	if t.Status == "" {
		t.Status = "active"
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return &t, nil
}

// Origin says whether the manifests come from a published index.
func (r *Registry) Origin() Origin { return r.source }

// Local reports whether a tool's manifest is one the user wrote, in their
// own registry directory, whether it adds a tool or replaces a built-in one.
func (r *Registry) Local(name string) bool { return r.local[strings.ToLower(name)] }

// Get looks a tool up by name, ignoring case.
func (r *Registry) Get(name string) (*Tool, bool) {
	t, ok := r.tools[strings.ToLower(name)]
	return t, ok
}

// All returns every tool, sorted by name.
func (r *Registry) All() []*Tool {
	out := make([]*Tool, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Search returns the tools matching every word of the query, best first. A
// word matches a tool's name, categories, inputs or description.
func (r *Registry) Search(query string) []*Tool {
	words := strings.Fields(strings.ToLower(query))
	type hit struct {
		t     *Tool
		score int
	}
	var hits []hit
	for _, t := range r.All() {
		total := 0
		for _, w := range words {
			s := t.score(w)
			if s == 0 {
				total = 0
				break
			}
			total += s
		}
		if total > 0 {
			hits = append(hits, hit{t, total})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	out := make([]*Tool, len(hits))
	for i, h := range hits {
		out[i] = h.t
	}
	return out
}

func (t *Tool) score(word string) int {
	switch {
	case t.Name == word:
		return 100
	case strings.Contains(t.Name, word):
		return 60
	case contains(t.Categories, word), contains(t.Inputs, word):
		return 40
	case strings.Contains(strings.ToLower(t.Description), word):
		return 10
	}
	for _, c := range append(append([]string{}, t.Categories...), t.Inputs...) {
		if strings.Contains(c, word) {
			return 20
		}
	}
	return 0
}

// Suggest returns the tool names closest to a mistyped one.
func (r *Registry) Suggest(name string) []string {
	name = strings.ToLower(name)
	type cand struct {
		name string
		d    int
	}
	var cands []cand
	for n := range r.tools {
		d := levenshtein(name, n)
		if d <= 2 || d <= len(n)/3 || strings.Contains(n, name) {
			cands = append(cands, cand{n, d})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].d != cands[j].d {
			return cands[i].d < cands[j].d
		}
		return cands[i].name < cands[j].name
	})
	var out []string
	for i, c := range cands {
		if i == 3 {
			break
		}
		out = append(out, c.name)
	}
	return out
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// RequirementsFile is the dependency list a source install reads.
func (m *Method) RequirementsFile() string {
	if m.Requirements == "" {
		return "requirements.txt"
	}
	return m.Requirements
}
