// SPDX-License-Identifier: EUPL-1.2

// Package sealtest gives tests random keys.
package sealtest

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/alvenia-am/alvenia/internal/seal"
)

// Dir writes a keys folder of one random KEK, kek-1, and one random index key, index-1, as ALVENIA_KEYS_DIR
// expects it.
func Dir(
	t *testing.T,
) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"kek-1", "index-1"} {
		key := base64.StdEncoding.EncodeToString(seal.NewKey())
		if err := os.WriteFile(filepath.Join(dir, name), []byte(key), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Keyring returns a keyring of one random KEK and one random index key, both id 1.
func Keyring(
	t *testing.T,
) *seal.Keyring {
	t.Helper()
	k, err := seal.New(map[int32][]byte{1: seal.NewKey()}, map[int32][]byte{1: seal.NewKey()})
	if err != nil {
		t.Fatal(err)
	}
	return k
}
