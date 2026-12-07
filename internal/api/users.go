// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"net/http"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
)

type userView struct {
	Username string `json:"username"`
	Admin    bool   `json:"admin"`
}

func (a *API) listUsers(
	w http.ResponseWriter,
	r *http.Request,
) {
	users, err := a.auth.Users(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	views := make([]userView, len(users))
	for i, u := range users {
		views[i] = userView{Username: u.Username, Admin: u.Admin}
	}
	a.reply(w, http.StatusOK, views)
}

type createUserRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Admin    bool   `json:"admin"`
}

func (a *API) createUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req createUserRequest
	if err := decode(r, &req); err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.admin.CreateUser(r.Context(), req.Username, req.Password, req.Admin); err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, http.StatusCreated, userView{Username: req.Username, Admin: req.Admin})
}

type createTokenRequest struct {
	Name      string     `json:"name"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type tokenView struct {
	Name      string     `json:"name"`
	Token     string     `json:"token"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// createToken issues a token to the caller, never to another user.
func (a *API) createToken(
	w http.ResponseWriter,
	r *http.Request,
) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	var req createTokenRequest
	if err := decode(r, &req); err != nil {
		a.fail(w, r, err)
		return
	}
	token, err := a.admin.IssueToken(r.Context(), p.UserID, req.Name, req.ExpiresAt)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, http.StatusCreated, tokenView{Name: req.Name, Token: token, ExpiresAt: req.ExpiresAt})
}
