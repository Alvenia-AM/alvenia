// SPDX-License-Identifier: EUPL-1.2

// Package api is the REST administration API under /api/v1/.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Prefix is where the API is served.
const Prefix = "/api/v1/"

// API serves the administration endpoints.
type API struct {
	admin  *admin.Admin
	db     *meta.DB
	auth   *auth.Service
	logger *slog.Logger
}

// New builds the API over the metadata, the users and the administration rules.
func New(
	db *meta.DB,
	authn *auth.Service,
	adm *admin.Admin,
	logger *slog.Logger,
) *API {
	return &API{admin: adm, db: db, auth: authn, logger: logger}
}

type principalKey struct{}

// Handler routes the endpoints; every one but token creation is reserved to administrators.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	admin := map[string]http.HandlerFunc{
		"GET /api/v1/blob-stores":                                   a.listBlobStores,
		"POST /api/v1/blob-stores":                                  a.createBlobStore,
		"GET /api/v1/repositories":                                  a.listRepositories,
		"POST /api/v1/repositories":                                 a.createRepository,
		"GET /api/v1/repositories/{name}":                           a.getRepository,
		"DELETE /api/v1/repositories/{name}":                        a.deleteRepository,
		"PUT /api/v1/repositories/{name}/members":                   a.setMembers,
		"PUT /api/v1/repositories/{name}/permissions/{username}":    a.grant,
		"DELETE /api/v1/repositories/{name}/permissions/{username}": a.revoke,
		"GET /api/v1/users":                                         a.listUsers,
		"POST /api/v1/users":                                        a.createUser,
	}
	for pattern, h := range admin {
		mux.Handle(pattern, a.authenticated(true, h))
	}
	mux.Handle("POST /api/v1/me/tokens", a.authenticated(false, a.createToken))
	return mux
}

// authenticated runs h for an authenticated caller, an administrator when admin is set.
func (a *API) authenticated(
	admin bool,
	h http.HandlerFunc,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := a.auth.Authenticate(r)
		switch {
		case err != nil:
			a.fail(w, r, err)
		case p.UserID == 0:
			a.fail(w, r, core.ErrUnauthenticated)
		case admin && !p.Admin:
			a.fail(w, r, core.ErrForbidden)
		default:
			h(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
		}
	})
}

type errorBody struct {
	Error string `json:"error"`
}

// fail answers err as JSON with its status; an unexpected error is logged and hidden from the client.
func (a *API) fail(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	status := http.StatusInternalServerError
	message := "internal error"
	switch {
	case errors.Is(err, admin.ErrInvalid):
		status, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, meta.ErrNotFound):
		status, message = http.StatusNotFound, err.Error()
	case errors.Is(err, meta.ErrConflict):
		status, message = http.StatusConflict, err.Error()
	case errors.Is(err, core.ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", `Basic realm="alvenia"`)
		status, message = http.StatusUnauthorized, "authentication required"
	case errors.Is(err, core.ErrForbidden):
		status, message = http.StatusForbidden, "forbidden"
	default:
		a.logger.Error("api request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	a.reply(w, status, errorBody{Error: message})
}

func (a *API) reply(
	w http.ResponseWriter,
	status int,
	body any,
) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		a.logger.Warn("api response interrupted", "error", err)
	}
}

// decode reads a JSON body into v, rejecting unknown fields so a typo is not silently ignored.
func decode(
	r *http.Request,
	v any,
) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return admin.Invalid("body: %v", err)
	}
	return nil
}
