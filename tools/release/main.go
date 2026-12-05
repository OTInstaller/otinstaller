// Command release builds ot for every supported platform, packs each build,
// writes checksums.txt, signs it, and renders the Scoop, Homebrew and winget
// manifests that point at the packed files.
//
//	go run ./tools/release -version 0.1.0 -license Apache-2.0 -key ~/.ot-release/release.key
//
// The signature is what `ot self-update` trusts, so a published release must
// be signed. -genkey makes a key; its public half goes in internal/sign/keys.go.
//
// What is built is the commit that is checked out, not the files in the
// directory, and the result is the same on every machine; source.go says
// how. -verify builds a version again and compares it with a published
// checksums.txt:
//
//	go run ./tools/release -version 0.6.0 -verify https://otinstaller.com/releases/v0.6.0/checksums.txt
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/template"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/sign"
)

var targets = [][2]string{
	{"windows", "amd64"}, {"windows", "arm64"},
	{"linux", "amd64"}, {"linux", "arm64"},
	{"darwin", "amd64"}, {"darwin", "arm64"},
}

const description = "One CLI for open-source OSINT tools"

func main() {
	version := flag.String("version", "", "version to build, without a leading v (required)")
	out := flag.String("out", "dist", "output directory")
	site := flag.String("site", "https://otinstaller.com", "public site the release files are downloaded from")
	license := flag.String("license", "", "SPDX licence id; package manifests are only written when it is set")
	wingetID := flag.String("winget-id", "OTInstaller.ot", "winget package identifier")
	key := flag.String("key", os.Getenv("OT_RELEASE_KEY"), "secret key file that signs checksums.txt (default: $OT_RELEASE_KEY); without one the build is not signed")
	genkey := flag.String("genkey", "", "write a new secret key to this file, print its public key and stop")
	verify := flag.String("verify", "", "after building, compare the checksums with this published checksums.txt (a file or an https address) and fail if they differ")
	flag.Parse()
	if *genkey != "" {
		if err := generateKey(*genkey); err != nil {
			fatal(err.Error())
		}
		return
	}
	if *version == "" || strings.HasPrefix(*version, "v") {
		fatal("pass -version without a leading v, such as -version 0.1.0")
	}
	if err := run(*version, *out, strings.TrimRight(*site, "/"), *license, *wingetID, *key, *verify); err != nil {
		fatal(err.Error())
	}
}

// rerunEnv marks a copy of this program started by rerun.
const rerunEnv = "OT_RELEASE_RERUN"

// rerun starts this program again under the Go release go.mod names. The
// archives are compressed by the Go that runs this program, so it has to be
// the same one everywhere, as the compiler is.
func rerun(want string) error {
	if os.Getenv(rerunEnv) != "" {
		return fmt.Errorf("this is %s, and it was started as %s", runtime.Version(), want)
	}
	fmt.Printf("this is %s and go.mod names %s: starting again with that one\n", runtime.Version(), want)
	cmd := exec.Command("go", append([]string{"run", "./tools/release"}, os.Args[1:]...)...)
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+want, rerunEnv+"=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return errors.New("the run under " + want + " failed; it says why above")
		}
		return err
	}
	return nil
}

// generateKey writes a new release key. It never replaces a file: losing a
// key that releases were signed with cannot be undone.
func generateKey(path string) error {
	key, err := sign.Generate()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("not writing a key over an existing file: %w", err)
	}
	if _, err := f.WriteString(key.File()); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Println("wrote the secret key to", path)
	fmt.Println("It is not encrypted. Keep a copy somewhere safe: without it, installed copies of ot cannot be given an update.")
	fmt.Println()
	fmt.Println("Public key, to list in internal/sign/keys.go:")
	fmt.Println()
	fmt.Println("    " + key.Public().String())
	return nil
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "release:", msg)
	os.Exit(1)
}

