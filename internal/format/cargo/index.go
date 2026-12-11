// SPDX-License-Identifier: EUPL-1.2

package cargo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// maxRemoteIndex bounds a proxied index file; the crates with the most versions stay under 1 MiB.
	maxRemoteIndex = 16 << 20
	// maxRemoteConfig bounds a remote's config.json, a few lines.
	maxRemoteConfig = 64 << 10
)

// serveIndex answers the index file at p: the versions of its crate in each registry repo stands for, one JSON
// line each, the first listing a version winning.
func serveIndex(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	name := p[strings.LastIndex(p, "/")+1:]
	if !validName.MatchString(name) || indexPath(name) != p {
		http.NotFound(w, r)
		return
	}
	seen := map[string]bool{}
	var lines [][]byte
	if err := svc.EachLeaf(r.Context(), repo, func(leaf meta.Repository) error {
		found, err := linesOf(r.Context(), svc, leaf, name, p)
		if err != nil {
			return err
		}
		for _, line := range found {
			var v indexLine
			if json.Unmarshal(line, &v) == nil && v.Vers != "" && !seen[v.Vers] {
				seen[v.Vers] = true
				lines = append(lines, line)
			}
		}
		return nil
	}); err != nil {
		svc.WriteError(w, r, err)
		return
	}
	// A crate no registry knows is a 404, as cargo expects.
	if len(lines) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(append(bytes.Join(lines, []byte{'\n'}), '\n'))
}

// linesOf reads the index lines a hosted registry keeps for a crate, or a proxy's cached index file.
func linesOf(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	name string,
	p string,
) ([][]byte, error) {
	if leaf.Type == meta.Proxy {
		c, err := svc.Get(ctx, leaf, p)
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = c.Body.Close()
		}()
		raw, err := readIndex(c.Body, name, leaf.Name)
		if err != nil {
			return nil, err
		}
		var lines [][]byte
		for line := range bytes.Lines(raw) {
			if line = bytes.TrimSpace(line); len(line) > 0 {
				lines = append(lines, line)
			}
		}
		return lines, nil
	}
	versions, err := svc.IndexedUnder(ctx, leaf, crates+strings.ToLower(name)+"/")
	if err != nil {
		return nil, err
	}
	lines := make([][]byte, 0, len(versions))
	for _, a := range versions {
		// jsonb hands the line back spaced out; an index line is one compact JSON object.
		var line bytes.Buffer
		if err := json.Compact(&line, a.Attributes); err != nil {
			return nil, fmt.Errorf("index line of %s: %w", a.Path, err)
		}
		lines = append(lines, line.Bytes())
	}
	return lines, nil
}

// readIndex reads a remote's index file of a crate, refusing one past maxRemoteIndex rather than cutting it.
func readIndex(
	body io.Reader,
	name string,
	remote string,
) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxRemoteIndex+1))
	if err != nil {
		return nil, fmt.Errorf("%w: the index of %s in %s: %w", core.ErrRemote, name, remote, err)
	}
	if len(raw) > maxRemoteIndex {
		return nil, fmt.Errorf("%w: the index of %s in %s is larger than %d MiB", core.ErrRemote, name, remote, maxRemoteIndex>>20)
	}
	return raw, nil
}

// Fetch maps an index file to <remote>/<path> and a download to the dl address of the remote's config.json, as
// cargo itself would.
func (Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	p string,
) (*http.Response, error) {
	remote := strings.TrimSuffix(repo.RemoteURL, "/")
	rest, download := strings.CutPrefix(p, crates)
	if !download {
		return get(ctx, client, remote+"/"+p)
	}
	name, version, _ := strings.Cut(strings.TrimSuffix(rest, "/download"), "/")
	if !strings.HasSuffix(rest, "/download") || !validName.MatchString(name) || !validVersion.MatchString(version) {
		return nil, fmt.Errorf("%w: %s is no crate download", core.ErrNotFound, p)
	}
	dl, err := remoteDL(ctx, client, remote)
	if err != nil {
		return nil, err
	}
	// The remote's index gives the name as published, which its downloads need, and the checksum.
	line, err := remoteLine(ctx, client, remote, name, version)
	if err != nil {
		return nil, err
	}
	return get(ctx, client, expandDL(dl, line))
}

// expandDL is the download address of a version by the dl of a config.json: a template of the markers cargo
// defines, or a base cargo appends /<crate>/<version>/download to.
func expandDL(
	dl string,
	line indexLine,
) string {
	if !strings.Contains(dl, "{") {
		return dl + "/" + line.Name + "/" + line.Vers + "/download"
	}
	return strings.NewReplacer(
		"{crate}", line.Name,
		"{version}", line.Vers,
		"{prefix}", prefix(line.Name),
		"{lowerprefix}", strings.ToLower(prefix(line.Name)),
		"{sha256-checksum}", line.Cksum,
	).Replace(dl)
}

// remoteDL reads where the remote's config.json says its crates are downloaded from.
func remoteDL(
	ctx context.Context,
	client *http.Client,
	remote string,
) (string, error) {
	resp, err := get(ctx, client, remote+"/"+configPath)
	if err != nil {
		return "", err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: the config.json of %s answered %s", core.ErrRemote, remote, resp.Status)
	}
	var config struct {
		DL string `json:"dl"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRemoteConfig)).Decode(&config); err != nil {
		return "", fmt.Errorf("%w: the config.json of %s: %w", core.ErrRemote, remote, err)
	}
	if config.DL == "" {
		return "", fmt.Errorf("%w: no dl in the config.json of %s", core.ErrRemote, remote)
	}
	return strings.TrimSuffix(config.DL, "/"), nil
}

// remoteLine reads the line of a version in the remote's index file of a crate.
func remoteLine(
	ctx context.Context,
	client *http.Client,
	remote string,
	name string,
	version string,
) (indexLine, error) {
	resp, err := get(ctx, client, remote+"/"+indexPath(name))
	if err != nil {
		return indexLine{}, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode == http.StatusNotFound {
		return indexLine{}, fmt.Errorf("%w: no crate %s in %s", core.ErrNotFound, name, remote)
	}
	if resp.StatusCode != http.StatusOK {
		return indexLine{}, fmt.Errorf("%w: the index of %s in %s answered %s", core.ErrRemote, name, remote, resp.Status)
	}
	raw, err := readIndex(resp.Body, name, remote)
	if err != nil {
		return indexLine{}, err
	}
	for l := range bytes.Lines(raw) {
		var line indexLine
		if json.Unmarshal(l, &line) != nil || line.Vers != version || !strings.EqualFold(line.Name, name) {
			continue
		}
		// Both go into the download address: the remote must not steer it elsewhere.
		if !validName.MatchString(line.Name) || !checksum.MatchString(line.Cksum) {
			return indexLine{}, fmt.Errorf("%w: the index of %s in %s gives an invalid name or checksum", core.ErrRemote, name, remote)
		}
		return line, nil
	}
	return indexLine{}, fmt.Errorf("%w: no version %s of %s in %s", core.ErrNotFound, version, name, remote)
}

func get(
	ctx context.Context,
	client *http.Client,
	target string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: request %s: %w", core.ErrRemote, target, err)
	}
	req.Header.Set("User-Agent", core.UserAgent)
	return client.Do(req)
}
