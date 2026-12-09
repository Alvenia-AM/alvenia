// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/alvenia-am/alvenia/internal/blob"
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
// of a file store), then records it.
func (a *Admin) CreateBlobStore(
	ctx context.Context,
	spec meta.BlobStore,
) (meta.BlobStore, error) {
	if !ValidName(spec.Name) {
		return meta.BlobStore{}, Invalid("name %q must match %s", spec.Name, NamePattern)
	}
	if _, err := blob.Open(spec.Type, spec.Config); err != nil {
		return meta.BlobStore{}, Invalid("%v", err)
	}
	return a.db.CreateBlobStore(ctx, spec)
}

// UpdateS3BlobStore replaces the settings of the S3 store called name; the keys saying where its data lives
// (endpoint, bucket, prefix) are never touched, and a file store, whose only setting is its path, is refused.
func (a *Admin) UpdateS3BlobStore(
	ctx context.Context,
	name string,
	settings S3Settings,
) (meta.BlobStore, error) {
	s, err := a.db.BlobStoreByName(ctx, name)
	if err != nil {
		return meta.BlobStore{}, err
	}
	if s.Type != "s3" {
		return meta.BlobStore{}, Invalid("blob store %s is a %s store: only an s3 store has settings that may change", s.Name, s.Type)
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
	replace(config, "spool_dir", settings.SpoolDir)
	if settings.SecretKey != nil {
		config["secret_key"] = *settings.SecretKey
	}
	if s.Config, err = json.Marshal(config); err != nil {
		return meta.BlobStore{}, err
	}
	if _, err := blob.Open(s.Type, s.Config); err != nil {
		return meta.BlobStore{}, Invalid("%v", err)
	}
	return s, a.db.UpdateBlobStoreConfig(ctx, s.ID, s.Config)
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

// DeleteBlobStore removes the blob store called name; it is refused while a repository uses it, naming them,
// or while it holds a blob.
func (a *Admin) DeleteBlobStore(
	ctx context.Context,
	name string,
) error {
	s, err := a.db.BlobStoreByName(ctx, name)
	if err != nil {
		return err
	}
	err = a.db.DeleteBlobStore(ctx, s.ID)
	if !errors.Is(err, meta.ErrConflict) {
		return err
	}
	repos, err := a.db.Repositories(ctx)
	if err != nil {
		return err
	}
	var users []string
	for _, r := range repos {
		if r.BlobStoreID == s.ID {
			users = append(users, r.Name)
		}
	}
	if len(users) > 0 {
		return fmt.Errorf("%w: blob store %s is used by %s: delete these repositories first", meta.ErrConflict, name, strings.Join(users, ", "))
	}
	return fmt.Errorf("%w: blob store %s still holds blobs: the worker purges them once no file uses them", meta.ErrConflict, name)
}
