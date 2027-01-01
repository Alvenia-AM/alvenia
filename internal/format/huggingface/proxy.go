// SPDX-License-Identifier: EUPL-1.2

package huggingface

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sync/singleflight"

	"github.com/alvenia-am/alvenia/internal/blob"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/xet"
)

// maxJSON bounds what a proxy reads of its remote's API: the tree of a large dataset stays far below.
const maxJSON = 256 << 20

// maxTreePages bounds the pages of a tree a proxy follows, a thousand entries each.
const maxTreePages = 10000

// proxyHub serves a proxy: what its remote, the Hub, holds, fetched once and kept.
type proxyHub struct {
	hub
}

// fetches shares one fetch of a file between the requests that wait for it, by repository, revision and path.
var fetches singleflight.Group

// remoteJSON reads an API call of the remote as the proxy keeps it: fetched again, past the repository's index
// max age, when it names a revision by a branch or a tag.
func (h proxyHub) remoteJSON(
	ctx context.Context,
	path string,
) ([]byte, error) {
	c, err := h.svc.Get(ctx, h.repo, path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	return io.ReadAll(io.LimitReader(c.Body, maxJSON))
}

// view reads the revision rev of p from its tree on the remote, by the revision's hash, which never changes: rev
// itself, or, for a branch or a tag, what the remote says of it, kept for the repository's index max age.
func (h proxyHub) view(
	ctx context.Context,
	p project,
	rev string,
) (view, error) {
	var revision struct {
		SHA string `json:"sha"`
	}
	var info []byte
	if isHash(rev) {
		revision.SHA = rev
	} else {
		var err error
		if info, err = h.remoteJSON(ctx, apiPath(p, "revision", rev)); err != nil {
			if rev == "main" {
				return view{}, fmt.Errorf("%w %s: %w", errNoProject, p, err)
			}
			return view{}, err
		}
		if err := json.Unmarshal(info, &revision); err != nil || !isHash(revision.SHA) {
			return view{}, fmt.Errorf("%w: the remote described %s of %s without a revision hash", core.ErrRemote, rev, p)
		}
	}
	tree, err := h.remoteJSON(ctx, apiPath(p, "tree", revision.SHA))
	if err != nil {
		return view{}, err
	}
	var entries []entry
	if err := json.Unmarshal(tree, &entries); err != nil {
		return view{}, fmt.Errorf("%w: the tree of %s of %s: %v", core.ErrRemote, revision.SHA, p, err)
	}
	v := view{holder: h.repo, project: p, hash: revision.SHA, info: info}
	for _, e := range entries {
		if e.Type == "file" {
			v.files = append(v.files, e)
		}
	}
	sort.Slice(v.files, func(i, j int) bool {
		return v.files[i].Path < v.files[j].Path
	})
	return v, nil
}

// Fetch asks the remote for an API call a proxy keeps: a tree whole, its pages joined, recursively.
func (Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	path string,
) (*http.Response, error) {
	address := strings.TrimSuffix(repo.RemoteURL, "/") + "/" + path
	route, ok := parseAPI(path)
	if !ok || route.action != "tree" {
		return get(ctx, client, address)
	}
	var all []json.RawMessage
	next := address + "?recursive=true&expand=false"
	for range maxTreePages {
		resp, err := get(ctx, client, next)
		if err != nil || resp.StatusCode != http.StatusOK {
			return resp, err
		}
		var page []json.RawMessage
		err = json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&page)
		link := resp.Header.Get("Link")
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("the tree at %s: %w", next, err)
		}
		all = append(all, page...)
		if next = nextLink(link); next == "" {
			body, err := json.Marshal(all)
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
		}
	}
	return nil, fmt.Errorf("the tree at %s has more than %d pages", address, maxTreePages)
}

func get(
	ctx context.Context,
	client *http.Client,
	address string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", core.UserAgent)
	return client.Do(req)
}

// nextLink is the address a Link header names as the next page, empty for none.
func nextLink(
	header string,
) string {
	for _, part := range strings.Split(header, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if ok && strings.Contains(params, `rel="next"`) {
			return strings.Trim(strings.TrimSpace(target), "<>")
		}
	}
	return ""
}

