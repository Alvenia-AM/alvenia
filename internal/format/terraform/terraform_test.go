// SPDX-License-Identifier: EUPL-1.2

package terraform

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

// remoteSum is the digest a public registry lists for its provider archive.
var remoteSum = strings.Repeat("ab", 32)

// moduleArchive and providerArchive stand for a module's gzipped tarball and a provider's zip.
var (
	moduleArchive   = []byte("\x1f\x8b module")
	providerArchive = []byte("PK\x03\x04 provider")
)

// newHosted serves a hosted repository "tf", created through the API so it gets its signing key.
func newHosted(
	t *testing.T,
) *coretest.Env {
	t.Helper()
	env := coretest.New(t, Format{})
	create(t, env, `{"name": "tf", "format": "terraform", "type": "hosted", "blob_store": "default"}`)
	return env
}

func create(
	t *testing.T,
	env *coretest.Env,
	body string,
) {
	t.Helper()
	r := env.Do(t, http.MethodPost, "/api/v1beta/organizations/default/repositories", strings.NewReader(body), http.Header{"Content-Type": {"application/json"}})
	if r.Status != http.StatusCreated {
		t.Fatalf("create = %d %s", r.Status, r.Body)
	}
}

func put(
	t *testing.T,
	env *coretest.Env,
	repo string,
	path string,
	body []byte,
) coretest.Response {
	t.Helper()
	return env.Do(t, http.MethodPut, "/repository/default/"+repo+"/"+path, bytes.NewReader(body), nil)
}

func read(
	t *testing.T,
	env *coretest.Env,
	path string,
) coretest.Response {
	t.Helper()
	r := env.Do(t, http.MethodGet, path, nil, nil)
	if r.Status != http.StatusOK && r.Status != http.StatusNoContent {
		t.Fatalf("GET %s = %d %s", path, r.Status, r.Body)
	}
	return r
}

// anonymous reads address, absolute, without credentials, as Terraform downloads an archive.
func anonymous(
	t *testing.T,
	env *coretest.Env,
	address string,
) coretest.Response {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	user := env.User
	env.User = ""
	defer func() {
		env.User = user
	}()
	return env.Do(t, http.MethodGet, u.RequestURI(), nil, nil)
}

func TestAHostedModuleIsListedAndDownloadedBySignedAddress(t *testing.T) {
	env := newHosted(t)
	for _, v := range []string{"1.0.0", "1.1.0"} {
		if r := put(t, env, "tf", "modules/acme/vpc/aws/"+v+".tar.gz", moduleArchive); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", v, r.Status, r.Body)
		}
	}
	versions := read(t, env, "/repository/default/tf/v1/modules/acme/vpc/aws/versions").Body
	if !strings.Contains(versions, `"versions":[{"version":"1.0.0"},{"version":"1.1.0"}]`) {
		t.Errorf("versions = %s", versions)
	}
	// Without configuration, the namespace names the organization and the repository.
	if front := read(t, env, "/terraform/v1/modules/default__tf__acme/vpc/aws/versions").Body; front != versions {
		t.Errorf("versions through the discovery document = %s, want %s", front, versions)
	}
	if doc := read(t, env, "/.well-known/terraform.json").Body; !strings.Contains(doc, `"modules.v1":"/terraform/v1/modules/"`) {
		t.Errorf("discovery = %s", doc)
	}
	download := read(t, env, "/repository/default/tf/v1/modules/acme/vpc/aws/1.1.0/download")
	location := download.Header.Get("X-Terraform-Get")
	if download.Status != http.StatusNoContent || !strings.Contains(location, "/repository/default/tf/modules/acme/vpc/aws/1.1.0.tar.gz?") {
		t.Fatalf("download = %d, location %q", download.Status, location)
	}
	if r := anonymous(t, env, location); r.Status != http.StatusOK || r.Body != string(moduleArchive) {
		t.Errorf("the signed address = %d %q", r.Status, r.Body)
	}
	if r := anonymous(t, env, strings.Replace(location, "1.1.0", "1.0.0", 1)); r.Status != http.StatusUnauthorized {
		t.Errorf("the signature of a version read another = %d, want 401", r.Status)
	}
	for _, p := range []string{"v1/modules/acme/vpc/aws/9.9.9/download", "v1/modules/acme/other/aws/versions"} {
		if r := env.Do(t, http.MethodGet, "/repository/default/tf/"+p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, r.Status)
		}
	}
}

