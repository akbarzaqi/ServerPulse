package metrics_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/ws"
)

type spyPublisher struct {
	mu     sync.Mutex
	events []ws.Event
}

func (p *spyPublisher) Publish(_ context.Context, event ws.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
	return nil
}

func (p *spyPublisher) Events() []ws.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ws.Event, len(p.events))
	copy(out, p.events)
	return out
}

type stubTaskDequeuer struct {
	mu    sync.Mutex
	tasks map[uuid.UUID][]metrics.QueuedTask
}

func (d *stubTaskDequeuer) DequeueForServer(_ context.Context, serverID uuid.UUID) ([]metrics.QueuedTask, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.tasks[serverID]
	delete(d.tasks, serverID)
	return out, nil
}

func enrollTestAgent(t *testing.T, svc *servers.Service) servers.RegisterAgentResult {
	t.Helper()
	ctx := context.Background()
	tok, err := svc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{
		ServerName: "web-01",
		Tags:       []string{"prod"},
	})
	if err != nil {
		t.Fatalf("CreateEnrollmentToken: %v", err)
	}
	reg, err := svc.RegisterAgent(ctx, servers.RegisterAgentInput{
		Token:    tok.Token,
		Hostname: "web-01.internal",
		IP:       "10.0.0.10",
		OS:       "Ubuntu 24.04",
		Version:  "0.1.0",
	})
	if err != nil {
		t.Fatalf("RegisterAgent: %v", err)
	}
	return reg
}

