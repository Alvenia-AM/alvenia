// SPDX-License-Identifier: EUPL-1.2

package terraform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

// maxRemoteDocument bounds a list or a document a remote registry answers.
const maxRemoteDocument = 16 << 20

// platform is an operating system and architecture a provider version is built for.
type platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// providerVersion is a version of a provider as the registry protocol lists it.
type providerVersion struct {
	Version   string     `json:"version"`
	Protocols []string   `json:"protocols"`
	Platforms []platform `json:"platforms"`
}

// download is what the registry protocol answers for a provider version on a platform.
type download struct {
	Protocols           []string        `json:"protocols"`
	OS                  string          `json:"os"`
	Arch                string          `json:"arch"`
	Filename            string          `json:"filename"`
	DownloadURL         string          `json:"download_url"`
	ShasumsURL          string          `json:"shasums_url"`
	ShasumsSignatureURL string          `json:"shasums_signature_url"`
	Shasum              string          `json:"shasum"`
	SigningKeys         json.RawMessage `json:"signing_keys"`
}

// mirrorArchive is an archive the network mirror protocol lists for a platform.
type mirrorArchive struct {
	URL    string   `json:"url"`
	Hashes []string `json:"hashes"`
}

// serveRegistry answers the registry and mirror protocols, reporting whether p is one of their paths.
func serveRegistry(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) bool {
	parts := strings.Split(p, "/")
	ctx := r.Context()
	switch {
	case len(parts) == 6 && parts[0] == "v1" && parts[1] == "modules" && parts[5] == "versions":
		m := module{Namespace: parts[2], Name: parts[3], System: parts[4]}
		if !validModule(m) {
			return false
		}
		var versions []string
		err := svc.EachLeaf(ctx, repo, func(leaf meta.Repository) error {
			found, err := moduleVersions(ctx, svc, leaf, m)
			versions = appendNew(versions, found...)
			return err
		})
		respond(w, r, svc, err, len(versions) > 0, func() any {
			list := make([]map[string]string, len(versions))
			for i, v := range versions {
				list[i] = map[string]string{"version": v}
			}
			return map[string]any{"modules": []any{map[string]any{"versions": list}}}
		})
	case len(parts) == 7 && parts[0] == "v1" && parts[1] == "modules" && parts[6] == "download":
		m := module{Namespace: parts[2], Name: parts[3], System: parts[4], Version: parts[5]}
		if !validModule(m) || !validVersion.MatchString(m.Version) {
			return false
		}
		var location string
		err := svc.FirstLeaf(ctx, repo, func(leaf meta.Repository) error {
			var err error
			location, err = moduleLocation(r, svc, leaf, m)
			return err
		})
		if err != nil {
			svc.WriteError(w, r, err)
			return true
		}
		w.Header().Set("X-Terraform-Get", location)
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 5 && parts[0] == "v1" && parts[1] == "providers" && parts[4] == "versions":
		ns, providerType := parts[2], parts[3]
		if !validNamespace.MatchString(ns) || !validType.MatchString(providerType) {
			return false
		}
		var versions []providerVersion
		err := svc.EachLeaf(ctx, repo, func(leaf meta.Repository) error {
			found, err := providerVersions(ctx, svc, leaf, ns, providerType)
			for _, v := range found {
				i := slices.IndexFunc(versions, func(seen providerVersion) bool {
					return seen.Version == v.Version
				})
				if i < 0 {
					versions = append(versions, v)
					continue
				}
				// A platform is downloaded from the first member holding it, as FirstLeaf looks for it.
				for _, each := range v.Platforms {
					if !slices.Contains(versions[i].Platforms, each) {
						versions[i].Platforms = append(versions[i].Platforms, each)
					}
				}
			}
			return err
		})
		respond(w, r, svc, err, len(versions) > 0, func() any {
			return map[string]any{"versions": versions}
		})
	case len(parts) == 8 && parts[0] == "v1" && parts[1] == "providers" && parts[5] == "download":
		pv := provider{Namespace: parts[2], Type: parts[3], Version: parts[4], OS: parts[6], Arch: parts[7]}
		if !validProvider(pv) {
			return false
		}
		var d download
		err := svc.FirstLeaf(ctx, repo, func(leaf meta.Repository) error {
			var err error
			d, err = providerDownload(r, svc, leaf, pv)
			return err
		})
		respond(w, r, svc, err, true, func() any {
			return d
		})
	case len(parts) == 5 && parts[0] == "providers" && (parts[4] == sumsFile || parts[4] == sumsFile+".sig") && repo.Type == meta.Hosted:
		pv := provider{Namespace: parts[1], Type: parts[2], Version: parts[3]}
		if !validNamespace.MatchString(pv.Namespace) || !validType.MatchString(pv.Type) || !validVersion.MatchString(pv.Version) {
			return false
		}
		sums, err := hostedSums(ctx, svc, repo, pv)
		if err == nil && parts[4] != sumsFile {
			var keys []*signing.Key
			if keys, err = svc.SigningKeys(ctx, repo); err == nil {
				sums, err = signing.Detached(keys, sums, signing.Binary)
			}
		}
		if err != nil {
			svc.WriteError(w, r, err)
			return true
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(sums))
	case len(parts) == 4 && strings.Contains(parts[0], ".") && strings.HasSuffix(parts[3], ".json"):
		serveMirror(w, r, repo, svc, parts)
	default:
		return false
	}
	return true
}

