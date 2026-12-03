package servers_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/servers"
)

type stubAuditLogger struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (l *stubAuditLogger) Record(_ context.Context, entry audit.Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
	return nil
}

func (l *stubAuditLogger) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

func TestEnrollmentTokenLifecycle(t *testing.T) {
	ctx := context.Background()
	store := servers.NewMemoryStore()
	auditLog := &stubAuditLogger{}
	svc := servers.NewService(store, auditLog)

	adminID := uuid.New()
	tokRes, err := svc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{
		ServerName: "prod-web-01",
		Tags:       []string{"prod", "web"},
		CreatedBy:  &adminID,
	})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken: %v", err)
	}
	if tokRes.Token == "" {
		t.Fatal("expected non-empty enrollment token")
	}
	if ttl := time.Until(tokRes.ExpiresAt); ttl < 14*time.Minute || ttl > 16*time.Minute {
		t.Fatalf("expected ~15m TTL, got %v", ttl)
	}

	caps := servers.Capabilities{
		AllowedServices:   []string{"nginx", "postgresql"},
		AllowedContainers: []string{"api", "worker"},
	}
	regRes, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{
		Token:        tokRes.Token,
		Hostname:     "prod-web-01.internal",
		IP:           "10.0.1.10",
		OS:           "Ubuntu 24.04",
		Version:      "1.0.0",
		Capabilities: caps,
	})
	if err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	if regRes.AgentID == uuid.Nil || regRes.ServerID == uuid.Nil {
		t.Fatalf("expected non-nil agent and server IDs, got agent=%v server=%v", regRes.AgentID, regRes.ServerID)
	}

	rawSecret, err := hex.DecodeString(regRes.AgentSecret)
	if err != nil || len(rawSecret) != 32 {
		t.Fatalf("expected 32-byte hex-encoded agent_secret, got len=%d err=%v", len(rawSecret), err)
	}

	gotServerID, err := svc.VerifyAgent(ctx, regRes.AgentID.String(), regRes.AgentSecret)
	if err != nil {
		t.Fatalf("VerifyAgent valid secret: %v", err)
	}
	if gotServerID != regRes.ServerID {
		t.Fatalf("VerifyAgent server_id = %v, want %v", gotServerID, regRes.ServerID)
	}

	if _, err := svc.VerifyAgent(ctx, regRes.AgentID.String(), "wrong-secret"); !errors.Is(err, servers.ErrInvalidAgentSecret) {
		t.Fatalf("VerifyAgent wrong secret err = %v, want ErrInvalidAgentSecret", err)
	}

	if _, err := svc.VerifyAgent(ctx, "not-a-uuid", regRes.AgentSecret); !errors.Is(err, servers.ErrInvalidAgentSecret) {
		t.Fatalf("VerifyAgent invalid uuid err = %v, want ErrInvalidAgentSecret", err)
	}

	srv, err := svc.GetServer(ctx, regRes.ServerID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if srv.Name != "prod-web-01" || srv.Status != servers.StatusOnline {
		t.Fatalf("unexpected server state: %+v", srv)
	}
	if srv.Capabilities == nil || len(srv.Capabilities.AllowedServices) != 2 || len(srv.Capabilities.AllowedContainers) != 2 {
		t.Fatalf("expected stored capabilities, got %+v", srv.Capabilities)
	}

	// Reusing the same token must fail.
	if _, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{Token: tokRes.Token}); !errors.Is(err, servers.ErrTokenInvalidOrUsed) {
		t.Fatalf("second RegisterAgent err = %v, want ErrTokenInvalidOrUsed", err)
	}

	if auditLog.count() < 2 {
		t.Fatalf("expected at least 2 audit entries, got %d", auditLog.count())
	}
}

