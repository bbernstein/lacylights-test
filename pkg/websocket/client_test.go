package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitLimit bounds every wait in these tests, so a hang shows up as a clear
// failure instead of a stalled test binary.
const waitLimit = 5 * time.Second

// fakeServer is an in-process graphql-transport-ws server on 127.0.0.1.
// Each accepted server-side connection is pushed onto conns; the test then
// plays the server's part of the protocol by hand.
type fakeServer struct {
	srv   *httptest.Server
	conns chan *websocket.Conn

	mu  sync.Mutex
	all []*websocket.Conn
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	fs := &fakeServer{conns: make(chan *websocket.Conn, 64)}
	upgrader := websocket.Upgrader{Subprotocols: []string{"graphql-transport-ws"}}
	fs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		fs.mu.Lock()
		fs.all = append(fs.all, conn)
		fs.mu.Unlock()
		// Buffered, so the HTTP handler never blocks.
		fs.conns <- conn
	}))
	t.Cleanup(func() {
		fs.mu.Lock()
		for _, conn := range fs.all {
			_ = conn.Close()
		}
		fs.mu.Unlock()
		fs.srv.Close()
	})
	return fs
}

// URL returns the server's HTTP URL; NewClient turns it into ws://.
func (fs *fakeServer) URL() string {
	return fs.srv.URL + "/graphql"
}

// accept waits for the next client connection.
func (fs *fakeServer) accept(t *testing.T) *websocket.Conn {
	t.Helper()
	conn, err := fs.acceptErr()
	require.NoError(t, err)
	return conn
}

func (fs *fakeServer) acceptErr() (*websocket.Conn, error) {
	select {
	case conn := <-fs.conns:
		return conn, nil
	case <-time.After(waitLimit):
		return nil, fmt.Errorf("no client connected within %s", waitLimit)
	}
}

// serve runs fn against the next accepted connection in a goroutine and
// returns a channel that receives fn's result. fn must not call t.FailNow,
// so it reports problems by returning an error.
func (fs *fakeServer) serve(fn func(conn *websocket.Conn) error) <-chan error {
	result := make(chan error, 1)
	go func() {
		conn, err := fs.acceptErr()
		if err != nil {
			result <- err
			return
		}
		result <- fn(conn)
	}()
	return result
}

// waitServe waits for a serve goroutine to finish and fails on its error.
func waitServe(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		require.NoError(t, err, "fake server")
	case <-time.After(waitLimit):
		t.Fatalf("fake server did not finish within %s", waitLimit)
	}
}

func readMsgErr(conn *websocket.Conn) (Message, error) {
	var msg Message
	if err := conn.SetReadDeadline(time.Now().Add(waitLimit)); err != nil {
		return msg, err
	}
	_, data, err := conn.ReadMessage()
	if err != nil {
		return msg, err
	}
	err = json.Unmarshal(data, &msg)
	return msg, err
}

func writeMsgErr(conn *websocket.Conn, msg Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(waitLimit)); err != nil {
		return err
	}
	return conn.WriteMessage(websocket.TextMessage, data)
}

// readMsg reads one protocol message on the server side (test goroutine only).
func readMsg(t *testing.T, conn *websocket.Conn) Message {
	t.Helper()
	msg, err := readMsgErr(conn)
	require.NoError(t, err)
	return msg
}

// writeMsg writes one protocol message on the server side (test goroutine only).
func writeMsg(t *testing.T, conn *websocket.Conn, msg Message) {
	t.Helper()
	require.NoError(t, writeMsgErr(conn, msg))
}

// startConnect runs Connect in a goroutine and returns its result channel.
func startConnect(c *Client, ctx context.Context) <-chan error {
	result := make(chan error, 1)
	go func() { result <- c.Connect(ctx) }()
	return result
}

// waitConnect waits up to d for a Connect started by startConnect. The Close
// cleanup is registered only after Connect has returned nil: if Connect were
// stuck holding a lock, a cleanup that calls Close would block too and hide
// this failure behind a test-binary timeout.
func waitConnect(t *testing.T, c *Client, result <-chan error, d time.Duration) error {
	t.Helper()
	select {
	case err := <-result:
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
		}
		return err
	case <-time.After(d):
		t.Fatalf("Connect did not return within %s (deadlock?)", d)
		return nil
	}
}

// connectWithin runs Connect in a goroutine and fails the test if it has not
// returned after d (see waitConnect).
func connectWithin(t *testing.T, c *Client, ctx context.Context, d time.Duration) error {
	t.Helper()
	return waitConnect(t, c, startConnect(c, ctx), d)
}

// handshake connects a new client to srv and completes the
// connection_init / connection_ack exchange, playing the server in the test
// goroutine. It returns the client and the server side of the connection.
func handshake(t *testing.T, srv *fakeServer) (*Client, *websocket.Conn) {
	t.Helper()
	c := NewClient(srv.URL())
	result := startConnect(c, context.Background())
	conn := srv.accept(t)
	initMsg := readMsg(t, conn)
	require.Equal(t, ConnectionInit, initMsg.Type)
	writeMsg(t, conn, Message{Type: ConnectionAck})
	require.NoError(t, waitConnect(t, c, result, waitLimit))
	return c, conn
}

