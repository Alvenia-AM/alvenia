// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/pierrec/lz4/v4"
)

// The limits of a xorb (https://huggingface.co/docs/xet/xorb).
const (
	// MaxChunkSize is the largest uncompressed chunk.
	MaxChunkSize = 128 << 10
	// MaxXorbChunks is the most chunks a xorb holds.
	MaxXorbChunks = 8192
	// MaxXorbSize is the largest serialized xorb: the 64 MiB of chunk data a xorb should not exceed, stored
	// uncompressed, and the header of each chunk.
	MaxXorbSize = maxXorbData + MaxXorbChunks*chunkHeaderSize
)

const (
	maxXorbData     = 64 << 20
	chunkHeaderSize = 8
	// maxPayloadSize bounds the compressed data of a chunk, which the specification leaves open: at twice
	// MaxChunkSize, where xet-core refuses it (xet_core_structures/src/xorb_object/xorb_chunk_format.rs).
	maxPayloadSize = 2 * MaxChunkSize
	lz4Magic       = 0x184D2204
)

// Scheme is how a chunk of a xorb is compressed.
type Scheme byte

// The compression schemes of the specification.
const (
	// SchemeNone stores a chunk as is.
	SchemeNone Scheme = 0
	// SchemeLZ4 stores a chunk as an LZ4 frame.
	SchemeLZ4 Scheme = 1
	// SchemeByteGrouping4LZ4 groups the bytes of a chunk by their position modulo 4, then stores them as an LZ4
	// frame: it suits arrays of numbers.
	SchemeByteGrouping4LZ4 Scheme = 2
)

// XorbChunk is a chunk of a serialized xorb.
type XorbChunk struct {
	Hash Hash
	// Offset and Length locate the serialized chunk, header and payload, in the xorb.
	Offset, Length uint32
	// Size is the length of the uncompressed chunk.
	Size uint32
}

var errLZ4 = fmt.Errorf("%w: invalid LZ4 frame", ErrMalformed)

// chunkHeader is the 8-byte header of a serialized chunk: version 0, payload length on 3 bytes, scheme, then
// uncompressed length on 3 bytes, little-endian.
type chunkHeader struct {
	scheme        Scheme
	payload, size uint32
}

// ReadXorb parses a whole serialized xorb as a client uploads it, decompresses and hashes each chunk, and returns
// its chunks and the xorb hash they make, for the caller to compare with the hash it was told. A xorb ends with
// its last chunk: the specification forbids any trailing byte.
func ReadXorb(
	data []byte,
) ([]XorbChunk, Hash, error) {
	if len(data) == 0 || len(data) > MaxXorbSize {
		return nil, Hash{}, fmt.Errorf("%w: a xorb is 1 to %d bytes long", ErrMalformed, MaxXorbSize)
	}
	var d decoder
	var chunks []XorbChunk
	var offset uint32
	for int(offset) < len(data) {
		if len(chunks) == MaxXorbChunks {
			return nil, Hash{}, fmt.Errorf("%w: a xorb holds at most %d chunks", ErrMalformed, MaxXorbChunks)
		}
		h, err := parseChunkHeader(data[offset:])
		if err != nil {
			return nil, Hash{}, fmt.Errorf("chunk %d: %w", len(chunks), err)
		}
		end := offset + chunkHeaderSize + h.payload
		if int(end) > len(data) {
			return nil, Hash{}, fmt.Errorf("%w: chunk %d is truncated", ErrMalformed, len(chunks))
		}
		raw, err := d.decode(h, data[offset+chunkHeaderSize:end])
		if err != nil {
			return nil, Hash{}, fmt.Errorf("chunk %d: %w", len(chunks), err)
		}
		chunks = append(chunks, XorbChunk{Hash: ChunkHash(raw), Offset: offset, Length: end - offset, Size: h.size})
		offset = end
	}
	tree := make([]Chunk, len(chunks))
	for i, c := range chunks {
		tree[i] = Chunk{Hash: c.Hash, Size: uint64(c.Size)}
	}
	return chunks, XorbHash(tree), nil
}

