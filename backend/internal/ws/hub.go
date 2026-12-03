package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/auth"
)

const (
	// BroadcastChannel is the Redis pub/sub channel used to fan out WebSocket events.
	BroadcastChannel = "ws:broadcast"

	defaultClientBuffer = 64
	defaultWriteTimeout = 5 * time.Second
)

// Event is the typed JSON envelope broadcast to connected frontend WebSocket clients.
type Event struct {
	Type      string    `json:"type"`
	ServerID  string    `json:"server_id,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload"`
}

// Publisher broadcasts events to WebSocket subscribers.
type Publisher interface {
	Publish(ctx context.Context, event Event) error
}

// TokenVerifier parses and validates an access JWT.
type TokenVerifier func(token string) (auth.Claims, error)

// ContextTokenVerifier parses and validates an access JWT with request context.
type ContextTokenVerifier func(ctx context.Context, token string) (auth.Claims, error)

// Option configures a Hub instance.
type Option func(*Hub)

// WithTokenVerifier configures JWT validation for WebSocket upgrade requests.
func WithTokenVerifier(fn TokenVerifier) Option {
	return func(h *Hub) {
		h.verifier = fn
	}
}

// WithContextTokenVerifier configures context-aware JWT validation for WebSocket upgrade requests.
func WithContextTokenVerifier(fn ContextTokenVerifier) Option {
	return func(h *Hub) {
		h.ctxVerifier = fn
	}
}

// WithClientBuffer sets the per-client bounded outbound message queue size.
func WithClientBuffer(size int) Option {
	return func(h *Hub) {
		if size > 0 {
			h.clientBuffer = size
		}
	}
}

// WithWriteTimeout sets the per-message WebSocket write deadline.
func WithWriteTimeout(d time.Duration) Option {
	return func(h *Hub) {
		if d > 0 {
			h.writeTimeout = d
		}
	}
}

// WithOriginPatterns restricts WebSocket upgrade origins when non-empty.
func WithOriginPatterns(patterns []string) Option {
	return func(h *Hub) {
		h.originPatterns = append([]string(nil), patterns...)
		h.originPatternsSet = true
	}
}

type client struct {
	send   chan []byte
	closed bool
}

// Hub manages frontend WebSocket connections and fans out events via Redis pub/sub.
type Hub struct {
	rdb               *redis.Client
	channel           string
	verifier          TokenVerifier
	ctxVerifier       ContextTokenVerifier
	clientBuffer      int
	writeTimeout      time.Duration
	originPatterns    []string
	originPatternsSet bool

	mu      sync.RWMutex
	clients map[*client]struct{}
	closed  bool
	done    chan struct{}
	cancel  context.CancelFunc
	pubsub  *redis.PubSub
	wg      sync.WaitGroup
}

// NewHub creates a WebSocket Hub backed by Redis pub/sub.
func NewHub(rdb *redis.Client, opts ...Option) *Hub {
	h := &Hub{
		rdb:          rdb,
		channel:      BroadcastChannel,
		clientBuffer: defaultClientBuffer,
		writeTimeout: defaultWriteTimeout,
		clients:      make(map[*client]struct{}),
		done:         make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// Start subscribes to the Redis broadcast channel and begins fanning out messages.
func (h *Hub) Start(ctx context.Context) error {
	if h.rdb == nil {
		return nil
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("ws hub: already closed")
	}
	if h.pubsub != nil {
		h.mu.Unlock()
		return nil
	}
	subCtx, cancel := context.WithCancel(ctx)
	pubsub := h.rdb.Subscribe(subCtx, h.channel)
	h.cancel = cancel
	h.pubsub = pubsub
	h.mu.Unlock()

	if _, err := pubsub.Receive(subCtx); err != nil {
		cancel()
		_ = pubsub.Close()
		h.mu.Lock()
		h.cancel = nil
		h.pubsub = nil
		h.mu.Unlock()
		return fmt.Errorf("ws hub: subscribe %s: %w", h.channel, err)
	}

	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer func() { _ = pubsub.Close() }()
		ch := pubsub.Channel()
		for {
			select {
			case <-subCtx.Done():
				return
			case <-h.done:
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				h.broadcast([]byte(msg.Payload))
			}
		}
	}()

	return nil
}

// Close shuts down the Redis subscription and disconnects all active WebSocket clients.
func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	close(h.done)
	cancel := h.cancel
	pubsub := h.pubsub
	for c := range h.clients {
		delete(h.clients, c)
		if !c.closed {
			c.closed = true
			close(c.send)
		}
	}
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if pubsub != nil {
		_ = pubsub.Close()
	}
	h.wg.Wait()
	return nil
}

