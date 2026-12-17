// SPDX-License-Identifier: EUPL-1.2

package pypi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// filesHost is where pypi.org serves the files its pages link to.
	filesHost = "files.pythonhosted.org"
	// rootPath holds a proxy's copy of its remote's list of projects; a project name never starts with a dot.
	rootPath = simplePrefix + ".index"
	// metadataSuffix names the core metadata of a distribution, next to it (PEP 658).
	metadataSuffix = ".metadata"
	// jsonType and htmlType are the media types of the Simple API, version 1 (PEP 691).
	jsonType = "application/vnd.pypi.simple.v1+json"
	htmlType = "application/vnd.pypi.simple.v1+html"
)

func pagePath(
	project string,
) string {
	return simplePrefix + project
}

// distribution is a file a project page lists, with what PEP 503, 592, 658 and 714 say of it.
type distribution struct {
	Filename string
	// URL is the link as the page gives it, relative to the page, without its fragment.
	URL    string
	SHA256 string
	// RequiresPython is the specifier of the Python versions the file installs on, empty for any.
	RequiresPython string
	// Metadata is the data-core-metadata value, "sha256=<hex>" or "true", empty when the file has none served.
	Metadata string
	// Yanked is the reason a file is yanked, nil when it is not.
	Yanked *string
}

// parsePage reads the links of a Simple API page: the distributions of a project page, or the projects of the
// root page, each anchor's text being its name.
func parsePage(
	page io.Reader,
) ([]distribution, error) {
	var files []distribution
	z := xhtml.NewTokenizer(page)
	var current *distribution
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			if errors.Is(z.Err(), io.EOF) {
				return files, nil
			}
			return nil, fmt.Errorf("read the page: %w", z.Err())
		case xhtml.StartTagToken:
			if name, _ := z.TagName(); string(name) == "a" {
				current = anchor(z)
			}
		case xhtml.TextToken:
			if current != nil {
				current.Filename += string(z.Text())
			}
		case xhtml.EndTagToken:
			if name, _ := z.TagName(); string(name) == "a" && current != nil {
				current.Filename = strings.TrimSpace(current.Filename)
				files = append(files, *current)
				current = nil
			}
		}
	}
}

// anchor reads the attributes of an <a> tag.
func anchor(
	z *xhtml.Tokenizer,
) *distribution {
	d := &distribution{}
	dist := ""
	for {
		key, value, more := z.TagAttr()
		switch string(key) {
		case "href":
			link, fragment, _ := strings.Cut(string(value), "#")
			d.URL = link
			if hash, ok := strings.CutPrefix(fragment, "sha256="); ok {
				d.SHA256 = hash
			}
		case "data-requires-python":
			d.RequiresPython = string(value)
		case "data-core-metadata":
			d.Metadata = string(value)
		case "data-dist-info-metadata":
			dist = string(value)
		case "data-yanked":
			reason := string(value)
			d.Yanked = &reason
		}
		if !more {
			break
		}
	}
	// PEP 714 renamed the attribute; a page written before it has the old one only.
	if d.Metadata == "" {
		d.Metadata = dist
	}
	return d
}

// localURL makes a link to https://<host>/<path> the repository's own, ../../packages/<host>/<path> relative
// to /simple/<project>/, which the proxy fetches back from that host.
func localURL(
	link string,
) string {
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return link
	}
	return "../../" + packagesPrefix + u.Host + u.EscapedPath()
}

// format is the media type a client asks for: JSON when it prefers it, else HTML, as PEP 691 negotiates.
func format(
	r *http.Request,
) string {
	if f := r.URL.Query().Get("format"); f == jsonType || f == htmlType {
		return f
	}
	best, bestQ := "text/html", -1.0
	for _, item := range strings.Split(r.Header.Get("Accept"), ",") {
		media, params, err := mime.ParseMediaType(strings.TrimSpace(item))
		if err != nil {
			continue
		}
		q := 1.0
		if v, ok := params["q"]; ok {
			if q, err = strconv.ParseFloat(v, 64); err != nil {
				continue
			}
		}
		served := map[string]string{
			jsonType: jsonType, "application/vnd.pypi.simple.latest+json": jsonType,
			htmlType: htmlType, "application/vnd.pypi.simple.latest+html": htmlType,
			"text/html": "text/html", "*/*": "text/html",
		}[media]
		if served != "" && q > bestQ {
			best, bestQ = served, q
		}
	}
	return best
}

