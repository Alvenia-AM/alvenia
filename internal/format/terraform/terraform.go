// SPDX-License-Identifier: EUPL-1.2

// Package terraform serves Terraform and OpenTofu registries, modules and providers: hosted, proxy and group.
//
// A hosted repository receives a module's archive by PUT at modules/<namespace>/<name>/<system>/<version>.tar.gz
// and a provider's at providers/<namespace>/<type>/<version>/terraform-provider-<type>_<version>_<os>_<arch>.zip,
// each once. It serves both registry protocols under v1/modules/ and v1/providers/, and the network mirror protocol
// of providers under <hostname>/<namespace>/<type>/, lists computed from the database; the SHA256SUMS of a provider
// version is signed with the repository's key. A proxy serves a public registry the same ways: lists passed on and
// archives kept, a module the registry sends to GitHub downloaded from there once. A group merges its members'
// lists and sends a download to the first member holding the version.
//
// A client reaches a repository by a host block of its ~/.terraformrc naming the repository's v1/modules/ and
// v1/providers/, or with no configuration through the server's /.well-known/terraform.json, the namespace of an
// address then naming <organization>__<repository>__<namespace>. Terraform sends no credentials with a download:
// an archive's address is signed, read without them for a few minutes; a ~/.netrc gives them too.
package terraform

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/format/terraform/address"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// Name is the format's name.
	Name = "terraform"
	// frontPrefix is where the server's discovery document sends registry requests.
	frontPrefix = "/terraform/v1/"
	// discoveryPath is where a registry publishes the addresses of its services.
	discoveryPath = ".well-known/terraform.json"
)

var (
	// validNamespace is a namespace or module name, as Terraform's registry addresses take it.
	validNamespace = address.ValidNamespace
	// validSystem is a module's target system, such as aws.
	validSystem = regexp.MustCompile(`^[0-9a-z]{1,64}$`)
	// validType is a provider type, such as random: no underscore, unlike a namespace.
	validType = regexp.MustCompile(`^[0-9a-z](?:[0-9a-z-]{0,62}[0-9a-z])?$`)
	// validVersion is a semantic version, as the registries list them.
	validVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	// validSum is a SHA-256 in hex, as SHA256SUMS lists it.
	validSum = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// validPlatform is an operating system or architecture, such as linux or amd64.
	validPlatform = regexp.MustCompile(`^[0-9a-z]{1,32}$`)
)

// Format is the Terraform format.
type Format struct{}

var (
	_ core.Format  = Format{}
	_ core.Signer  = Format{}
	_ core.Fetcher = Format{}
	_ core.Fronted = Format{}
)

func (Format) Name() string {
	return Name
}

func (Format) SignsIndexes() {}

// Mutable is true for the lists a registry changes: the versions of a module or a provider. An archive, a
// download address and a provider version's sums never change.
func (Format) Mutable(
	p string,
) bool {
	return strings.HasSuffix(p, "/versions")
}

func (Format) Handler(
	repo meta.Repository,
	svc *core.Service,
) http.Handler {
	files := svc.FileHandler(repo, func(w http.ResponseWriter, r *http.Request, p string) {
		upload(w, r, repo, svc, p)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			files.ServeHTTP(w, r)
			return
		}
		if serveRegistry(w, r, repo, svc, p) {
			return
		}
		files.ServeHTTP(w, r)
	})
}

// Front serves the discovery document of the server and the registry addresses it names, whose namespace is
// <organization>__<repository>__<namespace>.
func (Format) Front(
	svc *core.Service,
) map[string]http.Handler {
	return map[string]http.Handler{
		"GET /" + discoveryPath: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			core.WriteJSON(w, r, map[string]string{"modules.v1": frontPrefix + "modules/", "providers.v1": frontPrefix + "providers/"})
		}),
		// Read only: a module or a provider is published to its repository's own address.
		"GET " + frontPrefix: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			kind, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, frontPrefix), "/")
			namespace, rest, _ := strings.Cut(rest, "/")
			org, repo, namespace, ok := address.Split(namespace)
			if (kind != "modules" && kind != "providers") || !ok {
				http.NotFound(w, r)
				return
			}
			svc.Dispatch(w, r, org, repo, "v1/"+kind+"/"+namespace+"/"+rest, Name)
		}),
	}
}
