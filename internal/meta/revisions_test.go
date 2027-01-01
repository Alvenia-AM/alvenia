// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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

// received stores the blob of d as an upload to repo does, for a commit of repo to name.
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
	in.Hash, in.Branch, in.Mirror = strings.Repeat("3", 40), "main", ""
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
	if err := db.SaveXetFile(ctx, store, XetFile{Hash: file, Digest: d, Size: 100, Terms: []XetTerm{{Xorb: x, Start: 0, End: 1, Size: 100}}}, XetHash(strings.Repeat("e", 64))); err != nil {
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
	if err := db.SaveXetFile(ctx, bs.ID, missing, ""); !errors.Is(err, ErrMissingContent) {
		t.Errorf("Xet file of a xorb never uploaded = %v, want ErrMissingContent", err)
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

func TestXetRecordsAreSparedForADayWhateverTheGrace(t *testing.T) {
	db, bs, _ := newDB(t)
	ctx := context.Background()
	xetFile(t, db, bs.ID, XetHash(strings.Repeat("1", 64)), digest("b"), XetHash(strings.Repeat("2", 64)), digest("c"))
	if _, err := db.pool.Exec(ctx, `UPDATE xet_files SET written_at = now() - interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PurgeOrphanBlobs(ctx, bs.ID, time.Hour, func(blob.Digest) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := db.XetFileOf(ctx, bs.ID, digest("c")); err != nil {
		t.Errorf("a Xet file two hours old, whose upload may still run = %v, want it kept", err)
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
	if ok, err := db.XetFileReadable(ctx, bs.ID, XetHash(strings.Repeat("2", 64)), []int64{mine.ID}); err != nil || ok {
		t.Errorf("file readable through another repository = %v, %v", ok, err)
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
	if ok, err := db.Possesses(ctx, mine, digest("a"), []int64{mine.ID}); err != nil || ok {
		t.Errorf("content of another repository said held = %v, %v", ok, err)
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
