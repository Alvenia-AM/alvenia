// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/xet"
)

// ErrMalformed refuses Xet data that breaks its format or does not hash to what its client announced.
var ErrMalformed = xet.ErrMalformed

// dedupValidity is how long a client may deduplicate against a shard of the deduplication query: as long as the
// purge spares a xorb no file reads any more.
const dedupValidity = 24 * time.Hour

// maxShard bounds a shard a client uploads: its files and xorbs, far above what one upload describes.
const maxShard = 64 << 20

func metaHash(
	h xet.Hash,
) meta.XetHash {
	return meta.XetHash(h.String())
}

// PutXorb stores a serialized xorb a client uploads under hash, in the blob store of repo, once its chunks
// decompress and hash to it; it reports whether it was new.
func (s *Service) PutXorb(
	ctx context.Context,
	repo meta.Repository,
	hash xet.Hash,
	r io.Reader,
) (bool, error) {
	held, err := s.db.Xorbs(ctx, repo.BlobStoreID, []meta.XetHash{metaHash(hash)})
	if err != nil {
		return false, err
	}
	data, err := io.ReadAll(io.LimitReader(r, xet.MaxXorbSize+1))
	if err != nil {
		return false, err
	}
	if len(data) > xet.MaxXorbSize {
		return false, fmt.Errorf("%w: a xorb of more than %d bytes", ErrMalformed, xet.MaxXorbSize)
	}
	chunks, got, err := xet.ReadXorb(data)
	if err != nil {
		return false, err
	}
	if got != hash {
		return false, fmt.Errorf("%w: the xorb hashes to %s, not %s", ErrMalformed, got, hash)
	}
	if _, ok := held[metaHash(hash)]; ok {
		return false, nil
	}
	return true, s.saveXorb(ctx, repo, data, chunks, hash)
}

// saveXorb stores data, a xorb already verified, with its chunks.
func (s *Service) saveXorb(
	ctx context.Context,
	repo meta.Repository,
	data []byte,
	chunks []xet.XorbChunk,
	hash xet.Hash,
) error {
	info, err := s.putBlob(ctx, repo, bytes.NewReader(data), "")
	if err != nil {
		return err
	}
	x := meta.Xorb{Hash: metaHash(hash), BlobDigest: info.Digest, Chunks: make([]meta.XorbChunk, len(chunks))}
	var eligible []meta.XetHash
	for i, c := range chunks {
		x.Chunks[i] = meta.XorbChunk{Hash: metaHash(c.Hash), Offset: c.Offset, Length: c.Length, Size: c.Size}
		if xet.Eligible(c.Hash) {
			eligible = append(eligible, metaHash(c.Hash))
		}
	}
	return s.db.SaveXorb(ctx, repo.BlobStoreID, x, info.Size, eligible)
}

// SaveRemoteXorb stores chunks a proxy fetched, already decompressed, as a xorb of its own, and returns its
// hash and chunks.
func (s *Service) SaveRemoteXorb(
	ctx context.Context,
	repo meta.Repository,
	chunks [][]byte,
) (xet.Hash, []xet.XorbChunk, error) {
	var buf bytes.Buffer
	hash, written, err := xet.WriteXorb(&buf, chunks, xet.SchemeLZ4)
	if err != nil {
		return xet.Hash{}, nil, err
	}
	return hash, written, s.saveXorb(ctx, repo, buf.Bytes(), written, hash)
}

// RecordXetFile records a Xet file a proxy rebuilt from its remote's chunks, once its chunks hash to hash; it
// returns the file with the SHA-256 of its content.
func (s *Service) RecordXetFile(
	ctx context.Context,
	repo meta.Repository,
	hash xet.Hash,
	terms []meta.XetTerm,
) (meta.XetFile, error) {
	return s.recordXetFile(ctx, repo, hash, terms, nil)
}

