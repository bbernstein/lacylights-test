package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
		{name: "only the scheme changes", endpoint: "https://h/graphql?next=http://x", want: "wss://h/graphql?next=http://x"},
		{name: "http inside an http URL is kept", endpoint: "http://h/graphql?next=https://x", want: "ws://h/graphql?next=https://x"},
		{name: "upper-case HTTP becomes ws", endpoint: "HTTP://H/graphql", want: "ws://H/graphql"},
		{name: "mixed-case Https becomes wss", endpoint: "Https://h/graphql", want: "wss://h/graphql"},
		{name: "ws stays ws", endpoint: "ws://h/graphql", want: "ws://h/graphql"},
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

// recvMsg waits for the next message on a subscription channel. It fails if
// the channel closes first or nothing arrives within waitLimit.
func recvMsg(t *testing.T, ch <-chan *Message) *Message {
	t.Helper()
	select {
	case msg, ok := <-ch:
		require.True(t, ok, "subscription channel closed while waiting for a message")
		return msg
	case <-time.After(waitLimit):
		t.Fatalf("no subscription message within %s", waitLimit)
		return nil
	}
}

// waitClosed drains a subscription channel until it closes, and fails if it
// is still open after waitLimit.
func waitClosed(t *testing.T, ch <-chan *Message) {
	t.Helper()
	timeout := time.After(waitLimit)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatalf("subscription channel not closed within %s", waitLimit)
		}
	}
}

// assertOpenAndEmpty checks, without waiting, that ch is open and has no
// message queued.
func assertOpenAndEmpty(t *testing.T, ch <-chan *Message) {
	t.Helper()
	select {
	case msg, ok := <-ch:
		if !ok {
			t.Fatalf("subscription channel was closed, want open")
		}
		t.Fatalf("unexpected message on subscription channel: %+v", msg)
	default:
	}
}

// subscribe starts a subscription on c and reads the matching subscribe
// message on the server side.
func subscribe(t *testing.T, c *Client, conn *websocket.Conn) (<-chan *Message, string) {
	t.Helper()
	ch, id, err := c.Subscribe(context.Background(), "subscription { s }", nil)
	require.NoError(t, err)
	msg := readMsg(t, conn)
	require.Equal(t, Subscribe, msg.Type)
	require.Equal(t, id, msg.ID)
	return ch, id
}

// assertReaderAlive sends a ping from the server and expects a pong back,
// which proves the client's reader goroutine is still running.
func assertReaderAlive(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	writeMsg(t, conn, Message{Type: Ping})
	reply := readMsg(t, conn)
	assert.Equal(t, Pong, reply.Type, "want pong after ping (reader alive)")
}

func TestSubscribe_RoutesByID(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)

	vars := map[string]interface{}{"projectId": "p1"}
	ch1, id1, err := c.Subscribe(context.Background(), "subscription { a }", vars)
	require.NoError(t, err)
	ch2, id2, err := c.Subscribe(context.Background(), "subscription { b }", vars)
	require.NoError(t, err)

	sub1 := readMsg(t, conn)
	sub2 := readMsg(t, conn)
	require.Equal(t, Subscribe, sub1.Type)
	require.Equal(t, Subscribe, sub2.Type)
	require.NotEmpty(t, sub1.ID)
	require.NotEmpty(t, sub2.ID)
	require.NotEqual(t, sub1.ID, sub2.ID)
	assert.Equal(t, id1, sub1.ID)
	assert.Equal(t, id2, sub2.ID)

	var p1 SubscriptionPayload
	require.NoError(t, json.Unmarshal(sub1.Payload, &p1))
	assert.Equal(t, "subscription { a }", p1.Query)
	assert.Equal(t, vars, p1.Variables)

	writeMsg(t, conn, Message{ID: id2, Type: Next, Payload: json.RawMessage(`{"data":{"to":2}}`)})
	writeMsg(t, conn, Message{ID: id1, Type: Next, Payload: json.RawMessage(`{"data":{"to":1}}`)})
	writeMsg(t, conn, Message{ID: id1, Type: Complete})

	m := recvMsg(t, ch1)
	assert.Equal(t, Next, m.Type)
	assert.JSONEq(t, `{"data":{"to":1}}`, string(m.Payload))
	m = recvMsg(t, ch1)
	assert.Equal(t, Complete, m.Type)
	waitClosed(t, ch1)

	m = recvMsg(t, ch2)
	assert.Equal(t, Next, m.Type)
	assert.JSONEq(t, `{"data":{"to":2}}`, string(m.Payload))
	assertOpenAndEmpty(t, ch2)
}

