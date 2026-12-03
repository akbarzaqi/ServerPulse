package servers_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/platform"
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
	if _, err := svc.TouchHeartbeat(ctx, reg.ServerID, newCaps); err != nil {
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

	// 8. Handler error paths & store nil-pool guards.
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{"CreateToken bad JSON", http.MethodPost, "/api/v1/servers/enrollment-tokens", "{", http.StatusBadRequest},
		{"CreateToken missing server_name", http.MethodPost, "/api/v1/servers/enrollment-tokens", `{"server_name":" "}`, http.StatusBadRequest},
		{"RegisterAgent bad JSON", http.MethodPost, "/api/v1/agents/register", "{", http.StatusBadRequest},
		{"RegisterAgent invalid token", http.MethodPost, "/api/v1/agents/register", `{"token":"bad"}`, http.StatusUnauthorized},
		{"GetServer bad id", http.MethodGet, "/api/v1/servers/not-a-uuid", "", http.StatusBadRequest},
		{"UpdateServer bad id", http.MethodPatch, "/api/v1/servers/not-a-uuid", `{"name":"x"}`, http.StatusBadRequest},
		{"UpdateServer bad JSON", http.MethodPatch, "/api/v1/servers/" + uuid.NewString(), "{", http.StatusBadRequest},
		{"UpdateServer empty name", http.MethodPatch, "/api/v1/servers/" + uuid.NewString(), `{"name":" "}`, http.StatusBadRequest},
		{"UpdateServer not found", http.MethodPatch, "/api/v1/servers/" + uuid.NewString(), `{"name":"x"}`, http.StatusNotFound},
		{"DeleteServer bad id", http.MethodDelete, "/api/v1/servers/not-a-uuid", "", http.StatusBadRequest},
		{"DeleteServer not found", http.MethodDelete, "/api/v1/servers/" + uuid.NewString(), "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, r)
			if rr.Code != tc.want {
				t.Fatalf("%s status = %d, want %d; body=%s", tc.name, rr.Code, tc.want, rr.Body.String())
			}
		})
	}

	// Heartbeat helper nil-store branch.
	if err := servers.CheckOfflineServers(context.Background(), nil, 0, nil); err != nil {
		t.Fatalf("CheckOfflineServers(nil) = %v", err)
	}

	// PGStore nil pool guards.
	pg := servers.NewPGStore(nil)
	if _, err := pg.CreateEnrollmentToken(context.Background(), servers.EnrollmentToken{}); err == nil {
		t.Fatal("PGStore(nil).CreateEnrollmentToken expected error")
	}
	if _, _, err := pg.RedeemEnrollmentToken(context.Background(), "h", "h", "1.1.1.1", "linux", "1", servers.Capabilities{}, "s"); err == nil {
		t.Fatal("PGStore(nil).RedeemEnrollmentToken expected error")
	}
	if _, err := pg.GetAgentByID(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).GetAgentByID expected error")
	}
	if _, err := pg.TouchHeartbeat(context.Background(), uuid.New(), nil); err == nil {
		t.Fatal("PGStore(nil).TouchHeartbeat expected error")
	}
	if _, err := pg.MarkOfflineServers(context.Background(), time.Now()); err == nil {
		t.Fatal("PGStore(nil).MarkOfflineServers expected error")
	}
	if _, err := pg.ListServers(context.Background(), servers.ListServersFilter{}); err == nil {
		t.Fatal("PGStore(nil).ListServers expected error")
	}
	if _, err := pg.GetServer(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).GetServer expected error")
	}
	if _, err := pg.UpdateServer(context.Background(), uuid.New(), servers.UpdateServerInput{}); err == nil {
		t.Fatal("PGStore(nil).UpdateServer expected error")
	}
	if err := pg.DeleteServer(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).DeleteServer expected error")
	}

	// ListServers filters (status, tag, search) & nil service guards.
	reg2 := func(name string, tags []string) servers.Server {
		tok, _ := svc.CreateEnrollmentToken(context.Background(), servers.CreateEnrollmentTokenInput{ServerName: name, Tags: tags})
		res, _ := svc.RegisterAgent(context.Background(), servers.RegisterAgentInput{Token: tok.Token, Hostname: name + ".local", IP: "10.1.2.3", OS: "linux"})
		return res.Server
	}
	sA := reg2("alpha-api", []string{"prod", "api"})
	_ = reg2("beta-db", []string{"staging"})

	if found, err := svc.ListServers(context.Background(), servers.ListServersFilter{Status: servers.StatusOnline, Tag: "api", Search: "10.1.2"}); err != nil || len(found) != 1 || found[0].ID != sA.ID {
		t.Fatalf("ListServers filtered = %+v, err=%v", found, err)
	}
	if found, err := svc.ListServers(context.Background(), servers.ListServersFilter{Search: "no-match-xyz"}); err != nil || len(found) != 0 {
		t.Fatalf("ListServers non-matching search = %+v, err=%v", found, err)
	}

	// Expired enrollment token is rejected on RegisterAgent.
	expTok, err := svc.CreateEnrollmentToken(context.Background(), servers.CreateEnrollmentTokenInput{
		ServerName: "expired-node",
		TTL:        time.Nanosecond,
	})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken expired: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	if _, err := svc.RegisterAgent(context.Background(), servers.RegisterAgentInput{Token: expTok.Token}); !errors.Is(err, servers.ErrTokenInvalidOrUsed) {
		t.Fatalf("expired token RegisterAgent err = %v, want ErrTokenInvalidOrUsed", err)
	}
	// ListServers HTTP query filters.
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/servers?status=online&tag=prod&search=alpha", nil)
	listRec := httptest.NewRecorder()
	h.ListServers(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("ListServers query = %d, want 200", listRec.Code)
	}

	// CreateEnrollmentToken with ttl_minutes and nil handler checks.
	tokReq := httptest.NewRequest(http.MethodPost, "/api/v1/enroll/token", bytes.NewBufferString(`{"server_name":"ttl-srv","ttl_minutes":5}`))
	tokReq = tokReq.WithContext(auth.WithClaims(tokReq.Context(), adminClaims))
	tokRec := httptest.NewRecorder()
	h.CreateEnrollmentToken(tokRec, tokReq)
	if tokRec.Code != http.StatusCreated {
		t.Fatalf("CreateEnrollmentToken ttl_minutes = %d, want 201", tokRec.Code)
	}

	nilSvc := servers.NewService(nil, nil)
	if _, err := nilSvc.CreateEnrollmentToken(context.Background(), servers.CreateEnrollmentTokenInput{ServerName: "x"}); err == nil {
		t.Fatal("nilSvc.CreateEnrollmentToken expected error")
	}
	if _, err := nilSvc.RegisterAgent(context.Background(), servers.RegisterAgentInput{Token: "x"}); err == nil {
		t.Fatal("nilSvc.RegisterAgent expected error")
	}
	if _, err := nilSvc.VerifyAgent(context.Background(), "", ""); err == nil {
		t.Fatal("nilSvc.VerifyAgent expected error")
	}
	if _, err := nilSvc.TouchHeartbeat(context.Background(), uuid.New(), nil); err == nil {
		t.Fatal("nilSvc.TouchHeartbeat expected error")
	}
	if _, err := nilSvc.ListServers(context.Background(), servers.ListServersFilter{}); err == nil {
		t.Fatal("nilSvc.ListServers expected error")
	}
	if _, err := nilSvc.GetServer(context.Background(), uuid.New()); err == nil {
		t.Fatal("nilSvc.GetServer expected error")
	}
	if _, err := nilSvc.UpdateServer(context.Background(), uuid.New(), servers.UpdateServerInput{}, nil); err == nil {
		t.Fatal("nilSvc.UpdateServer expected error")
	}
	if err := nilSvc.DeleteServer(context.Background(), uuid.New(), nil); err == nil {
		t.Fatal("nilSvc.DeleteServer expected error")
	}

	// Handler 500 error paths via failing store.
	errH := servers.NewHandler(servers.NewService(failingServersStore{}, nil))
	errGet := httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+sA.ID.String(), nil)
	errGet.SetPathValue("id", sA.ID.String())
	errUpd := httptest.NewRequest(http.MethodPatch, "/api/v1/servers/"+sA.ID.String(), bytes.NewBufferString(`{"name":"x"}`))
	errUpd.SetPathValue("id", sA.ID.String())
	errDel := httptest.NewRequest(http.MethodDelete, "/api/v1/servers/"+sA.ID.String(), nil)
	errDel.SetPathValue("id", sA.ID.String())
	for _, tc := range []struct {
		fn  http.HandlerFunc
		req *http.Request
	}{
		{errH.CreateEnrollmentToken, httptest.NewRequest(http.MethodPost, "/api/v1/enroll/token", bytes.NewBufferString(`{"server_name":"x"}`))},
		{errH.RegisterAgent, httptest.NewRequest(http.MethodPost, "/api/v1/agent/register", bytes.NewBufferString(`{"token":"tok"}`))},
		{errH.ListServers, httptest.NewRequest(http.MethodGet, "/api/v1/servers", nil)},
		{errH.GetServer, errGet},
		{errH.UpdateServer, errUpd},
		{errH.DeleteServer, errDel},
	} {
		rec := httptest.NewRecorder()
		tc.fn(rec, tc.req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("failingServersStore expected 500, got %d", rec.Code)
		}
	}
	if err := servers.CheckOfflineServers(context.Background(), failingServersStore{}, 0, nil); err == nil {
		t.Fatal("CheckOfflineServers expected error")
	}
}

