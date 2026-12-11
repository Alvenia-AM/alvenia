// SPDX-License-Identifier: EUPL-1.2

package alpine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
	"github.com/alvenia-am/alvenia/internal/snapshot"
)

// errNotRSA means a key cannot sign the way apk verifies; an Alpine repository only gets RSA keys.
var errNotRSA = errors.New("an Alpine repository signs with RSA keys only")

// serveIndex answers the APKINDEX.tar.gz of folder, computed once per state of its packages and signed.
func serveIndex(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	folder string,
) {
	if _, _, ok := folderOf(folder + "/" + indexFile); !ok {
		http.NotFound(w, r)
		return
	}
	set, err := svc.Snapshot(r.Context(), repo, folder, folder+"/", func(ctx context.Context) (snapshot.Set, error) {
		index, err := computeIndex(ctx, svc, repo, folder)
		return snapshot.Set{indexFile: index}, err
	})
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(set[indexFile]))
}

// computeIndex lists the packages of folder, those right in it, and signs the list: a stream of the signatures
// of each key, then the gzipped tarball of APKINDEX and DESCRIPTION, as abuild-sign writes it.
func computeIndex(
	ctx context.Context,
	svc *core.Service,
	repo meta.Repository,
	folder string,
) ([]byte, error) {
	assets, err := svc.IndexedDirectlyUnder(ctx, repo, folder+"/")
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, a := range assets {
		var info pkgInfo
		if err := json.Unmarshal(a.Attributes, &info); err != nil {
			return nil, fmt.Errorf("package %s in %s: %w", a.Path, repo.Name, err)
		}
		entries = append(entries, info.entry(a.Size))
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: no package in %s of %s", core.ErrNotFound, folder, repo.Name)
	}
	slices.Sort(entries)
	keys, err := svc.SigningKeys(ctx, repo)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	index, err := gzipTar(now, true, map[string][]byte{
		"DESCRIPTION": []byte(repo.Name + " " + folder),
		"APKINDEX":    []byte(strings.Join(entries, "\n") + "\n"),
	})
	if err != nil {
		return nil, err
	}
	signatures, err := sign(keys, index, now)
	if err != nil {
		return nil, err
	}
	return append(signatures, index...), nil
}

// sign is the signature stream of index: an entry .SIGN.RSA256.<key name> per key, the PKCS#1 v1.5 signature of
// index's SHA-256, cut without the tar end blocks so that apk reads on into the index.
func sign(
	keys []*signing.Key,
	index []byte,
	now time.Time,
) ([]byte, error) {
	if len(keys) == 0 {
		return nil, signing.ErrNoKey
	}
	digest := sha256.Sum256(index)
	files := map[string][]byte{}
	for _, k := range keys {
		private, ok := k.RSA()
		if !ok {
			return nil, errNotRSA
		}
		signature, err := rsa.SignPKCS1v15(rand.Reader, private, crypto.SHA256, digest[:])
		if err != nil {
			return nil, fmt.Errorf("sign with %s: %w", k.Fingerprint(), err)
		}
		files[".SIGN.RSA256."+keyName(k)] = signature
	}
	return gzipTar(now, false, files)
}

// gzipTar is the gzipped tarball of files, owned by root, in name order; complete ends it with the tar end
// blocks, which a signature stream lacks.
func gzipTar(
	now time.Time,
	complete bool,
	files map[string][]byte,
) ([]byte, error) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	t := tar.NewWriter(gz)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(files[name])),
			ModTime:  now,
			Typeflag: tar.TypeReg,
			Uname:    "root",
			Gname:    "root",
			Format:   tar.FormatUSTAR,
		}
		if err := t.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := t.Write(files[name]); err != nil {
			return nil, err
		}
	}
	finish := t.Flush
	if complete {
		finish = t.Close
	}
	if err := finish(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