// DecodeChunks decodes n consecutive serialized chunks read from r, which starts at the header of the first, and
// writes their uncompressed data to w, holding one chunk at a time: a server serves a range of a stored xorb so.
func DecodeChunks(
	r io.Reader,
	w io.Writer,
	n int,
) error {
	var d decoder
	var header [chunkHeaderSize]byte
	var payload []byte
	for i := range n {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return readError(i, err)
		}
		h, err := parseChunkHeader(header[:])
		if err != nil {
			return fmt.Errorf("chunk %d: %w", i, err)
		}
		payload = resize(payload, h.payload)
		if _, err := io.ReadFull(r, payload); err != nil {
			return readError(i, err)
		}
		raw, err := d.decode(h, payload)
		if err != nil {
			return fmt.Errorf("chunk %d: %w", i, err)
		}
		if _, err := w.Write(raw); err != nil {
			return fmt.Errorf("write chunk %d: %w", i, err)
		}
	}
	return nil
}

// WriteXorb serializes chunks into a xorb, each compressed with scheme unless that does not make it smaller, in
// which case it is stored as is, as the specification asks. It reads the xorb back before writing it to w, so it
// returns the hash and the chunks a reader finds, and refuses what ReadXorb refuses.
func WriteXorb(
	w io.Writer,
	chunks [][]byte,
	scheme Scheme,
) (Hash, []XorbChunk, error) {
	if scheme > SchemeByteGrouping4LZ4 {
		return Hash{}, nil, fmt.Errorf("%w: compression scheme %d", ErrMalformed, scheme)
	}
	var xorb []byte
	total := 0
	for i, c := range chunks {
		total += len(c)
		if len(c) > MaxChunkSize || total > maxXorbData {
			return Hash{}, nil, fmt.Errorf("%w: chunk %d: a chunk holds at most %d bytes, a xorb %d", ErrMalformed, i, MaxChunkSize, maxXorbData)
		}
		payload, used, err := compress(c, scheme)
		if err != nil {
			return Hash{}, nil, fmt.Errorf("compress chunk %d: %w", i, err)
		}
		xorb = append(appendChunkHeader(xorb, used, len(payload), len(c)), payload...)
	}
	written, hash, err := ReadXorb(xorb)
	if err != nil {
		return Hash{}, nil, fmt.Errorf("xorb to write: %w", err)
	}
	if _, err := w.Write(xorb); err != nil {
		return Hash{}, nil, fmt.Errorf("write xorb %s: %w", hash, err)
	}
	return hash, written, nil
}

func parseChunkHeader(
	b []byte,
) (chunkHeader, error) {
	if len(b) < chunkHeaderSize {
		return chunkHeader{}, fmt.Errorf("%w: truncated chunk header", ErrMalformed)
	}
	h := chunkHeader{scheme: Scheme(b[4]), payload: uint24(b[1:4]), size: uint24(b[5:8])}
	switch {
	case b[0] != 0:
		return h, fmt.Errorf("%w: chunk header version %d", ErrMalformed, b[0])
	case h.scheme > SchemeByteGrouping4LZ4:
		return h, fmt.Errorf("%w: compression scheme %d", ErrMalformed, h.scheme)
	case h.size > MaxChunkSize:
		return h, fmt.Errorf("%w: chunk of %d bytes, above %d", ErrMalformed, h.size, MaxChunkSize)
	case h.payload > maxPayloadSize:
		return h, fmt.Errorf("%w: chunk payload of %d bytes, above %d", ErrMalformed, h.payload, maxPayloadSize)
	case h.scheme == SchemeNone && h.payload != h.size:
		return h, fmt.Errorf("%w: uncompressed chunk of %d bytes in %d", ErrMalformed, h.size, h.payload)
	}
	return h, nil
}

// appendChunkHeader appends the header of a chunk of size bytes, stored in payload bytes with scheme, both
// lengths below 2^24.
func appendChunkHeader(
	b []byte,
	scheme Scheme,
	payload int,
	size int,
) []byte {
	b = append(b, 0, byte(payload&0xff), byte(payload>>8&0xff), byte(payload>>16&0xff), byte(scheme))
	return append(b, byte(size&0xff), byte(size>>8&0xff), byte(size>>16&0xff))
}

func uint24(
	b []byte,
) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}

// decoder decompresses chunks into buffers it reuses, so a xorb takes two chunks of memory whatever its length.
type decoder struct {
	out, grouped []byte
}

