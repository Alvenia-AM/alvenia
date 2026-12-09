// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// s3View is the configuration of an S3 store the pages show; the secret key is never read into it.
type s3View struct {
	Endpoint  string `json:"endpoint"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	Region    string `json:"region"`
	AccessKey string `json:"access_key"`
	Insecure  bool   `json:"insecure"`
	SpoolDir  string `json:"spool_dir"`
}

// blobStoreRow is a blob store as the pages show it: where its data lives and what it holds.
type blobStoreRow struct {
	Name string
	Type string
	// Path is the directory of a file store; S3 is nil for one.
	Path  string
	S3    *s3View
	Usage meta.Usage
	// Users are the repositories storing their files in it.
	Users []string
}

// Location says where the blobs live, for reading.
func (b blobStoreRow) Location() string {
	if b.S3 == nil {
		return b.Path
	}
	return strings.TrimSuffix(b.S3.Endpoint+"/"+b.S3.Bucket+"/"+b.S3.Prefix, "/")
}

// newBlobStoreRow describes s, what it holds and the repositories using it.
func newBlobStoreRow(
	s meta.BlobStore,
	usage meta.Usage,
	users []string,
) (blobStoreRow, error) {
	row := blobStoreRow{Name: s.Name, Type: s.Type, Usage: usage, Users: users}
	var err error
	if s.Type == "s3" {
		row.S3 = &s3View{}
		err = json.Unmarshal(s.Config, row.S3)
	} else {
		var file struct {
			Path string `json:"path"`
		}
		err = json.Unmarshal(s.Config, &file)
		row.Path = file.Path
	}
	return row, err
}

// loadBlobStores describes every blob store with what it holds and the repositories using it.
func (a *Admin) loadBlobStores(
	r *http.Request,
) (any, error) {
	ctx := r.Context()
	stores, err := a.ui.db.BlobStores(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(stores))
	for _, s := range stores {
		ids = append(ids, s.ID)
	}
	usage, err := a.ui.db.BlobStoreUsage(ctx, ids)
	if err != nil {
		return nil, err
	}
	repos, err := a.ui.db.Repositories(ctx)
	if err != nil {
		return nil, err
	}
	users := map[int64][]string{}
	for _, repo := range repos {
		users[repo.BlobStoreID] = append(users[repo.BlobStoreID], repo.Name)
	}
	rows := make([]blobStoreRow, 0, len(stores))
	for _, s := range stores {
		row, err := newBlobStoreRow(s, usage[s.ID], users[s.ID])
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (a *Admin) blobStores(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-blob-stores", a.loadBlobStores, "")
}

// newBlobStoreData leads the creation in two steps: the type, then the settings.
type newBlobStoreData struct {
	Type string
	// Root is the directory a file store must be created in.
	Root string
	// Form is what a refused form sent, shown again but for the secret key.
	Form url.Values
}

// loadNewBlobStore reads the type chosen so far, file or s3, from the link or the form sent back.
func (a *Admin) loadNewBlobStore(
	r *http.Request,
) (any, error) {
	t := r.FormValue("type")
	// A copy without the secret key, so no page can show it back.
	data := newBlobStoreData{Form: maps.Clone(r.PostForm), Root: a.rules.BlobRoot()}
	data.Form.Del("secret_key")
	if t == "file" || t == "s3" {
		data.Type = t
	}
	return data, nil
}

func (a *Admin) newBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-blob-store-new", a.loadNewBlobStore, "")
}

func (a *Admin) createBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	name, kind := strings.TrimSpace(r.PostFormValue("name")), r.PostFormValue("type")
	// Only what was filled in, so the rules see a missing field as missing.
	config := map[string]any{}
	fields := []string{"path"}
	if kind == "s3" {
		fields = []string{"endpoint", "bucket", "region", "prefix", "access_key", "secret_key", "spool_dir"}
		config["insecure"] = r.PostFormValue("insecure") == "on"
	}
	for _, f := range fields {
		if v := strings.TrimSpace(r.PostFormValue(f)); v != "" {
			config[f] = v
		}
	}
	raw, err := json.Marshal(config)
	if err == nil {
		_, err = a.rules.CreateBlobStore(r.Context(), meta.BlobStore{Name: name, Type: kind, Config: raw})
	}
	a.answer(w, r, err, "/admin/blob-stores/"+name+"?done=created", "admin-blob-store-new", a.loadNewBlobStore)
}

// loadBlobStore reads the blob store named in the path.
func (a *Admin) loadBlobStore(
	r *http.Request,
) (any, error) {
	ctx := r.Context()
	s, err := a.ui.db.BlobStoreByName(ctx, r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	usage, err := a.ui.db.BlobStoreUsage(ctx, []int64{s.ID})
	if err != nil {
		return nil, err
	}
	users, err := a.ui.db.RepositoriesIn(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	return newBlobStoreRow(s, usage[s.ID], users)
}

func (a *Admin) blobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	a.show(w, r, http.StatusOK, "admin-blob-store", a.loadBlobStore, "")
}

// optional is what a field holds, or nil when it is left empty.
func optional(
	r *http.Request,
	field string,
) *string {
	v := strings.TrimSpace(r.PostFormValue(field))
	if v == "" {
		return nil
	}
	return &v
}

func (a *Admin) updateBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := r.PathValue("name")
	insecure := r.PostFormValue("insecure") == "on"
	_, err := a.rules.UpdateS3BlobStore(r.Context(), name, admin.S3Settings{
		Region:    optional(r, "region"),
		AccessKey: optional(r, "access_key"),
		SecretKey: optional(r, "secret_key"),
		Insecure:  &insecure,
		SpoolDir:  optional(r, "spool_dir"),
	})
	a.answer(w, r, err, "/admin/blob-stores/"+name+"?done=saved", "admin-blob-store", a.loadBlobStore)
}

func (a *Admin) deleteBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteBlobStore(r.Context(), r.PathValue("name"))
	a.answer(w, r, err, "/admin/blob-stores?done=deleted", "admin-blob-store", a.loadBlobStore)
}
