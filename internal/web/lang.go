// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/i18n"
)

// langCookie keeps the language chosen by a visitor who is not signed in, or before they are.
const langCookie = "alvenia_lang"

// pageSet holds each page parsed once per language, its texts said in that language.
type pageSet map[string]map[string]*template.Template

// parsePages parses the pages named, drawn in frames, in every language of the catalog.
func parsePages(
	catalog *i18n.Catalog,
	names []string,
	frames ...string,
) (pageSet, error) {
	set := pageSet{}
	for _, lang := range catalog.Languages {
		set[lang] = map[string]*template.Template{}
		for _, name := range names {
			t, err := parsePage(name, catalog, catalog.In(lang), frames...)
			if err != nil {
				return nil, err
			}
			set[lang][name] = t
		}
	}
	return set, nil
}

// localFuncs are the template functions that say something in the language of loc.
func localFuncs(
	catalog *i18n.Catalog,
	loc *i18n.Localizer,
) template.FuncMap {
	return template.FuncMap{
		"t": loc.T,
		// n says a message whose form follows a count, such as "3 files".
		"n": func(id string, count any) (string, error) {
			return loc.T(id, "Count", count)
		},
		"lang": func() string {
			return loc.Lang
		},
		"languages": func() []string {
			return catalog.Languages
		},
		// languageName names a language in itself, as its selector lists it.
		"languageName": func(lang string) (string, error) {
			return catalog.In(lang).T("language.name")
		},
		"ago": func(t time.Time) (string, error) {
			return ago(loc, t, time.Now())
		},
		"size": func(n int64) (string, error) {
			return humanSize(loc, n)
		},
		"decimal": func(v float64) (string, error) {
			return decimal(loc, v)
		},
		"done": func(id string) (notice, error) {
			if id == "" {
				return notice{}, nil
			}
			text, err := loc.T(id)
			return doneNotice(text), err
		},
	}
}

// language is the language of the pages for r: the caller's own choice, else the one their browser keeps, else
// the first of Accept-Language Alvenia speaks.
func (u *UI) language(
	r *http.Request,
	caller auth.Principal,
) string {
	if u.catalog.Speaks(caller.Locale) {
		return caller.Locale
	}
	if c, err := r.Cookie(langCookie); err == nil && u.catalog.Speaks(c.Value) {
		return c.Value
	}
	return u.catalog.Match(r.Header.Get("Accept-Language"))
}

// setLanguage keeps the language chosen in the selector: on the caller's account when signed in, in a cookie
// either way, so that the page they sign in from speaks it too.
func (u *UI) setLanguage(
	w http.ResponseWriter,
	r *http.Request,
) {
	lang := r.PostFormValue("lang")
	if !u.catalog.Speaks(lang) {
		http.Error(w, "unknown language", http.StatusBadRequest)
		return
	}
	if caller := u.caller(r); caller.UserID != 0 {
		if err := u.auth.SetLocale(r.Context(), caller.UserID, lang); err != nil {
			u.fail(w, r, err)
			return
		}
	}
	// Secure and strict as the other cookies: the web interface needs HTTPS, or localhost.
	http.SetCookie(w, &http.Cookie{Name: langCookie, Value: lang, Path: "/", MaxAge: 365 * 24 * 3600, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, safeNext(r.PostFormValue("next")), http.StatusSeeOther)
}

// ago says how long ago t was, in loc's language, then its date past a month.
func ago(
	loc *i18n.Localizer,
	t time.Time,
	now time.Time,
) (string, error) {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return loc.T("time.just-now")
	case d < time.Hour:
		return loc.T("time.minutes-ago", "Count", int(d/time.Minute))
	case d < 24*time.Hour:
		return loc.T("time.hours-ago", "Count", int(d/time.Hour))
	case d < 48*time.Hour:
		return loc.T("time.yesterday")
	case d < 30*24*time.Hour:
		return loc.T("time.days-ago", "Count", int(d/(24*time.Hour)))
	default:
		layout, err := loc.T("format.date")
		return t.Format(layout), err
	}
}

// decimal writes v with one decimal, after loc's decimal separator.
func decimal(
	loc *i18n.Localizer,
	v float64,
) (string, error) {
	separator, err := loc.T("format.decimal-separator")
	return strings.Replace(strconv.FormatFloat(v, 'f', 1, 64), ".", separator, 1), err
}

// sizeUnits are the ids of the units of humanSize, by powers of 1024.
var sizeUnits = []string{"size.b", "size.kib", "size.mib", "size.gib", "size.tib"}

// humanSize renders a byte count for reading, never for storage, with loc's decimal separator and units.
func humanSize(
	loc *i18n.Localizer,
	n int64,
) (string, error) {
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(sizeUnits)-1 {
		v /= 1024
		i++
	}
	unit, err := loc.T(sizeUnits[i])
	if err != nil {
		return "", err
	}
	number := strconv.FormatInt(n, 10)
	if i > 0 {
		if number, err = decimal(loc, v); err != nil {
			return "", err
		}
	}
	// A non-breaking space, so a size never wraps between its number and its unit.
	return number + "\u00a0" + unit, nil
}
