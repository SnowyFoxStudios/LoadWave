// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package loadwave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// WebSocket metric names. Recorded by WSClient and WSConn; like every metric
// they carry the VU's labels plus LabelName.
const (
	// MetricWSSessions counts WebSocket connections successfully opened.
	MetricWSSessions = "ws_sessions"
	// MetricWSConnecting is the time to open a connection, in milliseconds:
	// TCP and TLS setup plus the upgrade handshake.
	MetricWSConnecting = "ws_connecting"
	// MetricWSConnectFailed is the share of connection attempts that failed.
	MetricWSConnectFailed = "ws_connect_failed"
	// MetricWSMsgsSent counts messages written.
	MetricWSMsgsSent = "ws_msgs_sent"
	// MetricWSMsgsReceived counts messages read.
	MetricWSMsgsReceived = "ws_msgs_received"
	// MetricWSSessionDuration is how long a connection stayed open, in
	// milliseconds, recorded when it is closed.
	MetricWSSessionDuration = "ws_session_duration"
)

// WSClient opens WebSocket connections on behalf of one virtual user.
//
// The handshake goes through the VU's own HTTP client, so it carries the VU's
// cookies, the run-wide headers and User-Agent, and the run's TLS, proxy and
// base URL settings. An application that authenticates its socket with the
// session cookie therefore needs nothing extra: log in over HTTP, then dial.
type WSClient struct {
	http *HTTPClient
}

// WS returns the VU's WebSocket client. Like HTTP, it panics if the VU was
// built without an HTTP client.
func (vu *VU) WS() *WSClient {
	return &WSClient{http: vu.HTTP()}
}

// WSDialOptions tunes one Dial.
type WSDialOptions struct {
	// Name is the metric label. When empty it is derived from the path, as
	// for HTTP requests, with "WS" in place of the method.
	Name string

	// Header is merged over the run-wide headers for the handshake.
	Header http.Header

	// Subprotocols are offered to the server in Sec-WebSocket-Protocol.
	Subprotocols []string

	// Tags are added to this connection's metrics.
	Tags Labels

	// Timeout bounds the handshake. Zero applies the run's HTTP timeout. It
	// does not limit how long the connection stays open.
	Timeout time.Duration

	// BetweenRequests overrides the run's pacing after this dial, exactly as
	// Request.BetweenRequests does.
	BetweenRequests *Pause
}

// Dial opens a WebSocket connection. rawURL may be ws://, wss://, http://,
// https:// or a path relative to the run's base URL.
//
// Every attempt is recorded in ws_connect_failed; a successful one also in
// ws_sessions and ws_connecting. Like an HTTP request, the dial is followed by
// the run's pacing, so a scenario that keeps failing to connect cannot spin.
func (w *WSClient) Dial(ctx context.Context, rawURL string, opts WSDialOptions) (*WSConn, error) {
	c := w.http
	defer c.pace(ctx, &Request{BetweenRequests: opts.BetweenRequests})

	target, err := c.resolve(rawURL, nil)
	if err != nil {
		return nil, err
	}

	name := opts.Name
	if name == "" {
		name = DeriveRequestName("WS", target.Path)
	}
	labels := w.labels(name, opts.Tags)

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = c.opts.Timeout
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// A shallow copy: same transport, so the connection pool settings apply,
	// and same jar, so the session goes along. The library wants deadlines
	// from the context rather than from http.Client.Timeout.
	handshake := *c.client
	handshake.Timeout = 0

	header := make(http.Header)
	c.mergeHeaders(header, opts.Header)

	start := time.Now()
	//nolint:bodyclose // The library owns the handshake response body and documents that callers never close it.
	conn, resp, err := websocket.Dial(dialCtx, target.String(), &websocket.DialOptions{
		HTTPClient:   &handshake,
		HTTPHeader:   header,
		Subprotocols: opts.Subprotocols,
	})
	elapsed := time.Since(start)

	if err != nil {
		if vu := c.vu; vu != nil && vu.cancelledByStop(err) {
			vu.discardRequest(name, "WS")
		} else {
			w.recordFailure(labels, resp, err)
		}
		return nil, fmt.Errorf("dial %s: %w", target.Redacted(), err)
	}

	// Messages up to the run's body cap, rather than the library's 32 KiB
	// default, which a real-time app's initial snapshot easily exceeds.
	conn.SetReadLimit(c.opts.MaxBodyBytes)

	rec := w.recorder()
	rec.Rate(MetricWSConnectFailed, labels, false)
	rec.Count(MetricWSSessions, labels, 1)
	rec.Trend(MetricWSConnecting, labels, msOf(elapsed))

	return &WSConn{conn: conn, rec: rec, labels: labels, opened: time.Now()}, nil
}

