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
