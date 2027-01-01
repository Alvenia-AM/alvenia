// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// signedPath is what the MAC of a signed path is computed over, apart from the other uses of the index keys.
const signedPath = "signed path"

// SignedTTL is how long a signed path reads: the time a client takes from the address to the download.
const SignedTTL = 10 * time.Minute

// SignPath returns the query that lets a client read the path, as a request gives it (/repository/<org>/<repo>/
// ...), without credentials for SignedTTL: an archive a registry hands a client that sends no credentials with
// its download, as Terraform's. It implements core.URLSigner.
func (s *Service) SignPath(
	path string,
) url.Values {
	q, _ := s.sign(signedPath, path)
	return q
}

// signedUpload is what the MAC of a path signed for an upload is computed over, apart from a read's.
const signedUpload = "signed upload"

// SignUpload returns the query that lets a client PUT to the path, as a request gives it, without credentials
// for SignedTTL, and its expiry, to the second, as the query carries it: the upload address a Git LFS batch hands
// a client that sends none with its upload, whose content must then hash to what the path names. It implements
// core.UploadSigner.
func (s *Service) SignUpload(
	path string,
) (url.Values, time.Time) {
	return s.sign(signedUpload, path)
}

// sign returns the query signing path for what until SignedTTL from now, and that moment.
func (s *Service) sign(
	what string,
	path string,
) (url.Values, time.Time) {
	expires := s.now().Add(SignedTTL).Truncate(time.Second)
	stamp := strconv.FormatInt(expires.Unix(), 10)
	_, mac := s.keys.Index(what, path+"\n"+stamp)
	return url.Values{"expires": {stamp}, "signature": {hex.EncodeToString(mac)}}, expires
}

// signedRead reports whether r reads, with a signature still valid, the path that was signed; any index key
// present checks it, so a rotation in progress breaks no address handed out.
func (s *Service) signedRead(
	r *http.Request,
) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && s.signedFor(signedPath, r)
}

// signedPut reports whether r uploads, with a signature still valid, to the path that was signed for it.
func (s *Service) signedPut(
	r *http.Request,
) bool {
	return r.Method == http.MethodPut && s.signedFor(signedUpload, r)
}

// signedFor reports whether the path of r was signed for what, with a signature still valid.
func (s *Service) signedFor(
	what string,
	r *http.Request,
) bool {
	q := r.URL.Query()
	expires, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil || !s.now().Before(time.Unix(expires, 0)) {
		return false
	}
	mac, err := hex.DecodeString(q.Get("signature"))
	if err != nil {
		return false
	}
	return s.signed(what, r.URL.Path+"\n"+q.Get("expires"), mac)
}
