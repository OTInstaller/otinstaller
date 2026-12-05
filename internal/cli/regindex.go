package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/paths"
	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/sign"
	"github.com/otinstaller/otinstaller/internal/ui"
)

// The published registry (internal/registry/index.go): fetching it, the
// daily look for a newer one, and `ot registry update`.

// indexKeys are the keys a published index may be signed with: the release
// keys. Tests replace them.
var indexKeys = sign.ReleaseKeys

// fetchIndex returns a published index and its signature, unverified.
type fetchIndex func(ctx context.Context) (data, signature []byte, err error)

type indexFetcher struct {
	base string
	http *http.Client
}

// newIndexFetcher fetches from otinstaller.com, or from OT_REGISTRY_URL.
// The index is checked against the built-in keys wherever it comes from.
func newIndexFetcher() *indexFetcher {
	base := registry.DefaultIndexBase
	if v := os.Getenv("OT_REGISTRY_URL"); v != "" {
		base = v
	}
	return &indexFetcher{base: strings.TrimRight(base, "/"), http: backend.NewHTTPClient()}
}

func (f *indexFetcher) get(ctx context.Context, name string) ([]byte, error) {
	url := f.base + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// The same for every copy of ot, as for `ot self-update`.
	req.Header.Set("User-Agent", "ot-cli")
	resp, err := f.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, registry.MaxIndexSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > registry.MaxIndexSize {
		return nil, fmt.Errorf("%s is larger than it could be", url)
	}
	return data, nil
}

func (f *indexFetcher) fetch(ctx context.Context) ([]byte, []byte, error) {
	data, err := f.get(ctx, registry.IndexFile)
	if err != nil {
		return nil, nil, err
	}
	sig, err := f.get(ctx, registry.IndexSignatureFile)
	if err != nil {
		return nil, nil, err
	}
	return data, sig, nil
}

// publishedIndex returns the index kept from the last fetch, for a copy of
// ot that may use one.
func (a *app) publishedIndex() *registry.Index {
	if registry.BuiltinSerial() == 0 {
		return nil // built from source: the manifests in the source tree count
	}
	return registry.ReadIndex(paths.RegistryIndex(), indexKeys())
}

// The time of the last look for a newer index is kept next to it.
const checkedFile = "checked"

func readChecked(dir string) time.Time {
	data, err := os.ReadFile(filepath.Join(dir, checkedFile))
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	return t
}

func writeChecked(dir string, t time.Time) {
	if os.MkdirAll(dir, 0o755) == nil {
		os.WriteFile(filepath.Join(dir, checkedFile), []byte(t.UTC().Format(time.RFC3339)+"\n"), 0o644) // best effort
	}
}

// registryRefreshWanted reports whether `ot mcp` may look for a newer
// index. Other commands follow updateCheckWanted.
func registryRefreshWanted() bool {
	return registry.BuiltinSerial() > 0 && os.Getenv("OT_NO_UPDATE_CHECK") == "" && os.Getenv("CI") == ""
}

// startRegistryRefresh looks for a newer index in the background if the
// last look was more than a day ago, and keeps it for the next command. The
// function it returns waits up to wait for the look to finish. It never
// fails the command and prints nothing.
func (a *app) startRegistryRefresh(fetch fetchIndex, wait time.Duration) func() {
	dir := paths.RegistryIndex()
	if time.Since(readChecked(dir)) <= updateCheckEvery {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), updateCheckLimit)
		defer cancel()
		if data, sig, err := fetch(ctx); err == nil {
			registry.SaveIndex(dir, indexKeys(), data, sig) // an index that does not verify is dropped
		}
	}()
	return func() {
		now := time.Now().UTC()
		select {
		case <-done:
			// A failed look counts too, so that a machine with no network
			// does not try on every command.
			writeChecked(dir, now)
		case <-time.After(wait):
			// Too slow to wait for: try again in an hour.
			writeChecked(dir, now.Add(time.Hour-updateCheckEvery))
		}
	}
}

func day(serial int64) string {
	return time.Unix(serial, 0).UTC().Format("2006-01-02 15:04 UTC")
}

// pin is the version a manifest pins, or "".
func pin(t *registry.Tool) string {
	for _, m := range t.Install {
		if m.Version != "" {
			return m.Version
		}
	}
	return ""
}

func (a *app) registryUpdateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Fetch the newest registry from otinstaller.com",
		Long: `Fetch the newest registry from otinstaller.com.

The registry is the list of tools and the versions ot installs. Between
releases of ot it is published on otinstaller.com, signed with the same key
as ot itself, and ot fetches it once a day after a command you run. This
command fetches it now.

The fetched registry is used only if its signature is made with a key
built into this copy of ot and it is newer than the registry built in.
Manifests in ~/.ot/registry still take precedence. Run ` + "`ot update`" + `
afterwards to move installed tools to the new versions.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.registryUpdate(cmd.Context(), newIndexFetcher().fetch)
		},
	}
}

func (a *app) registryUpdate(ctx context.Context, fetch fetchIndex) error {
	dir := paths.RegistryIndex()
	data, sig, err := fetch(ctx)
	if err != nil {
		return fmt.Errorf("fetching the registry: %w", err)
	}
	idx, _, err := registry.SaveIndex(dir, indexKeys(), data, sig)
	if errors.Is(err, registry.ErrOlderIndex) {
		info("%s The published registry is older than the copy ot already has, from %s; ot keeps that one.", ui.Warn(), day(idx.Serial))
		return nil
	}
	if err != nil {
		return fmt.Errorf("the published registry was not accepted: %w", err)
	}
	writeChecked(dir, time.Now())

	switch b := registry.BuiltinSerial(); {
	case b == 0:
		info("%s Fetched the registry of %s. This copy of ot was built from source, so it uses the manifests it was built with.", ui.OK(), day(idx.Serial))
		return nil
	case !registry.UsesIndex(idx):
		info("%s The registry built into ot %s, from %s, is the newest; nothing to do.", ui.OK(), a.version, day(b))
		return nil
	}

	builtin, err := registry.Load("", nil)
	if err != nil {
		return err
	}
	reg, err := registry.Load(paths.Registry(), idx)
	if err != nil {
		return err
	}
	src := reg.Origin()
	info("%s Registry of %s", ui.OK(), day(src.Serial))
	if len(src.Changed) == 0 {
		info("  the same as the one built into ot %s", a.version)
	}
	moved := 0
	for _, name := range src.Changed {
		t, _ := reg.Get(name)
		old, known := builtin.Get(name)
		switch {
		case !known:
			info("  %-14s %s", name, ui.Green("new"))
		case pin(old) != pin(t):
			info("  %-14s %s", name, pin(old)+" → "+ui.Green(pin(t)))
		default:
			info("  %-14s %s", name, ui.Dim("manifest changed"))
		}
		if inst := a.st.Get(name); inst != nil && inst.Version != pin(t) {
			moved++
		}
	}
	if len(src.Skipped) > 0 {
		info("%s %d tool(s) need a newer ot and keep their built-in manifest: %s. Run %s.", ui.Warn(), len(src.Skipped), strings.Join(src.Skipped, ", "), ui.Bold("ot self-update"))
	}
	if moved > 0 {
		info("\n%d installed tool(s) are pinned to a new version. Run %s to move them.", moved, ui.Bold("ot update"))
	}
	return nil
}
