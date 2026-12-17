// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"maps"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// loadUsers lists the page of the accounts whose name holds the search of the link. Names are sealed: every
// account is opened, sorted by name and filtered before the page is cut, with or without a search.
func (a *Admin) loadUsers(
	r *http.Request,
) (any, error) {
	users, err := a.ui.auth.Users(r.Context())
	if err != nil {
		return nil, err
	}
	kept := named(users, queryOf(r), func(u auth.Principal) []string { return []string{u.Username} })
	page := meta.Slice(kept, windowOf(r))
	return newListData(r, page, page.Rows, "count.users", platformBase+"users"), nil
}

func (a *Admin) users(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-users", a.loadUsers, "")
}

// loadNewUser is what a refused form sent, shown again but for the password.
func loadNewUser(
	r *http.Request,
) (any, error) {
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	form := maps.Clone(r.PostForm)
	form.Del("password")
	return form, nil
}

func (a *Admin) newUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-user-new", loadNewUser, "")
}

func (a *Admin) createUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := strings.TrimSpace(r.PostFormValue("username"))
	err := a.rules.CreateUser(r.Context(), name, r.PostFormValue("password"), r.PostFormValue("admin") == "on")
	a.answer(w, r, err, platformBase+"users/"+name, "created", "admin-user-new", loadNewUser)
}

// loadUser reads the user named in the path.
func (a *Admin) loadUser(
	r *http.Request,
) (any, error) {
	return a.ui.auth.UserByName(r.Context(), r.PathValue("name"))
}

func (a *Admin) user(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-user", a.loadUser, "")
}

func (a *Admin) updateUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := r.PathValue("name")
	var password *string
	if p := r.PostFormValue("password"); p != "" {
		password = &p
	}
	// The form shows the state of the account: an unchecked box enables it.
	disabled := r.PostFormValue("disabled") == "on"
	change := admin.UserChange{Admin: r.PostFormValue("admin") == "on", Password: password, Disabled: &disabled}
	_, err := a.rules.UpdateUser(r.Context(), a.ui.caller(r), name, change)
	a.answer(w, r, err, platformBase+"users/"+name, "saved", "admin-user", a.loadUser)
}

func (a *Admin) deleteUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteUser(r.Context(), r.PathValue("name"))
	a.answer(w, r, err, platformBase+"users", "deleted", "admin-user", a.loadUser)
}
