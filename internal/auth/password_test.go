// SPDX-License-Identifier: EUPL-1.2

package auth

import (
	"crypto/sha256"
	"strings"
	"testing"
	"time"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	hash, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Errorf("hash %q is not a PHC argon2id string", hash)
	}
	if ok, err := verifyPassword(hash, "s3cret"); !ok || err != nil {
		t.Errorf("right password = %v, %v", ok, err)
	}
	if ok, err := verifyPassword(hash, "S3cret"); ok || err != nil {
		t.Errorf("wrong password = %v, %v", ok, err)
	}
	other, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if other == hash {
		t.Error("two hashes of one password are equal: the salt is not random")
	}
}

func TestVerifyPasswordRejectsAMalformedHash(t *testing.T) {
	for _, bad := range []string{"", "plain", "$bcrypt$x$y$z$w", "$argon2id$v=18$m=1,t=1,p=1$c2FsdA$a2V5", "$argon2id$v=19$m=x$c2FsdA$a2V5", "$argon2id$v=19$m=1,t=1,p=1$!$a2V5"} {
		if _, err := verifyPassword(bad, "x"); err == nil {
			t.Errorf("verifyPassword(%q) accepted", bad)
		}
	}
}

func TestATamperedKeyNeverVerifiesAnyPassword(t *testing.T) {
	hash, err := HashPassword("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	prefix := hash[:strings.LastIndex(hash, "$")+1]
	for _, key := range []string{"", "a2V5"} {
		for _, password := range []string{"", "s3cret", "anything"} {
			if ok, _ := verifyPassword(prefix+key, password); ok {
				t.Errorf("key %q accepted password %q", key, password)
			}
		}
	}
}

func TestAVerifiedPasswordIsTrustedForItsTTLOnly(t *testing.T) {
	now := time.Now()
	s := &Service{now: func() time.Time { return now }, verified: map[[32]byte]time.Time{}}
	key := sha256.Sum256([]byte("hash\x00password"))
	other := sha256.Sum256([]byte("new hash\x00password"))
	s.remember(key)
	if !s.recentlyVerified(key) {
		t.Error("a password just verified is not trusted")
	}
	if s.recentlyVerified(other) {
		t.Error("a changed hash is trusted without verification")
	}
	now = now.Add(verifiedTTL)
	if s.recentlyVerified(key) {
		t.Error("a verification older than its TTL is still trusted")
	}
	s.remember(other)
	if _, kept := s.verified[key]; kept {
		t.Error("an expired verification is never evicted")
	}
}
