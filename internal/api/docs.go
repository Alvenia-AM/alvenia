// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"embed"
	"net/http"
)

// docs is the readable documentation of the contract, rendered in the browser by Redoc.
//
//go:embed docs/index.html docs/redoc.standalone.js
var docs embed.FS

// docsPolicy lets Redoc style its page inline and run its search in a worker built from a blob.
const docsPolicy = "default-src 'self'; style-src 'self' 'unsafe-inline'; worker-src blob:; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'"

// serveDocs serves one file of the documentation, to anyone, as the contract itself.
func serveDocs(
	file string,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", docsPolicy)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeFileFS(w, r, docs, file)
	}
}
