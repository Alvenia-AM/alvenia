// SPDX-License-Identifier: EUPL-1.2

package terraform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// githubSource is a module a registry sends to a GitHub repository by Git: its owner, repository, folder and tag.
var githubSource = regexp.MustCompile(`^git::https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?(//[^?]*)?\?ref=([A-Za-z0-9_./+-]+)$`)

// archiveOf is where a proxy downloads the archive of a module whose registry gives location, and the folder of
// the module in it: a GitHub repository's tarball, its one top folder first, or an archive the location names.
// It is false for a location a proxy cannot keep.
func archiveOf(
	location string,
) (archive string, subdir string, ok bool) {
	if m := githubSource.FindStringSubmatch(location); m != nil {
		return "https://codeload.github.com/" + m[1] + "/" + m[2] + "/tar.gz/" + m[4], "*" + strings.TrimPrefix(m[3], "/"), true
	}
	address, query, _ := strings.Cut(location, "?")
	scheme, rest, ok := strings.Cut(address, "://")
	address, subdir, _ = strings.Cut(rest, "//")
	isArchive := strings.HasSuffix(address, ".tar.gz") || strings.HasSuffix(address, ".tgz")
	if !ok || (scheme != "https" && scheme != "http") || !isArchive {
		return "", "", false
	}
	if query != "" {
		address += "?" + query
	}
	return scheme + "://" + address, subdir, true
}

// Fetch reads a proxy's remote registry: its discovery document, the lists and documents its services answer,
// the location of a module version, and the archives and sums a proxy keeps.
func (Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	p string,
) (*http.Response, error) {
	// The paths the registry and the mirror build are of plain segments: any other reaches nothing of the remote.
	for _, segment := range strings.Split(p, "/") {
		if !remoteSegment.MatchString(segment) {
			return nil, fmt.Errorf("%w: %s", core.ErrNotFound, p)
		}
	}
	services, err := discover(ctx, client, strings.TrimSuffix(repo.RemoteURL, "/"))
	if err != nil {
		return nil, err
	}
	service := "modules.v1"
	if strings.HasPrefix(p, "v1/providers/") || strings.HasPrefix(p, "providers/") {
		service = "providers.v1"
	}
	base, err := services.address(service)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(p, "v1/modules/") && strings.HasSuffix(p, "/download"):
		location, err := moduleDownload(ctx, client, base+strings.TrimPrefix(p, "v1/modules/"))
		if err != nil {
			return nil, err
		}
		return document(location), nil
	case strings.HasPrefix(p, "v1/modules/"), strings.HasPrefix(p, "v1/providers/"):
		return get(ctx, client, base+strings.TrimPrefix(strings.TrimPrefix(p, "v1/modules/"), "v1/providers/"))
	}
	if m, ok := parseModule(p); ok {
		location, err := moduleDownload(ctx, client, base+m.Namespace+"/"+m.Name+"/"+m.System+"/"+m.Version+"/download")
		if err != nil {
			return nil, err
		}
		archive, _, ok := archiveOf(location)
		if !ok {
			return nil, fmt.Errorf("%w: %s comes from %s, which a proxy does not keep", core.ErrNotFound, p, location)
		}
		return get(ctx, client, archive)
	}
	return providerFile(ctx, client, base, p)
}

// remoteSegment is a segment of a path a proxy asks its remote for.
var remoteSegment = regexp.MustCompile(`^[0-9A-Za-z_][0-9A-Za-z._+-]{0,127}$`)

// remoteServices are the addresses a registry's discovery document gives its services, by name.
type remoteServices map[string]string

// address is the address of service, ErrNotFound when the registry offers none.
func (s remoteServices) address(
	service string,
) (string, error) {
	if a := s[service]; a != "" {
		return a, nil
	}
	return "", fmt.Errorf("%w: the remote registry offers no %s", core.ErrNotFound, service)
}

// discover reads the discovery document of remote, its services' addresses resolved against it.
func discover(
	ctx context.Context,
	client *http.Client,
	remote string,
) (remoteServices, error) {
	base, err := url.Parse(remote + "/" + discoveryPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", core.ErrRemote, remote, err)
	}
	var doc map[string]any
	if err := getJSON(ctx, client, base.String(), &doc); err != nil {
		return nil, err
	}
	services := remoteServices{}
	for _, service := range []string{"modules.v1", "providers.v1"} {
		address, _ := doc[service].(string)
		// An address that is none, or no address, leaves the service out.
		if ref, err := url.Parse(address); address != "" && err == nil {
			services[service] = strings.TrimSuffix(base.ResolveReference(ref).String(), "/") + "/"
		}
	}
	return services, nil
}

