// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// ErrMissingContent refuses a revision naming content that was not uploaded first.
var ErrMissingContent = meta.ErrMissingContent

// CommitRequest is a commit of a project, such as a Hugging Face model, on one of its branches.
type CommitRequest struct {
	Project string
	Branch  string
	Message string
	// Parent, when set, is the head the commit was prepared on: another head refuses it with ErrConflict.
	Parent string
	// Create lets the commit start the branch of a project without revisions.
	Create  bool
	Changes []meta.FileChange
	// Mirror, when set, keeps the branch's files as the assets under it, for the pages, the search and the stats.
	Mirror string
	// Readable are the repositories the committer may read: a file names content the repository received, or that
	// one of them holds, never content it only knows the SHA-256 of.
	Readable []int64
}

// Commit records a revision of a project in repo, a hosted repository: the files of its branch's head with the
// changes applied, each naming content uploaded first. Its hash, 40 hex digits as a Git commit's, is unique to
// its parent, its changes and the moment it is made; the project is part of a revision's key already.
func (s *Service) Commit(
	ctx context.Context,
	repo meta.Repository,
	req CommitRequest,
) (meta.Revision, error) {
	if repo.Type != meta.Hosted {
		return meta.Revision{}, fmt.Errorf("commit to %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	rev, err := s.db.CommitRevision(ctx, meta.CommitInput{
		Repository: repo, Project: req.Project, Branch: req.Branch, Hash: revisionHash(req, time.Now()), Message: req.Message,
		Parent: req.Parent, Create: req.Create, Changes: req.Changes, Mirror: req.Mirror, Readable: req.Readable,
	})
	if err != nil {
		return meta.Revision{}, notFoundOrConflict(err)
	}
	return rev, nil
}

// revisionHash derives the hash of the revision req makes at now.
func revisionHash(
	req CommitRequest,
	now time.Time,
) string {
	h := sha256.New()
	field := func(s string) {
		_ = binary.Write(h, binary.BigEndian, uint64(len(s)))
		_, _ = io.WriteString(h, s)
	}
	field(req.Parent)
	field(req.Message)
	_ = binary.Write(h, binary.BigEndian, now.UnixNano())
	changes := append([]meta.FileChange(nil), req.Changes...)
	sort.Slice(changes, func(i, j int) bool {
		return changes[i].Path < changes[j].Path
	})
	for _, c := range changes {
		field(c.Path)
		field(string(c.Digest))
		_ = binary.Write(h, binary.BigEndian, c.Size)
		_ = binary.Write(h, binary.BigEndian, c.Delete || c.DeleteFolder)
	}
	return hex.EncodeToString(h.Sum(nil))[:40]
}

