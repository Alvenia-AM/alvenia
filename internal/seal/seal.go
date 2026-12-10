// SPDX-License-Identifier: EUPL-1.2

// Package seal encrypts values at rest with envelope encryption.
//
// A value is sealed with AES-256-GCM under a data key (DEK) of its own row, with associated data naming the
// table, the column and the row, so a value copied to another row or column no longer opens. A DEK is stored in
// its row wrapped by a key encryption key: the key of the row's organization, itself wrapped by a master key
// (KEK), or the KEK directly for what belongs to no organization. KEKs never enter the database: they are files
// named kek-<id>, the highest id sealing new keys and every id opening old ones, so rotating the KEK only
// rewraps keys. Deleting an organization's key leaves its values unreadable.
//
// A sealed value starts with one byte naming its algorithm, so another can be read beside it later. Values that
// must be found again (a user name) are also indexed blindly, by an HMAC-SHA-256 under an index key, files
// index-<id> versioned like the KEKs: the highest id indexes, and a value is looked up under every id present.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

// KeySize is the size of every key, in bytes: AES-256 and the HMAC key alike.
const KeySize = 32

// aes256GCM is the byte that starts a value sealed with AES-256-GCM and a random 96-bit nonce.
const aes256GCM byte = 1

// The prefixes of the key files in a keys folder, followed by the key's id.
const (
	kekPrefix   = "kek-"
	indexPrefix = "index-"
)

// ErrOpen is returned when a value or a key does not open: wrong key, other row or column, or tampering.
var ErrOpen = errors.New("sealed value does not open")

// versions are the keys of one kind by id: the highest is current, and every one stays usable.
type versions struct {
	keys    map[int32][]byte
	current int32
}

func newVersions(
	kind string,
	keys map[int32][]byte,
) (versions, error) {
	if len(keys) == 0 {
		return versions{}, fmt.Errorf("no %s", kind)
	}
	v := versions{keys: map[int32][]byte{}}
	for id, key := range keys {
		if id <= 0 || len(key) != KeySize {
			return versions{}, fmt.Errorf("%s %d: want a positive id and %d bytes", kind, id, KeySize)
		}
		v.keys[id] = key
		v.current = max(v.current, id)
	}
	return v, nil
}

func (v versions) ids() []int32 {
	ids := make([]int32, 0, len(v.keys))
	for id := range v.keys {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Keyring holds the master keys and the blind index keys.
type Keyring struct {
	keks    versions
	indexes versions
}

// New checks the keys and returns a keyring that seals under the highest KEK id and indexes under the highest
// index key id.
func New(
	keks map[int32][]byte,
	indexes map[int32][]byte,
) (*Keyring, error) {
	k := &Keyring{}
	var err error
	if k.keks, err = newVersions("master key (KEK)", keks); err != nil {
		return nil, err
	}
	if k.indexes, err = newVersions("index key", indexes); err != nil {
		return nil, err
	}
	return k, nil
}

// Load reads the keys of dir: the files kek-<id> and index-<id>, each holding 32 bytes in standard base64.
func Load(
	dir string,
) (*Keyring, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open the keys folder: %w", err)
	}
	defer func() {
		_ = root.Close()
	}()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("read the keys folder: %w", err)
	}
	found := map[string]map[int32][]byte{kekPrefix: {}, indexPrefix: {}}
	for _, e := range entries {
		name := e.Name()
		for prefix, keys := range found {
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			id, err := strconv.ParseInt(strings.TrimPrefix(name, prefix), 10, 32)
			if err != nil {
				return nil, fmt.Errorf("key file %s: want %s<positive number>", name, prefix)
			}
			if _, dup := keys[int32(id)]; dup {
				return nil, fmt.Errorf("key file %s: another file names the key %s%d", name, prefix, id)
			}
			if keys[int32(id)], err = readKey(root, name); err != nil {
				return nil, err
			}
		}
	}
	return New(found[kekPrefix], found[indexPrefix])
}