// Publish serializes event and publishes it to Redis pub/sub (or directly to local clients if no Redis client is set).
func (h *Hub) Publish(ctx context.Context, event Event) error {
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("ws hub: marshal event: %w", err)
	}
	if h.rdb != nil {
		if err := h.rdb.Publish(ctx, h.channel, data).Err(); err != nil {
			return fmt.Errorf("ws hub: redis publish: %w", err)
		}
		return nil
	}
	h.broadcast(data)
	return nil
}

// ClientCount returns the number of currently connected WebSocket clients.
func (h *Hub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// ServeWS authenticates and upgrades an HTTP request to a WebSocket stream (WS /api/v1/ws).
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.ClaimsFromContext(r.Context()); !ok {
		if h.ctxVerifier == nil && h.verifier == nil {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		token := extractToken(r)
		if token == "" {
			writeJSONError(w, http.StatusUnauthorized, "missing authentication token")
			return
		}
		var (
			claims auth.Claims
			err    error
		)
		if h.ctxVerifier != nil {
			claims, err = h.ctxVerifier(r.Context(), token)
		} else {
			claims, err = h.verifier(token)
		}
		if err != nil {
			msg := "invalid or expired token"
			if errors.Is(err, auth.ErrTokenRevoked) {
				msg = "token has been revoked"
			}
			writeJSONError(w, http.StatusUnauthorized, msg)
			return
		}
		r = r.WithContext(auth.WithClaims(r.Context(), claims))
	}

	acceptOpts := &websocket.AcceptOptions{
		OriginPatterns: h.originPatterns,
	}
	if !h.originPatternsSet && len(h.originPatterns) == 0 {
		acceptOpts.InsecureSkipVerify = true
	}

	conn, err := websocket.Accept(w, r, acceptOpts)
	if err != nil {
		slog.DebugContext(r.Context(), "ws upgrade failed", "error", err)
		return
	}
	defer func() { _ = conn.CloseNow() }()

	c := &client{
		send: make(chan []byte, h.clientBuffer),
	}
	if !h.register(c) {
		_ = conn.Close(websocket.StatusGoingAway, "hub shutting down")
		return
	}
	defer h.unregister(c)

	readCtx, cancelRead := context.WithCancel(r.Context())
	defer cancelRead()

	// Drain control frames and detect client disconnect.
	go func() {
		defer cancelRead()
		for {
			if _, _, err := conn.Read(readCtx); err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-readCtx.Done():
			return
		case <-h.done:
			_ = conn.Close(websocket.StatusGoingAway, "hub shutting down")
			return
		case msg, ok := <-c.send:
			if !ok {
				select {
				case <-h.done:
					_ = conn.Close(websocket.StatusGoingAway, "hub shutting down")
				default:
					_ = conn.Close(websocket.StatusPolicyViolation, "slow consumer")
				}
				return
			}
			writeCtx, cancelWrite := context.WithTimeout(readCtx, h.writeTimeout)
			err := conn.Write(writeCtx, websocket.MessageText, msg)
			cancelWrite()
			if err != nil {
				return
			}
		}
	}
}

func (h *Hub) register(c *client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.clients[c] = struct{}{}
	return true
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.clients, c)
	if !c.closed {
		c.closed = true
		close(c.send)
	}
}

func (h *Hub) broadcast(msg []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	for c := range h.clients {
		select {
		case c.send <- msg:
		default:
			// Non-blocking eviction of slow clients.
			delete(h.clients, c)
			if !c.closed {
				c.closed = true
				close(c.send)
			}
		}
	}
}

func extractToken(r *http.Request) string {
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authHeader, "Bearer ") {
		if tok := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer ")); tok != "" {
			return tok
		}
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
