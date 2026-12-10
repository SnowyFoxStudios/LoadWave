// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package loadwave_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

// sessionServer imitates an application with cookie-based auth: logging in
// sets a site-wide access cookie and a refresh cookie scoped to /auth, and
// every other endpoint answers 401 without the access cookie. Each endpoint
// echoes the Cookie header it received so tests can see exactly what was sent.
func sessionServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	login := func(w http.ResponseWriter, r *http.Request) {
		user := r.URL.Query().Get("user")
		if user == "" {
			user = "alice"
		}
		http.SetCookie(w, &http.Cookie{Name: "auth_token", Value: "access-" + user, Path: "/", HttpOnly: true})
		http.SetCookie(w, &http.Cookie{Name: "refresh_token", Value: "refresh-" + user, Path: "/auth", HttpOnly: true})
	}
	mux.HandleFunc("POST /auth/login", login)
	mux.HandleFunc("GET /auth/login-redirect", func(w http.ResponseWriter, r *http.Request) {
		login(w, r)
		http.Redirect(w, r, "/api/me", http.StatusFound)
	})
	mux.HandleFunc("GET /auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.Header.Get("Cookie")))
	})
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		token, err := r.Cookie("auth_token")
		if err != nil {
			http.Error(w, "not signed in", http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-Cookie", r.Header.Get("Cookie"))
		_, _ = w.Write([]byte(token.Value))
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// newSessionFactory builds an unpaced factory, so the tests run at full speed.
func newSessionFactory(t *testing.T, baseURL string, opts loadwave.HTTPOptions) *loadwave.HTTPClientFactory {
	t.Helper()

	opts.BaseURL = baseURL
	opts.NoBetweenRequests = true
	factory, err := loadwave.NewHTTPClientFactory(opts)
	if err != nil {
		t.Fatalf("NewHTTPClientFactory: %v", err)
	}
	t.Cleanup(factory.Close)
	return factory
}

func newSessionVU(t *testing.T, factory *loadwave.HTTPClientFactory, id int64) *loadwave.VU {
	t.Helper()

	vu := loadwave.NewVU(loadwave.VUConfig{ID: id, Scenario: "session", HTTP: factory.New()})
	t.Cleanup(func() { _ = vu.Close() })
	return vu
}

func mustDo(t *testing.T, vu *loadwave.VU, req loadwave.Request) *loadwave.Response {
	t.Helper()

	resp, err := vu.HTTP().Do(context.Background(), req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	return resp
}

func login(t *testing.T, vu *loadwave.VU, user string) {
	t.Helper()

	resp := mustDo(t, vu, loadwave.Request{Method: http.MethodPost, URL: "/auth/login?user=" + user})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login as %s: status %d", user, resp.StatusCode)
	}
}

func TestCookieJarCarriesTheSessionToLaterRequests(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	vu := newSessionVU(t, newSessionFactory(t, server.URL, loadwave.HTTPOptions{}), 1)

	login(t, vu, "alice")

	me := mustDo(t, vu, loadwave.Request{URL: "/api/me"})
	if me.StatusCode != http.StatusOK || me.Text() != "access-alice" {
		t.Fatalf("GET /api/me after login = %s %q, want 200 access-alice", me, me.Text())
	}
}

func TestCookieJarHonoursCookiePaths(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	vu := newSessionVU(t, newSessionFactory(t, server.URL, loadwave.HTTPOptions{}), 1)
	login(t, vu, "alice")

	// The refresh cookie is scoped to /auth: leaking it to every API call is
	// exactly what the server's Path attribute is there to prevent.
	me := mustDo(t, vu, loadwave.Request{URL: "/api/me"})
	if got := me.Header.Get("X-Cookie"); got != "auth_token=access-alice" {
		t.Errorf("Cookie sent to /api/me = %q, want only the access cookie", got)
	}

	refresh := mustDo(t, vu, loadwave.Request{URL: "/auth/refresh"})
	if got := refresh.Text(); got != "refresh_token=refresh-alice; auth_token=access-alice" {
		t.Errorf("Cookie sent to /auth/refresh = %q, want both cookies, the more specific path first", got)
	}

	if got := vu.HTTP().Cookies("/api/me"); len(got) != 1 || got[0].Name != "auth_token" {
		t.Errorf("Cookies(/api/me) = %v, want just auth_token", got)
	}
	if got := vu.HTTP().Cookies("/auth/refresh"); len(got) != 2 {
		t.Errorf("Cookies(/auth/refresh) = %v, want two cookies", got)
	}
}

func TestCookieJarIsPerVUEvenWithASharedTransport(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	// IsolatePerVU off: both VUs draw connections from one pool, which must
	// not mean they share a session.
	factory := newSessionFactory(t, server.URL, loadwave.HTTPOptions{})
	alice := newSessionVU(t, factory, 1)
	bob := newSessionVU(t, factory, 2)

	login(t, alice, "alice")

	if resp := mustDo(t, bob, loadwave.Request{URL: "/api/me"}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a VU that never logged in got %s, want 401: it saw another VU's session", resp)
	}

	login(t, bob, "bob")
	if resp := mustDo(t, alice, loadwave.Request{URL: "/api/me"}); resp.Text() != "access-alice" {
		t.Errorf("alice is now %q, want access-alice", resp.Text())
	}
	if resp := mustDo(t, bob, loadwave.Request{URL: "/api/me"}); resp.Text() != "access-bob" {
		t.Errorf("bob is now %q, want access-bob", resp.Text())
	}
}

func TestClearCookiesSignsOnlyThatVUOut(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	factory := newSessionFactory(t, server.URL, loadwave.HTTPOptions{})
	alice := newSessionVU(t, factory, 1)
	bob := newSessionVU(t, factory, 2)
	login(t, alice, "alice")
	login(t, bob, "bob")

	alice.HTTP().ClearCookies()

	if got := alice.HTTP().Cookies("/auth/refresh"); len(got) != 0 {
		t.Errorf("cookies after ClearCookies = %v, want none", got)
	}
	if resp := mustDo(t, alice, loadwave.Request{URL: "/api/me"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /api/me after ClearCookies = %s, want 401", resp)
	}
	if resp := mustDo(t, bob, loadwave.Request{URL: "/api/me"}); resp.Text() != "access-bob" {
		t.Errorf("clearing alice's cookies affected bob: %s %q", resp, resp.Text())
	}

	// And the jar still works afterwards: a re-login is the point of clearing.
	login(t, alice, "alice")
	if resp := mustDo(t, alice, loadwave.Request{URL: "/api/me"}); resp.Text() != "access-alice" {
		t.Errorf("re-login after ClearCookies = %s %q", resp, resp.Text())
	}
}

func TestCookiesSetDuringARedirectAreKept(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	vu := newSessionVU(t, newSessionFactory(t, server.URL, loadwave.HTTPOptions{FollowRedirects: true}), 1)

	// The cookie arrives on the 302 itself; the redirected request must carry
	// it, or every "log in, land on the dashboard" flow fails.
	resp := mustDo(t, vu, loadwave.Request{URL: "/auth/login-redirect?user=carol"})
	if resp.StatusCode != http.StatusOK || resp.Text() != "access-carol" {
		t.Fatalf("redirect after login = %s %q, want 200 access-carol", resp, resp.Text())
	}
}

func TestSetCookiesSeedsASession(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	vu := newSessionVU(t, newSessionFactory(t, server.URL, loadwave.HTTPOptions{}), 1)

	err := vu.HTTP().SetCookies("/", &http.Cookie{Name: "auth_token", Value: "access-dave", Path: "/"})
	if err != nil {
		t.Fatalf("SetCookies: %v", err)
	}
	if resp := mustDo(t, vu, loadwave.Request{URL: "/api/me"}); resp.Text() != "access-dave" {
		t.Errorf("seeded session = %s %q, want access-dave", resp, resp.Text())
	}
}

func TestCookiesCanBeDisabled(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	vu := newSessionVU(t, newSessionFactory(t, server.URL, loadwave.HTTPOptions{DisableCookies: true}), 1)

	login(t, vu, "alice")
	if resp := mustDo(t, vu, loadwave.Request{URL: "/api/me"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("with cookies disabled the session was kept: %s", resp)
	}

	if got := vu.HTTP().Cookies("/"); got != nil {
		t.Errorf("Cookies with the jar disabled = %v, want nil", got)
	}
	err := vu.HTTP().SetCookies("/", &http.Cookie{Name: "a", Value: "b"})
	if !errors.Is(err, loadwave.ErrCookiesDisabled) {
		t.Errorf("SetCookies with the jar disabled = %v, want ErrCookiesDisabled", err)
	}
	vu.HTTP().ClearCookies() // must not panic
}

func TestCookieBytesCountTowardBytesOut(t *testing.T) {
	t.Parallel()

	server := sessionServer(t)
	vu := newSessionVU(t, newSessionFactory(t, server.URL, loadwave.HTTPOptions{}), 1)

	before := mustDo(t, vu, loadwave.Request{URL: "/api/me"})
	login(t, vu, "alice")
	after := mustDo(t, vu, loadwave.Request{URL: "/api/me"})

	// Same request line and headers; the only difference is the Cookie
	// header the jar added.
	want := before.BytesOut + int64(len("Cookie: auth_token=access-alice\r\n"))
	if after.BytesOut != want {
		t.Errorf("BytesOut with a session = %d, want %d", after.BytesOut, want)
	}
}
