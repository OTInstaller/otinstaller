package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/selfupdate"
	"github.com/otinstaller/otinstaller/internal/sign"
)

/* What is published under /releases:

     latest.txt                     the newest version
     versions.txt                   every version that can be downloaded, newest first
     minisign.pub                   the key the newest release is signed with
     v<version>/checksums.txt       SHA-256 of each archive
     v<version>/checksums.txt.minisig   the signature over that list
     v<version>/ot_<version>_<os>_<arch>.tar.gz or .zip

   A deploy replaces the whole site, so the earlier versions are fetched from
   the live site and published again next to the new one. Otherwise only the
   newest version could be downloaded, and OT_VERSION, `ot self-update
   --version` and the package manifests, which all name a version, would break
   at every release. */

const versionsFile = "versions.txt"

type releaseOpts struct {
	// dist and version are the release being published.
	dist, version string
	// carryFrom is the /releases address of the live site, or "" to publish
	// the new version alone.
	carryFrom string
	// allowUnsigned publishes a release with no signature.
	allowUnsigned bool
	keys          []sign.PublicKey
	http          *http.Client
}

// publishReleases writes the release directory and returns how many files
// it holds for the new version and which earlier versions it kept.
func publishReleases(ctx context.Context, releases string, o releaseOpts) (files int, kept []string, err error) {
	if !selfupdate.ValidVersion(o.version) {
		return 0, nil, fmt.Errorf("%q is not a version", o.version)
	}
	if err := os.RemoveAll(releases); err != nil {
		return 0, nil, err
	}
	relDir := filepath.Join(releases, "v"+o.version)
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		return 0, nil, err
	}
	entries, err := os.ReadDir(o.dist)
	if err != nil {
		return 0, nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue // package manifests are not served
		}
		// Only this version's archives, their checksum list and its signature are public.
		if e.Name() != sign.ChecksumsFile && e.Name() != sign.SignatureFile && !strings.HasPrefix(e.Name(), "ot_"+o.version+"_") {
			return 0, nil, fmt.Errorf("%s in %s is not part of release %s", e.Name(), o.dist, o.version)
		}
		if err := copyFile(filepath.Join(o.dist, e.Name()), filepath.Join(relDir, e.Name())); err != nil {
			return 0, nil, err
		}
		files++
	}

	signer, err := checkRelease(relDir, o.version, o.keys)
	switch {
	case errors.Is(err, errNoSignature) && o.allowUnsigned:
		fmt.Printf("release %s is NOT signed: `ot self-update` will refuse it\n", o.version)
	case errors.Is(err, errNoSignature):
		return 0, nil, fmt.Errorf("release %s is not signed, so `ot self-update` would refuse it. Build it with `go run ./tools/release -key <file>`, or pass -allow-unsigned", o.version)
	case err != nil:
		return 0, nil, fmt.Errorf("release %s in %s: %w", o.version, o.dist, err)
	default:
		if err := os.WriteFile(filepath.Join(releases, "minisign.pub"), []byte(signer.File()), 0o644); err != nil {
			return 0, nil, err
		}
	}

	if o.carryFrom != "" {
		earlier, err := liveVersions(ctx, o.http, o.carryFrom)
		if err != nil {
			return 0, nil, fmt.Errorf("listing the versions on %s: %w\nPass -carry=false to publish %s alone, which makes every earlier version undownloadable", o.carryFrom, err, o.version)
		}
		for _, v := range earlier {
			if v == o.version {
				continue
			}
			if err := carry(ctx, o.http, o.carryFrom, v, filepath.Join(releases, "v"+v), o.keys); err != nil {
				return 0, nil, fmt.Errorf("keeping release %s: %w\nPass -carry=false to publish %s alone, which makes every earlier version undownloadable", v, err, o.version)
			}
			kept = append(kept, v)
		}
	}

	all := append([]string{o.version}, kept...)
	if err := os.WriteFile(filepath.Join(releases, versionsFile), []byte(strings.Join(all, "\n")+"\n"), 0o644); err != nil {
		return 0, nil, err
	}
	if err := os.WriteFile(filepath.Join(releases, "latest.txt"), []byte(o.version+"\n"), 0o644); err != nil {
		return 0, nil, err
	}
	return files, kept, nil
}

var errNoSignature = errors.New("no signature")

