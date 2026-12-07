// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"strings"
	"testing"
	"time"
)

func TestAnIconNameCannotBreakOutOfItsSymbolReference(t *testing.T) {
	page, err := parsePage("guide")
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

func TestHumanSize(t *testing.T) {
	for n, want := range map[int64]string{
		0:       "0\u00a0B",
		1023:    "1023\u00a0B",
		1024:    "1.0\u00a0KiB",
		1536:    "1.5\u00a0KiB",
		5 << 30: "5.0\u00a0GiB",
		3 << 50: "3072.0\u00a0TiB",
	} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{
		30 * time.Second:                "just now",
		5 * time.Minute:                 "5 min ago",
		3 * time.Hour:                   "3 h ago",
		30 * time.Hour:                  "yesterday",
		10 * 24 * time.Hour:             "10 days ago",
		40 * 24 * time.Hour:             "28 Oct 2026",
		-10 * time.Second:               "just now",
		59*time.Minute + 59*time.Second: "59 min ago",
	} {
		if got := ago(now.Add(-d), now); got != want {
			t.Errorf("ago(%v before) = %q, want %q", d, got, want)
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