func TestSubscribe_ErrorEndsSubscription(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	ch, id := subscribe(t, c, conn)

	writeMsg(t, conn, Message{ID: id, Type: Error, Payload: json.RawMessage(`[{"message":"boom"}]`)})

	// The error alone ends the subscription: the channel closes before any
	// complete is sent.
	m := recvMsg(t, ch)
	assert.Equal(t, Error, m.Type)
	assert.Contains(t, string(m.Payload), "boom")
	waitClosed(t, ch)

	// gqlgen sometimes sends complete right after error for the same id.
	// The client must ignore it (no second close, no panic).
	writeMsg(t, conn, Message{ID: id, Type: Complete})
	assertReaderAlive(t, conn)
}

func TestCollectMessages_ReturnsPayloadsAndErrors(t *testing.T) {
	type collected struct {
		msgs []json.RawMessage
		err  error
	}
	collect := func(c *Client) <-chan collected {
		out := make(chan collected, 1)
		go func() {
			msgs, err := c.CollectMessages(context.Background(), "subscription { s }", nil, 4*time.Second)
			out <- collected{msgs, err}
		}()
		return out
	}
	waitCollected := func(t *testing.T, out <-chan collected) collected {
		t.Helper()
		select {
		case r := <-out:
			return r
		case <-time.After(waitLimit):
			t.Fatalf("CollectMessages did not return within %s", waitLimit)
			return collected{}
		}
	}

	t.Run("next_then_complete", func(t *testing.T) {
		srv := newFakeServer(t)
		c, conn := handshake(t, srv)
		out := collect(c)
		sub := readMsg(t, conn)
		require.Equal(t, Subscribe, sub.Type)
		writeMsg(t, conn, Message{ID: sub.ID, Type: Next, Payload: json.RawMessage(`{"data":{"n":1}}`)})
		writeMsg(t, conn, Message{ID: sub.ID, Type: Next, Payload: json.RawMessage(`{"data":{"n":2}}`)})
		writeMsg(t, conn, Message{ID: sub.ID, Type: Complete})

		r := waitCollected(t, out)
		require.NoError(t, r.err)
		require.Len(t, r.msgs, 2)
		assert.JSONEq(t, `{"data":{"n":1}}`, string(r.msgs[0]))
		assert.JSONEq(t, `{"data":{"n":2}}`, string(r.msgs[1]))
	})

	t.Run("error", func(t *testing.T) {
		srv := newFakeServer(t)
		c, conn := handshake(t, srv)
		out := collect(c)
		sub := readMsg(t, conn)
		require.Equal(t, Subscribe, sub.Type)
		writeMsg(t, conn, Message{ID: sub.ID, Type: Error, Payload: json.RawMessage(`[{"message":"boom"}]`)})

		r := waitCollected(t, out)
		require.Error(t, r.err)
		assert.Contains(t, r.err.Error(), "subscription error")
		assert.Contains(t, r.err.Error(), "boom")
	})
}

func TestPing_RepliesWithPong(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	ch, id := subscribe(t, c, conn)

	writeMsg(t, conn, Message{Type: Ping, Payload: json.RawMessage(`{"n":7}`)})
	reply := readMsg(t, conn)
	assert.Equal(t, Pong, reply.Type)
	assert.JSONEq(t, `{"n":7}`, string(reply.Payload))

	// pong and ka from the server are ignored; later messages still arrive.
	writeMsg(t, conn, Message{Type: Pong})
	writeMsg(t, conn, Message{Type: ConnectionKeepAlive})
	writeMsg(t, conn, Message{ID: id, Type: Next, Payload: json.RawMessage(`{"data":{"n":1}}`)})
	m := recvMsg(t, ch)
	assert.Equal(t, Next, m.Type)
	assertOpenAndEmpty(t, ch)
}

