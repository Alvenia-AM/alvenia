// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// readableRepositories lists, by organization then name, the repositories the caller may read.
func (u *UI) readableRepositories(
	r *http.Request,
) ([]meta.Repository, []int64, error) {
	ids, err := u.auth.Readable(r.Context(), u.caller(r))
	if err != nil {
		return nil, nil, err
	}
	readable, err := u.db.RepositoriesByID(r.Context(), ids)
	if err != nil {
		return nil, nil, err
	}
	return readable, ids, nil
}

// repository finds the repository the path names by its organization and name.
func (u *UI) repository(
	r *http.Request,
) (meta.Repository, error) {
	o, err := u.db.OrganizationBySlug(r.Context(), r.PathValue("org"))
	if err != nil {
		return meta.Repository{}, err
	}
	return u.db.RepositoryByName(r.Context(), o.ID, r.PathValue("name"))
}

type homeData struct {
	Repositories []meta.Repository
	Base         string
	Stats        meta.Stats
	// Saved is what deduplication spares the blob stores, and SavedPercent its share of Stats.Bytes, unrounded.
	Saved        int64
	SavedPercent float64
	// Recent are the files added last, newest first.
	Recent []meta.Hit
}

// recentLimit is how many of the latest files the home page lists.
const recentLimit = 8

func (u *UI) repositories(
	w http.ResponseWriter,
	r *http.Request,
) {
	repos, ids, err := u.readableRepositories(r)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	data := homeData{Repositories: repos, Base: baseURL(r)}
	if data.Stats, err = u.db.Stats(r.Context(), ids); err != nil {
		u.fail(w, r, err)
		return
	}
	if data.Recent, err = u.db.RecentAssets(r.Context(), ids, recentLimit); err != nil {
		u.fail(w, r, err)
		return
	}
	data.Saved = data.Stats.Bytes - data.Stats.Stored
	if data.Stats.Bytes > 0 {
		data.SavedPercent = float64(data.Saved) * 100 / float64(data.Stats.Bytes)
	}
	u.render(w, r, http.StatusOK, "repositories", data)
}

// crumb is one link of the path above a browsed folder.
type crumb struct {
	Name string
	Href string
}

type browseData struct {
	Repository meta.Repository
	Prefix     string
	Crumbs     []crumb
	Entries    []meta.Entry
	Members    []meta.Repository
	Setup      setup
}

func (u *UI) browse(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()
	repo, err := u.repository(r)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	if err := u.auth.Authorize(r, repo, false); err != nil {
		u.fail(w, r, err)
		return
	}
	prefix := r.PathValue("path")
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		u.asset(w, r, repo, prefix)
		return
	}
	data := browseData{
		Repository: repo,
		Prefix:     prefix,
		Crumbs:     crumbs(repo, prefix),
		Setup:      clientSetup(baseURL(r), repo),
	}
	if repo.Type == meta.Group {
		data.Members, err = u.db.GroupMembers(ctx, repo.ID)
	} else {
		data.Entries, err = u.db.Children(ctx, repo.ID, prefix)
	}
	if err != nil {
		u.fail(w, r, err)
		return
	}
	u.render(w, r, http.StatusOK, "browse", data)
}

type assetData struct {
	Repository meta.Repository
	Asset      meta.Asset
	Name       string
	Crumbs     []crumb
	Download   string
	Component  *meta.ComponentKey
	Use        []snippet
}

// asset shows the file at path; a path that is no file is taken as a folder written without its slash.
func (u *UI) asset(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	path string,
) {
	ctx := r.Context()
	a, err := u.db.Asset(ctx, repo.ID, path)
	if errors.Is(err, meta.ErrNotFound) {
		// Not permanent: a file may be published at this path later.
		http.Redirect(w, r, browseRoot(repo)+escapePath(path)+"/", http.StatusFound)
		return
	}
	if err != nil {
		u.fail(w, r, err)
		return
	}
	dir, name := "", path
	if i := strings.LastIndex(path, "/"); i >= 0 {
		dir, name = path[:i+1], path[i+1:]
	}
	base := baseURL(r)
	data := assetData{
		Repository: repo,
		Asset:      a,
		Name:       name,
		Crumbs:     crumbs(repo, dir),
		Download:   base + core.Address(repo.Organization, repo.Name) + escapePath(path),
	}
	if a.ComponentID != 0 {
		var c meta.ComponentKey
		if c, err = u.db.Component(ctx, a.ComponentID); err != nil {
			u.fail(w, r, err)
			return
		}
		data.Component = &c
	}
	data.Use = versionSetup(base, repo, data.Component, data.Download)
	u.render(w, r, http.StatusOK, "asset", data)
}

