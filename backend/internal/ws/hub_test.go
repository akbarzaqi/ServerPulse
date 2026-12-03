package ws_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/ws"
)

func newTestAuthService(t *testing.T, rdb *redis.Client) (*auth.Service, string) {
	t.Helper()
	svc := auth.NewService(platform.Config{
		JWTSecret: "test-jwt-secret-key-32-bytes-long",
		DemoMode:  true,
	}, nil, rdb, nil)
	pair, _, err := svc.DemoLogin(context.Background())
	if err != nil {
		t.Fatalf("DemoLogin: %v", err)
	}
	return svc, pair.AccessToken
}

func TestWSHubBroadcastsToAuthenticatedClients(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	authSvc, accessToken := newTestAuthService(t, rdb)

	hub := ws.NewHub(rdb, ws.WithTokenVerifier(authSvc.ParseAccessToken))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer func() { _ = hub.Close() }()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	// 1. Unauthenticated connection must be rejected with 401.
	_, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil {
		t.Fatal("expected unauthenticated dial to fail, got nil error")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("expected 401 Unauthorized, got %d (err=%v)", status, err)
	}

	// 2. Client A connects via ?token=<jwt> query parameter.
	connA, _, err := websocket.Dial(ctx, wsURL+"?token="+accessToken, nil)
	if err != nil {
		t.Fatalf("dial with query token: %v", err)
	}
	defer func() { _ = connA.CloseNow() }()

	// 3. Client B connects via Authorization: Bearer <jwt> header.
	connB, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + accessToken},
		},
	})
	if err != nil {
		t.Fatalf("dial with bearer header: %v", err)
	}
	defer func() { _ = connB.CloseNow() }()

	// Wait briefly until both clients are registered.
	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.ClientCount(); got != 2 {
		t.Fatalf("expected 2 connected clients, got %d", got)
	}

	serverID := uuid.New().String()
	event := ws.Event{
		Type:     "metric.update",
		ServerID: serverID,
		Payload: map[string]any{
			"cpu": 42.5,
			"ram": 61.2,
		},
	}

	if err := hub.Publish(ctx, event); err != nil {
		t.Fatalf("hub.Publish: %v", err)
	}

	for name, conn := range map[string]*websocket.Conn{"query-token": connA, "bearer-header": connB} {
		readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
		msgType, data, err := conn.Read(readCtx)
		readCancel()
		if err != nil {
			t.Fatalf("client %s read: %v", name, err)
		}
		if msgType != websocket.MessageText {
			t.Fatalf("client %s: expected text message, got %v", name, msgType)
		}

		var got struct {
			Type      string             `json:"type"`
			ServerID  string             `json:"server_id"`
			Timestamp time.Time          `json:"timestamp"`
			Payload   map[string]float64 `json:"payload"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("client %s unmarshal: %v", name, err)
		}
		if got.Type != "metric.update" {
			t.Fatalf("client %s: expected type metric.update, got %q", name, got.Type)
		}
		if got.ServerID != serverID {
			t.Fatalf("client %s: expected server_id %s, got %s", name, serverID, got.ServerID)
		}
		if got.Timestamp.IsZero() {
			t.Fatalf("client %s: expected non-zero timestamp", name)
		}
		if got.Payload["cpu"] != 42.5 || got.Payload["ram"] != 61.2 {
			t.Fatalf("client %s: unexpected payload %+v", name, got.Payload)
		}
	}
}

func TestWSHubFailsClosedWithoutVerifier(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	// Hub configured without a TokenVerifier must fail closed on unauthenticated requests.
	hub := ws.NewHub(rdb)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer func() { _ = hub.Close() }()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	_, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil {
		t.Fatal("expected unauthenticated dial without verifier to fail")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("expected 401 Unauthorized, got %d (err=%v)", status, err)
	}
}

func TestWSHubDropsSlowClientWithoutBlocking(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	authSvc, accessToken := newTestAuthService(t, rdb)

	hub := ws.NewHub(
		rdb,
		ws.WithTokenVerifier(authSvc.ParseAccessToken),
		ws.WithClientBuffer(2),
		ws.WithWriteTimeout(2*time.Second),
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer func() { _ = hub.Close() }()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?token=" + accessToken

	// Connect a slow client that never reads from the socket.
	slowConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial slow client: %v", err)
	}
	defer func() { _ = slowConn.CloseNow() }()

	// Connect a fast client that continuously reads messages.
	fastConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial fast client: %v", err)
	}
	defer func() { _ = fastConn.CloseNow() }()
	fastConn.SetReadLimit(1 << 20)

	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.ClientCount(); got != 2 {
		t.Fatalf("expected 2 connected clients, got %d", got)
	}

	fastGotSentinel := make(chan struct{}, 1)
	fastReadErr := make(chan error, 1)
	go func() {
		for {
			_, data, err := fastConn.Read(ctx)
			if err != nil {
				fastReadErr <- err
				return
			}
			if strings.Contains(string(data), "sentinel.final") {
				select {
				case fastGotSentinel <- struct{}{}:
				default:
				}
				return
			}
		}
	}()

	// Burst large payloads so slowConn stalls on TCP backpressure and overflows its 2-slot send channel.
	blob := strings.Repeat("x", 64*1024)
	for i := 0; i < 64 && hub.ClientCount() > 1; i++ {
		if err := hub.Publish(ctx, ws.Event{
			Type:    "metric.update",
			Payload: map[string]any{"seq": i, "blob": blob},
		}); err != nil {
			t.Fatalf("Publish burst %d: %v", i, err)
		}
	}

	// Wait for the slow client to be evicted.
	evictDeadline := time.Now().Add(3 * time.Second)
	for hub.ClientCount() > 1 && time.Now().Before(evictDeadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.ClientCount(); got != 1 {
		t.Fatalf("expected slow client to be evicted (ClientCount=1), got %d", got)
	}

	// Publish a sentinel event and verify fastConn still receives it unblocked.
	if err := hub.Publish(ctx, ws.Event{
		Type:    "sentinel.final",
		Payload: map[string]any{"ok": true},
	}); err != nil {
		t.Fatalf("Publish sentinel: %v", err)
	}

	select {
	case <-fastGotSentinel:
		// Success: fast client received sentinel after slow client was evicted.
	case err := <-fastReadErr:
		t.Fatalf("fast client read failed: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fast client to receive sentinel event")
	}
}

func TestWSHubOriginPatternsAndDirectPublish(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	authSvc, accessToken := newTestAuthService(t, rdb)

	hub := ws.NewHub(
		nil, // direct local broadcast without Redis
		ws.WithTokenVerifier(authSvc.ParseAccessToken),
		ws.WithOriginPatterns([]string{"https://app.serverpulse.io"}),
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start(nil rdb): %v", err)
	}
	defer func() {
		_ = hub.Close()
		_ = hub.Close() // idempotent
	}()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?token=" + accessToken

	// Disallowed Origin header must be rejected (403).
	_, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil.example.com"}},
	})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got resp=%+v err=%v", resp, err)
	}

	// Allowed Origin header must succeed and receive direct Publish event.
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://app.serverpulse.io"}},
	})
	if err != nil {
		t.Fatalf("expected allowed origin to connect, got %v", err)
	}
	defer func() { _ = conn.CloseNow() }()

	if err := hub.Publish(ctx, ws.Event{Type: "server.status", ServerID: "srv-1", Payload: map[string]any{"status": "online"}}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	defer readCancel()
	if _, data, err := conn.Read(readCtx); err != nil || !strings.Contains(string(data), "server.status") {
		t.Fatalf("expected server.status event, got data=%q err=%v", string(data), err)
	}
}

func TestWSHubRejectsRevokedUserToken(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	authSvc := auth.NewService(platform.Config{
		JWTSecret: "test-jwt-secret-key-32-bytes-long",
		DemoMode:  true,
	}, nil, rdb, nil)
	pair, user, err := authSvc.DemoLogin(context.Background())
	if err != nil {
		t.Fatalf("DemoLogin: %v", err)
	}

	hub := ws.NewHub(rdb, ws.WithContextTokenVerifier(authSvc.VerifyAccessToken))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer func() { _ = hub.Close() }()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?token=" + pair.AccessToken

	// Token works before user revocation.
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial before revocation: %v", err)
	}
	_ = conn.CloseNow()

	// Invalidate the user's prior access JWTs (as done on logout, deactivation, or role demotion).
	if err := authSvc.InvalidateUser(ctx, user.ID); err != nil {
		t.Fatalf("InvalidateUser: %v", err)
	}

	_, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil {
		t.Fatal("expected dial with invalidated token to fail")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("expected 401 Unauthorized after revocation, got %d (err=%v)", status, err)
	}
}
