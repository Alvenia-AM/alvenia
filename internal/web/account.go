// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxTokenDays is the longest lifetime the tokens page accepts; leaving the field empty means no expiry.
const maxTokenDays = 36500

// errTokenNameTaken refuses a token named as one the caller already has.
var errTokenNameTaken = errors.New("token name taken")

// Account serves the pages of the signed-in user about their own account: the tokens they issued.
type Account struct {
	ui    *UI
	rules *admin.Admin
	pages pageSet
}

// NewAccount parses the tokens page over the shared layout.
func NewAccount(
	ui *UI,
	rules *admin.Admin,
) (*Account, error) {
	pages, err := parsePages(ui.catalog, []string{"tokens"})
	if err != nil {
		return nil, err
	}
	return &Account{ui: ui, rules: rules, pages: pages}, nil
}

// Mount adds the account routes to mux.
func (a *Account) Mount(
	mux *http.ServeMux,
) {
	mux.Handle("GET /tokens", a.signedIn(a.tokens))
	mux.Handle("POST /tokens", a.signedIn(a.issue))
	mux.Handle("POST /tokens/{name}/revoke", a.signedIn(a.revoke))
}

func (a *Account) signedIn(
	h func(http.ResponseWriter, *http.Request, auth.Principal),
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := a.ui.caller(r)
		if p.UserID == 0 {
			a.ui.fail(w, r, core.ErrUnauthenticated)
			return
		}
		h(w, r, p)
	})
}

type tokensData struct {
	Tokens []auth.Token
	// Organizations are those a new token may reach, the caller's.
	Organizations []auth.OrganizationRole
	// Issued is the value of the token just created, shown this once.
	Issued     string
	IssuedName string
	Done       string
}

func (a *Account) tokens(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
) {
	a.render(w, r, p, http.StatusOK, tokensData{Done: takeDone(w, r)}, nil)
}

func (a *Account) issue(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	var expiresAt *time.Time
	if days := strings.TrimSpace(r.PostFormValue("expires_days")); days != "" {
		// The upper bound keeps AddDate far from overflowing; the expiry itself is checked by IssueToken.
		n, err := strconv.Atoi(days)
		if err != nil || n < 1 || n > maxTokenDays {
			a.render(w, r, p, http.StatusBadRequest, tokensData{}, admin.Invalid("refusal.token.lifetime", "Max", maxTokenDays))
			return
		}
		t := time.Now().AddDate(0, 0, n)
		expiresAt = &t
	}
	token, err := a.rules.IssueToken(r.Context(), p, r.PostFormValue("organization"), name, expiresAt)
	switch {
	case err == nil:
		a.render(w, r, p, http.StatusCreated, tokensData{Issued: token, IssuedName: name, Done: "done.issued"}, nil)
	case errors.Is(err, admin.ErrInvalid):
		a.render(w, r, p, http.StatusBadRequest, tokensData{}, err)
	case errors.Is(err, meta.ErrConflict):
		a.render(w, r, p, http.StatusConflict, tokensData{}, i18n.NewError(errTokenNameTaken, "refusal.token.name-taken", "Name", name))
	default:
		a.ui.fail(w, r, err)
	}
}

func (a *Account) revoke(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
) {
	err := a.ui.auth.RevokeToken(r.Context(), p.UserID, r.PathValue("name"))
	if err != nil && !errors.Is(err, meta.ErrNotFound) {
		a.ui.fail(w, r, err)
		return
	}
	redirectDone(w, r, "/tokens", "revoked")
}

// render shows the tokens of p; a refused form is shown again with its reason.
func (a *Account) render(
	w http.ResponseWriter,
	r *http.Request,
	p auth.Principal,
	status int,
	data tokensData,
	refused error,
) {
	var listErr error
	if data.Tokens, listErr = a.ui.auth.Tokens(r.Context(), p.UserID); listErr != nil {
		// A token just issued is shown once: losing the list is better than losing its value.
		if data.Issued == "" {
			a.ui.fail(w, r, listErr)
			return
		}
		a.ui.logger.Error("list tokens after issuing one", "error", listErr)
	}
	if data.Organizations, listErr = a.ui.auth.Organizations(r.Context(), p); listErr != nil {
		if data.Issued == "" {
			a.ui.fail(w, r, listErr)
			return
		}
		a.ui.logger.Error("list the organizations of the caller", "error", listErr)
	}
	pg := a.ui.newPage(r, "tokens", data)
	if refused != nil {
		pg.Error = a.ui.reason(r, refused)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The value of a new token must not stay in a cache.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := a.pages[pg.Lang]["tokens"].Execute(w, pg); err != nil {
		a.ui.logger.Warn("page rendering interrupted", "page", "tokens", "error", err)
	}
}