func TestUnsubscribe_SendsCompleteAndClosesChannel(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	ch, id := subscribe(t, c, conn)

	require.NoError(t, c.Unsubscribe(id))
	msg := readMsg(t, conn)
	assert.Equal(t, Complete, msg.Type)
	assert.Equal(t, id, msg.ID)
	waitClosed(t, ch)

	// A late message for the finished id is ignored.
	writeMsg(t, conn, Message{ID: id, Type: Next, Payload: json.RawMessage(`{"data":{}}`)})
	assertReaderAlive(t, conn)
}

// TestUnsubscribe_EndedSubscriptionSendsNothing checks that Unsubscribe on a
// subscription the server already ended, or on an id that is not active,
// returns nil and writes nothing.
func TestUnsubscribe_EndedSubscriptionSendsNothing(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	ch, id := subscribe(t, c, conn)

	writeMsg(t, conn, Message{ID: id, Type: Complete})
	waitClosed(t, ch)

	require.NoError(t, c.Unsubscribe(id), "already ended by the server")
	require.NoError(t, c.Unsubscribe(id), "a second call")
	require.NoError(t, c.Unsubscribe("unknown"), "an unknown id")
	// The next message the server reads is the pong, not a complete.
	assertReaderAlive(t, conn)
}

// TestCollectMessages_CompleteSendsNoExtraComplete checks that when the
// server ends the subscription, CollectMessages does not send a complete
// back for it.
func TestCollectMessages_CompleteSendsNoExtraComplete(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)

	out := make(chan error, 1)
	go func() {
		_, err := c.CollectMessages(context.Background(), "subscription { s }", nil, time.Minute)
		out <- err
	}()

	sub := readMsg(t, conn)
	require.Equal(t, Subscribe, sub.Type)
	writeMsg(t, conn, Message{ID: sub.ID, Type: Complete})
	select {
	case err := <-out:
		require.NoError(t, err)
	case <-time.After(waitLimit):
		t.Fatalf("CollectMessages did not return within %s", waitLimit)
	}
	// The next message the server reads is the pong, not a complete.
	assertReaderAlive(t, conn)
}

func TestClose_IsIdempotent(t *testing.T) {
	t.Run("never_connected", func(t *testing.T) {
		assert.NoError(t, NewClient("http://127.0.0.1:1/graphql").Close())
	})

	t.Run("connected", func(t *testing.T) {
		srv := newFakeServer(t)
		c, conn := handshake(t, srv)
		ch, _ := subscribe(t, c, conn)

		require.NoError(t, c.Close())
		require.NoError(t, c.Close())
		waitClosed(t, ch)

		// The server sees a normal close.
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(waitLimit)))
		_, _, err := conn.ReadMessage()
		require.Error(t, err)
		assert.True(t, websocket.IsCloseError(err, websocket.CloseNormalClosure), "want close 1000, got %v", err)

		_, _, err = c.Subscribe(context.Background(), "subscription { s }", nil)
		assert.True(t, errors.Is(err, ErrClosed), "Subscribe after Close: want ErrClosed, got %v", err)
		err = c.Unsubscribe("sub_1")
		assert.True(t, errors.Is(err, ErrClosed), "Unsubscribe after Close: want ErrClosed, got %v", err)
		err = connectWithin(t, c, context.Background(), waitLimit)
		assert.True(t, errors.Is(err, ErrClosed), "Connect after Close: want ErrClosed, got %v", err)
	})
}