// respond answers what build gives, or the error, or a 404 when nothing was found.
func respond(
	w http.ResponseWriter,
	r *http.Request,
	svc *core.Service,
	err error,
	found bool,
	build func() any,
) {
	switch {
	case err != nil:
		svc.WriteError(w, r, err)
	case !found:
		http.NotFound(w, r)
	default:
		core.WriteJSON(w, r, build())
	}
}

func validModule(
	m module,
) bool {
	return validNamespace.MatchString(m.Namespace) && validNamespace.MatchString(m.Name) && validSystem.MatchString(m.System)
}

func validProvider(
	pv provider,
) bool {
	return validNamespace.MatchString(pv.Namespace) && validType.MatchString(pv.Type) && validVersion.MatchString(pv.Version) &&
		validPlatform.MatchString(pv.OS) && validPlatform.MatchString(pv.Arch)
}

// appendNew appends the values list does not hold yet, in their order.
func appendNew(
	list []string,
	values ...string,
) []string {
	for _, v := range values {
		if !slices.Contains(list, v) {
			list = append(list, v)
		}
	}
	return list
}

// modulePath is where a module version's archive is, in a hosted repository or a proxy's cache.
func modulePath(
	m module,
) string {
	return "modules/" + m.Namespace + "/" + m.Name + "/" + m.System + "/" + m.Version + ".tar.gz"
}

// providerPath is where a provider version's file is, an archive or its sums.
func providerPath(
	pv provider,
	file string,
) string {
	return "providers/" + pv.Namespace + "/" + pv.Type + "/" + pv.Version + "/" + file
}

// sumsFile is the file listing a provider version's archives with their SHA-256, as the registries name it.
const sumsFile = "SHA256SUMS"

// moduleVersions lists the versions of m a leaf holds: a hosted repository's archives, a proxy's remote list.
func moduleVersions(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	m module,
) ([]string, error) {
	if leaf.Type == meta.Proxy {
		var list struct {
			Modules []struct {
				Versions []struct {
					Version string `json:"version"`
				} `json:"versions"`
			} `json:"modules"`
		}
		if err := remoteJSON(ctx, svc, leaf, "v1/modules/"+m.Namespace+"/"+m.Name+"/"+m.System+"/versions", &list); err != nil {
			return nil, err
		}
		var versions []string
		for _, mod := range list.Modules {
			for _, v := range mod.Versions {
				versions = append(versions, v.Version)
			}
		}
		return versions, nil
	}
	assets, err := svc.IndexedUnder(ctx, leaf, "modules/"+m.Namespace+"/"+m.Name+"/"+m.System+"/")
	if err != nil {
		return nil, err
	}
	versions := make([]string, 0, len(assets))
	for _, a := range assets {
		var held module
		if err := json.Unmarshal(a.Attributes, &held); err != nil {
			return nil, fmt.Errorf("module %s in %s: %w", a.Path, leaf.Name, err)
		}
		versions = append(versions, held.Version)
	}
	return versions, nil
}

