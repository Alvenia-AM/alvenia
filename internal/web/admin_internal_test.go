// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/i18n"
)

// MaxAge is the longest index max age the rules accept.
const MaxAge = admin.MaxMetadataMaxAge

func TestAnAgeIsShownInTheLargestUnitHoldingItWhole(t *testing.T) {
	for d, want := range map[time.Duration]ageField{
		48 * time.Hour:   {2, "days"},
		36 * time.Hour:   {36, "hours"},
		90 * time.Minute: {90, "minutes"},
		61 * time.Second: {61, "seconds"},
		0:                {0, "days"},
	} {
		if got := newAgeField(d); got != want {
			t.Errorf("%v = %+v, want %+v", d, got, want)
		}
	}
}

func TestAnAgeSavedUnchangedStaysTheSame(t *testing.T) {
	// The API sets the age in whole seconds, so every age a page shows is one of these.
	for _, d := range []time.Duration{0, time.Second, 61 * time.Second, 90 * time.Minute, 36 * time.Hour, 48 * time.Hour, MaxAge} {
		f := newAgeField(d)
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"metadata_max_age": {strconv.Itoa(f.Value)}, "metadata_max_age_unit": {f.Unit}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		got, err := formAge(r)
		if err != nil || got == nil || *got != d {
			t.Errorf("%v shown as %+v reads back as %v, %v", d, f, got, err)
		}
	}
}

func TestAPageBelongsToItsSection(t *testing.T) {
	for page, want := range map[string][2]string{
		"admin-repository-new": {"admin", "repositories"},
		"admin-members":        {"admin", "members"},
		"admin-organizations":  {"platform", "organizations"},
		"admin-blob-store":     {"admin", "blob-stores"},
		"admin-users":          {"platform", "users"},
		"browse":               {"repositories", ""},
		"guide":                {"guide", ""},
	} {
		if got := [2]string{section(page), adminSections[page].Key}; got != want {
			t.Errorf("%s = %v, want %v", page, got, want)
		}
	}
	sections := slices.Collect(maps.Values(adminSections))
	for platform, menu := range map[bool][]adminEntry{false: orgMenu, true: platformMenu} {
		for _, entry := range menu {
			if !slices.Contains(sections, adminSection{Platform: platform, Key: entry.Key}) {
				t.Errorf("no page belongs to the menu entry %s (platform %v)", entry.Key, platform)
			}
		}
	}
}

func TestACountTakesThePluralFormOfTheLanguage(t *testing.T) {
	en, fr := localizers(t)
	for n, want := range map[int64][2]string{0: {"0 repositories", "0 dépôt"}, 1: {"1 repository", "1 dépôt"}, 2: {"2 repositories", "2 dépôts"}} {
		for i, loc := range []*i18n.Localizer{en, fr} {
			if got, err := loc.T("count.repositories", "Count", n); err != nil || got != want[i] {
				t.Errorf("%s, %d = %q, %v; want %q", loc.Lang, n, got, err, want[i])
			}
		}
	}
}
