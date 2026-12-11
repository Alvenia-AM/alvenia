// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/seal"
)

func TestASignedPathReadsThatPathUntilItExpires(t *testing.T) {
	now := time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)
	kek, index := seal.NewKey(), seal.NewKey()
	keys, err := seal.New(map[int32][]byte{1: kek}, map[int32][]byte{1: index})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{keys: keys, now: func() time.Time {
		return now
	}}
	path := "/repository/acme/tf/modules/acme/vpc/aws/1.0.0.tar.gz"
	query := s.SignPath(path).Encode()
	reads := func(target string) bool {
		return s.signedRead(httptest.NewRequest("GET", target, nil))
	}
	if !reads(path + "?" + query) {
		t.Fatal("the signed path does not read")
	}
	if reads("/repository/acme/tf/modules/acme/other/aws/1.0.0.tar.gz?"+query) || reads(path) || reads(path+"?expires=1&signature=00") {
		t.Error("another path, no signature or a forged one reads")
	}
	// A format that reads on a POST, as Git LFS does, would otherwise take a signed address for its writes too.
	if s.signedRead(httptest.NewRequest("POST", path+"?"+query, nil)) {
		t.Error("a signed address reads with POST")
	}
	// An index key added by a rotation still checks the addresses handed out under the former one.
	rotated, err := seal.New(map[int32][]byte{1: kek}, map[int32][]byte{1: index, 2: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	s.keys = rotated
	if !reads(path + "?" + query) {
		t.Error("a rotation of the index key broke an address handed out")
	}
	now = now.Add(SignedTTL)
	if reads(path + "?" + query) {
		t.Error("an expired signature reads")
	}
}
