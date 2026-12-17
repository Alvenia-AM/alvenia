// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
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
	// Owner is the slug of the organization above that provides the store, of which only the name and type show;
	// empty for one of the organization's own, which also shows its location and usage.
	Owner string
	// Path is the directory of a file store; S3 is nil for one.
	Path  string
	S3    *s3View
	Usage meta.Usage
}

// Location says where the blobs live, for reading.
func (b blobStoreRow) Location() string {
	if b.S3 == nil {
		return b.Path
	}
	return strings.TrimSuffix(b.S3.Endpoint+"/"+b.S3.Bucket+"/"+b.S3.Prefix, "/")
}

// newBlobStoreRow describes s and what it holds.
func newBlobStoreRow(
	s meta.BlobStore,
	usage meta.Usage,
) (blobStoreRow, error) {
	row := blobStoreRow{Name: s.Name, Type: s.Type, Usage: usage}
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

// loadBlobStores describes the blob stores the organization's repositories may use: its own with where they live
// and what they hold, and by name and owner only those an organization above shares with it.
func (a *Admin) loadBlobStores(
	r *http.Request,
) (any, error) {
	ctx, o := r.Context(), org(r)
	page, err := a.ui.db.UsableBlobStoresPage(ctx, o.ID, queryOf(r), windowOf(r))
	if err != nil {
		return nil, err
	}
	stores := page.Rows
	var own []int64
	for _, s := range stores {
		if s.OrganizationID == o.ID {
			own = append(own, s.ID)
		}
	}
	usage, err := a.ui.db.BlobStoreUsage(ctx, own)
	if err != nil {
		return nil, err
	}
	rows := make([]blobStoreRow, 0, len(stores))
	for _, s := range stores {
		if s.OrganizationID != o.ID {
			rows = append(rows, blobStoreRow{Name: s.Name, Type: s.Type, Owner: s.Organization})
			continue
		}
		row, err := newBlobStoreRow(s, usage[s.ID])
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return newListData(r, page, rows, "count.blob-stores", blobStoresOf(r)), nil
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
	// Root is the directory a file store must be created in, the organization's folder of the blob root.
	Root string
	// FileStores tells whether this instance keeps files on its own disks.
	FileStores bool
	// Form is what a refused form sent, shown again but for the secret key.
	Form url.Values
}

// loadNewBlobStore reads the type chosen so far, file or s3, from the link or the form sent back.
func (a *Admin) loadNewBlobStore(
	r *http.Request,
) (any, error) {
	t := r.FormValue("type")
	// A copy without the secret key, so no page can show it back.
	data := newBlobStoreData{Form: maps.Clone(r.PostForm), Root: a.rules.BlobRoot(org(r)), FileStores: a.rules.FileStores()}
	data.Form.Del("secret_key")
	if t == "s3" || (t == "file" && data.FileStores) {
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
		_, err = a.rules.CreateBlobStore(r.Context(), org(r), meta.BlobStore{Name: name, Type: kind, Config: raw})
	}
	a.answer(w, r, err, blobStoresOf(r)+"/"+name, "created", "admin-blob-store-new", a.loadNewBlobStore)
}

// blobStoresOf is the list of the blob stores of the organization of r.
func blobStoresOf(
	r *http.Request,
) string {
	return orgBase(org(r).Slug) + "blob-stores"
}

// loadBlobStore reads the blob store the organization owns under the name in the path.
func (a *Admin) loadBlobStore(
	r *http.Request,
) (any, error) {
	ctx := r.Context()
	s, err := a.ui.db.BlobStoreByName(ctx, org(r).ID, r.PathValue("name"))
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
	row, err := newBlobStoreRow(s, usage[s.ID])
	if err != nil {
		return nil, err
	}
	data := blobStoreData{blobStoreRow: row, Users: users}
	if data.Sharing, err = a.rules.BlobStoreSharingOf(ctx, org(r), s.Name); err != nil {
		return nil, err
	}
	if data.Below, err = a.ui.db.OrganizationsBelow(ctx, org(r).ID); err != nil {
		return nil, err
	}
	return data, nil
}

// blobStoreData is the page of one blob store: its row, whom it serves below its organization, and the
// organizations it may be shared with.
type blobStoreData struct {
	blobStoreRow
	// Users are the repositories storing their files in it, of the organization or of one below.
	Users   []meta.Repository
	Sharing admin.BlobStoreSharing
	Below   []meta.Organization
}

// SharedWith reports whether the selected sharing names the organization slug.
func (d blobStoreData) SharedWith(
	slug string,
) bool {
	return slices.Contains(d.Sharing.Organizations, slug)
}

func (a *Admin) shareBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	name := r.PathValue("name")
	if err := r.ParseForm(); err != nil {
		a.ui.fail(w, r, err)
		return
	}
	sharing := meta.Sharing(r.PostFormValue("sharing"))
	var orgs []string
	if sharing == meta.SharingSelected {
		orgs = r.PostForm["organizations"]
	}
	result, err := a.rules.ShareBlobStore(r.Context(), org(r), name, sharing, orgs)
	done := "saved"
	if err == nil && len(result.Stranded) > 0 {
		done = "stranded"
	}
	a.answer(w, r, err, blobStoresOf(r)+"/"+name, done, "admin-blob-store", a.loadBlobStore)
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
	_, err := a.rules.UpdateS3BlobStore(r.Context(), org(r), name, admin.S3Settings{
		Region:    optional(r, "region"),
		AccessKey: optional(r, "access_key"),
		SecretKey: optional(r, "secret_key"),
		Insecure:  &insecure,
		SpoolDir:  optional(r, "spool_dir"),
	})
	a.answer(w, r, err, blobStoresOf(r)+"/"+name, "saved", "admin-blob-store", a.loadBlobStore)
}

func (a *Admin) deleteBlobStore(
	w http.ResponseWriter,
	r *http.Request,
) {
	err := a.rules.DeleteBlobStore(r.Context(), org(r), r.PathValue("name"))
	a.answer(w, r, err, blobStoresOf(r), "deleted", "admin-blob-store", a.loadBlobStore)
}