type failingServersStore struct{}

func (failingServersStore) CreateEnrollmentToken(context.Context, servers.EnrollmentToken) (servers.EnrollmentToken, error) {
	return servers.EnrollmentToken{}, errors.New("db err")
}
func (failingServersStore) RedeemEnrollmentToken(context.Context, string, string, string, string, string, servers.Capabilities, string) (servers.Server, servers.Agent, error) {
	return servers.Server{}, servers.Agent{}, errors.New("db err")
}
func (failingServersStore) GetAgentByID(context.Context, uuid.UUID) (servers.Agent, error) {
	return servers.Agent{}, errors.New("db err")
}
func (failingServersStore) TouchHeartbeat(context.Context, uuid.UUID, *servers.Capabilities) (bool, error) {
	return false, errors.New("db err")
}
func (failingServersStore) MarkOfflineServers(context.Context, time.Time) ([]servers.Server, error) {
	return nil, errors.New("db err")
}
func (failingServersStore) ListServers(context.Context, servers.ListServersFilter) ([]servers.Server, error) {
	return nil, errors.New("db err")
}
func (failingServersStore) GetServer(context.Context, uuid.UUID) (servers.Server, error) {
	return servers.Server{}, errors.New("db err")
}
func (failingServersStore) UpdateServer(context.Context, uuid.UUID, servers.UpdateServerInput) (servers.Server, error) {
	return servers.Server{}, errors.New("db err")
}
func (failingServersStore) DeleteServer(context.Context, uuid.UUID) error { return errors.New("db err") }

func TestServersPGStoreIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres integration test")
	}

	ctx := context.Background()
	pool, err := platform.NewDB(ctx, dsn)
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	defer pool.Close()

	if err := platform.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	pg := servers.NewPGStore(pool)
	tokenHash := servers.HashSecret("raw-tok-" + uuid.NewString())
	tok, err := pg.CreateEnrollmentToken(ctx, servers.EnrollmentToken{
		TokenHash:  tokenHash,
		ServerName: "pg-node-" + uuid.NewString()[:8],
		Tags:       []string{"pgtest", "api"},
		ExpiresAt:  time.Now().UTC().Add(15 * time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken: %v", err)
	}

	srv, ag, err := pg.RedeemEnrollmentToken(ctx, tokenHash, tok.ServerName+".local", "10.20.0.1", "Ubuntu", "1.0.0", servers.Capabilities{
		AllowedServices:   []string{"nginx"},
		AllowedContainers: []string{"api"},
	}, servers.HashSecret("agent-secret"))
	if err != nil {
		t.Fatalf("RedeemEnrollmentToken: %v", err)
	}
	t.Cleanup(func() {
		_ = pg.DeleteServer(context.Background(), srv.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM enrollment_tokens WHERE id = $1`, tok.ID)
	})

	// Re-redeeming fails.
	if _, _, err := pg.RedeemEnrollmentToken(ctx, tokenHash, "h", "1.1.1.1", "linux", "1", servers.Capabilities{}, "s"); !errors.Is(err, servers.ErrTokenInvalidOrUsed) {
		t.Fatalf("re-redeem err = %v, want ErrTokenInvalidOrUsed", err)
	}

	gotAg, err := pg.GetAgentByID(ctx, ag.ID)
	if err != nil || gotAg.ServerID != srv.ID {
		t.Fatalf("GetAgentByID = %+v, err=%v", gotAg, err)
	}

	// Online heartbeat -> recovered=false.
	rec1, err := pg.TouchHeartbeat(ctx, srv.ID, nil)
	if err != nil || rec1 {
		t.Fatalf("TouchHeartbeat online: recovered=%v err=%v, want false/nil", rec1, err)
	}

	// Backdate last_seen and mark offline, then heartbeat with new caps -> recovered=true.
	if _, err := pool.Exec(ctx, `UPDATE servers SET last_seen = NOW() - INTERVAL '5 minutes' WHERE id = $1`, srv.ID); err != nil {
		t.Fatalf("backdate last_seen: %v", err)
	}
	off, err := pg.MarkOfflineServers(ctx, time.Now().UTC().Add(-time.Minute))
	if err != nil {
		t.Fatalf("MarkOfflineServers: %v", err)
	}
	sawOffline := false
	for _, s := range off {
		if s.ID == srv.ID {
			sawOffline = true
		}
	}
	if !sawOffline {
		t.Fatalf("expected server %s to be marked offline", srv.ID)
	}

	rec2, err := pg.TouchHeartbeat(ctx, srv.ID, &servers.Capabilities{AllowedServices: []string{"docker"}})
	if err != nil || !rec2 {
		t.Fatalf("TouchHeartbeat after offline: recovered=%v err=%v, want true/nil", rec2, err)
	}

	list, err := pg.ListServers(ctx, servers.ListServersFilter{Status: servers.StatusOnline, Tag: "pgtest", Search: srv.Name})
	if err != nil || len(list) != 1 || list[0].ID != srv.ID {
		t.Fatalf("ListServers = %+v, err=%v", list, err)
	}

	newName := srv.Name + "-upd"
	upd, err := pg.UpdateServer(ctx, srv.ID, servers.UpdateServerInput{Name: &newName})
	if err != nil || upd.Name != newName {
		t.Fatalf("UpdateServer = %+v, err=%v", upd, err)
	}
	gotSrv, err := pg.GetServer(ctx, srv.ID)
	if err != nil || gotSrv.Name != newName {
		t.Fatalf("GetServer = %+v, err=%v", gotSrv, err)
	}

	if err := pg.DeleteServer(ctx, srv.ID); err != nil {
		t.Fatalf("DeleteServer: %v", err)
	}
	if _, err := pg.GetServer(ctx, srv.ID); !errors.Is(err, servers.ErrServerNotFound) {
		t.Fatalf("GetServer after delete err = %v, want ErrServerNotFound", err)
	}
}
