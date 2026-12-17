// SPDX-License-Identifier: EUPL-1.2

// Package api is the REST administration API under /api/v1beta/.
//
// The contract api/openapi.yaml is the source: the routes, the request and the
// response types are generated from it (openapi.gen.go), and every request is
// validated against it before a handler runs. Who may call an operation is
// read from the contract too: its security requirement names the admin role,
// or none. Errors are RFC 9457 problem details.
package api

//go:generate go tool oapi-codegen -config oapi-codegen.yaml ../../api/openapi.yaml

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	middleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Prefix is where the API is served.
const Prefix = "/api/v1beta/"

// adminRole is the role of the contract's security requirements that only the platform administrator holds.
const adminRole = "admin"

// maxBody bounds a request body; the largest the API takes is a blob store configuration.
const maxBody = 1 << 20

// API serves the administration endpoints.
type API struct {
	admin  *admin.Admin
	db     *meta.DB
	auth   *auth.Service
	logger *slog.Logger
	// spec validates requests, contract is the served document and router finds the operations of a path.
	spec     *openapi3.T
	contract GetOpenAPI200JSONResponse
	router   routers.Router
}

var _ StrictServerInterface = (*API)(nil)

// New builds the API over the metadata, the users and the administration rules, from its contract.
func New(
	db *meta.DB,
	authn *auth.Service,
	adm *admin.Admin,
	logger *slog.Logger,
) (*API, error) {
	a := &API{admin: adm, db: db, auth: authn, logger: logger}
	spec, err := GetSwagger()
	if err != nil {
		return nil, fmt.Errorf("load the API contract: %w", err)
	}
	raw, err := spec.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("encode the API contract: %w", err)
	}
	if err := json.Unmarshal(raw, &a.contract); err != nil {
		return nil, fmt.Errorf("decode the API contract: %w", err)
	}
	// The paths of the contract are relative to its server, /api/v1beta, which the handler strips.
	spec.Servers = nil
	if a.router, err = gorillamux.NewRouter(spec); err != nil {
		return nil, fmt.Errorf("route the API contract: %w", err)
	}
	a.spec = spec
	return a, nil
}

type principalKey struct{}

// principal is the caller, authenticated by Handler before any operation runs.
func principal(
	ctx context.Context,
) auth.Principal {
	p, _ := ctx.Value(principalKey{}).(auth.Principal)
	return p
}

// Handler authenticates the caller, validates the request against the contract, then runs the operation.
func (a *API) Handler() http.Handler {
	validate := middleware.OapiRequestValidatorWithOptions(a.spec, &middleware.Options{
		Options:              openapi3filter.Options{AuthenticationFunc: authorize},
		ErrorHandlerWithOpts: a.invalid,
	})
	mux := http.NewServeMux()
	strict := NewStrictHandlerWithOptions(a, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  a.badRequest,
		ResponseErrorHandlerFunc: a.fail,
	})
	routes := HandlerWithOptions(strict, StdHTTPServerOptions{BaseRouter: mux, ErrorHandlerFunc: a.badRequest})
	outer := http.NewServeMux()
	outer.Handle("GET "+Prefix+"docs", serveDocs("docs/index.html"))
	outer.Handle("GET "+Prefix+"docs/redoc.standalone.js", serveDocs("docs/redoc.standalone.js"))
	outer.Handle(Prefix, http.StripPrefix(strings.TrimSuffix(Prefix, "/"), a.authenticate(validate(routes))))
	return outer
}

// GetOpenAPI serves the contract the API was generated from.
func (a *API) GetOpenAPI(
	_ context.Context,
	_ GetOpenAPIRequestObject,
) (GetOpenAPIResponseObject, error) {
	return a.contract, nil
}

