// SPDX-License-Identifier: EUPL-1.2

// Package web is the browser interface: server-rendered pages enhanced with htmx,
// embedded in the binary.
package web

import (
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alvenia-am/alvenia/internal/admin"
	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/bytesize"
	"github.com/alvenia-am/alvenia/internal/core"
	"github.com/alvenia-am/alvenia/internal/live"
	"github.com/alvenia-am/alvenia/internal/meta"
	"github.com/alvenia-am/alvenia/internal/signing"
)

//go:embed templates static
var files embed.FS

// searchLimit caps the hits of one search, which is a lookup, not an export.
const searchLimit = 50

// UI serves the pages.
type UI struct {
	db     *meta.DB
	auth   *auth.Service
	hub    *live.Hub
	logger *slog.Logger
	pages  map[string]*template.Template
	// groups reports whether a format offers groups.
	groups func(string) bool
}

// New parses the embedded templates; a parse error is a build defect, caught by the tests.
// hub brings the saved assets to the pages that refresh themselves.
func New(
	db *meta.DB,
	authn *auth.Service,
	hub *live.Hub,
	logger *slog.Logger,
	groups func(string) bool,
) (*UI, error) {
	pages := map[string]*template.Template{}
	for _, name := range []string{"repositories", "browse", "asset", "search", "guide", "login", "error"} {
		t, err := parsePage(name)
		if err != nil {
			return nil, err
		}
		pages[name] = t
	}
	return &UI{db: db, auth: authn, hub: hub, logger: logger, pages: pages, groups: groups}, nil
}

// parsePage parses one page over the shared layout and partials, and the frames it is drawn in.
func parsePage(
	name string,
	frames ...string,
) (*template.Template, error) {
	patterns := []string{"templates/layout.html", "templates/partials.html"}
	for _, f := range frames {
		patterns = append(patterns, "templates/"+f+".html")
	}
	patterns = append(patterns, "templates/"+name+".html")
	return template.New("layout.html").Funcs(template.FuncMap{
		"size":       humanSize,
		"done":       doneNotice,
		"failed":     failedNotice,
		"byteSize":   bytesize.Format,
		"formatIcon": formatIcon,
		"typeInfo":   describeType,
		"types": func() []typeInfo {
			return repositoryTypes
		},
		"initial": initial,
		"inc": func(i int) int {
			return i + 1
		},
		"ago": func(t time.Time) string {
			return ago(t, time.Now())
		},
		"stat": func(iconName string, color string, value any, label string) statCard {
			return statCard{Icon: iconName, Color: color, Value: value, Label: label}
		},
		"path":    escapePath,
		"section": section,
		"adminSection": func(page string) adminSection {
			return adminSections[page]
		},
		// adminMenu is the menu of the administration a page belongs to, with each entry's full address.
		"adminMenu": func(s adminSection, org string) []adminEntry {
			menu, base := orgMenu, orgBase(org)
			if s.Platform {
				menu, base = platformMenu, platformBase
			}
			entries := make([]adminEntry, len(menu))
			for i, e := range menu {
				e.URL = base + e.URL
				entries[i] = e
			}
			return entries
		},
		"ageUnits": func() []ageUnit {
			return ageUnits
		},
		"signingAlgorithms": func() []signing.Algorithm {
			return signing.Algorithms
		},
		"minPassword": func() int {
			return admin.MinPassword
		},
		"count": count,
	}).ParseFS(files, patterns...)
}

// count says how many of a thing there are, the noun in the plural but for one.
func count(
	n int64,
	noun string,
) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.FormatInt(n, 10) + " " + noun + "s"
}

// statCard is one figure of the home page.
type statCard struct {
	Icon  string
	Color string
	Value any
	Label string
}

// ago tells how long before now t was, for reading; the page shows the exact time on hover.
func ago(
	t time.Time,
	now time.Time,
) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " h ago"
	case d < 30*24*time.Hour:
		days := int(d / (24 * time.Hour))
		if days == 1 {
			return "yesterday"
		}
		return strconv.Itoa(days) + " days ago"
	default:
		return t.Format("2 Jan 2006")
	}
}

// initial is the first letter of a name, for an avatar.
func initial(
	name string,
) string {
	if name == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(name)
	return strings.ToUpper(string(r))
}

// section is the navigation entry a page belongs to: a repository, a folder or a file are under Repositories.
func section(
	page string,
) string {
	switch {
	case page == "browse" || page == "asset":
		return "repositories"
	case adminSections[page].Platform:
		return "platform"
	case adminSections[page].Key != "":
		return "admin"
	default:
		return page
	}
}

