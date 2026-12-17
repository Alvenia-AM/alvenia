// SPDX-License-Identifier: EUPL-1.2

package web

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/alvenia-am/alvenia/internal/auth"
	"github.com/alvenia-am/alvenia/internal/i18n"
	"github.com/alvenia-am/alvenia/internal/meta"
)

const (
	// liveBatch gathers the files of one upload, a Maven deploy sends several, into one refresh.
	liveBatch = 500 * time.Millisecond
	// livePing keeps idle proxies from closing a quiet connection.
	livePing = 30 * time.Second
	// liveLifetime ends every connection after a while; the page reconnects at once, signed in again,
	// so a signed-out user or a revoked permission stops reaching the page within this delay.
	liveLifetime = 10 * time.Minute
)

// liveView is the page a connection refreshes: Repository, as organization/repository, and Prefix are set on a
// folder page only.
type liveView struct {
	Repository string
	Prefix     string
}

// concerns reports whether a file saved in repository at path changes what the view shows.
func (v liveView) concerns(
	repository string,
	path string,
) bool {
	return v.Repository == "" || (repository == v.Repository && strings.HasPrefix(path, v.Prefix))
}

// url and region name the page to fetch again and the part of it to replace.
func (v liveView) url() string {
	if v.Repository == "" {
		return "/"
	}
	// Repository is organization/repository, two segments that each stay escaped.
	return "/browse/" + escapePath(v.Repository) + "/" + escapePath(v.Prefix)
}

func (v liveView) region() string {
	if v.Repository == "" {
		return "home-live"
	}
	return "browse-entries"
}

// liveMessage is what a page is sent: refresh a region and say what arrived.
type liveMessage struct {
	URL     string
	Region  string
	Message string
}

// live serves /ws: the home page, or a folder page, keeps a connection open and refreshes itself
// when a file it may read is saved, on any instance.
func (u *UI) live(
	w http.ResponseWriter,
	r *http.Request,
) {
	p := u.caller(r)
	view := liveView{Repository: r.URL.Query().Get("repository"), Prefix: r.URL.Query().Get("prefix")}
	// The connection speaks the language of the page that opened it.
	lang := u.language(r, p)
	// Accept refuses a page of another origin, so another site cannot watch a user's repositories.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() {
		_ = conn.CloseNow()
	}()
	ctx := conn.CloseRead(r.Context())
	events, unsubscribe := u.hub.Subscribe()
	defer unsubscribe()

	ping := time.NewTicker(livePing)
	defer ping.Stop()
	lifetime := time.NewTimer(liveLifetime)
	defer lifetime.Stop()
	var batch []meta.AssetEvent
	var flush <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-lifetime.C:
			_ = conn.Close(websocket.StatusTryAgainLater, "reconnect")
			return
		case <-ping.C:
			if err := pingWithin(ctx, conn, 10*time.Second); err != nil {
				return
			}
		case e, open := <-events:
			if !open {
				_ = conn.Close(websocket.StatusServiceRestart, "server stopping")
				return
			}
			if view.concerns(e.Repository, e.Path) {
				if batch == nil {
					flush = time.After(liveBatch)
				}
				batch = append(batch, e)
			}
		case <-flush:
			update, ok, err := u.liveUpdate(ctx, p, view, batch, u.catalog.In(lang))
			batch, flush = nil, nil
			if ok && err == nil {
				err = u.send(ctx, conn, update, lang)
			}
			if err != nil {
				// A page closed meanwhile is the usual end of a connection, not a failure.
				if ctx.Err() == nil {
					u.logger.Warn("live update failed", "error", err)
				}
				return
			}
		}
	}
}

func pingWithin(
	ctx context.Context,
	conn *websocket.Conn,
	timeout time.Duration,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return conn.Ping(ctx)
}

// liveUpdate keeps the events of repositories p may read now, checked at each batch rather than at
// connection, and describes them; ok is false when none is left.
func (u *UI) liveUpdate(
	ctx context.Context,
	p auth.Principal,
	view liveView,
	batch []meta.AssetEvent,
	loc *i18n.Localizer,
) (liveMessage, bool, error) {
	readable, err := u.auth.Readable(ctx, p)
	if err != nil {
		return liveMessage{}, false, err
	}
	var shown []meta.AssetEvent
	for _, e := range batch {
		if slices.Contains(readable, e.RepositoryID) {
			shown = append(shown, e)
		}
	}
	if len(shown) == 0 {
		return liveMessage{}, false, nil
	}
	last := shown[len(shown)-1]
	var message string
	switch {
	case len(shown) == 1:
		message, err = loc.T("live.new-file", "Repository", last.Repository, "Path", last.Path)
	case slices.ContainsFunc(shown, func(e meta.AssetEvent) bool { return e.Repository != last.Repository }):
		message, err = loc.T("live.new-files", "Count", len(shown))
	default:
		message, err = loc.T("live.new-files-in", "Count", len(shown), "Repository", last.Repository)
	}
	if err != nil {
		return liveMessage{}, false, err
	}
	return liveMessage{URL: view.url(), Region: view.region(), Message: message}, true, nil
}

func (u *UI) send(
	ctx context.Context,
	conn *websocket.Conn,
	update liveMessage,
	lang string,
) error {
	var buf bytes.Buffer
	if err := u.pages[lang]["repositories"].ExecuteTemplate(&buf, "live-update", update); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, buf.Bytes())
}
