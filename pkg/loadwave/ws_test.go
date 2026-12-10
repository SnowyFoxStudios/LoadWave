// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package loadwave_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/SnowyFoxStudios/LoadWave/pkg/loadwave"
)

// wsServer serves /auth/login like sessionServer and a /ws endpoint that
// refuses the upgrade with 401 unless the session cookie is present. Once
// connected it sends a greeting naming the session and the X-Client header it
// saw, then echoes every message back until the client closes.
func wsServer(t *testing.T, tlsH2 bool) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "auth_token", Value: "access-alice", Path: "/"})
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		token, err := r.Cookie("auth_token")
		if err != nil {
			http.Error(w, "not signed in", http.StatusUnauthorized)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()

		ctx := r.Context()
		greeting := token.Value + " " + r.Header.Get("X-Client")
		if err := conn.Write(ctx, websocket.MessageText, []byte(greeting)); err != nil {
			return
		}
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if err := conn.Write(ctx, typ, data); err != nil {
				return
			}
		}
	})

	server := httptest.NewUnstartedServer(mux)
	if tlsH2 {
		server.EnableHTTP2 = true
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server
}

func newWSVU(t *testing.T, baseURL string, opts loadwave.HTTPOptions) (*loadwave.VU, *captureRecorder) {
	t.Helper()

	factory := newSessionFactory(t, baseURL, opts)
	recorder := &captureRecorder{}
	vu := loadwave.NewVU(loadwave.VUConfig{ID: 1, Scenario: "realtime", Recorder: recorder, HTTP: factory.New()})
	t.Cleanup(func() { _ = vu.Close() })
	return vu, recorder
}

func (c *captureRecorder) count(metric string) (n int, sum float64) {
	for _, o := range c.observations {
		if o.metric == metric {
			n++
			sum += o.value
		}
	}
	return n, sum
}

func wsContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestWSDialCarriesTheVUSessionAndHeaders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		tlsH2 bool
	}{
		{"plaintext", false},
		// An HTTP/2-capable TLS server: the upgrade must still negotiate
		// HTTP/1.1, which a shared ForceAttemptHTTP2 transport must allow.
		{"tls with h2 enabled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server := wsServer(t, tc.tlsH2)
			vu, recorder := newWSVU(t, server.URL, loadwave.HTTPOptions{
				Headers:               http.Header{"X-Client": {"run-wide"}},
				InsecureSkipTLSVerify: true,
			})
			ctx := wsContext(t)

			if _, err := vu.HTTP().Do(ctx, loadwave.Request{Method: http.MethodPost, URL: "/auth/login"}); err != nil {
				t.Fatalf("login: %v", err)
			}

			conn, err := vu.WS().Dial(ctx, "/ws", loadwave.WSDialOptions{})
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			defer func() { _ = conn.Close() }()

			greeting, err := conn.ReadText(ctx)
			if err != nil {
				t.Fatalf("read greeting: %v", err)
			}
			if greeting != "access-alice run-wide" {
				t.Fatalf("greeting = %q: the handshake did not carry the session cookie and run-wide header", greeting)
			}

			if n, _ := recorder.count(loadwave.MetricWSSessions); n != 1 {
				t.Errorf("ws_sessions observations = %d, want 1", n)
			}
			// Recorded, not positive: a loopback handshake can finish inside
			// the Windows clock's resolution and read as 0 ms.
			obs, ok := recorder.find(loadwave.MetricWSConnecting)
			if !ok || obs.value < 0 {
				t.Errorf("ws_connecting = %+v, want a recorded, non-negative duration", obs)
			}
			if name, _ := obs.labels.Get(loadwave.LabelName); name != "WS /ws" {
				t.Errorf("name label = %q, want the derived WS /ws", name)
			}
			if failed, _ := recorder.find(loadwave.MetricWSConnectFailed); failed.truthy {
				t.Error("a successful dial was recorded as failed")
			}
		})
	}
}