// authenticate puts the caller in the request context, anonymous when it sent no credentials.
func (a *API) authenticate(
	next http.Handler,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Answers carry users, permissions and once-shown tokens: no cache keeps them.
		w.Header().Set("Cache-Control", "no-store")
		p, err := a.auth.Authenticate(r)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

// authorize checks one security requirement of the operation: a known caller, an administrator for the admin role.
func authorize(
	_ context.Context,
	in *openapi3filter.AuthenticationInput,
) error {
	p := principal(in.RequestValidationInput.Request.Context())
	switch {
	case p.UserID == 0:
		return core.ErrUnauthenticated
	// A token reaches an organization, not the platform: platform operations need a password or a web session.
	case slices.Contains(in.Scopes, adminRole) && !p.PlatformAdmin:
		return core.ErrForbidden
	default:
		return nil
	}
}

// invalid answers a request the contract refuses, or a security requirement no credential met.
func (a *API) invalid(
	_ context.Context,
	err error,
	w http.ResponseWriter,
	r *http.Request,
	opts middleware.ErrorHandlerOpts,
) {
	var security *openapi3filter.SecurityRequirementsError
	switch {
	// Checking security reads the body, so a too large one surfaces as a security failure.
	case errors.As(err, new(*http.MaxBytesError)):
		a.badRequest(w, r, err)
	case errors.As(err, &security):
		// Every alternative failed for the same caller: forbidden if any knew them, unauthenticated otherwise.
		for _, e := range security.Errors {
			if errors.Is(e, core.ErrForbidden) {
				a.fail(w, r, core.ErrForbidden)
				return
			}
		}
		a.fail(w, r, core.ErrUnauthenticated)
	// The middleware reports a known path with another method as not found.
	case errors.Is(err, routers.ErrMethodNotAllowed):
		w.Header().Set("Allow", strings.Join(a.allowed(r), ", "))
		a.problem(w, http.StatusMethodNotAllowed, "")
	case opts.StatusCode == http.StatusNotFound:
		a.fail(w, r, fmt.Errorf("%w: %s", meta.ErrNotFound, r.URL.Path))
	default:
		a.badRequest(w, r, err)
	}
}

// allowed lists the methods the contract defines for the path of r.
func (a *API) allowed(
	r *http.Request,
) []string {
	var methods []string
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, _, err := a.router.FindRoute(probe); err == nil {
			methods = append(methods, m)
		}
	}
	return methods
}

// badRequest answers a request the contract or the handler could not take: too large, or invalid.
func (a *API) badRequest(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
		a.problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the body exceeds %d bytes", tooLarge.Limit))
		return
	}
	a.fail(w, r, admin.Invalid("refusal.request", "Detail", validationDetail(err)))
}

// validationDetail keeps the reason of a refused request and drops the schema dump kin-openapi appends.
func validationDetail(
	err error,
) string {
	var schema *openapi3.SchemaError
	if errors.As(err, &schema) {
		return schema.Error()
	}
	reason, _, _ := strings.Cut(err.Error(), "\nSchema:")
	return reason
}

// fail answers err as a problem with its status; an unexpected error is logged and hidden from the client.
func (a *API) fail(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	switch {
	case errors.Is(err, admin.ErrInvalid):
		a.refusal(w, http.StatusBadRequest, err)
	case errors.Is(err, meta.ErrNotFound):
		a.problem(w, http.StatusNotFound, err.Error())
	case errors.Is(err, meta.ErrConflict):
		a.refusal(w, http.StatusConflict, err)
	case errors.Is(err, core.ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", `Basic realm="alvenia"`)
		a.problem(w, http.StatusUnauthorized, "")
	case errors.Is(err, core.ErrForbidden):
		a.problem(w, http.StatusForbidden, "")
	default:
		a.logger.Error("api request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		a.problem(w, http.StatusInternalServerError, "")
	}
}

// refusal writes a refused request as a problem, with the code of its message when it has one.
func (a *API) refusal(
	w http.ResponseWriter,
	status int,
	err error,
) {
	var coded *i18n.Error
	code := ""
	if errors.As(err, &coded) {
		code = coded.Code()
	}
	a.write(w, status, err.Error(), code)
}

// problem writes an RFC 9457 problem; detail is left out when empty.
func (a *API) problem(
	w http.ResponseWriter,
	status int,
	detail string,
) {
	a.write(w, status, detail, "")
}

func (a *API) write(
	w http.ResponseWriter,
	status int,
	detail string,
	code string,
) {
	body := Problem{Type: "about:blank", Title: http.StatusText(status), Status: status}
	if detail != "" {
		body.Detail = &detail
	}
	if code != "" {
		body.Code = &code
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		a.logger.Warn("api response interrupted", "error", err)
	}
}
