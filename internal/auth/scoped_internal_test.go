// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/seal"
)

// clocked is a service of fresh keys whose clock reads *now.
func clocked(
	t *testing.T,
	now *time.Time,
) *Service {
	t.Helper()
	keys, err := seal.New(map[int32][]byte{1: seal.NewKey()}, map[int32][]byte{1: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	return &Service{keys: keys, now: func() time.Time {
		return *now
	}}
}

func TestAScopedTokenEndsAfterItsHour(t *testing.T) {
	now := time.Date(2027, 1, 1, 20, 0, 0, 0, time.UTC)
	s := clocked(t, &now)
	token, expires := s.issueScoped(Principal{}, 7, true)
	if !expires.Equal(now.Add(ScopedTTL)) {
		t.Errorf("expires = %v, want an hour later", expires)
	}
	p, err := s.byScopedToken(context.Background(), token)
	if err != nil || p.Scope != 7 || !p.ScopeWrite || p.Via != ByScopedToken {
		t.Fatalf("token read back = %+v, %v", p, err)
	}
	now = now.Add(ScopedTTL)
	if _, err := s.byScopedToken(context.Background(), token); !errors.Is(err, core.ErrUnauthenticated) {
		t.Errorf("token at its expiry = %v, want ErrUnauthenticated", err)
	}
}

func TestASignedUploadTakesAPutToThatPathOnly(t *testing.T) {
	now := time.Date(2027, 1, 1, 20, 0, 0, 0, time.UTC)
	s := clocked(t, &now)
	path := "/repository/acme/hf/lfs/objects/0123"
	query := "?" + s.SignUpload(path).Encode()
	if !s.signedPut(httptest.NewRequest("PUT", path+query, nil)) {
		t.Fatal("the signed upload is refused")
	}
	if s.signedRead(httptest.NewRequest("GET", path+query, nil)) || s.signedPut(httptest.NewRequest("POST", path+query, nil)) {
		t.Error("an upload signature reads, or takes a POST")
	}
	if s.signedPut(httptest.NewRequest("PUT", path+"4"+query, nil)) {
		t.Error("an upload signature takes another path")
	}
	read := "?" + s.SignPath(path).Encode()
	if s.signedPut(httptest.NewRequest("PUT", path+read, nil)) {
		t.Error("a read signature takes an upload")
	}
	now = now.Add(SignedTTL)
	if s.signedPut(httptest.NewRequest("PUT", path+query, nil)) {
		t.Error("an expired upload signature is taken")
	}
}
