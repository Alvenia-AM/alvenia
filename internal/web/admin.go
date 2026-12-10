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
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Admin serves the administration, one section per kind of object, each action applying the same rule as
// its route of the REST API. It is mounted only through Handler, every route guarded by onlyAdmins.
type Admin struct {
	ui      *UI
	rules   *admin.Admin
	formats []string
	pages   map[string]*template.Template
}

// adminEntry is an entry of the administration menu.
type adminEntry struct {
	Key   string
	URL   string
	Icon  string
	Label string
}

var adminMenu = []adminEntry{
	{Key: "repositories", URL: "/admin/repositories", Icon: "server", Label: "Repositories"},
	{Key: "blob-stores", URL: "/admin/blob-stores", Icon: "database", Label: "Blob stores"},
	{Key: "users", URL: "/admin/users", Icon: "users", Label: "Users"},
}

// adminSections are the administration pages, each drawn inside the frame of admin-frame.html, with the
// entry of the menu each belongs to.
var adminSections = map[string]string{
	"admin-repositories":   "repositories",
	"admin-repository":     "repositories",
	"admin-repository-new": "repositories",
	"admin-blob-stores":    "blob-stores",
	"admin-blob-store":     "blob-stores",
	"admin-blob-store-new": "blob-stores",
	"admin-users":          "users",
	"admin-user":           "users",
	"admin-user-new":       "users",
}

// NewAdmin parses the administration pages over the shared layout.
func NewAdmin(
	ui *UI,
	rules *admin.Admin,
	formats []string,
) (*Admin, error) {
	pages := map[string]*template.Template{}
	for name := range adminSections {
		t, err := parsePage(name, "admin-frame")
		if err != nil {
			return nil, err
		}
		pages[name] = t
	}
	return &Admin{ui: ui, rules: rules, formats: formats, pages: pages}, nil
}

// Mount adds the administration routes to mux; a page creating something lives under /admin/create/,
// so no name of a repository, blob store or user can hide it.
func (a *Admin) Mount(
	mux *http.ServeMux,
) {
	mux.Handle("GET /admin/{$}", a.onlyAdmins(a.home))

	mux.Handle("GET /admin/repositories", a.onlyAdmins(a.repositories))
	mux.Handle("GET /admin/create/repository", a.onlyAdmins(a.newRepository))
	mux.Handle("POST /admin/repositories", a.onlyAdmins(a.createRepository))
	mux.Handle("POST /admin/starter", a.onlyAdmins(a.createStarterSet))
	mux.Handle("GET /admin/repositories/{name}", a.onlyAdmins(a.repository))
	mux.Handle("POST /admin/repositories/{name}", a.onlyAdmins(a.updateRepository))
	mux.Handle("POST /admin/repositories/{name}/members", a.onlyAdmins(a.setMembers))
	mux.Handle("POST /admin/repositories/{name}/permissions", a.onlyAdmins(a.setPermission))
	mux.Handle("POST /admin/repositories/{name}/delete", a.onlyAdmins(a.deleteRepository))

	mux.Handle("GET /admin/blob-stores", a.onlyAdmins(a.blobStores))
	mux.Handle("GET /admin/create/blob-store", a.onlyAdmins(a.newBlobStore))
	mux.Handle("POST /admin/blob-stores", a.onlyAdmins(a.createBlobStore))
	mux.Handle("GET /admin/blob-stores/{name}", a.onlyAdmins(a.blobStore))
	mux.Handle("POST /admin/blob-stores/{name}", a.onlyAdmins(a.updateBlobStore))
	mux.Handle("POST /admin/blob-stores/{name}/delete", a.onlyAdmins(a.deleteBlobStore))

	mux.Handle("GET /admin/users", a.onlyAdmins(a.users))
	mux.Handle("GET /admin/create/user", a.onlyAdmins(a.newUser))
	mux.Handle("POST /admin/users", a.onlyAdmins(a.createUser))
	mux.Handle("GET /admin/users/{name}", a.onlyAdmins(a.user))
	mux.Handle("POST /admin/users/{name}", a.onlyAdmins(a.updateUser))
	mux.Handle("POST /admin/users/{name}/delete", a.onlyAdmins(a.deleteUser))
}