// moduleDownload reads the location a registry gives a module version, resolved against the request, as
// Terraform resolves a relative one.
func moduleDownload(
	ctx context.Context,
	client *http.Client,
	address string,
) (string, error) {
	resp, err := get(ctx, client, address)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", fmt.Errorf("%w: %s", core.ErrNotFound, address)
	case resp.StatusCode/100 != 2:
		return "", fmt.Errorf("%w: %s answered %s", core.ErrRemote, address, resp.Status)
	}
	location := resp.Header.Get("X-Terraform-Get")
	if location == "" {
		return "", fmt.Errorf("%w: %s gave no location", core.ErrRemote, address)
	}
	if strings.HasPrefix(location, "/") || strings.HasPrefix(location, "./") || strings.HasPrefix(location, "../") {
		ref, err := url.Parse(location)
		if err != nil {
			return "", fmt.Errorf("%w: %s gave %q: %w", core.ErrRemote, address, location, err)
		}
		location = resp.Request.URL.ResolveReference(ref).String()
	}
	return location, nil
}

// providerFile fetches a provider archive, or the sums of a version and their signature, at the addresses the
// remote registry's download document gives: an archive's own platform's, the first platform's for the sums.
func providerFile(
	ctx context.Context,
	client *http.Client,
	providers string,
	p string,
) (*http.Response, error) {
	parts := strings.Split(p, "/")
	if len(parts) != 5 || parts[0] != "providers" {
		return nil, fmt.Errorf("%w: %s", core.ErrNotFound, p)
	}
	pv, ok := parseProvider(p)
	base := providers + parts[1] + "/" + parts[2] + "/" + parts[3]
	if !ok {
		if parts[4] != sumsFile && parts[4] != sumsFile+".sig" {
			return nil, fmt.Errorf("%w: %s", core.ErrNotFound, p)
		}
		var list struct {
			Versions []providerVersion `json:"versions"`
		}
		if err := getJSON(ctx, client, providers+parts[1]+"/"+parts[2]+"/versions", &list); err != nil {
			return nil, err
		}
		for _, v := range list.Versions {
			if v.Version == parts[3] && len(v.Platforms) > 0 {
				pv = provider{OS: v.Platforms[0].OS, Arch: v.Platforms[0].Arch}
				ok = true
				break
			}
		}
		if !ok {
			return nil, fmt.Errorf("%w: no version %s of %s/%s", core.ErrNotFound, parts[3], parts[1], parts[2])
		}
	}
	documentAddress := base + "/download/" + pv.OS + "/" + pv.Arch
	var d download
	if err := getJSON(ctx, client, documentAddress, &d); err != nil {
		return nil, err
	}
	address := d.DownloadURL
	switch parts[4] {
	case sumsFile:
		address = d.ShasumsURL
	case sumsFile + ".sig":
		address = d.ShasumsSignatureURL
	}
	if address == "" {
		return nil, fmt.Errorf("%w: %s gives no address for %s", core.ErrRemote, documentAddress, parts[4])
	}
	ref, err := url.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("%w: %s gives %q for %s: %w", core.ErrRemote, documentAddress, address, parts[4], err)
	}
	// A relative address is read against the document that gives it.
	documentURL, err := url.Parse(documentAddress)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", core.ErrRemote, documentAddress, err)
	}
	return get(ctx, client, documentURL.ResolveReference(ref).String())
}

// document is a response holding body, as a remote answer kept like any other.
func document(
	body string,
) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/plain"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// getJSON decodes the document at address.
func getJSON(
	ctx context.Context,
	client *http.Client,
	address string,
	v any,
) error {
	resp, err := get(ctx, client, address)
	if err != nil {
		return err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s", core.ErrNotFound, address)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: %s answered %s", core.ErrRemote, address, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxRemoteDocument)).Decode(v); err != nil {
		return fmt.Errorf("%w: %s: %w", core.ErrRemote, address, err)
	}
	return nil
}

func get(
	ctx context.Context,
	client *http.Client,
	address string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: request %s: %w", core.ErrRemote, address, err)
	}
	req.Header.Set("User-Agent", core.UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", core.ErrRemote, address, err)
	}
	return resp, nil
}