// crumbs links every folder of prefix, the repository root first.
func crumbs(
	repo meta.Repository,
	prefix string,
) []crumb {
	out := []crumb{{Name: repo.Name, Href: browseRoot(repo)}}
	href := out[0].Href
	for seg := range strings.SplitSeq(strings.TrimSuffix(prefix, "/"), "/") {
		if seg == "" {
			continue
		}
		href += url.PathEscape(seg) + "/"
		out = append(out, crumb{Name: seg, Href: href})
	}
	return out
}

// browseRoot is the page of the root folder of repo.
func browseRoot(
	repo meta.Repository,
) string {
	return "/browse/" + repo.Organization + "/" + repo.Name + "/"
}

type searchData struct {
	Query string
	// Format narrows the search to the repositories of one format; empty searches them all.
	Format string
	// Formats are those of the repositories the caller may read, to choose Format from.
	Formats []string
	Hits    []meta.Hit
	// Searched is false until the query is long enough to run.
	Searched bool
}

// search renders the whole page; htmx keeps only the results block of it.
func (u *UI) search(
	w http.ResponseWriter,
	r *http.Request,
) {
	query := r.URL.Query()
	data := searchData{
		Query:  strings.TrimSpace(query.Get("q")),
		Format: query.Get("format"),
	}
	repos, _, err := u.readableRepositories(r)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	var ids []int64
	for _, repo := range repos {
		if !slices.Contains(data.Formats, repo.Format) {
			data.Formats = append(data.Formats, repo.Format)
		}
		if data.Format == "" || repo.Format == data.Format {
			ids = append(ids, repo.ID)
		}
	}
	slices.Sort(data.Formats)
	if len([]rune(data.Query)) >= 2 {
		if data.Hits, err = u.db.SearchAssets(r.Context(), data.Query, ids, searchLimit); err != nil {
			u.fail(w, r, err)
			return
		}
		data.Searched = true
	}
	u.render(w, r, http.StatusOK, "search", data)
}

func (u *UI) guide(
	w http.ResponseWriter,
	r *http.Request,
) {
	u.render(w, r, http.StatusOK, "guide", guideFormats(baseURL(r)))
}

type loginData struct {
	Next     string
	Username string
	Failed   bool
}

func (u *UI) loginPage(
	w http.ResponseWriter,
	r *http.Request,
) {
	u.render(w, r, http.StatusOK, "login", loginData{Next: safeNext(r.URL.Query().Get("next"))})
}

func (u *UI) login(
	w http.ResponseWriter,
	r *http.Request,
) {
	username := r.PostFormValue("username")
	next := safeNext(r.PostFormValue("next"))
	token, err := u.auth.Login(r.Context(), username, r.PostFormValue("password"))
	if err != nil {
		if !errors.Is(err, core.ErrUnauthenticated) {
			u.fail(w, r, err)
			return
		}
		u.render(w, r, http.StatusUnauthorized, "login", loginData{Next: next, Username: username, Failed: true})
		return
	}
	http.SetCookie(w, sessionCookie(token, int(auth.SessionTTL/time.Second)))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (u *UI) logout(
	w http.ResponseWriter,
	r *http.Request,
) {
	if c, err := r.Cookie(auth.SessionCookie); err == nil {
		if err := u.auth.Logout(r.Context(), c.Value); err != nil {
			u.fail(w, r, err)
			return
		}
	}
	http.SetCookie(w, sessionCookie("", -1))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
