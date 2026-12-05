package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/sign"
)

/* What is published under /registry: index.json, every manifest in one
   file, and index.json.minisig, its signature. Copies of ot fetch them once a
   day and use the manifests in place of their built-in ones when the index is
   newer (internal/registry/index.go).

   With the release key the index is made from the manifests in this tree and
   signed. Without it, the index the live site publishes is checked and
   published again, so that a deploy by someone without the key does not take
   it away. */

type indexOpts struct {
	// keyPath is the secret key file, or "" to keep the live index.
	keyPath string
	loadKey func(path string) (sign.SecretKey, error)
	// carryFrom is the /registry address of the live site, or "" to publish
	// no index when there is no key.
	carryFrom string
	keys      []sign.PublicKey
	http      *http.Client
	// now gives the serial of a new index.
	now func() time.Time
}

// publishIndex writes the registry directory and says what it holds.
func publishIndex(ctx context.Context, dir string, o indexOpts) (string, error) {
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	var data, sig []byte
	var what string
	switch {
	case o.keyPath != "":
		key, err := o.loadKey(o.keyPath)
		if err != nil {
			return "", err
		}
		manifests, err := registry.BuiltinManifests()
		if err != nil {
			return "", err
		}
		serial := o.now().Unix()
		if data, err = registry.MakeIndex(serial, manifests); err != nil {
			return "", err
		}
		if sig, err = sign.Sign(key, data, registry.IndexComment(serial)); err != nil {
			return "", err
		}
		what = fmt.Sprintf("signed a new registry index of %d tools", len(manifests))
	case o.carryFrom != "":
		var err error
		if data, err = fetch(ctx, o.http, o.carryFrom+"/"+registry.IndexFile, registry.MaxIndexSize); err != nil {
			return "", err
		}
		if sig, err = fetch(ctx, o.http, o.carryFrom+"/"+registry.IndexSignatureFile, 4096); err != nil {
			return "", err
		}
		idx, err := registry.VerifyIndex(o.keys, data, sig)
		if err != nil {
			return "", fmt.Errorf("the live registry index: %w", err)
		}
		what = fmt.Sprintf("kept the live registry index of %s (no -key given, so the manifests in this tree are not published)", time.Unix(idx.Serial, 0).UTC().Format(time.RFC3339))
	default:
		return "no registry index: no -key given and -carry is off", nil
	}
	// The index is checked as a copy of ot would check it before it goes out.
	if _, err := registry.VerifyIndex(o.keys, data, sig); err != nil {
		return "", fmt.Errorf("the registry index would be refused: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, registry.IndexFile), data, 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, registry.IndexSignatureFile), sig, 0o644); err != nil {
		return "", err
	}
	return what, nil
}
