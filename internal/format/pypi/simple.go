// SPDX-License-Identifier: EUPL-1.2

package pypi

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// filesHost is where pypi.org serves the files its pages link to.
const filesHost = "files.pythonhosted.org"

var absoluteHref = regexp.MustCompile(`href="(https?://[^"]+)"`)

func pagePath(
	project string,
) string {
	return simplePrefix + project
}

// serveProject serves the project page stored at simple/<project>, its remote links made local.
func serveProject(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	project string,
) {
	if !strings.HasSuffix(r.URL.Path, "/") {
		http.Redirect(w, r, core.Address(repo.Organization, repo.Name)+"simple/"+project+"/", http.StatusMovedPermanently)
		return
	}
	c, err := svc.Get(r.Context(), repo, pagePath(project))
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	defer func() {
		_ = c.Body.Close()
	}()
	page, err := io.ReadAll(c.Body)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(localLinks(page))
}

// localLinks rewrites every absolute link to https://<host>/<path> into ../../packages/<host>/<path>,
// relative to /simple/<project>/, keeping the #sha256= fragment pip checks.
func localLinks(
	page []byte,
) []byte {
	return absoluteHref.ReplaceAllFunc(page, func(m []byte) []byte {
		u, err := url.Parse(html.UnescapeString(string(absoluteHref.FindSubmatch(m)[1])))
		if err != nil || u.Host == "" {
			return m
		}
		local := "../../packages/" + u.Host + u.EscapedPath()
		if u.Fragment != "" {
			local += "#" + u.Fragment
		}
		return []byte(`href="` + html.EscapeString(local) + `"`)
	})
}

// writePage regenerates the page of a hosted project from the files it holds.
func writePage(
	ctx context.Context,
	repo meta.Repository,
	svc *core.Service,
	project string,
) error {
	files, err := svc.AssetsUnder(ctx, repo, packagesPrefix+project+"/")
	if err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString("<!DOCTYPE html>\n<html>\n<head><meta name=\"pypi:repository-version\" content=\"1.0\"><title>Links for ")
	b.WriteString(html.EscapeString(project))
	b.WriteString("</title></head>\n<body>\n")
	for _, f := range files {
		fmt.Fprintf(&b, "<a href=\"../../%s#sha256=%s\">%s</a><br>\n",
			html.EscapeString(f.Path), f.Digest, html.EscapeString(path.Base(f.Path)))
	}
	b.WriteString("</body>\n</html>\n")
	page := core.Upload{Path: pagePath(project), ContentType: "text/html; charset=utf-8"}
	_, err = svc.Store(ctx, repo, page, &b)
	return err
}

// Fetch maps a project page to <remote>/simple/<project>/ and a file packages/<host>/<path> back to
// https://<host>/<path>, for the remote's host and pypi.org's file host only.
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
