// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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

// NewXetFile is a Xet file to record, with First, the hash of its first chunk, which deduplication offers
// whatever its hash, as the specification has it; empty for a file without chunks.
type NewXetFile struct {
	XetFile
	First XetHash
}

// SaveXetFiles records files, every xorb of which the blob store must hold, or ErrMissingContent; a file already
// recorded is kept and renewed.
func (db *DB) SaveXetFiles(
	ctx context.Context,
	storeID int64,
	files []NewXetFile,
) error {
	if len(files) == 0 {
		return nil
	}
	var hashes, digests, fileXorbs, xorbFiles, firsts, firstXorbs []string
	var sizes []int64
	var terms [][]byte
	held := map[string]bool{}
	saved := map[XetHash]bool{}
	// In hash order, so that two transactions saving the same files take their rows' locks alike. A file given
	// twice is kept once: its hash names its content, hence its terms and its first chunk.
	for _, f := range slices.SortedFunc(slices.Values(files), func(a, b NewXetFile) int {
		return strings.Compare(string(a.Hash), string(b.Hash))
	}) {
		if saved[f.Hash] {
			continue
		}
		saved[f.Hash] = true
		hashes = append(hashes, string(f.Hash))
		digests = append(digests, string(f.Digest))
		sizes = append(sizes, f.Size)
		terms = append(terms, packTerms(f.Terms))
		reads := map[XetHash]bool{}
		for _, t := range f.Terms {
			if !reads[t.Xorb] {
				reads[t.Xorb] = true
				held[string(t.Xorb)] = true
				xorbFiles = append(xorbFiles, string(f.Hash))
				fileXorbs = append(fileXorbs, string(t.Xorb))
			}
		}
		if f.First != "" && len(f.Terms) > 0 {
			firsts = append(firsts, string(f.First))
			firstXorbs = append(firstXorbs, string(f.Terms[0].Xorb))
		}
	}
	xorbs := slices.Sorted(maps.Keys(held))
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Renewed first: the purge then spares them until the files that read them are recorded.
		tag, err := tx.Exec(ctx, `UPDATE xet_xorbs SET written_at = now() WHERE blob_store_id = $1 AND hash = ANY($2)`, storeID, xorbs)
		if err != nil {
			return fmt.Errorf("hold xorbs: %w", err)
		}
		if tag.RowsAffected() != int64(len(xorbs)) {
			return fmt.Errorf("a xorb they read: %w", ErrMissingContent)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO xet_files (blob_store_id, hash, digest, size, terms)
			SELECT $1, * FROM unnest($2::text[], $3::text[], $4::bigint[], $5::bytea[])
			ON CONFLICT (blob_store_id, hash) DO UPDATE SET written_at = now()`, storeID, hashes, digests, sizes, terms); err != nil {
			return fmt.Errorf("record the files: %w", err)
		}
		// Rows inserted in key order, as the files are, for their locks too.
		if _, err := tx.Exec(ctx, `INSERT INTO xet_file_xorbs (blob_store_id, file_hash, xorb_hash) SELECT $1, * FROM unnest($2::text[], $3::text[])
			ORDER BY 2, 3 ON CONFLICT DO NOTHING`, storeID, xorbFiles, fileXorbs); err != nil {
			return fmt.Errorf("record the xorbs of the files: %w", err)
		}
		if len(firsts) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO xet_chunks (blob_store_id, hash, xorb_hash) SELECT $1, * FROM unnest($2::text[], $3::text[])
			ORDER BY 2, 3 ON CONFLICT DO NOTHING`, storeID, firsts, firstXorbs)
		return err
	})
	if err != nil {
		return fmt.Errorf("save Xet files: %w", err)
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

// HeldXetFile returns the Xet file of hash that the first of repositories holding it, as an asset or in a
// revision, holds in its blob store, with the index of that repository, or ErrNotFound.
func (db *DB) HeldXetFile(
	ctx context.Context,
	repositories []Repository,
	hash XetHash,
) (int, XetFile, error) {
	ids := make([]int64, len(repositories))
	stores := make([]int64, len(repositories))
	for i, r := range repositories {
		ids[i], stores[i] = r.ID, r.BlobStoreID
	}
	var n int
	var f XetFile
	var packed []byte
	err := db.pool.QueryRow(ctx, `SELECT l.n - 1, `+xetFileColumns+` FROM unnest($1::bigint[], $2::bigint[]) WITH ORDINALITY l(id, store, n)
		JOIN xet_files f ON f.blob_store_id = l.store AND f.hash = $3 WHERE `+readsXetFile("ARRAY[l.id]")+` ORDER BY l.n LIMIT 1`,
		ids, stores, string(hash)).Scan(&n, &f.Hash, &f.Digest, &f.Size, &packed)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, XetFile{}, fmt.Errorf("the Xet file %s: %w", hash, ErrNotFound)
	}
	if err != nil {
		return 0, XetFile{}, fmt.Errorf("read Xet file %s: %w", hash, err)
	}
	if f.Terms, err = unpackTerms(packed); err != nil {
		return 0, XetFile{}, fmt.Errorf("the Xet file %s: %w", hash, err)
	}
	return n, f, nil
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

// uploadGrace is the least grace of what a client uploads ahead of the record naming it: every xorb of a large
// file before the shard that reads them, every file of a commit before the commit, which can take hours.
const uploadGrace = 24 * time.Hour

// purgeOrphanXet deletes the Xet files of a store no asset nor revision holds, then the xorbs no file reads,
// each unwritten within grace, and never within uploadGrace; their blobs are then orphans the blob purge reclaims.
func (db *DB) purgeOrphanXet(
	ctx context.Context,
	storeID int64,
	grace time.Duration,
) error {
	grace = max(grace, uploadGrace)
	_, err := db.pool.Exec(ctx, `DELETE FROM xet_files f WHERE f.blob_store_id = $1 AND f.written_at < now() - make_interval(secs => $2)
		AND NOT EXISTS (SELECT 1 FROM assets a JOIN repositories r ON r.id = a.repository_id
			WHERE r.blob_store_id = f.blob_store_id AND a.blob_digest = f.digest)
		AND NOT EXISTS (SELECT 1 FROM revision_files rf JOIN revisions v ON v.id = rf.revision_id JOIN repositories r ON r.id = v.repository_id
			WHERE r.blob_store_id = f.blob_store_id AND rf.digest = f.digest)`, storeID, grace.Seconds())
	if err != nil {
		return fmt.Errorf("purge the orphan Xet files of store %d: %w", storeID, err)
	}
	_, err = db.pool.Exec(ctx, `DELETE FROM xet_xorbs x WHERE x.blob_store_id = $1 AND x.written_at < now() - make_interval(secs => $2)
		AND NOT EXISTS (SELECT 1 FROM xet_file_xorbs fx WHERE fx.blob_store_id = x.blob_store_id AND fx.xorb_hash = x.hash)`, storeID, grace.Seconds())
	if err != nil {
		return fmt.Errorf("purge the orphan xorbs of store %d: %w", storeID, err)
	}
	return nil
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