func TestNewClient_Endpoint(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		env      string
		want     string
	}{
		{name: "http becomes ws", endpoint: "http://h/graphql", want: "ws://h/graphql"},
		{name: "https becomes wss", endpoint: "https://h/graphql", want: "wss://h/graphql"},
		{name: "empty uses GRAPHQL_ENDPOINT", endpoint: "", env: "http://e:1/graphql", want: "ws://e:1/graphql"},
		{name: "empty with empty env uses default", endpoint: "", env: "", want: "ws://localhost:4001/graphql"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GRAPHQL_ENDPOINT", tt.env)
			c := NewClient(tt.endpoint)
			assert.Equal(t, tt.want, c.endpoint)
		})
	}
}

// TestConnect_HandshakeCompletes is the regression test for the old deadlock:
// Connect held the client mutex while sending connection_init, and the send
// locked the same mutex again.
func TestConnect_HandshakeCompletes(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	var initMsg Message
	var subprotocol string
	result := srv.serve(func(conn *websocket.Conn) error {
		subprotocol = conn.Subprotocol()
		msg, err := readMsgErr(conn)
		if err != nil {
			return err
		}
		initMsg = msg
		return writeMsgErr(conn, Message{Type: ConnectionAck})
	})

	require.NoError(t, connectWithin(t, c, context.Background(), waitLimit))
	waitServe(t, result)

	assert.Equal(t, "connection_init", initMsg.Type)
	assert.Empty(t, initMsg.Payload, "connection_init should have no payload without WithInitPayload")
	assert.Equal(t, "graphql-transport-ws", subprotocol)
}

func TestConnect_SendsInitPayload(t *testing.T) {
	srv := newFakeServer(t)
	want := map[string]interface{}{
		"Authorization":        "Bearer test-token",
		"X-Device-Fingerprint": "fp-1",
	}
	c := NewClient(srv.URL(), WithInitPayload(want))

	var initMsg Message
	result := srv.serve(func(conn *websocket.Conn) error {
		msg, err := readMsgErr(conn)
		if err != nil {
			return err
		}
		initMsg = msg
		return writeMsgErr(conn, Message{Type: ConnectionAck})
	})

	require.NoError(t, connectWithin(t, c, context.Background(), waitLimit))
	waitServe(t, result)

	require.Equal(t, ConnectionInit, initMsg.Type)
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal(initMsg.Payload, &got), "init payload: %s", initMsg.Payload)
	assert.Equal(t, want, got)
}

func TestConnect_AnswersPingBeforeAck(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	var reply Message
	result := srv.serve(func(conn *websocket.Conn) error {
		if _, err := readMsgErr(conn); err != nil {
			return err
		}
		if err := writeMsgErr(conn, Message{Type: "ping", Payload: json.RawMessage(`{"n":1}`)}); err != nil {
			return err
		}
		msg, err := readMsgErr(conn)
		if err != nil {
			return err
		}
		reply = msg
		return writeMsgErr(conn, Message{Type: ConnectionAck})
	})

	require.NoError(t, connectWithin(t, c, context.Background(), waitLimit))
	waitServe(t, result)

	assert.Equal(t, "pong", reply.Type)
	assert.JSONEq(t, `{"n":1}`, string(reply.Payload))
}

func TestConnect_ServerRejectsWithCloseCode(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	result := srv.serve(func(conn *websocket.Conn) error {
		if _, err := readMsgErr(conn); err != nil {
			return err
		}
		if err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(4403, "Forbidden")); err != nil {
			return err
		}
		// Read until the client's close reply arrives (or the read fails),
		// so closing the TCP connection cannot turn into a reset that hides
		// the close frame from the client.
		if err := conn.SetReadDeadline(time.Now().Add(waitLimit)); err != nil {
			return err
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				break
			}
		}
		return conn.Close()
	})

	err := connectWithin(t, c, context.Background(), waitLimit)
	require.Error(t, err)
	var ce *websocket.CloseError
	require.True(t, errors.As(err, &ce), "want a *websocket.CloseError in the chain, got %v", err)
	assert.Equal(t, 4403, ce.Code)
	waitServe(t, result)

	// A failed Connect leaves the client "never connected".
	assert.NoError(t, c.Close())
}

func TestConnect_UnexpectedFirstMessage(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	result := srv.serve(func(conn *websocket.Conn) error {
		if _, err := readMsgErr(conn); err != nil {
			return err
		}
		return writeMsgErr(conn, Message{ID: "x", Type: Next})
	})

	err := connectWithin(t, c, context.Background(), waitLimit)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected connection_ack, got next")
	waitServe(t, result)
}

func TestConnect_ReturnsWhenContextEndsBeforeAck(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	result := srv.serve(func(conn *websocket.Conn) error {
		if _, err := readMsgErr(conn); err != nil {
			return err
		}
		// Never ack. Wait until the client gives up and closes (the read
		// fails), or until the deadline set by readMsgErr.
		_, _ = readMsgErr(conn)
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	err := connectWithin(t, c, ctx, waitLimit)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.DeadlineExceeded), "want context.DeadlineExceeded in the chain, got %v", err)
	waitServe(t, result)
}

func TestConnect_Twice(t *testing.T) {
	srv := newFakeServer(t)
	c, _ := handshake(t, srv)

	err := connectWithin(t, c, context.Background(), waitLimit)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "already connected"), "got %v", err)
}