func TestMetricsBatchIngestAndTaskDequeue(t *testing.T) {
	srvStore := servers.NewMemoryStore()
	srvSvc := servers.NewService(srvStore, nil)
	enrolled := enrollTestAgent(t, srvSvc)

	// Backdate last_seen so we can verify TouchHeartbeat updates it.
	oldTime := time.Now().UTC().Add(-10 * time.Minute)
	srvStore.SetLastSeenForTest(enrolled.ServerID, oldTime)

	metricStore := metrics.NewMemoryStore()
	pub := &spyPublisher{}

	taskID := uuid.New()
	dequeuer := &stubTaskDequeuer{
		tasks: map[uuid.UUID][]metrics.QueuedTask{
			enrolled.ServerID: {
				{
					ID:     taskID,
					Action: "restart_service",
					Params: json.RawMessage(`{"service":"nginx"}`),
				},
			},
		},
	}

	var (
		hookMu      sync.Mutex
		hookSamples []metrics.MetricSample
	)
	handler := metrics.NewHandler(
		metricStore,
		srvSvc,
		pub,
		metrics.WithTaskDequeuer(dequeuer),
		metrics.WithOnMetricHook(func(_ context.Context, serverID uuid.UUID, sample metrics.MetricSample) {
			hookMu.Lock()
			defer hookMu.Unlock()
			if serverID == enrolled.ServerID {
				hookSamples = append(hookSamples, sample)
			}
		}),
	)

	t1 := time.Now().UTC().Add(-20 * time.Second).Truncate(time.Second)
	t2 := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second)
	t3 := time.Now().UTC().Truncate(time.Second)

	payload := metrics.IngestRequest{
		Samples: []metrics.MetricSample{
			{Time: t1, CPU: 21.5, RAM: 50.0, Disk: 40.0, NetIn: 1000, NetOut: 500, Load1m: 0.4, UptimeSec: 3600},
			{Time: t2, CPU: 35.0, RAM: 52.0, Disk: 40.1, NetIn: 1500, NetOut: 700, Load1m: 0.7, UptimeSec: 3610},
			{Time: t3, CPU: 48.2, RAM: 55.5, Disk: 40.2, NetIn: 2000, NetOut: 900, Load1m: 1.1, UptimeSec: 3620},
		},
		Capabilities: &servers.Capabilities{
			AllowedServices:   []string{"nginx"},
			AllowedContainers: []string{"api"},
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-ID", enrolled.AgentID.String())
	req.Header.Set("X-Agent-Secret", enrolled.AgentSecret)
	rec := httptest.NewRecorder()

	handler.Ingest(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp metrics.IngestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.Ack {
		t.Fatalf("expected ack=true, got false")
	}
	if len(resp.Tasks) != 1 || resp.Tasks[0].ID != taskID || resp.Tasks[0].Action != "restart_service" {
		t.Fatalf("unexpected tasks: %+v", resp.Tasks)
	}

	// Verify all 3 samples persisted in metrics store.
	persisted, err := metricStore.QueryRaw(context.Background(), enrolled.ServerID, t1.Add(-time.Minute))
	if err != nil {
		t.Fatalf("QueryRaw: %v", err)
	}
	if len(persisted) != 3 {
		t.Fatalf("expected 3 persisted samples, got %d", len(persisted))
	}

	// Verify server last_seen & capabilities updated.
	srv, err := srvSvc.GetServer(context.Background(), enrolled.ServerID)
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if srv.LastSeen == nil || !srv.LastSeen.After(oldTime) {
		t.Fatalf("expected last_seen to be updated past %v, got %v", oldTime, srv.LastSeen)
	}
	if srv.Capabilities == nil || len(srv.Capabilities.AllowedServices) != 1 || srv.Capabilities.AllowedServices[0] != "nginx" {
		t.Fatalf("expected capabilities updated, got %+v", srv.Capabilities)
	}

	// Verify ws.Hub.Publish called once with latest sample.
	events := pub.Events()
	if len(events) != 1 {
		t.Fatalf("expected 1 ws event, got %d", len(events))
	}
	if events[0].Type != "metric.update" || events[0].ServerID != enrolled.ServerID.String() {
		t.Fatalf("unexpected ws event: %+v", events[0])
	}
	latestSample, ok := events[0].Payload.(metrics.MetricSample)
	if !ok {
		t.Fatalf("expected MetricSample payload, got %T", events[0].Payload)
	}
	if latestSample.CPU != 48.2 || !latestSample.Time.Equal(t3) {
		t.Fatalf("expected latest sample (cpu=48.2, t=%v), got %+v", t3, latestSample)
	}

	// Verify OnMetricHook invoked for all 3 samples.
	hookMu.Lock()
	gotHookCount := len(hookSamples)
	hookMu.Unlock()
	if gotHookCount != 3 {
		t.Fatalf("expected OnMetricHook called 3 times, got %d", gotHookCount)
	}

	// Verify invalid credentials rejected with 401.
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(body))
	badReq.Header.Set("X-Agent-ID", enrolled.AgentID.String())
	badReq.Header.Set("X-Agent-Secret", "wrong-secret")
	badRec := httptest.NewRecorder()
	handler.Ingest(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong secret, got %d", badRec.Code)
	}
}

func TestMetricsRangeQuery(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	metricStore := metrics.NewMemoryStore()
	serverID := uuid.New()

	// Seed samples spanning 1h, 24h, and 7d.
	samples := []metrics.MetricSample{
		{Time: now.Add(-5 * 24 * time.Hour), CPU: 10, RAM: 20, Disk: 30, NetIn: 100, NetOut: 50, Load1m: 0.2, UptimeSec: 100},
		{Time: now.Add(-12 * time.Hour), CPU: 20, RAM: 30, Disk: 35, NetIn: 200, NetOut: 100, Load1m: 0.5, UptimeSec: 200},
		{Time: now.Add(-15 * time.Minute), CPU: 40, RAM: 50, Disk: 40, NetIn: 400, NetOut: 200, Load1m: 1.0, UptimeSec: 300},
		{Time: now.Add(-15*time.Minute + 20*time.Second), CPU: 60, RAM: 60, Disk: 40, NetIn: 600, NetOut: 300, Load1m: 1.4, UptimeSec: 320},
	}
	if err := metricStore.InsertBatch(context.Background(), serverID, samples); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	handler := metrics.NewHandler(
		metricStore,
		nil,
		nil,
		metrics.WithClock(func() time.Time { return now }),
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/servers/{id}/metrics", handler.Query)

	// 1. range=1h -> raw metrics table, 2 samples within last 1h.
	rec1h := httptest.NewRecorder()
	mux.ServeHTTP(rec1h, httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+serverID.String()+"/metrics?range=1h", nil))
	if rec1h.Code != http.StatusOK {
		t.Fatalf("range=1h: expected 200, got %d: %s", rec1h.Code, rec1h.Body.String())
	}
	var resp1h metrics.QueryResponse
	if err := json.Unmarshal(rec1h.Body.Bytes(), &resp1h); err != nil {
		t.Fatalf("unmarshal 1h: %v", err)
	}
	if resp1h.Source != metrics.SourceRaw {
		t.Fatalf("range=1h: expected source %q, got %q", metrics.SourceRaw, resp1h.Source)
	}
	if len(resp1h.Points) != 2 {
		t.Fatalf("range=1h: expected 2 raw points, got %d", len(resp1h.Points))
	}
	if metricStore.RawQueryCount() != 1 || metricStore.AggregatedQueryCount() != 0 {
		t.Fatalf("range=1h: expected raw=1 agg=0, got raw=%d agg=%d", metricStore.RawQueryCount(), metricStore.AggregatedQueryCount())
	}

	// 2. range=24h -> metrics_1m aggregate, 2 buckets (12h ago + 15m ago).
	rec24h := httptest.NewRecorder()
	mux.ServeHTTP(rec24h, httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+serverID.String()+"/metrics?range=24h", nil))
	if rec24h.Code != http.StatusOK {
		t.Fatalf("range=24h: expected 200, got %d: %s", rec24h.Code, rec24h.Body.String())
	}
	var resp24h metrics.QueryResponse
	if err := json.Unmarshal(rec24h.Body.Bytes(), &resp24h); err != nil {
		t.Fatalf("unmarshal 24h: %v", err)
	}
	if resp24h.Source != metrics.SourceAggregate {
		t.Fatalf("range=24h: expected source %q, got %q", metrics.SourceAggregate, resp24h.Source)
	}
	if len(resp24h.Points) != 2 {
		t.Fatalf("range=24h: expected 2 aggregated buckets, got %d", len(resp24h.Points))
	}
	// Latest bucket averaged 40 and 60 -> 50.
	if resp24h.Points[1].CPU != 50 {
		t.Fatalf("range=24h: expected bucket avg cpu=50, got %v", resp24h.Points[1].CPU)
	}
	if metricStore.AggregatedQueryCount() != 1 {
		t.Fatalf("range=24h: expected agg=1, got %d", metricStore.AggregatedQueryCount())
	}

	// 3. range=7d -> metrics_1m aggregate, 3 buckets (5d ago + 12h ago + 15m ago).
	rec7d := httptest.NewRecorder()
	mux.ServeHTTP(rec7d, httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+serverID.String()+"/metrics?range=7d", nil))
	if rec7d.Code != http.StatusOK {
		t.Fatalf("range=7d: expected 200, got %d: %s", rec7d.Code, rec7d.Body.String())
	}
	var resp7d metrics.QueryResponse
	if err := json.Unmarshal(rec7d.Body.Bytes(), &resp7d); err != nil {
		t.Fatalf("unmarshal 7d: %v", err)
	}
	if resp7d.Source != metrics.SourceAggregate {
		t.Fatalf("range=7d: expected source %q, got %q", metrics.SourceAggregate, resp7d.Source)
	}
	if len(resp7d.Points) != 3 {
		t.Fatalf("range=7d: expected 3 aggregated buckets, got %d", len(resp7d.Points))
	}
	if metricStore.AggregatedQueryCount() != 2 {
		t.Fatalf("range=7d: expected agg=2, got %d", metricStore.AggregatedQueryCount())
	}

	// 4. Invalid range returns 400.
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+serverID.String()+"/metrics?range=30d", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("range=30d: expected 400 Bad Request, got %d", recBad.Code)
	}

	// 5. Invalid server UUID returns 400.
	recBadID := httptest.NewRecorder()
	mux.ServeHTTP(recBadID, httptest.NewRequest(http.MethodGet, "/api/v1/servers/not-a-uuid/metrics?range=1h", nil))
	if recBadID.Code != http.StatusBadRequest {
		t.Fatalf("invalid id: expected 400 Bad Request, got %d", recBadID.Code)
	}
}

