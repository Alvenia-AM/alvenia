// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"maps"
	"net/http"
	"strings"
)

func (a *Admin) loadUsers(
	r *http.Request,
) (any, error) {
	return a.ui.auth.Users(r.Context())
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
	a.answer(w, r, err, platformBase+"users/"+name+"?done=created", "admin-user-new", loadNewUser)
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
	_, err := a.rules.UpdateUser(r.Context(), name, r.PostFormValue("admin") == "on", password)
	a.answer(w, r, err, platformBase+"users/"+name+"?done=saved", "admin-user", a.loadUser)
}

func (a *Admin) deleteUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteUser(r.Context(), r.PathValue("name"))
	a.answer(w, r, err, platformBase+"users?done=deleted", "admin-user", a.loadUser)
}
