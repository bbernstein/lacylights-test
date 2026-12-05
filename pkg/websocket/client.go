// Package websocket provides a WebSocket client for GraphQL subscription
// testing. The client speaks the graphql-transport-ws protocol. It runs one
// reader goroutine per connection and is safe for concurrent Subscribe,
// Unsubscribe and Close callers.
package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// graphql-transport-ws protocol message types
	ConnectionInit      = "connection_init"
	ConnectionAck       = "connection_ack"
	Subscribe           = "subscribe"
	Next                = "next"
	Error               = "error"
	Complete            = "complete"
	Ping                = "ping"
	Pong                = "pong"
	ConnectionKeepAlive = "ka" // legacy graphql-ws keep-alive; ignored
)

const (
	// handshakeTimeout bounds the HTTP upgrade, and the wait for
	// connection_ack when the caller's context has no deadline.
	handshakeTimeout = 10 * time.Second
	// defaultWriteTimeout bounds each write to the socket.
	defaultWriteTimeout = 10 * time.Second
)

// ErrClosed is returned when the client has been closed, or its connection
// has ended.
var ErrClosed = errors.New("websocket: connection closed")

// Client is a WebSocket client for GraphQL subscriptions.
type Client struct {
	endpoint     string
	initPayload  map[string]interface{}
	writeTimeout time.Duration // bounds each write; tests shorten it

	// mu guards the connection state and the handler map. It is never held
	// while writing to the socket or while waiting.
	mu         sync.Mutex
	conn       *websocket.Conn
	connecting bool          // a Connect call is running
	connected  bool          // handshake done; stays true after a drop, so check closed first
	closed     bool          // set by Close, or by the reader when it exits
	done       chan struct{} // closed when the reader goroutine exits
	msgID      int
	handlers   map[string]chan *Message

	// writeMu serializes writes to the socket (gorilla allows one writer).
	writeMu sync.Mutex

	closeOnce sync.Once

	// handshakeHook, if set, runs just before the named handshake step.
	// Tests use it to run Close at an exact point. It is nil in normal use.
	handshakeHook func(step string)
}

// cutPrefixFold is strings.CutPrefix, but ignores letter case.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithInitPayload sets the JSON payload sent with connection_init. Servers
// read connection parameters from it. With auth on, lacylights-go reads an
// "Authorization": "Bearer <token>" value from it (WebsocketInitFunc in its
// internal/middleware/auth.go).
// The map's keys and values are sent unchanged. The map is copied (top level
// only), so changing it after NewClient does not change what Connect sends.
// Without this option (or with a nil map), connection_init has no payload.
func WithInitPayload(payload map[string]interface{}) ClientOption {
	return func(c *Client) {
		c.initPayload = maps.Clone(payload)
	}
}

// Message represents a graphql-transport-ws protocol message.
type Message struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// SubscriptionPayload represents the payload for a subscription.
type SubscriptionPayload struct {
	Query         string                 `json:"query"`
	Variables     map[string]interface{} `json:"variables,omitempty"`
	OperationName string                 `json:"operationName,omitempty"`
}

