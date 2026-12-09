// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

type membersData struct {
	Members []meta.Member
	// Form is what a refused form sent, shown again so nothing is typed twice.
	Form url.Values
}

func (a *Admin) loadMembers(
	r *http.Request,
) (any, error) {
	members, err := a.rules.Members(r.Context(), org(r).ID)
	if err != nil {
		return nil, err
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	return membersData{Members: members, Form: maps.Clone(r.PostForm)}, nil
}

func (a *Admin) members(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-members", a.loadMembers, "")
}

// membersOf is the members page of the organization of r.
func membersOf(
	r *http.Request,
) string {
	return orgBase(org(r).Slug) + "members"
}

func (a *Admin) setMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	username := strings.TrimSpace(r.PostFormValue("username"))
	err := a.rules.SetMember(r.Context(), org(r).ID, username, meta.Role(r.PostFormValue("role")))
	a.answer(w, r, err, membersOf(r)+"?done=saved", "admin-members", a.loadMembers)
}

func (a *Admin) removeMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.RemoveMember(r.Context(), org(r).ID, r.PathValue("username"))
	a.answer(w, r, err, membersOf(r)+"?done=deleted", "admin-members", a.loadMembers)
}

// organizationRow is an organization as the platform's list shows it.
type organizationRow struct {
	meta.Organization
	// Parent is the slug of the organization above it; empty for a root.
	Parent string
	// Grants name the blob stores granted to it directly.
	Grants []string
	// Admins name its own administrators, whom the platform names.
	Admins []string
}

type organizationsData struct {
	Organizations []organizationRow
	// Stores name the platform's blob stores, which a grant chooses from.
	Stores []string
	Form   url.Values
}

func (a *Admin) loadOrganizations(
	r *http.Request,
) (any, error) {
	ctx := r.Context()
	orgs, err := a.ui.db.Organizations(ctx)
	if err != nil {
		return nil, err
	}
	grants, err := a.ui.db.Grants(ctx)
	if err != nil {
		return nil, err
	}
	admins, err := a.ui.db.Administrators(ctx)
	if err != nil {
		return nil, err
	}
	stores, err := a.ui.db.BlobStores(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	data := organizationsData{Form: maps.Clone(r.PostForm)}
	slugs := make(map[int64]string, len(orgs))
	for _, o := range orgs {
		slugs[o.ID] = o.Slug
	}
	for _, o := range orgs {
		data.Organizations = append(data.Organizations, organizationRow{Organization: o, Parent: slugs[o.ParentID], Grants: grants[o.ID], Admins: admins[o.ID]})
	}
	for _, s := range stores {
		data.Stores = append(data.Stores, s.Name)
	}
	return data, nil
}

func (a *Admin) organizations(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-organizations", a.loadOrganizations, "")
}

// organizationsPage is the platform's list of organizations.
const organizationsPage = platformBase + "organizations"

func (a *Admin) createOrganization(
	w http.ResponseWriter,
	r *http.Request,
) {
	_, err := a.rules.CreateOrganization(r.Context(), strings.TrimSpace(r.PostFormValue("slug")), r.PostFormValue("name"), r.PostFormValue("parent"))
	a.answer(w, r, err, organizationsPage+"?done=created", "admin-organizations", a.loadOrganizations)
}

func (a *Admin) deleteOrganization(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteOrganization(r.Context(), r.PathValue("org"))
	a.answer(w, r, err, organizationsPage+"?done=deleted", "admin-organizations", a.loadOrganizations)
}

// nameAdministrator makes a user an administrator of an organization, from the platform.
func (a *Admin) nameAdministrator(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.platformMember(r, func(orgID int64) error {
		return a.rules.SetMember(r.Context(), orgID, strings.TrimSpace(r.PostFormValue("username")), meta.OrgAdmin)
	})
	a.answer(w, r, err, organizationsPage+"?done=saved", "admin-organizations", a.loadOrganizations)
}

// dismissAdministrator takes an administrator out of an organization, from the platform.
func (a *Admin) dismissAdministrator(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.platformMember(r, func(orgID int64) error {
		return a.rules.RemoveMember(r.Context(), orgID, r.PathValue("username"))
	})
	a.answer(w, r, err, organizationsPage+"?done=saved", "admin-organizations", a.loadOrganizations)
}

// platformMember runs change on the organization named in the path.
func (a *Admin) platformMember(
	r *http.Request,
	change func(orgID int64) error,
) error {
	o, err := a.rules.Organization(r.Context(), r.PathValue("org"))
	if err != nil {
		return err
	}
	return change(o.ID)
}

func (a *Admin) grantBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.GrantBlobStore(r.Context(), r.PostFormValue("store"), r.PathValue("org"))
	a.answer(w, r, err, organizationsPage+"?done=saved", "admin-organizations", a.loadOrganizations)
}

func (a *Admin) revokeBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.RevokeBlobStore(r.Context(), r.PathValue("store"), r.PathValue("org"))
	a.answer(w, r, err, organizationsPage+"?done=saved", "admin-organizations", a.loadOrganizations)
}
