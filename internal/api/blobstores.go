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
	owner := s.Organization
	switch s.Type {
	case string(FileBlobStoreTypeFile):
		var config FileBlobStoreConfig
		if err := json.Unmarshal(s.Config, &config); err != nil {
			return BlobStore{}, err
		}
		err = out.FromFileBlobStore(FileBlobStore{Name: s.Name, Type: FileBlobStoreTypeFile, Config: config, Organization: &owner, Usage: &usage})
	case string(S3BlobStoreTypeS3):
		var config S3BlobStoreConfig
		if err := json.Unmarshal(s.Config, &config); err != nil {
			return BlobStore{}, err
		}
		config.SecretKey = nil
		err = out.FromS3BlobStore(S3BlobStore{Name: s.Name, Type: S3BlobStoreTypeS3, Config: config, Organization: &owner, Usage: &usage})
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
	req ListBlobStoresRequestObject,
) (ListBlobStoresResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	stores, err := a.admin.UsableBlobStores(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	var own []int64
	for _, s := range stores {
		if s.OrganizationID == o.ID {
			own = append(own, s.ID)
		}
	}
	usage, err := a.db.BlobStoreUsage(ctx, own)
	if err != nil {
		return nil, err
	}
	views := make(ListBlobStores200JSONResponse, 0, len(stores))
	for _, s := range stores {
		owner := s.Organization
		v := BlobStoreSummary{Name: s.Name, Type: BlobStoreSummaryType(s.Type), Organization: &owner}
		if s.OrganizationID == o.ID {
			u := usage[s.ID]
			v.Usage = &BlobStoreUsage{BlobCount: u.Count, Size: u.Bytes}
		}
		views = append(views, v)
	}
	return views, nil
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
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	spec, err := blobStoreSpec(*req.Body)
	if err != nil {
		return nil, err
	}
	s, err := a.admin.CreateBlobStore(ctx, o, spec)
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
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	s, err := a.db.BlobStoreByName(ctx, o.ID, req.Name)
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
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	body := req.Body
	s, err := a.admin.UpdateS3BlobStore(ctx, o, req.Name, admin.S3Settings{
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
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := a.admin.DeleteBlobStore(ctx, o, req.Name); err != nil {
		return nil, err
	}
	return DeleteBlobStore204Response{}, nil
}

// newSharingState describes s, an empty list for none rather than null.
func newSharingState(
	s admin.BlobStoreSharing,
) BlobStoreSharingState {
	stillUsedBy := make([]string, len(s.Stranded))
	for i, r := range s.Stranded {
		stillUsedBy[i] = r.QualifiedName()
	}
	return BlobStoreSharingState{
		Sharing:       BlobStoreSharingStateSharing(s.Sharing),
		Organizations: append([]Name{}, s.Organizations...),
		StillUsedBy:   stillUsedBy,
	}
}

func (a *API) GetBlobStoreSharing(
	ctx context.Context,
	req GetBlobStoreSharingRequestObject,
) (GetBlobStoreSharingResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	s, err := a.admin.BlobStoreSharingOf(ctx, o, req.Name)
	if err != nil {
		return nil, err
	}
	return GetBlobStoreSharing200JSONResponse(newSharingState(s)), nil
}

func (a *API) SetBlobStoreSharing(
	ctx context.Context,
	req SetBlobStoreSharingRequestObject,
) (SetBlobStoreSharingResponseObject, error) {
	o, err := a.administered(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	var orgs []string
	if req.Body.Organizations != nil {
		orgs = *req.Body.Organizations
	}
	s, err := a.admin.ShareBlobStore(ctx, o, req.Name, meta.Sharing(req.Body.Sharing), orgs)
	if err != nil {
		return nil, err
	}
	return SetBlobStoreSharing200JSONResponse(newSharingState(s)), nil
}
