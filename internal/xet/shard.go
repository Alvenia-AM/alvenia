// SPDX-License-Identifier: EUPL-1.2

package xet

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"time"
)

// The layout of a shard (https://huggingface.co/docs/xet/shard): a header, file info entries, CAS info entries,
// then a footer that an uploaded shard leaves out.
const (
	shardHeaderSize      = 48
	shardEntrySize       = 48
	shardFooterSize      = 200
	shardHeaderVersion   = 2
	shardFooterVersion   = 1
	fileWithVerification = 1 << 31
	fileWithMetadata     = 1 << 30
)

// shardTag starts every shard. The specification names it without giving it: this is xet-core's
// (xet_core_structures/src/metadata_shard/shard_format.rs).
var shardTag = [32]byte{'H', 'F', 'R', 'e', 'p', 'o', 'M', 'e', 't', 'a', 'D', 'a', 't', 'a', 0, 85, 105, 103, 69, 106, 123, 129, 87, 131, 165, 189, 217, 92, 205, 209, 74, 169}

// bookend is the hash of the entry that closes the file info section, then the CAS info section.
var bookend = Hash(bytes.Repeat([]byte{0xff}, len(Hash{})))

// Shard is a shard: the files it describes, the xorbs it lists, and what its footer tells a client.
type Shard struct {
	Files []FileInfo
	Xorbs []XorbInfo
	// Key is the key the chunk hashes of Xorbs are keyed with (see HMAC), zero when they are given as they are.
	Key Hash
	// Created is when the shard was made, and Expiry when a client stops deduplicating against it.
	Created, Expiry time.Time
}

// FileInfo is a file: its hash and the terms whose data, end to end, is the file.
type FileInfo struct {
	Hash  Hash
	Terms []Term
	// Verification holds the verification hash of each term, or nothing.
	Verification []Hash
	// SHA256 is the SHA-256 digest of the file, when the shard gives it. A shard stores it as a Hash whose
	// string is the digest in hexadecimal, as xet-core writes it (xet_data/src/processing/sha256.rs).
	SHA256 *[32]byte
}

// Term is the chunks [Start, End) of a xorb, Size bytes long uncompressed.
type Term struct {
	Xorb       Hash
	Start, End uint32
	Size       uint32
}

// XorbInfo is a xorb as a shard lists it.
type XorbInfo struct {
	Hash   Hash
	Chunks []XorbChunkInfo
	// Size is the length of the serialized xorb, as the uploader gives it.
	Size uint32
}

// XorbChunkInfo is a chunk of a xorb: its hash, where it starts in the uncompressed xorb, and its length.
type XorbChunkInfo struct {
	Hash   Hash
	Offset uint32
	Size   uint32
}

// ReadShard parses a shard, with its footer or without it as a client uploads it. It checks the structure, not
// what the shard says of xorbs and files: that the xorbs exist and hold those chunks is the caller's to check.
func ReadShard(
	data []byte,
) (Shard, error) {
	if len(data) < shardHeaderSize {
		return Shard{}, fmt.Errorf("%w: a shard of %d bytes, shorter than its header", ErrMalformed, len(data))
	}
	if !bytes.Equal(data[:32], shardTag[:]) {
		return Shard{}, fmt.Errorf("%w: no shard tag", ErrMalformed)
	}
	if v := binary.LittleEndian.Uint64(data[32:]); v != shardHeaderVersion {
		return Shard{}, fmt.Errorf("%w: a shard of version %d, not %d", ErrMalformed, v, shardHeaderVersion)
	}
	r := shardReader{data: data, offset: shardHeaderSize}
	footer := binary.LittleEndian.Uint64(data[40:])
	switch {
	case footer == shardFooterSize && len(data) >= shardHeaderSize+shardFooterSize:
		r.data = data[:len(data)-shardFooterSize]
	case footer != 0:
		return Shard{}, fmt.Errorf("%w: a shard footer is %d bytes long", ErrMalformed, shardFooterSize)
	}
	var s Shard
	var err error
	if s.Files, err = r.files(); err != nil {
		return Shard{}, err
	}
	casOffset := r.offset
	if s.Xorbs, err = r.xorbs(); err != nil {
		return Shard{}, err
	}
	if footer == 0 {
		if r.offset != len(data) {
			return Shard{}, fmt.Errorf("%w: bytes after the CAS info section of a shard without footer", ErrMalformed)
		}
		return s, nil
	}
	if err = s.readFooter(data[len(r.data):], casOffset, len(r.data)); err != nil {
		return Shard{}, err
	}
	return s, nil
}