// writeIndex answers a page of the Simple API in the format the client asks for.
func writeIndex(
	w http.ResponseWriter,
	r *http.Request,
	page func(asJSON bool) ([]byte, error),
	svc *core.Service,
) {
	media := format(r)
	body, err := page(media == jsonType)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Vary", "Accept")
	if media == "text/html" {
		media += "; charset=utf-8"
	}
	w.Header().Set("Content-Type", media)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// serveProject serves the page of a project, stored at simple/<project>, its remote links made local: the files
// of every repository repo stands for, the first listing a file name winning.
func serveProject(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	project string,
) {
	if !strings.HasSuffix(r.URL.Path, "/") {
		http.Redirect(w, r, core.Address(repo.Organization, repo.Name)+simplePrefix+project+"/", http.StatusMovedPermanently)
		return
	}
	var files []distribution
	seen := map[string]bool{}
	found := false
	err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		listed, err := projectFiles(r.Context(), leaf, svc, project)
		if err != nil {
			return err
		}
		found = true
		for _, f := range listed {
			if !seen[f.Filename] {
				seen[f.Filename] = true
				files = append(files, f)
			}
		}
		return nil
	})
	if err == nil && !found {
		err = fmt.Errorf("%s in %s: %w", project, repo.Name, core.ErrNotFound)
	}
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	writeIndex(w, r, func(asJSON bool) ([]byte, error) {
		if asJSON {
			return projectJSON(project, files)
		}
		return projectHTML(project, files), nil
	}, svc)
}

// projectFiles reads the files the page of project in a hosted or proxy repository lists, their links made local.
func projectFiles(
	ctx context.Context,
	leaf meta.Repository,
	svc *core.Service,
	project string,
) ([]distribution, error) {
	c, err := svc.Get(ctx, leaf, pagePath(project))
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	files, err := parsePage(c.Body)
	if err != nil {
		return nil, err
	}
	for i := range files {
		files[i].URL = localURL(files[i].URL)
	}
	return files, nil
}

// projectHTML is a project page of PEP 503, with the attributes of PEP 592, 658 and 714.
func projectHTML(
	project string,
	files []distribution,
) []byte {
	var b bytes.Buffer
	b.WriteString("<!DOCTYPE html>\n<html>\n<head><meta name=\"pypi:repository-version\" content=\"1.0\"><title>Links for ")
	b.WriteString(html.EscapeString(project))
	b.WriteString("</title></head>\n<body>\n")
	for _, f := range files {
		link := f.URL
		if f.SHA256 != "" {
			link += "#sha256=" + f.SHA256
		}
		fmt.Fprintf(&b, "<a href=\"%s\"", html.EscapeString(link))
		if f.RequiresPython != "" {
			fmt.Fprintf(&b, " data-requires-python=\"%s\"", html.EscapeString(f.RequiresPython))
		}
		if f.Metadata != "" {
			value := html.EscapeString(f.Metadata)
			fmt.Fprintf(&b, " data-dist-info-metadata=\"%s\" data-core-metadata=\"%s\"", value, value)
		}
		if f.Yanked != nil {
			fmt.Fprintf(&b, " data-yanked=\"%s\"", html.EscapeString(*f.Yanked))
		}
		fmt.Fprintf(&b, ">%s</a><br>\n", html.EscapeString(f.Filename))
	}
	b.WriteString("</body>\n</html>\n")
	return b.Bytes()
}

// projectJSON is a project page of PEP 691.
func projectJSON(
	project string,
	files []distribution,
) ([]byte, error) {
	type file struct {
		Filename         string            `json:"filename"`
		URL              string            `json:"url"`
		Hashes           map[string]string `json:"hashes"`
		RequiresPython   string            `json:"requires-python,omitempty"`
		CoreMetadata     any               `json:"core-metadata,omitempty"`
		DistInfoMetadata any               `json:"dist-info-metadata,omitempty"`
		Yanked           any               `json:"yanked,omitempty"`
	}
	out := make([]file, 0, len(files))
	for _, d := range files {
		f := file{Filename: d.Filename, URL: d.URL, Hashes: map[string]string{}, RequiresPython: d.RequiresPython}
		if d.SHA256 != "" {
			f.Hashes["sha256"] = d.SHA256
		}
		if hash, ok := strings.CutPrefix(d.Metadata, "sha256="); ok {
			f.CoreMetadata = map[string]string{"sha256": hash}
		} else if d.Metadata != "" {
			f.CoreMetadata = true
		}
		f.DistInfoMetadata = f.CoreMetadata
		if d.Yanked != nil {
			f.Yanked = true
			if *d.Yanked != "" {
				f.Yanked = *d.Yanked
			}
		}
		out = append(out, f)
	}
	return json.Marshal(map[string]any{"meta": map[string]string{"api-version": "1.0"}, "name": project, "files": out})
}

