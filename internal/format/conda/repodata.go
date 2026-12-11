// SPDX-License-Identifier: EUPL-1.2

package conda

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// packageKeys are the two lists of a repodata.json, by package form.
var packageKeys = []struct {
	key string
	ext string
}{
	{"packages", tarBz2},
	{"packages.conda", condaExt},
}

// source is one channel of a repodata: the entries of a hosted one, or a proxy whose cached repodata is
// streamed.
type source struct {
	// hosted is in the order of the files' names, as SQL reads them.
	hosted []hostedEntry
	proxy  *meta.Repository
}

type hostedEntry struct {
	file  string
	entry json.RawMessage
}

// serveRepodata answers <subdir>/repodata.json of a hosted channel or a group, streamed so a proxied
// repodata of hundreds of MiB never sits in memory.
func serveRepodata(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	subdir string,
) {
	var sources []source
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		s, err := sourceOf(r.Context(), svc, leaf, subdir)
		if err != nil {
			return err
		}
		sources = append(sources, s)
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		return
	}
	out := &writer{w: w}
	// One source has unique keys already: what a large proxied repodata names is never held in memory.
	if len(sources) > 1 {
		out.seen = map[string]bool{}
	}
	out.raw(`{"info":{"subdir":` + quote(subdir) + `}`)
	for _, k := range packageKeys {
		out.open(k.key)
		for _, s := range sources {
			// The client gone, nothing more is read nor fetched for it.
			if out.err != nil {
				return
			}
			if s.proxy == nil {
				for _, h := range s.hosted {
					if strings.HasSuffix(h.file, k.ext) && out.entry(h.file, h.entry) != nil {
						return
					}
				}
				continue
			}
			err := streamProxy(r.Context(), svc, *s.proxy, subdir, k.key, out.entry)
			// A client gone is no remote failing.
			if r.Context().Err() != nil {
				return
			}
			if err != nil && out.err == nil {
				// The answer is already on its way: the connection is cut, so the client sees a failure rather
				// than a repodata missing a channel.
				svc.Logger().Warn("proxied repodata broke while streamed", "repository", s.proxy.Name, "subdir", subdir, "error", err)
				panic(http.ErrAbortHandler)
			}
		}
		out.raw("}")
	}
	out.raw(`,"repodata_version":1}`)
}

// sourceOf reads what a channel brings to a repodata: a hosted one's entries, with sha256 and size, or, for a
// proxy, the check that its repodata is there, fetched or cached.
func sourceOf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	subdir string,
) (source, error) {
	if leaf.Type == meta.Proxy {
		c, err := svc.Get(ctx, leaf, subdir+"/"+repodata)
		if err != nil {
			return source{}, err
		}
		_ = c.Body.Close()
		return source{proxy: &leaf}, nil
	}
	assets, err := svc.IndexedUnder(ctx, leaf, subdir+"/")
	if err != nil {
		return source{}, err
	}
	entries := make([]hostedEntry, 0, len(assets))
	for _, a := range assets {
		// Kept raw, so a large number reads back exactly as the package wrote it.
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(a.Attributes, &entry); err != nil {
			return source{}, fmt.Errorf("package %s in %s: %w", a.Path, leaf.Name, err)
		}
		if entry == nil {
			return source{}, fmt.Errorf("package %s in %s: its attributes are null", a.Path, leaf.Name)
		}
		entry["sha256"] = json.RawMessage(quote(string(a.Digest)))
		entry["size"] = json.RawMessage(strconv.FormatInt(a.Size, 10))
		raw, err := json.Marshal(entry)
		if err != nil {
			return source{}, err
		}
		entries = append(entries, hostedEntry{file: a.Path[len(subdir)+1:], entry: raw})
	}
	return source{hosted: entries}, nil
}

// streamProxy passes the entries of key in a proxy's cached repodata to emit, token by token.
func streamProxy(
	ctx context.Context,
	svc *core.Service,
	proxy meta.Repository,
	subdir string,
	key string,
	emit func(string, json.RawMessage) error,
) error {
	c, err := svc.Get(ctx, proxy, subdir+"/"+repodata)
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	return entriesOf(c.Body, key, emit)
}

// entriesOf reads the JSON object of r and passes each entry of its object key to emit, skipping the other
// values without holding them.
func entriesOf(
	r io.Reader,
	key string,
	emit func(string, json.RawMessage) error,
) error {
	dec := json.NewDecoder(r)
	if err := expect(dec, '{'); err != nil {
		return err
	}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return err
		}
		if name != key {
			if err := skip(dec); err != nil {
				return err
			}
			continue
		}
		if err := expect(dec, '{'); err != nil {
			return err
		}
		for dec.More() {
			file, err := dec.Token()
			if err != nil {
				return err
			}
			var entry json.RawMessage
			if err := dec.Decode(&entry); err != nil {
				return err
			}
			// A key of a JSON object is always a string; an emit failing, the client gone, ends the read.
			if err := emit(file.(string), entry); err != nil {
				return err
			}
		}
		// A key appears once in an object: the rest, hundreds of MiB maybe, is not read.
		return expect(dec, '}')
	}
	return nil
}

// expect reads the delimiter want.
func expect(
	dec *json.Decoder,
	want json.Delim,
) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if t != want {
		return fmt.Errorf("repodata: %v where %v was expected", t, want)
	}
	return nil
}

// skip reads the next value whole, token by token, so a large one is never held.
func skip(
	dec *json.Decoder,
) error {
	depth := 0
	for {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

// writer writes a repodata as it goes, each file once.
type writer struct {
	w     io.Writer
	seen  map[string]bool
	first bool
	err   error
}

func (o *writer) raw(
	s string,
) {
	if o.err == nil {
		_, o.err = io.WriteString(o.w, s)
	}
}

// open starts the object of key, whose first entry needs no comma.
func (o *writer) open(
	key string,
) {
	o.raw("," + quote(key) + ":{")
	o.first = true
}

// entry writes the entry of file, unless an earlier channel listed it.
func (o *writer) entry(
	file string,
	entry json.RawMessage,
) error {
	if o.seen != nil {
		if o.seen[file] {
			return o.err
		}
		o.seen[file] = true
	}
	if !o.first {
		o.raw(",")
	}
	o.first = false
	o.raw(quote(file) + ":")
	if o.err == nil {
		_, o.err = o.w.Write(entry)
	}
	return o.err
}

func quote(
	s string,
) string {
	b, _ := json.Marshal(s)
	return string(b)
}
