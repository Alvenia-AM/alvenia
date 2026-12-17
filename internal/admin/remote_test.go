// SPDX-License-Identifier: EUPL-1.2

package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestAProxyKeepsItsCredentialsUntilReplacedOrRemoved(t *testing.T) {
	a, org := newAdmin(t)
	ctx := context.Background()
	basic := &meta.RemoteCredentials{Type: meta.RemoteBasic, Username: "ci", Password: "s3cret"}
	created, err := a.CreateRepository(ctx, RepositorySpec{OrganizationID: org, Name: "mirror", Format: "raw", Type: "proxy", BlobStore: "default",
		RemoteURL: "https://example.org/", RemoteAuth: basic})
	if err != nil || created.RemoteAuth != meta.RemoteBasic || created.NotFoundCache != DefaultNotFoundCache {
		t.Fatalf("created = %+v, %v; want basic credentials and the default not-found cache", created, err)
	}
	minute := time.Minute
	kept, err := a.UpdateRepository(ctx, org, "mirror", RepositorySettings{Type: "proxy", RemoteURL: "https://example.org/", NotFoundCache: &minute})
	if err != nil || kept.RemoteAuth != meta.RemoteBasic || kept.NotFoundCache != time.Minute {
		t.Errorf("updated without credentials = %+v, %v; want them kept", kept, err)
	}
	if c, err := a.db.RemoteCredentials(ctx, kept); err != nil || c != *basic {
		t.Errorf("stored credentials = %+v, %v", c, err)
	}
	replaced, err := a.UpdateRepository(ctx, org, "mirror", RepositorySettings{Type: "proxy", RemoteURL: "https://example.org/",
		RemoteAuth: &meta.RemoteCredentials{Type: meta.RemoteBearer, Token: "t0ken"}})
	if err != nil || replaced.RemoteAuth != meta.RemoteBearer || replaced.NotFoundCache != DefaultNotFoundCache {
		t.Errorf("replaced = %+v, %v", replaced, err)
	}
	removed, err := a.UpdateRepository(ctx, org, "mirror", RepositorySettings{Type: "proxy", RemoteURL: "https://example.org/", RemoteAuth: &meta.RemoteCredentials{Type: RemoteNone}})
	if err != nil || removed.RemoteAuth != "" {
		t.Errorf("removed = %+v, %v", removed, err)
	}
	if _, err := a.db.RemoteCredentials(ctx, removed); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("credentials after removal = %v, want none", err)
	}

	year := MaxMetadataMaxAge + time.Second
	for name, spec := range map[string]RepositorySpec{
		"a hosted repository's credentials": {Type: "hosted", RemoteAuth: basic},
		"a group's not-found cache":         {Type: "group", NotFoundCache: &minute},
		"a not-found cache past a year":     {Type: "proxy", RemoteURL: "https://example.org/", NotFoundCache: &year},
		"basic without a password":          {Type: "proxy", RemoteURL: "https://example.org/", RemoteAuth: &meta.RemoteCredentials{Type: meta.RemoteBasic, Username: "ci"}},
		"a username with a colon":           {Type: "proxy", RemoteURL: "https://example.org/", RemoteAuth: &meta.RemoteCredentials{Type: meta.RemoteBasic, Username: "c:i", Password: basic.Password}},
		"a bearer with a password":          {Type: "proxy", RemoteURL: "https://example.org/", RemoteAuth: &meta.RemoteCredentials{Type: meta.RemoteBearer, Token: "t", Password: basic.Password}},
		"a token across two headers":        {Type: "proxy", RemoteURL: "https://example.org/", RemoteAuth: &meta.RemoteCredentials{Type: meta.RemoteBearer, Token: "a\r\nb"}},
		"an unknown type":                   {Type: "proxy", RemoteURL: "https://example.org/", RemoteAuth: &meta.RemoteCredentials{Type: "digest"}},
	} {
		spec.OrganizationID, spec.Name, spec.Format = org, "refused", "raw"
		if spec.Type != "group" {
			spec.BlobStore = "default"
		}
		if _, err := a.CreateRepository(ctx, spec); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}
}
