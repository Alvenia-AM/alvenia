// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/apt"
	"github.com/alvenia-am/alvenia/internal/format/maven"
	"github.com/alvenia-am/alvenia/internal/format/raw"
	"github.com/alvenia-am/alvenia/internal/format/terraform"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
)

// newAdmin serves the raw and maven2 formats under a blob root of its own allowing file stores, with a file blob
// store "default" of the default organization, whose ID it returns, and a hosted raw repository "files" there.
func newAdmin(
	t *testing.T,
) (*Admin, int64) {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := meta.Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	db := meta.New(pool, keys)
	authn := auth.New(pool, keys)
	svc := core.NewService(db, authn, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), raw.Format{}, maven.Format{}, signedFormat{}, apt.Format{}, terraform.Format{})
	a := New(db, authn, svc, Storage{Root: t.TempDir(), FileStores: true})
	org, err := a.Organization(ctx, meta.DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateBlobStore(ctx, org, meta.BlobStore{Name: "default", Type: "file", Config: []byte(`{"path": "default"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org.ID, Name: "files", Format: "raw", Type: "hosted", BlobStore: "default"}); err != nil {
		t.Fatal(err)
	}
	return a, org.ID
}

// defaultOrg is the organization newAdmin set up.
func defaultOrg(
	t *testing.T,
	a *Admin,
) meta.Organization {
	t.Helper()
	o, err := a.Organization(context.Background(), meta.DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestRepositorySpecsAreValidated(t *testing.T) {
	a, org := newAdmin(t)
	negative := -time.Second
	overYear := MaxMetadataMaxAge + time.Second
	for name, spec := range map[string]RepositorySpec{
		"bad name":               {Name: "Bad Name", Format: "raw", Type: "hosted", BlobStore: "default"},
		"unknown format":         {Name: "x", Format: "cobol", Type: "hosted", BlobStore: "default"},
		"unknown type":           {Name: "x", Format: "raw", Type: "mirror", BlobStore: "default"},
		"unknown blob store":     {Name: "x", Format: "raw", Type: "hosted", BlobStore: "nope"},
		"hosted with a remote":   {Name: "x", Format: "raw", Type: "hosted", BlobStore: "default", RemoteURL: "https://a"},
		"proxy without remote":   {Name: "x", Format: "raw", Type: "proxy", BlobStore: "default"},
		"proxy with a bad url":   {Name: "x", Format: "raw", Type: "proxy", BlobStore: "default", RemoteURL: "ftp://a"},
		"group with a store":     {Name: "x", Format: "raw", Type: "group", BlobStore: "default"},
		"hosted with members":    {Name: "x", Format: "raw", Type: "hosted", BlobStore: "default", Members: []string{"files"}},
		"unknown member":         {Name: "x", Format: "raw", Type: "group", Members: []string{"nope"}},
		"group containing self":  {Name: "x", Format: "raw", Type: "group", Members: []string{"x"}},
		"negative max age":       {Name: "x", Format: "raw", Type: "hosted", BlobStore: "default", MetadataMaxAge: &negative},
		"negative cleanup":       {Name: "x", Format: "raw", Type: "hosted", BlobStore: "default", CleanupUnusedDays: -1},
		"max age over a year":    {Name: "x", Format: "raw", Type: "proxy", BlobStore: "default", RemoteURL: "https://a", MetadataMaxAge: &overYear},
		"cleanup over a century": {Name: "x", Format: "raw", Type: "hosted", BlobStore: "default", CleanupUnusedDays: MaxCleanupUnusedDays + 1},
	} {
		// Each names the organization, so only the fault under test can refuse it.
		spec.OrganizationID = org
		if _, err := a.CreateRepository(context.Background(), spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := a.CreateRepository(context.Background(), RepositorySpec{OrganizationID: org, Name: "files", Format: "raw", Type: "hosted", BlobStore: "default"}); !errors.Is(err, meta.ErrConflict) {
		t.Errorf("duplicate name = %v, want ErrConflict", err)
	}
}

func TestAMaxAgeIsRefusedBeforeItCanOverflow(t *testing.T) {
	if got, err := MetadataMaxAge(2, time.Hour); err != nil || got != 2*time.Hour {
		t.Errorf("2 hours = %v, %v", got, err)
	}
	if got, err := MetadataMaxAge(int(MaxMetadataMaxAge/time.Second), time.Second); err != nil || got != MaxMetadataMaxAge {
		t.Errorf("the bound itself = %v, %v", got, err)
	}
	// 1<<62 hours wraps around in time.Duration, and math.MinInt64 seconds wraps to 0: both must be refused.
	for _, unit := range []time.Duration{time.Second, time.Hour} {
		for _, n := range []int{-1, int(MaxMetadataMaxAge/unit) + 1, 1 << 62, math.MinInt64} {
			if _, err := MetadataMaxAge(n, unit); !errors.Is(err, ErrInvalid) {
				t.Errorf("%d of %v = %v, want ErrInvalid", n, unit, err)
			}
		}
	}
}

func TestGroupsAndTheirMembers(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	hour := time.Hour
	proxy, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "upstream", Format: "raw", Type: "proxy", BlobStore: "default", RemoteURL: "https://example.org/", MetadataMaxAge: &hour, CleanupUnusedDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	if proxy.MetadataMaxAge != time.Hour || proxy.CleanupUnusedDays != 30 {
		t.Errorf("proxy = %+v", proxy)
	}
	group, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "all", Format: "raw", Type: "group", Members: []string{"files", "upstream"}})
	if err != nil {
		t.Fatal(err)
	}
	if group.MetadataMaxAge != 24*time.Hour {
		t.Errorf("default metadata max age = %v, want 24h", group.MetadataMaxAge)
	}
	if _, err := a.SetMembers(ctx, org, "all", []string{"upstream", "files"}); err != nil {
		t.Fatal(err)
	}
	members, err := a.db.GroupMembers(ctx, group.ID)
	if err != nil || len(members) != 2 || members[0].Name != "upstream" {
		t.Errorf("members = %+v, %v", members, err)
	}
	if _, err := a.SetMembers(ctx, org, "files", []string{"upstream"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("members of a hosted repository = %v, want ErrInvalid", err)
	}
	if _, err := a.SetMembers(ctx, org, "nope", nil); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("members of an unknown group = %v, want ErrNotFound", err)
	}

	// The candidates are exactly what SetMembers accepts: the format's repositories, groups included, but itself.
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "jars", Format: "maven2", Type: "hosted", BlobStore: "default"}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.Candidates(ctx, group); err != nil || !slices.Equal(got, []string{"files", "upstream"}) {
		t.Errorf("candidates of all = %v, %v, want files and upstream", got, err)
	}
	if got, _ := a.Candidates(ctx, meta.Repository{OrganizationID: org, Format: "raw"}); !slices.Equal(got, []string{"all", "files", "upstream"}) {
		t.Errorf("candidates of a new raw group = %v, want every raw repository", got)
	}
	if _, err := a.SetMembers(ctx, org, "all", []string{"jars"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a member of another format = %v, want ErrInvalid", err)
	}
}

func TestUsersAndPermissions(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	if err := a.CreateUser(ctx, "dev", "short", false); !errors.Is(err, ErrInvalid) {
		t.Errorf("short password = %v, want ErrInvalid", err)
	}
	// Eleven characters but 22 bytes: the length is counted in characters, as the contract's minLength.
	if err := a.CreateUser(ctx, "dev", "ééééééééééé", false); !errors.Is(err, ErrInvalid) {
		t.Errorf("eleven accented characters = %v, want ErrInvalid", err)
	}
	if err := a.CreateUser(ctx, "Dev!", "long-enough-password", false); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad username = %v, want ErrInvalid", err)
	}
	if err := a.CreateUser(ctx, "dev", "long-enough-password", false); err != nil {
		t.Fatal(err)
	}
	if err := a.Grant(ctx, org, "files", "dev", auth.Read); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("a permission to someone outside the organization = %v, want ErrNotFound", err)
	}
	if err := a.SetMember(ctx, org, "dev", meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	if err := a.Grant(ctx, org, "files", "dev", "owner"); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown permission = %v, want ErrInvalid", err)
	}
	if err := a.Grant(ctx, org, "files", "nobody", auth.Read); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("unknown user = %v, want ErrNotFound", err)
	}
	if err := a.Grant(ctx, org, "files", "dev", auth.Write); err != nil {
		t.Fatal(err)
	}
	if err := a.Revoke(ctx, org, "files", "dev"); err != nil {
		t.Fatal(err)
	}
	if err := a.Revoke(ctx, org, "nope", "dev"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("revoke on an unknown repository = %v, want ErrNotFound", err)
	}
}

func TestAStarterSetIsAHostedAProxyAndTheirGroup(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	group, err := a.CreateStarterSet(ctx, org, "maven2", "default")
	if err != nil {
		t.Fatal(err)
	}
	if group.Name != "maven-all" || group.Type != meta.Group {
		t.Errorf("returned %+v, want the group maven-all", group)
	}
	members, err := a.db.GroupMembers(ctx, group.ID)
	if err != nil || len(members) != 2 || members[0].Name != "maven-hosted" || members[1].Name != "maven-proxy" {
		t.Fatalf("members = %+v, %v, want maven-hosted then maven-proxy", members, err)
	}
	if members[0].Type != meta.Hosted || members[1].Type != meta.Proxy || members[1].RemoteURL != "https://repo1.maven.org/maven2/" {
		t.Errorf("members = %+v", members)
	}

	// Offered for a served format with a public registry only: maven2, not raw (no registry) nor npm (not served).
	if names, ok := a.Starter("maven2"); !ok || names.Group != "maven-all" {
		t.Errorf("Starter(maven2) = %+v, %v", names, ok)
	}
	for _, f := range []string{"raw", "npm"} {
		if _, ok := a.Starter(f); ok {
			t.Errorf("Starter(%s) is offered", f)
		}
	}
	if _, err := a.CreateStarterSet(ctx, org, "raw", "default"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a format without public registry = %v, want ErrInvalid", err)
	}
	if _, err := a.CreateStarterSet(ctx, org, "npm", "default"); err == nil {
		t.Error("a starter set was created for a format the server does not serve")
	}
}

func TestAStarterSetOfAFormatWithoutGroupIsAHostedAndAProxy(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	last, err := a.CreateStarterSet(ctx, org, "apt", "default")
	if err != nil {
		t.Fatal(err)
	}
	if last.Name != "apt-proxy" || last.Type != meta.Proxy || last.RemoteURL != starters["apt"].remote {
		t.Errorf("returned %+v, want the proxy apt-proxy", last)
	}
	if _, err := a.db.RepositoryByName(ctx, org, "apt-hosted"); err != nil {
		t.Errorf("the hosted repository: %v", err)
	}
	if _, err := a.db.RepositoryByName(ctx, org, "apt-all"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("a group was created: %v", err)
	}
}

func TestTheTerraformStarterSetProxiesTheTerraformRegistry(t *testing.T) {
	a, org := newAdmin(t)
	group, err := a.CreateStarterSet(context.Background(), org, "terraform", "default")
	if err != nil {
		t.Fatal(err)
	}
	members, err := a.db.GroupMembers(context.Background(), group.ID)
	if err != nil || group.Name != "terraform-all" || len(members) != 2 || members[1].RemoteURL != "https://registry.terraform.io" {
		t.Errorf("group %+v of %+v, %v; want terraform-all with a proxy of registry.terraform.io", group, members, err)
	}
}

func TestAStarterSetCreatesNothingWhenANameIsTaken(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	if _, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "maven-proxy", Format: "raw", Type: "hosted", BlobStore: "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateStarterSet(ctx, org, "maven2", "default"); !errors.Is(err, ErrInvalid) {
		t.Errorf("taken name = %v, want ErrInvalid", err)
	}
	if _, err := a.db.RepositoryByName(ctx, org, "maven-hosted"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("maven-hosted was created before the conflict was found: %v", err)
	}
}

func TestIssuingATokenChecksItsNameAndExpiry(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	id, err := a.auth.CreateUser(ctx, "dev", "long-enough-password", false)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	dev := auth.Principal{UserID: id, Username: "dev", Via: auth.ByPassword}
	if _, err := a.IssueToken(ctx, dev, meta.DefaultOrganization, "ci", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("a token for an organization dev is not in = %v, want ErrInvalid", err)
	}
	if err := a.db.SetMembership(ctx, id, org, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	if _, err := a.IssueToken(ctx, dev, meta.DefaultOrganization, "Bad Name", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad name = %v, want ErrInvalid", err)
	}
	if _, err := a.IssueToken(ctx, dev, meta.DefaultOrganization, "old", &past); !errors.Is(err, ErrInvalid) {
		t.Errorf("past expiry = %v, want ErrInvalid", err)
	}
	token, err := a.IssueToken(ctx, dev, meta.DefaultOrganization, "ci", nil)
	if err != nil || !strings.HasPrefix(token, auth.TokenPrefix) {
		t.Errorf("IssueToken = %q, %v", token, err)
	}
	tokens, err := a.auth.Tokens(ctx, id)
	if err != nil || len(tokens) != 1 || tokens[0].Organization != meta.DefaultOrganization {
		t.Errorf("tokens = %+v, %v; want ci, reaching the default organization", tokens, err)
	}
}

func TestOnlyAPasswordOrASessionIssuesAToken(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	id, err := a.auth.CreateUser(ctx, "dev", "long-enough-password", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.db.SetMembership(ctx, id, org, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	for via, allowed := range map[auth.Credential]bool{auth.ByPassword: true, auth.BySession: true, auth.ByToken: false, "": false} {
		_, err := a.IssueToken(ctx, auth.Principal{UserID: id, Username: "dev", Via: via}, meta.DefaultOrganization, "via-"+string(via)+"x", nil)
		if (err == nil) != allowed || (!allowed && !errors.Is(err, core.ErrForbidden)) {
			t.Errorf("issue through %q = %v, allowed: %v", via, err, allowed)
		}
	}
}
