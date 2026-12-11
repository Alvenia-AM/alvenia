// SPDX-License-Identifier: EUPL-1.2

package signing

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// verify checks sig, detached or clear, against the armored public key.
func verify(
	t *testing.T,
	public string,
	data []byte,
	sig []byte,
	clear bool,
) {
	t.Helper()
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(public))
	if err != nil {
		t.Fatal(err)
	}
	if clear {
		block, _ := clearsign.Decode(sig)
		if block == nil || !bytes.Equal(block.Plaintext, data) {
			t.Fatalf("clear-signed text = %q", sig)
		}
		if _, err := block.VerifySignature(ring, nil); err != nil {
			t.Errorf("clear signature: %v", err)
		}
		return
	}
	check := openpgp.CheckDetachedSignature
	if bytes.HasPrefix(sig, []byte("-----BEGIN")) {
		check = openpgp.CheckArmoredDetachedSignature
	}
	if _, err := check(ring, bytes.NewReader(data), bytes.NewReader(sig), nil); err != nil {
		t.Errorf("detached signature: %v", err)
	}
}

func TestAGeneratedKeySignsAsItsPublicKeyVerifies(t *testing.T) {
	data := []byte("Origin: Alvenia\nSuite: stable\n")
	for _, algorithm := range []Algorithm{Ed25519, RSA4096} {
		k, err := Generate(algorithm, "acme/apt")
		if err != nil {
			t.Fatal(err)
		}
		public, err := k.Public()
		if err != nil || !strings.HasPrefix(public, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
			t.Fatalf("%s public key = %q, %v", algorithm, public, err)
		}
		for _, armored := range []bool{true, false} {
			sig, err := Detached([]*Key{k}, data, armored)
			if err != nil {
				t.Fatal(err)
			}
			verify(t, public, data, sig, false)
		}
		inline, err := Clear([]*Key{k}, data)
		if err != nil {
			t.Fatal(err)
		}
		verify(t, public, data, inline, true)
		want := map[Algorithm]packet.PublicKeyAlgorithm{Ed25519: packet.PubKeyAlgoEdDSA, RSA4096: packet.PubKeyAlgoRSA}[algorithm]
		if k.entity.PrimaryKey.PubKeyAlgo != want || k.entity.PrimaryKey.Version != 4 || len(k.Fingerprint()) != 40 {
			t.Errorf("%s key: algorithm %d, version %d, fingerprint %s", algorithm, k.entity.PrimaryKey.PubKeyAlgo, k.entity.PrimaryKey.Version, k.Fingerprint())
		}
	}
	if _, err := Generate("dsa", "x"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("an unknown algorithm: %v", err)
	}
}

func TestAKeyReadsBackAsTheSameKey(t *testing.T) {
	k, err := Generate(Ed25519, "acme/apt")
	if err != nil {
		t.Fatal(err)
	}
	private, err := k.Private()
	if err != nil {
		t.Fatal(err)
	}
	read, err := Parse(private)
	if err != nil || read.Fingerprint() != k.Fingerprint() {
		t.Fatalf("Parse = %v, %v; want the same key", read, err)
	}
	public, _ := k.Public()
	sig, err := Detached([]*Key{read}, []byte("x"), true)
	if err != nil {
		t.Fatal(err)
	}
	verify(t, public, []byte("x"), sig, false)
}

// issuer is the key ID of the one signature packet in sig.
func issuer(
	t *testing.T,
	sig io.Reader,
) uint64 {
	t.Helper()
	p, err := packet.Read(sig)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := p.(*packet.Signature)
	if !ok || s.IssuerKeyId == nil {
		t.Fatalf("not a signature with an issuer: %T", p)
	}
	return *s.IssuerKeyId
}

func TestAKeyWithASigningSubkeySignsWithItBothWays(t *testing.T) {
	k, _ := Generate(Ed25519, "acme")
	if err := k.entity.AddSigningSubkey(config); err != nil {
		t.Fatal(err)
	}
	sub := k.entity.Subkeys[len(k.entity.Subkeys)-1].PublicKey.KeyId
	data := []byte("Suite: stable\n")
	detached, err := Detached([]*Key{k}, data, false)
	if err != nil {
		t.Fatal(err)
	}
	inline, err := Clear([]*Key{k}, data)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := clearsign.Decode(inline)
	if got := issuer(t, bytes.NewReader(detached)); got != sub {
		t.Errorf("detached signature by %X, want the subkey %X", got, sub)
	}
	if got := issuer(t, block.ArmoredSignature.Body); got != sub {
		t.Errorf("clear signature by %X, want the subkey %X", got, sub)
	}
}