// WriteShard writes s with its footer, as a shard that answers a global deduplication query, or as a fixture.
// It refuses what ReadShard refuses, with ErrMalformed.
func WriteShard(
	w io.Writer,
	s Shard,
) error {
	// Its entries, two bookends counted, between the header and the footer.
	entries := 2
	for _, f := range s.Files {
		entries += 1 + len(f.Terms) + len(f.Verification)
		if f.SHA256 != nil {
			entries++
		}
	}
	for _, x := range s.Xorbs {
		entries += 1 + len(x.Chunks)
	}
	b := make([]byte, 0, shardHeaderSize+entries*shardEntrySize+shardFooterSize)
	b = binary.LittleEndian.AppendUint64(append(b, shardTag[:]...), shardHeaderVersion)
	b = binary.LittleEndian.AppendUint64(b, shardFooterSize)
	var materialized, stored, storedOnDisk uint64
	for _, f := range s.Files {
		terms := len(f.Terms)
		if int64(terms) > math.MaxUint32 {
			return fmt.Errorf("%w: file %s: %d terms, above %d", ErrMalformed, f.Hash, terms, uint32(math.MaxUint32))
		}
		if len(f.Verification) != 0 && len(f.Verification) != terms {
			return fmt.Errorf("%w: file %s: %d verification hashes for %d terms", ErrMalformed, f.Hash, len(f.Verification), terms)
		}
		var flags uint32
		if len(f.Verification) != 0 {
			flags |= fileWithVerification
		}
		if f.SHA256 != nil {
			flags |= fileWithMetadata
		}
		b = appendEntry(b, f.Hash, flags, uint32(terms), 0, 0)
		for _, t := range f.Terms {
			b = appendEntry(b, t.Xorb, 0, t.Size, t.Start, t.End)
			materialized += uint64(t.Size)
		}
		for _, v := range f.Verification {
			b = appendEntry(b, v, 0, 0, 0, 0)
		}
		if f.SHA256 != nil {
			b = appendEntry(b, Hash(*f.SHA256).wordSwapped(), 0, 0, 0, 0)
		}
	}
	b = appendEntry(b, bookend, 0, 0, 0, 0)
	casOffset := uint64(len(b))
	for _, x := range s.Xorbs {
		n := len(x.Chunks)
		if n > MaxXorbChunks {
			return fmt.Errorf("%w: xorb %s: %d chunks, above %d", ErrMalformed, x.Hash, n, MaxXorbChunks)
		}
		var inCAS uint32
		for _, c := range x.Chunks {
			inCAS += c.Size
		}
		b = appendEntry(b, x.Hash, 0, uint32(n), inCAS, x.Size)
		for _, c := range x.Chunks {
			b = appendEntry(b, c.Hash, c.Offset, c.Size, 0, 0)
		}
		stored += uint64(inCAS)
		storedOnDisk += uint64(x.Size)
	}
	b = appendEntry(b, bookend, 0, 0, 0, 0)
	// No lookup table: each one starts at the footer and holds nothing.
	footerOffset := uint64(len(b))
	for _, v := range []uint64{shardFooterVersion, shardHeaderSize, casOffset, footerOffset, 0, footerOffset, 0, footerOffset, 0} {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	b = append(b, s.Key[:]...)
	b = binary.LittleEndian.AppendUint64(b, unixSeconds(s.Created))
	b = binary.LittleEndian.AppendUint64(b, unixSeconds(s.Expiry))
	// 48 reserved bytes, then the byte counts and the footer's own offset.
	b = append(b, make([]byte, 48)...)
	for _, v := range []uint64{storedOnDisk, materialized, stored, footerOffset} {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	if _, err := ReadShard(b); err != nil {
		return fmt.Errorf("shard to write: %w", err)
	}
	_, err := w.Write(b)
	return err
}

// shardReader reads the 48-byte entries of a shard's sections, the footer left out.
type shardReader struct {
	data   []byte
	offset int
}

// next returns the next n entries, refusing a count the input cannot hold before anything is allocated for it.
func (r *shardReader) next(
	n int,
) ([]byte, error) {
	if n > (len(r.data)-r.offset)/shardEntrySize {
		return nil, fmt.Errorf("%w: truncated shard", ErrMalformed)
	}
	b := r.data[r.offset : r.offset+n*shardEntrySize]
	r.offset += n * shardEntrySize
	return b, nil
}

// files reads the file info section, through its bookend.
func (r *shardReader) files() ([]FileInfo, error) {
	var files []FileInfo
	verified := 0
	for {
		header, err := r.next(1)
		if err != nil {
			return nil, err
		}
		f := FileInfo{Hash: Hash(header[:32])}
		if f.Hash == bookend {
			break
		}
		flags := binary.LittleEndian.Uint32(header[32:])
		n := int(binary.LittleEndian.Uint32(header[36:]))
		if n == 0 {
			return nil, fmt.Errorf("%w: file %s has no term", ErrMalformed, f.Hash)
		}
		terms, err := r.next(n)
		if err != nil {
			return nil, err
		}
		f.Terms = make([]Term, n)
		for i := range f.Terms {
			e := terms[i*shardEntrySize:]
			t := Term{Xorb: Hash(e[:32]), Size: binary.LittleEndian.Uint32(e[36:]), Start: binary.LittleEndian.Uint32(e[40:]), End: binary.LittleEndian.Uint32(e[44:])}
			if t.Start >= t.End || t.End > MaxXorbChunks {
				return nil, fmt.Errorf("%w: file %s has a term of chunks [%d, %d)", ErrMalformed, f.Hash, t.Start, t.End)
			}
			f.Terms[i] = t
		}
		if flags&fileWithVerification != 0 {
			entries, err := r.next(n)
			if err != nil {
				return nil, err
			}
			f.Verification = make([]Hash, n)
			for i := range f.Verification {
				f.Verification[i] = Hash(entries[i*shardEntrySize:][:32])
			}
			verified++
		}
		if flags&fileWithMetadata != 0 {
			entry, err := r.next(1)
			if err != nil {
				return nil, err
			}
			sha := [32]byte(Hash(entry[:32]).wordSwapped())
			f.SHA256 = &sha
		}
		files = append(files, f)
	}
	if verified != 0 && verified != len(files) {
		return nil, fmt.Errorf("%w: %d files of %d have verification hashes, all or none must", ErrMalformed, verified, len(files))
	}
	return files, nil
}

// xorbs reads the CAS info section, through its bookend.
func (r *shardReader) xorbs() ([]XorbInfo, error) {
	var xorbs []XorbInfo
	for {
		header, err := r.next(1)
		if err != nil {
			return nil, err
		}
		x := XorbInfo{Hash: Hash(header[:32]), Size: binary.LittleEndian.Uint32(header[44:])}
		if x.Hash == bookend {
			return xorbs, nil
		}
		n := int(binary.LittleEndian.Uint32(header[36:]))
		if n > MaxXorbChunks {
			return nil, fmt.Errorf("%w: xorb %s of %d chunks, above %d", ErrMalformed, x.Hash, n, MaxXorbChunks)
		}
		entries, err := r.next(n)
		if err != nil {
			return nil, err
		}
		x.Chunks = make([]XorbChunkInfo, n)
		var total uint64
		for i := range x.Chunks {
			e := entries[i*shardEntrySize:]
			c := XorbChunkInfo{Hash: Hash(e[:32]), Offset: binary.LittleEndian.Uint32(e[32:]), Size: binary.LittleEndian.Uint32(e[36:])}
			// An offset counts the uncompressed bytes of the chunks before, as the specification requires.
			if uint64(c.Offset) != total {
				return nil, fmt.Errorf("%w: xorb %s: chunk %d starts at %d, not %d", ErrMalformed, x.Hash, i, c.Offset, total)
			}
			total += uint64(c.Size)
			x.Chunks[i] = c
		}
		if inCAS := binary.LittleEndian.Uint32(header[40:]); uint64(inCAS) != total {
			return nil, fmt.Errorf("%w: xorb %s: %d bytes of chunks, not %d", ErrMalformed, x.Hash, total, inCAS)
		}
		xorbs = append(xorbs, x)
	}
}

// readFooter checks that the footer f places the sections where they are, and takes what it tells a client.
// Lookup tables, between the CAS info section and the footer, and byte counts are left unread.
func (s *Shard) readFooter(
	f []byte,
	casOffset int,
	footerOffset int,
) error {
	// Word i of the footer: 0 its version, 1 and 2 the offsets of the sections, 13 and 14 the times, 24 its offset.
	field := func(i int) uint64 {
		return binary.LittleEndian.Uint64(f[8*i:])
	}
	at := func(i int, offset int) bool {
		v := field(i)
		return v <= math.MaxInt && int(v) == offset
	}
	if field(0) != shardFooterVersion || !at(1, shardHeaderSize) || !at(2, casOffset) || !at(24, footerOffset) {
		return fmt.Errorf("%w: the shard footer is not of version %d or misplaces the sections", ErrMalformed, shardFooterVersion)
	}
	var err error
	s.Key = Hash(f[72:104])
	if s.Created, err = unixTime(field(13)); err != nil {
		return err
	}
	s.Expiry, err = unixTime(field(14))
	return err
}

// appendEntry appends a 48-byte entry: a hash and four 32-bit words.
func appendEntry(
	b []byte,
	h Hash,
	words ...uint32,
) []byte {
	b = append(b, h[:]...)
	for _, w := range words {
		b = binary.LittleEndian.AppendUint32(b, w)
	}
	return b
}

// unixTime reads seconds since the epoch, 0 standing for no time.
func unixTime(
	seconds uint64,
) (time.Time, error) {
	switch {
	case seconds == 0:
		return time.Time{}, nil
	case seconds > math.MaxInt64:
		return time.Time{}, fmt.Errorf("%w: shard time out of range", ErrMalformed)
	}
	return time.Unix(int64(seconds), 0).UTC(), nil
}

// unixSeconds writes t as seconds since the epoch, the zero time, as every time before the epoch, as 0.
func unixSeconds(
	t time.Time,
) uint64 {
	if s := t.Unix(); s > 0 {
		return uint64(s)
	}
	return 0
}
