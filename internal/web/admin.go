// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Admin serves the administration pages; it is mounted only through Handler's /admin/ routes,
// each guarded by onlyAdmins, so the other pages never carry its forms.
type Admin struct {
	ui      *UI
	rules   *admin.Admin
	formats []string
	page    *template.Template
}

// NewAdmin parses the administration page over the shared layout.
func NewAdmin(
	ui *UI,
	rules *admin.Admin,
	formats []string,
) (*Admin, error) {
	page, err := parsePage("admin")
	if err != nil {
		return nil, err
	}
	return &Admin{ui: ui, rules: rules, formats: formats, page: page}, nil
}

// Mount adds the administration routes to mux.
func (a *Admin) Mount(
	mux *http.ServeMux,
) {
	mux.Handle("GET /admin/{$}", a.onlyAdmins(a.overview))
	mux.Handle("POST /admin/repositories", a.onlyAdmins(a.createRepository))
	mux.Handle("POST /admin/users", a.onlyAdmins(a.createUser))
	mux.Handle("POST /admin/permissions", a.onlyAdmins(a.setPermission))
	mux.Handle("POST /admin/starter", a.onlyAdmins(a.createStarterSet))
}

// doneMessages are the confirmations a successful form redirects to; any other value of done shows none,
// so a link cannot make the page say something else.
var doneMessages = map[string]string{
	"repository": "Repository created.",
	"user":       "User created.",
	"permission": "Permission saved.",
	"starter":    "Hosted, proxy and group repositories created.",
}

func (a *Admin) onlyAdmins(
	h http.HandlerFunc,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := a.ui.caller(r)
		switch {
		case p.UserID == 0:
			a.ui.fail(w, r, core.ErrUnauthenticated)
		case !p.Admin:
			a.ui.fail(w, r, core.ErrForbidden)
		default:
			h(w, r)
		}
	})
}

type overviewData struct {
	Repositories []meta.Repository
	BlobStores   []meta.BlobStore
	Users        []auth.Principal
	Formats      []string
	// Starters are the served formats a quick start can set up.
	Starters []string
	Done     string
}

func (a *Admin) overview(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.render(w, r, http.StatusOK, doneMessages[r.URL.Query().Get("done")], nil)
}

// render shows the page; a refused form is shown again with its reason.
func (a *Admin) render(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	done string,
	refused error,
) {
	ctx := r.Context()
	data := overviewData{Formats: a.formats, Starters: a.rules.StarterFormats(), Done: done}
	var err error
	if data.Repositories, err = a.ui.db.Repositories(ctx); err == nil {
		if data.BlobStores, err = a.ui.db.BlobStores(ctx); err == nil {
			data.Users, err = a.ui.auth.Users(ctx)
		}
	}
	if err != nil {
		a.ui.fail(w, r, err)
		return
	}
	p := page{User: a.ui.caller(r), Page: "admin", Data: data}
	if refused != nil {
		p.Error = strings.TrimPrefix(refused.Error(), admin.ErrInvalid.Error()+": ")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.page.Execute(w, p); err != nil {
		a.ui.logger.Warn("page rendering interrupted", "page", "admin", "error", err)
	}
}

// answer redirects after a successful form, or shows the page again with the refusal.
func (a *Admin) answer(
	w http.ResponseWriter,
	r *http.Request,
	err error,
	done string,
) {
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin/?done="+done, http.StatusSeeOther)
	case errors.Is(err, admin.ErrInvalid):
		a.render(w, r, http.StatusBadRequest, "", err)
	case errors.Is(err, meta.ErrConflict), errors.Is(err, meta.ErrNotFound):
		a.render(w, r, http.StatusConflict, "", err)
	default:
		a.ui.fail(w, r, err)
	}
}

func (a *Admin) createRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	spec := admin.RepositorySpec{
		Name:          r.PostFormValue("name"),
		Format:        r.PostFormValue("format"),
		Type:          r.PostFormValue("type"),
		BlobStore:     r.PostFormValue("blob_store"),
		RemoteURL:     strings.TrimSpace(r.PostFormValue("remote_url")),
		AnonymousRead: r.PostFormValue("anonymous_read") == "on",
	}
	if spec.Type == string(meta.Group) {
		spec.BlobStore = ""
		for _, m := range strings.Split(r.PostFormValue("members"), ",") {
			if m = strings.TrimSpace(m); m != "" {
				spec.Members = append(spec.Members, m)
			}
		}
	}
	if days := strings.TrimSpace(r.PostFormValue("cleanup_unused_days")); days != "" {
		n, err := strconv.Atoi(days)
		if err != nil {
			a.answer(w, r, admin.Invalid("cleanup days must be a number"), "")
			return
		}
		spec.CleanupUnusedDays = n
	}
	if hours := strings.TrimSpace(r.PostFormValue("metadata_max_age_hours")); hours != "" {
		n, err := strconv.Atoi(hours)
		if err != nil {
			a.answer(w, r, admin.Invalid("metadata max age must be a number of hours"), "")
			return
		}
		age, err := admin.MetadataMaxAge(n, time.Hour)
		if err != nil {
			a.answer(w, r, err, "")
			return
		}
		spec.MetadataMaxAge = &age
	}
	_, err := a.rules.CreateRepository(r.Context(), spec)
	a.answer(w, r, err, "repository")
}

func (a *Admin) createStarterSet(
	w http.ResponseWriter,
	r *http.Request,
) {
	_, err := a.rules.CreateStarterSet(r.Context(), r.PostFormValue("format"), r.PostFormValue("blob_store"))
	a.answer(w, r, err, "starter")
}

func (a *Admin) createUser(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.CreateUser(r.Context(), r.PostFormValue("username"), r.PostFormValue("password"), r.PostFormValue("admin") == "on")
	a.answer(w, r, err, "user")
}

func (a *Admin) setPermission(
	w http.ResponseWriter,
	r *http.Request,
) {
	repo, user := r.PostFormValue("repository"), r.PostFormValue("username")
	var err error
	if perm := r.PostFormValue("permission"); perm == "none" {
		err = a.rules.Revoke(r.Context(), repo, user)
	} else {
		err = a.rules.Grant(r.Context(), repo, user, auth.Permission(perm))
	}
	a.answer(w, r, err, "permission")
}
