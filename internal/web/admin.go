// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// Admin serves two administrations, one section per kind of object, each action applying the same rule as its
// route of the REST API: that of an organization under /admin/<org>/, for its administrators, and that of the
// platform under /platform/, for the platform administrator. It is mounted only through Handler.
type Admin struct {
	ui      *UI
	rules   *admin.Admin
	formats []string
	pages   pageSet
}

// adminEntry is an entry of an administration menu; URL is relative to the base of its administration, and
// Label the id of its message.
type adminEntry struct {
	Key   string
	URL   string
	Icon  string
	Label string
}

// orgMenu is the menu of an organization's administration, under /admin/<org>/.
var orgMenu = []adminEntry{
	{Key: "repositories", URL: "repositories", Icon: "server", Label: "menu.repositories"},
	{Key: "members", URL: "members", Icon: "users", Label: "menu.members"},
	{Key: "blob-stores", URL: "blob-stores", Icon: "database", Label: "menu.blob-stores"},
}

// platformMenu is the menu of the platform's administration, under /platform/.
var platformMenu = []adminEntry{
	{Key: "organizations", URL: "organizations", Icon: "sitemap", Label: "menu.organizations"},
	{Key: "users", URL: "users", Icon: "users", Label: "menu.users"},
}

// adminSection places an administration page: its administration and its entry of that menu.
type adminSection struct {
	Platform bool
	Key      string
}

// adminSections are the administration pages, each drawn inside the frame of admin-frame.html.
var adminSections = map[string]adminSection{
	"admin-repositories":   {Key: "repositories"},
	"admin-repository":     {Key: "repositories"},
	"admin-repository-new": {Key: "repositories"},
	"admin-members":        {Key: "members"},
	"admin-organizations":  {Platform: true, Key: "organizations"},
	"admin-blob-stores":    {Key: "blob-stores"},
	"admin-blob-store":     {Key: "blob-stores"},
	"admin-blob-store-new": {Key: "blob-stores"},
	"admin-users":          {Platform: true, Key: "users"},
	"admin-user":           {Platform: true, Key: "users"},
	"admin-user-new":       {Platform: true, Key: "users"},
}

// NewAdmin parses the administration pages over the shared layout.
func NewAdmin(
	ui *UI,
	rules *admin.Admin,
	formats []string,
) (*Admin, error) {
	names := make([]string, 0, len(adminSections))
	for name := range adminSections {
		names = append(names, name)
	}
	pages, err := parsePages(ui.catalog, names, "admin-frame")
	if err != nil {
		return nil, err
	}
	return &Admin{ui: ui, rules: rules, formats: formats, pages: pages}, nil
}

// Mount adds the administration routes to mux; a page creating something lives under create/, so no name of a
// repository, blob store or user can hide it.
func (a *Admin) Mount(
	mux *http.ServeMux,
) {
	mux.Handle("GET /admin/{$}", a.signedIn(a.home))
	mux.Handle("GET /admin/{org}/{$}", a.orgAdmins(a.orgHome))

	mux.Handle("GET /admin/{org}/repositories", a.orgAdmins(a.repositories))
	mux.Handle("GET /admin/{org}/create/repository", a.orgAdmins(a.newRepository))
	mux.Handle("POST /admin/{org}/repositories", a.orgAdmins(a.createRepository))
	mux.Handle("POST /admin/{org}/starter", a.orgAdmins(a.createStarterSet))
	mux.Handle("GET /admin/{org}/repositories/{name}", a.orgAdmins(a.repository))
	mux.Handle("POST /admin/{org}/repositories/{name}", a.orgAdmins(a.updateRepository))
	mux.Handle("POST /admin/{org}/repositories/{name}/members", a.orgAdmins(a.setMembers))
	mux.Handle("POST /admin/{org}/repositories/{name}/signing-keys", a.orgAdmins(a.replaceSigningKey))
	mux.Handle("POST /admin/{org}/repositories/{name}/permissions", a.orgAdmins(a.setPermission))
	mux.Handle("POST /admin/{org}/repositories/{name}/delete", a.orgAdmins(a.deleteRepository))

	mux.Handle("GET /admin/{org}/members", a.orgAdmins(a.members))
	mux.Handle("POST /admin/{org}/members", a.orgAdmins(a.setMember))
	mux.Handle("POST /admin/{org}/members/{username}/delete", a.orgAdmins(a.removeMember))

	mux.Handle("GET /admin/{org}/blob-stores", a.orgAdmins(a.blobStores))
	mux.Handle("GET /admin/{org}/create/blob-store", a.orgAdmins(a.newBlobStore))
	mux.Handle("POST /admin/{org}/blob-stores", a.orgAdmins(a.createBlobStore))
	mux.Handle("GET /admin/{org}/blob-stores/{name}", a.orgAdmins(a.blobStore))
	mux.Handle("POST /admin/{org}/blob-stores/{name}", a.orgAdmins(a.updateBlobStore))
	mux.Handle("POST /admin/{org}/blob-stores/{name}/sharing", a.orgAdmins(a.shareBlobStore))
	mux.Handle("POST /admin/{org}/blob-stores/{name}/delete", a.orgAdmins(a.deleteBlobStore))

	mux.Handle("GET /platform/{$}", a.platformAdmins(a.platformHome))
	mux.Handle("GET /platform/organizations", a.platformAdmins(a.organizations))
	mux.Handle("POST /platform/organizations", a.platformAdmins(a.createOrganization))
	mux.Handle("POST /platform/organizations/{org}/delete", a.platformAdmins(a.deleteOrganization))
	mux.Handle("POST /platform/organizations/{org}/administrators", a.platformAdmins(a.nameAdministrator))
	mux.Handle("POST /platform/organizations/{org}/administrators/{username}/delete", a.platformAdmins(a.dismissAdministrator))

	mux.Handle("GET /platform/users", a.platformAdmins(a.users))
	mux.Handle("GET /platform/create/user", a.platformAdmins(a.newUser))
	mux.Handle("POST /platform/users", a.platformAdmins(a.createUser))
	mux.Handle("GET /platform/users/{name}", a.platformAdmins(a.user))
	mux.Handle("POST /platform/users/{name}", a.platformAdmins(a.updateUser))
	mux.Handle("POST /platform/users/{name}/delete", a.platformAdmins(a.deleteUser))
}

