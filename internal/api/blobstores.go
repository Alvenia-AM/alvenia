// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// newBlobStore describes s by its type; the secret key never leaves the server once stored.
func newBlobStore(
	s meta.BlobStore,
) (BlobStore, error) {
	var out BlobStore
	var err error
	switch s.Type {
	case string(File):
		var config FileBlobStoreConfig
		if err := json.Unmarshal(s.Config, &config); err != nil {
			return BlobStore{}, err
		}
		err = out.FromFileBlobStore(FileBlobStore{Name: s.Name, Type: File, Config: config})
	case string(S3):
		var config S3BlobStoreConfig
		if err := json.Unmarshal(s.Config, &config); err != nil {
			return BlobStore{}, err
		}
		config.SecretKey = nil
		err = out.FromS3BlobStore(S3BlobStore{Name: s.Name, Type: S3, Config: config})
	default:
		return BlobStore{}, fmt.Errorf("blob store %s has the unknown type %q", s.Name, s.Type)
	}
	// Filled before it is returned: in one return statement, Go does not order reading out and calling From.
	return out, err
}

// blobStoreSpec reads the blob store to create in one pass; its configuration is kept as sent, the contract having checked it.
func blobStoreSpec(
	body BlobStore,
) (meta.BlobStore, error) {
	raw, err := body.MarshalJSON()
	if err != nil {
		return meta.BlobStore{}, err
	}
	var sent struct {
		Name   string          `json:"name"`
		Type   string          `json:"type"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return meta.BlobStore{}, err
	}
	return meta.BlobStore{Name: sent.Name, Type: sent.Type, Config: sent.Config}, nil
}

func (a *API) ListBlobStores(
	ctx context.Context,
	_ ListBlobStoresRequestObject,
) (ListBlobStoresResponseObject, error) {
	stores, err := a.db.BlobStores(ctx)
	if err != nil {
		return nil, err
	}
	views := make(ListBlobStores200JSONResponse, 0, len(stores))
	for _, s := range stores {
		v, err := newBlobStore(s)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

func (a *API) CreateBlobStore(
	ctx context.Context,
	req CreateBlobStoreRequestObject,
) (CreateBlobStoreResponseObject, error) {
	spec, err := blobStoreSpec(*req.Body)
	if err != nil {
		return nil, err
	}
	if !admin.ValidName(spec.Name) {
		return nil, admin.Invalid("name %q must match %s", spec.Name, admin.NamePattern)
	}
	// Opening the store validates its configuration, and creates the directory of a file store.
	if _, err := blob.Open(spec.Type, spec.Config); err != nil {
		return nil, admin.Invalid("%v", err)
	}
	s, err := a.db.CreateBlobStore(ctx, spec)
	if err != nil {
		return nil, err
	}
	v, err := newBlobStore(s)
	if err != nil {
		return nil, err
	}
	return CreateBlobStore201JSONResponse(v), nil
}

func (a *API) GetBlobStore(
	ctx context.Context,
	req GetBlobStoreRequestObject,
) (GetBlobStoreResponseObject, error) {
	s, err := a.db.BlobStoreByName(ctx, req.Name)
	if err != nil {
		return nil, err
	}
	v, err := newBlobStore(s)
	if err != nil {
		return nil, err
	}
	return GetBlobStore200JSONResponse(v), nil
}

// UpdateBlobStore replaces the settings of an S3 store; the keys saying where its data lives are never touched.
func (a *API) UpdateBlobStore(
	ctx context.Context,
	req UpdateBlobStoreRequestObject,
) (UpdateBlobStoreResponseObject, error) {
	s, err := a.db.BlobStoreByName(ctx, req.Name)
	if err != nil {
		return nil, err
	}
	if s.Type != string(S3) {
		return nil, admin.Invalid("blob store %s is a %s store: only an s3 store has settings that may change", s.Name, s.Type)
	}
	// A map rather than blob.S3Config: the stored keys round-trip untouched, and no secret goes through a struct.
	var config map[string]any
	if err := json.Unmarshal(s.Config, &config); err != nil {
		return nil, err
	}
	if config == nil {
		config = map[string]any{}
	}
	body := req.Body
	replace(config, "region", body.Region)
	replace(config, "access_key", body.AccessKey)
	replace(config, "insecure", body.Insecure)
	replace(config, "spool_dir", body.SpoolDir)
	if body.SecretKey != nil {
		config["secret_key"] = *body.SecretKey
	}
	if s.Config, err = json.Marshal(config); err != nil {
		return nil, err
	}
	if _, err := blob.Open(s.Type, s.Config); err != nil {
		return nil, admin.Invalid("%v", err)
	}
	if err := a.db.UpdateBlobStoreConfig(ctx, s.ID, s.Config); err != nil {
		return nil, err
	}
	v, err := newBlobStore(s)
	if err != nil {
		return nil, err
	}
	return UpdateBlobStore200JSONResponse(v), nil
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

func (a *API) DeleteBlobStore(
	ctx context.Context,
	req DeleteBlobStoreRequestObject,
) (DeleteBlobStoreResponseObject, error) {
	s, err := a.db.BlobStoreByName(ctx, req.Name)
	if err != nil {
		return nil, err
	}
	if err := a.db.DeleteBlobStore(ctx, s.ID); err != nil {
		return nil, err
	}
	return DeleteBlobStore204Response{}, nil
}