func TestConcurrentEnrollmentRace(t *testing.T) {
	ctx := context.Background()
	store := servers.NewMemoryStore()
	svc := servers.NewService(store, &stubAuditLogger{})

	tokRes, err := svc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{
		ServerName: "race-node",
	})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, regErr := svc.RegisterAgent(ctx, servers.RegisterAgentInput{
				Token:    tokRes.Token,
				Hostname: "race-node.internal",
				IP:       "10.0.1.99",
			})
			errs <- regErr
		}()
	}

	close(start)
	wg.Wait()
	close(errs)

	var succeeded, failedInvalid int
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, servers.ErrTokenInvalidOrUsed):
			failedInvalid++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}

	if succeeded != 1 || failedInvalid != 1 {
		t.Fatalf("concurrent race result: succeeded=%d failedInvalid=%d, want 1 and 1", succeeded, failedInvalid)
	}
}

func TestExpiredTokenRejected(t *testing.T) {
	ctx := context.Background()
	store := servers.NewMemoryStore()
	svc := servers.NewService(store, &stubAuditLogger{})

	rawToken := "expired-raw-token-value"
	_, err := store.CreateEnrollmentToken(ctx, servers.EnrollmentToken{
		TokenHash:  servers.HashSecret(rawToken),
		ServerName: "expired-node",
		Tags:       []string{"staging"},
		ExpiresAt:  time.Now().UTC().Add(-1 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken: %v", err)
	}

	if _, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{
		Token:    rawToken,
		Hostname: "expired-node.internal",
	}); !errors.Is(err, servers.ErrTokenInvalidOrUsed) {
		t.Fatalf("expected ErrTokenInvalidOrUsed for expired token, got %v", err)
	}
}

func TestHeartbeatMarksOfflineAfter30s(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := servers.NewMemoryStore()
	svc := servers.NewService(store, &stubAuditLogger{})

	// Enroll two servers: one stale (35s ago) and one fresh (now).
	tok1, err := svc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{ServerName: "stale-node"})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken 1: %v", err)
	}
	reg1, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{Token: tok1.Token, Hostname: "stale"})
	if err != nil {
		t.Fatalf("RegisterAgent 1: %v", err)
	}

	tok2, err := svc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{ServerName: "fresh-node"})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken 2: %v", err)
	}
	reg2, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{Token: tok2.Token, Hostname: "fresh"})
	if err != nil {
		t.Fatalf("RegisterAgent 2: %v", err)
	}

	store.SetLastSeenForTest(reg1.ServerID, time.Now().UTC().Add(-35*time.Second))

	offlineCh := make(chan servers.Server, 4)
	servers.StartHeartbeatMonitor(ctx, store, 10*time.Millisecond, 30*time.Second, func(s servers.Server) {
		offlineCh <- s
	})

	select {
	case got := <-offlineCh:
		if got.ID != reg1.ServerID {
			t.Fatalf("onOffline server ID = %v, want %v", got.ID, reg1.ServerID)
		}
		if got.Status != servers.StatusOffline {
			t.Fatalf("onOffline status = %q, want %q", got.Status, servers.StatusOffline)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for stale server to be marked offline")
	}

	srv1, err := svc.GetServer(ctx, reg1.ServerID)
	if err != nil {
		t.Fatalf("GetServer 1: %v", err)
	}
	if srv1.Status != servers.StatusOffline {
		t.Fatalf("stale server status = %q, want offline", srv1.Status)
	}

	srv2, err := svc.GetServer(ctx, reg2.ServerID)
	if err != nil {
		t.Fatalf("GetServer 2: %v", err)
	}
	if srv2.Status != servers.StatusOnline {
		t.Fatalf("fresh server status = %q, want online", srv2.Status)
	}
}