// NewClient creates a new WebSocket client for GraphQL subscriptions.
// An empty endpoint falls back to GRAPHQL_ENDPOINT, then to
// http://localhost:4001/graphql. A leading http:// or https:// (in any
// letter case) becomes ws:// or wss://; the rest of the URL is not changed.
func NewClient(endpoint string, opts ...ClientOption) *Client {
	if endpoint == "" {
		endpoint = os.Getenv("GRAPHQL_ENDPOINT")
	}
	if endpoint == "" {
		endpoint = "http://localhost:4001/graphql"
	}

	// Convert the HTTP scheme to the WebSocket scheme. Only the prefix is
	// rewritten, so an http:// inside the path or query stays as it is.
	// Schemes are case-insensitive (HTTP:// works with net/http too).
	wsEndpoint := endpoint
	if rest, ok := cutPrefixFold(endpoint, "https://"); ok {
		wsEndpoint = "wss://" + rest
	} else if rest, ok := cutPrefixFold(endpoint, "http://"); ok {
		wsEndpoint = "ws://" + rest
	}

	c := &Client{
		endpoint:     wsEndpoint,
		writeTimeout: defaultWriteTimeout,
		handlers:     make(map[string]chan *Message),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Connect opens the WebSocket connection and performs the graphql-transport-ws
// handshake: it sends connection_init and waits for connection_ack.
//
// Connect returns when the ack arrives, when ctx ends (the error wraps
// ctx.Err()), or when the server closes the connection (the error wraps the
// *websocket.CloseError, so its close code can be inspected). While the
// HTTP upgrade is in progress, gorilla stops only at ctx's deadline or the
// 10s handshake timeout, not when ctx is cancelled; the error still wraps
// ctx.Err() once the dial ends. A failed Connect
// leaves the client unconnected, so Connect may be tried again. Connect on a
// connected client returns an "already connected" error, and Connect while
// another Connect is still running returns a "connect already in progress"
// error. Connect after Close, or during a handshake that Close stopped,
// returns ErrClosed.
//
// A Client connects once: after its connection ends (Close, or a dropped
// connection) Connect returns ErrClosed. Use NewClient to connect again.
func (c *Client) Connect(ctx context.Context) error {
	if err := c.beginConnect(); err != nil {
		return err
	}
	defer c.endConnect()

	u, err := url.Parse(c.endpoint)
	if err != nil {
		return fmt.Errorf("invalid endpoint URL: %w", err)
	}

	var initPayload json.RawMessage
	if c.initPayload != nil {
		initPayload, err = json.Marshal(c.initPayload)
		if err != nil {
			return fmt.Errorf("failed to marshal connection_init payload: %w", err)
		}
	}

	dialer := websocket.Dialer{
		HandshakeTimeout: handshakeTimeout,
		Subprotocols:     []string{"graphql-transport-ws"},
	}

	conn, _, err := dialer.DialContext(ctx, u.String(), nil)
	if err != nil {
		// If ctx ended or Close ran while dialing, that is the real cause.
		return c.handshakeError(ctx, "dialing", fmt.Errorf("failed to connect: %w", err))
	}

	// Close may have run while dialing. (No other Connect can be running:
	// beginConnect refuses a second one.)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = conn.Close()
		return ErrClosed
	}
	c.conn = conn
	c.mu.Unlock()

	// fail undoes the connection, so a later Connect can try again.
	fail := func(err error) error {
		_ = conn.Close()
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.mu.Unlock()
		return err
	}

	// When ctx ends, close the socket so a blocked read or write returns.
	// Close (not SetReadDeadline) is used because gorilla allows Close from
	// any goroutine, while SetReadDeadline must not run alongside a read.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := c.sendMessage(&Message{Type: ConnectionInit, Payload: initPayload}); err != nil {
		return fail(c.handshakeError(ctx, "sending connection_init", fmt.Errorf("failed to send connection_init: %w", err)))
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		// Same goroutine as the read below, so this is allowed.
		c.beforeStep("setting read deadline")
		if err := conn.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
			return fail(c.handshakeError(ctx, "setting read deadline", fmt.Errorf("failed to set read deadline: %w", err)))
		}
	}

	if err := c.waitForAck(conn); err != nil {
		return fail(c.handshakeError(ctx, "waiting for connection_ack", err))
	}

	// If the AfterFunc already started, the socket is (or soon will be)
	// closed, so the connection is unusable even though the ack arrived.
	if !stop() {
		return fail(fmt.Errorf("waiting for connection_ack: %w", ctx.Err()))
	}

	c.beforeStep("clearing read deadline")
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		return fail(c.handshakeError(ctx, "clearing read deadline", fmt.Errorf("failed to clear read deadline: %w", err)))
	}

	// One critical section, so Close never sees connected with a nil done.
	c.mu.Lock()
	if c.closed {
		// Close ran during the handshake.
		c.mu.Unlock()
		return fail(ErrClosed)
	}
	done := make(chan struct{})
	c.done = done
	c.connected = true
	c.connecting = false // same critical section, so no caller sees both
	c.mu.Unlock()

	go func() {
		defer close(done)
		c.handleMessages(conn)
	}()

	return nil
}

