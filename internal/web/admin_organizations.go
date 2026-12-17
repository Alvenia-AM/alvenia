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
	listData[meta.Member]
	// Form is what a refused form sent, shown again so nothing is typed twice.
	Form url.Values
}

// loadMembers lists the page of the members whose name holds the search of the link; names are sealed, so they
// are filtered once opened.
func (a *Admin) loadMembers(
	r *http.Request,
) (any, error) {
	members, err := a.rules.Members(r.Context(), org(r).ID)
	if err != nil {
		return nil, err
	}
	kept := named(members, queryOf(r), func(m meta.Member) []string { return []string{m.Username} })
	page := meta.Slice(kept, windowOf(r))
	// A refused form was read by its handler; a GET has none to show again.
	return membersData{
		listData: newListData(r, page, page.Rows, "count.members", membersOf(r)),
		Form:     maps.Clone(r.PostForm),
	}, nil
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
	a.answer(w, r, err, membersOf(r), "saved", "admin-members", a.loadMembers)
}

func (a *Admin) removeMember(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.RemoveMember(r.Context(), org(r).ID, r.PathValue("username"))
	a.answer(w, r, err, membersOf(r), "deleted", "admin-members", a.loadMembers)
}

// organizationRow is an organization as the platform's list shows it.
type organizationRow struct {
	meta.Organization
	// Admins lists the usernames of the organization's administrators.
	Admins []string
}

type organizationsData struct {
	listData[organizationRow]
	// Parents are every organization, which the creation form offers as the parent of a new one.
	Parents []meta.Organization
	Form    url.Values
}

// loadOrganizations lists the page of the organizations whose identifier or name holds the search of the link;
// names are sealed, so they are filtered once opened.
func (a *Admin) loadOrganizations(
	r *http.Request,
) (any, error) {
	ctx := r.Context()
	orgs, err := a.ui.db.Organizations(ctx)
	if err != nil {
		return nil, err
	}
	admins, err := a.ui.db.Administrators(ctx)
	if err != nil {
		return nil, err
	}
	kept := named(orgs, queryOf(r), func(o meta.Organization) []string { return []string{o.Slug, o.Name} })
	page := meta.Slice(kept, windowOf(r))
	rows := make([]organizationRow, 0, len(page.Rows))
	for _, o := range page.Rows {
		rows = append(rows, organizationRow{Organization: o, Admins: admins[o.ID]})
	}
	return organizationsData{
		listData: newListData(r, page, rows, "count.organizations", organizationsPage),
		Parents:  orgs,
		Form:     maps.Clone(r.PostForm),
	}, nil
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
	slug, name := strings.TrimSpace(r.PostFormValue("slug")), r.PostFormValue("name")
	_, err := a.rules.CreateOrganization(r.Context(), slug, name, r.PostFormValue("parent"))
	a.answer(w, r, err, organizationsPage, "created", "admin-organizations", a.loadOrganizations)
}

func (a *Admin) deleteOrganization(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteOrganization(r.Context(), r.PathValue("org"))
	a.answer(w, r, err, organizationsPage, "deleted", "admin-organizations", a.loadOrganizations)
}

// nameAdministrator makes a user an administrator of an organization, from the platform.
func (a *Admin) nameAdministrator(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.platformMember(r, func(orgID int64) error {
		return a.rules.SetMember(r.Context(), orgID, strings.TrimSpace(r.PostFormValue("username")), meta.OrgAdmin)
	})
	a.answer(w, r, err, organizationsPage, "saved", "admin-organizations", a.loadOrganizations)
}

// dismissAdministrator takes an administrator out of an organization, from the platform.
func (a *Admin) dismissAdministrator(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.platformMember(r, func(orgID int64) error {
		return a.rules.RemoveMember(r.Context(), orgID, r.PathValue("username"))
	})
	a.answer(w, r, err, organizationsPage, "deleted", "admin-organizations", a.loadOrganizations)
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