func run(version, out, site, license, wingetID, keyPath, verify string) error {
	// The key is read first: a release that cannot be signed should fail
	// before six builds, not after.
	var key *sign.SecretKey
	if keyPath != "" {
		k, err := sign.LoadSecretKey(keyPath)
		if err != nil {
			return err
		}
		key = &k
	}
	work, err := os.MkdirTemp("", "ot-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	// The commit, not this directory, is what is built; see source.go.
	src := filepath.Join(work, "src")
	c, err := exportCommit(".", src)
	if err != nil {
		return err
	}
	gomod, err := os.ReadFile(filepath.Join(src, "go.mod"))
	if err != nil {
		return err
	}
	goVersion, err := toolchain(gomod)
	if err != nil {
		return err
	}
	if runtime.Version() != goVersion {
		return rerun(goVersion)
	}
	settings, err := goSettings()
	if err != nil {
		return err
	}
	fmt.Printf("building commit %s with %s\n", c.hash, goVersion)
	if n := len(c.changed); n > 0 {
		shown := c.changed
		if n > 5 {
			shown = shown[:5]
		}
		fmt.Printf("note: %d file(s) here differ from that commit and are NOT in this build: %s\n", n, strings.Join(shown, ", "))
	}
	// When the built-in manifests were made: a copy of ot uses a published
	// registry only if it is newer (internal/registry/index.go).
	serial := c.time

	if err := os.RemoveAll(out); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}

	sums := map[string]string{}
	var lines []string
	for _, t := range targets {
		goos, goarch := t[0], t[1]
		exe := "ot"
		if goos == "windows" {
			exe = "ot.exe"
		}
		bin := filepath.Join(work, goos+"_"+goarch, exe)
		cmd := exec.Command("go", buildArgs(version, serial, registry.BuiltinSerialVar, bin)...)
		cmd.Dir = src
		cmd.Env = buildEnv(os.Environ(), settings, goos, goarch, goVersion)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("building %s/%s: %w", goos, goarch, err)
		}
		name := fmt.Sprintf("ot_%s_%s_%s", version, goos, goarch)
		files := map[string]string{exe: bin}
		for _, extra := range []string{"README.md", "LICENSE"} {
			if _, err := os.Stat(filepath.Join(src, extra)); err == nil {
				files[extra] = filepath.Join(src, extra)
			}
		}
		if goos == "windows" {
			name += ".zip"
			err = packZip(filepath.Join(out, name), files)
		} else {
			name += ".tar.gz"
			err = packTarGz(filepath.Join(out, name), files)
		}
		if err != nil {
			return fmt.Errorf("packing %s: %w", name, err)
		}
		sum, err := sha256File(filepath.Join(out, name))
		if err != nil {
			return err
		}
		sums[goos+"/"+goarch] = sum
		lines = append(lines, sum+"  "+name)
		fmt.Println("built", name)
	}
	checksums := []byte(strings.Join(lines, "\n") + "\n")
	if err := os.WriteFile(filepath.Join(out, sign.ChecksumsFile), checksums, 0o644); err != nil {
		return err
	}
	if key == nil {
		fmt.Println("no -key given: checksums.txt is NOT signed, so this build cannot be published")
	} else {
		sig, err := sign.Sign(*key, checksums, sign.ReleaseComment(version))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, sign.SignatureFile), sig, 0o644); err != nil {
			return err
		}
		fmt.Println("signed checksums.txt")
	}

	if license == "" {
		fmt.Println("no -license given: skipped the Scoop, Homebrew and winget manifests")
	} else if err := packaging(filepath.Join(out, "packaging"), version, site, license, wingetID, sums); err != nil {
		return err
	}

	if verify == "" {
		return nil
	}
	published, err := fetchList(verify)
	if err != nil {
		return fmt.Errorf("reading the published checksums: %w", err)
	}
	lines, differ := compare(checksumList(checksums), checksumList(published))
	fmt.Println()
	for _, line := range lines {
		fmt.Println(line)
	}
	if differ > 0 {
		return fmt.Errorf("%d file(s) are not what commit %s builds as version %s: %s", differ, c.hash, version, verify)
	}
	fmt.Printf("\n%s is what commit %s builds as version %s\n", verify, c.hash, version)
	return nil
}

func packZip(path string, files map[string]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	for _, name := range sortedKeys(files) {
		src := files[name]
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o755)
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return f.Close()
}

func packTarGz(path string, files map[string]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, name := range sortedKeys(files) {
		src := files[name]
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if name == "ot" {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data))}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return f.Close()
}

// sortedKeys fixes the order of files in an archive, so that the same
// source always packs to the same bytes.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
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

