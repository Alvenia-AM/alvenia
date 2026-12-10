// SPDX-License-Identifier: EUPL-1.2

package maven

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
	"github.com/alvenia-am/alvenia/internal/meta"
)

func TestParse(t *testing.T) {
	lib := &meta.ComponentKey{Namespace: "org.example", Name: "lib", Version: "1.0"}
	snap := &meta.ComponentKey{Namespace: "org.example", Name: "lib", Version: "1.1-SNAPSHOT"}
	cases := map[string]coordinate{
		"org/example/lib/1.0/lib-1.0.jar":                            {Component: lib},
		"org/example/lib/1.0/lib-1.0.pom.sha1":                       {Component: lib},
		"org/example/lib/1.0/lib-1.0-sources.jar":                    {Component: lib},
		"org/example/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar":          {Component: snap, Snapshot: true},
		"org/example/lib/1.1-SNAPSHOT/lib-1.1-20261206.101010-3.jar": {Component: snap, Snapshot: true},
		"org/example/lib/maven-metadata.xml":                         {Metadata: true},
		"org/example/lib/maven-metadata.xml.sha256":                  {Metadata: true},
		"org/example/lib/1.1-SNAPSHOT/maven-metadata.xml":            {Metadata: true, Snapshot: true},
	}
	for p, want := range cases {
		got, err := parse(p)
		if err != nil {
			t.Errorf("parse(%s): %v", p, err)
			continue
		}
		if got.Metadata != want.Metadata || got.Snapshot != want.Snapshot || (got.Component == nil) != (want.Component == nil) || (got.Component != nil && *got.Component != *want.Component) {
			t.Errorf("parse(%s) = %+v %+v, want %+v %+v", p, got, got.Component, want, want.Component)
		}
	}
	for _, bad := range []string{
		"lib-1.0.jar",
		"lib/1.0/lib-1.0.jar",
		"org/example/lib/1.0/other-1.0.jar",
		"org/example/lib/1.0/lib-1.01.jar",
		"org/example/lib/1.0/lib-2.0.jar",
		"org/example/lib/1.1-SNAPSHOT/lib-1.1-2026.jar",
		"maven-metadata.xml",
	} {
		if _, err := parse(bad); err == nil {
			t.Errorf("parse(%s) accepted", bad)
		}
	}
}

func TestOnlySnapshotsAndMetadataAreMutable(t *testing.T) {
	for p, want := range map[string]bool{
		"org/example/lib/1.0/lib-1.0.jar":                   false,
		"org/example/lib/1.0/lib-1.0.jar.sha1":              false,
		"org/example/lib/maven-metadata.xml":                true,
		"org/example/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.pom": true,
		"not/a/maven/path":                                  true,
	} {
		if got := (Format{}).Mutable(p); got != want {
			t.Errorf("Mutable(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestDeployingToAHostedRepository(t *testing.T) {
	env := coretest.New(t, Format{})
	repo := env.Repository(t, meta.Repository{Name: "releases", Format: "maven2", Type: meta.Hosted})
	put := func(p string, body string) int {
		return env.Do(t, http.MethodPut, "/repository/default/releases/"+p, strings.NewReader(body), nil).Status
	}
	if got := put("org/example/lib/1.0/lib-1.0.jar", "jar"); got != http.StatusCreated {
		t.Fatalf("deploy = %d", got)
	}
	if got := put("org/example/lib/1.0/lib-1.0.jar", "other jar"); got != http.StatusBadRequest {
		t.Errorf("redeploying a release = %d, want 400", got)
	}
	r := env.Do(t, http.MethodGet, "/repository/default/releases/org/example/lib/1.0/lib-1.0.jar", nil, nil)
	if r.Body != "jar" || r.Header.Get("Content-Type") != "application/java-archive" {
		t.Errorf("GET = %q %s, want the first deployment", r.Body, r.Header.Get("Content-Type"))
	}
	for _, p := range []string{"org/example/lib/maven-metadata.xml", "org/example/lib/1.1-SNAPSHOT/lib-1.1-SNAPSHOT.jar"} {
		for range 2 {
			if got := put(p, "v"); got != http.StatusCreated {
				t.Errorf("deploying %s again = %d, want 201", p, got)
			}
		}
	}
	if got := put("not-maven.txt", "x"); got != http.StatusBadRequest {
		t.Errorf("deploying outside the layout = %d, want 400", got)
	}
	a, err := env.DB.Asset(context.Background(), repo.ID, "org/example/lib/1.0/lib-1.0.jar")
	if err != nil || a.ComponentID == 0 {
		t.Errorf("the jar is not attached to its component: %+v, %v", a, err)
	}
	if got := env.Do(t, http.MethodDelete, "/repository/default/releases/org/example/lib/1.0/lib-1.0.jar", nil, nil).Status; got != http.StatusNoContent {
		t.Errorf("DELETE = %d", got)
	}
	if got := put("org/example/lib/1.0/lib-1.0.jar", "rebuilt"); got != http.StatusCreated {
		t.Errorf("deploying a deleted release = %d, want 201", got)
	}
}