func TestConnectionDrop_ClosesAllChannels(t *testing.T) {
	tests := []struct {
		name string
		drop func(t *testing.T, conn *websocket.Conn)
	}{
		{name: "server_closes", drop: func(t *testing.T, conn *websocket.Conn) {
			require.NoError(t, conn.Close())
		}},
		{name: "invalid_json", drop: func(t *testing.T, conn *websocket.Conn) {
			require.NoError(t, conn.SetWriteDeadline(time.Now().Add(waitLimit)))
			require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("not json")))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newFakeServer(t)
			c, conn := handshake(t, srv)
			ch1, _ := subscribe(t, c, conn)
			ch2, _ := subscribe(t, c, conn)

			tt.drop(t, conn)

			waitClosed(t, ch1)
			waitClosed(t, ch2)
		})
	}
}

func TestSubscribe_AfterDropReturnsErrClosed(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	ch, _ := subscribe(t, c, conn)

	require.NoError(t, conn.Close())
	waitClosed(t, ch)

	_, _, err := c.Subscribe(context.Background(), "subscription { s }", nil)
	assert.True(t, errors.Is(err, ErrClosed), "want ErrClosed, got %v", err)
}

func TestClose_ConcurrentWithServerDrop(t *testing.T) {
	srv := newFakeServer(t)
	for i := 0; i < 50; i++ {
		c, conn := handshake(t, srv)
		ch, _ := subscribe(t, c, conn)

		var wg sync.WaitGroup
		var closeErr error
		wg.Add(2)
		go func() { defer wg.Done(); _ = conn.Close() }()
		go func() { defer wg.Done(); closeErr = c.Close() }()

		finished := make(chan struct{})
		go func() { wg.Wait(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(waitLimit):
			t.Fatalf("iteration %d: Close and server drop did not finish within %s", i, waitLimit)
		}

		require.NoError(t, closeErr, "iteration %d", i)
		waitClosed(t, ch)
	}
}

func TestReader_FullBufferDoesNotBlockPong(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	_, id := subscribe(t, c, conn) // never read

	for i := 0; i < 150; i++ {
		writeMsg(t, conn, Message{ID: id, Type: Next, Payload: json.RawMessage(fmt.Sprintf(`{"data":{"n":%d}}`, i))})
	}
	assertReaderAlive(t, conn)
}

func TestWithInitPayload_CopiesMap(t *testing.T) {
	srv := newFakeServer(t)
	payload := map[string]interface{}{"Authorization": "Bearer first"}
	c := NewClient(srv.URL(), WithInitPayload(payload))
	// Changing the caller's map after NewClient must not change what is sent.
	payload["Authorization"] = "Bearer changed"
	payload["extra"] = "added"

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

	var got map[string]interface{}
	require.NoError(t, json.Unmarshal(initMsg.Payload, &got), "init payload: %s", initMsg.Payload)
	assert.Equal(t, map[string]interface{}{"Authorization": "Bearer first"}, got)
}

func TestClose_StopsHandshakeInProgress(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	gotInit := make(chan struct{})
	result := srv.serve(func(conn *websocket.Conn) error {
		if _, err := readMsgErr(conn); err != nil {
			return err
		}
		close(gotInit)
		// Never ack. Wait until the client closes the socket (the read
		// fails), or until the deadline set by readMsgErr.
		_, _ = readMsgErr(conn)
		return nil
	})

	// A long deadline: Connect must not wait for it once Close has run.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	connectResult := startConnect(c, ctx)

	select {
	case <-gotInit:
	case <-time.After(waitLimit):
		t.Fatalf("server did not get connection_init within %s", waitLimit)
	}

	require.NoError(t, c.Close())
	err := waitConnect(t, c, connectResult, waitLimit)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrClosed), "want ErrClosed in the chain, got %v", err)
	waitServe(t, result)
}

func TestSubscribe_ContextAlreadyEnded(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch, id, err := c.Subscribe(ctx, "subscription { s }", nil)
	assert.True(t, errors.Is(err, context.Canceled), "want context.Canceled, got %v", err)
	assert.Nil(t, ch)
	assert.Empty(t, id)

	// Nothing was sent: the next message the server reads is the pong, not
	// a subscribe.
	assertReaderAlive(t, conn)
}

