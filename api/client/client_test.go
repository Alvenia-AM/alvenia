// SPDX-License-Identifier: EUPL-1.2

package client_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/alvenia-am/alvenia/api/client"
	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/format/raw"
)

func TestTheClientSpeaksToTheServer(t *testing.T) {
	env := coretest.New(t, raw.Format{})
	c, err := client.NewClientWithResponses(env.URL+"/api/v1beta", client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.SetBasicAuth("admin", coretest.AdminPassword)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	store := "default"
	var body client.RepositoryCreate
	if err := body.FromHostedRepositoryCreate(client.HostedRepositoryCreate{Name: "files", Format: client.Raw, Type: client.HostedRepositoryCreateTypeHosted, BlobStore: store}); err != nil {
		t.Fatal(err)
	}
	const org = "default"
	created, err := c.CreateRepositoryWithResponse(t.Context(), org, body)
	if err != nil {
		t.Fatal(err)
	}
	if created.JSON201 == nil || created.JSON201.Url != "/repository/default/files/" {
		t.Fatalf("create = %d %s", created.StatusCode(), created.Body)
	}
	again, err := c.CreateRepositoryWithResponse(t.Context(), org, body)
	if err != nil {
		t.Fatal(err)
	}
	if again.ApplicationproblemJSON409 == nil || again.ApplicationproblemJSON409.Status != http.StatusConflict {
		t.Errorf("second create = %d %s, want a 409 problem", again.StatusCode(), again.Body)
	}
	got, err := c.GetRepositoryWithResponse(t.Context(), org, "files")
	if err != nil {
		t.Fatal(err)
	}
	if got.JSON200 == nil || got.JSON200.BlobStore == nil || *got.JSON200.BlobStore != store {
		t.Errorf("read = %d %s", got.StatusCode(), got.Body)
	}
}
