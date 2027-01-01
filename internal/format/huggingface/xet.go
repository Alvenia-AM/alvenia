// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/xet"
)

type chunkRange struct {
	Start uint32 `json:"start"`
	End   uint32 `json:"end"`
}

// byteRange is a range of bytes, End included, as HTTP ranges are.
type byteRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type fetchRange struct {
	Chunks chunkRange `json:"chunks"`
	Bytes  byteRange  `json:"bytes"`
}

type xorbFetch struct {
	URL    string       `json:"url"`
	Ranges []fetchRange `json:"ranges"`
}

type reconTerm struct {
	Hash  string     `json:"hash"`
	Size  uint32     `json:"unpacked_length"`
	Range chunkRange `json:"range"`
}

// reconstruction is how a Xet service says to rebuild a file, in the specification's version 2: its terms, and
// where to read each xorb's chunks.
type reconstruction struct {
	Offset int64                  `json:"offset_into_first_range"`
	Terms  []reconTerm            `json:"terms"`
	Xorbs  map[string][]xorbFetch `json:"xorbs"`
}

// fetchInfo is where to read chunks of a xorb in the specification's version 1.
type fetchInfo struct {
	Range    chunkRange `json:"range"`
	URL      string     `json:"url"`
	URLRange byteRange  `json:"url_range"`
}

// xetToken gives the client the address of the Xet service for a revision of a project, and a token reaching
// the repository alone, writing when write is set, for an hour.
func (h hub) xetToken(
	w http.ResponseWriter,
	r *http.Request,
	route apiRoute,
	write bool,
) {
	if write && h.repo.Type != meta.Hosted {
		h.svc.WriteError(w, r, fmt.Errorf("upload to %s repository %s: %w", h.repo.Type, h.repo.Name, core.ErrReadOnly))
		return
	}
	if route.rev == "" || route.rest != "" || !segment.MatchString(route.rev) {
		notFound(w, "RevisionNotFound", "a Xet token names one revision")
		return
	}
	token, expires, err := h.svc.ScopedToken(r, h.repo, write)
	if err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	cas := h.endpoint(r) + "/" + xetPrefix + route.project.kind + "/" + route.project.id + "@" + route.rev
	exp := strconv.FormatInt(expires.Unix(), 10)
	w.Header().Set("X-Xet-Cas-Url", cas)
	w.Header().Set("X-Xet-Access-Token", token)
	w.Header().Set("X-Xet-Token-Expiration", exp)
	writeJSON(w, http.StatusOK, map[string]any{"casUrl": cas, "accessToken": token, "exp": expires.Unix()})
}

// xet serves the Xet service of the repository: p follows xet/, either fetch/<xorb>/<start>-<end>, a range of a
// xorb at a signed address, or <kind>/<id>@<rev>/ and a call of the specification.
func (h hub) xet(
	w http.ResponseWriter,
	r *http.Request,
	p string,
) {
	if rest, ok := strings.CutPrefix(p, "fetch/"); ok {
		h.xorbRange(w, r, rest)
		return
	}
	proj, rev, call, ok := parseXetScope(p)
	if !ok {
		http.NotFound(w, r)
		return
	}
	segs := strings.Split(call, "/")
	switch {
	case len(segs) == 3 && (segs[0] == "v1" || segs[0] == "v2") && segs[1] == "reconstructions" && r.Method == http.MethodGet:
		h.reconstruct(w, r, proj, rev, segs[2], segs[0] == "v2")
	case len(segs) == 4 && segs[0] == "v1" && segs[1] == "xorbs" && segs[2] == "default" && r.Method == http.MethodPost:
		h.putXorb(w, r, segs[3])
	case call == "v1/shards" && r.Method == http.MethodPost:
		if h.repo.Type != meta.Hosted {
			h.svc.WriteError(w, r, fmt.Errorf("upload to %s repository %s: %w", h.repo.Type, h.repo.Name, core.ErrReadOnly))
			return
		}
		if err := h.svc.PutShard(r.Context(), h.repo, r.Body); err != nil {
			h.fail(w, r, err, "")
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"result": 1})
	case len(segs) == 4 && segs[0] == "v1" && segs[1] == "chunks" && segs[2] == "default-merkledb" && r.Method == http.MethodGet:
		h.dedup(w, r, segs[3])
	default:
		http.NotFound(w, r)
	}
}