// escapePath escapes each segment of a repository path for a URL, so "#", "?" or "%" in a file name stay part of it.
func escapePath(
	p string,
) string {
	segments := strings.Split(p, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return strings.Join(segments, "/")
}

// Handler routes the pages and the embedded static files, plus what each extra mounts.
func (u *UI) Handler(
	extras ...interface{ Mount(*http.ServeMux) },
) http.Handler {
	mux := http.NewServeMux()
	static, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", u.repositories)
	mux.HandleFunc("GET /browse/{org}/{name}/{path...}", u.browse)
	mux.HandleFunc("GET /search", u.search)
	mux.HandleFunc("GET /guide", u.guide)
	mux.HandleFunc("GET /ws", u.live)
	mux.HandleFunc("GET /login", u.loginPage)
	mux.HandleFunc("POST /login", u.login)
	mux.HandleFunc("POST /logout", u.logout)
	for _, e := range extras {
		e.Mount(mux)
	}
	return secured(mux)
}

// secured adds the headers that keep the pages from being framed or running foreign scripts, and refuses
// a form posted from another site: SameSite covers the session cookie, but a browser also replays the
// Basic credentials a repository download prompted for.
func secured(
	h http.Handler,
) http.Handler {
	h = http.NewCrossOriginProtection().Handler(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The stylesheet draws checkboxes and selects with data: images.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		// Every page and asset comes from this origin, which no other site may embed or script.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}

// page is what every template receives: the caller, which page it is and the page's own data.
type page struct {
	User  auth.Principal
	Page  string
	Data  any
	Error string
	// Done confirms what the form that led here did.
	Done string
	// Administered are the organizations the caller administers, for the menu.
	Administered []auth.OrganizationRole
	// Org is the organization an administration page is about; zero elsewhere.
	Org meta.Organization
}

// newPage describes the page name for the caller of r; a failure to read what they administer only hides the
// administration link.
func (u *UI) newPage(
	r *http.Request,
	name string,
	data any,
) page {
	p := u.caller(r)
	seen, err := u.auth.Organizations(r.Context(), p)
	if err != nil {
		u.logger.Warn("organizations of the caller unread", "error", err)
	}
	var administered []auth.OrganizationRole
	for _, o := range seen {
		if o.Role == meta.OrgAdmin {
			administered = append(administered, o)
		}
	}
	return page{User: p, Page: name, Data: data, Administered: administered}
}

func (u *UI) render(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	name string,
	data any,
) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := u.pages[name].Execute(w, u.newPage(r, name, data)); err != nil {
		u.logger.Warn("page rendering interrupted", "page", name, "error", err)
	}
}

// fail renders the error page, or sends an anonymous caller to the login page.
func (u *UI) fail(
	w http.ResponseWriter,
	r *http.Request,
	err error,
) {
	switch {
	case errors.Is(err, core.ErrUnauthenticated):
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
	case errors.Is(err, core.ErrForbidden):
		u.render(w, r, http.StatusForbidden, "error", "You may not see this page.")
	case errors.Is(err, meta.ErrNotFound):
		u.render(w, r, http.StatusNotFound, "error", "Nothing here.")
	default:
		u.logger.Error("page failed", "path", r.URL.Path, "error", err)
		u.render(w, r, http.StatusInternalServerError, "error", "Something went wrong.")
	}
}

// caller authenticates the request; credentials that no longer hold are treated as anonymous.
func (u *UI) caller(
	r *http.Request,
) auth.Principal {
	p, err := u.auth.Authenticate(r)
	if err != nil {
		return auth.Principal{}
	}
	return p
}

// notice is what the toast template shows: a success, or an error that stays longer and is read out at once.
type notice struct {
	Text string
	// Tone is the colour of the icon, border and progress bar; Icon names the icon.
	Tone string
	Icon string
	// Delay is how long, in milliseconds, the toast stays.
	Delay int
	// Live is the aria-live politeness of the toast.
	Live string
}

func doneNotice(
	text string,
) notice {
	return notice{Text: text, Tone: "green", Icon: "check", Delay: 5000, Live: "polite"}
}

func failedNotice(
	text string,
) notice {
	return notice{Text: text, Tone: "danger", Icon: "alert-triangle", Delay: 30000, Live: "assertive"}
}

// humanSize renders a byte count for reading, never for storage.
func humanSize(
	n int64,
) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	// A non-breaking space, so a size never wraps between its number and its unit.
	if i == 0 {
		return strconv.FormatInt(n, 10) + "\u00a0B"
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + "\u00a0" + units[i]
}

// safeNext keeps a post-login redirect on this site.
func safeNext(
	next string,
) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

// sessionCookie sets the session token; a negative maxAge, in seconds, deletes the cookie. It is always
// Secure: the web interface needs HTTPS, or localhost, which browsers treat as secure.
func sessionCookie(
	value string,
	maxAge int,
) *http.Cookie {
	return &http.Cookie{
		Name:     auth.SessionCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}
}

// doneCookie carries, from a form to the page it redirects to, the key of the confirmation to show.
const doneCookie = "alvenia_done"

// redirectDone redirects to next, which shows the confirmation done once: the address stays clean and a
// reload does not show it again.
func redirectDone(
	w http.ResponseWriter,
	r *http.Request,
	next string,
	done string,
) {
	http.SetCookie(w, doneCookieWith(done, 60))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// doneCookieWith is the confirmation cookie, the same attributes to set it and to delete it, which a negative
// maxAge does.
func doneCookieWith(
	value string,
	maxAge int,
) *http.Cookie {
	return &http.Cookie{
		Name:     doneCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	}
}

// takeDone returns the confirmation a form left, and deletes it; an unknown key shows nothing.
func takeDone(
	w http.ResponseWriter,
	r *http.Request,
) string {
	c, err := r.Cookie(doneCookie)
	if err != nil {
		return ""
	}
	http.SetCookie(w, doneCookieWith("", -1))
	return doneMessages[c.Value]
}
