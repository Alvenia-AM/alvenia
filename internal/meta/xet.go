// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/blob"
)

// XetHash is a Xet hash in the string form of the specification, 64 hex digits.
type XetHash string

// XorbChunk is a chunk of a xorb: its hash, the byte range of its serialized form in the xorb, and its size
// once decompressed.
type XorbChunk struct {
	Hash   XetHash
	Offset uint32
	Length uint32
	Size   uint32
}

// Xorb is a xorb a blob store holds, as the blob of its serialized chunks.
type Xorb struct {
	Hash       XetHash
	BlobDigest blob.Digest
	Chunks     []XorbChunk
}

// XetTerm is a range of chunks of a xorb, End excluded, that a Xet file reads, Size bytes once decompressed.
type XetTerm struct {
	Xorb  XetHash
	Start uint32
	End   uint32
	Size  uint32
}

// XetFile is a file a blob store holds as ranges of xorbs, known by its Xet hash and the SHA-256 of its content.
type XetFile struct {
	Hash   XetHash
	Digest blob.Digest
	Size   int64
	Terms  []XetTerm
}

// Packed records: a hash in its 64 characters, then little-endian 32-bit numbers.
const (
	packedChunk = 64 + 3*4
	packedTerm  = 64 + 3*4
)

func packChunks(
	chunks []XorbChunk,
) []byte {
	b := make([]byte, 0, len(chunks)*packedChunk)
	for _, c := range chunks {
		b = append(b, c.Hash...)
		b = binary.LittleEndian.AppendUint32(b, c.Offset)
		b = binary.LittleEndian.AppendUint32(b, c.Length)
		b = binary.LittleEndian.AppendUint32(b, c.Size)
	}
	return b
}

func unpackChunks(
	b []byte,
) ([]XorbChunk, error) {
	if len(b)%packedChunk != 0 {
		return nil, errors.New("packed xorb chunks of a wrong length")
	}
	chunks := make([]XorbChunk, len(b)/packedChunk)
	for i := range chunks {
		r := b[i*packedChunk:]
		chunks[i] = XorbChunk{Hash: XetHash(r[:64]), Offset: binary.LittleEndian.Uint32(r[64:]), Length: binary.LittleEndian.Uint32(r[68:]),
			Size: binary.LittleEndian.Uint32(r[72:])}
	}
	return chunks, nil
}

func packTerms(
	terms []XetTerm,
) []byte {
	b := make([]byte, 0, len(terms)*packedTerm)
	for _, t := range terms {
		b = append(b, t.Xorb...)
		b = binary.LittleEndian.AppendUint32(b, t.Start)
		b = binary.LittleEndian.AppendUint32(b, t.End)
		b = binary.LittleEndian.AppendUint32(b, t.Size)
	}
	return b
}

func unpackTerms(
	b []byte,
) ([]XetTerm, error) {
	if len(b)%packedTerm != 0 {
		return nil, errors.New("packed Xet terms of a wrong length")
	}
	terms := make([]XetTerm, len(b)/packedTerm)
	for i := range terms {
		r := b[i*packedTerm:]
		terms[i] = XetTerm{Xorb: XetHash(r[:64]), Start: binary.LittleEndian.Uint32(r[64:]), End: binary.LittleEndian.Uint32(r[68:]),
			Size: binary.LittleEndian.Uint32(r[72:])}
	}
	return terms, nil
}

