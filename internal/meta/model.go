// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/alvenia-am/alvenia/internal/blob"
)

var (
	// ErrNotFound is returned when a repository, asset or blob store does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict is returned when a write breaks a uniqueness or reference constraint.
	ErrConflict = errors.New("conflict")
	// ErrBlobPurged is returned when the orphan purge removed a blob between its reservation and its asset.
	ErrBlobPurged = errors.New("blob purged while it was stored")
	// ErrTooLarge is returned when a chunk would take an upload past its limit.
	ErrTooLarge = errors.New("upload too large")
	// ErrMissingContent is returned when a revision names content its blob store holds neither as a blob nor as
	// a Xet file.
	ErrMissingContent = errors.New("content not uploaded")
)

// RepositoryType says where a repository's content comes from.
type RepositoryType string

const (
	// Hosted repositories hold what clients publish to them.
	Hosted RepositoryType = "hosted"
	// Proxy repositories cache a remote repository.
	Proxy RepositoryType = "proxy"
	// Group repositories serve their members, first match wins.
	Group RepositoryType = "group"
)

// BlobStore is a configured storage backend.
type BlobStore struct {
	ID int64
	// OrganizationID owns the blob store, which serves its repositories and those of the organizations below it.
	OrganizationID int64
	// Organization is the slug of the owner, read with the blob store and never written.
	Organization string
	Name         string
	Type         string
	Config       json.RawMessage
	// Sharing says which organizations below the owner may use it.
	Sharing Sharing
}

// Sharing is which organizations below its owner a blob store serves.
type Sharing string

const (
	// SharingNone serves the owner's repositories only.
	SharingNone Sharing = "none"
	// SharingAll serves every organization below the owner.
	SharingAll Sharing = "all"
	// SharingSelected serves the organizations the owner chose, and those below them.
	SharingSelected Sharing = "selected"
)

// Organization isolates repositories and their members from those of other organizations; organizations form a tree.
type Organization struct {
	ID int64
	// Slug names the organization in the repository addresses, unique on the instance.
	Slug string
	Name string
	// ParentID is zero for a root organization.
	ParentID int64
	// Parent is the slug of the parent, read with the organization and never written; empty for a root.
	Parent string
}

// Repository is a hosted, proxy or group repository of one format, in one organization.
type Repository struct {
	ID             int64
	OrganizationID int64
	// Organization is the slug of the organization, read with the repository, never written.
	Organization string
	Name         string
	Format       string
	Type         RepositoryType
	// BlobStoreID is zero for a group.
	BlobStoreID int64
	// RemoteURL is set for a proxy only.
	RemoteURL      string
	MetadataMaxAge time.Duration
	// NotFoundCache is how long a proxy remembers a path its remote lacks; zero asks the remote every time.
	NotFoundCache time.Duration
	// RemoteAuth is the type of the credentials a proxy sends its remote, empty for none; read, never written.
	RemoteAuth string
	// RemoteCertificate describes the client certificate a proxy presents to its remote, nil for none; read,
	// never written.
	RemoteCertificate *CertificateInfo
	// AnonymousRead lets unauthenticated clients read the repository.
	AnonymousRead bool
	// CleanupUnusedDays deletes the assets unused for that many days; zero keeps them.
	CleanupUnusedDays int
	// MaxUploadBytes bounds an upload to a hosted repository; zero leaves the format's default.
	MaxUploadBytes int64
}

// QualifiedName names the repository on the instance, organization/repository, as the queries read it.
func (r Repository) QualifiedName() string {
	return r.Organization + "/" + r.Name
}

// ComponentKey identifies a component (a package version) inside a repository.
type ComponentKey struct {
	Namespace string
	Name      string
	Version   string
}

// Asset is one file of a repository, pointing at the blob holding its bytes.
type Asset struct {
	ID           int64
	RepositoryID int64
	ComponentID  int64
	Path         string
	Digest       blob.Digest
	Size         int64
	ContentType  string
	CreatedAt    time.Time
	VerifiedAt   time.Time
	// LastDownloadedAt is nil until the asset is first served; TouchDownload says how often it moves.
	LastDownloadedAt *time.Time
	// Attributes is the JSON the format's index says of the asset, nil when it says nothing.
	Attributes json.RawMessage
}

// Stats sums what a set of repositories holds.
type Stats struct {
	Assets int64
	// Bytes is the size of every asset, as clients see it.
	Bytes int64
	// Stored is the size of the distinct blobs behind them, what the blob stores really hold.
	Stored int64
}

// Usage is how many items a repository or a blob store holds (assets or blobs) and their size in bytes.
type Usage struct {
	Count int64
	Bytes int64
}