func TestMetricsIngestValidation(t *testing.T) {
	srvStore := servers.NewMemoryStore()
	srvSvc := servers.NewService(srvStore, nil)
	enrolled := enrollTestAgent(t, srvSvc)

	handler := metrics.NewHandler(metrics.NewMemoryStore(), srvSvc, nil)

	send := func(body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(body))
		req.Header.Set("X-Agent-ID", enrolled.AgentID.String())
		req.Header.Set("X-Agent-Secret", enrolled.AgentSecret)
		rec := httptest.NewRecorder()
		handler.Ingest(rec, req)
		return rec
	}

	// Empty batch -> 400.
	if rec := send([]byte(`{"samples":[]}`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty batch: expected 400, got %d", rec.Code)
	}

	// > 500 samples -> 400.
	tooMany := make([]metrics.MetricSample, 501)
	body501, _ := json.Marshal(metrics.IngestRequest{Samples: tooMany})
	if rec := send(body501); rec.Code != http.StatusBadRequest {
		t.Fatalf("501 samples: expected 400, got %d", rec.Code)
	}

	// > 1 MiB body -> 413.
	oversized := bytes.Repeat([]byte(" "), (1<<20)+1024)
	if rec := send(oversized); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: expected 413, got %d", rec.Code)
	}

	// Bad JSON -> 400.
	if rec := send([]byte("{")); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON: expected 400, got %d", rec.Code)
	}

	// Missing/invalid agent auth -> 401.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewBufferString(`{"samples":[{"cpu":1}]}`))
	unauthReq.Header.Set("X-Agent-ID", enrolled.AgentID.String())
	unauthReq.Header.Set("X-Agent-Secret", "wrong-secret")
	unauthRec := httptest.NewRecorder()
	handler.Ingest(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: expected 401, got %d", unauthRec.Code)
	}

	// PGStore nil pool guards.
	pg := metrics.NewPGStore(nil)
	if err := pg.InsertBatch(context.Background(), enrolled.ServerID, []metrics.MetricSample{{CPU: 1}}); err == nil {
		t.Fatal("PGStore(nil).InsertBatch expected error")
	}
	if _, err := pg.QueryRaw(context.Background(), enrolled.ServerID, time.Now()); err == nil {
		t.Fatal("PGStore(nil).QueryRaw expected error")
	}
	if _, err := pg.QueryAggregated(context.Background(), enrolled.ServerID, time.Now()); err == nil {
		t.Fatal("PGStore(nil).QueryAggregated expected error")
	}
}

