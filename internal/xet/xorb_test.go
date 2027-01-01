// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"testing"
)

// hubXorbRange is chunks 657 to 659 of xorb eb1fc521... of openai-community/gpt2's model.safetensors, as the Hub
// serves them: one compressed with LZ4, one with byte grouping and LZ4, one stored as is.
const hubXorbRange = "gpt2-model.safetensors.eb1fc521.chunks-657-659.xorb"

// numbers is n bytes of slowly growing 32-bit words, which both LZ4 schemes compress.
func numbers(
	n int,
) []byte {
	b := make([]byte, n+4)
	for i := 0; i < n; i += 4 {
		binary.LittleEndian.PutUint32(b[i:], uint32(i/64))
	}
	return b[:n]
}

func TestTheChunksOfAHubXorbDecodeWhateverTheirScheme(t *testing.T) {
	data := readTestdata(t, hubXorbRange)
	chunks, hash, err := ReadXorb(data)
	if err != nil {
		t.Fatal(err)
	}
	// Three chunks of a xorb the Hub serves, of the three schemes.
	want := []struct {
		hash   string
		size   uint32
		scheme Scheme
	}{
		{"8059a8884a0d9106fe6df01aa747c7b4b5ab9b604978e3871f57228d2f52dc98", 131072, SchemeLZ4},
		{"b99c46617d5d467ffe682017faaa2d6f9952884c2b4c88906792078715dbac00", 99855, SchemeByteGrouping4LZ4},
		{"8dda50fb5d7cc66270b041d2c81016aa0ba8512146661839d556ef46e1953e8d", 13432, SchemeNone},
	}
	if len(chunks) != len(want) {
		t.Fatalf("%d chunks, want %d", len(chunks), len(want))
	}
	var tree []Chunk
	var offset uint32
	for i, c := range chunks {
		if c.Offset != offset {
			t.Fatalf("chunk %d at %d, want %d", i, c.Offset, offset)
		}
		// Its header within the xorb, to read its scheme.
		if int(c.Offset)+chunkHeaderSize > len(data) {
			t.Fatalf("chunk %d at %d: its header ends past the %d bytes of the xorb", i, c.Offset, len(data))
		}
		if scheme := Scheme(data[c.Offset+4]); scheme != want[i].scheme {
			t.Errorf("chunk %d of scheme %d, want %d", i, scheme, want[i].scheme)
		}
		if c.Hash.String() != want[i].hash || c.Size != want[i].size {
			t.Errorf("chunk %d = %s of %d bytes, want %s of %d bytes", i, c.Hash, c.Size, want[i].hash, want[i].size)
		}
		offset += c.Length
		tree = append(tree, Chunk{Hash: mustParseHash(t, want[i].hash), Size: uint64(want[i].size)})
	}
	if int(offset) != len(data) {
		t.Errorf("the chunks end at %d, the xorb at %d", offset, len(data))
	}
	if hash != XorbHash(tree) {
		t.Errorf("xorb hash %s, want %s", hash, XorbHash(tree))
	}
}

func TestAXorbIsReadBackWithTheHashItWasWrittenWith(t *testing.T) {
	chunks := [][]byte{numbers(100_003), numbers(MaxChunkSize), []byte("7 bytes")}
	var tree []Chunk
	for _, c := range chunks {
		tree = append(tree, Chunk{Hash: ChunkHash(c), Size: uint64(len(c))})
	}
	for _, scheme := range []Scheme{SchemeNone, SchemeLZ4, SchemeByteGrouping4LZ4} {
		var buf bytes.Buffer
		hash, written, err := WriteXorb(&buf, chunks, scheme)
		if err != nil {
			t.Fatalf("scheme %d: %v", scheme, err)
		}
		read, readHash, err := ReadXorb(buf.Bytes())
		if err != nil || readHash != XorbHash(tree) || hash != readHash || !slices.Equal(read, written) {
			t.Errorf("scheme %d: read %+v, %s, %v, written %+v, %s, want the hash %s of the chunks", scheme, read, readHash, err, written, hash, XorbHash(tree))
		}
		// 7 bytes make a larger LZ4 frame, so they are stored as they are.
		for i, want := range []Scheme{scheme, scheme, SchemeNone} {
			if got := Scheme(buf.Bytes()[written[i].Offset+4]); got != want {
				t.Errorf("scheme %d: chunk %d stored with scheme %d, want %d", scheme, i, got, want)
			}
		}
		var out bytes.Buffer
		if err := DecodeChunks(bytes.NewReader(buf.Bytes()), &out, len(chunks)); err != nil || !bytes.Equal(out.Bytes(), bytes.Join(chunks, nil)) {
			t.Errorf("scheme %d: DecodeChunks = %d bytes, %v, want the chunks back", scheme, out.Len(), err)
		}
	}
}

