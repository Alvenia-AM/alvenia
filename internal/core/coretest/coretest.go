// SPDX-License-Identifier: EUPL-1.2

// Package coretest runs the real server on a test database and file blob store.
package coretest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
	"github.com/alvenia-am/alvenia/internal/server"
)

// AdminPassword is the password of the "admin" user every Env starts with.
const AdminPassword = "admin-password"

// Env is a running server with an empty, migrated database and one platform administrator, who also administers
// the default organization as create-admin makes them.
type Env struct {
	DB   *meta.DB
	Auth *auth.Service
	// Pool reaches the test database directly, to set up what no rule would create.
	Pool *pgxpool.Pool
	// Keys seal the values at rest.
	Keys *seal.Keyring
	// URL is the base of the server, without trailing slash.
	URL         string
	BlobStoreID int64
	// Org is the default organization, where Repository creates what names none.
	Org meta.Organization
	// BlobRoot is the folder of Org under the blob root, where its file blob stores must be created.
	BlobRoot string
	// User and Password authenticate Do; an empty User sends anonymous requests.
	User     string
	Password string
}

// SaveAsset records an asset as an upload does, its blob reserved first, without storing any content.
func (e *Env) SaveAsset(
	ctx context.Context,
	in meta.AssetInput,
) (meta.Asset, error) {
	if err := e.DB.ReserveBlob(ctx, in.Repository.BlobStoreID, in.Blob); err != nil {
		return meta.Asset{}, err
	}
	return e.DB.SaveAsset(ctx, in)
}

// New serves the formats under core.RoutePrefix; the test is skipped without a test database.
func New(
	t *testing.T,
	formats ...core.Format,
) *Env {
	t.Helper()
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := meta.Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	db := meta.New(pool, keys)
	org, err := db.OrganizationBySlug(ctx, meta.DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	blobRoot := filepath.Join(root, org.Slug)
	bs, err := db.CreateBlobStore(ctx, meta.BlobStore{OrganizationID: org.ID, Name: "default", Type: "file", Config: []byte(`{"path": "` + filepath.Join(blobRoot, "default") + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	authn := auth.New(pool, keys)
	adminID, err := authn.CreateUser(ctx, "admin", AdminPassword, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMembership(ctx, adminID, org.ID, meta.OrgAdmin); err != nil {
		t.Fatal(err)
	}
	storage := admin.Storage{Root: root, FileStores: true}
	handler, err := server.New(t.Context(), pool, keys, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), storage, formats...)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the pool's cleanup, so it runs first: the pool closes once the live updates stopped.
	t.Cleanup(handler.Wait)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &Env{DB: db, Auth: authn, Pool: pool, Keys: keys, URL: srv.URL, BlobStoreID: bs.ID, Org: org, BlobRoot: blobRoot, User: "admin", Password: AdminPassword}
}

// Repository creates a repository, in the default organization unless r names one; a hosted or proxy one gets
// the default blob store.
func (e *Env) Repository(
	t *testing.T,
	r meta.Repository,
) meta.Repository {
	t.Helper()
	if r.OrganizationID == 0 {
		r.OrganizationID = e.Org.ID
	}
	if r.Type != meta.Group {
		r.BlobStoreID = e.BlobStoreID
	}
	created, err := e.DB.CreateRepository(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

// Group creates a group of the members, in order.
func (e *Env) Group(
	t *testing.T,
	name string,
	format string,
	members ...meta.Repository,
) meta.Repository {
	t.Helper()
	g := e.Repository(t, meta.Repository{Name: name, Format: format, Type: meta.Group})
	ids := make([]int64, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	if err := e.DB.SetGroupMembers(context.Background(), g.ID, ids); err != nil {
		t.Fatal(err)
	}
	return g
}

// noRedirect hands redirects back to the test, which asserts on them.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// Response is a fully read HTTP answer.
type Response struct {
	Status int
	Header http.Header
	Body   string
}

// Do sends a request to the server; path starts with a slash.
func (e *Env) Do(
	t *testing.T,
	method string,
	path string,
	body io.Reader,
	header http.Header,
) Response {
	t.Helper()
	req, err := http.NewRequest(method, e.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if e.User != "" {
		req.SetBasicAuth(e.User, e.Password)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return Response{Status: resp.StatusCode, Header: resp.Header, Body: string(b)}
}