// content returns the SHA-256 of the content of e in v, fetching it from the remote the first time: through its
// Xet service for a Xet file, else whole. What is fetched is recorded as the file of the revision, and kept as
// the asset of its path for the pages.
func (h proxyHub) content(
	ctx context.Context,
	v view,
	e entry,
) (blob.Digest, error) {
	rev, err := h.svc.Revision(ctx, h.repo, v.project.String(), v.hash)
	if errors.Is(err, core.ErrNotFound) {
		rev, err = h.svc.RecordRemoteRevision(ctx, h.repo, v.project.String(), v.hash, nil, "")
	}
	if err != nil {
		return "", err
	}
	if held, err := h.svc.RevisionFilesAt(ctx, rev, []string{e.Path}); err != nil || len(held) == 1 {
		if err != nil {
			return "", err
		}
		return held[0].Digest, nil
	}
	key := fmt.Sprintf("%d/%s/%s", h.repo.ID, v.hash, e.Path)
	d, err, _ := fetches.Do(key, func() (any, error) {
		// Detached, so one client leaving does not fail the others waiting for the same file.
		ctx := context.WithoutCancel(ctx)
		var d blob.Digest
		var err error
		if e.XetHash != "" {
			d, err = h.fetchXet(ctx, v, e)
		} else {
			d, err = h.fetchWhole(ctx, v, e)
		}
		if err != nil {
			return blob.Digest(""), err
		}
		_, err = h.svc.RecordRemoteRevision(ctx, h.repo, v.project.String(), v.hash,
			[]meta.RevisionFile{{Path: e.Path, Digest: d, Size: e.Size}}, v.project.mirror())
		return d, err
	})
	if err != nil {
		return "", err
	}
	return d.(blob.Digest), nil
}

// fetchWhole downloads e from the remote's address of the file, following its redirect to a CDN, and keeps it,
// refused if it does not hash to the SHA-256 the remote lists.
func (h proxyHub) fetchWhole(
	ctx context.Context,
	v view,
	e entry,
) (blob.Digest, error) {
	address := strings.TrimSuffix(h.repo.RemoteURL, "/") + "/" + v.project.urlPrefix() + "/resolve/" + v.hash + "/" + escapePath(e.Path)
	resp, err := h.remote(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return "", remoteStatus(resp, address)
	}
	info, err := h.svc.PutContent(ctx, h.repo, resp.Body, e.digest())
	if err != nil {
		return "", err
	}
	return info.Digest, nil
}

// remote sends a request to the remote, or to a host it names, with header added.
func (h proxyHub) remote(
	ctx context.Context,
	method string,
	address string,
	header http.Header,
) (*http.Response, error) {
	return h.svc.Remote(ctx, h.repo, method, address, header)
}

// remoteStatus is the error of an answer of the remote that is not the one asked for.
func remoteStatus(
	resp *http.Response,
	address string,
) error {
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s on the remote: %w", address, core.ErrNotFound)
	}
	return fmt.Errorf("%w: %s answered %s", core.ErrRemote, address, resp.Status)
}

// fetchXet rebuilds e from the remote's Xet service: each term's chunks are read from the ranges the service
// signs, and stored in a xorb of the proxy's own; the file is recorded once its chunks hash to its Xet hash, and
// refused if its content does not hash to the SHA-256 the remote lists.
func (h proxyHub) fetchXet(
	ctx context.Context,
	v view,
	e entry,
) (blob.Digest, error) {
	fileHash, err := xet.ParseHash(e.XetHash)
	if err != nil {
		return "", fmt.Errorf("%w: %s lists the Xet hash %q: %v", core.ErrRemote, e.Path, e.XetHash, err)
	}
	cas, token, err := h.xetToken(ctx, v)
	if err != nil {
		return "", err
	}
	address := strings.TrimSuffix(cas, "/") + "/v2/reconstructions/" + e.XetHash
	resp, err := h.remote(ctx, http.MethodGet, address, http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		return "", err
	}
	var rec reconstruction
	err = json.NewDecoder(io.LimitReader(resp.Body, maxJSON)).Decode(&rec)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", remoteStatus(resp, address)
	}
	if err != nil {
		return "", fmt.Errorf("%w: the reconstruction of %s: %v", core.ErrRemote, e.Path, err)
	}
	terms := make([]meta.XetTerm, 0, len(rec.Terms))
	for _, t := range rec.Terms {
		chunks, err := h.termChunks(ctx, rec, t.Hash, t.Range.Start, t.Range.End)
		if err != nil {
			return "", fmt.Errorf("a term of %s: %w", e.Path, err)
		}
		hash, _, err := h.svc.SaveRemoteXorb(ctx, h.repo, chunks)
		if err != nil {
			return "", err
		}
		terms = append(terms, meta.XetTerm{Xorb: meta.XetHash(hash.String()), Start: 0, End: t.Range.End - t.Range.Start, Size: t.Size})
	}
	f, err := h.svc.RecordXetFile(ctx, h.repo, fileHash, terms)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", core.ErrRemote, e.Path, err)
	}
	if want := e.digest(); want != "" && f.Digest != want {
		return "", fmt.Errorf("%w: %s hashes to %s, not the %s its remote lists", core.ErrRemote, e.Path, f.Digest, want)
	}
	return f.Digest, nil
}

