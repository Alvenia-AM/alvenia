// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
)

// refuse answers a write as S3 answers it: after reading its body, with status and an error of code.
func refuse(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	code string,
) {
	_, _ = io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>`+code+`</Code><Message>`+code+`</Message></Error>`)
}

// refusal is the status of the S3 error err wraps, zero for none.
func refusal(
	err error,
) int {
	var resp minio.ErrorResponse
	if !errors.As(err, &resp) {
		return 0
	}
	return resp.StatusCode
}

// writesRefused serves the bucket, the first refused writes answered with status and code, and counts the writes.
func writesRefused(
	refused int32,
	status int,
	code string,
	writes *atomic.Int32,
) func(http.Handler) http.Handler {
	return func(bucket http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && writes.Add(1) <= refused {
				refuse(w, r, status, code)
				return
			}
			bucket.ServeHTTP(w, r)
		})
	}
}

func TestS3StoreWritesAgainABlobRefusedForAConcurrentWriteOfIt(t *testing.T) {
	var writes atomic.Int32
	s := newS3StoreBehind(t, writesRefused(2, http.StatusConflict, "ConditionalRequestConflict", &writes))
	info, err := s.Put(context.Background(), strings.NewReader("hello"), acceptAll)
	if err != nil {
		t.Fatal(err)
	}
	if info != (Info{Digest: helloDigest, Size: 5}) {
		t.Errorf("Put = %+v", info)
	}
	if got := read(t, s, helloDigest); got != "hello" {
		t.Errorf("read %q, want hello", got)
	}
	if n := writes.Load(); n != 3 {
		t.Errorf("%d writes, want 2 refused then 1 stored", n)
	}
}

func TestS3StoreTakesTheBlobTheConcurrentWriteStored(t *testing.T) {
	var writes atomic.Int32
	// The concurrent write ends first: the bucket holds the blob, yet this write is refused.
	s := newS3StoreBehind(t, func(bucket http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPut {
				bucket.ServeHTTP(w, r)
				return
			}
			writes.Add(1)
			bucket.ServeHTTP(httptest.NewRecorder(), r)
			refuse(w, r, http.StatusConflict, "ConditionalRequestConflict")
		})
	})
	if _, err := s.Put(context.Background(), strings.NewReader("hello"), acceptAll); err != nil {
		t.Fatal(err)
	}
	if got := read(t, s, helloDigest); got != "hello" {
		t.Errorf("read %q, want hello", got)
	}
	if n := writes.Load(); n != 1 {
		t.Errorf("%d writes, want the refused one only", n)
	}
}

func TestS3StoreGivesUpOnAConflictThatLasts(t *testing.T) {
	var writes atomic.Int32
	s := newS3StoreBehind(t, writesRefused(1<<30, http.StatusConflict, "ConditionalRequestConflict", &writes))
	_, err := s.Put(context.Background(), strings.NewReader("hello"), acceptAll)
	if status := refusal(err); status != http.StatusConflict {
		t.Fatalf("Put = %v, want the conflict", err)
	}
	if n := writes.Load(); n != 1+conflictRetries {
		t.Errorf("%d writes, want %d", n, 1+conflictRetries)
	}
}

func TestS3StoreStopsWaitingForAConflictOnceItsCallerGivesUp(t *testing.T) {
	var writes atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refused := writesRefused(1<<30, http.StatusConflict, "ConditionalRequestConflict", &writes)
	s := newS3StoreBehind(t, func(bucket http.Handler) http.Handler {
		front := refused(bucket)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			front.ServeHTTP(w, r)
			// Once the client read the refusal and waits, or else while it reads it: either way Put must end.
			if r.Method == http.MethodPut {
				time.AfterFunc(50*time.Millisecond, cancel)
			}
		})
	})
	s.conflictWait = time.Hour
	_, err := s.Put(ctx, strings.NewReader("hello"), acceptAll)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Put = %v, want context.Canceled", err)
	}
	if n := writes.Load(); n != 1 {
		t.Errorf("%d writes, want 1", n)
	}
}

func TestS3StoreWritesOnceABlobRefusedForAnotherReason(t *testing.T) {
	var writes atomic.Int32
	s := newS3StoreBehind(t, writesRefused(1, http.StatusForbidden, "AccessDenied", &writes))
	_, err := s.Put(context.Background(), strings.NewReader("hello"), acceptAll)
	if status := refusal(err); status != http.StatusForbidden {
		t.Fatalf("Put = %v, want the refusal", err)
	}
	if n := writes.Load(); n != 1 {
		t.Errorf("%d writes, want 1", n)
	}
}
