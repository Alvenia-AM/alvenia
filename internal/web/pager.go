// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// pageSize is how many rows a page of an administration list shows.
const pageSize = 25

// windowOf is the page the link asks for, the first when it names none or no number.
func windowOf(
	r *http.Request,
) meta.Window {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	return meta.Window{Page: page, Size: pageSize}
}

// queryOf is the search of the link, as it was typed.
func queryOf(
	r *http.Request,
) string {
	return strings.TrimSpace(r.URL.Query().Get("q"))
}

// nameFilter is the filter at the head of a list: where it sends the search, and the search as it was typed.
type nameFilter struct {
	Action string
	Query  string
}

// filterOf is the filter of the list at action, holding the search of the link.
func filterOf(
	r *http.Request,
	action string,
) nameFilter {
	return nameFilter{Action: action, Query: queryOf(r)}
}

// named keeps the items with a name holding query, whatever the case; all of them for an empty query. It filters
// the lists whose names are sealed in the database, which SQL cannot search.
func named[T any](
	items []T,
	query string,
	names func(T) []string,
) []T {
	if query == "" {
		return items
	}
	query = strings.ToLower(query)
	var kept []T
	for _, item := range items {
		if slices.ContainsFunc(names(item), func(n string) bool { return strings.Contains(strings.ToLower(n), query) }) {
			kept = append(kept, item)
		}
	}
	return kept
}

// listData is a page of a list, with its footer and the filter at its head.
type listData[T any] struct {
	Rows   []T
	Pager  pager
	Filter nameFilter
}

// newListData shows rows, the page of the list at action, counted in its footer by the message noun.
func newListData[T any, R any](
	r *http.Request,
	page meta.Page[T],
	rows []R,
	noun string,
	action string,
) listData[R] {
	return listData[R]{Rows: rows, Pager: newPager(r, page, noun), Filter: filterOf(r, action)}
}

// pager is the footer of a list: where its page lies among the rows, and the links to the pages around it, which
// keep the filters of the link.
type pager struct {
	window meta.Window
	Total  int
	// Noun is the id of the message that counts the rows, such as "count.users".
	Noun  string
	query url.Values
}

func newPager[T any](
	r *http.Request,
	page meta.Page[T],
	noun string,
) pager {
	return pager{window: page.Window, Total: page.Total, Noun: noun, query: r.URL.Query()}
}

func (p pager) Page() int {
	return p.window.Page
}

func (p pager) Pages() int {
	return p.window.Pages(p.Total)
}

// From is the position of the first row of the page, counted from 1.
func (p pager) From() int {
	return min(p.window.Offset()+1, p.Total)
}

// To is the position of the last row of the page.
func (p pager) To() int {
	return min(p.window.Offset()+p.window.Size, p.Total)
}

// Prev is the link to the page before, empty on the first.
func (p pager) Prev() string {
	if p.Page() <= 1 {
		return ""
	}
	return p.link(p.Page() - 1)
}

// Next is the link to the page after, empty on the last.
func (p pager) Next() string {
	if p.Page() >= p.Pages() {
		return ""
	}
	return p.link(p.Page() + 1)
}

func (p pager) link(
	page int,
) string {
	q := maps.Clone(p.query)
	q.Set("page", strconv.Itoa(page))
	return "?" + q.Encode()
}