func TestSubscribe_FullBufferKeepsTerminalMessage(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)
	ch, id := subscribe(t, c, conn) // not read until the end

	// Fill the buffer (100) with next messages, then end the subscription
	// with an error while the buffer is still full.
	for i := 0; i < 100; i++ {
		writeMsg(t, conn, Message{ID: id, Type: Next, Payload: json.RawMessage(fmt.Sprintf(`{"data":{"n":%d}}`, i))})
	}
	writeMsg(t, conn, Message{ID: id, Type: Error, Payload: json.RawMessage(`[{"message":"boom"}]`)})
	// The reader handles messages in order, so the pong proves it has
	// already handled the error.
	assertReaderAlive(t, conn)

	var got []*Message
	timeout := time.After(waitLimit)
	for done := false; !done; {
		select {
		case msg, ok := <-ch:
			if !ok {
				done = true
				break
			}
			got = append(got, msg)
		case <-timeout:
			t.Fatalf("subscription channel not closed within %s", waitLimit)
		}
	}

	require.Len(t, got, 100, "the buffer holds 100 messages")
	last := got[len(got)-1]
	assert.Equal(t, Error, last.Type, "the error must be delivered, even with a full buffer")
	assert.JSONEq(t, `[{"message":"boom"}]`, string(last.Payload))
	// The oldest next (n=0) made room for the error.
	assert.JSONEq(t, `{"data":{"n":1}}`, string(got[0].Payload))
}

func TestWriteFailure_EndsConnection(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())
	// Short, so the write below times out quickly. Set before Connect, so no
	// other goroutine reads it yet.
	c.writeTimeout = 200 * time.Millisecond

	result := startConnect(c, context.Background())
	conn := srv.accept(t)
	require.Equal(t, ConnectionInit, readMsg(t, conn).Type)
	writeMsg(t, conn, Message{Type: ConnectionAck})
	require.NoError(t, waitConnect(t, c, result, waitLimit))

	ch, _ := subscribe(t, c, conn)

	// The server stays connected but stops reading. A subscribe far larger
	// than the socket buffers then cannot be written before the write
	// deadline, so the write fails while reads still work.
	big := strings.Repeat("x", 32<<20)
	_, _, err := c.Subscribe(context.Background(), "subscription { "+big+" }", nil)
	require.Error(t, err, "the oversized subscribe should time out")

	// The failed write must end the connection: every subscription channel
	// closes, and the client reports ErrClosed from then on.
	waitClosed(t, ch)
	_, _, err = c.Subscribe(context.Background(), "subscription { s }", nil)
	assert.True(t, errors.Is(err, ErrClosed), "want ErrClosed, got %v", err)
}

func TestCollectMessages_ConnectionDropReturnsErrClosed(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)

	type collected struct {
		msgs []json.RawMessage
		err  error
	}
	out := make(chan collected, 1)
	go func() {
		msgs, err := c.CollectMessages(context.Background(), "subscription { s }", nil, 4*time.Second)
		out <- collected{msgs, err}
	}()

	sub := readMsg(t, conn)
	require.Equal(t, Subscribe, sub.Type)
	writeMsg(t, conn, Message{ID: sub.ID, Type: Next, Payload: json.RawMessage(`{"data":{"n":1}}`)})
	// The server drops the connection before complete.
	require.NoError(t, conn.Close())

	select {
	case r := <-out:
		assert.True(t, errors.Is(r.err, ErrClosed), "want ErrClosed, got %v", r.err)
		require.Len(t, r.msgs, 1, "the messages that arrived before the drop are returned")
		assert.JSONEq(t, `{"data":{"n":1}}`, string(r.msgs[0]))
	case <-time.After(waitLimit):
		t.Fatalf("CollectMessages did not return within %s", waitLimit)
	}
}