// handshakeError reports why a handshake step failed. If ctx has ended, or
// Close ran (both close the socket), that is the real cause, so the error
// names the step and wraps ctx.Err() or ErrClosed. Otherwise it returns the
// step's own error unchanged.
func (c *Client) handshakeError(ctx context.Context, step string, err error) error {
	ctxErr := ctx.Err()
	if ctxErr == nil {
		// The dial sets the socket deadline to ctx's deadline, so the socket
		// can time out just before ctx's own timer marks ctx as ended.
		if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
			ctxErr = context.DeadlineExceeded
		}
	}
	if ctxErr != nil {
		return fmt.Errorf("%s: %w", step, ctxErr)
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return fmt.Errorf("%s: %w", step, ErrClosed)
	}
	return err
}

// beforeStep runs the test hook, if one is set, before a handshake step.
func (c *Client) beforeStep(step string) {
	if c.handshakeHook != nil {
		c.handshakeHook(step)
	}
}

// beginConnect reports whether Connect may start and, if so, marks a
// Connect as running. Only one Connect runs at a time. A Connect that
// starts must call endConnect when it returns.
func (c *Client) beginConnect() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if c.connecting {
		return errors.New("websocket: connect already in progress")
	}
	if c.conn != nil {
		return errors.New("websocket: already connected")
	}
	c.connecting = true
	return nil
}

// endConnect marks the running Connect as finished.
func (c *Client) endConnect() {
	c.mu.Lock()
	c.connecting = false
	c.mu.Unlock()
}

// waitForAck reads messages until connection_ack arrives. It answers ping
// with pong and skips ka and pong. Any other message type is an error.
func (c *Client) waitForAck(conn *websocket.Conn) error {
	for {
		msg, err := readMessage(conn)
		if err != nil {
			return fmt.Errorf("waiting for connection_ack: %w", err)
		}
		switch msg.Type {
		case ConnectionAck:
			return nil
		case Ping:
			if err := c.sendMessage(&Message{Type: Pong, Payload: msg.Payload}); err != nil {
				return fmt.Errorf("failed to send pong: %w", err)
			}
		case Pong, ConnectionKeepAlive:
			// ignore
		default:
			return fmt.Errorf("expected connection_ack, got %s", msg.Type)
		}
	}
}

// Close closes the WebSocket connection and waits for the reader goroutine
// to exit, so every subscription channel is closed when Close returns. It
// sends a normal close frame first (best effort). Close may be called more
// than once, and at the same time as a connection drop; it always returns
// nil. After Close, Connect, Subscribe and Unsubscribe return ErrClosed.
// Close during a handshake closes the handshake's socket, so that Connect
// returns ErrClosed right away instead of waiting for the ack. A dial that is
// still in progress is not interrupted: Connect returns ErrClosed once the
// dial finishes (bounded by ctx and the 10s handshake timeout).
func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	connected, conn, done := c.connected, c.conn, c.done
	c.mu.Unlock()

	if !connected {
		// Not connected yet. If a handshake is in progress, close its socket
		// (gorilla allows Close from any goroutine) so the blocked read in
		// Connect returns now. Connect then sees closed and returns ErrClosed.
		if conn != nil {
			_ = conn.Close()
		}
		return nil
	}

	c.closeOnce.Do(func() {
		// WriteControl may run alongside other writes, so writeMu is not
		// taken. If a write is stuck, WriteControl still waits for gorilla's
		// own write lock, but only until its 1s deadline; then the socket is
		// closed anyway (no close frame is sent in that case).
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
			time.Now().Add(time.Second))
		_ = conn.Close()
	})

	// No lock is held while waiting. A second Close (or one after a drop)
	// also waits here, so it too returns only after the reader has exited.
	<-done
	return nil
}

