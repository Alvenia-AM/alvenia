// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// manifestTypes are the manifests a proxy accepts, multi-platform indexes first.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

var challengeParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// Fetch asks the remote registry for a manifest or a blob, answering its Bearer challenge
// with an anonymous token when it sends one.
func (*Format) Fetch(
	ctx context.Context,
	client *http.Client,
	repo meta.Repository,
	p string,
) (*http.Response, error) {
	rt, ok := parseRoute(p)
	if !ok || (rt.Kind != "manifests" && rt.Kind != "blobs" && rt.Kind != "referrers") {
		return nil, fmt.Errorf("%s is not a manifest, a blob or a list of referrers: %w", p, core.ErrNotFound)
	}
	base := strings.TrimSuffix(repo.RemoteURL, "/")
	image := rt.Image
	// Docker Hub keeps official images under library/, which clients leave out.
	if u, err := url.Parse(base); err == nil && strings.HasSuffix(u.Host, "docker.io") && !strings.Contains(image, "/") {
		image = "library/" + image
	}
	target := base + "/v2/" + image + "/" + rt.Kind + "/" + rt.Ref
	resp, err := get(ctx, client, target, rt.Kind, "")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	_ = resp.Body.Close()
	token, err := challengeToken(ctx, client, challenge)
	if err != nil {
		return nil, err
	}
	return get(ctx, client, target, rt.Kind, token)
}

func get(
	ctx context.Context,
	client *http.Client,
	target string,
	kind string,
	token string,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", core.UserAgent)
	switch kind {
	case "manifests":
		req.Header.Set("Accept", manifestTypes)
	case "referrers":
		req.Header.Set("Accept", indexType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return client.Do(req)
}

// challengeToken follows a Bearer challenge to the token service it names, with the proxy's credentials if any.
func challengeToken(
	ctx context.Context,
	client *http.Client,
	challenge string,
) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("%w: remote asks for %q authentication", core.ErrRemote, scheme)
	}
	values := url.Values{}
	realm := ""
	for _, m := range challengeParam.FindAllStringSubmatch(params, -1) {
		if m[1] == "realm" {
			realm = m[2]
		} else {
			values.Set(m[1], m[2])
		}
	}
	if realm == "" {
		return "", fmt.Errorf("%w: Bearer challenge without realm", core.ErrRemote)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm+"?"+values.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("%w: token request: %v", core.ErrRemote, err)
	}
	req.Header.Set("User-Agent", core.UserAgent)
	// A registry such as Docker Hub issues a proxy's token for its account, as docker login does.
	core.AuthorizeTokenRequest(client, req)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: token request: %v", core.ErrRemote, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: token service answered %s", core.ErrRemote, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("%w: token response: %v", core.ErrRemote, err)
	}
	if body.Token == "" && body.AccessToken == "" {
		return "", fmt.Errorf("%w: token service returned no token", core.ErrRemote)
	}
	if body.Token != "" {
		return body.Token, nil
	}
	return body.AccessToken, nil
}
