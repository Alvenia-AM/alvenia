// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// S3Settings is what may change on an S3 blob store; a nil field is removed, except SecretKey, kept when nil.
type S3Settings struct {
	Region    *string
	AccessKey *string
	SecretKey *string
	Insecure  *bool
	SpoolDir  *string
}

// CreateBlobStore checks the name, opens the store to validate its configuration (which creates the directory
// of a file store), then records it as one of org.
func (a *Admin) CreateBlobStore(
	ctx context.Context,
	org meta.Organization,
	spec meta.BlobStore,
) (meta.BlobStore, error) {
	if !ValidName(spec.Name) {
		return meta.BlobStore{}, Invalid("refusal.blob-store.name-pattern", "Name", spec.Name, "Pattern", NamePattern)
	}
	spec.OrganizationID = org.ID
	// Each type opened on its own, so a configuration meant for S3 never reaches the file system.
	var err error
	switch spec.Type {
	case "file":
		if !a.storage.FileStores {
			return meta.BlobStore{}, Invalid("refusal.blob-store.no-file-stores")
		}
		// Only the configuration rebuilt inside the root is opened and stored, never the one received.
		config, rootErr := a.underRoot(org, spec.Config)
		if rootErr != nil {
			return meta.BlobStore{}, rootErr
		}
		_, err = blob.OpenFile(config)
		spec.Config = config
	case "s3":
		config, rootErr := a.spoolUnderRoot(org, spec.Config)
		if rootErr != nil {
			return meta.BlobStore{}, rootErr
		}
		_, err = blob.OpenS3(config)
		spec.Config = config
	default:
		return meta.BlobStore{}, Invalid("refusal.blob-store.unknown-type", "Type", spec.Type)
	}
	if err != nil {
		return meta.BlobStore{}, Invalid("refusal.blob-store.configuration", "Detail", err.Error())
	}
	return a.db.CreateBlobStore(ctx, spec)
}

// FileStores reports whether blob stores of type file may be created.
func (a *Admin) FileStores() bool {
	return a.storage.FileStores
}

// BlobRoot is the directory the file blob stores of org are created in.
func (a *Admin) BlobRoot(
	org meta.Organization,
) string {
	return filepath.Join(a.storage.Root, org.Slug)
}

// inRoot keeps a directory Alvenia writes to inside the folder of org under the blob root, so an administrator
// can make it write neither anywhere on the server nor in another organization's folder; a relative path is
// taken from that folder. It returns the cleaned absolute path.
func (a *Admin) inRoot(
	org meta.Organization,
	path string,
) (string, error) {
	// Without an absolute root, every path would pass: none is accepted at all.
	if !filepath.IsAbs(a.storage.Root) {
		return "", Invalid("refusal.blob-store.no-root")
	}
	root := a.BlobRoot(org)
	p := filepath.Clean(path)
	inside := p != ".." && !strings.HasPrefix(p, ".."+string(filepath.Separator))
	if filepath.IsAbs(p) {
		var rel string
		rel, inside = strings.CutPrefix(p, root)
		inside = inside && (rel == "" || rel[0] == filepath.Separator)
		p = rel
	}
	if !inside {
		return "", Invalid("refusal.blob-store.outside-root", "Path", path, "Root", root, "Slug", org.Slug)
	}
	// Cleaned from a leading slash, what is left of the path cannot climb above the folder.
	return filepath.Join(root, filepath.Clean("/"+p)), nil
}

// underRoot rebuilds the configuration of a file blob store from its path alone, kept inside the folder of org.
func (a *Admin) underRoot(
	org meta.Organization,
	config []byte,
) ([]byte, error) {
	var file blob.FileConfig
	if err := json.Unmarshal(config, &file); err != nil {
		return nil, Invalid("refusal.blob-store.file-config", "Detail", err.Error())
	}
	if file.Path == "" {
		return nil, Invalid("refusal.blob-store.file-path-required")
	}
	p, err := a.inRoot(org, file.Path)
	if err != nil {
		return nil, err
	}
	return json.Marshal(blob.FileConfig{Path: p})
}