// parseXetScope reads <kind>/<id>@<rev>/<call>, the revision a Xet service address was handed for.
func parseXetScope(
	p string,
) (project, string, string, bool) {
	kind, rest, ok := strings.Cut(p, "/")
	if !ok || !repoTypes[kind] {
		return project{}, "", "", false
	}
	at := strings.Index(rest, "@")
	if at < 0 {
		return project{}, "", "", false
	}
	id := rest[:at]
	rev, call, _ := strings.Cut(rest[at+1:], "/")
	segs := strings.Split(id, "/")
	if len(segs) > 2 || !segment.MatchString(rev) {
		return project{}, "", "", false
	}
	for _, s := range segs {
		if !segment.MatchString(s) {
			return project{}, "", "", false
		}
	}
	return project{kind, id}, rev, call, true
}

// putXorb stores a xorb a client uploads to a hosted repository.
func (h hub) putXorb(
	w http.ResponseWriter,
	r *http.Request,
	hash string,
) {
	if h.repo.Type != meta.Hosted {
		h.svc.WriteError(w, r, fmt.Errorf("upload to %s repository %s: %w", h.repo.Type, h.repo.Name, core.ErrReadOnly))
		return
	}
	x, err := xet.ParseHash(hash)
	if err != nil {
		h.fail(w, r, fmt.Errorf("%w: %v", core.ErrBadPath, err), "")
		return
	}
	inserted, err := h.svc.PutXorb(r.Context(), h.repo, x, r.Body)
	if err != nil {
		h.fail(w, r, err, "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"was_inserted": inserted})
}

// dedup answers the xorbs holding a chunk, as a shard, among those the caller may read.
func (h hub) dedup(
	w http.ResponseWriter,
	r *http.Request,
	hash string,
) {
	chunk, err := xet.ParseHash(hash)
	if err != nil {
		h.fail(w, r, fmt.Errorf("%w: %v", core.ErrBadPath, err), "")
		return
	}
	readable, err := h.svc.ReadableBy(r)
	if err != nil {
		h.svc.WriteError(w, r, err)
		return
	}
	shard, err := h.svc.DedupShard(r.Context(), h.repo, chunk, readable)
	if err != nil {
		h.fail(w, r, err, "EntryNotFound")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(shard))
}

// reconstruct answers how to rebuild a Xet file, whole or the bytes a Range header asks, each term read at an
// address signed for its range. A proxy holding the file at the revision but not yet its chunks fetches them
// first.
func (h hub) reconstruct(
	w http.ResponseWriter,
	r *http.Request,
	p project,
	rev string,
	hash string,
	v2 bool,
) {
	ctx := r.Context()
	fileHash, err := xet.ParseHash(hash)
	if err != nil {
		h.fail(w, r, fmt.Errorf("%w: %v", core.ErrBadPath, err), "")
		return
	}
	rec, err := h.svc.Reconstruction(ctx, h.repo, fileHash)
	if errors.Is(err, core.ErrNotFound) {
		if err = h.fetchForXet(r, p, rev, hash); err == nil {
			rec, err = h.svc.Reconstruction(ctx, h.repo, fileHash)
		}
	}
	if err != nil {
		h.fail(w, r, err, "EntryNotFound")
		return
	}
	first, last, offset, ok := termsOf(rec.File, r.Header.Get("Range"))
	if !ok {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(rec.File.Size, 10))
		http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	out := reconstruction{Offset: offset, Terms: []reconTerm{}, Xorbs: map[string][]xorbFetch{}}
	v1 := map[string][]fetchInfo{}
	for _, t := range rec.File.Terms[first:last] {
		x := rec.Xorbs[t.Xorb]
		start := int64(x.Chunks[t.Start].Offset)
		end := int64(x.Chunks[t.End-1].Offset) + int64(x.Chunks[t.End-1].Length) - 1
		url := h.svc.SignedURL(r, rec.Holder, xetPrefix+"fetch/"+string(t.Xorb)+"/"+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10))
		chunks := chunkRange{Start: t.Start, End: t.End}
		out.Terms = append(out.Terms, reconTerm{Hash: string(t.Xorb), Size: t.Size, Range: chunks})
		out.Xorbs[string(t.Xorb)] = append(out.Xorbs[string(t.Xorb)], xorbFetch{URL: url, Ranges: []fetchRange{{Chunks: chunks, Bytes: byteRange{start, end}}}})
		v1[string(t.Xorb)] = append(v1[string(t.Xorb)], fetchInfo{Range: chunks, URL: url, URLRange: byteRange{start, end}})
	}
	if v2 {
		writeJSON(w, http.StatusOK, out)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"offset_into_first_range": out.Offset, "terms": out.Terms, "fetch_info": v1})
}