// SaveXorb records x, whose blob ReserveBlob recorded before its content was stored, with the chunks of it a
// client may deduplicate against. A blob the purge removed meanwhile is recorded again for the purge to reclaim,
// and the xorb refused with ErrBlobPurged.
func (db *DB) SaveXorb(
	ctx context.Context,
	storeID int64,
	x Xorb,
	size int64,
	eligible []XetHash,
) error {
	purged := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		if purged, err = holdBlob(ctx, tx, storeID, blob.Info{Digest: x.BlobDigest, Size: size}); err != nil || purged {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO xet_xorbs (blob_store_id, hash, blob_digest, chunks) VALUES ($1, $2, $3, $4)
			ON CONFLICT (blob_store_id, hash) DO UPDATE SET written_at = now()`, storeID, x.Hash, x.BlobDigest, packChunks(x.Chunks)); err != nil {
			return fmt.Errorf("record xorb: %w", err)
		}
		hashes := make([]string, len(eligible))
		for i, h := range eligible {
			hashes[i] = string(h)
		}
		_, err = tx.Exec(ctx, `INSERT INTO xet_chunks (blob_store_id, hash, xorb_hash) SELECT $1, unnest($2::text[]), $3 ON CONFLICT DO NOTHING`,
			storeID, hashes, x.Hash)
		return err
	})
	if err == nil && purged {
		err = ErrBlobPurged
	}
	if err != nil {
		return fmt.Errorf("save xorb %s: %w", x.Hash, err)
	}
	return nil
}

// Xorbs returns the xorbs of hashes a blob store holds, by hash; those it lacks are left out.
func (db *DB) Xorbs(
	ctx context.Context,
	storeID int64,
	hashes []XetHash,
) (map[XetHash]Xorb, error) {
	keys := make([]string, len(hashes))
	for i, h := range hashes {
		keys[i] = string(h)
	}
	rows, err := db.pool.Query(ctx, `SELECT hash, blob_digest, chunks FROM xet_xorbs WHERE blob_store_id = $1 AND hash = ANY($2)`, storeID, keys)
	if err != nil {
		return nil, fmt.Errorf("read xorbs: %w", err)
	}
	xorbs := map[XetHash]Xorb{}
	var x Xorb
	var packed []byte
	_, err = pgx.ForEachRow(rows, []any{&x.Hash, &x.BlobDigest, &packed}, func() error {
		chunks, err := unpackChunks(packed)
		if err != nil {
			return fmt.Errorf("xorb %s: %w", x.Hash, err)
		}
		x.Chunks = chunks
		xorbs[x.Hash] = x
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read xorbs: %w", err)
	}
	return xorbs, nil
}

// SaveXetFile records f, every xorb of which the blob store must hold, or ErrMissingContent, with first, the hash
// of its first chunk, for deduplication; a file already recorded is kept and renewed.
func (db *DB) SaveXetFile(
	ctx context.Context,
	storeID int64,
	f XetFile,
	first XetHash,
) error {
	seen := map[XetHash]bool{}
	var xorbs []string
	for _, t := range f.Terms {
		if !seen[t.Xorb] {
			seen[t.Xorb] = true
			xorbs = append(xorbs, string(t.Xorb))
		}
	}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Renewed first: the purge then spares them until the file that reads them is recorded.
		tag, err := tx.Exec(ctx, `UPDATE xet_xorbs SET written_at = now() WHERE blob_store_id = $1 AND hash = ANY($2)`, storeID, xorbs)
		if err != nil {
			return fmt.Errorf("hold xorbs: %w", err)
		}
		if tag.RowsAffected() != int64(len(xorbs)) {
			return fmt.Errorf("a xorb it reads: %w", ErrMissingContent)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO xet_files (blob_store_id, hash, digest, size, terms) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (blob_store_id, hash) DO UPDATE SET written_at = now()`, storeID, f.Hash, f.Digest, f.Size, packTerms(f.Terms)); err != nil {
			return fmt.Errorf("record the file: %w", err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO xet_file_xorbs (blob_store_id, file_hash, xorb_hash) SELECT $1, $2, unnest($3::text[])
			ON CONFLICT DO NOTHING`, storeID, f.Hash, xorbs)
		if err != nil || first == "" {
			return err
		}
		// The first chunk of a file takes part in deduplication whatever its hash, as the specification has it.
		_, err = tx.Exec(ctx, `INSERT INTO xet_chunks (blob_store_id, hash, xorb_hash) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			storeID, first, f.Terms[0].Xorb)
		return err
	})
	if err != nil {
		return fmt.Errorf("save Xet file %s: %w", f.Hash, err)
	}
	return nil
}

const xetFileColumns = `hash, digest, size, terms`

func scanXetFile(
	row pgx.Row,
) (XetFile, error) {
	var f XetFile
	var packed []byte
	if err := row.Scan(&f.Hash, &f.Digest, &f.Size, &packed); err != nil {
		return XetFile{}, err
	}
	terms, err := unpackTerms(packed)
	f.Terms = terms
	return f, err
}