// PutShard records the files a shard a client uploads describes, as received by repo, each once the xorbs it
// reads are held, its terms and verification hashes match their chunks, its chunks hash to its Xet hash, and its
// content has been read back for its SHA-256, which no client is trusted with. Every term must carry its
// verification hash: only a client knowing the chunks, hence their content, can compute it, so a client never
// names chunks of a xorb it cannot read.
func (s *Service) PutShard(
	ctx context.Context,
	repo meta.Repository,
	r io.Reader,
) error {
	data, err := io.ReadAll(io.LimitReader(r, maxShard+1))
	if err != nil {
		return err
	}
	if len(data) > maxShard {
		return fmt.Errorf("%w: a shard of more than %d bytes", ErrMalformed, maxShard)
	}
	shard, err := xet.ReadShard(data)
	if err != nil {
		return err
	}
	for _, f := range shard.Files {
		terms := make([]meta.XetTerm, len(f.Terms))
		for i, t := range f.Terms {
			terms[i] = meta.XetTerm{Xorb: metaHash(t.Xorb), Start: t.Start, End: t.End, Size: t.Size}
		}
		if len(f.Verification) != len(terms) {
			return fmt.Errorf("%w: file %s carries %d verification hashes for %d terms", ErrMalformed, f.Hash, len(f.Verification), len(terms))
		}
		recorded, err := s.recordXetFile(ctx, repo, f.Hash, terms, f.Verification)
		if err != nil {
			return fmt.Errorf("file %s: %w", f.Hash, err)
		}
		if err := s.db.RecordUpload(ctx, repo.ID, recorded.Digest); err != nil {
			return err
		}
	}
	return nil
}

// recordXetFile checks the Xet file hash its terms describe against the xorbs the blob store of repo holds, and
// records it with the SHA-256 of its content, read back; verification, when given, holds one hash per term.
func (s *Service) recordXetFile(
	ctx context.Context,
	repo meta.Repository,
	hash xet.Hash,
	terms []meta.XetTerm,
	verification []xet.Hash,
) (meta.XetFile, error) {
	if len(verification) != 0 && len(verification) != len(terms) {
		return meta.XetFile{}, fmt.Errorf("%w: %d verification hashes for %d terms", ErrMalformed, len(verification), len(terms))
	}
	xorbs, err := s.termXorbs(ctx, repo, terms)
	if err != nil {
		return meta.XetFile{}, err
	}
	var chunks []xet.Chunk
	var size int64
	for i, t := range terms {
		x := xorbs[t.Xorb]
		if t.Start >= t.End || int(t.End) > len(x.Chunks) {
			return meta.XetFile{}, fmt.Errorf("%w: chunks %d to %d of a xorb of %d", ErrMalformed, t.Start, t.End, len(x.Chunks))
		}
		var termSize uint64
		hashes := make([]xet.Hash, 0, t.End-t.Start)
		for _, c := range x.Chunks[t.Start:t.End] {
			h, err := xet.ParseHash(string(c.Hash))
			if err != nil {
				return meta.XetFile{}, err
			}
			chunks = append(chunks, xet.Chunk{Hash: h, Size: uint64(c.Size)})
			hashes = append(hashes, h)
			termSize += uint64(c.Size)
		}
		if termSize != uint64(t.Size) {
			return meta.XetFile{}, fmt.Errorf("%w: a term of %d bytes said to be %d", ErrMalformed, termSize, t.Size)
		}
		if len(verification) != 0 && xet.VerificationHash(hashes) != verification[i] {
			return meta.XetFile{}, fmt.Errorf("%w: term %d fails its verification", ErrMalformed, i)
		}
		size += int64(termSize)
	}
	if got := xet.FileHash(chunks); got != hash {
		return meta.XetFile{}, fmt.Errorf("%w: the file hashes to %s, not %s", ErrMalformed, got, hash)
	}
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return meta.XetFile{}, err
	}
	sum := sha256.New()
	if err := writeTerms(ctx, st, xorbs, terms, sum); err != nil {
		return meta.XetFile{}, err
	}
	f := meta.XetFile{Hash: metaHash(hash), Digest: blob.Digest(hex.EncodeToString(sum.Sum(nil))), Size: size, Terms: terms}
	var first meta.XetHash
	if len(chunks) > 0 {
		first = metaHash(chunks[0].Hash)
	}
	return f, s.db.SaveXetFile(ctx, repo.BlobStoreID, f, first)
}