func TestHandshakeError_NamesStep(t *testing.T) {
	stepErr := errors.New("write: use of closed network connection")

	t.Run("context_ended", func(t *testing.T) {
		c := NewClient("http://h/graphql")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := c.handshakeError(ctx, "sending connection_init", stepErr)
		assert.True(t, errors.Is(err, context.Canceled), "want context.Canceled, got %v", err)
		assert.Equal(t, "sending connection_init: context canceled", err.Error())
	})

	t.Run("closed", func(t *testing.T) {
		c := NewClient("http://h/graphql")
		require.NoError(t, c.Close())
		err := c.handshakeError(context.Background(), "sending connection_init", stepErr)
		assert.True(t, errors.Is(err, ErrClosed), "want ErrClosed, got %v", err)
		assert.True(t, strings.HasPrefix(err.Error(), "sending connection_init: "), "got %v", err)
	})

	t.Run("step_error", func(t *testing.T) {
		c := NewClient("http://h/graphql")
		err := c.handshakeError(context.Background(), "sending connection_init", stepErr)
		assert.Equal(t, stepErr, err, "without ctx or Close, the step's own error is returned")
	})
}

// passedDeadlineCtx has a deadline in the past but has not ended yet: the
// moment between a socket timing out at ctx's deadline and ctx's own timer
// firing.
type passedDeadlineCtx struct{ context.Context }

func (passedDeadlineCtx) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

func TestHandshakeError_DeadlinePassedBeforeContextEnds(t *testing.T) {
	c := NewClient("http://h/graphql")
	ctx := passedDeadlineCtx{context.Background()}
	require.NoError(t, ctx.Err(), "the test context must not have ended yet")

	err := c.handshakeError(ctx, "dialing", errors.New("read tcp: i/o timeout"))
	assert.True(t, errors.Is(err, context.DeadlineExceeded), "want DeadlineExceeded, got %v", err)
	assert.Equal(t, "dialing: context deadline exceeded", err.Error())

	// A deadline still in the future keeps the step's own error.
	future, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	stepErr := errors.New("read tcp: i/o timeout")
	assert.Equal(t, stepErr, c.handshakeError(future, "dialing", stepErr))
}