// XetFile returns the Xet file of hash a blob store holds, or ErrNotFound.
func (db *DB) XetFile(
	ctx context.Context,
	storeID int64,
	hash XetHash,
) (XetFile, error) {
	return db.xetFile(ctx, `SELECT `+xetFileColumns+` FROM xet_files WHERE blob_store_id = $1 AND hash = $2`, storeID, string(hash))
}

// XetFileOf returns a Xet file of the content of digest a blob store holds, or ErrNotFound.
func (db *DB) XetFileOf(
	ctx context.Context,
	storeID int64,
	digest blob.Digest,
) (XetFile, error) {
	return db.xetFile(ctx, `SELECT `+xetFileColumns+` FROM xet_files WHERE blob_store_id = $1 AND digest = $2 ORDER BY hash LIMIT 1`,
		storeID, string(digest))
}

func (db *DB) xetFile(
	ctx context.Context,
	query string,
	storeID int64,
	key string,
) (XetFile, error) {
	f, err := scanXetFile(db.pool.QueryRow(ctx, query, storeID, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return XetFile{}, fmt.Errorf("the Xet file %s: %w", key, ErrNotFound)
	}
	if err != nil {
		return XetFile{}, fmt.Errorf("read Xet file %s: %w", key, err)
	}
	return f, nil
}

// readsXetFile is, in SQL, whether one of the repositories $N names, of the blob store of the file f, holds the
// content of f as an asset or in a revision.
func readsXetFile(
	repositories string,
) string {
	return `(EXISTS (SELECT 1 FROM assets a JOIN repositories r ON r.id = a.repository_id
			WHERE a.repository_id = ANY(` + repositories + `) AND r.blob_store_id = f.blob_store_id AND a.blob_digest = f.digest)
		OR EXISTS (SELECT 1 FROM revision_files rf JOIN revisions v ON v.id = rf.revision_id JOIN repositories r ON r.id = v.repository_id
			WHERE v.repository_id = ANY(` + repositories + `) AND r.blob_store_id = f.blob_store_id AND rf.digest = f.digest))`
}

// XetFileReadable reports whether one of repositories holds the Xet file of hash, of their blob store, as an
// asset or in a revision.
func (db *DB) XetFileReadable(
	ctx context.Context,
	storeID int64,
	hash XetHash,
	repositories []int64,
) (bool, error) {
	var readable bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM xet_files f WHERE f.blob_store_id = $1 AND f.hash = $2 AND `+readsXetFile("$3")+`)`,
		storeID, string(hash), repositories).Scan(&readable)
	if err != nil {
		return false, fmt.Errorf("read Xet file %s: %w", hash, err)
	}
	return readable, nil
}

// DedupXorbs returns at most limit xorbs of a blob store holding the chunk of hash that a file of one of
// repositories reads: a client deduplicates only against content it may read.
func (db *DB) DedupXorbs(
	ctx context.Context,
	storeID int64,
	chunk XetHash,
	repositories []int64,
	limit int,
) ([]Xorb, error) {
	rows, err := db.pool.Query(ctx, `SELECT c.xorb_hash FROM xet_chunks c WHERE c.blob_store_id = $1 AND c.hash = $2
		AND EXISTS (SELECT 1 FROM xet_file_xorbs fx JOIN xet_files f ON f.blob_store_id = fx.blob_store_id AND f.hash = fx.file_hash
			WHERE fx.blob_store_id = c.blob_store_id AND fx.xorb_hash = c.xorb_hash AND `+readsXetFile("$3")+`)
		ORDER BY c.xorb_hash LIMIT $4`, storeID, string(chunk), repositories, limit)
	if err != nil {
		return nil, fmt.Errorf("find chunk %s: %w", chunk, err)
	}
	hashes, err := pgx.CollectRows(rows, pgx.RowTo[XetHash])
	if err != nil {
		return nil, fmt.Errorf("find chunk %s: %w", chunk, err)
	}
	found, err := db.Xorbs(ctx, storeID, hashes)
	if err != nil {
		return nil, err
	}
	xorbs := make([]Xorb, 0, len(found))
	for _, h := range hashes {
		if x, ok := found[h]; ok {
			xorbs = append(xorbs, x)
		}
	}
	return xorbs, nil
}

// xetGrace is the least grace of Xet records: a client uploads every xorb of a large file before the shard that
// reads them, which can take hours.
const xetGrace = 24 * time.Hour

// purgeOrphanXet deletes the Xet files of a store no asset nor revision holds, then the xorbs no file reads,
// each unwritten within grace, and never within xetGrace; their blobs are then orphans the blob purge reclaims.
func (db *DB) purgeOrphanXet(
	ctx context.Context,
	storeID int64,
	grace time.Duration,
) error {
	grace = max(grace, xetGrace)
	_, err := db.pool.Exec(ctx, `DELETE FROM xet_files f WHERE f.blob_store_id = $1 AND f.written_at < now() - make_interval(secs => $2)
		AND NOT EXISTS (SELECT 1 FROM assets a JOIN repositories r ON r.id = a.repository_id
			WHERE r.blob_store_id = f.blob_store_id AND a.blob_digest = f.digest)
		AND NOT EXISTS (SELECT 1 FROM revision_files rf JOIN revisions v ON v.id = rf.revision_id JOIN repositories r ON r.id = v.repository_id
			WHERE r.blob_store_id = f.blob_store_id AND rf.digest = f.digest)`, storeID, grace.Seconds())
	if err != nil {
		return fmt.Errorf("purge the orphan Xet files of store %d: %w", storeID, err)
	}
	_, err = db.pool.Exec(ctx, `DELETE FROM revision_uploads u USING repositories r WHERE r.id = u.repository_id AND r.blob_store_id = $1
		AND u.received_at < now() - make_interval(secs => $2)`, storeID, grace.Seconds())
	if err != nil {
		return fmt.Errorf("forget the uploads of store %d: %w", storeID, err)
	}
	_, err = db.pool.Exec(ctx, `DELETE FROM xet_xorbs x WHERE x.blob_store_id = $1 AND x.written_at < now() - make_interval(secs => $2)
		AND NOT EXISTS (SELECT 1 FROM xet_file_xorbs fx WHERE fx.blob_store_id = x.blob_store_id AND fx.xorb_hash = x.hash)`, storeID, grace.Seconds())
	if err != nil {
		return fmt.Errorf("purge the orphan xorbs of store %d: %w", storeID, err)
	}
	return nil
}

// ContentSize returns the size of the content of digest a blob store holds, as a blob or as a Xet file, or
// ErrMissingContent.
func (db *DB) ContentSize(
	ctx context.Context,
	storeID int64,
	digest blob.Digest,
) (int64, error) {
	var size int64
	err := db.pool.QueryRow(ctx, `SELECT size FROM blobs WHERE blob_store_id = $1 AND digest = $2
		UNION ALL SELECT size FROM xet_files WHERE blob_store_id = $1 AND digest = $2 LIMIT 1`, storeID, digest).Scan(&size)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%s: %w", digest, ErrMissingContent)
	}
	if err != nil {
		return 0, fmt.Errorf("read the size of %s: %w", digest, err)
	}
	return size, nil
}

// XetHashes returns the Xet hash of the content of each of digests a blob store holds as a Xet file, by digest.
func (db *DB) XetHashes(
	ctx context.Context,
	storeID int64,
	digests []blob.Digest,
) (map[blob.Digest]XetHash, error) {
	keys := make([]string, len(digests))
	for i, d := range digests {
		keys[i] = string(d)
	}
	rows, err := db.pool.Query(ctx, `SELECT DISTINCT ON (digest) digest, hash FROM xet_files WHERE blob_store_id = $1 AND digest = ANY($2)
		ORDER BY digest, hash`, storeID, keys)
	if err != nil {
		return nil, fmt.Errorf("read Xet hashes: %w", err)
	}
	hashes := map[blob.Digest]XetHash{}
	var d blob.Digest
	var h XetHash
	_, err = pgx.ForEachRow(rows, []any{&d, &h}, func() error {
		hashes[d] = h
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read Xet hashes: %w", err)
	}
	return hashes, nil
}