// doneMessages are the confirmations a successful form leaves for the next page, by the id of their message; the
// cookie carries a key, and any other value shows none, so a forged cookie can only pick one of these texts.
var doneMessages = map[string]string{
	"created":    "done.created",
	"saved":      "done.saved",
	"deleted":    "done.deleted",
	"members":    "done.members",
	"signing":    "done.signing",
	"permission": "done.permission",
	"stranded":   "done.stranded",
	"starter":    "done.starter",
	"pair":       "done.pair",
	"revoked":    "done.revoked",
}

// home opens the administration of the first organization the caller administers, else the platform's for its
// administrator, or tells there is none.
func (a *Admin) home(
	w http.ResponseWriter,
	r *http.Request,
) {
	p := a.ui.newPage(r, "", nil)
	switch {
	case len(p.Administered) > 0:
		http.Redirect(w, r, orgBase(p.Administered[0].Slug)+orgMenu[0].URL, http.StatusSeeOther)
	case p.User.PlatformAdmin:
		http.Redirect(w, r, platformBase+platformMenu[0].URL, http.StatusSeeOther)
	default:
		a.ui.fail(w, r, fmt.Errorf("%s administers no organization: %w", p.User.Username, core.ErrForbidden))
	}
}

// orgHome opens an organization's administration on its first section.
func (a *Admin) orgHome(
	w http.ResponseWriter,
	r *http.Request,
) {
	http.Redirect(w, r, orgBase(org(r).Slug)+orgMenu[0].URL, http.StatusSeeOther)
}

// platformHome opens the platform's administration on its first section.
func (a *Admin) platformHome(
	w http.ResponseWriter,
	r *http.Request,
) {
	http.Redirect(w, r, platformBase+platformMenu[0].URL, http.StatusSeeOther)
}

// orgBase is where the administration of the organization slug lives.
func orgBase(
	slug string,
) string {
	return "/admin/" + slug + "/"
}

// platformBase is where the administration of the platform lives.
const platformBase = "/platform/"

func (a *Admin) signedIn(
	h http.HandlerFunc,
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.ui.caller(r).UserID == 0 {
			a.ui.fail(w, r, core.ErrUnauthenticated)
			return
		}
		h(w, r)
	})
}

type orgKey struct{}

// orgAdmins serves h to an administrator of the organization the path names, which h reads with org; any
// other caller is told it does not exist, as an organization that does not.
func (a *Admin) orgAdmins(
	h http.HandlerFunc,
) http.Handler {
	return a.signedIn(func(w http.ResponseWriter, r *http.Request) {
		o, err := a.rules.Organization(r.Context(), r.PathValue("org"))
		if err != nil {
			a.ui.fail(w, r, err)
			return
		}
		ok, err := a.ui.auth.Administers(r.Context(), a.ui.caller(r), o.ID)
		if err != nil {
			a.ui.fail(w, r, err)
			return
		}
		if !ok {
			a.ui.fail(w, r, meta.ErrNotFound)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), orgKey{}, o)))
	})
}