// Revision returns the revision of project in repo that rev names: a hash, a branch or a tag.
func (s *Service) Revision(
	ctx context.Context,
	repo meta.Repository,
	project string,
	rev string,
) (meta.Revision, error) {
	r, err := s.db.ResolveRevision(ctx, repo.ID, project, rev)
	if errors.Is(err, meta.ErrNotFound) {
		return meta.Revision{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return r, err
}

// RevisionFiles lists the files of a revision under prefix, a folder ending in / or empty for all, in path order
// after the path after, at most limit.
func (s *Service) RevisionFiles(
	ctx context.Context,
	rev meta.Revision,
	prefix string,
	after string,
	limit int,
) ([]meta.RevisionFile, error) {
	return s.db.RevisionFiles(ctx, rev.ID, prefix, after, limit)
}

// RevisionFilesAt returns the files of a revision at paths, those it lacks left out.
func (s *Service) RevisionFilesAt(
	ctx context.Context,
	rev meta.Revision,
	paths []string,
) ([]meta.RevisionFile, error) {
	return s.db.RevisionFilesAt(ctx, rev.ID, paths)
}

// Refs lists the branches and tags of project in repo.
func (s *Service) Refs(
	ctx context.Context,
	repo meta.Repository,
	project string,
) ([]meta.Ref, error) {
	return s.db.Refs(ctx, repo.ID, project)
}

// SetRef points a branch or a tag of project in repo, a hosted repository, at the revision of hash; a tag never
// moves once made.
func (s *Service) SetRef(
	ctx context.Context,
	repo meta.Repository,
	project string,
	kind meta.RefKind,
	name string,
	hash string,
) error {
	if repo.Type != meta.Hosted {
		return fmt.Errorf("change the refs of %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	return notFoundOrConflict(s.db.SetRef(ctx, repo.ID, project, kind, name, hash))
}

// DeleteRef removes a branch or a tag of project in repo, a hosted repository.
func (s *Service) DeleteRef(
	ctx context.Context,
	repo meta.Repository,
	project string,
	kind meta.RefKind,
	name string,
) error {
	if repo.Type != meta.Hosted {
		return fmt.Errorf("change the refs of %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	return notFoundOrConflict(s.db.DeleteRef(ctx, repo.ID, project, kind, name))
}

func notFoundOrConflict(
	err error,
) error {
	switch {
	case errors.Is(err, meta.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	case errors.Is(err, meta.ErrConflict):
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

// PutContent stores r in the blob store of repo, recorded as received there for a revision to name, and returns
// it; content of another digest than want, when set, is not stored and refused with ErrDigestMismatch. Content a
// revision names within the purge's grace stays.
func (s *Service) PutContent(
	ctx context.Context,
	repo meta.Repository,
	r io.Reader,
	want blob.Digest,
) (blob.Info, error) {
	info, err := s.putBlob(ctx, repo, r, want)
	if err != nil {
		return blob.Info{}, err
	}
	return info, s.db.RecordUpload(ctx, repo.ID, info.Digest)
}

// Possesses reports whether a commit to repo may name content of digest its blob store holds: content the
// repository received, or that one of readable holds.
func (s *Service) Possesses(
	ctx context.Context,
	repo meta.Repository,
	digest blob.Digest,
	readable []int64,
) (bool, error) {
	return s.db.Possesses(ctx, repo, digest, readable)
}

// putBlob stores r in the blob store of repo, reserved so the purge spares it for its grace.
func (s *Service) putBlob(
	ctx context.Context,
	repo meta.Repository,
	r io.Reader,
	want blob.Digest,
) (blob.Info, error) {
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return blob.Info{}, err
	}
	info, err := st.Put(ctx, r, func(info blob.Info) error {
		if want != "" && info.Digest != want {
			return ErrDigestMismatch
		}
		return s.db.ReserveBlob(ctx, repo.BlobStoreID, info)
	})
	if err != nil {
		return blob.Info{}, fmt.Errorf("store content in %s: %w", repo.Name, err)
	}
	return info, nil
}

// OpenContent opens the content of digest in the blob store of repo: its blob, else the Xet file holding it,
// rebuilt from its xorbs as it is read.
func (s *Service) OpenContent(
	ctx context.Context,
	repo meta.Repository,
	digest blob.Digest,
) (io.ReadCloser, error) {
	st, err := s.store(ctx, repo.BlobStoreID)
	if err != nil {
		return nil, err
	}
	body, openErr := st.Open(ctx, digest)
	if !errors.Is(openErr, blob.ErrNotFound) {
		return body, openErr
	}
	// Content a record names but neither a blob nor a Xet file holds is lost, not missing: its error stays.
	f, err := s.db.XetFileOf(ctx, repo.BlobStoreID, digest)
	if errors.Is(err, meta.ErrNotFound) {
		return nil, openErr
	}
	if err != nil {
		return nil, err
	}
	return s.openXetFile(ctx, repo, f)
}

// ContentSize returns the size of the content of digest the blob store of repo holds, or ErrMissingContent.
func (s *Service) ContentSize(
	ctx context.Context,
	repo meta.Repository,
	digest blob.Digest,
) (int64, error) {
	return s.db.ContentSize(ctx, repo.BlobStoreID, digest)
}

// XetHashes returns, by digest, the Xet hash of each of digests the blob store of repo holds as a Xet file.
func (s *Service) XetHashes(
	ctx context.Context,
	repo meta.Repository,
	digests []blob.Digest,
) (map[blob.Digest]meta.XetHash, error) {
	return s.db.XetHashes(ctx, repo.BlobStoreID, digests)
}

// RecordRemoteRevision records, in repo, a proxy, a revision of project its remote has, with the files of it the
// proxy holds now, which its pages then show under mirror when set.
func (s *Service) RecordRemoteRevision(
	ctx context.Context,
	repo meta.Repository,
	project string,
	hash string,
	files []meta.RevisionFile,
	mirror string,
) (meta.Revision, error) {
	if repo.Type != meta.Proxy {
		return meta.Revision{}, fmt.Errorf("record a remote revision in %s repository %s: %w", repo.Type, repo.Name, ErrReadOnly)
	}
	return s.db.RecordRevision(ctx, repo, project, hash, files, mirror)
}
