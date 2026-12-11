// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"crypto/hmac"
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
	expires := strconv.FormatInt(s.now().Add(SignedTTL).Unix(), 10)
	_, mac := s.keys.Index(signedPath, path+"\n"+expires)
	return url.Values{"expires": {expires}, "signature": {hex.EncodeToString(mac)}}
}

// signedRead reports whether r reads, with a signature still valid, the path that was signed; any index key
// present checks it, so a rotation in progress breaks no address handed out.
func (s *Service) signedRead(
	r *http.Request,
) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	q := r.URL.Query()
	expires, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil || !s.now().Before(time.Unix(expires, 0)) {
		return false
	}
	mac, err := hex.DecodeString(q.Get("signature"))
	if err != nil {
		return false
	}
	for _, want := range s.keys.Indexes(signedPath, r.URL.Path+"\n"+q.Get("expires")) {
		if hmac.Equal(mac, want) {
			return true
		}
	}
	return false
}
