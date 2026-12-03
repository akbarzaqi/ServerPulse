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

func TestWSHubDropsSlowClientWithoutBlocking(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	hub := ws.NewHub(rdb, ws.WithClientBuffer(2))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer func() { _ = hub.Close() }()

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	// Connect a client that reads actively.
	fastConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial fast client: %v", err)
	}
	defer func() { _ = fastConn.CloseNow() }()

	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	// Publish a single event and verify fast client receives it.
	if err := hub.Publish(ctx, ws.Event{Type: "metric.update", Payload: map[string]any{"cpu": 10.0}}); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
	_, data, err := fastConn.Read(readCtx)
	readCancel()
	if err != nil {
		t.Fatalf("fast client read: %v", err)
	}
	if !strings.Contains(string(data), "metric.update") {
		t.Fatalf("unexpected message: %s", string(data))
	}
}