func TestIngestOfflineToOnlineRecoveryAndBatchHook(t *testing.T) {
	srvStore := servers.NewMemoryStore()
	srvSvc := servers.NewService(srvStore, nil)
	enrolled := enrollTestAgent(t, srvSvc)

	// Transition server offline via MarkOfflineServers.
	srvStore.SetLastSeenForTest(enrolled.ServerID, time.Now().UTC().Add(-2*time.Minute))
	marked, err := srvStore.MarkOfflineServers(context.Background(), time.Now().UTC().Add(-30*time.Second))
	if err != nil || len(marked) != 1 {
		t.Fatalf("expected 1 server marked offline, got %d (err=%v)", len(marked), err)
	}

	metricStore := metrics.NewMemoryStore()
	pub := &spyPublisher{}

	var (
		batchCalled    int
		recoveryCalled int
		recoveredSrvID uuid.UUID
	)
	handler := metrics.NewHandler(
		metricStore,
		srvSvc,
		pub,
		metrics.WithOnBatchHook(func(serverID uuid.UUID, samples []metrics.MetricSample) {
			if serverID == enrolled.ServerID && len(samples) == 1 {
				batchCalled++
			}
		}),
		metrics.WithOnRecoveryHook(func(_ context.Context, serverID uuid.UUID, _ time.Time) {
			recoveryCalled++
			recoveredSrvID = serverID
		}),
	)

	payload, _ := json.Marshal(metrics.IngestRequest{
		Samples: []metrics.MetricSample{{CPU: 30.0, RAM: 40.0, Disk: 50.0}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(payload))
	req.Header.Set("X-Agent-ID", enrolled.AgentID.String())
	req.Header.Set("X-Agent-Secret", enrolled.AgentSecret)
	rec := httptest.NewRecorder()
	handler.Ingest(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Ingest status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	if batchCalled != 1 {
		t.Fatalf("batchCalled = %d, want 1", batchCalled)
	}
	if recoveryCalled != 1 || recoveredSrvID != enrolled.ServerID {
		t.Fatalf("recoveryCalled = %d server=%s, want 1 / %s", recoveryCalled, recoveredSrvID, enrolled.ServerID)
	}

	var sawStatusOnline, sawMetricUpdate bool
	for _, ev := range pub.Events() {
		if ev.Type == "server.status" && ev.ServerID == enrolled.ServerID.String() {
			if m, ok := ev.Payload.(map[string]any); ok && m["status"] == servers.StatusOnline {
				sawStatusOnline = true
			}
		}
		if ev.Type == "metric.update" && ev.ServerID == enrolled.ServerID.String() {
			sawMetricUpdate = true
		}
	}
	if !sawStatusOnline {
		t.Fatalf("expected ws server.status=online event, got %+v", pub.Events())
	}
	if !sawMetricUpdate {
		t.Fatalf("expected ws metric.update event, got %+v", pub.Events())
	}

	// Second ingest while already online must NOT trigger recovery again.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(payload))
	req2.Header.Set("X-Agent-ID", enrolled.AgentID.String())
	req2.Header.Set("X-Agent-Secret", enrolled.AgentSecret)
	rec2 := httptest.NewRecorder()
	handler.Ingest(rec2, req2)
	if rec2.Code != http.StatusOK || recoveryCalled != 1 {
		t.Fatalf("second ingest should not re-trigger recovery: code=%d recoveryCalled=%d", rec2.Code, recoveryCalled)
	}

	// Handler nil-config and store error paths + WithClock.
	nilH := metrics.NewHandler(nil, nil, nil, metrics.WithClock(func() time.Time { return time.Unix(100, 0).UTC() }))
	nilIngestRec := httptest.NewRecorder()
	nilH.Ingest(nilIngestRec, httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", nil))
	if nilIngestRec.Code != http.StatusInternalServerError {
		t.Fatalf("nil handler Ingest = %d, want 500", nilIngestRec.Code)
	}
	nilQueryRec := httptest.NewRecorder()
	nilH.Query(nilQueryRec, httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+enrolled.ServerID.String()+"/metrics", nil))
	if nilQueryRec.Code != http.StatusInternalServerError {
		t.Fatalf("nil handler Query = %d, want 500", nilQueryRec.Code)
	}

	errH := metrics.NewHandler(failingMetricsStore{}, srvSvc, nil)
	errIngestReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(payload))
	errIngestReq.Header.Set("X-Agent-ID", enrolled.AgentID.String())
	errIngestReq.Header.Set("X-Agent-Secret", enrolled.AgentSecret)
	errIngestRec := httptest.NewRecorder()
	errH.Ingest(errIngestRec, errIngestReq)
	if errIngestRec.Code != http.StatusInternalServerError {
		t.Fatalf("failingMetricsStore Ingest = %d, want 500", errIngestRec.Code)
	}
	errQueryReq := httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+enrolled.ServerID.String()+"/metrics?range=1h", nil)
	errQueryReq.SetPathValue("id", enrolled.ServerID.String())
	errQueryRec := httptest.NewRecorder()
	errH.Query(errQueryRec, errQueryReq)
	if errQueryRec.Code != http.StatusInternalServerError {
		t.Fatalf("failingMetricsStore Query = %d, want 500", errQueryRec.Code)
	}
}

type failingMetricsStore struct{}

func (failingMetricsStore) InsertBatch(context.Context, uuid.UUID, []metrics.MetricSample) error {
	return errors.New("db err")
}
func (failingMetricsStore) QueryRaw(context.Context, uuid.UUID, time.Time) ([]metrics.MetricPoint, error) {
	return nil, errors.New("db err")
}
func (failingMetricsStore) QueryAggregated(context.Context, uuid.UUID, time.Time) ([]metrics.MetricPoint, error) {
	return nil, errors.New("db err")
}

func TestMetricsPGStoreIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping TimescaleDB integration test")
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

	serverID := uuid.New()
	now := time.Now().UTC().Truncate(time.Minute)
	samples := []metrics.MetricSample{
		{Time: now.Add(-5 * time.Minute), CPU: 20, RAM: 40, Disk: 50, NetIn: 100, NetOut: 50, Load1m: 0.5, UptimeSec: 100},
		{Time: now.Add(-4 * time.Minute), CPU: 30, RAM: 45, Disk: 51, NetIn: 200, NetOut: 80, Load1m: 0.8, UptimeSec: 160},
	}

	pg := metrics.NewPGStore(pool)
	if err := pg.InsertBatch(ctx, serverID, nil); err != nil {
		t.Fatalf("InsertBatch empty: %v", err)
	}
	if err := pg.InsertBatch(ctx, serverID, samples); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM metrics WHERE server_id = $1`, serverID)
	})

	rawPts, err := pg.QueryRaw(ctx, serverID, now.Add(-10*time.Minute))
	if err != nil || len(rawPts) != 2 {
		t.Fatalf("QueryRaw = %d pts, err=%v", len(rawPts), err)
	}

	if _, err := pool.Exec(ctx, `CALL refresh_continuous_aggregate('metrics_1m', NULL, NULL)`); err != nil {
		t.Fatalf("refresh_continuous_aggregate: %v", err)
	}
	aggPts, err := pg.QueryAggregated(ctx, serverID, now.Add(-10*time.Minute))
	if err != nil || len(aggPts) < 1 {
		t.Fatalf("QueryAggregated = %d pts, err=%v", len(aggPts), err)
	}
}