// checkRelease confirms that a release directory is whole: every archive
// its checksum list names is there and matches, and the list is signed for
// this version by a trusted key. It returns the key that signed it.
func checkRelease(dir, version string, keys []sign.PublicKey) (sign.PublicKey, error) {
	checksums, err := os.ReadFile(filepath.Join(dir, sign.ChecksumsFile))
	if err != nil {
		return sign.PublicKey{}, err
	}
	sums, err := parseChecksums(checksums, version)
	if err != nil {
		return sign.PublicKey{}, err
	}
	for name, want := range sums {
		got, err := sha256File(filepath.Join(dir, name))
		if err != nil {
			return sign.PublicKey{}, err
		}
		if got != want {
			return sign.PublicKey{}, fmt.Errorf("%s does not match its line in %s", name, sign.ChecksumsFile)
		}
	}
	signature, err := os.ReadFile(filepath.Join(dir, sign.SignatureFile))
	if errors.Is(err, os.ErrNotExist) {
		return sign.PublicKey{}, errNoSignature
	}
	if err != nil {
		return sign.PublicKey{}, err
	}
	// One key at a time, to learn which one signed.
	for _, k := range keys {
		err = sign.VerifyRelease([]sign.PublicKey{k}, version, checksums, signature)
		if err == nil {
			return k, nil
		}
		if !errors.Is(err, sign.ErrUntrusted) {
			break
		}
	}
	if err == nil {
		err = sign.ErrUntrusted
	}
	return sign.PublicKey{}, fmt.Errorf("the signature was not accepted: %w", err)
}

// parseChecksums reads a checksum list ("<sha256>  <file>" per line) and
// accepts only names that are archives of this version, so that a list from
// the network can never name a file elsewhere.
func parseChecksums(data []byte, version string) (map[string]string, error) {
	name := regexp.MustCompile(`^ot_` + regexp.QuoteMeta(version) + `_[a-z0-9]+_[a-z0-9]+\.(zip|tar\.gz)$`)
	sums := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || len(f[0]) != sha256.Size*2 || !name.MatchString(f[1]) {
			return nil, fmt.Errorf("%s has a line that is not an archive of %s: %q", sign.ChecksumsFile, version, sc.Text())
		}
		sums[f[1]] = strings.ToLower(f[0])
	}
	if len(sums) == 0 {
		return nil, fmt.Errorf("%s lists no archives", sign.ChecksumsFile)
	}
	return sums, sc.Err()
}

// liveVersions returns the versions the live site offers, newest first. A
// site from before versions.txt offers the one in latest.txt; a site with
// neither offers none.
func liveVersions(ctx context.Context, client *http.Client, base string) ([]string, error) {
	data, err := fetch(ctx, client, base+"/"+versionsFile, 1<<20)
	if errors.Is(err, errNotFound) {
		data, err = fetch(ctx, client, base+"/latest.txt", 1<<20)
		if errors.Is(err, errNotFound) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var versions []string
	seen := map[string]bool{}
	for _, v := range strings.Fields(string(data)) {
		if !selfupdate.ValidVersion(v) {
			return nil, fmt.Errorf("%q in the live list is not a version", v)
		}
		if !seen[v] {
			seen[v] = true
			versions = append(versions, v)
		}
	}
	return versions, nil
}

// carry downloads one earlier release from the live site into dir and
// checks it as a new release is checked. A release from before releases
// were signed is kept unsigned, as it was.
func carry(ctx context.Context, client *http.Client, base, version, dir string, keys []sign.PublicKey) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	from := base + "/v" + version + "/"
	checksums, err := fetch(ctx, client, from+sign.ChecksumsFile, 1<<20)
	if err != nil {
		return err
	}
	sums, err := parseChecksums(checksums, version)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, sign.ChecksumsFile), checksums, 0o644); err != nil {
		return err
	}
	signature, err := fetch(ctx, client, from+sign.SignatureFile, 1<<20)
	switch {
	case errors.Is(err, errNotFound):
	case err != nil:
		return err
	default:
		if err := os.WriteFile(filepath.Join(dir, sign.SignatureFile), signature, 0o644); err != nil {
			return err
		}
	}
	for name := range sums {
		data, err := fetch(ctx, client, from+name, 256<<20)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	if _, err := checkRelease(dir, version, keys); err != nil && !errors.Is(err, errNoSignature) {
		return err
	}
	return nil
}

var errNotFound = errors.New("not found")

func fetch(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// Not "curl" or a browser, so the site does not count this as an install (worker/downloads.ts).
	req.Header.Set("User-Agent", "ot-sitedata")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("GET %s: %w", url, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("GET %s: larger than it could be", url)
	}
	return data, nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
