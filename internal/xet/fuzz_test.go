// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// FuzzReadXorb checks that a xorb is refused as malformed, or that its chunks tile it and DecodeChunks gives back
// the data they hash.
func FuzzReadXorb(f *testing.F) {
	f.Add(readTestdata(f, hubXorbRange))
	for _, scheme := range []Scheme{SchemeNone, SchemeLZ4, SchemeByteGrouping4LZ4} {
		var buf bytes.Buffer
		if _, _, err := WriteXorb(&buf, [][]byte{numbers(301), []byte("abc")}, scheme); err != nil {
			f.Fatal(err)
		}
		f.Add(buf.Bytes())
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		chunks, _, err := ReadXorb(data)
		if err != nil {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("ReadXorb error %v does not wrap ErrMalformed", err)
			}
			return
		}
		var out bytes.Buffer
		if err := DecodeChunks(bytes.NewReader(data), &out, len(chunks)); err != nil {
			t.Fatalf("DecodeChunks of an accepted xorb: %v", err)
		}
		var end, pos int
		for i, c := range chunks {
			size := int(c.Size)
			if int(c.Offset) != end {
				t.Fatalf("chunk %d = %+v starts at %d, want %d", i, c, c.Offset, end)
			}
			if pos+size > out.Len() {
				t.Fatalf("chunk %d = %+v ends past the %d bytes decoded", i, c, out.Len())
			}
			if ChunkHash(out.Bytes()[pos:pos+size]) != c.Hash {
				t.Fatalf("chunk %d = %+v does not decode to its hash", i, c)
			}
			end += int(c.Length)
			pos += size
		}
		if end != len(data) || pos != out.Len() {
			t.Fatalf("the chunks cover %d of %d bytes and decode to %d of %d", end, len(data), pos, out.Len())
		}
	})
}

// FuzzReadShard checks that a shard is refused as malformed, or written back into the same shard.
func FuzzReadShard(f *testing.F) {
	for _, name := range []string{referenceUploadShard, referenceShard, referenceDedupeShard} {
		f.Add(readTestdata(f, name))
	}
	var small bytes.Buffer
	sha := [32]byte{1}
	if err := WriteShard(&small, Shard{
		Files: []FileInfo{{Hash: Hash{1}, Terms: []Term{{Xorb: Hash{2}, End: 1, Size: 3}}, Verification: []Hash{{4}}, SHA256: &sha}},
		Xorbs: []XorbInfo{{Hash: Hash{2}, Chunks: []XorbChunkInfo{{Hash: Hash{5}, Size: 3}}, Size: 11}},
	}); err != nil {
		f.Fatal(err)
	}
	f.Add(small.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := ReadShard(data)
		if err != nil {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("ReadShard error %v does not wrap ErrMalformed", err)
			}
			return
		}
		var buf bytes.Buffer
		if err := WriteShard(&buf, s); err != nil {
			t.Fatalf("WriteShard of an accepted shard: %v", err)
		}
		if again, err := ReadShard(buf.Bytes()); err != nil || !reflect.DeepEqual(again, s) {
			t.Fatalf("the shard written back reads as %+v, %v, want %+v", again, err, s)
		}
	})
}