func TestDecodeChunksServesARangeOfChunksOfAStoredXorb(t *testing.T) {
	var chunks [][]byte
	for i := range 5 {
		chunks = append(chunks, numbers(1000*(i+1)))
	}
	var buf bytes.Buffer
	_, written, err := WriteXorb(&buf, chunks, SchemeByteGrouping4LZ4)
	if err != nil {
		t.Fatal(err)
	}
	stored := buf.Bytes()
	var out bytes.Buffer
	if err := DecodeChunks(bytes.NewReader(stored[written[1].Offset:]), &out, 3); err != nil || !bytes.Equal(out.Bytes(), bytes.Join(chunks[1:4], nil)) {
		t.Errorf("chunks 1 to 3 = %d bytes, %v, want %d bytes", out.Len(), err, len(bytes.Join(chunks[1:4], nil)))
	}
	cut := stored[written[1].Offset : written[3].Offset+written[3].Length-1]
	if err := DecodeChunks(bytes.NewReader(cut), io.Discard, 3); !errors.Is(err, ErrMalformed) {
		t.Errorf("DecodeChunks of a range cut short = %v, want ErrMalformed", err)
	}
}

func TestMalformedXorbsAreRefused(t *testing.T) {
	var buf bytes.Buffer
	if _, _, err := WriteXorb(&buf, [][]byte{numbers(1000)}, SchemeLZ4); err != nil {
		t.Fatal(err)
	}
	lz4Chunk := buf.Bytes()
	edited := func(at int, value byte) []byte {
		b := bytes.Clone(lz4Chunk)
		b[at] = value
		return b
	}
	stored := func(payload, size int, data []byte) []byte {
		return append(appendChunkHeader(nil, SchemeNone, payload, size), data...)
	}
	var tooMany []byte
	for range MaxXorbChunks + 1 {
		tooMany = append(tooMany, stored(0, 0, nil)...)
	}
	for name, data := range map[string][]byte{
		"empty":                           nil,
		"above the size limit":            make([]byte, MaxXorbSize+1),
		"with more chunks than allowed":   tooMany,
		"with a truncated header":         lz4Chunk[:5],
		"with a truncated payload":        lz4Chunk[:len(lz4Chunk)-1],
		"with a trailing byte":            append(bytes.Clone(lz4Chunk), 0),
		"with a header of version 1":      edited(0, 1),
		"with an unknown scheme":          edited(4, 3),
		"longer than its frame":           edited(5, lz4Chunk[5]+1),
		"shorter than its frame":          edited(5, lz4Chunk[5]-1),
		"with an LZ4 dictionary":          edited(chunkHeaderSize+4, lz4Chunk[chunkHeaderSize+4]|1),
		"with a chunk above 128 KiB":      stored(MaxChunkSize+1, MaxChunkSize+1, make([]byte, MaxChunkSize+1)),
		"stored with two different sizes": stored(4, 5, make([]byte, 4)),
	} {
		if _, _, err := ReadXorb(data); !errors.Is(err, ErrMalformed) {
			t.Errorf("ReadXorb of a xorb %s = %v, want ErrMalformed", name, err)
		}
	}
	if _, _, err := ReadXorb(stored(4, 4, make([]byte, 4))); err != nil {
		t.Errorf("ReadXorb of a stored chunk = %v", err)
	}
}

func TestWriteXorbRefusesWhatReadXorbRefuses(t *testing.T) {
	chunk := make([]byte, MaxChunkSize)
	for name, chunks := range map[string][][]byte{
		"no chunk":                   nil,
		"a chunk above 128 KiB":      {make([]byte, MaxChunkSize+1)},
		"more chunks than allowed":   slices.Repeat([][]byte{nil}, MaxXorbChunks+1),
		"more than 64 MiB of chunks": slices.Repeat([][]byte{chunk}, maxXorbData/MaxChunkSize+1),
	} {
		if _, _, err := WriteXorb(io.Discard, chunks, SchemeLZ4); !errors.Is(err, ErrMalformed) {
			t.Errorf("WriteXorb of %s = %v, want ErrMalformed", name, err)
		}
	}
	if _, _, err := WriteXorb(io.Discard, [][]byte{chunk}, SchemeByteGrouping4LZ4+1); !errors.Is(err, ErrMalformed) {
		t.Errorf("WriteXorb with an unknown scheme = %v, want ErrMalformed", err)
	}
}
