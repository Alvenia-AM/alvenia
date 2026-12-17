// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"strings"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/i18n"
)

func TestAnIconNameCannotBreakOutOfItsSymbolReference(t *testing.T) {
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	page, err := parsePage("guide", catalog, catalog.In(i18n.Default))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"check":            `<use href="/static/icons.svg#check">`,
		`x"><script>y</x>`: `<use href="/static/icons.svg#x%22%3e%3cscript%3ey%3c%2fx%3e">`,
	} {
		var b strings.Builder
		if err := page.ExecuteTemplate(&b, "icon", name); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) || strings.Contains(b.String(), "<script>") {
			t.Errorf("icon %q = %s, want %s", name, b.String(), want)
		}
	}
}

// localizers are the English and French localizers of the shipped catalog.
func localizers(
	t *testing.T,
) (*i18n.Localizer, *i18n.Localizer) {
	t.Helper()
	catalog, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	return catalog.In("en"), catalog.In("fr")
}

func TestHumanSizeSpeaksTheUnitsAndDecimalsOfTheLanguage(t *testing.T) {
	en, fr := localizers(t)
	for n, want := range map[int64][2]string{
		0:       {"0\u00a0B", "0\u00a0o"},
		1023:    {"1023\u00a0B", "1023\u00a0o"},
		1024:    {"1.0\u00a0KiB", "1,0\u00a0Kio"},
		1536:    {"1.5\u00a0KiB", "1,5\u00a0Kio"},
		5 << 30: {"5.0\u00a0GiB", "5,0\u00a0Gio"},
		3 << 50: {"3072.0\u00a0TiB", "3072,0\u00a0Tio"},
	} {
		for i, loc := range []*i18n.Localizer{en, fr} {
			if got, err := humanSize(loc, n); err != nil || got != want[i] {
				t.Errorf("humanSize(%s, %d) = %q, %v; want %q", loc.Lang, n, got, err, want[i])
			}
		}
	}
}

func TestAgoSaysHowLongAgoInTheLanguage(t *testing.T) {
	en, fr := localizers(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration][2]string{
		30 * time.Second:                {"just now", "à l'instant"},
		5 * time.Minute:                 {"5 min ago", "il y a 5\u00a0min"},
		3 * time.Hour:                   {"3 h ago", "il y a 3\u00a0h"},
		30 * time.Hour:                  {"yesterday", "hier"},
		10 * 24 * time.Hour:             {"10 days ago", "il y a 10 jours"},
		40 * 24 * time.Hour:             {"28 Oct 2026", "28/10/2026"},
		-10 * time.Second:               {"just now", "à l'instant"},
		59*time.Minute + 59*time.Second: {"59 min ago", "il y a 59\u00a0min"},
	} {
		for i, loc := range []*i18n.Localizer{en, fr} {
			if got, err := ago(loc, now.Add(-d), now); err != nil || got != want[i] {
				t.Errorf("ago(%s, %v before) = %q, %v; want %q", loc.Lang, d, got, err, want[i])
			}
		}
	}
}

func TestAFileOrFolderPageLightsTheRepositoriesEntry(t *testing.T) {
	for page, want := range map[string]string{"browse": "repositories", "asset": "repositories", "search": "search", "tokens": "tokens"} {
		if got := section(page); got != want {
			t.Errorf("section(%q) = %q, want %q", page, got, want)
		}
	}
}

func TestSafeNextStaysOnTheSite(t *testing.T) {
	for next, want := range map[string]string{
		"/search?q=x":      "/search?q=x",
		"":                 "/",
		"https://evil.org": "/",
		"//evil.org":       "/",
		"/\\evil.org":      "/",
	} {
		if got := safeNext(next); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", next, got, want)
		}
	}
}