// TestConnect_RetryAfterFailure checks the documented rule that a failed
// Connect leaves the client unconnected, so Connect can be tried again.
func TestConnect_RetryAfterFailure(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())

	// First attempt: the server never acks, and ctx ends.
	first := srv.serve(func(conn *websocket.Conn) error {
		if _, err := readMsgErr(conn); err != nil {
			return err
		}
		_, _ = readMsgErr(conn) // returns when the client closes the socket
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := connectWithin(t, c, ctx, waitLimit)
	require.Error(t, err)
	require.True(t, errors.Is(err, context.DeadlineExceeded), "first attempt: want DeadlineExceeded, got %v", err)
	waitServe(t, first)

	// Second attempt on the same client succeeds.
	second := srv.serve(func(conn *websocket.Conn) error {
		msg, err := readMsgErr(conn)
		if err != nil {
			return err
		}
		if msg.Type != ConnectionInit {
			return fmt.Errorf("want connection_init, got %s", msg.Type)
		}
		return writeMsgErr(conn, Message{Type: ConnectionAck})
	})
	require.NoError(t, connectWithin(t, c, context.Background(), waitLimit), "Connect after a failed Connect")
	waitServe(t, second)
}

func TestSubscribe_NotConnected(t *testing.T) {
	t.Run("before_connect", func(t *testing.T) {
		c := NewClient("http://h/graphql")
		ch, id, err := c.Subscribe(context.Background(), "subscription { s }", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not connected")
		assert.False(t, errors.Is(err, ErrClosed), "a client that never connected is not closed")
		assert.Nil(t, ch)
		assert.Empty(t, id)
	})

	t.Run("during_handshake", func(t *testing.T) {
		srv := newFakeServer(t)
		c := NewClient(srv.URL())
		result := startConnect(c, context.Background())
		conn := srv.accept(t)
		require.Equal(t, ConnectionInit, readMsg(t, conn).Type)

		// The socket is open but there is no ack yet, so Subscribe must
		// refuse and send nothing.
		ch, id, err := c.Subscribe(context.Background(), "subscription { s }", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not connected")
		assert.Nil(t, ch)
		assert.Empty(t, id)

		writeMsg(t, conn, Message{Type: ConnectionAck})
		require.NoError(t, waitConnect(t, c, result, waitLimit))
		// The next message the server reads is the pong, not a subscribe.
		assertReaderAlive(t, conn)
	})
}

// TestConnect_SecondConnectWhileRunning checks that a Connect started while
// another is still in its handshake fails at once with "in progress", and
// does not open a second socket.
func TestConnect_SecondConnectWhileRunning(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())
	result := startConnect(c, context.Background())
	conn := srv.accept(t)
	require.Equal(t, ConnectionInit, readMsg(t, conn).Type)

	// The first Connect is waiting for the ack.
	err := connectWithin(t, c, context.Background(), waitLimit)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connect already in progress")
	assert.False(t, errors.Is(err, ErrClosed), "the client is not closed")
	select {
	case <-srv.conns:
		t.Fatal("the second Connect opened a socket")
	default:
	}

	writeMsg(t, conn, Message{Type: ConnectionAck})
	require.NoError(t, waitConnect(t, c, result, waitLimit), "the first Connect still succeeds")
}

// TestUnsubscribe_DuringHandshake checks that Unsubscribe before the ack
// refuses and writes nothing to the handshake's socket.
func TestUnsubscribe_DuringHandshake(t *testing.T) {
	srv := newFakeServer(t)
	c := NewClient(srv.URL())
	result := startConnect(c, context.Background())
	conn := srv.accept(t)
	require.Equal(t, ConnectionInit, readMsg(t, conn).Type)

	err := c.Unsubscribe("sub_1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not connected")
	assert.False(t, errors.Is(err, ErrClosed), "the client is not closed")

	writeMsg(t, conn, Message{Type: ConnectionAck})
	require.NoError(t, waitConnect(t, c, result, waitLimit))
	// The next message the server reads is the pong, not a complete.
	assertReaderAlive(t, conn)
}

// TestCollectMessages_UnsubscribeReturnsNil checks that when another
// goroutine calls Unsubscribe, CollectMessages returns nil (not ErrClosed),
// because the connection is still up.
func TestCollectMessages_UnsubscribeReturnsNil(t *testing.T) {
	srv := newFakeServer(t)
	c, conn := handshake(t, srv)

	type collected struct {
		msgs []json.RawMessage
		err  error
	}
	out := make(chan collected, 1)
	go func() {
		// Far longer than waitLimit, so only the Unsubscribe can end it in time.
		msgs, err := c.CollectMessages(context.Background(), "subscription { s }", nil, time.Minute)
		out <- collected{msgs, err}
	}()

	sub := readMsg(t, conn)
	require.Equal(t, Subscribe, sub.Type)
	writeMsg(t, conn, Message{ID: sub.ID, Type: Next, Payload: json.RawMessage(`{"data":{"n":1}}`)})
	// Wait until the next has been routed, so it is queued before Unsubscribe.
	assertReaderAlive(t, conn)
	require.NoError(t, c.Unsubscribe(sub.ID))
	msg := readMsg(t, conn)
	assert.Equal(t, Complete, msg.Type)
	assert.Equal(t, sub.ID, msg.ID)

	select {
	case r := <-out:
		assert.NoError(t, r.err, "Unsubscribe is not a dropped connection")
		require.Len(t, r.msgs, 1)
		assert.JSONEq(t, `{"data":{"n":1}}`, string(r.msgs[0]))
	case <-time.After(waitLimit):
		t.Fatalf("CollectMessages did not return within %s", waitLimit)
	}
}

// TestConnect_DeadlineStepsReportCause checks that a failure while setting or
// clearing the handshake read deadline still reports the real cause. When
// Close runs (or ctx ends) just before one of these steps, the socket is
// already closed, so the deadline call fails. Connect must then return an
// error that wraps ErrClosed (or ctx.Err()), as its doc promises, and not a
// bare "use of closed network connection".
func TestConnect_DeadlineStepsReportCause(t *testing.T) {
	cases := []struct {
		name   string
		step   string
		cancel bool // end ctx (and close the socket, as the AfterFunc would) instead of Close
		want   error
	}{
		{name: "close_before_set", step: "setting read deadline", want: ErrClosed},
		{name: "cancel_before_set", step: "setting read deadline", cancel: true, want: context.Canceled},
		{name: "close_before_clear", step: "clearing read deadline", want: ErrClosed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t)
			c := NewClient(srv.URL())

			result := srv.serve(func(conn *websocket.Conn) error {
				if _, err := readMsgErr(conn); err != nil {
					return err
				}
				if err := writeMsgErr(conn, Message{Type: ConnectionAck}); err != nil {
					return err
				}
				// Wait until the client closes the socket.
				_, _ = readMsgErr(conn)
				return nil
			})

			// No deadline, so Connect sets its own read deadline.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			hookRan := false
			c.handshakeHook = func(step string) {
				if step != tc.step {
					return
				}
				hookRan = true
				if !tc.cancel {
					_ = c.Close()
					return
				}
				cancel()
				// The AfterFunc closes the socket in its own goroutine. Close
				// it here too, so the deadline call fails every time.
				c.mu.Lock()
				conn := c.conn
				c.mu.Unlock()
				_ = conn.Close()
			}

			err := connectWithin(t, c, ctx, waitLimit)
			require.Error(t, err)
			assert.True(t, hookRan, "the hook for %q did not run", tc.step)
			assert.True(t, errors.Is(err, tc.want), "want %v in the chain, got %v", tc.want, err)
			assert.True(t, strings.HasPrefix(err.Error(), tc.step+": "), "error should name the step, got %v", err)
			waitServe(t, result)
		})
	}
}

