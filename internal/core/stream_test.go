// SPDX-License-Identifier: EUPL-1.2

package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alvenia-am/alvenia/internal/meta"
)

// heldRemote sends the first part of a file, then waits for release to send the rest, or to cut the connection
// when fail is set; it counts the downloads.
type heldRemote struct {
	srv     *httptest.Server
	release chan struct{}
	fail    atomic.Bool
	hits    atomic.Int32
}

func newHeldRemote(
	t *testing.T,
	first string,
	rest string,
	announceSize bool,
) *heldRemote {
	h := &heldRemote{release: make(chan struct{})}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.hits.Add(1)
		w.Header().Set("Content-Type", "application/java-archive")
		if announceSize {
			w.Header().Set("Content-Length", strconv.Itoa(len(first)+len(rest)))
		}
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		<-h.release
		if h.fail.Load() {
			// Cut the connection mid-file, as a remote going away does.
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = io.WriteString(w, rest)
	}))
	t.Cleanup(func() {
		select {
		case <-h.release:
		default:
			close(h.release)
		}
		h.srv.Close()
	})
	return h
}

// readN reads exactly n bytes, or fails the test after a few seconds.
func readN(
	t *testing.T,
	r io.Reader,
	n int,
) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, n)
		_, _ = io.ReadFull(r, buf)
		got <- string(buf)
	}()
	select {
	case s := <-got:
		return s
	case <-time.After(5 * time.Second):
		t.Fatalf("%d bytes not received while the remote still sends", n)
		return ""
	}
}

// spoolDir makes the system temporary directory, where transfers write, one the test can check is left empty.
func spoolDir(
	t *testing.T,
) func() {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return func() {
		t.Helper()
		if left, _ := filepath.Glob(filepath.Join(dir, "alvenia-transfer-*")); len(left) > 0 {
			t.Errorf("transfer files left behind: %v", left)
		}
	}
}

func TestAClientReceivesWhatTheRemoteSendsBeforeTheDownloadEnds(t *testing.T) {
	f := newFixture(t)
	checkSpool := spoolDir(t)
	ctx := context.Background()
	remote := newHeldRemote(t, "first part, ", "then the rest", true)
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: remote.srv.URL})

	first, err := f.svc.Stream(ctx, proxy, "lib.jar")
	if err != nil {
		t.Fatal(err)
	}
	if !first.Streamed || first.Asset.Size != int64(len("first part, then the rest")) || first.Asset.ContentType != "application/java-archive" {
		t.Errorf("streamed content = %+v", first.Asset)
	}
	if got := readN(t, first.Body, len("first part, ")); got != "first part, " {
		t.Errorf("first bytes = %q", got)
	}
	// A client coming while the remote still sends follows the same download, from the start.
	second, err := f.svc.Stream(ctx, proxy, "lib.jar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Asset(ctx, proxy.ID, "lib.jar"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("the asset is saved before its download ends: %v", err)
	}
	close(remote.release)
	rest, err := io.ReadAll(first.Body)
	if err != nil || string(rest) != "then the rest" {
		t.Errorf("rest = %q, %v", rest, err)
	}
	all, err := io.ReadAll(second.Body)
	if err != nil || string(all) != "first part, then the rest" {
		t.Errorf("second client = %q, %v", all, err)
	}
	_ = first.Body.Close()
	_ = second.Body.Close()
	if n := remote.hits.Load(); n != 1 {
		t.Errorf("remote asked %d times, want one download shared", n)
	}
	got, err := f.get(t, proxy, "lib.jar")
	expect(t, got, err, "first part, then the rest")
	if cached, err := f.svc.Stream(ctx, proxy, "lib.jar"); err != nil || cached.Streamed || cached.Asset.Digest == "" {
		t.Errorf("a cached file = %+v, %v; want it served from the store", cached.Asset, err)
	}
	checkSpool()
}

func TestADownloadFailingMidwayFailsItsClientsAndSavesNothing(t *testing.T) {
	f := newFixture(t)
	checkSpool := spoolDir(t)
	ctx := context.Background()
	remote := newHeldRemote(t, "half of it", "never sent", true)
	proxy := f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: remote.srv.URL})
	c, err := f.svc.Stream(ctx, proxy, "lib.jar")
	if err != nil {
		t.Fatal(err)
	}
	readN(t, c.Body, len("half of it"))
	remote.fail.Store(true)
	close(remote.release)
	if rest, err := io.ReadAll(c.Body); err == nil {
		t.Errorf("a cut download read as complete: %q", rest)
	}
	_ = c.Body.Close()
	if _, err := f.db.Asset(ctx, proxy.ID, "lib.jar"); !errors.Is(err, meta.ErrNotFound) {
		t.Errorf("a cut download was saved: %v", err)
	}
	checkSpool()
}

func TestAStreamedResponseWithoutSizeIsAbortedWhenTheDownloadFails(t *testing.T) {
	f := newFixture(t)
	remote := newHeldRemote(t, "half of it", "never sent", false)
	f.repo(t, meta.Repository{Name: "proxy", Type: meta.Proxy, RemoteURL: remote.srv.URL})
	srv := httptest.NewServer(f.svc.Router())
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/repository/default/proxy/lib.jar")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK || resp.ContentLength != -1 || resp.Header.Get("ETag") != "" {
		t.Errorf("streamed response = %d, length %d, ETag %q", resp.StatusCode, resp.ContentLength, resp.Header.Get("ETag"))
	}
	readN(t, resp.Body, len("half of it"))
	remote.fail.Store(true)
	close(remote.release)
	if rest, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("an aborted download ended as a complete response: %q", rest)
	}
}