func TestAHostedProviderIsServedByTheRegistryAndTheMirror(t *testing.T) {
	env := newHosted(t)
	for _, platform := range []string{"linux_amd64", "darwin_arm64"} {
		p := "providers/acme/tool/1.0.0/terraform-provider-tool_1.0.0_" + platform + ".zip?protocols=5.0,6.0"
		if r := put(t, env, "tf", p, providerArchive); r.Status != http.StatusCreated {
			t.Fatalf("PUT %s = %d %s", platform, r.Status, r.Body)
		}
	}
	versions := read(t, env, "/repository/default/tf/v1/providers/acme/tool/versions").Body
	if !strings.Contains(versions, `"version":"1.0.0","protocols":["5.0","6.0"]`) || !strings.Contains(versions, `{"os":"darwin","arch":"arm64"}`) {
		t.Errorf("versions = %s", versions)
	}
	var d download
	if err := json.Unmarshal([]byte(read(t, env, "/repository/default/tf/v1/providers/acme/tool/1.0.0/download/linux/amd64").Body), &d); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(providerArchive)
	if d.Filename != "terraform-provider-tool_1.0.0_linux_amd64.zip" || d.Shasum != hex.EncodeToString(sum[:]) {
		t.Fatalf("download = %+v", d)
	}
	if r := anonymous(t, env, d.DownloadURL); r.Body != string(providerArchive) {
		t.Errorf("the signed archive = %d %q", r.Status, r.Body)
	}
	sums := anonymous(t, env, d.ShasumsURL).Body
	if !strings.Contains(sums, d.Shasum+"  terraform-provider-tool_1.0.0_darwin_arm64.zip\n") {
		t.Errorf("SHA256SUMS = %q", sums)
	}
	var keys struct {
		GPGPublicKeys []struct {
			KeyID      string `json:"key_id"`
			ASCIIArmor string `json:"ascii_armor"`
		} `json:"gpg_public_keys"`
	}
	if err := json.Unmarshal(d.SigningKeys, &keys); err != nil || len(keys.GPGPublicKeys) != 1 || len(keys.GPGPublicKeys[0].KeyID) != 16 {
		t.Fatalf("signing keys = %s, %v", d.SigningKeys, err)
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(keys.GPGPublicKeys[0].ASCIIArmor))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openpgp.CheckDetachedSignature(ring, strings.NewReader(sums), strings.NewReader(anonymous(t, env, d.ShasumsSignatureURL).Body), nil); err != nil {
		t.Errorf("SHA256SUMS.sig: %v", err)
	}
	// The network mirror, under any hostname for a hosted repository.
	if index := read(t, env, "/repository/default/tf/registry.acme.example/acme/tool/index.json").Body; !strings.Contains(index, `"1.0.0":{}`) {
		t.Errorf("mirror index = %s", index)
	}
	var mirror struct {
		Archives map[string]mirrorArchive `json:"archives"`
	}
	if err := json.Unmarshal([]byte(read(t, env, "/repository/default/tf/registry.acme.example/acme/tool/1.0.0.json").Body), &mirror); err != nil {
		t.Fatal(err)
	}
	if a := mirror.Archives["linux_amd64"]; len(mirror.Archives) != 2 || a.Hashes[0] != "zh:"+d.Shasum || anonymous(t, env, a.URL).Body != string(providerArchive) {
		t.Errorf("mirror version = %+v", mirror)
	}
}

