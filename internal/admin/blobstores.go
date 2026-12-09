// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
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
	// Each type opened on its own, so a configuration meant for S3 never reaches the file system.
	var err error
	switch spec.Type {
	case "file":
		// Only the configuration rebuilt inside the root is opened and stored, never the one received.
		config, rootErr := a.underRoot(spec.Config)
		if rootErr != nil {
			return meta.BlobStore{}, rootErr
		}
		_, err = blob.OpenFile(config)
		spec.Config = config
	case "s3":
		config, rootErr := a.spoolUnderRoot(spec.Config)
		if rootErr != nil {
			return meta.BlobStore{}, rootErr
		}
		_, err = blob.OpenS3(config)
		spec.Config = config
	default:
		err = fmt.Errorf("unknown blob store type %q", spec.Type)
	}
	if err != nil {
		return meta.BlobStore{}, Invalid("%v", err)
	}
	return a.db.CreateBlobStore(ctx, spec)
}

// BlobRoot is the directory file blob stores are created in.
func (a *Admin) BlobRoot() string {
	return a.blobRoot
}

// inRoot keeps a directory Alvenia writes to inside the blob root, so an administrator cannot make it write
// anywhere on the server; a relative path is taken from the root. It returns the cleaned absolute path.
func (a *Admin) inRoot(
	path string,
) (string, error) {
	// Without an absolute root, every path would pass: none is accepted at all.
	if !filepath.IsAbs(a.blobRoot) {
		return "", Invalid("no blob root is set (ALVENIA_BLOB_ROOT): a directory to write to cannot be set")
	}
	p := filepath.Clean(path)
	inside := p != ".." && !strings.HasPrefix(p, ".."+string(filepath.Separator))
	if filepath.IsAbs(p) {
		var rel string
		rel, inside = strings.CutPrefix(p, a.blobRoot)
		inside = inside && (rel == "" || rel[0] == filepath.Separator)
		p = rel
	}
	if !inside {
		return "", Invalid("path %s must be in %s, the blob root (ALVENIA_BLOB_ROOT)", path, a.blobRoot)
	}
	// Cleaned from a leading slash, what is left of the path cannot climb above the root.
	return filepath.Join(a.blobRoot, filepath.Clean("/"+p)), nil
}

// underRoot rebuilds the configuration of a file blob store from its path alone, kept inside the blob root.
func (a *Admin) underRoot(
	config []byte,
) ([]byte, error) {
	var file blob.FileConfig
	if err := json.Unmarshal(config, &file); err != nil {
		return nil, Invalid("file blob store configuration: %v", err)
	}
	if file.Path == "" {
		return nil, Invalid("file blob store configuration: path is required")
	}
	p, err := a.inRoot(file.Path)
	if err != nil {
		return nil, err
	}
	return json.Marshal(blob.FileConfig{Path: p})
}

// spoolUnderRoot keeps the spool directory of an S3 configuration, when it has one, inside the blob root.
func (a *Admin) spoolUnderRoot(
	config []byte,
) ([]byte, error) {
	var settings map[string]any
	if err := json.Unmarshal(config, &settings); err != nil {
		return nil, Invalid("s3 blob store configuration: %v", err)
	}
	// Decoding into blob.S3Config ignores the case of a key: "Spool_Dir" would reach it past this check.
	for k := range settings {
		if k != "spool_dir" && strings.EqualFold(k, "spool_dir") {
			return nil, Invalid("s3 blob store configuration: unknown key %q, did you mean spool_dir", k)
		}
	}
	spool, _ := settings["spool_dir"].(string)
	p, err := a.spoolDir(spool)
	if err != nil || p == nil {
		return config, err
	}
	settings["spool_dir"] = *p
	return json.Marshal(settings)
}

// spoolDir is where an S3 store spools its uploads: nil for an empty spool, which is the system temporary
// directory, else the directory kept inside the blob root.
func (a *Admin) spoolDir(
	spool string,
) (*string, error) {
	if spool == "" {
		return nil, nil
	}
	p, err := a.inRoot(spool)
	if err != nil {
		return nil, err
	}
	return &p, nil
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
	var spool *string
	if settings.SpoolDir != nil {
		if spool, err = a.spoolDir(*settings.SpoolDir); err != nil {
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
		return meta.BlobStore{}, Invalid("%v", err)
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
	users, err := a.db.RepositoriesIn(ctx, s.ID)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		return fmt.Errorf("%w: blob store %s is used by %s: delete these repositories first", meta.ErrConflict, name, strings.Join(users, ", "))
	}
	return fmt.Errorf("%w: blob store %s still holds blobs: the worker purges them once no file uses them", meta.ErrConflict, name)
}
