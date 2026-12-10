// SPDX-License-Identifier: EUPL-1.2

package web_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/alvenia-am/alvenia/internal/core/coretest"
)

// watch opens the live connection of a page, as user (empty for anonymous) with password, and returns
// its messages. A single goroutine reads: cancelling a read would close the connection.
func watch(
	t *testing.T,
	env *coretest.Env,
	query string,
	user string,
	password string,
) <-chan string {
	t.Helper()
	header := http.Header{}
	if user != "" {
		req, _ := http.NewRequest(http.MethodGet, env.URL, nil)
		req.SetBasicAuth(user, password)
		header.Set("Authorization", req.Header.Get("Authorization"))
	}
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(env.URL, "http")+"/ws"+query, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.CloseNow()
	})
	messages := make(chan string, 16)
	go func() {
		defer close(messages)
		for {
			_, msg, err := conn.Read(t.Context())
			if err != nil {
				return
			}
			messages <- string(msg)
		}
	}()
	return messages
}

// next returns the next message, waiting a few seconds at most.
func next(
	t *testing.T,
	messages <-chan string,
) string {
	t.Helper()
	select {
	case msg := <-messages:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("no live update")
		return ""
	}
}

// quietFor reports whether no message arrives during d; a message that arrives is consumed.
func quietFor(
	messages <-chan string,
	d time.Duration,
) bool {
	select {
	case <-messages:
		return false
	case <-time.After(d):
		return true
	}
}

// put uploads a file as the administrator.
func put(
	t *testing.T,
	env *coretest.Env,
	path string,
) {
	t.Helper()
	user, password := env.User, env.Password
	env.User, env.Password = "admin", coretest.AdminPassword
	defer func() {
		env.User, env.Password = user, password
	}()
	if r := env.Do(t, http.MethodPut, "/repository/default/"+path, strings.NewReader("x"), nil); r.Status != http.StatusCreated {
		t.Fatalf("PUT %s = %d", path, r.Status)
	}
}

// ready uploads under dir until the page hears of it, so the server listens before the test counts on it,
// then waits for a quiet second, so no warm-up message is read as the test's.
func ready(
	t *testing.T,
	env *coretest.Env,
	messages <-chan string,
	dir string,
) {
	t.Helper()
	for i := 0; quietFor(messages, 250*time.Millisecond); i++ {
		if i == 40 {
			t.Fatal("the live connection never heard of an upload")
		}
		put(t, env, dir+"warmup.txt")
	}
	for !quietFor(messages, time.Second) {
	}
}

func TestTheHomePageHearsOnlyOfFilesItsVisitorMayRead(t *testing.T) {
	env := newEnv(t)
	messages := watch(t, env, "", "", "")
	ready(t, env, messages, "public/")
	// The private upload comes first: if it leaked, it would be the message read.
	put(t, env, "private/secret.txt")
	time.Sleep(time.Second)
	put(t, env, "public/news.txt")
	msg := next(t, messages)
	if strings.Contains(msg, "secret") || !strings.Contains(msg, "New in default/public: news.txt") {
		t.Errorf("anonymous heard %s", msg)
	}
	if !strings.Contains(msg, `hx-get="/"`) || !strings.Contains(msg, `hx-select="#home-live"`) {
		t.Errorf("the message does not refresh the home page: %s", msg)
	}
}

func TestAFolderPageHearsOnlyOfItsOwnFolder(t *testing.T) {
	env := newEnv(t)
	messages := watch(t, env, "?repository=default/public&prefix=docs/", "admin", coretest.AdminPassword)
	ready(t, env, messages, "public/docs/")
	put(t, env, "public/elsewhere.txt")
	time.Sleep(time.Second)
	put(t, env, "public/docs/guide.txt")
	msg := next(t, messages)
	if strings.Contains(msg, "elsewhere") || !strings.Contains(msg, "docs/guide.txt") || !strings.Contains(msg, `hx-get="/browse/default/public/docs/"`) {
		t.Errorf("the folder page heard %s", msg)
	}
}

func TestAnotherSiteCannotWatchTheRepositories(t *testing.T) {
	env := newEnv(t)
	_, resp, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(env.URL, "http")+"/ws", &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {"https://evil.example"}},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cross-origin connection = %v, %v; want 403", resp, err)
	}
}
