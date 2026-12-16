// SPDX-License-Identifier: EUPL-1.2

package task

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/meta/metatest"
	"github.com/alvenia-am/alvenia/internal/seal/sealtest"
)

type plainFormat struct{}

func (plainFormat) Name() string {
	return "plain"
}

func (plainFormat) Mutable(
	_ string,
) bool {
	return false
}

func (plainFormat) Handler(
	_ meta.Repository,
	_ *core.Service,
) http.Handler {
	return http.NotFoundHandler()
}

type fixture struct {
	pool   *pgxpool.Pool
	db     *meta.DB
	auth   *auth.Service
	svc    *core.Service
	store  blob.Store
	dir    string
	worker *Worker
	repos  map[string]meta.Repository
	// org is the default organization, where the repositories are.
	org meta.Organization
}

// newFixture has a repository "short" deleting assets unused for 30 days and "kept" without policy.
func newFixture(
	t *testing.T,
) *fixture {
	pool := metatest.Pool(t)
	keys := sealtest.Keyring(t)
	ctx := context.Background()
	if _, err := meta.Migrate(ctx, pool, keys); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := meta.New(pool, keys)
	org, err := db.OrganizationBySlug(ctx, meta.DefaultOrganization)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := db.CreateBlobStore(ctx, meta.BlobStore{OrganizationID: org.ID, Name: "default", Type: "file", Config: []byte(`{"path": "` + dir + `"}`)})
	if err != nil {
		t.Fatal(err)
	}
	store, err := blob.NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	f := &fixture{pool: pool, db: db, auth: auth.New(pool, keys), store: store, dir: dir, repos: map[string]meta.Repository{}, org: org}
	f.svc = core.NewService(db, nil, http.DefaultClient, logger, plainFormat{})
	f.worker = New(db, f.auth, logger)
	for name, days := range map[string]int{"short": 30, "kept": 0} {
		r, err := db.CreateRepository(ctx, meta.Repository{OrganizationID: f.org.ID, Name: name, Format: "plain", Type: meta.Hosted, BlobStoreID: bs.ID, CleanupUnusedDays: days})
		if err != nil {
			t.Fatal(err)
		}
		f.repos[name] = r
	}
	return f
}

