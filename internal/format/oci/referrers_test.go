// SPDX-License-Identifier: EUPL-1.2

package oci

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	imageManifest = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`
	manifestType  = "application/vnd.oci.image.manifest.v1+json"
)

// signatureOf is a manifest naming subject, as cosign pushes a signature: its artifact type in its config's.
func signatureOf(
	subject string,
	note string,
) string {
	return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"config":{"mediaType":"application/vnd.dev.cosign.artifact.sig.v1+json","digest":"` + digestOf("c") + `","size":1},` +
		`"layers":[],"subject":{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"` + subject + `","size":1},` +
		`"annotations":{"note":"` + note + `"}}`
}

func putManifestAt(
	t *testing.T,
	env *coretest.Env,
	repo string,
	ref string,
	manifest string,
) coretest.Response {
	t.Helper()
	r := env.Do(t, http.MethodPut, "/v2/default/"+repo+"/acme/app/manifests/"+ref, strings.NewReader(manifest), http.Header{"Content-Type": {manifestType}})
	if r.Status != http.StatusCreated {
		t.Fatalf("PUT %s = %d %s", ref, r.Status, r.Body)
	}
	return r
}

// referrersOf reads the referrers index of subject, its media type checked.
func referrersOf(
	t *testing.T,
	env *coretest.Env,
	repo string,
	subject string,
	query string,
) ([]descriptor, http.Header) {
	t.Helper()
	r := env.Do(t, http.MethodGet, "/v2/default/"+repo+"/acme/app/referrers/"+subject+query, nil, nil)
	var index struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Manifests     []descriptor `json:"manifests"`
	}
	if err := json.Unmarshal([]byte(r.Body), &index); r.Status != http.StatusOK || err != nil || index.MediaType != indexType || r.Header.Get("Content-Type") != indexType {
		t.Fatalf("referrers = %d %s, %v", r.Status, r.Body, err)
	}
	return index.Manifests, r.Header
}

func TestTheManifestsNamingASubjectAreItsReferrers(t *testing.T) {
	env := newEnv(t)
	subject := digestOf(imageManifest)
	putManifestAt(t, env, "images", "1.0", imageManifest)
	if none, _ := referrersOf(t, env, "images", subject, ""); len(none) != 0 {
		t.Errorf("referrers before any = %+v", none)
	}
	signature := signatureOf(subject, "signed")
	put := putManifestAt(t, env, "images", digestOf(signature), signature)
	if put.Header.Get("OCI-Subject") != subject {
		t.Errorf("OCI-Subject = %q, want %s", put.Header.Get("OCI-Subject"), subject)
	}
	// Pushed under a tag too, as cosign's former scheme does: listed once.
	putManifestAt(t, env, "images", "sha256-"+strings.TrimPrefix(subject, "sha256:")+".sig", signature)
	manifests, _ := referrersOf(t, env, "images", subject, "")
	want := descriptor{MediaType: manifestType, Digest: digestOf(signature), Size: int64(len(signature)), ArtifactType: "application/vnd.dev.cosign.artifact.sig.v1+json", Annotations: map[string]string{"note": "signed"}}
	if len(manifests) != 1 || manifests[0].Digest != want.Digest || manifests[0].Size != want.Size || manifests[0].ArtifactType != want.ArtifactType || manifests[0].Annotations["note"] != "signed" || manifests[0].MediaType != want.MediaType {
		t.Errorf("referrers = %+v, want %+v", manifests, want)
	}
	if filtered, h := referrersOf(t, env, "images", subject, "?artifactType=application/spdx%2Bjson"); len(filtered) != 0 || h.Get("OCI-Filters-Applied") != "artifactType" {
		t.Errorf("filtered referrers = %+v, %v", filtered, h)
	}
	if r := env.Do(t, http.MethodGet, "/v2/default/images/acme/app/referrers/latest", nil, nil); r.Status != http.StatusBadRequest {
		t.Errorf("referrers of a tag = %d, want 400", r.Status)
	}
	bad := strings.Replace(signature, subject, "sha256:nothex", 1)
	if r := env.Do(t, http.MethodPut, "/v2/default/images/acme/app/manifests/bad", strings.NewReader(bad), http.Header{"Content-Type": {manifestType}}); r.Status != http.StatusBadRequest {
		t.Errorf("a subject naming no digest = %d, want 400", r.Status)
	}
}

func TestAGroupListsTheReferrersOfItsMembersAndAProxyThoseOfItsRemote(t *testing.T) {
	subject := digestOf(imageManifest)
	remoteSignature := signatureOf(subject, "remote")
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/acme/app/referrers/"+subject || r.Header.Get("Accept") != indexType {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", indexType)
		_, _ = w.Write([]byte(`{"schemaVersion":2,"mediaType":"` + indexType + `","manifests":[{"mediaType":"` + manifestType + `","digest":"` + digestOf(remoteSignature) + `","size":1,"artifactType":"application/vnd.dev.cosign.artifact.sig.v1+json"}]}`))
	}))
	t.Cleanup(remote.Close)
	env := newEnv(t)
	hosted, err := env.DB.RepositoryByName(t.Context(), env.Org.ID, "images")
	if err != nil {
		t.Fatal(err)
	}
	proxy := env.Repository(t, meta.Repository{Name: "hub", Format: Name, Type: meta.Proxy, RemoteURL: remote.URL, MetadataMaxAge: 3600e9})
	env.Group(t, "all", Name, hosted, proxy)
	local := signatureOf(subject, "local")
	putManifestAt(t, env, "images", digestOf(local), local)
	manifests, _ := referrersOf(t, env, "all", subject, "")
	if len(manifests) != 2 || manifests[0].Digest != digestOf(local) || manifests[1].Digest != digestOf(remoteSignature) {
		t.Errorf("the group's referrers = %+v", manifests)
	}
	// A remote without the referrers API answers no referrer, not an error.
	if none, _ := referrersOf(t, env, "hub", digestOf("other"), ""); len(none) != 0 {
		t.Errorf("referrers a remote does not know = %+v", none)
	}
}

