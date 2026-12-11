// SPDX-License-Identifier: EUPL-1.2

package cran

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/dcf"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// maxRemoteIndex bounds a proxied PACKAGES: CRAN's, of every package, stays under 10 MiB.
const maxRemoteIndex = 64 << 20

// merged gathers the packages of several indexes, the first one listing a version winning.
type merged struct {
	paragraphs []dcf.Paragraph
	seen       map[string]bool
}

func (m *merged) add(
	p dcf.Paragraph,
) {
	key := p.Get("Package") + "\x00" + p.Get("Version")
	if p.Get("Package") == "" || m.seen[key] {
		return
	}
	m.seen[key] = true
	m.paragraphs = append(m.paragraphs, p)
}

// serveIndex answers PACKAGES, or PACKAGES.gz when gz: the packages of each repository repo stands for, by
// name, as CRAN orders them.
func serveIndex(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	gz bool,
) {
	m := &merged{seen: map[string]bool{}}
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		return addLeaf(r.Context(), svc, leaf, m)
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	sort.SliceStable(m.paragraphs, func(i, j int) bool {
		return m.paragraphs[i].Get("Package") < m.paragraphs[j].Get("Package")
	})
	contentType := "text/plain; charset=utf-8"
	if gz {
		contentType = "application/gzip"
	}
	w.Header().Set("Content-Type", contentType)
	if r.Method == http.MethodHead {
		return
	}
	var out io.Writer = w
	if gz {
		zw := gzip.NewWriter(w)
		defer func() {
			_ = zw.Close()
		}()
		out = zw
	}
	_ = dcf.Write(out, m.paragraphs)
}

func addLeaf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	m *merged,
) error {
	if leaf.Type == meta.Proxy {
		return addRemote(ctx, svc, leaf, m)
	}
	packages, err := svc.IndexedUnder(ctx, leaf, contrib)
	if err != nil {
		return err
	}
	for _, a := range packages {
		var entry map[string]string
		if err := json.Unmarshal(a.Attributes, &entry); err != nil {
			return fmt.Errorf("package %s in %s: %w", a.Path, leaf.Name, err)
		}
		var p dcf.Paragraph
		for _, field := range indexFields {
			if v, ok := entry[field]; ok {
				p = append(p, dcf.Field{Name: field, Value: v})
			}
		}
		m.add(p)
	}
	return nil
}

// addRemote adds the packages of a proxy's cached PACKAGES.
func addRemote(
	ctx context.Context,
	svc *core.Service,
	proxy meta.Repository,
	m *merged,
) error {
	c, err := svc.Get(ctx, proxy, contrib+"PACKAGES")
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(c.Body, maxRemoteIndex+1))
	if err != nil {
		return fmt.Errorf("read the PACKAGES of %s: %w", proxy.Name, err)
	}
	// Refused rather than cut: a paragraph cut short would list a package wrong.
	if len(raw) > maxRemoteIndex {
		return fmt.Errorf("%w: the PACKAGES of %s is larger than %d MiB", core.ErrRemote, proxy.Name, maxRemoteIndex>>20)
	}
	paragraphs, err := dcf.Parse(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("%w: the PACKAGES of %s: %w", core.ErrRemote, proxy.Name, err)
	}
	for _, p := range paragraphs {
		m.add(p)
	}
	return nil
}