func (f *fixture) put(
	t *testing.T,
	repo string,
	path string,
	content string,
	component *meta.ComponentKey,
) meta.Asset {
	t.Helper()
	a, err := f.svc.Store(context.Background(), f.repos[repo], core.Upload{Path: path, Component: component}, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// age moves an asset's last use, and its blob's last write, days into the past.
func (f *fixture) age(
	t *testing.T,
	a meta.Asset,
	days int,
) {
	t.Helper()
	ctx := context.Background()
	past := time.Now().AddDate(0, 0, -days)
	if _, err := f.pool.Exec(ctx, `UPDATE assets SET verified_at = $2, last_downloaded_at = NULL WHERE id = $1`, a.ID, past); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE blobs SET written_at = $2 WHERE digest = $1`, a.Digest, past); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) exists(
	t *testing.T,
	repo string,
	path string,
) bool {
	t.Helper()
	ok, err := f.svc.Exists(context.Background(), f.repos[repo], path)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestThePolicyDeletesUnusedAssetsAndThePassReclaimsTheirBlobs(t *testing.T) {
	f := newFixture(t)
	lib := &meta.ComponentKey{Name: "lib", Version: "1.0"}
	old := f.put(t, "short", "old.jar", "old bytes", lib)
	recent := f.put(t, "short", "recent.jar", "recent bytes", nil)
	keptOld := f.put(t, "kept", "old.jar", "kept bytes", nil)
	f.age(t, old, 31)
	f.age(t, recent, 29)
	f.age(t, keptOld, 400)

	rep, err := f.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Assets != 1 || rep.Blobs != 1 {
		t.Errorf("report = %+v, want 1 asset and its blob", rep)
	}
	if f.exists(t, "short", "old.jar") || !f.exists(t, "short", "recent.jar") || !f.exists(t, "kept", "old.jar") {
		t.Error("the policy deleted the wrong assets")
	}
	if _, err := f.store.Stat(context.Background(), old.Digest); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("the deleted asset's blob is still stored: %v", err)
	}
	var components int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM components`).Scan(&components); err != nil {
		t.Fatal(err)
	}
	if components != 0 {
		t.Errorf("%d components left without assets", components)
	}
}

func TestADownloadKeepsAnAssetAlive(t *testing.T) {
	f := newFixture(t)
	a := f.put(t, "short", "used.jar", "used", nil)
	f.age(t, a, 60)
	c, err := f.svc.Get(context.Background(), f.repos["short"], "used.jar")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Body.Close()
	if _, err := f.worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.exists(t, "short", "used.jar") {
		t.Error("an asset downloaded just now was deleted as unused")
	}
}

func TestAnOrphanBlobIsKeptDuringItsGraceOrWhileShared(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	shared := f.put(t, "kept", "a", "same bytes", nil)
	f.put(t, "kept", "b", "same bytes", nil)
	replaced := f.put(t, "kept", "c", "first version", nil)
	f.put(t, "kept", "c", "second version", nil)
	if err := f.svc.Delete(ctx, f.repos["kept"], "a"); err != nil {
		t.Fatal(err)
	}

	rep, err := f.worker.RunOnce(ctx)
	if err != nil || rep.Blobs != 0 {
		t.Fatalf("pass within the grace = %+v, %v, want no blob purged", rep, err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE blobs SET written_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if rep, err = f.worker.RunOnce(ctx); err != nil || rep.Blobs != 1 {
		t.Fatalf("pass after the grace = %+v, %v, want the replaced version only", rep, err)
	}
	if _, err := f.store.Stat(ctx, replaced.Digest); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("the replaced version is still stored: %v", err)
	}
	if _, err := f.store.Stat(ctx, shared.Digest); err != nil {
		t.Errorf("a blob still referenced by b was deleted: %v", err)
	}
}

func TestAPassWhoseStoreCannotDeleteAnOrphanFailsAndKeepsItForTheNextPass(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	orphan := f.put(t, "kept", "a", "orphan bytes", nil)
	if err := f.svc.Delete(ctx, f.repos["kept"], "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE blobs SET written_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	// A non-empty folder in place of the blob's file, which the store cannot remove.
	path := filepath.Join(f.dir, "blobs", string(orphan.Digest[0:2]), string(orphan.Digest[2:4]), string(orphan.Digest))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := f.worker.RunOnce(ctx); err == nil {
		t.Fatal("a pass whose store refused a deletion reported no failure")
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if rep, err := f.worker.RunOnce(ctx); err != nil || rep.Blobs != 1 {
		t.Fatalf("next pass = %+v, %v, want the kept orphan purged", rep, err)
	}
	if _, err := f.store.Stat(ctx, orphan.Digest); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("the orphan is still stored: %v", err)
	}
}

func TestAPassEndsAnIdleUploadAndReclaimsItsChunks(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	repo := f.repos["kept"]
	token, err := f.svc.StartUpload(ctx, repo, "img")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AppendUpload(ctx, repo, "img", token, strings.NewReader("abandoned chunk")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE upload_sessions SET updated_at = now() - interval '8 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE blobs SET written_at = now() - interval '8 days'`); err != nil {
		t.Fatal(err)
	}
	rep, err := f.worker.RunOnce(ctx)
	if err != nil || rep.Uploads != 1 || rep.Blobs != 1 {
		t.Fatalf("pass = %+v, %v, want the idle upload ended and its chunk purged", rep, err)
	}
	if _, err := f.svc.UploadSize(ctx, repo, "img", token); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("the idle upload = %v, want it ended", err)
	}
}

func TestExpiredTokensArePurged(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id, err := f.auth.CreateUser(ctx, "dev", "dev-password", false)
	if err != nil {
		t.Fatal(err)
	}
	past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	for name, expires := range map[string]*time.Time{"old": &past, "live": &future, "forever": nil} {
		if _, err := f.auth.CreateToken(ctx, id, f.org.ID, name, expires); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := f.worker.RunOnce(ctx)
	if err != nil || rep.Tokens != 1 {
		t.Errorf("report = %+v, %v, want the expired token only", rep, err)
	}
}

func TestAPassRenewsTheKeysPastTheirAgeOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if rep, err := f.worker.RunOnce(ctx); err != nil || rep.Keys != (meta.KeyRotation{}) {
		t.Fatalf("a pass over fresh keys = %+v, %v; want none renewed", rep.Keys, err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE organizations SET key_rotated_at = now() - interval '2 years'`); err != nil {
		t.Fatal(err)
	}
	if rep, err := f.worker.RunOnce(ctx); err != nil || rep.Keys.OrgKeys != 1 {
		t.Errorf("a pass with the organization key a year old = %+v, %v; want it renewed", rep.Keys, err)
	}
}

func TestTheWorkerIsHealthyWhileAPassSucceededOrRunsLately(t *testing.T) {
	w := &Worker{}
	now := time.Now()
	// The interval Run was given, every 5 minutes.
	w.interval.Store((5 * time.Minute).Nanoseconds())
	if w.Healthy(now) {
		t.Error("a worker that never ran a pass is healthy")
	}
	w.succeeded.Store(now.Add(-10 * time.Minute).UnixNano())
	if !w.Healthy(now) {
		t.Error("a pass that succeeded 10 minutes ago, every 5, leaves the worker unhealthy")
	}
	w.succeeded.Store(now.Add(-12 * time.Minute).UnixNano())
	if w.Healthy(now) {
		t.Error("no pass succeeded for 12 minutes, every 5, and the worker is healthy")
	}
	w.started.Store(now.Add(-2 * time.Minute).UnixNano())
	if !w.Healthy(now) {
		t.Error("a pass running for 2 minutes leaves the worker unhealthy")
	}
	w.started.Store(now.Add(-20 * time.Minute).UnixNano())
	if w.Healthy(now) {
		t.Error("a pass hanging for 20 minutes leaves the worker healthy")
	}
}

func TestRunMakesTheWorkerHealthyOnceAPassSucceeds(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.worker.Run(ctx, time.Hour)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !f.worker.Healthy(time.Now()) {
		if time.Now().After(deadline) {
			t.Fatal("the worker is still unhealthy 10 seconds after its first pass began")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestRunStopsWithItsContext(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.worker.Run(ctx, time.Hour)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
}
