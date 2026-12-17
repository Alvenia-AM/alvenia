// SPDX-License-Identifier: EUPL-1.2

// Package i18n holds the messages of the web interface and of the refusals, in every language Alvenia speaks.
//
// Each language is one JSON file of locales/, in the go-i18n format Weblate edits, embedded in the binary: adding
// a language adds a file, and nothing else. A message is found by a stable id, such as "repositories.empty",
// fills in named values, and takes the plural forms CLDR gives its language, one for English, several for Polish.
// English is the reference: every id lives there, a language may not miss one, and the API speaks it.
//
// A refusal that reaches a user is an Error: the kind of failure it wraps, such as an invalid request, and the
// message that says why, translated where it is shown; its Error string is the English one, for the API and the
// logs.
package i18n

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed locales/*.json
var locales embed.FS

// Default is the language of a client that asks for none Alvenia speaks, and the reference of the others.
const Default = "en"

// Catalog is every message in every language.
type Catalog struct {
	bundle *goi18n.Bundle
	// Languages are the tags of the languages, the default first, then by tag.
	Languages []string
	matcher   language.Matcher
	ids       map[string][]string
}

var (
	loadOnce sync.Once
	loaded   *Catalog
	loadErr  error
)

// Load reads the embedded catalogs once; a broken file is a build defect, caught by the tests.
func Load() (*Catalog, error) {
	loadOnce.Do(func() {
		loaded, loadErr = parse(locales)
	})
	return loaded, loadErr
}

func parse(
	files fs.FS,
) (*Catalog, error) {
	bundle := goi18n.NewBundle(language.English)
	bundle.RegisterUnmarshalFunc("json", json.Unmarshal)
	names, err := fs.Glob(files, "locales/*.json")
	if err != nil {
		return nil, err
	}
	c := &Catalog{bundle: bundle, Languages: []string{Default}, ids: map[string][]string{}}
	tags := []language.Tag{language.English}
	for _, name := range names {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		file, err := bundle.ParseMessageFileBytes(data, path.Base(name))
		if err != nil {
			return nil, fmt.Errorf("catalog %s: %w", name, err)
		}
		lang := file.Tag.String()
		for _, m := range file.Messages {
			c.ids[lang] = append(c.ids[lang], m.ID)
		}
		if lang != Default {
			c.Languages = append(c.Languages, lang)
			tags = append(tags, file.Tag)
		}
	}
	if len(c.ids[Default]) == 0 {
		return nil, errors.New("no English catalog")
	}
	c.matcher = language.NewMatcher(tags)
	return c, nil
}

// Missing lists the ids of the English catalog that lang lacks, and those it has that English lacks.
func (c *Catalog) Missing(
	lang string,
) []string {
	has := map[string]bool{}
	for _, id := range c.ids[lang] {
		has[id] = true
	}
	reference := map[string]bool{}
	var missing []string
	for _, id := range c.ids[Default] {
		reference[id] = true
		if !has[id] {
			missing = append(missing, id)
		}
	}
	for _, id := range c.ids[lang] {
		if !reference[id] {
			missing = append(missing, "unknown "+id)
		}
	}
	return missing
}

// Speaks reports whether lang is one of the catalog's languages.
func (c *Catalog) Speaks(
	lang string,
) bool {
	for _, l := range c.Languages {
		if l == lang {
			return true
		}
	}
	return false
}

// Match is the language among the catalog's that an Accept-Language header prefers, the default without one.
func (c *Catalog) Match(
	accept string,
) string {
	tags, _, err := language.ParseAcceptLanguage(accept)
	if err != nil || len(tags) == 0 {
		return Default
	}
	_, index, confidence := c.matcher.Match(tags...)
	if confidence == language.No {
		return Default
	}
	if index == 0 {
		return Default
	}
	return c.Languages[index]
}

// Localizer says the catalog's messages in one language.
type Localizer struct {
	Lang string
	l    *goi18n.Localizer
}

// In returns the localizer of lang, which must be one of the catalog's.
func (c *Catalog) In(
	lang string,
) *Localizer {
	return &Localizer{Lang: lang, l: goi18n.NewLocalizer(c.bundle, lang)}
}

// Message is a text by its id, with the values it fills in; Count, when set, chooses the plural form.
type Message struct {
	ID    string
	Data  map[string]any
	Count any
}

// Say says m; a message missing from the language, or from English, is an error, which fails a page in the tests.
func (l *Localizer) Say(
	m Message,
) (string, error) {
	text, tag, err := l.l.LocalizeWithTag(&goi18n.LocalizeConfig{MessageID: m.ID, TemplateData: m.Data, PluralCount: m.Count})
	if err != nil {
		return "", fmt.Errorf("message %s in %s: %w", m.ID, l.Lang, err)
	}
	if tag.String() != l.Lang {
		return "", fmt.Errorf("message %s is missing in %s", m.ID, l.Lang)
	}
	return text, nil
}

// T says the message id, its values given as name, value pairs, such as "name", repo.Name.
func (l *Localizer) T(
	id string,
	pairs ...any,
) (string, error) {
	m := Message{ID: id, Data: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		name, ok := pairs[i].(string)
		if !ok {
			return "", fmt.Errorf("message %s: value name %v is not a string", id, pairs[i])
		}
		m.Data[name] = pairs[i+1]
		if name == "Count" {
			m.Count = pairs[i+1]
		}
	}
	return l.Say(m)
}

// Error is a refusal that says why in the user's language: Kind is what failed, such as an invalid request.
type Error struct {
	Kind    error
	Message Message
	english string
}

// NewError is a refusal of kind with the message id and its values as name, value pairs.
func NewError(
	kind error,
	id string,
	pairs ...any,
) error {
	e := &Error{Kind: kind, Message: Message{ID: id, Data: map[string]any{}}}
	for i := 0; i+1 < len(pairs); i += 2 {
		if name, ok := pairs[i].(string); ok {
			e.Message.Data[name] = pairs[i+1]
		}
	}
	e.english = english(e.Message)
	return e
}

// english says m in English, or its id when the catalog cannot: the error stays readable.
func english(
	m Message,
) string {
	c, err := Load()
	if err != nil {
		return m.ID
	}
	text, err := c.In(Default).Say(m)
	if err != nil {
		return m.ID
	}
	return text
}

func (e *Error) Error() string {
	return e.Kind.Error() + ": " + e.english
}

func (e *Error) Unwrap() error {
	return e.Kind
}

// Code is the stable id of the refusal, which the API returns beside its English text.
func (e *Error) Code() string {
	return e.Message.ID
}

// Reason is the text of err for a user of l: the message of the Error it holds, else its own text after its kind.
func (l *Localizer) Reason(
	err error,
	kinds ...error,
) string {
	var e *Error
	if errors.As(err, &e) {
		if text, sayErr := l.Say(e.Message); sayErr == nil {
			return text
		}
		return e.english
	}
	msg := err.Error()
	for _, kind := range kinds {
		if _, after, ok := strings.Cut(msg, kind.Error()+": "); ok {
			return after
		}
	}
	return msg
}
