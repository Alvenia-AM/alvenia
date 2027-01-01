// SPDX-License-Identifier: EUPL-1.2

// Package xet reads and writes the storage formats of the Xet protocol (https://huggingface.co/docs/xet), the
// content-addressed store behind the Hugging Face Hub: the hashes of chunks, xorbs, files and file terms, xorbs
// (series of compressed chunks) and shards (file reconstructions and xorb listings).
//
// A file is cut into chunks by its client, which hashes each chunk, packs new chunks into xorbs, uploads them,
// then uploads a shard that lists its new xorbs and describes each file as terms, chunk ranges of xorbs. This
// package does not cut files into chunks: it checks what a client sends and serves it back. ReadXorb decompresses
// and hashes every chunk of an uploaded xorb, so the caller compares the xorb hash with the one it was told;
// DecodeChunks streams a range of chunks of a stored xorb; ReadShard parses an uploaded shard; WriteShard answers a
// global deduplication query.
//
// Every reader takes untrusted input: it allocates in proportion to its input and within the limits of the
// specification, refuses what breaks the format with an error wrapping ErrMalformed, and never panics.
package xet

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ErrMalformed is wrapped by every error about input that breaks a Xet format.
var ErrMalformed = errors.New("malformed xet data")

// Hash is a Xet hash as the formats store it: 32 bytes, read by the protocol as four little-endian 64-bit words.
type Hash [32]byte

// String gives the hash as the API and the Hub write it: its four words in hexadecimal, each on 16 digits.
func (h Hash) String() string {
	return string(h.appendString(nil))
}

// appendString appends the hash as String writes it to b.
func (h Hash) appendString(
	b []byte,
) []byte {
	r := h.wordSwapped()
	return hex.AppendEncode(b, r[:])
}

// hashForm is the only form ParseHash reads, as String writes it.
const hashForm = "a hash is 64 lowercase hexadecimal characters"

// ParseHash reads a hash written as String writes it.
func ParseHash(
	s string,
) (Hash, error) {
	var h Hash
	if len(s) != 2*len(h) || strings.ToLower(s) != s {
		return Hash{}, fmt.Errorf("%w: %s", ErrMalformed, hashForm)
	}
	if _, err := hex.Decode(h[:], []byte(s)); err != nil {
		return Hash{}, fmt.Errorf("%w: %s: %w", ErrMalformed, hashForm, err)
	}
	return h.wordSwapped(), nil
}

// wordSwapped reverses the bytes of each 8-byte word, which turns a hash into the bytes of its string and back.
func (h Hash) wordSwapped() Hash {
	var r Hash
	for i := range h {
		r[i] = h[i/8*8+7-i%8]
	}
	return r
}