// spoolUnderRoot keeps the spool directory of an S3 configuration, when it has one, inside the folder of org.
func (a *Admin) spoolUnderRoot(
	org meta.Organization,
	config []byte,
) ([]byte, error) {
	var settings map[string]any
	if err := json.Unmarshal(config, &settings); err != nil {
		return nil, Invalid("refusal.blob-store.s3-config", "Detail", err.Error())
	}
	// Decoding into blob.S3Config ignores the case of a key: "Spool_Dir" would reach it past this check.
	for k := range settings {
		if k != "spool_dir" && strings.EqualFold(k, "spool_dir") {
			return nil, Invalid("refusal.blob-store.s3-spool-key", "Key", k)
		}
	}
	spool, _ := settings["spool_dir"].(string)
	p, err := a.spoolDir(org, spool)
	if err != nil || p == nil {
		return config, err
	}
	settings["spool_dir"] = *p
	return json.Marshal(settings)
}

// spoolDir is where an S3 store of org spools its uploads: nil for an empty spool, which is the system temporary
// directory, else the directory kept inside the folder of org.
func (a *Admin) spoolDir(
	org meta.Organization,
	spool string,
) (*string, error) {
	if spool == "" {
		return nil, nil
	}
	p, err := a.inRoot(org, spool)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// UpdateS3BlobStore replaces the settings of the S3 store org owns under name; the keys saying where its data lives
// (endpoint, bucket, prefix) are never touched, and a file store, whose only setting is its path, is refused.
func (a *Admin) UpdateS3BlobStore(
	ctx context.Context,
	org meta.Organization,
	name string,
	settings S3Settings,
) (meta.BlobStore, error) {
	s, err := a.db.BlobStoreByName(ctx, org.ID, name)
	if err != nil {
		return meta.BlobStore{}, err
	}
	if s.Type != "s3" {
		return meta.BlobStore{}, Invalid("refusal.blob-store.settings-s3-only", "Name", s.Name, "Type", s.Type)
	}
	// A map rather than blob.S3Config: the stored keys round-trip untouched.
	var config map[string]any
	if err := json.Unmarshal(s.Config, &config); err != nil {
		return meta.BlobStore{}, err
	}
	if config == nil {
		config = map[string]any{}
	}
	replace(config, "region", settings.Region)
	replace(config, "access_key", settings.AccessKey)
	replace(config, "insecure", settings.Insecure)
	var spool *string
	if settings.SpoolDir != nil {
		if spool, err = a.spoolDir(org, *settings.SpoolDir); err != nil {
			return meta.BlobStore{}, err
		}
	}
	replace(config, "spool_dir", spool)
	if settings.SecretKey != nil {
		config["secret_key"] = *settings.SecretKey
	}
	if s.Config, err = json.Marshal(config); err != nil {
		return meta.BlobStore{}, err
	}
	if _, err := blob.OpenS3(s.Config); err != nil {
		return meta.BlobStore{}, Invalid("refusal.blob-store.configuration", "Detail", err.Error())
	}
	if err := a.db.UpdateBlobStoreConfig(ctx, s.ID, s.Config); err != nil {
		return meta.BlobStore{}, err
	}
	return s, nil
}

// replace sets key to what v points to, or removes it when the setting was left out.
func replace[T any](
	config map[string]any,
	key string,
	v *T,
) {
	if v == nil {
		delete(config, key)
		return
	}
	config[key] = *v
}

// BlobStoreSharing is which organizations below its owner a blob store serves, and the repositories left in it
// without leave.
type BlobStoreSharing struct {
	Sharing meta.Sharing
	// Organizations are the slugs chosen when Sharing is meta.SharingSelected.
	Organizations []string
	// Stranded are the repositories that still store in it though their organization may no longer use it:
	// withdrawing a share keeps them working, and they are told here.
	Stranded []meta.Repository
}

// BlobStoreSharingOf reads the sharing of the blob store org owns under name.
func (a *Admin) BlobStoreSharingOf(
	ctx context.Context,
	org meta.Organization,
	name string,
) (BlobStoreSharing, error) {
	s, err := a.db.BlobStoreByName(ctx, org.ID, name)
	if err != nil {
		return BlobStoreSharing{}, err
	}
	return a.sharingOf(ctx, s)
}

func (a *Admin) sharingOf(
	ctx context.Context,
	s meta.BlobStore,
) (BlobStoreSharing, error) {
	shared, err := a.db.BlobStoreShares(ctx, s.ID)
	if err != nil {
		return BlobStoreSharing{}, err
	}
	stranded, err := a.db.StrandedRepositories(ctx, s.ID)
	if err != nil {
		return BlobStoreSharing{}, err
	}
	return BlobStoreSharing{Sharing: s.Sharing, Organizations: shared, Stranded: stranded}, nil
}

// ShareBlobStore sets which organizations below org the blob store it owns under name serves: none, all, or those
// chosen, each among the organizations below org. A withdrawn share is accepted; the repositories it leaves in the
// store are told in the result.
func (a *Admin) ShareBlobStore(
	ctx context.Context,
	org meta.Organization,
	name string,
	sharing meta.Sharing,
	organizations []string,
) (BlobStoreSharing, error) {
	s, err := a.db.BlobStoreByName(ctx, org.ID, name)
	if err != nil {
		return BlobStoreSharing{}, err
	}
	switch sharing {
	case meta.SharingNone, meta.SharingAll:
		if len(organizations) > 0 {
			return BlobStoreSharing{}, Invalid("refusal.sharing.organizations-selected-only", "Selected", meta.SharingSelected)
		}
	case meta.SharingSelected:
		if len(organizations) == 0 {
			return BlobStoreSharing{}, Invalid("refusal.sharing.selected-needs-organization", "Selected", meta.SharingSelected)
		}
	default:
		return BlobStoreSharing{}, Invalid("refusal.sharing.unknown", "None", meta.SharingNone, "All", meta.SharingAll, "Selected", meta.SharingSelected)
	}
	below, err := a.db.OrganizationsBelow(ctx, org.ID)
	if err != nil {
		return BlobStoreSharing{}, err
	}
	bySlug := make(map[string]int64, len(below))
	for _, o := range below {
		bySlug[o.Slug] = o.ID
	}
	var ids []int64
	for _, slug := range organizations {
		id, ok := bySlug[slug]
		if !ok {
			return BlobStoreSharing{}, Invalid("refusal.sharing.not-below", "Slug", slug, "Owner", org.Slug)
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if err := a.db.SetBlobStoreSharing(ctx, s.ID, sharing, ids); err != nil {
		return BlobStoreSharing{}, err
	}
	s.Sharing = sharing
	return a.sharingOf(ctx, s)
}

// DeleteBlobStore removes the blob store org owns under name; it is refused while a repository uses it, of org or
// of one below, naming them, or while it holds a blob.
func (a *Admin) DeleteBlobStore(
	ctx context.Context,
	org meta.Organization,
	name string,
) error {
	s, err := a.db.BlobStoreByName(ctx, org.ID, name)
	if err != nil {
		return err
	}
	err = a.db.DeleteBlobStore(ctx, s.ID)
	if !errors.Is(err, meta.ErrConflict) {
		return err
	}
	users, err := a.db.RepositoriesIn(ctx, s.ID)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		names := make([]string, len(users))
		for i, u := range users {
			names[i] = u.QualifiedName()
		}
		return i18n.NewError(meta.ErrConflict, "refusal.blob-store.used", "Name", name, "Repositories", strings.Join(names, ", "))
	}
	return i18n.NewError(meta.ErrConflict, "refusal.blob-store.holds-blobs", "Name", name)
}