// termXorbs returns the xorbs terms read, by hash, or ErrMissingContent for one the blob store of repo lacks.
func (s *Service) termXorbs(
	ctx context.Context,
	repo meta.Repository,
	terms []meta.XetTerm,
) (map[meta.XetHash]meta.Xorb, error) {
	var hashes []meta.XetHash
	for _, t := range terms {
		hashes = append(hashes, t.Xorb)
	}
	xorbs, err := s.db.Xorbs(ctx, repo.BlobStoreID, hashes)
	if err != nil {
		return nil, err
	}
	for _, h := range hashes {
		if _, ok := xorbs[h]; !ok {
			return nil, fmt.Errorf("xorb %s: %w", h, ErrMissingContent)
		}
	}
	return xorbs, nil
}

// openXetFile streams f, rebuilt from its xorbs as it is read.
func (s *Service) openXetFile(
	ctx context.Context,
	repo meta.Repository,
	f meta.XetFile,
) (io.ReadCloser, error) {
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return nil, err
	}
	xorbs, err := s.termXorbs(ctx, repo, f.Terms)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(writeTerms(ctx, st, xorbs, f.Terms, pw))
	}()
	return pr, nil
}

// writeTerms writes the decompressed chunks of terms to w, each term read from its xorb's blob.
func writeTerms(
	ctx context.Context,
	st blob.Store,
	xorbs map[meta.XetHash]meta.Xorb,
	terms []meta.XetTerm,
	w io.Writer,
) error {
	for _, t := range terms {
		x := xorbs[t.Xorb]
		if t.Start >= t.End || int(t.End) > len(x.Chunks) {
			return fmt.Errorf("%w: chunks %d to %d of xorb %s", ErrMalformed, t.Start, t.End, t.Xorb)
		}
		start, end := chunkBytes(x, t.Start, t.End)
		body, err := openRange(ctx, st, x.BlobDigest, start, end)
		if err != nil {
			return fmt.Errorf("xorb %s: %w", t.Xorb, err)
		}
		err = xet.DecodeChunks(body, w, int(t.End-t.Start))
		_ = body.Close()
		if err != nil {
			return fmt.Errorf("xorb %s: %w", t.Xorb, err)
		}
	}
	return nil
}

// chunkBytes is the byte range, end excluded, of the serialized chunks start to end of x.
func chunkBytes(
	x meta.Xorb,
	start uint32,
	end uint32,
) (int64, int64) {
	last := x.Chunks[end-1]
	return int64(x.Chunks[start].Offset), int64(last.Offset) + int64(last.Length)
}

type rangeReader struct {
	io.Reader
	io.Closer
}

// openRange opens bytes start to end, end excluded, of the blob of digest.
func openRange(
	ctx context.Context,
	st blob.Store,
	digest blob.Digest,
	start int64,
	end int64,
) (io.ReadCloser, error) {
	body, err := st.Open(ctx, digest)
	if err != nil {
		return nil, err
	}
	if _, err := io.CopyN(io.Discard, body, start); err != nil {
		_ = body.Close()
		return nil, fmt.Errorf("skip to byte %d: %w", start, err)
	}
	return rangeReader{Reader: io.LimitReader(body, end-start), Closer: body}, nil
}

// XetFileDigest returns the SHA-256 of the content of the Xet file of hash the blob store of repo holds, or
// ErrMissingContent.
func (s *Service) XetFileDigest(
	ctx context.Context,
	repo meta.Repository,
	hash xet.Hash,
) (blob.Digest, error) {
	f, err := s.db.XetFile(ctx, repo.BlobStoreID, metaHash(hash))
	if errors.Is(err, meta.ErrNotFound) {
		return "", fmt.Errorf("the Xet file %s: %w", hash, ErrMissingContent)
	}
	return f.Digest, err
}

// XetReconstruction is how a client rebuilds a Xet file: its terms, and the xorbs they read with the repository
// holding them, whose address serves their ranges.
type XetReconstruction struct {
	File  meta.XetFile
	Xorbs map[meta.XetHash]meta.Xorb
	// Holder is the repository of repo, itself or a member of a group, whose blob store holds the file.
	Holder meta.Repository
}