// labels builds the series labels for one connection.
func (w *WSClient) labels(name string, tags Labels) Labels {
	var labels Labels
	if vu := w.http.vu; vu != nil {
		labels = vu.Labels()
	}
	labels = labels.With(LabelName, name, LabelMethod, "WS")
	tags.All(func(k, v string) bool {
		labels = labels.With(k, v)
		return true
	})
	return labels
}

// recorder returns the VU's recorder, or a discarding one for a client used
// outside a VU.
func (w *WSClient) recorder() Recorder {
	if vu := w.http.vu; vu != nil {
		return vu.Metrics()
	}
	return DiscardRecorder()
}

// recordFailure records a failed dial with a bounded error label.
func (w *WSClient) recordFailure(labels Labels, resp *http.Response, err error) {
	class := classifyError(err)
	status := 0
	if resp != nil {
		status = resp.StatusCode
		// The server answered but refused the upgrade — typically 401 from
		// an expired session or 404 from a wrong path. The status label says
		// which; the error label only needs to say it was not the network.
		if status != http.StatusSwitchingProtocols {
			class = "handshake"
		}
	}
	labels = labels.With(LabelStatus, strconv.Itoa(status), LabelError, class)
	w.recorder().Rate(MetricWSConnectFailed, labels, true)
}

// WSConn is an open WebSocket connection.
//
// Unlike the VU, a WSConn may be used from more than one goroutine: one
// reading while another writes is the normal shape of a real-time client, and
// both the underlying connection and the metric recorder are safe for it.
// The goroutines must be finished before the iteration returns.
type WSConn struct {
	conn   *websocket.Conn
	rec    Recorder
	labels Labels
	opened time.Time
	closed sync.Once
}

// Read waits for the next message, text or binary, and returns its payload.
func (c *WSConn) Read(ctx context.Context) ([]byte, error) {
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	c.rec.Count(MetricWSMsgsReceived, c.labels, 1)
	return data, nil
}

// ReadText is Read returning a string.
func (c *WSConn) ReadText(ctx context.Context) (string, error) {
	data, err := c.Read(ctx)
	return string(data), err
}

// ReadJSON reads the next message and unmarshals it into v.
func (c *WSConn) ReadJSON(ctx context.Context, v any) error {
	data, err := c.Read(ctx)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("decode JSON message: %w", err)
	}
	return nil
}

// WriteText sends a text message.
func (c *WSConn) WriteText(ctx context.Context, text string) error {
	return c.write(ctx, websocket.MessageText, []byte(text))
}

// WriteBinary sends a binary message.
func (c *WSConn) WriteBinary(ctx context.Context, data []byte) error {
	return c.write(ctx, websocket.MessageBinary, data)
}

// WriteJSON marshals v and sends it as a text message.
func (c *WSConn) WriteJSON(ctx context.Context, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode JSON message: %w", err)
	}
	return c.write(ctx, websocket.MessageText, data)
}

func (c *WSConn) write(ctx context.Context, typ websocket.MessageType, data []byte) error {
	if err := c.conn.Write(ctx, typ, data); err != nil {
		return err
	}
	c.rec.Count(MetricWSMsgsSent, c.labels, 1)
	return nil
}

// Close closes the connection normally and records how long it was open.
// Calling it more than once is harmless; only the first call records.
//
// An error from a connection the server already closed is not interesting to
// a load test and is not returned.
func (c *WSConn) Close() error {
	var err error
	c.closed.Do(func() {
		c.rec.Trend(MetricWSSessionDuration, c.labels, msOf(time.Since(c.opened)))
		err = c.conn.Close(websocket.StatusNormalClosure, "")
		var closeErr websocket.CloseError
		if errors.As(err, &closeErr) || errors.Is(err, net.ErrClosed) {
			err = nil
		}
	})
	return err
}

// Raw returns the underlying github.com/coder/websocket connection, for what
// this wrapper does not cover: pings, a different read limit, streaming
// readers. Messages exchanged through it are not counted.
func (c *WSConn) Raw() *websocket.Conn { return c.conn }