func TestDeletingAManifestByDigestTakesItsTagsAndByTagTheTagAlone(t *testing.T) {
	env := newEnv(t)
	digest := digestOf(imageManifest)
	putManifestAt(t, env, "images", "1.0", imageManifest)
	putManifestAt(t, env, "images", "latest", imageManifest)
	other := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","annotations":{"v":"2"}}`
	putManifestAt(t, env, "images", "2.0", other)
	base := "/v2/default/images/acme/app/manifests/"
	if r := env.Do(t, http.MethodDelete, base+"latest", nil, nil); r.Status != http.StatusAccepted {
		t.Fatalf("DELETE a tag = %d %s", r.Status, r.Body)
	}
	for ref, want := range map[string]int{"latest": http.StatusNotFound, "1.0": http.StatusOK, digest: http.StatusOK} {
		if r := env.Do(t, http.MethodGet, base+ref, nil, nil); r.Status != want {
			t.Errorf("after deleting latest, GET %s = %d, want %d", ref, r.Status, want)
		}
	}
	if r := env.Do(t, http.MethodDelete, base+digest, nil, nil); r.Status != http.StatusAccepted {
		t.Fatalf("DELETE by digest = %d %s", r.Status, r.Body)
	}
	for ref, want := range map[string]int{"1.0": http.StatusNotFound, digest: http.StatusNotFound, "2.0": http.StatusOK} {
		if r := env.Do(t, http.MethodGet, base+ref, nil, nil); r.Status != want {
			t.Errorf("after deleting the digest, GET %s = %d, want %d", ref, r.Status, want)
		}
	}
	for ref, want := range map[string]int{digest: http.StatusNotFound, "9.9": http.StatusNotFound, ".bad": http.StatusBadRequest, "sha256:nothex": http.StatusBadRequest} {
		if r := env.Do(t, http.MethodDelete, base+ref, nil, nil); r.Status != want {
			t.Errorf("DELETE %s = %d, want %d", ref, r.Status, want)
		}
	}
}

func TestABlobIsMountedFromARepositoryTheCallerReads(t *testing.T) {
	env := newEnv(t)
	env.Repository(t, meta.Repository{Name: "others", Format: Name, Type: meta.Hosted})
	if r := env.Do(t, http.MethodPost, "/v2/default/others/acme/base/blobs/uploads/?digest="+digestOf("layer"), strings.NewReader("layer"), nil); r.Status != http.StatusCreated {
		t.Fatalf("POST = %d %s", r.Status, r.Body)
	}
	mount := "/v2/default/images/acme/app/blobs/uploads/?mount=" + digestOf("layer") + "&from=default/others/acme/base"
	r := env.Do(t, http.MethodPost, mount, nil, nil)
	if r.Status != http.StatusCreated || r.Header.Get("Location") != "/v2/default/images/acme/app/blobs/"+digestOf("layer") {
		t.Fatalf("mount = %d %v %s", r.Status, r.Header, r.Body)
	}
	if got := env.Do(t, http.MethodGet, "/v2/default/images/acme/app/blobs/"+digestOf("layer"), nil, nil).Body; got != "layer" {
		t.Errorf("the mounted blob = %q", got)
	}
	// A blob the source does not hold, or a source the caller cannot read, starts an upload instead.
	for _, from := range []string{"default/others/acme/missing", "default/nowhere/acme/base", "default/others/BAD"} {
		r := env.Do(t, http.MethodPost, strings.Replace(mount, "default/others/acme/base", from, 1), nil, nil)
		if r.Status != http.StatusAccepted || !strings.Contains(r.Header.Get("Location"), "/blobs/uploads/") {
			t.Errorf("mount from %s = %d %v, want an upload started", from, r.Status, r.Header)
		}
	}
	// A member who writes the target but may not read the source mounts nothing from it.
	env.Repository(t, meta.Repository{Name: "private", Format: Name, Type: meta.Hosted})
	if r := env.Do(t, http.MethodPost, "/v2/default/private/acme/base/blobs/uploads/?digest="+digestOf("secret"), strings.NewReader("secret"), nil); r.Status != http.StatusCreated {
		t.Fatalf("POST = %d %s", r.Status, r.Body)
	}
	ctx := t.Context()
	id, err := env.Auth.CreateUser(ctx, "dev", "dev-password", false)
	if err != nil {
		t.Fatal(err)
	}
	images, err := env.DB.RepositoryByName(ctx, env.Org.ID, "images")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.DB.SetMembership(ctx, id, env.Org.ID, meta.OrgMember); err != nil {
		t.Fatal(err)
	}
	if err := env.Auth.Grant(ctx, id, images.ID, auth.Write); err != nil {
		t.Fatal(err)
	}
	env.User, env.Password = "dev", "dev-password"
	r = env.Do(t, http.MethodPost, "/v2/default/images/acme/app/blobs/uploads/?mount="+digestOf("secret")+"&from=default/private/acme/base", nil, nil)
	if r.Status != http.StatusAccepted {
		t.Errorf("a mount from a repository the caller cannot read = %d %v, want an upload started", r.Status, r.Header)
	}
	if r := env.Do(t, http.MethodGet, "/v2/default/images/acme/app/blobs/"+digestOf("secret"), nil, nil); r.Status != http.StatusNotFound {
		t.Errorf("the private blob was mounted: %d", r.Status)
	}
}
