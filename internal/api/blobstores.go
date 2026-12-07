// SPDX-License-Identifier: EUPL-1.2

package api

import (
	"encoding/json"
	"net/http"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/meta"
)

type blobStoreView struct {
	Name   string         `json:"name"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config"`
}

// secretFields never leave the server once stored.
var secretFields = []string{"secret_key"}

func newBlobStoreView(
	s meta.BlobStore,
) (blobStoreView, error) {
	var config map[string]any
	if err := json.Unmarshal(s.Config, &config); err != nil {
		return blobStoreView{}, err
	}
	for _, f := range secretFields {
		delete(config, f)
	}
	return blobStoreView{Name: s.Name, Type: s.Type, Config: config}, nil
}

func (a *API) listBlobStores(
	w http.ResponseWriter,
	r *http.Request,
) {
	stores, err := a.db.BlobStores(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	views := make([]blobStoreView, 0, len(stores))
	for _, s := range stores {
		v, err := newBlobStoreView(s)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		views = append(views, v)
	}
	a.reply(w, http.StatusOK, views)
}

type createBlobStoreRequest struct {
	Name   string          `json:"name"`
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config"`
}

func (a *API) createBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req createBlobStoreRequest
	if err := decode(r, &req); err != nil {
		a.fail(w, r, err)
		return
	}
	if !admin.ValidName(req.Name) {
		a.fail(w, r, admin.Invalid("name %q must match %s", req.Name, admin.NamePattern))
		return
	}
	// Opening the store validates its configuration, and creates the directory of a file store.
	if _, err := blob.Open(req.Type, req.Config); err != nil {
		a.fail(w, r, admin.Invalid("%v", err))
		return
	}
	s, err := a.db.CreateBlobStore(r.Context(), meta.BlobStore{Name: req.Name, Type: req.Type, Config: req.Config})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	v, err := newBlobStoreView(s)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, http.StatusCreated, v)
}
