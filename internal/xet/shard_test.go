// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
)

// The reference shards: the one a client uploads for the reference file, the same with a footer, and the one
// that answers a global deduplication query for a chunk of the reference xorb.
const (
	referenceUploadShard = "Electric_Vehicle_Population_Data_20250917.csv.shard.verification-no-footer"
	referenceShard       = "Electric_Vehicle_Population_Data_20250917.csv.shard.verification"
	referenceDedupeShard = "Electric_Vehicle_Population_Data_20250917.csv.shard.dedupe"
	// referenceSHA256 is the SHA-256 of the reference file, the LFS object id the Hub serves as its X-Linked-ETag.
	referenceSHA256 = "f41255b252f776125f2b657136654e4d4d5d2ccf8ef4db0ec186bd1981b69734"
)

func readShard(
	t *testing.T,
	name string,
) Shard {
	t.Helper()
	s, err := ReadShard(readTestdata(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return s
}

// referenceXorbInfo is the reference xorb as a shard lists it.
func referenceXorbInfo(
	t *testing.T,
) XorbInfo {
	t.Helper()
	x := XorbInfo{Hash: mustParseHash(t, referenceXorbHash)}
	var offset uint32
	for _, c := range referenceChunkList(t) {
		x.Chunks = append(x.Chunks, XorbChunkInfo{Hash: c.Hash, Offset: offset, Size: u32(c.Size)})
		offset += u32(c.Size)
	}
	return x
}

// u32 is a chunk size of the reference files, which fits 32 bits.
func u32(
	n uint64,
) uint32 {
	if n > math.MaxUint32 {
		panic(fmt.Sprintf("a chunk of %d bytes", n))
	}
	return uint32(n)
}

func TestTheReferenceUploadShardDescribesTheReferenceFile(t *testing.T) {
	sha, err := hex.DecodeString(referenceSHA256)
	if err != nil {
		t.Fatal(err)
	}
	want := Shard{
		Files: []FileInfo{{
			Hash:         mustParseHash(t, referenceFileHash),
			Terms:        []Term{{Xorb: mustParseHash(t, referenceXorbHash), Start: 0, End: 796, Size: referenceFileSize}},
			Verification: []Hash{mustParseHash(t, referenceRangeHash)},
			SHA256:       (*[32]byte)(sha),
		}},
		Xorbs: []XorbInfo{referenceXorbInfo(t)},
	}
	if got := readShard(t, referenceUploadShard); !reflect.DeepEqual(got, want) {
		t.Errorf("ReadShard = %+v, want %+v", got, want)
	}
	withFooter := readShard(t, referenceShard)
	want.Expiry = time.Unix(1760478341, 0).UTC()
	if !reflect.DeepEqual(withFooter, want) {
		t.Errorf("ReadShard with its footer = %+v, want %+v", withFooter, want)
	}
}

func TestTheReferenceDedupeShardKeysTheChunkHashesOfItsXorb(t *testing.T) {
	s := readShard(t, referenceDedupeShard)
	// The key the README of the reference files gives.
	key := mustParseHash(t, "1234567812345678123456781234567812345678123456781234567812345678")
	if len(s.Files) != 0 || s.Key != key || s.Created.Unix() != 1758663941 || s.Expiry.Unix() != 1760478341 || len(s.Xorbs) != 1 {
		t.Fatalf("dedupe shard = %d files, key %s, created %s, expiry %s, %d xorbs", len(s.Files), s.Key, s.Created, s.Expiry, len(s.Xorbs))
	}
	want := referenceXorbInfo(t)
	for i := range want.Chunks {
		want.Chunks[i].Hash = HMAC(want.Chunks[i].Hash, key)
	}
	if !reflect.DeepEqual(s.Xorbs[0], want) {
		t.Error("the dedupe shard lists other chunks than the keyed chunks of the reference xorb")
	}
}

func TestWriteShardWritesTheReferenceShardsByteForByte(t *testing.T) {
	for _, name := range []string{referenceShard, referenceDedupeShard} {
		data := readTestdata(t, name)
		s, err := ReadShard(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var buf bytes.Buffer
		if err := WriteShard(&buf, s); err != nil || !bytes.Equal(buf.Bytes(), data) {
			t.Errorf("WriteShard of %s = %d bytes, %v, want the %d bytes read", name, buf.Len(), err, len(data))
		}
	}
}

func TestAShardIsReadBackAsItWasWritten(t *testing.T) {
	sha := [32]byte{1, 2, 3}
	s := Shard{
		Files: []FileInfo{
			{Hash: Hash{1}, Terms: []Term{{Xorb: Hash{2}, Start: 0, End: 2, Size: 30}, {Xorb: Hash{3}, Start: 5, End: 6, Size: 7}}, Verification: []Hash{{4}, {5}}, SHA256: &sha},
			{Hash: Hash{6}, Terms: []Term{{Xorb: Hash{2}, Start: 1, End: 2, Size: 20}}, Verification: []Hash{{7}}},
		},
		Xorbs:   []XorbInfo{{Hash: Hash{2}, Chunks: []XorbChunkInfo{{Hash: Hash{8}, Offset: 0, Size: 10}, {Hash: Hash{9}, Offset: 10, Size: 20}}, Size: 25}},
		Key:     Hash{10},
		Created: time.Unix(1_700_000_000, 0).UTC(),
		Expiry:  time.Unix(1_800_000_000, 0).UTC(),
	}
	var buf bytes.Buffer
	if err := WriteShard(&buf, s); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadShard(buf.Bytes()); err != nil || !reflect.DeepEqual(got, s) {
		t.Errorf("ReadShard = %+v, %v, want %+v", got, err, s)
	}
}

func TestWriteShardRefusesWhatReadShardRefuses(t *testing.T) {
	term := Term{Xorb: Hash{2}, Start: 0, End: 1, Size: 10}
	for name, s := range map[string]Shard{
		"a verification hash short": {Files: []FileInfo{{Hash: Hash{1}, Terms: []Term{term, term}, Verification: []Hash{{3}}}}},
		"verification for one file": {Files: []FileInfo{{Hash: Hash{1}, Terms: []Term{term}, Verification: []Hash{{3}}}, {Hash: Hash{4}, Terms: []Term{term}}}},
		"a compressed chunk offset": {Xorbs: []XorbInfo{{Hash: Hash{2}, Chunks: []XorbChunkInfo{{Hash: Hash{8}, Size: 10}, {Hash: Hash{9}, Offset: 4, Size: 20}}}}},
		"a file without term":       {Files: []FileInfo{{Hash: Hash{1}}}},
	} {
		if err := WriteShard(&bytes.Buffer{}, s); !errors.Is(err, ErrMalformed) {
			t.Errorf("WriteShard of a shard with %s = %v, want ErrMalformed", name, err)
		}
	}
}

func TestMalformedShardsAreRefused(t *testing.T) {
	upload := readTestdata(t, referenceUploadShard)
	withFooter := readTestdata(t, referenceShard)
	// The entries of the upload shard: its file, its term, its verification, its metadata and a bookend, then the
	// CAS header and the chunks of the xorb. The four 32-bit fields of an entry follow its hash, as appendEntry
	// writes them.
	const (
		fileHeader     = shardHeaderSize
		fileTerm       = fileHeader + shardEntrySize
		casHeader      = fileTerm + 4*shardEntrySize
		secondChunk    = casHeader + 2*shardEntrySize
		field1         = len(Hash{})
		field2         = field1 + 4
		field3         = field1 + 8
		field4         = field1 + 12
		fileTermCount  = fileHeader + field2
		termStart      = fileTerm + field3
		termEnd        = fileTerm + field4
		chunkOffset    = secondChunk + field1
		casChunkBytes  = casHeader + field3
		versionAt      = 32
		footerSizeAt   = 40
		footerCASAt    = 16
		footerItselfAt = 192
	)
	put32 := func(data []byte, at int, v uint32) []byte {
		b := bytes.Clone(data)
		binary.LittleEndian.PutUint32(b[at:], v)
		return b
	}
	footer := len(withFooter) - shardFooterSize
	for name, data := range map[string][]byte{
		"empty":                             nil,
		"with another tag":                  put32(upload, 0, 0),
		"of header version 3":               put32(upload, versionAt, 3),
		"with a footer of 100 bytes":        put32(upload, footerSizeAt, 100),
		"announcing a footer it has not":    put32(upload, footerSizeAt, shardFooterSize),
		"without its last bookend":          upload[:len(upload)-shardEntrySize],
		"with a trailing byte":              append(bytes.Clone(upload), 0),
		"with more terms than bytes":        put32(upload, fileTermCount, 1<<30),
		"with a file without term":          put32(upload, fileTermCount, 0),
		"with an empty term":                put32(upload, termStart, 796),
		"with a term past 8192 chunks":      put32(upload, termEnd, MaxXorbChunks+1),
		"with a compressed chunk offset":    put32(upload, chunkOffset, 1),
		"with a wrong total of chunk bytes": put32(upload, casChunkBytes, 1),
		"of footer version 2":               put32(withFooter, footer, 2),
		"whose footer misplaces the CAS":    put32(withFooter, footer+footerCASAt, shardHeaderSize),
		"whose footer misplaces itself":     put32(withFooter, footer+footerItselfAt, 0),
	} {
		if _, err := ReadShard(data); !errors.Is(err, ErrMalformed) {
			t.Errorf("ReadShard of a shard %s = %v, want ErrMalformed", name, err)
		}
	}
}

func TestAShardWithVerificationForSomeFilesOnlyIsRefused(t *testing.T) {
	file := func(verified bool) []byte {
		var flags uint32
		var b []byte
		if verified {
			flags = fileWithVerification
		}
		b = appendEntry(b, Hash{1}, flags, 1, 0, 0)
		b = appendEntry(b, Hash{2}, 0, 10, 0, 1)
		if verified {
			b = appendEntry(b, Hash{3}, 0, 0, 0, 0)
		}
		return b
	}
	shard := func(files ...[]byte) []byte {
		b := binary.LittleEndian.AppendUint64(append([]byte(nil), shardTag[:]...), shardHeaderVersion)
		b = binary.LittleEndian.AppendUint64(b, 0)
		b = append(b, bytes.Join(files, nil)...)
		b = appendEntry(b, bookend, 0, 0, 0, 0)
		return appendEntry(b, bookend, 0, 0, 0, 0)
	}
	if _, err := ReadShard(shard(file(true), file(true))); err != nil {
		t.Fatalf("ReadShard of two verified files = %v", err)
	}
	if _, err := ReadShard(shard(file(true), file(false))); !errors.Is(err, ErrMalformed) {
		t.Errorf("ReadShard of a verified and an unverified file = %v, want ErrMalformed", err)
	}
}
