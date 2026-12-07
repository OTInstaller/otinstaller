package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/ui"
)

func (a *app) registryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Fetch the newest registry, or check tool manifests",
	}
	check := &cobra.Command{
		Use:   "check [tool]...",
		Short: "Confirm that every download a manifest points to exists upstream",
		Long: `Confirm that every download a manifest points to exists upstream.

Manifests are validated for structure whenever ot starts. This command
goes online as well: for each platform of each release it checks that the
asset is published and has a checksum to verify against, and for each
Python tool that the pinned version is on PyPI. It installs nothing, so it
covers platforms other than the one it runs on.`,
		ValidArgsFunction: a.completeTools(false),
		RunE: func(cmd *cobra.Command, args []string) error {
			var tools []*registry.Tool
			if len(args) == 0 {
				tools = a.reg.All()
			}
			for _, name := range args {
				t, err := a.tool(name)
				if err != nil {
					return err
				}
				tools = append(tools, t)
			}
			problems := a.checkRegistry(cmd.Context(), tools)
			if len(problems) == 0 {
				info("%s %d manifest(s) checked, no problems", ui.OK(), len(tools))
				return nil
			}
			info("\n%s %d problem(s) in %d manifest(s)", ui.Fail(), len(problems), len(tools))
			return &exitError{code: 1}
		},
	}
	cmd.AddCommand(a.registryUpdateCmd(), check)
	return cmd
}

// checkRegistry verifies each tool's manifest against upstream, printing a
// line per tool, and returns the problems found.
func (a *app) checkRegistry(ctx context.Context, tools []*registry.Tool) []string {
	type result struct {
		checked  int
		problems []string
	}
	results := make([]result, len(tools))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, t := range tools {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			for mi := range t.Install {
				n, probs := a.checkMethod(ctx, &t.Install[mi])
				results[i].checked += n
				results[i].problems = append(results[i].problems, probs...)
			}
		}()
	}
	wg.Wait()

	var all []string
	for i, t := range tools {
		r := results[i]
		if len(r.problems) == 0 {
			info("%s %-14s %s", ui.OK(), t.Name, ui.Dim(fmt.Sprintf("%d upstream reference(s) verified", r.checked)))
			continue
		}
		info("%s %s", ui.Fail(), ui.Bold(t.Name))
		for _, p := range r.problems {
			info("    %s", p)
			all = append(all, t.Name+": "+p)
		}
	}
	return all
}

// checkMethod returns how many upstream references it verified and what is
// wrong with the ones that failed.
func (a *app) checkMethod(ctx context.Context, m *registry.Method) (checked int, problems []string) {
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch m.Method {
	case registry.GitHub:
		base := fmt.Sprintf("%s/%s/releases/download/%s%s/", a.env.GitHubURL, m.Repo, m.TagPrefix, m.Version)
		var listed map[string]bool
		if m.Checksums != "" {
			name := registry.Expand(m.Checksums, m.Version)
			var err error
			if listed, err = a.fetchChecksumNames(ctx, base+name); err != nil {
				fail("checksum file %s: %v", name, err)
			}
		}
		platforms := make([]string, 0, len(m.Assets))
		for p := range m.Assets {
			platforms = append(platforms, p)
		}
		sort.Strings(platforms)
		for _, p := range platforms {
			asset := registry.Expand(m.Assets[p], m.Version)
			if err := a.head(ctx, base+asset); err != nil {
				fail("%s asset %s: %v", p, asset, err)
				continue
			}
			if m.SHA256[p] == "" && listed != nil && !listed[asset] {
				fail("%s asset %s has no entry in the checksum file", p, asset)
				continue
			}
			checked++
		}
	case registry.UV:
		if m.Spec != "" && !strings.Contains(m.Spec, "==") {
			return 0, nil // installed from git; checked by a real install only
		}
		url := fmt.Sprintf("%s/pypi/%s/%s/json", a.env.PyPIURL, m.Package, m.Version)
		if err := a.head(ctx, url); err != nil {
			fail("PyPI has no %s %s: %v", m.Package, m.Version, err)
			break
		}
		checked++
	case registry.Source:
		// The archive is small, so it is fetched whole and its hash compared:
		// a tag that was moved upstream shows up here, not at install time.
		url := backend.SourceURL(a.env.GitHubURL, m, m.Version)
		resp, err := a.request(ctx, http.MethodGet, url)
		if err != nil {
			fail("source archive %s: %v", url, err)
			break
		}
		h := sha256.New()
		_, err = io.Copy(h, resp.Body)
		resp.Body.Close()
		if err != nil {
			fail("source archive %s: %v", url, err)
			break
		}
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, m.SourceSHA256) {
			fail("source archive %s hashes to %s, not the pinned %s", url, got, m.SourceSHA256)
			break
		}
		checked++
	}
	return checked, problems
}

func (a *app) request(ctx context.Context, method, url string) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", "ot-cli")
	resp, err := a.env.HTTP.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelOnClose{resp.Body, cancel}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s", resp.Status)
	}
	return resp, nil
}

type cancelOnClose struct {
	rc interface {
		Read([]byte) (int, error)
		Close() error
	}
	cancel context.CancelFunc
}

func (c *cancelOnClose) Read(p []byte) (int, error) { return c.rc.Read(p) }
func (c *cancelOnClose) Close() error {
	err := c.rc.Close()
	c.cancel()
	return err
}

// head confirms a URL exists without downloading it.
func (a *app) head(ctx context.Context, url string) error {
	resp, err := a.request(ctx, http.MethodHead, url)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// fetchChecksumNames returns the file names a release checksum file covers.
func (a *app) fetchChecksumNames(ctx context.Context, url string) (map[string]bool, error) {
	resp, err := a.request(ctx, http.MethodGet, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	names := map[string]bool{}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) >= 2 && len(f[0]) == 64 {
			names[strings.TrimPrefix(f[len(f)-1], "*")] = true
		}
	}
	return names, sc.Err()
}

// installableHere lists every tool that can be installed on this platform.
func (a *app) installableHere() []string {
	var names []string
	for _, t := range a.reg.All() {
		if _, err := t.MethodFor(a.env.OS, a.env.Arch, ""); err == nil {
			names = append(names, t.Name)
		}
	}
	return names
}