// packaging writes the manifests package managers need. They are written
// here rather than kept in the repository because each one embeds the
// hashes of this exact build.
func packaging(dir, version, site, license, wingetID string, sums map[string]string) error {
	if err := os.MkdirAll(filepath.Join(dir, "winget"), 0o755); err != nil {
		return err
	}
	// Release files are served from the project site, under /releases.
	base := fmt.Sprintf("%s/releases/v%s", site, version)
	url := func(goos, goarch, ext string) string {
		return fmt.Sprintf("%s/ot_%s_%s_%s.%s", base, version, goos, goarch, ext)
	}
	home := site

	// Scoop
	scoop := map[string]any{
		"version": version, "description": description, "homepage": home, "license": license,
		"architecture": map[string]any{
			"64bit": map[string]string{"url": url("windows", "amd64", "zip"), "hash": sums["windows/amd64"]},
			"arm64": map[string]string{"url": url("windows", "arm64", "zip"), "hash": sums["windows/arm64"]},
		},
		"bin":      "ot.exe",
		"checkver": map[string]string{"url": home + "/releases/latest.txt", "regex": `([\d.]+)`},
		"autoupdate": map[string]any{
			"architecture": map[string]any{
				"64bit": map[string]string{"url": home + "/releases/v$version/ot_$version_windows_amd64.zip"},
				"arm64": map[string]string{"url": home + "/releases/v$version/ot_$version_windows_arm64.zip"},
			},
			"hash": map[string]string{"url": "$baseurl/checksums.txt"},
		},
	}
	data, err := json.MarshalIndent(scoop, "", "    ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "ot.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}

	vars := map[string]string{
		"Version": version, "Desc": description, "Home": home, "License": license, "ID": wingetID,
		"Publisher": "OTInstaller",
		"DarwinAMD": url("darwin", "amd64", "tar.gz"), "DarwinAMDSum": sums["darwin/amd64"],
		"DarwinARM": url("darwin", "arm64", "tar.gz"), "DarwinARMSum": sums["darwin/arm64"],
		"LinuxAMD": url("linux", "amd64", "tar.gz"), "LinuxAMDSum": sums["linux/amd64"],
		"LinuxARM": url("linux", "arm64", "tar.gz"), "LinuxARMSum": sums["linux/arm64"],
		"WinAMD": url("windows", "amd64", "zip"), "WinAMDSum": strings.ToUpper(sums["windows/amd64"]),
		"WinARM": url("windows", "arm64", "zip"), "WinARMSum": strings.ToUpper(sums["windows/arm64"]),
	}
	files := map[string]string{
		"ot.rb": brewFormula,
		filepath.Join("winget", wingetID+".yaml"):              wingetVersion,
		filepath.Join("winget", wingetID+".installer.yaml"):    wingetInstaller,
		filepath.Join("winget", wingetID+".locale.en-US.yaml"): wingetLocale,
	}
	for name, tmpl := range files {
		var b bytes.Buffer
		if err := template.Must(template.New(name).Parse(tmpl)).Execute(&b, vars); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o644); err != nil {
			return err
		}
	}
	fmt.Println("wrote package manifests to", dir)
	return nil
}

const brewFormula = `class Ot < Formula
  desc "{{.Desc}}"
  homepage "{{.Home}}"
  version "{{.Version}}"
  license "{{.License}}"

  on_macos do
    on_arm do
      url "{{.DarwinARM}}"
      sha256 "{{.DarwinARMSum}}"
    end
    on_intel do
      url "{{.DarwinAMD}}"
      sha256 "{{.DarwinAMDSum}}"
    end
  end

  on_linux do
    on_arm do
      url "{{.LinuxARM}}"
      sha256 "{{.LinuxARMSum}}"
    end
    on_intel do
      url "{{.LinuxAMD}}"
      sha256 "{{.LinuxAMDSum}}"
    end
  end

  def install
    bin.install "ot"
    generate_completions_from_executable(bin/"ot", "completion")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/ot --version")
  end
end
`

const wingetVersion = `PackageIdentifier: {{.ID}}
PackageVersion: {{.Version}}
DefaultLocale: en-US
ManifestType: version
ManifestVersion: 1.6.0
`

const wingetInstaller = `PackageIdentifier: {{.ID}}
PackageVersion: {{.Version}}
InstallerType: zip
NestedInstallerType: portable
NestedInstallerFiles:
  - RelativeFilePath: ot.exe
    PortableCommandAlias: ot
Installers:
  - Architecture: x64
    InstallerUrl: {{.WinAMD}}
    InstallerSha256: {{.WinAMDSum}}
  - Architecture: arm64
    InstallerUrl: {{.WinARM}}
    InstallerSha256: {{.WinARMSum}}
ManifestType: installer
ManifestVersion: 1.6.0
`

const wingetLocale = `PackageIdentifier: {{.ID}}
PackageVersion: {{.Version}}
PackageLocale: en-US
Publisher: {{.Publisher}}
PublisherUrl: {{.Home}}
PackageName: ot
PackageUrl: {{.Home}}
License: {{.License}}
ShortDescription: {{.Desc}}
Tags:
  - osint
  - cli
  - security
ManifestType: defaultLocale
ManifestVersion: 1.6.0
`