// moduleLocation is the address Terraform downloads m from, signed: a hosted archive, or the archive a proxy
// keeps, the folder of the module in it given after //, as go-getter reads it.
func moduleLocation(
	r *http.Request,
	svc *core.Service,
	leaf meta.Repository,
	m module,
) (string, error) {
	if leaf.Type != meta.Proxy {
		if _, err := svc.AssetAt(r.Context(), leaf, modulePath(m)); err != nil {
			return "", err
		}
		return svc.SignedURL(r, leaf, modulePath(m)), nil
	}
	c, err := svc.Get(r.Context(), leaf, "v1/modules/"+m.Namespace+"/"+m.Name+"/"+m.System+"/"+m.Version+"/download")
	if err != nil {
		return "", err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	raw, err := readRemote(c.Body, "the location of "+modulePath(m))
	if err != nil {
		return "", err
	}
	_, subdir, kept := archiveOf(string(raw))
	// A location Alvenia cannot keep, a Git repository elsewhere than GitHub for one, is passed on as it is.
	if !kept {
		return string(raw), nil
	}
	return withSubdir(svc.SignedURL(r, leaf, modulePath(m)), subdir), nil
}

// withSubdir puts subdir after // in address, before its query, where go-getter reads it.
func withSubdir(
	address string,
	subdir string,
) string {
	if subdir == "" {
		return address
	}
	base, query, hasQuery := strings.Cut(address, "?")
	if hasQuery {
		query = "?" + query
	}
	return base + "//" + subdir + query
}

// providerVersions lists the versions of a provider a leaf holds, with their protocols and platforms.
func providerVersions(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	namespace string,
	providerType string,
) ([]providerVersion, error) {
	if leaf.Type == meta.Proxy {
		var list struct {
			Versions []providerVersion `json:"versions"`
		}
		err := remoteJSON(ctx, svc, leaf, "v1/providers/"+namespace+"/"+providerType+"/versions", &list)
		return list.Versions, err
	}
	archives, err := hostedArchives(ctx, svc, leaf, "providers/"+namespace+"/"+providerType+"/")
	if err != nil {
		return nil, err
	}
	var versions []providerVersion
	for _, a := range archives {
		i := slices.IndexFunc(versions, func(v providerVersion) bool {
			return v.Version == a.Version
		})
		if i < 0 {
			versions = append(versions, providerVersion{Version: a.Version, Protocols: a.Protocols})
			i = len(versions) - 1
		}
		versions[i].Platforms = append(versions[i].Platforms, platform{OS: a.OS, Arch: a.Arch})
	}
	return versions, nil
}

// heldArchive is a provider archive a hosted repository holds, with its digest.
type heldArchive struct {
	provider
	file   string
	digest string
}

// hostedArchives reads the provider archives a hosted repository holds under prefix.
func hostedArchives(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	prefix string,
) ([]heldArchive, error) {
	assets, err := svc.IndexedUnder(ctx, leaf, prefix)
	if err != nil {
		return nil, err
	}
	archives := make([]heldArchive, 0, len(assets))
	for _, a := range assets {
		held := heldArchive{file: a.Path[strings.LastIndex(a.Path, "/")+1:], digest: string(a.Digest)}
		if err := json.Unmarshal(a.Attributes, &held.provider); err != nil {
			return nil, fmt.Errorf("provider %s in %s: %w", a.Path, leaf.Name, err)
		}
		archives = append(archives, held)
	}
	return archives, nil
}

// hostedSums is the SHA256SUMS of a provider version a hosted repository holds, as goreleaser writes it.
func hostedSums(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
	pv provider,
) ([]byte, error) {
	archives, err := hostedArchives(ctx, svc, leaf, providerPath(pv, ""))
	if err != nil {
		return nil, err
	}
	if len(archives) == 0 {
		return nil, fmt.Errorf("%w: no version %s of %s/%s in %s", core.ErrNotFound, pv.Version, pv.Namespace, pv.Type, leaf.Name)
	}
	var sums strings.Builder
	for _, a := range archives {
		sums.WriteString(a.digest + "  " + a.file + "\n")
	}
	return []byte(sums.String()), nil
}

// providerDownload is the registry's answer for a provider version on a platform, its addresses signed: a hosted
// archive with the repository's keys, or a proxy's remote answer, its files kept by the proxy.
func providerDownload(
	r *http.Request,
	svc *core.Service,
	leaf meta.Repository,
	pv provider,
) (download, error) {
	file := archiveName(pv.Type, pv.Version, pv.OS, pv.Arch)
	var d download
	if leaf.Type == meta.Proxy {
		err := remoteJSON(r.Context(), svc, leaf, "v1/providers/"+pv.Namespace+"/"+pv.Type+"/"+pv.Version+"/download/"+pv.OS+"/"+pv.Arch, &d)
		if err != nil {
			return download{}, err
		}
		if d.Filename != file {
			return download{}, fmt.Errorf("%w: the remote names %q, not %s", core.ErrRemote, d.Filename, file)
		}
	} else {
		a, err := svc.AssetAt(r.Context(), leaf, providerPath(pv, file))
		if err != nil {
			return download{}, err
		}
		var held provider
		if err := json.Unmarshal(a.Attributes, &held); err != nil {
			return download{}, fmt.Errorf("provider %s in %s: %w", a.Path, leaf.Name, err)
		}
		keys, err := publicKeys(r.Context(), svc, leaf)
		if err != nil {
			return download{}, err
		}
		d = download{Protocols: held.Protocols, OS: pv.OS, Arch: pv.Arch, Filename: file, Shasum: string(a.Digest), SigningKeys: keys}
	}
	d.DownloadURL = svc.SignedURL(r, leaf, providerPath(pv, file))
	d.ShasumsURL = svc.SignedURL(r, leaf, providerPath(pv, sumsFile))
	d.ShasumsSignatureURL = svc.SignedURL(r, leaf, providerPath(pv, sumsFile+".sig"))
	return d, nil
}

// publicKeys are the keys a hosted repository signs SHA256SUMS with, as the registry protocol lists them.
func publicKeys(
	ctx context.Context,
	svc *core.Service,
	leaf meta.Repository,
) (json.RawMessage, error) {
	keys, err := svc.SigningKeys(ctx, leaf)
	if err != nil {
		return nil, err
	}
	type gpgKey struct {
		KeyID      string `json:"key_id"`
		ASCIIArmor string `json:"ascii_armor"`
	}
	listed := make([]gpgKey, 0, len(keys))
	for _, k := range keys {
		armored, err := k.Public()
		if err != nil {
			return nil, err
		}
		listed = append(listed, gpgKey{KeyID: k.KeyID(), ASCIIArmor: armored})
	}
	return json.Marshal(map[string]any{"gpg_public_keys": listed})
}

// serveMirror answers the network mirror protocol: <hostname>/<namespace>/<type>/index.json lists a provider's
// versions, <hostname>/<namespace>/<type>/<version>.json its archives, with their signed address and hash. A
// hosted repository serves its providers whatever the hostname; a proxy, those of its remote's host.
func serveMirror(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	parts []string,
) {
	host, ns, providerType, file := parts[0], parts[1], parts[2], parts[3]
	if !validNamespace.MatchString(ns) || !validType.MatchString(providerType) {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	if file == "index.json" {
		versions := map[string]struct{}{}
		err := svc.EachLeaf(ctx, repo, func(leaf meta.Repository) error {
			if err := requireMirror(leaf, host); err != nil {
				return err
			}
			found, err := providerVersions(ctx, svc, leaf, ns, providerType)
			for _, v := range found {
				versions[v.Version] = struct{}{}
			}
			return err
		})
		respond(w, r, svc, err, len(versions) > 0, func() any {
			return map[string]any{"versions": versions}
		})
		return
	}
	pv := provider{Namespace: ns, Type: providerType, Version: strings.TrimSuffix(file, ".json")}
	if !validVersion.MatchString(pv.Version) {
		http.NotFound(w, r)
		return
	}
	var archives map[string]mirrorArchive
	err := svc.FirstLeaf(ctx, repo, func(leaf meta.Repository) error {
		if err := requireMirror(leaf, host); err != nil {
			return err
		}
		var err error
		archives, err = mirrorArchives(r, svc, leaf, pv)
		return err
	})
	respond(w, r, svc, err, true, func() any {
		return map[string]any{"archives": archives}
	})
}

// requireMirror is ErrNotFound unless leaf serves the providers of host: a proxy, those of its remote only.
func requireMirror(
	leaf meta.Repository,
	host string,
) error {
	if leaf.Type != meta.Proxy {
		return nil
	}
	if remote, err := url.Parse(leaf.RemoteURL); err == nil && strings.EqualFold(remote.Host, host) {
		return nil
	}
	return fmt.Errorf("%w: %s mirrors no %s", core.ErrNotFound, leaf.Name, host)
}

// readRemote reads what of a remote, refusing it past maxRemoteDocument rather than cutting it.
func readRemote(
	body io.Reader,
	what string,
) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxRemoteDocument+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: read %s: %w", core.ErrRemote, what, err)
	case len(raw) > maxRemoteDocument:
		return nil, fmt.Errorf("%w: %s passes %d MiB", core.ErrRemote, what, maxRemoteDocument>>20)
	}
	return raw, nil
}