func TestAnUnreadableKeyIsNeverQuotedInTheError(t *testing.T) {
	k, _ := Generate(Ed25519, "acme")
	private, _ := k.Private()
	lines := strings.Split(private, "\n")
	// A corrupted line in the middle of the armored body.
	lines[3] = "!" + lines[3][1:]
	_, err := Parse(strings.Join(lines, "\n"))
	if !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("Parse of a corrupted key: %v", err)
	}
	for _, line := range lines[2 : len(lines)-2] {
		if len(line) > 8 && strings.Contains(err.Error(), line[:8]) {
			t.Errorf("the error %q quotes the key", err)
		}
	}
}

func TestDuringATransitionEitherKeyVerifiesTheSignature(t *testing.T) {
	current, _ := Generate(Ed25519, "new")
	retiring, _ := Generate(RSA4096, "old")
	data := []byte("Suite: stable\n")
	for _, k := range []*Key{current, retiring} {
		public, _ := k.Public()
		for _, armored := range []bool{true, false} {
			sig, err := Detached([]*Key{current, retiring}, data, armored)
			if err != nil {
				t.Fatal(err)
			}
			verify(t, public, data, sig, false)
		}
		inline, err := Clear([]*Key{current, retiring}, data)
		if err != nil {
			t.Fatal(err)
		}
		verify(t, public, data, inline, true)
	}
	if _, err := Detached(nil, data, true); !errors.Is(err, ErrNoKey) {
		t.Errorf("a detached signature without a key: %v", err)
	}
	if _, err := Clear(nil, data); !errors.Is(err, ErrNoKey) {
		t.Errorf("a clear signature without a key: %v", err)
	}
}

func TestOnlyOneUnprotectedPrivateKeyIsAccepted(t *testing.T) {
	a, _ := Generate(Ed25519, "a")
	b, _ := Generate(Ed25519, "b")
	public, _ := a.Public()
	privateA, _ := a.Private()
	privateB, _ := b.Private()
	if err := a.entity.PrivateKey.Encrypt([]byte("secret")); err != nil {
		t.Fatal(err)
	}
	// An encrypted key cannot sign itself again: it is written as it is.
	var out bytes.Buffer
	w, _ := armor.Encode(&out, openpgp.PrivateKeyType, nil)
	if err := a.entity.SerializePrivateWithoutSigning(w, nil); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	protected := out.String()
	for name, armored := range map[string]string{
		"garbage":   "not a key",
		"public":    public,
		"two keys":  privateA + privateB,
		"protected": protected,
	} {
		if _, err := Parse(armored); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: Parse = %v, want ErrInvalidKey", name, err)
		}
	}
}

func TestAnUnknownAlgorithmIsNamedAsItIs(t *testing.T) {
	if label := Algorithm("dsa").Label(); label != "dsa" {
		t.Errorf("Label = %q", label)
	}
}

func TestAKeyringOfTwoKeysInOneBlockIsRefused(t *testing.T) {
	var b bytes.Buffer
	w, err := armor.Encode(&b, openpgp.PrivateKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		k, err := Generate(Ed25519, "acme")
		if err != nil {
			t.Fatal(err)
		}
		if err := k.entity.SerializePrivateWithoutSigning(w, config); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(b.String()); !errors.Is(err, ErrInvalidKey) || !strings.Contains(err.Error(), "2 keys, one expected") {
		t.Errorf("two keys in one block = %v, want refused", err)
	}
}

func TestTheKeyIDIsTheEndOfAV4Fingerprint(t *testing.T) {
	k, err := Generate(Ed25519, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if id := k.KeyID(); len(id) != 16 || !strings.HasSuffix(k.Fingerprint(), id) {
		t.Errorf("key ID %s of fingerprint %s", id, k.Fingerprint())
	}
}

func TestAnAlgorithmAcceptsTheKeysOfItsKindOnly(t *testing.T) {
	ed, err := Generate(Ed25519, "acme")
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := Generate(RSA4096, "acme")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		algorithm Algorithm
		key       *Key
		want      bool
	}{
		"ed25519, an Ed25519 key": {Ed25519, ed, true},
		"ed25519, an RSA key":     {Ed25519, rsaKey, false},
		"rsa4096, an RSA key":     {RSA4096, rsaKey, true},
		"rsa4096, an Ed25519 key": {RSA4096, ed, false},
		"an unknown algorithm":    {Algorithm("dsa"), rsaKey, false},
	} {
		if got := c.algorithm.Accepts(c.key); got != c.want {
			t.Errorf("%s: Accepts = %t", name, got)
		}
	}
	if _, ok := ed.RSA(); ok {
		t.Error("an Ed25519 key gives an RSA key")
	}
	if private, ok := rsaKey.RSA(); !ok || private.N.BitLen() != 4096 {
		t.Errorf("the RSA key = %v, %t", private, ok)
	}
}
