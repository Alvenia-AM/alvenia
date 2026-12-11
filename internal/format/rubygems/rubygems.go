// SPDX-License-Identifier: EUPL-1.2

// Package rubygems serves gem repositories to Bundler, by the compact index, and to gem install, which also
// reads each gem's specification in Ruby's Marshal format.
//
// A hosted repository receives a gem by gem push, once per name, version and platform, and keeps its
// specification as the .gem's attributes: from them it computes versions, names and info/<gem>, the compact
// index, and quick/Marshal.4.8/<gem>.gemspec.rz. A proxy, of rubygems.org in the quick start, passes its
// remote's files on. A group merges the info files of its repositories, the first listing a version winning,
// and appends to its first proxy's versions file a line per hosted gem, whose checksum is the merged info's.
package rubygems

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	gems   = "gems/"
	quick  = "quick/Marshal.4.8/"
	info   = "info/"
	push   = "api/v1/gems"
	rzExt  = ".gemspec.rz"
	gemExt = ".gem"
)

// Format is the RubyGems format.
type Format struct{}

var _ core.Format = Format{}

func (Format) Name() string {
	return "rubygems"
}

// Mutable is true for the index: a gem and its specification never change.
func (Format) Mutable(
	p string,
) bool {
	return !strings.HasPrefix(p, gems) && !strings.HasPrefix(p, quick)
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, _ string) {
		// What the file handler serves at a gem's path, as it answers any other method.
		w.Header().Set("Allow", "GET, HEAD, DELETE")
		http.Error(w, "gem push sends gems to "+push, http.StatusMethodNotAllowed)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		switch {
		case p == push && r.Method == http.MethodPost:
			pushGem(w, r, repo, svc)
		case read && (p == "versions" || p == "names"):
			serveList(w, r, repo, svc, p)
		case read && strings.HasPrefix(p, info):
			serveInfo(w, r, repo, svc, strings.TrimPrefix(p, info))
		case read && strings.HasPrefix(p, quick) && strings.HasSuffix(p, rzExt):
			serveQuick(w, r, repo, svc, p)
		default:
			files.ServeHTTP(w, r)
		}
	})
}

// pushGem receives gem push: the .gem as the body, stored once at gems/<gem>.gem.
func pushGem(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
) {
	spooled, err := core.Spool(r.Body)
	if err != nil {
		svc.BadBody(w, r, "gem", err)
		return
	}
	defer func() {
		_ = spooled.Close()
	}()
	// The specification is read and the gem hashed in one pass: what reading leaves is hashed after it.
	sum := sha256.New()
	s, err := readSpec(io.TeeReader(spooled, sum))
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if _, err := io.Copy(sum, spooled); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if err := spooled.Rewind(); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	s.Checksum = hex.EncodeToString(sum.Sum(nil))
	attributes, err := json.Marshal(s)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        gems + s.full() + gemExt,
		ContentType: "application/octet-stream",
		Component:   &meta.ComponentKey{Name: s.Name, Version: string(s.Version)},
		Attributes:  attributes,
		New:         true,
	}, spooled)
	switch {
	case errors.Is(err, core.ErrExists):
		// gem push shows the body of a refusal.
		http.Error(w, "Repushing of gem versions is not allowed: "+s.full(), http.StatusConflict)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		_, _ = io.WriteString(w, "Successfully registered gem: "+s.full())
	}
}

// serveQuick answers the Marshal specification gem install reads: computed for a hosted gem, a proxy's as its
// remote sends it.
func serveQuick(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	full := strings.TrimSuffix(strings.TrimPrefix(p, quick), rzExt)
	var body []byte
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		if body != nil {
			return nil
		}
		if leaf.Type == meta.Proxy {
			raw, err := readCached(r.Context(), svc, leaf, p)
			body = raw
			return err
		}
		a, err := svc.AssetAt(r.Context(), leaf, gems+full+gemExt)
		if err != nil {
			return err
		}
		var s spec
		if err := json.Unmarshal(a.Attributes, &s); err != nil {
			return fmt.Errorf("gem %s in %s: %w", a.Path, leaf.Name, err)
		}
		var compressed bytes.Buffer
		z := zlib.NewWriter(&compressed)
		_, _ = z.Write(quickSpec(s))
		_ = z.Close()
		body = compressed.Bytes()
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}