func TestTouchHeartbeatUpdatesStatusAndCapabilities(t *testing.T) {
	ctx := context.Background()
	store := servers.NewMemoryStore()
	svc := servers.NewService(store, &stubAuditLogger{})

	tok, err := svc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{ServerName: "hb-node"})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken: %v", err)
	}
	reg, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{Token: tok.Token})
	if err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}

	store.SetLastSeenForTest(reg.ServerID, time.Now().UTC().Add(-40*time.Second))
	if _, err := store.MarkOfflineServers(ctx, time.Now().UTC().Add(-30*time.Second)); err != nil {
		t.Fatalf("MarkOfflineServers: %v", err)
	}

	newCaps := &servers.Capabilities{
		AllowedServices:   []string{"docker"},
		AllowedContainers: []string{"web"},
	}
	if err := svc.TouchHeartbeat(ctx, reg.ServerID, newCaps); err != nil {
		t.Fatalf("TouchHeartbeat: %v", err)
	}

	srv, err := svc.GetServer(ctx, reg.ServerID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if srv.Status != servers.StatusOnline {
		t.Fatalf("status = %q, want online", srv.Status)
	}
	if srv.Capabilities == nil || len(srv.Capabilities.AllowedServices) != 1 || srv.Capabilities.AllowedServices[0] != "docker" {
		t.Fatalf("unexpected capabilities: %+v", srv.Capabilities)
	}
}

func TestHandlerCRUDAndEnrollment(t *testing.T) {
	store := servers.NewMemoryStore()
	svc := servers.NewService(store, &stubAuditLogger{})
	h := servers.NewHandler(svc)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/servers/enrollment-tokens", h.CreateEnrollmentToken)
	mux.HandleFunc("POST /api/v1/agents/register", h.RegisterAgent)
	mux.HandleFunc("GET /api/v1/servers", h.ListServers)
	mux.HandleFunc("GET /api/v1/servers/{id}", h.GetServer)
	mux.HandleFunc("PATCH /api/v1/servers/{id}", h.UpdateServer)
	mux.HandleFunc("DELETE /api/v1/servers/{id}", h.DeleteServer)

	adminClaims := auth.Claims{Role: auth.RoleAdmin, Email: "admin@example.com"}
	adminClaims.Subject = uuid.NewString()

	// 1. Create enrollment token
	tokBody := bytes.NewBufferString(`{"server_name":"app-01","tags":["prod"]}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/servers/enrollment-tokens", tokBody)
	req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("CreateEnrollmentToken status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var tokResp servers.EnrollmentTokenResult
	if err := json.NewDecoder(rec.Body).Decode(&tokResp); err != nil {
		t.Fatalf("decode token response: %v", err)
	}

	// 2. Register agent
	regPayload, _ := json.Marshal(map[string]any{
		"token":    tokResp.Token,
		"hostname": "app-01.internal",
		"ip":       "10.0.0.5",
		"os":       "Linux",
		"version":  "0.1.0",
		"capabilities": map[string]any{
			"allowed_services":   []string{"nginx"},
			"allowed_containers": []string{"backend"},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/agents/register", bytes.NewReader(regPayload))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("RegisterAgent status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var regResp servers.RegisterAgentResult
	if err := json.NewDecoder(rec.Body).Decode(&regResp); err != nil {
		t.Fatalf("decode register response: %v", err)
	}

	// 3. List servers
	req = httptest.NewRequest(http.MethodGet, "/api/v1/servers?tag=prod", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListServers status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []servers.Server `json:"items"`
		Count int              `json:"count"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if listResp.Count != 1 || listResp.Items[0].ID != regResp.ServerID {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// 4. Get server
	req = httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+regResp.ServerID.String(), nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GetServer status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 5. Update server
	updBody := bytes.NewBufferString(`{"name":"app-01-renamed","tags":["prod","canary"]}`)
	req = httptest.NewRequest(http.MethodPatch, "/api/v1/servers/"+regResp.ServerID.String(), updBody)
	req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("UpdateServer status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var updated servers.Server
	if err := json.NewDecoder(rec.Body).Decode(&updated); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if updated.Name != "app-01-renamed" || len(updated.Tags) != 2 {
		t.Fatalf("unexpected updated server: %+v", updated)
	}

	// 6. Delete server
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/servers/"+regResp.ServerID.String(), nil)
	req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DeleteServer status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// 7. Get after delete returns 404
	req = httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+regResp.ServerID.String(), nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GetServer after delete status = %d, want 404", rec.Code)
	}
}