func readKey(
	root *os.Root,
	name string,
) ([]byte, error) {
	text, err := root.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read key %s: %w", name, err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil || len(key) != KeySize {
		return nil, fmt.Errorf("key %s: want %d bytes in standard base64", name, KeySize)
	}
	return key, nil
}

// Current is the id of the KEK that wraps new keys.
func (k *Keyring) Current() int32 {
	return k.keks.current
}

// IDs lists the KEK ids the keyring opens, in order.
func (k *Keyring) IDs() []int32 {
	return k.keks.ids()
}

// CurrentIndex is the id of the index key that indexes new values.
func (k *Keyring) CurrentIndex() int32 {
	return k.indexes.current
}

// IndexIDs lists the index key ids of the keyring, in order.
func (k *Keyring) IndexIDs() []int32 {
	return k.indexes.ids()
}

// Wrap seals key under the current KEK; aad names where the wrapped key is stored.
func (k *Keyring) Wrap(
	key []byte,
	aad string,
) (int32, []byte, error) {
	wrapped, err := Seal(k.keks.keys[k.keks.current], key, aad)
	return k.keks.current, wrapped, err
}

// Unwrap opens a key that the KEK kekID wrapped.
func (k *Keyring) Unwrap(
	kekID int32,
	wrapped []byte,
	aad string,
) ([]byte, error) {
	kek, ok := k.keks.keys[kekID]
	if !ok {
		return nil, fmt.Errorf("master key %d is not in the keys folder: %w", kekID, ErrOpen)
	}
	return Open(kek, wrapped, aad)
}

// Index is the blind index of value under the current index key, in the space named by what, so equal values
// in two spaces differ; it returns the id of that key.
func (k *Keyring) Index(
	what string,
	value string,
) (int32, []byte) {
	return k.indexes.current, index(k.indexes.keys[k.indexes.current], what, value)
}

// Indexes are the blind indexes of value under every index key, to find it whichever key indexed it.
func (k *Keyring) Indexes(
	what string,
	value string,
) [][]byte {
	all := make([][]byte, 0, len(k.indexes.keys))
	for _, id := range k.indexes.ids() {
		all = append(all, index(k.indexes.keys[id], what, value))
	}
	return all
}

func index(
	key []byte,
	what string,
	value string,
) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(what + "\x00" + value))
	return mac.Sum(nil)
}

// NewKey returns a random key.
func NewKey() []byte {
	key := make([]byte, KeySize)
	// crypto/rand.Read never fails: it crashes the program rather than return weak bytes.
	_, _ = rand.Read(key)
	return key
}

// Seal encrypts plaintext under key, bound to aad.
func Seal(
	key []byte,
	plaintext []byte,
	aad string,
) ([]byte, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, fmt.Errorf("seal %s: %w", aad, err)
	}
	// A random 96-bit nonce per value: a DEK seals a handful of values and a KEK one key per organization and
	// per account, far below the 2^32 values per key that random nonces allow under GCM.
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	out := append([]byte{aes256GCM}, nonce...)
	return aead.Seal(out, nonce, plaintext, []byte(aad)), nil
}

// Open decrypts what Seal returned under the same key and aad.
func Open(
	key []byte,
	sealed []byte,
	aad string,
) ([]byte, error) {
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	size := aead.NonceSize()
	if len(sealed) < 1+size || sealed[0] != aes256GCM {
		return nil, fmt.Errorf("unknown algorithm or truncated value: %w", ErrOpen)
	}
	nonce, ciphertext := sealed[1:1+size], sealed[1+size:]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte(aad))
	if err != nil {
		return nil, ErrOpen
	}
	return plaintext, nil
}

func gcm(
	key []byte,
) (cipher.AEAD, error) {
	// aes.NewCipher also takes 16 or 24 bytes: AES-128 or AES-192 would then be written as AES-256.
	if len(key) != KeySize {
		return nil, fmt.Errorf("key: want %d bytes, not %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("key: %w", err)
	}
	return cipher.NewGCM(block)
}
