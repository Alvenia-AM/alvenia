// SPDX-License-Identifier: EUPL-1.2

package i18n

import (
	"errors"
	"testing"
	"testing/fstest"
)

func TestEveryLanguageShippedSaysEveryMessageOfTheEnglishCatalog(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Languages) < 2 || c.Languages[0] != Default || !c.Speaks("fr") {
		t.Fatalf("languages = %v, want English first, and French", c.Languages)
	}
	for _, lang := range c.Languages[1:] {
		if missing := c.Missing(lang); len(missing) > 0 {
			t.Errorf("%s misses %d messages, or has unknown ones: %v", lang, len(missing), missing)
		}
	}
}

// catalog is a catalog of two languages, French lacking one message, as a file forgotten in a change.
func catalog(
	t *testing.T,
) *Catalog {
	t.Helper()
	c, err := parse(fstest.MapFS{
		"locales/en.json": {Data: []byte(`{"language.name": "English", "files": {"one": "{{.Count}} file", "other": "{{.Count}} files"}, "only.english": "Only here", "refusal.x": "{{.Name}} is wrong"}`)},
		"locales/fr.json": {Data: []byte(`{"language.name": "Français", "files": {"one": "{{.Count}} fichier", "other": "{{.Count}} fichiers"}, "refusal.x": "{{.Name}} est faux"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAMessageMissingFromALanguageIsAnErrorNeverAnotherLanguage(t *testing.T) {
	c := catalog(t)
	if missing := c.Missing("fr"); len(missing) != 1 || missing[0] != "only.english" {
		t.Errorf("missing from French = %v, want only.english", missing)
	}
	if text, err := c.In("fr").T("only.english"); err == nil {
		t.Errorf("a message missing from French = %q, want an error rather than its English", text)
	}
	if _, err := c.In(Default).T("nowhere"); err == nil {
		t.Error("an unknown message said without error")
	}
}

func TestACountedMessageTakesThePluralFormOfItsLanguage(t *testing.T) {
	c := catalog(t)
	for _, tc := range []struct {
		lang  string
		count int
		want  string
	}{{"en", 1, "1 file"}, {"en", 0, "0 files"}, {"en", 2, "2 files"}, {"fr", 0, "0 fichier"}, {"fr", 1, "1 fichier"}, {"fr", 2, "2 fichiers"}} {
		if got, err := c.In(tc.lang).T("files", "Count", tc.count); err != nil || got != tc.want {
			t.Errorf("%s, %d = %q, %v; want %q", tc.lang, tc.count, got, err, tc.want)
		}
	}
}

func TestTheBrowserLanguageIsMatchedAmongThoseSpoken(t *testing.T) {
	c := catalog(t)
	for accept, want := range map[string]string{
		"fr-FR,fr;q=0.9,en;q=0.8": "fr",
		"fr-CA":                   "fr",
		"en-GB,fr;q=0.5":          "en",
		"de-DE,de;q=0.9":          "en",
		"":                        "en",
		"not a header":            "en",
	} {
		if got := c.Match(accept); got != want {
			t.Errorf("Match(%q) = %q, want %q", accept, got, want)
		}
	}
}

func TestARefusalSaysWhyInEnglishForTheAPIAndInTheLanguageOfThePage(t *testing.T) {
	kind := errors.New("invalid request")
	err := NewError(kind, "refusal.repository.name-pattern", "Name", "Bad Name", "Pattern", "^[a-z0-9._-]+$")
	if !errors.Is(err, kind) {
		t.Errorf("the refusal lost its kind: %v", err)
	}
	var coded *Error
	if !errors.As(err, &coded) || coded.Code() != "refusal.repository.name-pattern" {
		t.Fatalf("code = %+v", coded)
	}
	if err.Error() != `invalid request: name "Bad Name" must match ^[a-z0-9._-]+$` {
		t.Errorf("English = %q", err.Error())
	}
	c, err2 := Load()
	if err2 != nil {
		t.Fatal(err2)
	}
	if got := c.In("fr").Reason(err, kind); got == "" || got == coded.english {
		t.Errorf("French reason = %q, want the French message", got)
	}
	plain := errors.New("invalid request: a refusal without a message")
	if got := c.In("fr").Reason(plain, kind); got != "a refusal without a message" {
		t.Errorf("reason of an uncoded refusal = %q, want its text after its kind", got)
	}
}
