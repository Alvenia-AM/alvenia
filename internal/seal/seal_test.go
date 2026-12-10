// SPDX-License-Identifier: EUPL-1.2

package seal_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alvenia-am/alvenia/internal/seal"
)

func TestASealedValueOpensOnlyWithItsKeyAndWhereItWasSealed(t *testing.T) {
	key := seal.NewKey()
	sealed, err := seal.Seal(key, []byte("TOPSECRET"), "blob_stores/config/7")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("TOPSECRET")) {
		t.Error("the plaintext shows in the sealed value")
	}
	if got, err := seal.Open(key, sealed, "blob_stores/config/7"); err != nil || string(got) != "TOPSECRET" {
		t.Errorf("open = %q, %v", got, err)
	}
	for name, c := range map[string]struct {
		key []byte
		aad string
	}{
		"another row":    {key, "blob_stores/config/8"},
		"another column": {key, "blob_stores/name/7"},
		"another key":    {seal.NewKey(), "blob_stores/config/7"},
	} {
		if _, err := seal.Open(c.key, sealed, c.aad); !errors.Is(err, seal.ErrOpen) {
			t.Errorf("%s = %v, want ErrOpen", name, err)
		}
	}
	tampered := slices.Clone(sealed)
	tampered[len(tampered)-1] ^= 1
	if _, err := seal.Open(key, tampered, "blob_stores/config/7"); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a tampered value = %v, want ErrOpen", err)
	}
	unknown := slices.Clone(sealed)
	unknown[0] = 99
	if _, err := seal.Open(key, unknown, "blob_stores/config/7"); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("an unknown algorithm = %v, want ErrOpen", err)
	}
	if _, err := seal.Seal(key[:16], []byte("TOPSECRET"), "blob_stores/config/7"); err == nil {
		t.Error("a 16-byte key seals: AES-128 would be written as AES-256")
	}
	if _, err := seal.Open(key, sealed[:5], "blob_stores/config/7"); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a truncated value = %v, want ErrOpen", err)
	}
	again, _ := seal.Seal(key, []byte("TOPSECRET"), "blob_stores/config/7")
	if bytes.Equal(again, sealed) {
		t.Error("sealing twice gives the same bytes: the nonce is not random")
	}
}

func TestAKeyWrappedUnderAnOldKEKOpensWhileItIsKept(t *testing.T) {
	old, index := seal.NewKey(), map[int32][]byte{1: seal.NewKey()}
	before, err := seal.New(map[int32][]byte{1: old}, index)
	if err != nil {
		t.Fatal(err)
	}
	dek := seal.NewKey()
	id, wrapped, err := before.Wrap(dek, "users/7")
	if err != nil || id != 1 {
		t.Fatalf("wrap = %d, %v", id, err)
	}
	after, err := seal.New(map[int32][]byte{1: old, 2: seal.NewKey()}, index)
	if err != nil {
		t.Fatal(err)
	}
	if after.Current() != 2 || !slices.Equal(after.IDs(), []int32{1, 2}) {
		t.Errorf("current %d, ids %v; want the highest, 2, and both", after.Current(), after.IDs())
	}
	if got, err := after.Unwrap(1, wrapped, "users/7"); err != nil || !bytes.Equal(got, dek) {
		t.Errorf("a key of KEK 1 under the new keyring = %v", err)
	}
	if _, err := after.Unwrap(1, wrapped, "users/8"); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a key moved to another row = %v, want ErrOpen", err)
	}
	retired, _ := seal.New(map[int32][]byte{2: seal.NewKey()}, index)
	if _, err := retired.Unwrap(1, wrapped, "users/7"); !errors.Is(err, seal.ErrOpen) {
		t.Errorf("a key of a retired KEK = %v, want ErrOpen", err)
	}
	_, b := before.Index("username", "ann")
	_, a := after.Index("username", "ann")
	if !bytes.Equal(b, a) {
		t.Error("the blind index changes with the KEK")
	}
	if _, e := after.Index("email", "ann"); bytes.Equal(a, e) {
		t.Error("two spaces share an index")
	}
}

func TestANameIsIndexedUnderTheNewestIndexKeyAndFoundUnderEach(t *testing.T) {
	kek := map[int32][]byte{1: seal.NewKey()}
	one := seal.NewKey()
	before, _ := seal.New(kek, map[int32][]byte{1: one})
	after, err := seal.New(kek, map[int32][]byte{1: one, 2: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	_, old := before.Index("username", "ann")
	id, current := after.Index("username", "ann")
	if id != 2 || after.CurrentIndex() != 2 || bytes.Equal(old, current) {
		t.Errorf("indexed under key %d; want 2, a new index", id)
	}
	all := after.Indexes("username", "ann")
	if len(all) != 2 || !bytes.Equal(all[0], old) || !bytes.Equal(all[1], current) {
		t.Error("the lookup does not try the index of each key, oldest first")
	}
}

func TestAKeyringRefusesAKeyWithoutAnIDOrOfTheWrongSize(t *testing.T) {
	good := map[int32][]byte{1: seal.NewKey()}
	for name, c := range map[string]struct{ keks, indexes map[int32][]byte }{
		"a KEK numbered 0":         {map[int32][]byte{0: seal.NewKey()}, good},
		"a KEK of 16 bytes":        {map[int32][]byte{1: make([]byte, 16)}, good},
		"an index key numbered -1": {good, map[int32][]byte{-1: seal.NewKey()}},
		"an index key of 31 bytes": {good, map[int32][]byte{1: make([]byte, 31)}},
	} {
		if _, err := seal.New(c.keks, c.indexes); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	if _, err := seal.Load(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing keys folder is accepted")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "kek-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := seal.Load(dir); err == nil {
		t.Error("a KEK that cannot be read is accepted")
	}
}

func TestKeysAreLoadedFromAFolderOfBase64Files(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, key []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := seal.Load(dir); err == nil {
		t.Error("an empty folder is accepted")
	}
	write("index-1", seal.NewKey())
	if _, err := seal.Load(dir); err == nil {
		t.Error("a folder without a KEK is accepted")
	}
	write("kek-1", seal.NewKey())
	write("kek-3", seal.NewKey())
	write("README", []byte("ignored"))
	k, err := seal.Load(dir)
	if err != nil || k.Current() != 3 {
		t.Fatalf("load = %v, current %d; want 3", err, k.Current())
	}
	write("kek-x", seal.NewKey())
	if _, err := seal.Load(dir); err == nil {
		t.Error("a KEK file without a number is accepted")
	}
	if err := os.Remove(filepath.Join(dir, "kek-x")); err != nil {
		t.Fatal(err)
	}
	write("kek-01", seal.NewKey())
	if _, err := seal.Load(dir); err == nil {
		t.Error("kek-01 beside kek-1 is accepted: one of them would be ignored")
	}
	if err := os.Remove(filepath.Join(dir, "kek-01")); err != nil {
		t.Fatal(err)
	}
	write("kek-2", []byte("short"))
	if _, err := seal.Load(dir); err == nil {
		t.Error("a key of 5 bytes is accepted")
	}
}