func TestAnUploadIsRefusedUnlessItIsANewArchiveAtItsPath(t *testing.T) {
	env := newHosted(t)
	if r := put(t, env, "tf", "modules/acme/vpc/aws/1.0.0.tar.gz", moduleArchive); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for name, c := range map[string]struct {
		path string
		body []byte
		want string
	}{
		"again":            {"modules/acme/vpc/aws/1.0.0.tar.gz", moduleArchive, "already exists"},
		"elsewhere":        {"acme/vpc.tar.gz", moduleArchive, "upload a module at"},
		"bad version":      {"modules/acme/vpc/aws/latest.tar.gz", moduleArchive, "upload a module at"},
		"bad system":       {"modules/acme/vpc/AWS/1.0.0.tar.gz", moduleArchive, "upload a module at"},
		"not gzip":         {"modules/acme/vpc/aws/2.0.0.tar.gz", []byte("plain"), "not a gzipped tar"},
		"not zip":          {"providers/acme/tool/1.0.0/terraform-provider-tool_1.0.0_linux_amd64.zip", moduleArchive, "not a zip"},
		"other type":       {"providers/acme/tool/1.0.0/terraform-provider-other_1.0.0_linux_amd64.zip", providerArchive, "upload a module at"},
		"bad protocol":     {"providers/acme/tool/1.0.0/terraform-provider-tool_1.0.0_linux_amd64.zip?protocols=five", providerArchive, "protocols are versions"},
		"underscored type": {"providers/acme/my_tool/1.0.0/terraform-provider-my_tool_1.0.0_linux_amd64.zip", providerArchive, "upload a module at"},
	} {
		if r := put(t, env, "tf", c.path, c.body); r.Status != http.StatusBadRequest || !strings.Contains(r.Body, c.want) {
			t.Errorf("%s: PUT %s = %d %s, want 400 with %q", name, c.path, r.Status, r.Body, c.want)
		}
	}
}

