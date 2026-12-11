// SPDX-License-Identifier: EUPL-1.2

// Package alpine serves Alpine package repositories as apk reads them: a line of /etc/apk/repositories names a
// folder, under which apk reads <architecture>/APKINDEX.tar.gz, then the packages it lists beside it.
//
// A hosted repository receives a .apk by PUT at <folder>/<architecture>/<name>-<version>.apk, the folder any
// path such as v3.21/main, its architecture and file name those of its .PKGINFO; a noarch package goes in any
// architecture's folder, as Alpine lists it in each. It reads the .PKGINFO and the checksum of its control stream,
// keeps them as the asset's attributes, and stores the file once. A folder's APKINDEX.tar.gz is computed from
// those attributes when read, so a deleted or cleaned up package leaves it at once, and signed with the
// repository's RSA keys the way apk verifies, a signature stream first: apk reads raw RSA signatures, so an
// Alpine repository's keys are RSA. Clients install them in /etc/apk/keys under the names keys/ lists.
//
// A proxy passes its remote's indexes on, cached and revalidated after the repository's metadata max age, with
// their signatures: clients trust Alpine's own keys. A group is not offered, as for APT and Yum.
package alpine

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// Name is the format's name.
const Name = "alpine"

// indexFile is the index apk reads in an architecture's folder.
const indexFile = "APKINDEX.tar.gz"

var (
	// validSegment is a folder of a repository line, such as v3.21 or main.
	validSegment = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}$`)
	// validArch is an architecture, such as x86_64 or noarch.
	validArch = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	// validName is a package name, as abuild allows it.
	validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	// validVersion is a package version with its release, such as 2.1.1-r0.
	validVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z._~+-]{0,127}$`)
)

// Format is the Alpine format.
type Format struct{}

var (
	_ core.Format     = Format{}
	_ core.Signer     = Format{}
	_ core.KeyLimited = Format{}
	_ core.Ungrouped  = Format{}
)

func (Format) Name() string {
	return Name
}

func (Format) SignsIndexes() {}

func (Format) Ungrouped() {}

// SigningAlgorithms is RSA only: apk verifies raw RSA signatures.
func (Format) SigningAlgorithms() []signing.Algorithm {
	return []signing.Algorithm{signing.RSA4096}
}

// Mutable is true for the indexes: a package never changes.
func (Format) Mutable(
	p string,
) bool {
	return path.Base(p) == indexFile
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		upload(w, r, repo, svc, p)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case repo.Type == meta.Hosted && read && strings.HasPrefix(p, "keys/"):
			serveKeys(w, r, repo, svc, strings.TrimPrefix(p, "keys/"))
		case repo.Type == meta.Hosted && read && path.Base(p) == indexFile:
			serveIndex(w, r, repo, svc, path.Dir(p))
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// folderOf splits the path of a file in an architecture's folder into that folder and the architecture, false
// for a path apk does not read.
func folderOf(
	p string,
) (folder string, arch string, ok bool) {
	segments := strings.Split(p, "/")
	if len(segments) < 2 {
		return "", "", false
	}
	for _, s := range segments[:len(segments)-2] {
		if !validSegment.MatchString(s) {
			return "", "", false
		}
	}
	arch = segments[len(segments)-2]
	return path.Dir(p), arch, validArch.MatchString(arch)
}

// upload stores a .apk at the path its .PKGINFO gives: its architecture's folder, unless noarch, and its name
// and version.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	_, arch, ok := folderOf(p)
	if !ok || !strings.HasSuffix(p, ".apk") {
		http.Error(w, "upload a package at <folder>/<architecture>/<name>-<version>.apk, such as v3.21/main/x86_64/tree-2.1.1-r0.apk", http.StatusBadRequest)
		return
	}
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, ".apk", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	info, err := readPackage(spooled)
	switch {
	case errors.Is(err, errInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		svc.WriteError(w, r, err)
		return
	}
	if info.Arch != arch && info.Arch != "noarch" {
		http.Error(w, "the package is for "+info.Arch+", not "+arch, http.StatusBadRequest)
		return
	}
	if want := info.Name + "-" + info.Version + ".apk"; path.Base(p) != want {
		http.Error(w, "the package "+info.Name+" "+info.Version+" is named "+want, http.StatusBadRequest)
		return
	}
	attributes, err := json.Marshal(info)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: "application/vnd.apk",
		Component:   &meta.ComponentKey{Name: info.Name, Version: info.Version},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "package already exists: "+p, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

// keyName is the name apk finds a key under in /etc/apk/keys, the one its signatures give.
func keyName(
	k *signing.Key,
) string {
	return "alvenia-" + strings.ToLower(k.KeyID()) + ".rsa.pub"
}

// serveKeys answers keys/, the names of the keys repo signs with, one a line, the current one first, or one of
// them, a PEM public key as apk reads it.
func serveKeys(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	name string,
) {
	keys, err := svc.SigningKeys(r.Context(), repo)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	body, err := keysFile(keys, name)
	switch {
	case err != nil:
		svc.WriteError(w, r, err)
	case body == "":
		http.NotFound(w, r)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}
}

// keysFile is the names of keys, one a line, for name empty, else the PEM public key of that name; empty when no
// key has it.
func keysFile(
	keys []*signing.Key,
	name string,
) (string, error) {
	var body strings.Builder
	for _, k := range keys {
		switch {
		case name == "":
			body.WriteString(keyName(k) + "\n")
		case name == keyName(k):
			return publicPEM(k)
		}
	}
	return body.String(), nil
}

// publicPEM is the public part of k as a PEM block, as apk reads a key.
func publicPEM(
	k *signing.Key,
) (string, error) {
	private, ok := k.RSA()
	if !ok {
		return "", errNotRSA
	}
	der, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}
