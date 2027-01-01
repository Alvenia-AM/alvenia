// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"encoding/binary"
	"strconv"

	"lukechampine.com/blake3"
)

// The BLAKE3 keys of the hashes (https://huggingface.co/docs/xet/hashing).
var (
	dataKey         = [32]byte{102, 151, 245, 119, 91, 149, 80, 222, 49, 53, 203, 172, 165, 151, 24, 28, 157, 228, 33, 16, 155, 235, 43, 88, 180, 208, 176, 75, 147, 173, 242, 41}
	internalNodeKey = [32]byte{1, 126, 197, 199, 165, 71, 41, 150, 253, 148, 102, 102, 180, 138, 2, 230, 93, 221, 83, 111, 55, 199, 109, 210, 248, 99, 82, 230, 74, 83, 113, 63}
	verificationKey = [32]byte{127, 24, 87, 214, 206, 86, 237, 102, 18, 127, 249, 19, 231, 165, 195, 243, 164, 205, 38, 213, 181, 219, 73, 230, 65, 36, 152, 127, 40, 251, 148, 195}
	fileKey         [32]byte
)

// globalDedupModulus makes one chunk hash in 1024 eligible for global deduplication.
const globalDedupModulus = 1024

// Chunk is a chunk as the merkle tree of a xorb or a file sees it: its hash and its uncompressed size.
type Chunk struct {
	Hash Hash
	Size uint64
}

// ChunkHash is the hash of a chunk's uncompressed data.
func ChunkHash(
	data []byte,
) Hash {
	return keyedHash(dataKey[:], data)
}

// XorbHash is the root of the merkle tree of a xorb's chunks, in order; the zero hash when there is none.
func XorbHash(
	chunks []Chunk,
) Hash {
	return merkleRoot(chunks)
}

// FileHash is the root of the merkle tree of a file's chunks, hashed once more under a zero key; the zero hash
// for an empty file, as xet-core gives it.
func FileHash(
	chunks []Chunk,
) Hash {
	if len(chunks) == 0 {
		return Hash{}
	}
	root := merkleRoot(chunks)
	return keyedHash(fileKey[:], root[:])
}

// VerificationHash is the hash a shard gives each term of a file, from the hashes of the term's chunks, in order,
// to show that its uploader holds the data.
func VerificationHash(
	chunkHashes []Hash,
) Hash {
	buf := make([]byte, 0, len(chunkHashes)*len(Hash{}))
	for _, h := range chunkHashes {
		buf = append(buf, h[:]...)
	}
	return keyedHash(verificationKey[:], buf)
}

// HMAC is what the Xet specification calls HMAC: the BLAKE3 hash of h keyed by key, not RFC 2104. A shard
// answering a global deduplication query lists its chunk hashes so, under the key its footer carries.
func HMAC(
	h Hash,
	key Hash,
) Hash {
	return keyedHash(key[:], h[:])
}

// Eligible tells whether a chunk hash takes part in global deduplication: its last word is a multiple of 1024.
// The first chunk of every file is eligible too, which only the caller knows.
func Eligible(
	h Hash,
) bool {
	return lastWord(h)%globalDedupModulus == 0
}

func keyedHash(
	key []byte,
	data []byte,
) Hash {
	hasher := blake3.New(len(Hash{}), key)
	_, _ = hasher.Write(data)
	return Hash(hasher.Sum(nil))
}

func lastWord(
	h Hash,
) uint64 {
	return binary.LittleEndian.Uint64(h[24:])
}

// merkleRoot folds the nodes level by level into groups of at most 9, a group ending after its first node, from
// the third on, whose last word is a multiple of 4, until one node is left. The specification leaves the shape
// of the tree out; this is xet-core's (xet_core_structures/src/merklehash/aggregated_hashes.rs).
func merkleRoot(
	chunks []Chunk,
) Hash {
	if len(chunks) == 0 {
		return Hash{}
	}
	nodes := append([]Chunk(nil), chunks...)
	for len(nodes) > 1 {
		// In place: the node a group merges into is written at or behind the first node of the group.
		merged := nodes[:0]
		for i := 0; i < len(nodes); {
			n := groupSize(nodes[i:])
			merged = append(merged, mergeNodes(nodes[i:i+n]))
			i += n
		}
		nodes = merged
	}
	return nodes[0].Hash
}

// groupSize is the number of nodes, from the start of nodes, that merge into one node of the level above.
func groupSize(
	nodes []Chunk,
) int {
	const minGroup, maxGroup, meanBranching = 2, 9, 4
	end := min(maxGroup, len(nodes))
	for i := minGroup; i < end; i++ {
		if lastWord(nodes[i].Hash)%meanBranching == 0 {
			return i + 1
		}
	}
	return end
}

// mergeNodes hashes one line per node, "<hash> : <size>\n" with the hash as String writes it, into the node above.
func mergeNodes(
	nodes []Chunk,
) Chunk {
	var above Chunk
	// A line holds a hash's 64 digits, the separator, a size of at most 20 digits and the newline.
	buf := make([]byte, 0, len(nodes)*88)
	for _, n := range nodes {
		buf = n.Hash.appendString(buf)
		buf = append(buf, " : "...)
		buf = strconv.AppendUint(buf, n.Size, 10)
		buf = append(buf, '\n')
		above.Size += n.Size
	}
	above.Hash = keyedHash(internalNodeKey[:], buf)
	return above
}