// registry stands for a public registry: its discovery document, a module kept as a tarball it links, and a
// provider whose archives and sums it links.
func registry(
	t *testing.T,
) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/terraform.json":
			_, _ = w.Write([]byte(`{"modules.v1": "/v1/modules/", "providers.v1": "/v1/providers/"}`))
		case "/v1/modules/hashicorp/consul/aws/versions":
			_, _ = w.Write([]byte(`{"modules": [{"versions": [{"version": "0.11.0"}]}]}`))
		case "/v1/modules/hashicorp/consul/aws/0.11.0/download":
			w.Header().Set("X-Terraform-Get", "/archives/consul.tar.gz//modules/consul")
			w.WriteHeader(http.StatusNoContent)
		case "/archives/consul.tar.gz":
			_, _ = w.Write(moduleArchive)
		case "/v1/providers/hashicorp/random/versions":
			_, _ = w.Write([]byte(`{"versions": [{"version": "3.6.0", "protocols": ["5.0"], "platforms": [{"os": "linux", "arch": "amd64"}]}]}`))
		case "/v1/providers/hashicorp/random/3.6.0/download/linux/amd64":
			_, _ = w.Write([]byte(`{"protocols": ["5.0"], "os": "linux", "arch": "amd64", "filename": "terraform-provider-random_3.6.0_linux_amd64.zip",` +
				`"download_url": "` + srv.URL + `/files/random.zip", "shasums_url": "` + srv.URL + `/files/SUMS", "shasums_signature_url": "` + srv.URL + `/files/SUMS.sig",` +
				`"shasum": "abc", "signing_keys": {"gpg_public_keys": [{"key_id": "HASHICORP", "ascii_armor": "key"}]}}`))
		case "/v1/providers/hashicorp/random/3.6.0/download/darwin/arm64":
			_, _ = w.Write([]byte(`{"filename": "terraform-provider-random_3.6.0_linux_amd64.zip"}`))
		case "/files/random.zip":
			_, _ = w.Write(providerArchive)
		case "/files/SUMS":
			// The second line names no platform, the third no digest: neither is listed.
			_, _ = w.Write([]byte(remoteSum + "  terraform-provider-random_3.6.0_linux_amd64.zip\n" + strings.Repeat("de", 32) +
				"  terraform-provider-random_3.6.0_../x_amd64.zip\nxyz  terraform-provider-random_3.6.0_darwin_amd64.zip\n"))
		case "/files/SUMS.sig":
			_, _ = w.Write([]byte("signed by HashiCorp"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAProxyKeepsWhatAPublicRegistryLinks(t *testing.T) {
	remote := registry(t)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "public", Format: "terraform", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	base := "/repository/default/public/"
	if v := read(t, env, base+"v1/modules/hashicorp/consul/aws/versions").Body; !strings.Contains(v, `"0.11.0"`) {
		t.Errorf("module versions = %s", v)
	}
	location := read(t, env, base+"v1/modules/hashicorp/consul/aws/0.11.0/download").Header.Get("X-Terraform-Get")
	// The archive the proxy keeps, the module's folder after //, before the signature.
	if !strings.Contains(location, "/repository/default/public/modules/hashicorp/consul/aws/0.11.0.tar.gz//modules/consul?expires=") {
		t.Fatalf("location = %q", location)
	}
	if r := anonymous(t, env, strings.Replace(location, "//modules/consul", "", 1)); r.Body != string(moduleArchive) {
		t.Errorf("the kept module = %d %q", r.Status, r.Body)
	}
	var d download
	if err := json.Unmarshal([]byte(read(t, env, base+"v1/providers/hashicorp/random/3.6.0/download/linux/amd64").Body), &d); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.DownloadURL, "http") || !strings.Contains(d.DownloadURL, base+"providers/hashicorp/random/3.6.0/terraform-provider-random_3.6.0_linux_amd64.zip?") ||
		!strings.Contains(string(d.SigningKeys), "HASHICORP") {
		t.Fatalf("download = %+v", d)
	}
	if r := anonymous(t, env, d.DownloadURL); r.Body != string(providerArchive) {
		t.Errorf("the kept provider = %d %q", r.Status, r.Body)
	}
	if r := anonymous(t, env, d.ShasumsSignatureURL); r.Body != "signed by HashiCorp" {
		t.Errorf("the remote's signature = %d %q", r.Status, r.Body)
	}
	// The network mirror serves the remote's host only.
	host := strings.TrimPrefix(remote.URL, "http://")
	if v := read(t, env, base+host+"/hashicorp/random/3.6.0.json").Body; !strings.Contains(v, `"linux_amd64":{"url":"`) || !strings.Contains(v, `"zh:`+remoteSum+`"`) || strings.Contains(v, "zh:dede") || strings.Contains(v, "darwin") {
		t.Errorf("mirror version = %s", v)
	}
	if r := env.Do(t, http.MethodGet, base+"registry.acme.example/hashicorp/random/index.json", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a mirror of another host = %d, want 404", r.Status)
	}
}

func TestAGroupMergesItsMembersLists(t *testing.T) {
	remote := registry(t)
	env := newHosted(t)
	if r := put(t, env, "tf", "modules/hashicorp/consul/aws/1.0.0.tar.gz", moduleArchive); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	proxy := env.Repository(t, meta.Repository{Name: "public", Format: "terraform", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	hosted, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "tf")
	if err != nil {
		t.Fatal(err)
	}
	env.Group(t, "all", "terraform", hosted, proxy)
	if v := read(t, env, "/repository/default/all/v1/modules/hashicorp/consul/aws/versions").Body; !strings.Contains(v, `{"version":"1.0.0"},{"version":"0.11.0"}`) {
		t.Errorf("merged versions = %s", v)
	}
	// Each version downloads from the member holding it.
	if l := read(t, env, "/repository/default/all/v1/modules/hashicorp/consul/aws/1.0.0/download").Header.Get("X-Terraform-Get"); !strings.Contains(l, "/repository/default/tf/") {
		t.Errorf("1.0.0 from %q, want the hosted member", l)
	}
	if l := read(t, env, "/repository/default/all/v1/modules/hashicorp/consul/aws/0.11.0/download").Header.Get("X-Terraform-Get"); !strings.Contains(l, "/repository/default/public/") {
		t.Errorf("0.11.0 from %q, want the proxy", l)
	}
	// A version both members hold lists the platforms of each.
	if r := put(t, env, "tf", "providers/hashicorp/random/3.6.0/terraform-provider-random_3.6.0_darwin_arm64.zip", providerArchive); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	if v := read(t, env, "/repository/default/all/v1/providers/hashicorp/random/versions").Body; !strings.Contains(v, `{"os":"darwin","arch":"arm64"}`) || !strings.Contains(v, `{"os":"linux","arch":"amd64"}`) {
		t.Errorf("merged platforms = %s", v)
	}
}

func TestAGitHubSourceIsKeptAsItsTarball(t *testing.T) {
	for location, want := range map[string][3]string{
		"git::https://github.com/terraform-aws-modules/terraform-aws-vpc?ref=v5.0.0": {"https://codeload.github.com/terraform-aws-modules/terraform-aws-vpc/tar.gz/v5.0.0", "*", "true"},
		"git::https://github.com/acme/infra.git//modules/vpc?ref=v1.2.0":             {"https://codeload.github.com/acme/infra/tar.gz/v1.2.0", "*/modules/vpc", "true"},
		"https://registry.example/archives/vpc.tar.gz//sub?archive=tar.gz":           {"https://registry.example/archives/vpc.tar.gz?archive=tar.gz", "sub", "true"},
		"git::https://gitlab.example/acme/infra?ref=v1":                              {"", "", "false"},
		"s3::https://s3.amazonaws.com/bucket/vpc.zip":                                {"", "", "false"},
	} {
		archive, subdir, ok := archiveOf(location)
		if got := [3]string{archive, subdir, map[bool]string{true: "true", false: "false"}[ok]}; got != want {
			t.Errorf("archiveOf(%q) = %q, want %q", location, got, want)
		}
	}
}

func TestWhatNoRepositoryHoldsIsNotFound(t *testing.T) {
	env := newHosted(t)
	if r := put(t, env, "tf", "providers/acme/tool/1.0.0/terraform-provider-tool_1.0.0_linux_amd64.zip", providerArchive); r.Status != http.StatusCreated {
		t.Fatalf("PUT = %d %s", r.Status, r.Body)
	}
	for _, p := range []string{
		// Outside the protocols, or not a name they allow.
		"/repository/default/tf/v1/modules/-acme/vpc/aws/versions",
		"/repository/default/tf/v1/modules/acme/vpc/AWS/1.0.0/download",
		"/repository/default/tf/v1/providers/acme/my_tool/versions",
		"/repository/default/tf/v1/providers/acme/tool/1.0.0/download/Linux/amd64",
		"/repository/default/tf/providers/acme/tool/latest/SHA256SUMS",
		"/repository/default/tf/registry.acme.example/acme/my_tool/index.json",
		"/repository/default/tf/registry.acme.example/acme/tool/latest.json",
		"/terraform/v1/modules/tf__acme/vpc/aws/versions",
		"/terraform/v1/packages/default__tf__acme/vpc/aws/versions",
		// Allowed names nothing was uploaded under.
		"/repository/default/tf/v1/providers/acme/tool/2.0.0/download/linux/amd64",
		"/repository/default/tf/v1/providers/acme/other/versions",
		"/repository/default/tf/providers/acme/tool/2.0.0/SHA256SUMS",
		"/repository/default/tf/registry.acme.example/acme/other/index.json",
		"/repository/default/tf/registry.acme.example/acme/tool/2.0.0.json",
	} {
		if r := env.Do(t, http.MethodGet, p, nil, nil); r.Status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, r.Status)
		}
	}
}

