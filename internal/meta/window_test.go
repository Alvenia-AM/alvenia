// SPDX-License-Identifier: EUPL-1.2

package meta

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestAWindowLandsOnAPageThatExistsAndCutsIt(t *testing.T) {
	items := make([]int, 12)
	for i := range items {
		items[i] = i + 1
	}
	for _, c := range []struct {
		name string
		page int
		want []int
		on   int
	}{
		{"the first page", 1, []int{1, 2, 3, 4, 5}, 1},
		{"the last, shorter page", 3, []int{11, 12}, 3},
		{"a page past the last, on the last", 9, []int{11, 12}, 3},
		{"a page before the first, on the first", -2, []int{1, 2, 3, 4, 5}, 1},
	} {
		got := Slice(items, Window{Page: c.page, Size: 5})
		if !slices.Equal(got.Rows, c.want) || got.Window.Page != c.on || got.Total != 12 {
			t.Errorf("%s = %v on page %d of %d rows, want %v on page %d", c.name, got.Rows, got.Window.Page, got.Total, c.want, c.on)
		}
	}
	if empty := Slice([]int(nil), Window{Page: 4, Size: 5}); len(empty.Rows) != 0 || empty.Window.Page != 1 || empty.Window.Pages(0) != 1 {
		t.Errorf("an empty list = %+v, want its single empty page", empty)
	}
	if zero := Slice(items, Window{Page: 2, Size: 0}); !slices.Equal(zero.Rows, []int{2}) || zero.Window.Pages(12) != 12 {
		t.Errorf("a window of no row = %+v, want pages of one row", zero)
	}
}

func TestRepositoriesArePagedAndFilteredByTheDatabase(t *testing.T) {
	db, bs, orgID := newDB(t)
	ctx := context.Background()
	for i := range 12 {
		kind := Hosted
		if i%3 == 0 {
			kind = Proxy
		}
		r := Repository{OrganizationID: orgID, Name: fmt.Sprintf("repo-%02d", i), Format: "raw", Type: kind, BlobStoreID: bs.ID}
		if kind == Proxy {
			r.RemoteURL = "https://example.org/"
		}
		if _, err := db.CreateRepository(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	names := func(p Page[Repository]) []string {
		var n []string
		for _, r := range p.Rows {
			n = append(n, r.Name)
		}
		return n
	}
	page, err := db.RepositoriesPage(ctx, orgID, RepositoryFilter{}, Window{Page: 3, Size: 5})
	if err != nil || page.Total != 12 || !slices.Equal(names(page), []string{"repo-10", "repo-11"}) {
		t.Errorf("page 3 by 5 = %v of %d, %v; want repo-10 and repo-11 of 12", names(page), page.Total, err)
	}
	// Past the last page: the last one, with the rows a filter keeps over the whole list.
	page, err = db.RepositoriesPage(ctx, orgID, RepositoryFilter{Name: "PO-1", Type: string(Hosted)}, Window{Page: 7, Size: 2})
	if err != nil || page.Total != 2 || page.Window.Page != 1 || !slices.Equal(names(page), []string{"repo-10", "repo-11"}) {
		t.Errorf("hosted named PO-1, page 7 by 2 = %v of %d on page %d, %v; want repo-10 and repo-11 on page 1", names(page), page.Total, page.Window.Page, err)
	}
	page, err = db.RepositoriesPage(ctx, orgID, RepositoryFilter{Format: "npm"}, Window{Page: 1, Size: 5})
	if err != nil || page.Total != 0 || len(page.Rows) != 0 {
		t.Errorf("npm repositories = %v of %d, %v; want none", names(page), page.Total, err)
	}
}

func TestUsableBlobStoresArePagedAndFilteredByTheDatabase(t *testing.T) {
	db, _, orgID := newDB(t)
	ctx := context.Background()
	for _, name := range []string{"archive", "cache", "data"} {
		if _, err := db.CreateBlobStore(ctx, BlobStore{OrganizationID: orgID, Name: name, Type: "file", Config: []byte(`{"path": "/` + name + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := db.UsableBlobStoresPage(ctx, orgID, "", Window{Page: 2, Size: 3})
	if err != nil || page.Total != 4 || len(page.Rows) != 1 || page.Rows[0].Name != "default" {
		t.Fatalf("page 2 by 3 = %+v, %v; want default alone of 4", page, err)
	}
	if string(page.Rows[0].Config) != `{"path": "/data"}` {
		t.Errorf("default's configuration on its page = %s, want it opened", page.Rows[0].Config)
	}
	page, err = db.UsableBlobStoresPage(ctx, orgID, "a", Window{Page: 1, Size: 2})
	if err != nil || page.Total != 4 || len(page.Rows) != 2 || page.Rows[0].Name != "archive" || page.Rows[1].Name != "cache" {
		t.Errorf("named with an a, page 1 by 2 = %+v, %v; want archive and cache of 4", page, err)
	}
	page, err = db.UsableBlobStoresPage(ctx, orgID, "CHE", Window{Page: 1, Size: 2})
	if err != nil || page.Total != 1 || page.Rows[0].Name != "cache" {
		t.Errorf("named with CHE = %+v, %v; want cache alone", page, err)
	}
}