// mirrorArchives lists the archives of a provider version a leaf holds by platform, read from its SHA256SUMS.
func mirrorArchives(
	r *http.Request,
	svc *core.Service,
	leaf meta.Repository,
	pv provider,
) (map[string]mirrorArchive, error) {
	var sums []byte
	if leaf.Type == meta.Proxy {
		c, err := svc.Get(r.Context(), leaf, providerPath(pv, sumsFile))
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = c.Body.Close()
		}()
		if sums, err = readRemote(c.Body, "the sums of "+pv.Version); err != nil {
			return nil, err
		}
	} else {
		var err error
		if sums, err = hostedSums(r.Context(), svc, leaf, pv); err != nil {
			return nil, err
		}
	}
	archives := map[string]mirrorArchive{}
	prefix := "terraform-provider-" + pv.Type + "_" + pv.Version + "_"
	for line := range strings.Lines(string(sums)) {
		digest, file, ok := strings.Cut(strings.TrimSpace(line), "  ")
		name, found := strings.CutPrefix(file, prefix)
		platformName, zip := strings.CutSuffix(name, ".zip")
		system, arch, both := strings.Cut(platformName, "_")
		// A remote's line naming no plain platform or digest is not listed: its file name would make the archive's
		// path, its digest the hash Terraform checks.
		if !ok || !found || !zip || !both || !validPlatform.MatchString(system) || !validPlatform.MatchString(arch) || !validSum.MatchString(digest) {
			continue
		}
		archives[platformName] = mirrorArchive{URL: svc.SignedURL(r, leaf, providerPath(pv, file)), Hashes: []string{"zh:" + digest}}
	}
	if len(archives) == 0 {
		return nil, fmt.Errorf("%w: no archive of %s %s in %s", core.ErrNotFound, pv.Type, pv.Version, leaf.Name)
	}
	return archives, nil
}

// remoteJSON decodes the document at p of a proxy, fetched or cached.
func remoteJSON(
	ctx context.Context,
	svc *core.Service,
	proxy meta.Repository,
	p string,
	v any,
) error {
	c, err := svc.Get(ctx, proxy, p)
	if err != nil {
		return err
	}
	defer func() {
		_ = c.Body.Close()
	}()
	if err := json.NewDecoder(io.LimitReader(c.Body, maxRemoteDocument)).Decode(v); err != nil {
		return fmt.Errorf("%w: %s of %s: %w", core.ErrRemote, p, proxy.Name, err)
	}
	return nil
}
