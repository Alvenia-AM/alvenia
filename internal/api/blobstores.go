// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// blobStores describes each of stores with what it holds.
func (a *API) blobStores(
	ctx context.Context,
	stores []meta.BlobStore,
) ([]BlobStore, error) {
	ids := make([]int64, 0, len(stores))
	for _, s := range stores {
		ids = append(ids, s.ID)
	}
	usage, err := a.db.BlobStoreUsage(ctx, ids)
	if err != nil {
		return nil, err
	}
	views := make([]BlobStore, 0, len(stores))
	for _, s := range stores {
		u := usage[s.ID]
		v, err := newBlobStore(s, BlobStoreUsage{BlobCount: u.Count, Size: u.Bytes})
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, nil
}

// newBlobStore describes s by its type; the secret key never leaves the server once stored.
func newBlobStore(
	s meta.BlobStore,
	usage BlobStoreUsage,
) (BlobStore, error) {
	var out BlobStore
	var err error
	switch s.Type {
	case string(File):
		var config FileBlobStoreConfig
		if err := json.Unmarshal(s.Config, &config); err != nil {
			return BlobStore{}, err
		}
		err = out.FromFileBlobStore(FileBlobStore{Name: s.Name, Type: File, Config: config, Usage: &usage})
	case string(S3):
		var config S3BlobStoreConfig
		if err := json.Unmarshal(s.Config, &config); err != nil {
			return BlobStore{}, err
		}
		config.SecretKey = nil
		err = out.FromS3BlobStore(S3BlobStore{Name: s.Name, Type: S3, Config: config, Usage: &usage})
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
	views, err := a.blobStores(ctx, stores)
	if err != nil {
		return nil, err
	}
	return ListBlobStores200JSONResponse(views), nil
}

// blobStore describes s with what it holds.
func (a *API) blobStore(
	ctx context.Context,
	s meta.BlobStore,
) (BlobStore, error) {
	views, err := a.blobStores(ctx, []meta.BlobStore{s})
	if err != nil {
		return BlobStore{}, err
	}
	return views[0], nil
}

func (a *API) CreateBlobStore(
	ctx context.Context,
	req CreateBlobStoreRequestObject,
) (CreateBlobStoreResponseObject, error) {
	spec, err := blobStoreSpec(*req.Body)
	if err != nil {
		return nil, err
	}
	s, err := a.admin.CreateBlobStore(ctx, spec)
	if err != nil {
		return nil, err
	}
	v, err := a.blobStore(ctx, s)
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
	v, err := a.blobStore(ctx, s)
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
	body := req.Body
	s, err := a.admin.UpdateS3BlobStore(ctx, req.Name, admin.S3Settings{
		Region:    body.Region,
		AccessKey: body.AccessKey,
		SecretKey: body.SecretKey,
		Insecure:  body.Insecure,
		SpoolDir:  body.SpoolDir,
	})
	if err != nil {
		return nil, err
	}
	v, err := a.blobStore(ctx, s)
	if err != nil {
		return nil, err
	}
	return UpdateBlobStore200JSONResponse(v), nil
}

func (a *API) DeleteBlobStore(
	ctx context.Context,
	req DeleteBlobStoreRequestObject,
) (DeleteBlobStoreResponseObject, error) {
	if err := a.admin.DeleteBlobStore(ctx, req.Name); err != nil {
		return nil, err
	}
	return DeleteBlobStore204Response{}, nil
}