// Reconstruction returns how to rebuild the Xet file of hash that repo, or a repository of a group, holds as an
// asset or in a revision, or ErrNotFound.
func (s *Service) Reconstruction(
	ctx context.Context,
	repo meta.Repository,
	hash xet.Hash,
) (XetReconstruction, error) {
	leaves, err := s.Leaves(ctx, repo)
	if err != nil {
		return XetReconstruction{}, err
	}
	for _, leaf := range leaves {
		readable, err := s.db.XetFileReadable(ctx, leaf.BlobStoreID, metaHash(hash), []int64{leaf.ID})
		if err != nil {
			return XetReconstruction{}, err
		}
		if !readable {
			continue
		}
		f, err := s.db.XetFile(ctx, leaf.BlobStoreID, metaHash(hash))
		if err != nil {
			return XetReconstruction{}, err
		}
		xorbs, err := s.termXorbs(ctx, leaf, f.Terms)
		if err != nil {
			return XetReconstruction{}, err
		}
		return XetReconstruction{File: f, Xorbs: xorbs, Holder: leaf}, nil
	}
	return XetReconstruction{}, fmt.Errorf("the Xet file %s in %s: %w", hash, repo.Name, ErrNotFound)
}

// OpenXorbRange opens bytes start to end, end excluded, of the xorb of hash the blob store of repo holds, and
// returns the xorb's size.
func (s *Service) OpenXorbRange(
	ctx context.Context,
	repo meta.Repository,
	hash xet.Hash,
	start int64,
	end int64,
) (io.ReadCloser, int64, error) {
	xorbs, err := s.db.Xorbs(ctx, repo.BlobStoreID, []meta.XetHash{metaHash(hash)})
	if err != nil {
		return nil, 0, err
	}
	x, ok := xorbs[metaHash(hash)]
	if !ok {
		return nil, 0, fmt.Errorf("xorb %s in %s: %w", hash, repo.Name, ErrNotFound)
	}
	size := int64(0)
	if n := len(x.Chunks); n > 0 {
		size = int64(x.Chunks[n-1].Offset) + int64(x.Chunks[n-1].Length)
	}
	if start < 0 || end > size || start >= end {
		return nil, size, fmt.Errorf("%w: bytes %d to %d of a xorb of %d", ErrBadPath, start, end, size)
	}
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return nil, 0, err
	}
	body, err := openRange(ctx, st, x.BlobDigest, start, end)
	return body, size, err
}

// DedupShard returns a shard describing the xorbs of the blob store of repo that hold the chunk of hash and that
// a file of one of readable reads, or ErrNotFound: a client deduplicates against what it may read only.
func (s *Service) DedupShard(
	ctx context.Context,
	repo meta.Repository,
	chunk xet.Hash,
	readable []int64,
) ([]byte, error) {
	xorbs, err := s.db.DedupXorbs(ctx, repo.BlobStoreID, metaHash(chunk), readable, 4)
	if err != nil {
		return nil, err
	}
	if len(xorbs) == 0 {
		return nil, fmt.Errorf("chunk %s in %s: %w", chunk, repo.Name, ErrNotFound)
	}
	// Chunk hashes go keyed, never raw: a client finds the chunks it holds, as it computes their keyed hash, and
	// learns nothing of the others.
	shard := xet.Shard{Created: time.Now(), Expiry: time.Now().Add(dedupValidity)}
	if _, err := rand.Read(shard.Key[:]); err != nil {
		return nil, err
	}
	for _, x := range xorbs {
		h, err := xet.ParseHash(string(x.Hash))
		if err != nil {
			return nil, err
		}
		info := xet.XorbInfo{Hash: h}
		// A shard places a chunk by its offset in the xorb decompressed, and sizes the xorb serialized.
		var unpacked uint32
		for _, c := range x.Chunks {
			ch, err := xet.ParseHash(string(c.Hash))
			if err != nil {
				return nil, err
			}
			info.Chunks = append(info.Chunks, xet.XorbChunkInfo{Hash: xet.HMAC(ch, shard.Key), Offset: unpacked, Size: c.Size})
			unpacked += c.Size
			info.Size += c.Length
		}
		shard.Xorbs = append(shard.Xorbs, info)
	}
	var buf bytes.Buffer
	if err := xet.WriteShard(&buf, shard); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