func TestWSConnExchangesAndCountsMessages(t *testing.T) {
	t.Parallel()

	server := wsServer(t, false)
	vu, recorder := newWSVU(t, server.URL, loadwave.HTTPOptions{})
	ctx := wsContext(t)
	if err := vu.HTTP().SetCookies("/", &http.Cookie{Name: "auth_token", Value: "seeded"}); err != nil {
		t.Fatalf("SetCookies: %v", err)
	}

	conn, err := vu.WS().Dial(ctx, "/ws", loadwave.WSDialOptions{
		Name:   "board feed",
		Header: http.Header{"X-Client": {"per-dial"}},
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if greeting, _ := conn.ReadText(ctx); greeting != "seeded per-dial" {
		t.Fatalf("greeting = %q, want the per-dial header to win", greeting)
	}

	type event struct {
		Kind string `json:"kind"`
		ID   int    `json:"id"`
	}
	if err := conn.WriteJSON(ctx, event{Kind: "move", ID: 7}); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	var echoed event
	if err := conn.ReadJSON(ctx, &echoed); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if echoed != (event{Kind: "move", ID: 7}) {
		t.Fatalf("echoed = %+v", echoed)
	}
	if err := conn.WriteText(ctx, "ping"); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if text, err := conn.ReadText(ctx); err != nil || text != "ping" {
		t.Fatalf("ReadText = %q, %v", text, err)
	}

	if err := conn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	if n, sum := recorder.count(loadwave.MetricWSMsgsSent); n != 2 || sum != 2 {
		t.Errorf("ws_msgs_sent = %d observations summing to %v, want 2", n, sum)
	}
	// The greeting plus two echoes.
	if _, sum := recorder.count(loadwave.MetricWSMsgsReceived); sum != 3 {
		t.Errorf("ws_msgs_received sum = %v, want 3", sum)
	}
	if n, _ := recorder.count(loadwave.MetricWSSessionDuration); n != 1 {
		t.Errorf("ws_session_duration observations = %d, want exactly 1 despite two Close calls", n)
	}
	sent, _ := recorder.find(loadwave.MetricWSMsgsSent)
	if name, _ := sent.labels.Get(loadwave.LabelName); name != "board feed" {
		t.Errorf("message name label = %q, want the dial's Name", name)
	}
}

func TestWSDialRecordsARefusedHandshake(t *testing.T) {
	t.Parallel()

	server := wsServer(t, false)
	vu, recorder := newWSVU(t, server.URL, loadwave.HTTPOptions{})

	// No login: the server answers the upgrade with 401.
	conn, err := vu.WS().Dial(wsContext(t), "/ws", loadwave.WSDialOptions{})
	if err == nil {
		_ = conn.Close()
		t.Fatal("Dial without a session succeeded")
	}

	failed, ok := recorder.find(loadwave.MetricWSConnectFailed)
	if !ok || !failed.truthy {
		t.Fatal("a refused handshake was not recorded as a failed connection")
	}
	if status, _ := failed.labels.Get(loadwave.LabelStatus); status != "401" {
		t.Errorf("status label = %q, want 401", status)
	}
	if class, _ := failed.labels.Get(loadwave.LabelError); class != "handshake" {
		t.Errorf("error label = %q, want handshake", class)
	}
	if n, _ := recorder.count(loadwave.MetricWSSessions); n != 0 {
		t.Error("a refused handshake was counted as a session")
	}
}

func TestWSDialRecordsANetworkFailure(t *testing.T) {
	t.Parallel()

	server := wsServer(t, false)
	url := server.URL
	server.Close()

	vu, recorder := newWSVU(t, url, loadwave.HTTPOptions{})
	_, err := vu.WS().Dial(wsContext(t), "/ws", loadwave.WSDialOptions{Timeout: 2 * time.Second})
	if err == nil {
		t.Fatal("Dial to a closed server succeeded")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("Dial error = %v, want a network failure", err)
	}

	failed, ok := recorder.find(loadwave.MetricWSConnectFailed)
	if !ok || !failed.truthy {
		t.Fatal("a network failure was not recorded")
	}
	if status, _ := failed.labels.Get(loadwave.LabelStatus); status != "0" {
		t.Errorf("status label = %q, want 0 when no response arrived", status)
	}
	if class, _ := failed.labels.Get(loadwave.LabelError); class == "" || class == "handshake" {
		t.Errorf("error label = %q, want a transport classification", class)
	}
}
