// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/alvenia-am/alvenia/internal/blob"
)

// hubRepository is a hosted repository of store, holding projects by revision.
func hubRepository(
	t *testing.T,
	db *DB,
	store int64,
	org int64,
	name string,
) Repository {
	t.Helper()
	repo, err := db.CreateRepository(context.Background(), Repository{OrganizationID: org, Name: name, Format: "huggingface", Type: Hosted, BlobStoreID: store})
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// received stores the blob of d as an upload to repo does.
func received(
	t *testing.T,
	db *DB,
	repo Repository,
	d blob.Digest,
) {
	t.Helper()
	if err := db.ReserveBlob(context.Background(), repo.BlobStoreID, blob.Info{Digest: d, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordUpload(context.Background(), repo.ID, d); err != nil {
		t.Fatal(err)
	}
}

func paths(
	files []RevisionFile,
) []string {
	var p []string
	for _, f := range files {
		p = append(p, f.Path+"="+string(f.Digest)[:1])
	}
	return p
}

func TestACommitCarriesTheFilesOfItsParentWithItsChangesApplied(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	for _, c := range "abcd" {
		received(t, db, repo, digest(string(c)))
	}
	first, err := db.CommitRevision(ctx, CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "config.json", Digest: digest("a"), Size: 1}, {Path: "weights/a.bin", Digest: digest("b"), Size: 1}, {Path: "weights/b.bin", Digest: digest("b"), Size: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.CommitRevision(ctx, CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("2", 40), Parent: first.Hash,
		Changes: []FileChange{{Path: "config.json", Digest: digest("c"), Size: 1}, {Path: "weights", DeleteFolder: true}, {Path: "README.md", Digest: digest("d"), Size: 1}}})
	if err != nil || second.Parent != first.Hash {
		t.Fatalf("second commit = %+v, %v", second, err)
	}
	head, err := db.ResolveRevision(ctx, repo.ID, "models/acme/llm", "main")
	if err != nil || head.Hash != second.Hash {
		t.Fatalf("main = %+v, %v; want the second commit", head, err)
	}
	if files, err := db.RevisionFiles(ctx, head.ID, "", "", 100); err != nil || !slices.Equal(paths(files), []string{"README.md=d", "config.json=c"}) {
		t.Errorf("files of main = %v, %v", paths(files), err)
	}
	old, err := db.ResolveRevision(ctx, repo.ID, "models/acme/llm", first.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if files, err := db.RevisionFiles(ctx, old.ID, "weights/", "weights/a.bin", 100); err != nil || !slices.Equal(paths(files), []string{"weights/b.bin=b"}) {
		t.Errorf("files of the first revision under weights/ after a.bin = %v, %v", paths(files), err)
	}
	if files, err := db.RevisionFilesAt(ctx, head.ID, []string{"config.json", "weights/a.bin"}); err != nil || !slices.Equal(paths(files), []string{"config.json=c"}) {
		t.Errorf("files of main at two paths = %v, %v", paths(files), err)
	}
}

func TestACommitIsRefusedOnAMovedHeadMissingContentOrAnUnknownBranch(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	received(t, db, repo, digest("a"))
	add := []FileChange{{Path: "a", Digest: digest("a"), Size: 1}}
	in := CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Changes: add}
	if _, err := db.CommitRevision(ctx, in); !errors.Is(err, ErrNotFound) {
		t.Errorf("first commit without Create = %v, want ErrNotFound", err)
	}
	in.Create = true
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.Hash, in.Branch = strings.Repeat("2", 40), "dev"
	if _, err := db.CommitRevision(ctx, in); !errors.Is(err, ErrNotFound) {
		t.Errorf("commit starting another branch of a started project = %v, want ErrNotFound", err)
	}
	in.Branch, in.Parent = "main", strings.Repeat("9", 40)
	if _, err := db.CommitRevision(ctx, in); !errors.Is(err, ErrConflict) {
		t.Errorf("commit on a head that moved = %v, want ErrConflict", err)
	}
	in.Parent, in.Changes = "", []FileChange{{Path: "b", Digest: digest("b"), Size: 1}}
	if _, err := db.CommitRevision(ctx, in); !errors.Is(err, ErrMissingContent) {
		t.Errorf("commit of content never uploaded = %v, want ErrMissingContent", err)
	}
	if head, err := db.ResolveRevision(ctx, repo.ID, "models/acme/llm", "main"); err != nil || head.Hash != strings.Repeat("1", 40) {
		t.Errorf("main after the refused commits = %+v, %v; want it unmoved", head, err)
	}
}

func TestTheMirroredBranchKeepsItsFilesAsAssets(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	for _, c := range "abc" {
		received(t, db, repo, digest(string(c)))
	}
	in := CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true, Mirror: "models/acme/llm/",
		Changes: []FileChange{{Path: "a.txt", Digest: digest("a"), Size: 1}, {Path: "dir/b.txt", Digest: digest("b"), Size: 1}}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.Hash, in.Create = strings.Repeat("2", 40), false
	in.Changes = []FileChange{{Path: "a.txt", Digest: digest("c"), Size: 1}, {Path: "dir", DeleteFolder: true}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	// Only a commit with Mirror keeps its files as assets.
	in.Hash, in.Mirror = strings.Repeat("3", 40), ""
	in.Changes = []FileChange{{Path: "hidden.txt", Digest: digest("a"), Size: 1}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	assets, err := db.AssetsUnder(ctx, repo.ID, "models/acme/llm/")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range assets {
		got = append(got, a.Path+"="+string(a.Digest)[:1])
	}
	if !slices.Equal(got, []string{"models/acme/llm/a.txt=c"}) {
		t.Errorf("assets = %v, want the mirrored head only", got)
	}
}

func TestATagNeverMovesWhileABranchDoes(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	received(t, db, repo, digest("a"))
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	in := CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: one, Create: true, Changes: []FileChange{{Path: "a", Digest: digest("a"), Size: 1}}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	received(t, db, repo, digest("b"))
	in.Hash, in.Create, in.Changes = two, false, []FileChange{{Path: "b", Digest: digest("b"), Size: 1}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRef(ctx, repo.ID, "models/acme/llm", Tag, "v1", one); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRef(ctx, repo.ID, "models/acme/llm", Tag, "v1", one); err != nil {
		t.Errorf("tag set again on its revision = %v", err)
	}
	if err := db.SetRef(ctx, repo.ID, "models/acme/llm", Tag, "v1", two); !errors.Is(err, ErrConflict) {
		t.Errorf("tag moved = %v, want ErrConflict", err)
	}
	if err := db.SetRef(ctx, repo.ID, "models/acme/llm", Branch, "dev", one); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRef(ctx, repo.ID, "models/acme/llm", Branch, "dev", two); err != nil {
		t.Errorf("branch moved = %v", err)
	}
	if err := db.SetRef(ctx, repo.ID, "models/acme/llm", Branch, "x", strings.Repeat("9", 40)); !errors.Is(err, ErrNotFound) {
		t.Errorf("branch on an unknown revision = %v, want ErrNotFound", err)
	}
	refs, err := db.Refs(ctx, repo.ID, "models/acme/llm")
	if err != nil || !slices.Equal(refs, []Ref{{Branch, "dev", two}, {Branch, "main", two}, {Tag, "v1", one}}) {
		t.Errorf("refs = %v, %v", refs, err)
	}
	if err := db.DeleteRef(ctx, repo.ID, "models/acme/llm", Tag, "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveRevision(ctx, repo.ID, "models/acme/llm", "v1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted tag = %v, want ErrNotFound", err)
	}
}

// xetFile records a xorb x of one chunk, in a blob of digest xorbBlob, and a Xet file reading it, of content d.
func xetFile(
	t *testing.T,
	db *DB,
	store int64,
	x XetHash,
	xorbBlob blob.Digest,
	file XetHash,
	d blob.Digest,
) {
	t.Helper()
	ctx := context.Background()
	if err := db.ReserveBlob(ctx, store, blob.Info{Digest: xorbBlob, Size: 10}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveXorb(ctx, store, Xorb{Hash: x, BlobDigest: xorbBlob, Chunks: []XorbChunk{{Hash: XetHash(strings.Repeat("e", 64)), Offset: 0, Length: 10, Size: 100}}},
		10, []XetHash{XetHash(strings.Repeat("e", 64))}); err != nil {
		t.Fatal(err)
	}
	f := NewXetFile{XetFile: XetFile{Hash: file, Digest: d, Size: 100, Terms: []XetTerm{{Xorb: x, Start: 0, End: 1, Size: 100}}}, First: XetHash(strings.Repeat("e", 64))}
	if err := db.SaveXetFiles(ctx, store, []NewXetFile{f}); err != nil {
		t.Fatal(err)
	}
}

func TestAXetFileReadsBackItsTermsAndNeedsItsXorbs(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	x, file := XetHash(strings.Repeat("1", 64)), XetHash(strings.Repeat("2", 64))
	xetFile(t, db, bs.ID, x, digest("a"), file, digest("f"))
	f, err := db.XetFileOf(ctx, bs.ID, digest("f"))
	if err != nil || f.Hash != file || len(f.Terms) != 1 || f.Terms[0] != (XetTerm{Xorb: x, Start: 0, End: 1, Size: 100}) {
		t.Errorf("Xet file of its content = %+v, %v", f, err)
	}
	xorbs, err := db.Xorbs(ctx, bs.ID, []XetHash{x, XetHash(strings.Repeat("9", 64))})
	if err != nil || len(xorbs) != 1 || xorbs[x].Chunks[0].Size != 100 || xorbs[x].BlobDigest != digest("a") {
		t.Errorf("xorbs = %+v, %v", xorbs, err)
	}
	missing := XetFile{Hash: XetHash(strings.Repeat("3", 64)), Digest: digest("g"), Size: 1, Terms: []XetTerm{{Xorb: XetHash(strings.Repeat("9", 64)), End: 1, Size: 1}}}
	if err := db.SaveXetFiles(ctx, bs.ID, []NewXetFile{{XetFile: missing}}); !errors.Is(err, ErrMissingContent) {
		t.Errorf("Xet file of a xorb never uploaded = %v, want ErrMissingContent", err)
	}
	// Two files of a shard, one given twice: each recorded once, with the xorbs it reads.
	second := XetFile{Hash: XetHash(strings.Repeat("4", 64)), Digest: digest("h"), Size: 100, Terms: []XetTerm{{Xorb: x, Start: 0, End: 1, Size: 100}}}
	if err := db.SaveXetFiles(ctx, bs.ID, []NewXetFile{{XetFile: f}, {XetFile: second}, {XetFile: second}}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.XetFileOf(ctx, bs.ID, digest("h")); err != nil || got.Hash != second.Hash || len(got.Terms) != 1 || got.Terms[0].Xorb != x {
		t.Errorf("second file of the batch = %+v, %v", got, err)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM xet_files WHERE hash = $1`, string(second.Hash)).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("rows of the file given twice = %d, %v; want 1", rows, err)
	}
}

func TestThePurgeKeepsWhatAnOldRevisionOrAXetFileNeedsAndReclaimsTheRest(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	received(t, db, repo, digest("a"))
	kept, dropped := XetHash(strings.Repeat("1", 64)), XetHash(strings.Repeat("3", 64))
	xetFile(t, db, bs.ID, kept, digest("b"), XetHash(strings.Repeat("2", 64)), digest("c"))
	xetFile(t, db, bs.ID, dropped, digest("d"), XetHash(strings.Repeat("4", 64)), digest("e"))
	if err := db.RecordUpload(ctx, repo.ID, digest("c")); err != nil {
		t.Fatal(err)
	}
	in := CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "small", Digest: digest("a"), Size: 1}, {Path: "large", Digest: digest("c"), Size: 100}}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	// The head no longer holds them: only the first revision does.
	in.Hash, in.Create, in.Changes = strings.Repeat("2", 40), false, []FileChange{{Path: "small", Delete: true}, {Path: "large", Delete: true}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE blobs SET written_at = now() - interval '2 days'`, `UPDATE xet_files SET written_at = now() - interval '2 days'`,
		`UPDATE xet_xorbs SET written_at = now() - interval '2 days'`} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if got := purged(t, db, bs.ID); !slices.Equal(got, []blob.Digest{digest("d")}) {
		t.Errorf("purged = %v, want the blob of the xorb no file needs", got)
	}
	if _, err := db.XetFile(ctx, bs.ID, XetHash(strings.Repeat("4", 64))); !errors.Is(err, ErrNotFound) {
		t.Errorf("the Xet file no revision holds = %v, want it purged", err)
	}
	if f, err := db.XetFileOf(ctx, bs.ID, digest("c")); err != nil || f.Hash != XetHash(strings.Repeat("2", 64)) {
		t.Errorf("the Xet file an old revision holds = %+v, %v; want it kept", f, err)
	}
}

func TestUploadsAreSparedForADayWhateverTheGrace(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	xetFile(t, db, bs.ID, XetHash(strings.Repeat("1", 64)), digest("b"), XetHash(strings.Repeat("2", 64)), digest("c"))
	xetFile(t, db, bs.ID, XetHash(strings.Repeat("3", 64)), digest("d"), XetHash(strings.Repeat("4", 64)), digest("e"))
	received(t, db, repo, digest("f"))
	received(t, db, repo, digest("g"))
	for _, aged := range []struct {
		query    string
		d        blob.Digest
		interval string
	}{
		{`UPDATE xet_files SET written_at = now() - $1::interval WHERE digest = $2`, digest("c"), "23 hours"},
		{`UPDATE xet_files SET written_at = now() - $1::interval WHERE digest = $2`, digest("e"), "25 hours"},
		{`UPDATE revision_uploads SET received_at = now() - $1::interval WHERE digest = $2`, digest("f"), "23 hours"},
		{`UPDATE revision_uploads SET received_at = now() - $1::interval WHERE digest = $2`, digest("g"), "25 hours"},
	} {
		if _, err := db.pool.Exec(ctx, aged.query, aged.interval, aged.d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Minute, func(blob.Digest) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := db.XetFileOf(ctx, bs.ID, digest("c")); err != nil {
		t.Errorf("a Xet file 23 hours old, whose upload may still run = %v, want it kept", err)
	}
	if _, err := db.XetFileOf(ctx, bs.ID, digest("e")); !errors.Is(err, ErrNotFound) {
		t.Errorf("a Xet file 25 hours old that nothing holds = %v, want it purged", err)
	}
	rows, err := db.pool.Query(ctx, `SELECT digest FROM revision_uploads WHERE repository_id = $1 ORDER BY digest`, repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if uploads, err := pgx.CollectRows(rows, pgx.RowTo[blob.Digest]); err != nil || !slices.Equal(uploads, []blob.Digest{digest("f")}) {
		t.Errorf("uploads kept = %v, %v; want the one of 23 hours, the one of 25 forgotten", uploads, err)
	}
}

func TestACommitDeletingOnlyAFolderKeepsTheOtherFiles(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	received(t, db, repo, digest("a"))
	received(t, db, repo, digest("b"))
	in := CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "keep.txt", Digest: digest("a")}, {Path: "dir/x.bin", Digest: digest("b")}}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	in.Hash, in.Create, in.Changes = strings.Repeat("2", 40), false, []FileChange{{Path: "dir", DeleteFolder: true}}
	head, err := db.CommitRevision(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if files, err := db.RevisionFiles(ctx, head.ID, "", "", 100); err != nil || !slices.Equal(paths(files), []string{"keep.txt=a"}) {
		t.Errorf("files after deleting a folder only = %v, %v; want the file outside it", paths(files), err)
	}
}

func TestACommittedFileTakesTheSizeOfItsContent(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	received(t, db, repo, digest("a"))
	xetFile(t, db, bs.ID, XetHash(strings.Repeat("1", 64)), digest("b"), XetHash(strings.Repeat("2", 64)), digest("c"))
	if err := db.RecordUpload(ctx, repo.ID, digest("c")); err != nil {
		t.Fatal(err)
	}
	rev, err := db.CommitRevision(ctx, CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "blob", Digest: digest("a"), Size: 999}, {Path: "xet", Digest: digest("c"), Size: 999}}})
	if err != nil {
		t.Fatal(err)
	}
	files, err := db.RevisionFiles(ctx, rev.ID, "", "", 100)
	if err != nil || len(files) != 2 || files[0].Size != 1 || files[1].Size != 100 {
		t.Errorf("files = %+v, %v; want the sizes of their blob and of their Xet file, 1 and 100", files, err)
	}
}

func TestAXetFileWithoutTermsIsSavedWhateverItsFirstChunk(t *testing.T) {
	db, bs, _ := newDB(t)
	empty := XetFile{Hash: XetHash(strings.Repeat("5", 64)), Digest: digest("z")}
	if err := db.SaveXetFiles(context.Background(), bs.ID, []NewXetFile{{XetFile: empty, First: XetHash(strings.Repeat("e", 64))}}); err != nil {
		t.Fatalf("empty Xet file = %v", err)
	}
	if f, err := db.XetFileOf(context.Background(), bs.ID, digest("z")); err != nil || f.Hash != empty.Hash || len(f.Terms) != 0 {
		t.Errorf("empty Xet file read back = %+v, %v", f, err)
	}
}

func TestDeduplicationOnlyOffersXorbsTheCallerMayRead(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	mine := hubRepository(t, db, bs.ID, org, "mine")
	theirs := hubRepository(t, db, bs.ID, org, "theirs")
	x := XetHash(strings.Repeat("1", 64))
	xetFile(t, db, bs.ID, x, digest("b"), XetHash(strings.Repeat("2", 64)), digest("c"))
	if err := db.RecordUpload(ctx, theirs.ID, digest("c")); err != nil {
		t.Fatal(err)
	}
	in := CommitInput{Repository: theirs, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "large", Digest: digest("c"), Size: 100}}}
	if _, err := db.CommitRevision(ctx, in); err != nil {
		t.Fatal(err)
	}
	chunk := XetHash(strings.Repeat("e", 64))
	if xorbs, err := db.DedupXorbs(ctx, bs.ID, chunk, []int64{mine.ID}, 4); err != nil || len(xorbs) != 0 {
		t.Errorf("chunks offered to a reader of another repository = %v, %v; want none", xorbs, err)
	}
	if xorbs, err := db.DedupXorbs(ctx, bs.ID, chunk, []int64{mine.ID, theirs.ID}, 4); err != nil || len(xorbs) != 1 || xorbs[0].Hash != x {
		t.Errorf("chunks offered to a reader of the repository = %v, %v; want the xorb", xorbs, err)
	}
	if _, _, err := db.HeldXetFile(ctx, []Repository{mine}, XetHash(strings.Repeat("2", 64))); !errors.Is(err, ErrNotFound) {
		t.Errorf("file held through another repository = %v, want ErrNotFound", err)
	}
	if i, f, err := db.HeldXetFile(ctx, []Repository{mine, theirs}, XetHash(strings.Repeat("2", 64))); err != nil || i != 1 || f.Digest != digest("c") {
		t.Errorf("file held by the second repository = %d, %+v, %v; want it, from the second", i, f, err)
	}
}

func TestACommitNamesContentItsRepositoryReceivedOrItsCommitterMayReadOnly(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	secret := hubRepository(t, db, bs.ID, org, "secret")
	mine := hubRepository(t, db, bs.ID, org, "mine")
	received(t, db, secret, digest("a"))
	if _, err := db.CommitRevision(ctx, CommitInput{Repository: secret, Project: "models/acme/secret", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "weights", Digest: digest("a"), Size: 1}}}); err != nil {
		t.Fatal(err)
	}
	steal := CommitInput{Repository: mine, Project: "models/me/copy", Branch: "main", Hash: strings.Repeat("2", 40), Create: true,
		Changes: []FileChange{{Path: "weights", Digest: digest("a"), Size: 1}}}
	if _, err := db.CommitRevision(ctx, steal); !errors.Is(err, ErrMissingContent) {
		t.Errorf("commit naming content another repository holds = %v, want ErrMissingContent", err)
	}
	if held, err := db.Possessed(ctx, mine, []blob.Digest{digest("a")}, []int64{mine.ID}); err != nil || len(held) != 0 {
		t.Errorf("content of another repository said held = %v, %v", held, err)
	}
	if held, err := db.Possessed(ctx, secret, []blob.Digest{digest("a"), digest("b")}, nil); err != nil || !maps.Equal(held, map[blob.Digest]bool{digest("a"): true}) {
		t.Errorf("content held, of the content a repository received and of content never stored = %v, %v; want the first", held, err)
	}
	steal.Readable = []int64{mine.ID, secret.ID}
	if _, err := db.CommitRevision(ctx, steal); err != nil {
		t.Errorf("commit naming content a repository its committer reads holds = %v", err)
	}
}

func TestACommitChangingNothingReturnsItsHead(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	received(t, db, repo, digest("a"))
	in := CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Changes: []FileChange{{Path: "a", Digest: digest("a"), Size: 1}}}
	first, err := db.CommitRevision(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Hash, in.Create = strings.Repeat("2", 40), false
	in.Changes = append(in.Changes, FileChange{Path: "gone", Delete: true}, FileChange{Path: "none", DeleteFolder: true})
	again, err := db.CommitRevision(ctx, in)
	if err != nil || again.Hash != first.Hash {
		t.Errorf("commit of the same file and deletions of nothing = %+v, %v; want the head", again, err)
	}
	in.Changes = []FileChange{{Path: "a", Delete: true}}
	if gone, err := db.CommitRevision(ctx, in); err != nil || gone.Hash == first.Hash {
		t.Errorf("commit deleting a file = %+v, %v; want a new revision", gone, err)
	}
}

func TestAFileKeptAsXetCountsTheXorbsItReadsInTheStoredBytes(t *testing.T) {
	db, bs, org := newDB(t)
	ctx := context.Background()
	repo := hubRepository(t, db, bs.ID, org, "hub")
	xetFile(t, db, bs.ID, XetHash(strings.Repeat("1", 64)), digest("b"), XetHash(strings.Repeat("2", 64)), digest("c"))
	if err := db.RecordUpload(ctx, repo.ID, digest("c")); err != nil {
		t.Fatal(err)
	}
	// Two paths of the same content: one file, its xorb counted once.
	if _, err := db.CommitRevision(ctx, CommitInput{Repository: repo, Project: "models/acme/llm", Branch: "main", Hash: strings.Repeat("1", 40), Create: true,
		Mirror: "models/acme/llm/", Changes: []FileChange{{Path: "a", Digest: digest("c"), Size: 100}, {Path: "b", Digest: digest("c"), Size: 100}}}); err != nil {
		t.Fatal(err)
	}
	s, err := db.Stats(ctx, []int64{repo.ID})
	if err != nil || s.Assets != 2 || s.Bytes != 200 || s.Stored != 10 {
		t.Errorf("stats = %+v, %v; want 2 assets of 200 bytes, stored in the 10 bytes of their xorb", s, err)
	}
}