// Subscribe starts a subscription and returns a channel for receiving
// messages, and the subscription id. The channel gets next, error and
// complete messages for this id, and is closed after error or complete,
// after Unsubscribe, and when the connection ends. If the consumer falls
// behind and the channel's buffer (100) is full, a new next message is
// dropped. An error or complete message is never dropped: the oldest queued
// message is dropped to make room for it.
// Subscribe before Connect returns a "not connected" error; after Close or a
// dropped connection it returns ErrClosed. If ctx has already ended,
// Subscribe returns ctx.Err() and sends nothing. ctx is checked only at the
// start; the send itself is bounded by the client's write timeout.
func (c *Client) Subscribe(ctx context.Context, query string, variables map[string]interface{}) (<-chan *Message, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}

	payloadBytes, err := json.Marshal(SubscriptionPayload{
		Query:     query,
		Variables: variables,
	})
	if err != nil {
		return nil, "", fmt.Errorf("failed to marshal payload: %w", err)
	}

	ch := make(chan *Message, 100)

	// Check the state and register the handler in one critical section, so
	// the reader cannot exit in between and leave this channel open forever.
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, "", ErrClosed
	}
	if !c.connected {
		c.mu.Unlock()
		return nil, "", errors.New("websocket: not connected")
	}
	c.msgID++
	id := fmt.Sprintf("sub_%d", c.msgID)
	c.handlers[id] = ch
	c.mu.Unlock()

	if err := c.sendMessage(&Message{ID: id, Type: Subscribe, Payload: payloadBytes}); err != nil {
		// The reader may already have closed the channel (connection ended).
		c.mu.Lock()
		if c.handlers[id] == ch {
			delete(c.handlers, id)
			close(ch)
		}
		c.mu.Unlock()
		return nil, "", fmt.Errorf("failed to send subscribe: %w", err)
	}

	return ch, id, nil
}

// Unsubscribe stops a subscription: it closes the subscription's channel
// and sends complete to the server. After Close or a dropped connection it
// returns ErrClosed. Before Connect has finished it returns a "not
// connected" error and sends nothing. If the subscription has already ended
// (the server sent complete or error, or Unsubscribe already ran) or the id
// is unknown, it returns nil and sends nothing.
func (c *Client) Unsubscribe(id string) error {
	msg := Message{
		ID:   id,
		Type: Complete,
	}

	c.mu.Lock()
	ch, active := c.handlers[id]
	if active {
		close(ch)
		delete(c.handlers, id)
	}
	closed, connected := c.closed, c.connected
	c.mu.Unlock()

	if closed {
		return ErrClosed
	}
	if !connected {
		// During a handshake only the handshake may write to the socket.
		return errors.New("websocket: not connected")
	}
	if !active {
		// The server has already ended it, or it was never ours: the server
		// needs no complete for it.
		return nil
	}
	return c.sendMessage(&msg)
}

// CollectMessages subscribes and collects the payloads of next messages
// until duration passes, ctx ends, or the subscription ends. It returns nil
// after duration or a complete message, an error for an error message,
// ctx.Err() when ctx ends, and ErrClosed when the connection ends first
// (the messages collected so far are returned too). If another goroutine
// calls Unsubscribe on this subscription, it returns nil, unless Close also
// runs before CollectMessages sees the closed channel: then it cannot tell
// the two apart and returns ErrClosed.
func (c *Client) CollectMessages(ctx context.Context, query string, variables map[string]interface{}, duration time.Duration) ([]json.RawMessage, error) {
	ch, id, err := c.Subscribe(ctx, query, variables)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Unsubscribe(id) }()

	var messages []json.RawMessage
	timer := time.NewTimer(duration)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return messages, ctx.Err()
		case <-timer.C:
			return messages, nil
		case msg, ok := <-ch:
			if !ok {
				// Closed without error or complete: either the connection
				// ended or someone called Unsubscribe. The reader and Close
				// set closed before they close any channel, so closed tells
				// the two apart.
				c.mu.Lock()
				closed := c.closed
				c.mu.Unlock()
				if closed {
					return messages, ErrClosed
				}
				return messages, nil
			}
			switch msg.Type {
			case Next:
				messages = append(messages, msg.Payload)
			case Error:
				return messages, fmt.Errorf("subscription error: %s", string(msg.Payload))
			case Complete:
				return messages, nil
			}
		}
	}
}

