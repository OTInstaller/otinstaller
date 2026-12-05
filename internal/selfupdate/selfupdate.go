// Package selfupdate replaces the running ot with another release.
//
// A release is accepted only if its checksum list is signed by one of the
// keys built into this copy of ot (internal/sign) and the archive matches
// that list. The site the files come from is not trusted on its own: a
// changed archive, a missing signature or the files of an older release
// offered as a newer one all end with nothing installed.
package selfupdate

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/otinstaller/otinstaller/internal/backend"
	"github.com/otinstaller/otinstaller/internal/sign"
)

// DefaultBase is where releases are published.
const DefaultBase = "https://otinstaller.com/releases"

// Size limits on what is read from the release site. They are far above
// the real files and exist so a wrong answer cannot fill the disk.
const (
	maxSmallFile = 1 << 20
	maxArchive   = 256 << 20
)

// Updater fetches releases.
type Updater struct {
	// Base is the address releases are under, without a trailing slash.
	Base string
	HTTP *http.Client
	// Keys are the keys a release may be signed with.
	Keys     []sign.PublicKey
	OS, Arch string
	// Progress, when set, is called as the archive downloads.
	Progress func(label string, done, total int64)
}

// New returns the Updater for this machine. OT_INSTALL_BASE_URL moves the
// release address, as it does for the install scripts; the signature is
// checked against the built-in keys all the same.
func New() *Updater {
	base := DefaultBase
	if v := os.Getenv("OT_INSTALL_BASE_URL"); v != "" {
		base = v
	}
	return &Updater{
		Base: strings.TrimRight(base, "/"),
		// No overall timeout: an archive may take a while on a slow line. A
		// server that never answers is still given up on.
		HTTP: &http.Client{Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		}},
		Keys: sign.ReleaseKeys(),
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}
}

var versionRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.-]{0,31}$`)

// ValidVersion reports whether v can name a release. It also keeps a
// version from being read as part of a path.
func ValidVersion(v string) bool { return versionRE.MatchString(v) && !strings.Contains(v, "..") }

func (u *Updater) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// The same for every copy of ot: the request says nothing about this one.
	req.Header.Set("User-Agent", "ot-cli")
	resp, err := u.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &statusError{url: url, code: resp.StatusCode}
	}
	return resp, nil
}

type statusError struct {
	url  string
	code int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GET %s: HTTP %d", e.url, e.code)
}

func notFound(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusNotFound
}

// small reads a short text file.
func (u *Updater) small(ctx context.Context, url string) ([]byte, error) {
	resp, err := u.get(ctx, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSmallFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSmallFile {
		return nil, fmt.Errorf("%s is larger than it could be", url)
	}
	return data, nil
}

// Latest returns the newest published version.
func (u *Updater) Latest(ctx context.Context) (string, error) {
	data, err := u.small(ctx, u.Base+"/latest.txt")
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(data))
	if !ValidVersion(v) {
		return "", fmt.Errorf("%s/latest.txt does not hold a version", u.Base)
	}
	return v, nil
}

// Archive is the name of a version's download for the Updater's platform.
func (u *Updater) Archive(version string) string {
	ext := ".tar.gz"
	if u.OS == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("ot_%s_%s_%s%s", version, u.OS, u.Arch, ext)
}

// ErrUnsigned is returned for a release that has no signature.
var ErrUnsigned = errors.New("the release is not signed")

// Fetch downloads one version into dir, checks it, and returns the path of
// the ot executable taken from it. Nothing outside dir is touched.
func (u *Updater) Fetch(ctx context.Context, version, dir string) (string, error) {
	if !ValidVersion(version) {
		return "", fmt.Errorf("%q is not a version", version)
	}
	if len(u.Keys) == 0 {
		return "", errors.New("this copy of ot knows no release key, so it cannot check an update")
	}
	base := u.Base + "/v" + version + "/"

	checksums, err := u.small(ctx, base+sign.ChecksumsFile)
	if notFound(err) {
		return "", fmt.Errorf("there is no release %s", version)
	}
	if err != nil {
		return "", err
	}
	signature, err := u.small(ctx, base+sign.SignatureFile)
	if notFound(err) {
		return "", ErrUnsigned
	}
	if err != nil {
		return "", err
	}
	if err := sign.VerifyRelease(u.Keys, version, checksums, signature); err != nil {
		return "", fmt.Errorf("the signature of release %s was not accepted: %w", version, err)
	}

	archive := u.Archive(version)
	want := checksumFor(checksums, archive)
	if want == "" {
		return "", fmt.Errorf("release %s has no build for %s/%s", version, u.OS, u.Arch)
	}
	path := filepath.Join(dir, archive)
	got, err := u.download(ctx, base+archive, path, archive)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(got, want) {
		return "", fmt.Errorf("checksum mismatch for %s: the signed list says %s, the download is %s", archive, want, got)
	}
	exe := "ot"
	if u.OS == "windows" {
		exe = "ot.exe"
	}
	bin, err := backend.ExtractBinary(path, filepath.Join(dir, "unpacked"), exe)
	if err != nil {
		return "", fmt.Errorf("unpacking %s: %w", archive, err)
	}
	return bin, nil
}

// checksumFor returns the SHA-256 listed for name ("<sha256>  <file>" per line).
func checksumFor(checksums []byte, name string) string {
	sc := bufio.NewScanner(bytes.NewReader(checksums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == sha256.Size*2 {
			return f[0]
		}
	}
	return ""
}

// download saves url to path and returns the SHA-256 of what it wrote.
func (u *Updater) download(ctx context.Context, url, path, label string) (string, error) {
	resp, err := u.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	out, err := os.Create(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	var body io.Reader = io.LimitReader(resp.Body, maxArchive+1)
	if u.Progress != nil {
		body = &progress{r: body, total: resp.ContentLength, label: label, fn: u.Progress}
	}
	n, err := io.Copy(io.MultiWriter(out, h), body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("downloading %s: %w", label, err)
	}
	if n > maxArchive {
		return "", fmt.Errorf("%s is larger than a release could be", label)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type progress struct {
	r     io.Reader
	done  int64
	total int64
	label string
	fn    func(string, int64, int64)
}

func (p *progress) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	p.fn(p.label, p.done, p.total)
	return n, err
}

// oldSuffix marks the previous executable on Windows, where a running
// program cannot be deleted or overwritten, only renamed.
const oldSuffix = ".old"

// Replace puts newBin in the place of the executable at target. If it
// fails, target is left as it was.
func Replace(target, newBin, goos string) error {
	staged := target + ".new"
	if err := copyExecutable(newBin, staged); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("ot cannot write to %s; run this from an account that can, or install ot again in a directory you own", filepath.Dir(target))
		}
		return err
	}
	if goos != "windows" {
		// A rename over a running program is safe: the running copy keeps its file.
		if err := os.Rename(staged, target); err != nil {
			os.Remove(staged)
			return err
		}
		return nil
	}
	old := target + oldSuffix
	os.Remove(old)
	if err := os.Rename(target, old); err != nil {
		os.Remove(staged)
		return fmt.Errorf("moving the current ot out of the way: %w", err)
	}
	if err := os.Rename(staged, target); err != nil {
		// Put the running copy back, so ot still exists.
		os.Rename(old, target)
		os.Remove(staged)
		return err
	}
	return nil
}

// Cleanup removes what a previous update on Windows had to leave behind.
// It is quiet: there is usually nothing to remove.
func Cleanup(target string) { os.Remove(target + oldSuffix) }

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return os.Chmod(dst, 0o755)
}

// Check is what ot remembers between runs about the newest release, so
// that it asks at most once a day and mentions an update at most once a day.
type Check struct {
	CheckedAt  time.Time `json:"checked_at"`
	Latest     string    `json:"latest,omitempty"`
	NotifiedAt time.Time `json:"notified_at"`
}

// ReadCheck reads the remembered check; a missing or damaged file is an
// empty one.
func ReadCheck(path string) Check {
	var c Check
	if data, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(data, &c) != nil || !ValidVersion(c.Latest) {
			c.Latest = ""
		}
	}
	return c
}

// WriteCheck saves the remembered check.
func WriteCheck(path string, c Check) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