// xetToken asks the remote for the address of its Xet service and a token reading the revision of v.
func (h proxyHub) xetToken(
	ctx context.Context,
	v view,
) (string, string, error) {
	address := strings.TrimSuffix(h.repo.RemoteURL, "/") + "/" + apiPath(v.project, "xet-read-token", v.hash)
	resp, err := h.remote(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", "", err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", remoteStatus(resp, address)
	}
	cas, token := resp.Header.Get("X-Xet-Cas-Url"), resp.Header.Get("X-Xet-Access-Token")
	if cas == "" || token == "" {
		return "", "", fmt.Errorf("%w: %s gave no Xet service", core.ErrRemote, address)
	}
	return cas, token, nil
}

// termChunks returns the decompressed chunks start to end of the xorb of hash, read from a range the
// reconstruction signs that covers them.
func (h proxyHub) termChunks(
	ctx context.Context,
	rec reconstruction,
	hash string,
	start uint32,
	end uint32,
) ([][]byte, error) {
	for _, fetch := range rec.Xorbs[hash] {
		for _, rg := range fetch.Ranges {
			if rg.Chunks.Start > start || rg.Chunks.End < end {
				continue
			}
			data, err := h.signedRange(ctx, fetch.URL, fetch.Ranges, rg.Bytes.Start, rg.Bytes.End)
			if err != nil {
				return nil, err
			}
			chunks := make([][]byte, 0, rg.Chunks.End-rg.Chunks.Start)
			r := bytes.NewReader(data)
			for range rg.Chunks.End - rg.Chunks.Start {
				var buf bytes.Buffer
				if err := xet.DecodeChunks(r, &buf, 1); err != nil {
					return nil, fmt.Errorf("%w: xorb %s: %w", core.ErrRemote, hash, err)
				}
				chunks = append(chunks, buf.Bytes())
			}
			return chunks[start-rg.Chunks.Start : end-rg.Chunks.Start], nil
		}
	}
	return nil, fmt.Errorf("%w: the reconstruction reads chunks %d to %d of xorb %s from no range", core.ErrRemote, start, end, hash)
}

// signedRange reads bytes start to end, end included, of a signed address, asking every range it is signed
// for at once as the Xet service wants, and returns the one asked.
func (h proxyHub) signedRange(
	ctx context.Context,
	address string,
	ranges []fetchRange,
	start int64,
	end int64,
) ([]byte, error) {
	spec := make([]string, len(ranges))
	for i, rg := range ranges {
		spec[i] = strconv.FormatInt(rg.Bytes.Start, 10) + "-" + strconv.FormatInt(rg.Bytes.End, 10)
	}
	resp, err := h.remote(ctx, http.MethodGet, address, http.Header{"Range": {"bytes=" + strings.Join(spec, ",")}})
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, remoteStatus(resp, redact(address))
	}
	want := fmt.Sprintf("bytes %d-%d/", start, end)
	media, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "multipart/byteranges" {
		if !strings.HasPrefix(resp.Header.Get("Content-Range"), want) {
			return nil, fmt.Errorf("%w: %s answered %s, not bytes %d-%d", core.ErrRemote, redact(address), resp.Header.Get("Content-Range"), start, end)
		}
		return io.ReadAll(io.LimitReader(resp.Body, xet.MaxXorbSize))
	}
	parts := multipart.NewReader(resp.Body, params["boundary"])
	for {
		part, err := parts.NextPart()
		if err != nil {
			return nil, fmt.Errorf("%w: %s holds no bytes %d-%d: %v", core.ErrRemote, redact(address), start, end, err)
		}
		if strings.HasPrefix(part.Header.Get("Content-Range"), want) {
			return io.ReadAll(io.LimitReader(part, xet.MaxXorbSize))
		}
	}
}

// redact is a signed address without its query, fit for an error.
func redact(
	address string,
) string {
	u, err := url.Parse(address)
	if err != nil {
		return "a signed address"
	}
	u.RawQuery = ""
	return u.String()
}

// escapePath escapes each segment of a file's path for an address.
func escapePath(
	p string,
) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