// termsOf returns the terms of f that the Range header asks, first to last excluded, and the offset of its
// first byte into the first of them; a missing header asks the whole file, and an unsatisfiable one reports false.
func termsOf(
	f meta.XetFile,
	header string,
) (int, int, int64, bool) {
	if header == "" {
		return 0, len(f.Terms), 0, true
	}
	spec, ok := strings.CutPrefix(header, "bytes=")
	from, to, ok2 := strings.Cut(spec, "-")
	start, err := strconv.ParseInt(from, 10, 64)
	if !ok || !ok2 || err != nil || start < 0 || start >= f.Size {
		return 0, 0, 0, false
	}
	end := f.Size - 1
	if to != "" {
		if end, err = strconv.ParseInt(to, 10, 64); err != nil || end < start {
			return 0, 0, 0, false
		}
		end = min(end, f.Size-1)
	}
	first, last := -1, 0
	var offset, at int64
	for i, t := range f.Terms {
		next := at + int64(t.Size)
		if first < 0 && start < next {
			first, offset = i, start-at
		}
		if at <= end {
			last = i + 1
		}
		at = next
	}
	return first, last, offset, first >= 0
}

// fetchForXet has a proxy, or a proxy of a group, fetch the file of Xet hash hash of a revision, which a client
// asks for by that hash before the proxy holds it.
func (h hub) fetchForXet(
	r *http.Request,
	p project,
	rev string,
	hash string,
) error {
	return h.svc.FirstLeaf(r.Context(), h.repo, func(leaf meta.Repository) error {
		if leaf.Type != meta.Proxy {
			return fmt.Errorf("%s in %s: %w", hash, leaf.Name, core.ErrNotFound)
		}
		ph := proxyHub{hub{repo: leaf, svc: h.svc}}
		v, err := ph.view(r.Context(), p, rev)
		if err != nil {
			return err
		}
		for _, e := range v.files {
			if e.XetHash == hash {
				_, err := ph.content(r.Context(), v, e)
				return err
			}
		}
		return fmt.Errorf("%s at %s of %s: %w", hash, rev, p, core.ErrNotFound)
	})
}

// xorbRange serves the bytes of a xorb an address signed: rest is <xorb>/<start>-<end>, end included.
func (h hub) xorbRange(
	w http.ResponseWriter,
	r *http.Request,
	rest string,
) {
	hash, span, ok := strings.Cut(rest, "/")
	from, to, ok2 := strings.Cut(span, "-")
	start, err1 := strconv.ParseInt(from, 10, 64)
	end, err2 := strconv.ParseInt(to, 10, 64)
	x, err3 := xet.ParseHash(hash)
	if !ok || !ok2 || errors.Join(err1, err2, err3) != nil || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	body, size, err := h.svc.OpenXorbRange(r.Context(), h.repo, x, start, end+1)
	if err != nil {
		h.fail(w, r, err, "EntryNotFound")
		return
	}
	defer func() {
		_ = body.Close()
	}()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	status := http.StatusOK
	if r.Header.Get("Range") != "" {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)
	_, _ = io.Copy(w, body)
}

// decodeJSON reads a small JSON body into v.
func decodeJSON(
	w http.ResponseWriter,
	r *http.Request,
	v any,
) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v)
}