// sendMessage writes one message. It checks the state under mu, releases
// mu, and holds only writeMu for the write itself. A failed write closes the
// socket: gorilla refuses every later write on that connection, but reads
// can go on, so without the close the reader could wait forever on a
// connection that can no longer send. Closing it makes the reader's next
// read fail, and the reader then ends the connection and closes every
// subscription channel.
func (c *Client) sendMessage(msg *Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}

	c.mu.Lock()
	conn, closed := c.conn, c.closed
	c.mu.Unlock()

	if closed {
		return ErrClosed
	}
	if conn == nil {
		return fmt.Errorf("not connected")
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	err = conn.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	if err == nil {
		err = conn.WriteMessage(websocket.TextMessage, data)
	}
	if err != nil {
		_ = conn.Close()
	}
	return err
}

func readMessage(conn *websocket.Conn) (*Message, error) {
	_, data, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}

	var msg Message
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, err
	}

	return &msg, nil
}

// handleMessages is the reader goroutine. It routes messages to
// subscription channels by id, answers ping with pong, and ignores pong, ka
// and unknown ids. It never blocks on a full channel. When the connection
// ends (a read error, or a frame that is not valid JSON) it marks the client
// closed, closes every subscription channel, closes the socket and returns.
func (c *Client) handleMessages(conn *websocket.Conn) {
	for {
		msg, err := readMessage(conn)
		if err != nil {
			c.mu.Lock()
			c.closed = true
			for id, ch := range c.handlers {
				close(ch)
				delete(c.handlers, id)
			}
			c.mu.Unlock()
			_ = conn.Close()
			return
		}

		switch msg.Type {
		case Ping:
			// mu is not held here, so the pong never holds up the state
			// checks in Subscribe or Close. The reader does wait for writeMu:
			// while another write is stuck, no message reaches any
			// subscription, for up to the write timeout. A write that times
			// out closes the socket, so the next read fails and cleans up.
			// The same happens if this pong fails.
			_ = c.sendMessage(&Message{Type: Pong, Payload: msg.Payload})
			continue
		case Pong, ConnectionKeepAlive:
			continue
		}

		c.mu.Lock()
		if ch, ok := c.handlers[msg.ID]; ok {
			// error and complete both end a subscription.
			terminal := msg.Type == Complete || msg.Type == Error
			select {
			case ch <- msg:
			default:
				// Channel full. A next is dropped rather than block the
				// reader. An error or complete must not be lost, so the
				// oldest queued message is dropped to make room. Only this
				// goroutine sends, and it holds mu, so after one receive
				// there is room; the inner selects never block anyway.
				if terminal {
					select {
					case <-ch:
					default:
					}
					select {
					case ch <- msg:
					default:
					}
				}
			}

			// Deleting the id means a complete that follows an error is
			// ignored.
			if terminal {
				close(ch)
				delete(c.handlers, msg.ID)
			}
		}
		c.mu.Unlock()
	}
}

// DMXOutputMessage represents a dmxOutputChanged subscription message.
type DMXOutputMessage struct {
	DMXOutputChanged struct {
		Universe int   `json:"universe"`
		Channels []int `json:"channels"`
	} `json:"dmxOutputChanged"`
}

// ParseDMXOutputMessage parses a dmxOutputChanged subscription payload.
func ParseDMXOutputMessage(payload json.RawMessage) (*DMXOutputMessage, error) {
	var wrapper struct {
		Data DMXOutputMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &wrapper); err != nil {
		return nil, err
	}
	return &wrapper.Data, nil
}