// org is the organization orgAdmins found for the request.
func org(
	r *http.Request,
) meta.Organization {
	o, _ := r.Context().Value(orgKey{}).(meta.Organization)
	return o
}

// platformAdmins serves h to the platform administrator signed in, not through a token.
func (a *Admin) platformAdmins(
	h http.HandlerFunc,
) http.Handler {
	return a.signedIn(func(w http.ResponseWriter, r *http.Request) {
		if !a.ui.caller(r).PlatformAdmin {
			a.ui.fail(w, r, core.ErrForbidden)
			return
		}
		h(w, r)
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
	p := a.ui.newPage(r, name, data)
	p.Error = refused
	p.Done = takeDone(w, r)
	p.Org = org(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := a.pages[p.Lang][name].Execute(w, p); err != nil {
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
		a.show(w, r, http.StatusBadRequest, name, load, a.ui.reason(r, err))
	// A missing member or user named in a form is a conflict with what exists, not a missing page.
	case errors.Is(err, meta.ErrConflict), errors.Is(err, meta.ErrNotFound):
		a.show(w, r, http.StatusConflict, name, load, a.ui.reason(r, err))
	default:
		a.ui.fail(w, r, err)
	}
}

// reason is what a refusal says in the language of the page, without the mark of its kind.
func (u *UI) reason(
	r *http.Request,
	err error,
) string {
	return u.catalog.In(u.language(r, u.caller(r))).Reason(err, admin.ErrInvalid, meta.ErrConflict)
}

// formInt reads an optional whole number; an empty field is zero, another than a number the refusal notNumber.
func formInt(
	r *http.Request,
	field string,
	notNumber string,
) (int, error) {
	v := strings.TrimSpace(r.PostFormValue(field))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, admin.Invalid(notNumber)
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
	return formDuration(r, "metadata_max_age", "refusal.form.index-max-age-number", "refusal.form.index-max-age-unit", admin.MetadataMaxAge)
}

// formNotFoundCache reads how long a proxy remembers a missing path, as formAge reads the index max age.
func formNotFoundCache(
	r *http.Request,
) (*time.Duration, error) {
	return formDuration(r, "not_found_cache", "refusal.form.not-found-cache-number", "refusal.form.not-found-cache-unit", admin.NotFoundCache)
}

// formDuration reads field and field_unit through convert, which bounds them; an empty field is nil. notNumber
// and unknownUnit are the refusals of a value other than a number and of a unit not among ageUnits.
func formDuration(
	r *http.Request,
	field string,
	notNumber string,
	unknownUnit string,
	convert func(n int, unit time.Duration) (time.Duration, error),
) (*time.Duration, error) {
	if strings.TrimSpace(r.PostFormValue(field)) == "" {
		return nil, nil
	}
	n, err := formInt(r, field, notNumber)
	if err != nil {
		return nil, err
	}
	unit := r.PostFormValue(field + "_unit")
	for _, u := range ageUnits {
		if u.Name == unit {
			d, err := convert(n, u.Unit)
			if err != nil {
				return nil, err
			}
			return &d, nil
		}
	}
	return nil, admin.Invalid(unknownUnit, "Unit", unit)
}

// formCertificate reads the client certificate a proxy presents: nil to keep it, as when nothing is pasted.
func formCertificate(
	r *http.Request,
) *admin.CertificateChange {
	change := admin.CertificateChange{
		Chain:      strings.TrimSpace(r.PostFormValue("remote_certificate")),
		PrivateKey: strings.TrimSpace(r.PostFormValue("remote_certificate_key")),
		Remove:     r.PostFormValue("remove_remote_certificate") == "on",
	}
	if change == (admin.CertificateChange{}) {
		return nil
	}
	return &change
}

// formRemoteAuth reads the credentials a proxy sends its remote: nil to keep them, as when the form shows none.
func formRemoteAuth(
	r *http.Request,
) *meta.RemoteCredentials {
	switch kind := r.PostFormValue("remote_auth"); kind {
	case "", "keep":
		return nil
	case meta.RemoteBasic:
		return &meta.RemoteCredentials{Type: kind, Username: strings.TrimSpace(r.PostFormValue("remote_username")), Password: r.PostFormValue("remote_password")}
	case meta.RemoteBearer:
		return &meta.RemoteCredentials{Type: kind, Token: strings.TrimSpace(r.PostFormValue("remote_token"))}
	default:
		return &meta.RemoteCredentials{Type: kind}
	}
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
