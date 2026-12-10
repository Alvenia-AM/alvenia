// SPDX-License-Identifier: EUPL-1.2

package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// orgWorld is a ministry with a treasury below it and an unrelated acme beside it, each with a private
// repository "files"; acme also has an open "docs". "boss" administers the ministry, "clerk" administers the
// treasury only, and the platform administrator "admin" belongs to none of them.
type orgWorld struct {
	env                      *coretest.Env
	ministry, treasury, acme meta.Organization
	docs                     meta.Repository
	bossID, clerkID          int64
}

func newOrgWorld(
	t *testing.T,
) *orgWorld {
	t.Helper()
	ctx := context.Background()
	w := &orgWorld{env: coretest.New(t, raw.Format{})}
	var err error
	if w.ministry, err = w.env.DB.CreateOrganization(ctx, meta.Organization{Slug: "ministry", Name: "Ministry"}); err != nil {
		t.Fatal(err)
	}
	if w.treasury, err = w.env.DB.CreateOrganization(ctx, meta.Organization{Slug: "treasury", Name: "Treasury", ParentID: w.ministry.ID}); err != nil {
		t.Fatal(err)
	}
	if w.acme, err = w.env.DB.CreateOrganization(ctx, meta.Organization{Slug: "acme", Name: "Acme"}); err != nil {
		t.Fatal(err)
	}
	for _, org := range []meta.Organization{w.ministry, w.treasury, w.acme} {
		w.env.Repository(t, meta.Repository{OrganizationID: org.ID, Name: "files", Format: "raw", Type: meta.Hosted})
	}
	w.docs = w.env.Repository(t, meta.Repository{OrganizationID: w.acme.ID, Name: "docs", Format: "raw", Type: meta.Hosted, AnonymousRead: true})
	for user, org := range map[string]meta.Organization{"boss": w.ministry, "clerk": w.treasury} {
		id, err := w.env.Auth.CreateUser(ctx, user, user+"-password", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.env.DB.SetMembership(ctx, id, org.ID, meta.OrgAdmin); err != nil {
			t.Fatal(err)
		}
		if user == "boss" {
			w.bossID = id
		} else {
			w.clerkID = id
		}
	}
	return w
}

// put stores "file" in the repository as the given credentials and returns the status.
func (w *orgWorld) put(
	t *testing.T,
	user string,
	password string,
	address string,
) int {
	t.Helper()
	w.env.User, w.env.Password = user, password
	return w.env.Do(t, http.MethodPut, "/repository/"+address+"/file", strings.NewReader("x"), nil).Status
}

func TestAnAdministratorWritesInTheirOrganizationAndBelowOnly(t *testing.T) {
	w := newOrgWorld(t)
	for _, c := range []struct {
		user, address string
		want          int
	}{
		{"boss", "ministry/files", http.StatusCreated},
		{"boss", "treasury/files", http.StatusCreated},
		{"boss", "acme/files", http.StatusForbidden},
		{"clerk", "treasury/files", http.StatusCreated},
		{"clerk", "ministry/files", http.StatusForbidden},
		{"admin", "ministry/files", http.StatusForbidden},
	} {
		// The platform administrator's password follows the same pattern: coretest.AdminPassword.
		if got := w.put(t, c.user, c.user+"-password", c.address); got != c.want {
			t.Errorf("%s PUT %s = %d, want %d", c.user, c.address, got, c.want)
		}
	}
}

func TestATokenUsesItsUsersRightsWithinItsOrganizationOnly(t *testing.T) {
	w := newOrgWorld(t)
	ctx := context.Background()
	token, err := w.env.Auth.CreateToken(ctx, w.bossID, w.treasury.ID, "ci", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.put(t, "boss", token, "treasury/files"); got != http.StatusCreated {
		t.Errorf("boss's treasury token PUT treasury/files = %d, want 201", got)
	}
	if got := w.put(t, "boss", token, "ministry/files"); got != http.StatusForbidden {
		t.Errorf("boss's treasury token PUT ministry/files = %d, want 403: the token does not reach the ministry", got)
	}
	readable, err := w.env.Auth.Readable(ctx, auth.Principal{UserID: w.bossID, Username: "boss", OrganizationID: w.treasury.ID})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(readable, w.docs.ID) {
		t.Errorf("boss's treasury token reads %v, without acme/docs: a token must read what anonymous reads", readable)
	}
}

func TestAdministersFollowsTheTreeAndTheTokenReach(t *testing.T) {
	w := newOrgWorld(t)
	ctx := context.Background()
	boss := auth.Principal{UserID: w.bossID, Username: "boss"}
	clerk := auth.Principal{UserID: w.clerkID, Username: "clerk"}
	scoped := auth.Principal{UserID: w.bossID, Username: "boss", OrganizationID: w.treasury.ID}
	admin := auth.Principal{UserID: 1, Username: "admin", PlatformAdmin: true}
	for _, c := range []struct {
		name string
		p    auth.Principal
		org  meta.Organization
		want bool
	}{
		{"boss over the ministry", boss, w.ministry, true},
		{"boss over the treasury", boss, w.treasury, true},
		{"boss over acme", boss, w.acme, false},
		{"clerk over the ministry", clerk, w.ministry, false},
		{"boss's treasury token over the ministry", scoped, w.ministry, false},
		{"boss's treasury token over the treasury", scoped, w.treasury, true},
		{"the platform administrator over the ministry", admin, w.ministry, false},
		{"anonymous over acme", auth.Principal{}, w.acme, false},
	} {
		if got, err := w.env.Auth.Administers(ctx, c.p, c.org.ID); err != nil || got != c.want {
			t.Errorf("%s = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func TestThePlatformNamesMembersEverywhereButNotThroughAToken(t *testing.T) {
	w := newOrgWorld(t)
	ctx := context.Background()
	// The platform administrator's token, as Authenticate reads it.
	token, err := w.env.Auth.CreateToken(ctx, 1, w.acme.ID, "platform-ci", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	byToken, err := w.env.Auth.Authenticate(r)
	if err != nil || byToken.PlatformAdmin {
		t.Fatalf("the platform administrator's token = %+v, %v; want it without the platform right", byToken, err)
	}
	for _, c := range []struct {
		name string
		p    auth.Principal
		want bool
	}{
		{"the platform administrator", auth.Principal{UserID: 1, PlatformAdmin: true}, true},
		{"a token of the platform administrator", byToken, false},
		{"the ministry's administrator", auth.Principal{UserID: w.bossID}, false},
		{"anonymous", auth.Principal{}, false},
	} {
		if got, err := w.env.Auth.ManagesMembers(ctx, c.p, w.acme.ID); err != nil || got != c.want {
			t.Errorf("%s manages acme's members = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
	if got, _ := w.env.Auth.ManagesMembers(ctx, auth.Principal{UserID: w.bossID}, w.treasury.ID); !got {
		t.Error("the ministry's administrator does not manage the treasury's members")
	}
}

func TestAnOrganizationIDBeyondThirtyTwoBitsReachesItsRepositories(t *testing.T) {
	w := newOrgWorld(t)
	ctx := context.Background()
	// The next organization takes the id 3 000 000 000, beyond a 32-bit integer.
	if _, err := w.env.Pool.Exec(ctx, `SELECT setval(pg_get_serial_sequence('organizations', 'id'), 2999999999)`); err != nil {
		t.Fatal(err)
	}
	big, err := w.env.DB.CreateOrganization(ctx, meta.Organization{Slug: "big", Name: "Big"})
	if err != nil || big.ID != 3_000_000_000 {
		t.Fatalf("big = %+v, %v; want the id 3 000 000 000", big, err)
	}
	if err := w.env.DB.SetMembership(ctx, w.bossID, big.ID, meta.OrgAdmin); err != nil {
		t.Fatal(err)
	}
	scoped := auth.Principal{UserID: w.bossID, Username: "boss", OrganizationID: big.ID}
	if ok, err := w.env.Auth.Administers(ctx, scoped, big.ID); err != nil || !ok {
		t.Errorf("a token of big administering big = %v, %v; want true", ok, err)
	}
	if seen, err := w.env.Auth.Organizations(ctx, scoped); err != nil || len(seen) != 1 || seen[0].Slug != "big" {
		t.Errorf("a token of big sees %+v, %v; want big alone", seen, err)
	}
	if _, err := w.env.Auth.Readable(ctx, scoped); err != nil {
		t.Errorf("a token of big reading = %v", err)
	}
}

func TestOrganizationsListsWhatTheCallerSeesWithTheirRole(t *testing.T) {
	w := newOrgWorld(t)
	ctx := context.Background()
	if err := w.env.DB.SetMembership(ctx, w.clerkID, w.acme.ID, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	if err := w.env.DB.SetMembership(ctx, w.bossID, w.treasury.ID, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	seen := func(p auth.Principal) string {
		t.Helper()
		orgs, err := w.env.Auth.Organizations(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range orgs {
			out = append(out, o.Slug+":"+string(o.Role))
		}
		return strings.Join(out, ",")
	}
	for name, c := range map[string]struct {
		p    auth.Principal
		want string
	}{
		// Administering the ministry wins over being a mere member of the treasury below it.
		"boss":        {auth.Principal{UserID: w.bossID}, "ministry:admin,treasury:admin"},
		"clerk":       {auth.Principal{UserID: w.clerkID}, "acme:member,treasury:admin"},
		"boss scoped": {auth.Principal{UserID: w.bossID, OrganizationID: w.treasury.ID}, "treasury:admin"},
		"anonymous":   {auth.Principal{}, ""},
	} {
		if got := seen(c.p); got != c.want {
			t.Errorf("%s sees %q, want %q", name, got, c.want)
		}
	}
}