// serveRoot serves the list of the projects of repo: those of its hosted repositories and the remote's lists
// of its proxies, merged.
func serveRoot(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	seen := map[string]bool{}
	err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		names, err := projects(r.Context(), leaf, svc)
		for _, name := range names {
			seen[name] = true
		}
		return err
	})
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	writeIndex(w, r, func(asJSON bool) ([]byte, error) {
		if asJSON {
			list := make([]map[string]string, len(names))
			for i, name := range names {
				list[i] = map[string]string{"name": name}
			}
			return json.Marshal(map[string]any{"meta": map[string]string{"api-version": "1.0"}, "projects": list})
		}
		var b bytes.Buffer
		b.WriteString("<!DOCTYPE html>\n<html>\n<head><meta name=\"pypi:repository-version\" content=\"1.0\"><title>Simple index</title></head>\n<body>\n")
		for _, name := range names {
			fmt.Fprintf(&b, "<a href=\"%s/\">%s</a><br>\n", html.EscapeString(name), html.EscapeString(name))
		}
		b.WriteString("</body>\n</html>\n")
		return b.Bytes(), nil
	}, svc)
}

// projects lists the projects of a hosted repository, by their pages, or of a proxy's remote.
func projects(
	ctx context.Context,
	leaf meta.Repository,
	svc *core.Service,
) ([]string, error) {
	if leaf.Type == meta.Proxy {
		c, err := svc.Get(ctx, leaf, rootPath)
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = c.Body.Close()
		}()
		links, err := parsePage(c.Body)
		names := make([]string, 0, len(links))
		for _, l := range links {
			if validProject.MatchString(l.Filename) {
				names = append(names, normalize(l.Filename))
			}
		}
		return names, err
	}
	entries, err := svc.List(ctx, leaf, simplePrefix)
	var names []string
	for _, e := range entries {
		if !e.Dir && validProject.MatchString(path.Base(e.Name)) {
			names = append(names, path.Base(e.Name))
		}
	}
	return names, err
}

// writePage regenerates the page of a hosted project from the files it holds; a project left with no file has
// no page.
func writePage(
	ctx context.Context,
	repo meta.Repository,
	svc *core.Service,
	project string,
) error {
	assets, err := svc.AssetsUnder(ctx, repo, packagesPrefix+project+"/")
	if err != nil {
		return err
	}
	metadata := map[string]string{}
	for _, a := range assets {
		if file, ok := strings.CutSuffix(a.Path, metadataSuffix); ok {
			metadata[file] = string(a.Digest)
		}
	}
	var files []distribution
	for _, a := range assets {
		if strings.HasSuffix(a.Path, metadataSuffix) {
			continue
		}
		var attrs struct {
			RequiresPython string `json:"requires_python"`
		}
		if len(a.Attributes) > 0 {
			if err := json.Unmarshal(a.Attributes, &attrs); err != nil {
				return fmt.Errorf("attributes of %s: %w", a.Path, err)
			}
		}
		d := distribution{Filename: path.Base(a.Path), URL: "../../" + a.Path, SHA256: string(a.Digest), RequiresPython: attrs.RequiresPython}
		if hash, ok := metadata[a.Path]; ok {
			d.Metadata = "sha256=" + hash
		}
		files = append(files, d)
	}
	if len(files) == 0 {
		if err := svc.Delete(ctx, repo, pagePath(project)); err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
		return nil
	}
	page := core.Upload{Path: pagePath(project), ContentType: "text/html; charset=utf-8"}
	_, err = svc.Store(ctx, repo, page, bytes.NewReader(projectHTML(project, files)))
	return err
}

// Fetch maps the list of projects to <remote>/simple/, a project page to <remote>/simple/<project>/ and a file
// packages/<host>/<path> back to https://<host>/<path>, for the remote's host and pypi.org's file host only.
func (Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	p string,
) (*http.Response, error) {
	base, err := url.Parse(strings.TrimSuffix(strings.TrimSuffix(repo.RemoteURL, "/"), "/simple"))
	if err != nil {
		return nil, fmt.Errorf("%w: remote %s: %v", core.ErrRemote, repo.RemoteURL, err)
	}
	var target string
	switch {
	case p == rootPath:
		target = base.String() + "/" + simplePrefix
	case strings.HasPrefix(p, simplePrefix):
		target = base.String() + "/" + p + "/"
	case strings.HasPrefix(p, packagesPrefix):
		host, rest, _ := strings.Cut(strings.TrimPrefix(p, packagesPrefix), "/")
		switch host {
		case base.Host:
			target = base.Scheme + "://" + host + "/" + rest
		case filesHost:
			target = "https://" + host + "/" + rest
		default:
			return nil, fmt.Errorf("%s is not served by the remote of %s: %w", p, repo.Name, core.ErrNotFound)
		}
	default:
		return nil, fmt.Errorf("%s: %w", p, core.ErrNotFound)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: request %s: %v", core.ErrRemote, target, err)
	}
	req.Header.Set("User-Agent", core.UserAgent)
	req.Header.Set("Accept", "text/html")
	return client.Do(req)
}
