// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func sha256Of(
	s string,
) blob.Digest {
	sum := sha256.Sum256([]byte(s))
	return blob.Digest(hex.EncodeToString(sum[:]))
}

func TestAnUploadStartedOnOneInstanceGoesOnOnAnother(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	other := NewService(f.db, &f.authz, http.DefaultClient, slog.New(slog.NewTextHandler(io.Discard, nil)), testFormat{})
	token, err := f.svc.StartUpload(ctx, hosted, "img")
	if err != nil {
		t.Fatal(err)
	}
	for i, chunk := range []string{"ab", "cd", "ef"} {
		svc := []*Service{f.svc, other}[i%2]
		size, err := svc.AppendUpload(ctx, hosted, "img", token, strings.NewReader(chunk))
		if err != nil || size != int64(2*(i+1)) {
			t.Fatalf("chunk %d = %d, %v", i, size, err)
		}
	}
	if size, err := other.UploadSize(ctx, hosted, "img", token); err != nil || size != 6 {
		t.Errorf("UploadSize on the other instance = %d, %v, want 6", size, err)
	}
	if _, err := other.FinishUpload(ctx, hosted, "img", token, Upload{Path: "img/layer", Digest: sha256Of("abcdef")}); err != nil {
		t.Fatal(err)
	}
	if got, err := f.get(t, hosted, "img/layer"); err != nil || got != "abcdef" {
		t.Errorf("stored layer = %q, %v, want its chunks in order", got, err)
	}
	if _, err := f.svc.UploadSize(ctx, hosted, "img", token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a finished upload = %v, want ErrNotFound", err)
	}
}

func TestAnUploadNotMatchingItsDigestIsRefusedAndEnded(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	token, err := f.svc.StartUpload(ctx, hosted, "img")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AppendUpload(ctx, hosted, "img", token, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.FinishUpload(ctx, hosted, "img", token, Upload{Path: "img/layer", Digest: sha256Of("other")}); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("FinishUpload = %v, want ErrDigestMismatch", err)
	}
	if _, err := f.get(t, hosted, "img/layer"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the refused layer = %v, want it unrecorded", err)
	}
	if _, err := f.svc.AppendUpload(ctx, hosted, "img", token, strings.NewReader("more")); !errors.Is(err, ErrNotFound) {
		t.Errorf("a refused upload still takes chunks: %v", err)
	}
}

func TestACancelledUploadIsUnknownAndOnlyHostedRepositoriesTakeUploads(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted})
	token, err := f.svc.StartUpload(ctx, hosted, "img")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.CancelUpload(ctx, hosted, "img", token); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.UploadSize(ctx, hosted, "img", token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a cancelled upload = %v, want ErrNotFound", err)
	}
	if err := f.svc.CancelUpload(ctx, hosted, "img", token); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancelling again = %v, want ErrNotFound", err)
	}
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: "http://127.0.0.1:1"})
	if _, err := f.svc.StartUpload(ctx, proxy, "img"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("an upload to a proxy = %v, want ErrReadOnly", err)
	}
}

func TestAChunkPastTheLimitIsNeitherStoredNorRecorded(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hosted := f.repo(t, meta.Repository{Name: "hosted", Type: meta.Hosted, MaxUploadBytes: 4})
	token, err := f.svc.StartUpload(ctx, hosted, "img")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AppendUpload(ctx, hosted, "img", token, strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AppendUpload(ctx, hosted, "img", token, strings.NewReader("de")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a chunk past the limit = %v, want ErrTooLarge", err)
	}
	if size, err := f.svc.UploadSize(ctx, hosted, "img", token); err != nil || size != 3 {
		t.Errorf("UploadSize = %d, %v, want the first chunk only", size, err)
	}
	if usage, err := f.db.BlobStoreUsage(ctx, []int64{f.store}); err != nil || usage[f.store].Count != 1 {
		t.Errorf("blobs recorded = %+v, %v, want the first chunk only", usage, err)
	}
}
