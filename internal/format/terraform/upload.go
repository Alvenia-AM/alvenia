// SPDX-License-Identifier: EUPL-1.2

package terraform

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// validProtocol is a provider protocol version, such as 5.0.
var validProtocol = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}$`)

// module is what an index says of a module version, kept as its archive's attributes.
type module struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	System    string `json:"system"`
	Version   string `json:"version"`
}

// provider is what an index says of a provider archive, one platform of a version, kept as its attributes.
type provider struct {
	Namespace string   `json:"namespace"`
	Type      string   `json:"type"`
	Version   string   `json:"version"`
	OS        string   `json:"os"`
	Arch      string   `json:"arch"`
	Protocols []string `json:"protocols"`
}

// archiveName is the file name of a provider archive, as goreleaser and every registry name it.
func archiveName(
	providerType string,
	version string,
	os string,
	arch string,
) string {
	return "terraform-provider-" + providerType + "_" + version + "_" + os + "_" + arch + ".zip"
}

// parseModule reads modules/<namespace>/<name>/<system>/<version>.tar.gz.
func parseModule(
	p string,
) (module, bool) {
	parts := strings.Split(p, "/")
	if len(parts) != 5 || parts[0] != "modules" {
		return module{}, false
	}
	version, ok := strings.CutSuffix(parts[4], ".tar.gz")
	m := module{Namespace: parts[1], Name: parts[2], System: parts[3], Version: version}
	return m, ok && validNamespace.MatchString(m.Namespace) && validNamespace.MatchString(m.Name) &&
		validSystem.MatchString(m.System) && validVersion.MatchString(m.Version)
}

// parseProvider reads providers/<namespace>/<type>/<version>/<archive>, the archive named for its platform.
func parseProvider(
	p string,
) (provider, bool) {
	parts := strings.Split(p, "/")
	if len(parts) != 5 || parts[0] != "providers" {
		return provider{}, false
	}
	pv := provider{Namespace: parts[1], Type: parts[2], Version: parts[3]}
	if !validNamespace.MatchString(pv.Namespace) || !validType.MatchString(pv.Type) || !validVersion.MatchString(pv.Version) {
		return provider{}, false
	}
	platform, ok := strings.CutPrefix(parts[4], "terraform-provider-"+pv.Type+"_"+pv.Version+"_")
	platform, zip := strings.CutSuffix(platform, ".zip")
	pv.OS, pv.Arch, _ = strings.Cut(platform, "_")
	return pv, ok && zip && validPlatform.MatchString(pv.OS) && validPlatform.MatchString(pv.Arch)
}

// upload stores a module or a provider archive, once, at its path: the path names what it holds.
func upload(
	w http.ResponseWriter,
	r *http.Request,
	repo meta.Repository,
	svc *core.Service,
	p string,
) {
	var attributes any
	var component meta.ComponentKey
	var magic []byte
	contentType, kind := "application/gzip", "gzipped tar"
	if m, ok := parseModule(p); ok {
		attributes, magic = m, []byte{0x1f, 0x8b}
		component = meta.ComponentKey{Namespace: m.Namespace, Name: m.Name + "/" + m.System, Version: m.Version}
	} else if pv, ok := parseProvider(p); ok {
		pv.Protocols = []string{"5.0"}
		if q := r.URL.Query().Get("protocols"); q != "" {
			pv.Protocols = strings.Split(q, ",")
		}
		for _, protocol := range pv.Protocols {
			if !validProtocol.MatchString(protocol) {
				http.Error(w, "protocols are versions such as 5.0, separated by commas", http.StatusBadRequest)
				return
			}
		}
		attributes, magic, contentType, kind = pv, []byte("PK\x03\x04"), "application/zip", "zip"
		component = meta.ComponentKey{Namespace: pv.Namespace, Name: pv.Type, Version: pv.Version}
	} else {
		http.Error(w, "upload a module at modules/<namespace>/<name>/<system>/<version>.tar.gz, or a provider at "+
			"providers/<namespace>/<type>/<version>/terraform-provider-<type>_<version>_<os>_<arch>.zip", http.StatusBadRequest)
		return
	}
	body := bufio.NewReader(r.Body)
	if start, err := body.Peek(len(magic)); err != nil || !bytes.Equal(start, magic) {
		http.Error(w, "not a "+kind+" archive", http.StatusBadRequest)
		return
	}
	raw, err := json.Marshal(attributes)
	if err != nil {
		svc.WriteError(w, r, err)
		return
	}
	_, err = svc.Store(r.Context(), repo, core.Upload{
		Path:        p,
		ContentType: contentType,
		Component:   &component,
		Attributes:  raw,
		New:         true,
	}, body)
	switch {
	case errors.Is(err, core.ErrExists):
		http.Error(w, "already exists: "+p, http.StatusBadRequest)
	case err != nil:
		svc.WriteError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}