// doneMessages are the confirmations a successful form leaves for the next page; the cookie carries a key, and
// any other value shows none, so a forged cookie can only pick one of these texts.
var doneMessages = map[string]string{
	"created":    "Created.",
	"saved":      "Saved.",
	"deleted":    "Deleted.",
	"members":    "Members saved.",
	"permission": "Permission saved.",
	"starter":    "Hosted, proxy and group repositories created.",
	"revoked":    "Token revoked.",
}

// home opens the administration on its first section.
func (a *Admin) home(
	w http.ResponseWriter,
	r *http.Request,
) {
	http.Redirect(w, r, adminMenu[0].URL, http.StatusSeeOther)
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

// loader reads what a page shows, for its first display or to show it again with a refusal.
type loader func(r *http.Request) (any, error)

// show renders the page name with data, the confirmation a form left for it and, after a refused form, the reason.
func (a *Admin) show(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	name string,
	load loader,
	refused string,
) {
	data, err := load(r)
	if err != nil {
		a.ui.fail(w, r, err)
		return
	}
	p := page{User: a.ui.caller(r), Page: name, Data: data, Error: refused, Done: takeDone(w, r)}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.pages[name].Execute(w, p); err != nil {
		a.ui.logger.Warn("page rendering interrupted", "page", name, "error", err)
	}
}

// answer redirects after a successful form, leaving the confirmation done for the next page, or shows the page
// of the form again with the reason of the rule that refused it.
func (a *Admin) answer(
	w http.ResponseWriter,
	r *http.Request,
	err error,
	next string,
	done string,
	name string,
	load loader,
) {
	switch {
	case err == nil:
		redirectDone(w, r, next, done)
	case errors.Is(err, admin.ErrInvalid):
		a.show(w, r, http.StatusBadRequest, name, load, reason(err))
	// A missing member or user named in a form is a conflict with what exists, not a missing page.
	case errors.Is(err, meta.ErrConflict), errors.Is(err, meta.ErrNotFound):
		a.show(w, r, http.StatusConflict, name, load, reason(err))
	default:
		a.ui.fail(w, r, err)
	}
}

// reason is what a refusal says after the mark of its kind, such as "invalid request: ".
func reason(
	err error,
) string {
	msg := err.Error()
	for _, kind := range []error{admin.ErrInvalid, meta.ErrConflict} {
		if _, after, ok := strings.Cut(msg, kind.Error()+": "); ok {
			return after
		}
	}
	return msg
}

// formInt reads an optional whole number; an empty field is zero.
func formInt(
	r *http.Request,
	field string,
	label string,
) (int, error) {
	v := strings.TrimSpace(r.PostFormValue(field))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, admin.Invalid("%s must be a whole number", label)
	}
	return n, nil
}

// ageUnit is a unit the index max age is entered in.
type ageUnit struct {
	Name string
	Unit time.Duration
}

// ageUnits are the units of the index max age, largest first.
var ageUnits = []ageUnit{
	{"days", 24 * time.Hour},
	{"hours", time.Hour},
	{"minutes", time.Minute},
	{"seconds", time.Second},
}

// ageField is a duration as the form shows it: in the largest unit that holds it whole, so saving the form
// unchanged keeps it exactly.
type ageField struct {
	Value int
	Unit  string
}

func newAgeField(
	d time.Duration,
) ageField {
	for _, u := range ageUnits {
		if d%u.Unit == 0 {
			return ageField{Value: int(d / u.Unit), Unit: u.Name}
		}
	}
	return ageField{Value: int(d / time.Second), Unit: "seconds"}
}

// formAge reads the index max age and its unit; an empty field is nil, the default of the rules.
func formAge(
	r *http.Request,
) (*time.Duration, error) {
	if strings.TrimSpace(r.PostFormValue("metadata_max_age")) == "" {
		return nil, nil
	}
	n, err := formInt(r, "metadata_max_age", "the index max age")
	if err != nil {
		return nil, err
	}
	unit := r.PostFormValue("metadata_max_age_unit")
	for _, u := range ageUnits {
		if u.Name == unit {
			age, err := admin.MetadataMaxAge(n, u.Unit)
			if err != nil {
				return nil, err
			}
			return &age, nil
		}
	}
	return nil, admin.Invalid("the index max age unit %q is unknown", unit)
}

// formList reads a comma-separated list, in order, without blanks.
func formList(
	r *http.Request,
	field string,
) []string {
	var out []string
	for _, v := range strings.Split(r.PostFormValue(field), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
