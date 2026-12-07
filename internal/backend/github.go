package backend

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

// github installs a prebuilt executable from a GitHub release.
type github struct{ env *Env }

func (g *github) Install(ctx context.Context, t *registry.Tool, m *registry.Method, version string) (*state.Installed, error) {
	tmpl, ok := m.Assets[g.env.OS+"/"+g.env.Arch]
	if !ok {
		return nil, fmt.Errorf("%s publishes no release build for %s/%s", t.Name, g.env.OS, g.env.Arch)
	}
	asset := registry.Expand(tmpl, version)
	base := fmt.Sprintf("%s/%s/releases/download/%s%s/", g.env.GitHubURL, m.Repo, m.TagPrefix, version)

	if err := os.MkdirAll(paths.Cache(), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(paths.Cache(), "dl-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	// The expected hash is settled first: if there is none, nothing is
	// downloaded at all. A hash pinned in the manifest wins, because it was
	// recorded independently of the release it checks.
	var want string
	switch pinned := m.SHA256[g.env.OS+"/"+g.env.Arch]; {
	case pinned != "" && version == m.Version:
		want = pinned
	case m.Checksums != "":
		if want, err = g.expectedSum(ctx, base+registry.Expand(m.Checksums, version), asset); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%s publishes no checksum file, so ot can only verify the pinned version %s", t.Name, m.Version)
	}
	archive := filepath.Join(tmp, asset)
	got, err := g.download(ctx, base+asset, archive, asset)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(got, want) {
		return nil, &ChecksumError{fmt.Sprintf("checksum mismatch for %s: release lists %s, download is %s; nothing was installed", asset, want, got)}
	}

	dest := paths.ToolDir(t.Name, version)
	staging := dest + ".staging"
	if err := os.RemoveAll(staging); err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	exeName := g.env.exe(m.Bin)
	if err := extract(archive, staging, exeName); err != nil {
		return nil, fmt.Errorf("unpacking %s: %w", asset, err)
	}
	bin, err := findBin(staging, exeName)
	if err != nil && m.ArchiveBin != "" {
		// Some archives ship the executable under another name; give it
		// the name the tool is run by.
		inside := strings.NewReplacer("{version}", version, "{os}", g.env.OS, "{arch}", g.env.Arch).Replace(m.ArchiveBin)
		var src string
		if src, err = findBin(staging, g.env.exe(inside)); err == nil {
			bin = filepath.Join(filepath.Dir(src), exeName)
			err = os.Rename(src, bin)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(staging, bin)
	if err != nil {
		return nil, err
	}
	if err := os.RemoveAll(dest); err != nil {
		return nil, fmt.Errorf("replacing the existing install (is %s running?): %w", t.Name, err)
	}
	if err := renameRetry(staging, dest); err != nil {
		return nil, err
	}
	return &state.Installed{
		Name:    t.Name,
		Version: version,
		Method:  registry.GitHub,
		Bin:     filepath.Join(dest, rel),
		Dir:     dest,
	}, nil
}

// renameRetry renames a directory, retrying briefly: on Windows a virus
// scanner can hold freshly written files open for a moment.
func renameRetry(from, to string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}

// attempts is how many times a request or a download is tried before its
// failure is reported.
const attempts = 3

// temporary reports whether trying again could help: the network failed,
// or the server said it was overloaded. A missing file, a refusal or a rate
// limit will be the same next time.
func temporary(err error) bool {
	var se *statusError
	if errors.As(err, &se) {
		return se.code >= 500
	}
	// A server this run has already failed to reach is not asked again.
	var ue *UnreachableError
	if errors.As(err, &ue) && ue.known {
		return false
	}
	// A file that cannot be written here will not be writable in a second.
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return false
	}
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

type statusError struct {
	url    string
	code   int
	status string
}

// HTTPStatus is the status the server answered with. Usage reports name it,
// since a 404 and a rate limit call for different fixes.
func (e *statusError) HTTPStatus() int { return e.code }

func (e *statusError) Error() string {
	if e.code == http.StatusForbidden || e.code == http.StatusTooManyRequests {
		return fmt.Sprintf("GET %s: %s (GitHub rate limit; set GITHUB_TOKEN to raise it)", e.url, e.status)
	}
	return fmt.Sprintf("GET %s: %s", e.url, e.status)
}

// retry runs try until it succeeds, fails for good or has been tried
// `attempts` times, waiting longer before each new try.
func (g *github) retry(ctx context.Context, try func() error) error {
	wait := g.env.RetryWait
	var err error
	for i := 1; ; i++ {
		if err = try(); err == nil || i == attempts || !temporary(err) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// get sends a GET, trying again after a failure that may pass.
func (g *github) get(ctx context.Context, url string) (*http.Response, error) {
	var resp *http.Response
	err := g.retry(ctx, func() (err error) {
		resp, err = g.getOnce(ctx, url)
		return err
	})
	return resp, g.gaveUp(url, err)
}

// gaveUp is called with the error a request ended in once it is no longer
// tried. A server that could not be reached at all is remembered, so that
// the rest of the run does not wait for it again.
func (g *github) gaveUp(url string, err error) error {
	var ue *UnreachableError
	if errors.As(err, &ue) {
		g.env.markDown(url, ue)
	}
	return err
}

func (g *github) getOnce(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if down := g.env.Down(url); down != nil {
		return nil, down
	}
	req.Header.Set("User-Agent", "ot-cli")
	if g.env.GitHubToken != "" && strings.HasPrefix(url, g.env.GitHubAPI) {
		req.Header.Set("Authorization", "Bearer "+g.env.GitHubToken)
	}
	resp, err := g.env.HTTP.Do(req)
	if err != nil {
		return nil, unreachable(ctx, url, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &statusError{url: url, code: resp.StatusCode, status: resp.Status}
	}
	return resp, nil
}

// expectedSum reads a release checksum file ("<sha256>  <file>" per line)
// and returns the entry for asset.
func (g *github) expectedSum(ctx context.Context, url, asset string) (string, error) {
	resp, err := g.get(ctx, url)
	if err != nil {
		return "", fmt.Errorf("fetching checksums: %w", err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 4<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		name := strings.TrimPrefix(f[len(f)-1], "*")
		if name == asset && len(f[0]) == sha256.Size*2 {
			return f[0], nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("the release checksum file has no SHA-256 entry for %s", asset)
}

// download saves url to path and returns the SHA-256 of what it wrote. A
// download that breaks off part-way is started again from the beginning.
func (g *github) download(ctx context.Context, url, path, label string) (string, error) {
	var sum string
	err := g.retry(ctx, func() (err error) {
		sum, err = g.downloadOnce(ctx, url, path, label)
		return err
	})
	return sum, g.gaveUp(url, err)
}

func (g *github) downloadOnce(ctx context.Context, url, path, label string) (string, error) {
	resp, err := g.getOnce(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	out, err := os.Create(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	// A write that fails is a fault of this machine's disk, a read that
	// fails one of the network: the two are told apart for the report.
	file := &failingWriter{w: out}
	var body io.Reader = resp.Body
	if g.env.Progress != nil {
		body = &progressReader{r: resp.Body, total: resp.ContentLength, label: label, fn: g.env.Progress}
	}
	_, err = io.Copy(io.MultiWriter(file, h), body)
	if cerr := out.Close(); err == nil {
		err, file.err = cerr, cerr
	}
	if err != nil {
		err = fmt.Errorf("downloading %s: %w", label, err)
		if file.err == nil && ctx.Err() == nil {
			err = &kindError{"network", err}
		}
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// failingWriter remembers whether a write failed.
type failingWriter struct {
	w   io.Writer
	err error
}

func (f *failingWriter) Write(b []byte) (int, error) {
	n, err := f.w.Write(b)
	if err != nil {
		f.err = err
	}
	return n, err
}

type progressReader struct {
	r     io.Reader
	done  int64
	total int64
	label string
	fn    func(string, int64, int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	p.fn(p.label, p.done, p.total)
	return n, err
}

func (g *github) Remove(_ context.Context, inst *state.Installed) error {
	if inst.Dir == "" {
		return nil
	}
	// Only ever delete inside ot's own tools directory.
	rel, err := filepath.Rel(paths.Tools(), inst.Dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("refusing to delete %s: it is outside %s", inst.Dir, paths.Tools())
	}
	if err := os.RemoveAll(inst.Dir); err != nil {
		return err
	}
	os.Remove(filepath.Dir(inst.Dir)) // drop the tool's folder if now empty
	return nil
}

func (g *github) Command(inst *state.Installed, args []string) (*exec.Cmd, error) {
	if _, err := os.Stat(inst.Bin); err != nil {
		return nil, fmt.Errorf("%s is missing; run `ot install %s --force`", inst.Bin, inst.Name)
	}
	return exec.Command(inst.Bin, args...), nil
}

func (g *github) Latest(ctx context.Context, m *registry.Method) (string, error) {
	return g.latestRelease(ctx, m.Repo, m.TagPrefix)
}

func (g *github) latestRelease(ctx context.Context, repo, tagPrefix string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := g.get(ctx, fmt.Sprintf("%s/repos/%s/releases/latest", g.env.GitHubAPI, repo))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var rel struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", err
	}
	if rel.TagName == "" {
		return "", errors.New("the latest release has no tag")
	}
	return strings.TrimPrefix(rel.TagName, tagPrefix), nil
}