// silentListener accepts TCP connections but never answers the HTTP
// upgrade, so the client's dial hangs until something ends it. Each
// accepted connection is pushed onto the returned channel.
func silentListener(t *testing.T) (string, <-chan net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	accepted := make(chan net.Conn, 4)
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			accepted <- conn
		}
	}()
	return "ws://" + ln.Addr().String() + "/graphql", accepted
}

// TestConnect_DialFailureReportsCause checks that a dial that fails because
// ctx ended or Close ran reports that cause, and that any other dial failure
// keeps its own error.
func TestConnect_DialFailureReportsCause(t *testing.T) {
	t.Run("deadline", func(t *testing.T) {
		endpoint, _ := silentListener(t)
		c := NewClient(endpoint)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		err := connectWithin(t, c, ctx, waitLimit)
		require.Error(t, err)
		assert.True(t, errors.Is(err, context.DeadlineExceeded), "want DeadlineExceeded in the chain, got %v", err)
		assert.True(t, strings.HasPrefix(err.Error(), "dialing: "), "error should name the step, got %v", err)
	})

	t.Run("close", func(t *testing.T) {
		endpoint, accepted := silentListener(t)
		c := NewClient(endpoint)
		ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
		defer cancel()

		result := startConnect(c, ctx)
		var serverConn net.Conn
		select {
		case serverConn = <-accepted:
		case <-time.After(waitLimit):
			t.Fatal("client did not dial within 5s")
		}
		require.NoError(t, c.Close())
		// Now make the dial fail on its own (not through ctx).
		_ = serverConn.Close()

		err := waitConnect(t, c, result, waitLimit)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrClosed), "want ErrClosed in the chain, got %v", err)
	})

	t.Run("other_failure", func(t *testing.T) {
		endpoint, accepted := silentListener(t)
		c := NewClient(endpoint)
		ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
		defer cancel()

		result := startConnect(c, ctx)
		select {
		case serverConn := <-accepted:
			_ = serverConn.Close()
		case <-time.After(waitLimit):
			t.Fatal("client did not dial within 5s")
		}

		err := waitConnect(t, c, result, waitLimit)
		require.Error(t, err)
		assert.False(t, errors.Is(err, ErrClosed), "got ErrClosed for a plain dial failure: %v", err)
		assert.True(t, strings.HasPrefix(err.Error(), "failed to connect: "), "want the dial's own error, got %v", err)
	})
}