// odd stands for a registry answering what a proxy cannot keep or use.
func odd(
	t *testing.T,
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/terraform.json":
			_, _ = w.Write([]byte(`{"modules.v1": "/v1/modules/", "providers.v1": "https://providers.example/v1/providers/"}`))
		case "/v1/modules/acme/gitlab/aws/1.0.0/download":
			w.Header().Set("X-Terraform-Get", "git::https://gitlab.example/acme/infra?ref=v1")
			w.WriteHeader(http.StatusNoContent)
		case "/v1/modules/acme/relative/aws/1.0.0/download":
			w.Header().Set("X-Terraform-Get", "./relative.tar.gz")
			w.WriteHeader(http.StatusNoContent)
		case "/v1/modules/acme/relative/aws/1.0.0/relative.tar.gz":
			_, _ = w.Write(moduleArchive)
		case "/v1/modules/acme/nowhere/aws/1.0.0/download":
			w.WriteHeader(http.StatusNoContent)
		case "/v1/modules/acme/broken/aws/versions":
			http.Error(w, "down", http.StatusInternalServerError)
		case "/v1/modules/acme/garbled/aws/versions":
			_, _ = w.Write([]byte("{not json"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAProxyPassesOnWhatItCannotKeepAndReportsARemoteFailure(t *testing.T) {
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "odd", Format: "terraform", Type: meta.Proxy, RemoteURL: odd(t).URL + "/", MetadataMaxAge: 3600e9})
	base := "/repository/default/odd/"
	// A Git repository elsewhere than GitHub is passed on, for the client to clone.
	if l := read(t, env, base+"v1/modules/acme/gitlab/aws/1.0.0/download").Header.Get("X-Terraform-Get"); l != "git::https://gitlab.example/acme/infra?ref=v1" {
		t.Errorf("gitlab location = %q", l)
	}
	if r := env.Do(t, http.MethodGet, base+"modules/acme/gitlab/aws/1.0.0.tar.gz", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("an archive the proxy cannot keep = %d, want 404", r.Status)
	}
	// A relative location is resolved against the registry's answer, as Terraform resolves it.
	location := read(t, env, base+"v1/modules/acme/relative/aws/1.0.0/download").Header.Get("X-Terraform-Get")
	if r := anonymous(t, env, location); r.Body != string(moduleArchive) {
		t.Errorf("the module of a relative location = %d %q", r.Status, r.Body)
	}
	for p, want := range map[string]int{
		"v1/modules/acme/nowhere/aws/1.0.0/download":                  http.StatusBadGateway,
		"v1/modules/acme/broken/aws/versions":                         http.StatusBadGateway,
		"v1/modules/acme/garbled/aws/versions":                        http.StatusBadGateway,
		"v1/modules/acme/unknown/aws/versions":                        http.StatusNotFound,
		"v1/providers/acme/tool/1.0.0/download/linux/amd64":           http.StatusBadGateway,
		"providers/acme/tool/1.0.0/SHA256SUMS":                        http.StatusBadGateway,
		"anything/else":                                               http.StatusNotFound,
		strings.TrimPrefix(odd(t).URL, "http://") + "/a/b/index.json": http.StatusNotFound,
	} {
		if r := env.Do(t, http.MethodGet, base+p, nil, nil); r.Status != want {
			t.Errorf("GET %s = %d, want %d", p, r.Status, want)
		}
	}
}

func TestAProxyRefusesADownloadNamingAnotherFile(t *testing.T) {
	remote := registry(t)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "public", Format: "terraform", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	// For darwin/arm64, the registry names linux's archive: the proxy would keep it under darwin's name.
	if r := env.Do(t, http.MethodGet, "/repository/default/public/v1/providers/hashicorp/random/3.6.0/download/darwin/arm64", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("a download naming another platform's file = %d, want 502", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/public/v1/providers/hashicorp/random/3.6.0/download/darwin/amd64", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("an unknown platform = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/public/"+strings.TrimPrefix(remote.URL, "http://")+"/hashicorp/random/9.9.9.json", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("an unknown version through the mirror = %d, want 404", r.Status)
	}
}

func TestAProxyAsksItsRemoteOnlyForServicesItOffersAndPlainPaths(t *testing.T) {
	var asked []string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		if r.URL.Path == "/.well-known/terraform.json" {
			_, _ = w.Write([]byte(`{"modules.v1": "/v1/modules/"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "modules-only", Format: "terraform", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	base := "/repository/default/modules-only/"
	if r := env.Do(t, http.MethodGet, base+"v1/providers/hashicorp/random/versions", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the providers of a registry offering none = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodGet, base+"v1/modules/acme/vpc%3Fx=1/aws/1/2/3", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("a path of a segment that is no name = %d, want 404", r.Status)
	}
	for _, uri := range asked {
		if strings.Contains(uri, "?") || strings.Contains(uri, "providers") {
			t.Errorf("the remote was asked for %s", uri)
		}
	}
}

func TestAProxyReadsTheAddressesOfADownloadAgainstItsDocument(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/terraform.json":
			_, _ = w.Write([]byte(`{"providers.v1": "/v1/providers/"}`))
		case "/v1/providers/acme/rel/1.0.0/download/linux/amd64":
			_, _ = w.Write([]byte(`{"filename": "terraform-provider-rel_1.0.0_linux_amd64.zip", "download_url": "../../files/rel.zip"}`))
		case "/v1/providers/acme/rel/1.0.0/files/rel.zip":
			_, _ = w.Write(providerArchive)
		case "/v1/providers/acme/none/1.0.0/download/linux/amd64":
			_, _ = w.Write([]byte(`{"filename": "terraform-provider-none_1.0.0_linux_amd64.zip"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "rel", Format: "terraform", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	base := "/repository/default/rel/providers/acme/"
	if r := env.Do(t, http.MethodGet, base+"rel/1.0.0/terraform-provider-rel_1.0.0_linux_amd64.zip", nil, nil); r.Body != string(providerArchive) {
		t.Errorf("an archive at a relative address = %d %q", r.Status, r.Body)
	}
	if r := env.Do(t, http.MethodGet, base+"none/1.0.0/terraform-provider-none_1.0.0_linux_amd64.zip", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("an archive the document gives no address for = %d, want 502", r.Status)
	}
}

func TestTheAddressWithNoConfigurationOnlyReads(t *testing.T) {
	env := newHosted(t)
	if r := env.Do(t, http.MethodPut, "/terraform/v1/modules/default__tf__acme/vpc/aws/1.0.0.tar.gz", bytes.NewReader(moduleArchive), nil); r.Status != http.StatusNotFound {
		t.Errorf("PUT through the discovery document's address = %d, want 404", r.Status)
	}
	if r := env.Do(t, http.MethodGet, "/repository/default/tf/v1/modules/acme/vpc/aws/versions", nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the module was published: versions = %d %s", r.Status, r.Body)
	}
}

func TestAProxyRefusesSumsPastTheirBoundRatherThanCuttingThem(t *testing.T) {
	big := bytes.Repeat([]byte("x"), maxRemoteDocument+1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/terraform.json":
			_, _ = w.Write([]byte(`{"providers.v1": "/v1/providers/"}`))
		case "/v1/providers/acme/big/versions":
			_, _ = w.Write([]byte(`{"versions": [{"version": "1.0.0", "platforms": [{"os": "linux", "arch": "amd64"}]}]}`))
		case "/v1/providers/acme/big/1.0.0/download/linux/amd64":
			_, _ = w.Write([]byte(`{"filename": "terraform-provider-big_1.0.0_linux_amd64.zip", "shasums_url": "/sums"}`))
		case "/sums":
			_, _ = w.Write(big)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	env := coretest.New(t, Format{})
	env.Repository(t, meta.Repository{Name: "big", Format: "terraform", Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	host := strings.TrimPrefix(remote.URL, "http://")
	if r := env.Do(t, http.MethodGet, "/repository/default/big/"+host+"/acme/big/1.0.0.json", nil, nil); r.Status != http.StatusBadGateway {
		t.Errorf("sums past their bound = %d, want 502", r.Status)
	}
}

func TestTheModuleFolderGoesBeforeTheQueryOfAnAddress(t *testing.T) {
	for address, want := range map[string]string{
		"https://x.example/a.tar.gz?expires=1": "https://x.example/a.tar.gz//sub?expires=1",
		"https://x.example/a.tar.gz":           "https://x.example/a.tar.gz//sub",
	} {
		if got := withSubdir(address, "sub"); got != want {
			t.Errorf("withSubdir(%q) = %q, want %q", address, got, want)
		}
	}
	if got := withSubdir("https://x.example/a.tar.gz", ""); got != "https://x.example/a.tar.gz" {
		t.Errorf("no folder = %q", got)
	}
}