// decode returns the uncompressed data of the chunk whose header is h, valid until the next call.
func (d *decoder) decode(
	h chunkHeader,
	payload []byte,
) ([]byte, error) {
	switch h.scheme {
	case SchemeNone:
		return payload, nil
	case SchemeLZ4:
		d.out = resize(d.out, h.size)
		if err := lz4Decode(payload, d.out); err != nil {
			return nil, err
		}
	default:
		d.grouped = resize(d.grouped, h.size)
		if err := lz4Decode(payload, d.grouped); err != nil {
			return nil, err
		}
		d.out = resize(d.out, h.size)
		bg4Regroup(d.out, d.grouped)
	}
	return d.out, nil
}

// lz4Decode decodes src, one whole LZ4 frame (https://github.com/lz4/lz4/blob/dev/doc/lz4_Frame_format.md), into
// out, which it must fill exactly. It writes nothing past out whatever the frame claims, and leaves the
// checksums unchecked: the chunk hash covers the data.
func lz4Decode(
	src []byte,
	out []byte,
) error {
	const (
		versionMask, version01 = 0xC0, 0x40
		dictionaryID           = 0x01
		contentChecksum        = 0x04
		contentSize            = 0x08
		blockChecksum          = 0x10
		uncompressedBlock      = 1 << 31
	)
	if len(src) < 7 || binary.LittleEndian.Uint32(src) != lz4Magic {
		return errLZ4
	}
	flags := src[4]
	if flags&versionMask != version01 || flags&dictionaryID != 0 {
		return errLZ4
	}
	p := 7 // magic, flags, block descriptor, header checksum
	if flags&contentSize != 0 {
		p += 8
	}
	n := 0
	for {
		if len(src)-p < 4 {
			return errLZ4
		}
		size := binary.LittleEndian.Uint32(src[p:])
		p += 4
		if size == 0 {
			break
		}
		length := int(size &^ uncompressedBlock)
		if length > len(src)-p {
			return errLZ4
		}
		block := src[p : p+length]
		p += length
		if size&uncompressedBlock != 0 {
			if length > len(out)-n {
				return errLZ4
			}
			n += copy(out[n:], block)
		} else {
			// The output so far is the dictionary of a block that depends on the previous ones.
			m, err := lz4.UncompressBlockWithDict(block, out[n:], out[:n])
			if err != nil {
				return errLZ4
			}
			n += m
		}
		if flags&blockChecksum != 0 {
			p += 4
		}
	}
	if flags&contentChecksum != 0 {
		p += 4
	}
	if p != len(src) || n != len(out) {
		return errLZ4
	}
	return nil
}

// compress compresses a chunk with scheme, or gives it back with SchemeNone when that is not smaller.
func compress(
	data []byte,
	scheme Scheme,
) ([]byte, Scheme, error) {
	if scheme == SchemeNone {
		return data, SchemeNone, nil
	}
	src := data
	if scheme == SchemeByteGrouping4LZ4 {
		src = make([]byte, len(data))
		bg4Split(src, data)
	}
	var buf bytes.Buffer
	zw := lz4.NewWriter(&buf)
	// Blocks of 64 KiB rather than 4 MiB, a chunk being 128 KiB at most, and no checksum: the chunk hash covers it.
	if err := zw.Apply(lz4.BlockSizeOption(lz4.Block64Kb), lz4.ChecksumOption(false)); err != nil {
		return nil, 0, err
	}
	if _, err := zw.Write(src); err != nil {
		return nil, 0, err
	}
	if err := zw.Close(); err != nil {
		return nil, 0, err
	}
	if buf.Len() >= len(data) {
		return data, SchemeNone, nil
	}
	return buf.Bytes(), scheme, nil
}

// bg4Split puts the bytes of data at positions 0, 4, 8..., then 1, 5, 9..., then 2..., then 3... into grouped.
func bg4Split(
	grouped []byte,
	data []byte,
) {
	i := 0
	for g := range 4 {
		for j := g; j < len(data); j += 4 {
			grouped[i] = data[j]
			i++
		}
	}
}

// bg4Regroup undoes bg4Split.
func bg4Regroup(
	data []byte,
	grouped []byte,
) {
	i := 0
	for g := range 4 {
		for j := g; j < len(data); j += 4 {
			data[j] = grouped[i]
			i++
		}
	}
}

func resize(
	b []byte,
	n uint32,
) []byte {
	if cap(b) < int(n) {
		return make([]byte, n)
	}
	return b[:n]
}

func readError(
	chunk int,
	err error,
) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: chunk %d is truncated", ErrMalformed, chunk)
	}
	return fmt.Errorf("read chunk %d: %w", chunk, err)
}
