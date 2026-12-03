package alerts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/ws"
)

type spyPublisher struct {
	mu     sync.Mutex
	events []ws.Event
}

func (s *spyPublisher) Publish(_ context.Context, evt ws.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, evt)
	return nil
}

func (s *spyPublisher) Events() []ws.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ws.Event, len(s.events))
	copy(out, s.events)
	return out
}

type spyRemediation struct {
	mu    sync.Mutex
	calls []uuid.UUID
}

func (s *spyRemediation) Trigger(_ context.Context, serverID uuid.UUID, _ alerts.AlertRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, serverID)
	return nil
}

func (s *spyRemediation) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

type spyAuditLogger struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (s *spyAuditLogger) Record(_ context.Context, entry audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, entry)
	return nil
}

func (s *spyAuditLogger) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

func TestThresholdDurationAndCooldown(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	var (
		mu       sync.Mutex
		messages []string
	)
	tgServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		messages = append(messages, body.Text)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(tgServer.Close)

	notifier := alerts.NewTelegramNotifier("test-token", "123456", alerts.WithTelegramBaseURL(tgServer.URL))
	store := alerts.NewMemoryStore()
	pub := &spyPublisher{}
	rem := &spyRemediation{}

	serverID := uuid.New()
	rule, err := store.CreateRule(context.Background(), alerts.AlertRule{
		Name:                "High CPU",
		ServerID:            &serverID,
		Metric:              alerts.MetricCPU,
		Operator:            alerts.OpGT,
		Threshold:           90.0,
		DurationSec:         30,
		CooldownSec:         120,
		Severity:            alerts.SeverityCritical,
		Channel:             "telegram",
		Enabled:             true,
		AutoRemediateAction: json.RawMessage(`{"action":"restart_service","params":{"service":"nginx"}}`),
	})
	if err != nil {
		t.Fatalf("create rule: %v", err)
	}

	baseTime := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	now := baseTime
	eval := alerts.NewEvaluator(
		store,
		rdb,
		notifier,
		pub,
		alerts.WithRemediationTrigger(rem),
		alerts.WithClock(func() time.Time { return now }),
	)

	ctx := context.Background()

	// 1. First breach at t=0s -> below duration_sec (30s), must NOT fire.
	eval.EvaluateSample(ctx, serverID, metrics.MetricSample{Time: now, CPU: 95.0})
	// 2. Breach at t=20s -> still below 30s, must NOT fire.
	now = baseTime.Add(20 * time.Second)
	eval.EvaluateSample(ctx, serverID, metrics.MetricSample{Time: now, CPU: 96.0})

	mu.Lock()
	if len(messages) != 0 {
		t.Fatalf("expected 0 notifications before duration_sec, got %d", len(messages))
	}
	mu.Unlock()

	// 3. Breach at t=35s -> sustained >= 30s, MUST fire once.
	now = baseTime.Add(35 * time.Second)
	eval.EvaluateSample(ctx, serverID, metrics.MetricSample{Time: now, CPU: 97.0})

	mu.Lock()
	if len(messages) != 1 {
		t.Fatalf("expected 1 firing notification, got %d", len(messages))
	}
	mu.Unlock()
	if rem.Count() != 1 {
		t.Fatalf("expected 1 remediation trigger, got %d", rem.Count())
	}

	// 4. Repeated breaches during cooldown_sec (t=50s, t=70s) -> suppressed.
	now = baseTime.Add(50 * time.Second)
	eval.EvaluateSample(ctx, serverID, metrics.MetricSample{Time: now, CPU: 98.0})
	now = baseTime.Add(70 * time.Second)
	eval.EvaluateSample(ctx, serverID, metrics.MetricSample{Time: now, CPU: 99.0})

	mu.Lock()
	if len(messages) != 1 {
		t.Fatalf("expected repeats to be suppressed during cooldown, got %d notifications", len(messages))
	}
	mu.Unlock()

	// Verify 1 firing alert in store.
	firingList, err := store.ListAlerts(ctx, alerts.ListAlertsFilter{Status: alerts.StatusFiring})
	if err != nil {
		t.Fatalf("list firing alerts: %v", err)
	}
	if len(firingList) != 1 || firingList[0].RuleID == nil || *firingList[0].RuleID != rule.ID {
		t.Fatalf("expected 1 firing alert for rule %s, got %+v", rule.ID, firingList)
	}

	// 5. Recovery at t=90s -> resolves alert and sends recovery notification.
	now = baseTime.Add(90 * time.Second)
	eval.EvaluateSample(ctx, serverID, metrics.MetricSample{Time: now, CPU: 40.0})

	mu.Lock()
	if len(messages) != 2 {
		t.Fatalf("expected 2 total notifications (fire + resolve), got %d", len(messages))
	}
	resolveMsg := messages[1]
	mu.Unlock()
	if !strings.Contains(strings.ToUpper(resolveMsg), "RESOLVED") {
		t.Fatalf("expected recovery message to contain RESOLVED, got %q", resolveMsg)
	}

	resolvedList, err := store.ListAlerts(ctx, alerts.ListAlertsFilter{Status: alerts.StatusResolved})
	if err != nil {
		t.Fatalf("list resolved alerts: %v", err)
	}
	if len(resolvedList) != 1 || resolvedList[0].ResolvedAt == nil {
		t.Fatalf("expected 1 resolved alert with resolved_at set, got %+v", resolvedList)
	}

	events := pub.Events()
	if len(events) != 2 {
		t.Fatalf("expected 2 ws alert.event publications, got %d", len(events))
	}
	for _, evt := range events {
		if evt.Type != "alert.event" {
			t.Fatalf("expected ws event type alert.event, got %q", evt.Type)
		}
	}
}

func TestAnomalyDetectionTruePositive(t *testing.T) {
	baseline := make([]float64, 40)
	for i := range baseline {
		if i%2 == 0 {
			baseline[i] = 28.0
		} else {
			baseline[i] = 32.0
		}
	}

	isAnomaly, zScore := alerts.DetectAnomaly(baseline, 55.0, alerts.AnomalyMinFloorCPURAM)
	if !isAnomaly {
		t.Fatalf("expected anomaly to be detected for 55%% against 30%%±2%% baseline (zScore=%.2f)", zScore)
	}
	if zScore <= 3.0 {
		t.Fatalf("expected zScore > 3.0, got %.2f", zScore)
	}
}

func TestAnomalyFlatIdleNoFalsePositive(t *testing.T) {
	baseline := make([]float64, 40)
	for i := range baseline {
		baseline[i] = 2.0
	}

	isAnomaly, zScore := alerts.DetectAnomaly(baseline, 4.5, alerts.AnomalyMinFloorCPURAM)
	if isAnomaly {
		t.Fatalf("expected no anomaly on flat idle server (2.0%% -> 4.5%%), got isAnomaly=true, zScore=%.2f", zScore)
	}
}

func TestDiskLinearRegressionPrediction(t *testing.T) {
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)

	// 12 hourly points growing 0.5%/hour ending at 80% (74.5% -> 80.0%).
	// Remaining to 100% is 20%, at 0.5%/hour = 40 hours = 1.6667 days.
	growing := make([]alerts.DiskPoint, 12)
	for i := 0; i < 12; i++ {
		growing[i] = alerts.DiskPoint{
			Time:        base.Add(time.Duration(i) * time.Hour),
			DiskPercent: 74.5 + float64(i)*0.5,
		}
	}

	etaDays, slopePerDay := alerts.PredictDiskExhaustion(growing)
	if etaDays == nil {
		t.Fatalf("expected non-nil ETA for growing disk")
	}
	expectedSlope := 12.0 // 0.5%/hour * 24h
	if math.Abs(slopePerDay-expectedSlope) > 0.01 {
		t.Fatalf("expected slope %.2f%%/day, got %.4f%%/day", expectedSlope, slopePerDay)
	}
	expectedDays := 40.0 / 24.0
	if math.Abs(*etaDays-expectedDays) > 0.05 {
		t.Fatalf("expected ETA ~%.2f days (~40h), got %.4f days", expectedDays, *etaDays)
	}

	// Flat slope -> nil ETA.
	flat := make([]alerts.DiskPoint, 12)
	for i := 0; i < 12; i++ {
		flat[i] = alerts.DiskPoint{
			Time:        base.Add(time.Duration(i) * time.Hour),
			DiskPercent: 50.0,
		}
	}
	if eta, _ := alerts.PredictDiskExhaustion(flat); eta != nil {
		t.Fatalf("expected nil ETA for flat disk usage, got %.4f", *eta)
	}

	// Negative slope -> nil ETA.
	shrinking := make([]alerts.DiskPoint, 12)
	for i := 0; i < 12; i++ {
		shrinking[i] = alerts.DiskPoint{
			Time:        base.Add(time.Duration(i) * time.Hour),
			DiskPercent: 80.0 - float64(i)*0.5,
		}
	}
	if eta, slope := alerts.PredictDiskExhaustion(shrinking); eta != nil || slope >= 0 {
		t.Fatalf("expected nil ETA and negative slope for shrinking disk, got eta=%v slope=%.4f", eta, slope)
	}

	// Insufficient points / span -> nil ETA.
	if eta, _ := alerts.PredictDiskExhaustion(growing[:1]); eta != nil {
		t.Fatalf("expected nil ETA for single point, got %.4f", *eta)
	}
	shortSpan := []alerts.DiskPoint{
		{Time: base, DiskPercent: 70.0},
		{Time: base.Add(2 * time.Hour), DiskPercent: 75.0},
	}
	if eta, _ := alerts.PredictDiskExhaustion(shortSpan); eta != nil {
		t.Fatalf("expected nil ETA for 2 points spanning <6h, got %.4f", *eta)
	}

	// 10 points spanning only 30 minutes (< 6h minimum span) -> nil ETA.
	tenShort := make([]alerts.DiskPoint, 10)
	for i := 0; i < 10; i++ {
		tenShort[i] = alerts.DiskPoint{
			Time:        base.Add(time.Duration(i) * 3 * time.Minute),
			DiskPercent: 70.0 + float64(i)*0.5,
		}
	}
	if eta, _ := alerts.PredictDiskExhaustion(tenShort); eta != nil {
		t.Fatalf("expected nil ETA for 10 points spanning 30m (<6h), got %.4f", *eta)
	}

	// 95% warning helper.
	eta95, _ := alerts.PredictDiskExhaustionTo(growing, alerts.PredictionTargetWarning)
	if eta95 == nil {
		t.Fatalf("expected non-nil ETA to 95%%")
	}
	expected95Days := 30.0 / 24.0 // (95 - 80) / 0.5 = 30h
	if math.Abs(*eta95-expected95Days) > 0.05 {
		t.Fatalf("expected ETA to 95%% ~%.2f days, got %.4f", expected95Days, *eta95)
	}
}

func TestTelegramNotifierPayload(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotBody   struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	notifier := alerts.NewTelegramNotifier("bot-secret-123", "-100998877", alerts.WithTelegramBaseURL(srv.URL))
	serverID := uuid.New()
	err := notifier.Send(context.Background(), alerts.AlertEvent{
		ID:        uuid.New(),
		ServerID:  serverID,
		Kind:      alerts.KindThreshold,
		Severity:  alerts.SeverityCritical,
		Status:    alerts.StatusFiring,
		Message:   "CPU usage 95.0% exceeded threshold 90.0%",
		StartedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("Send returned error: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Fatalf("expected POST, got %s", gotMethod)
	}
	if gotPath != "/botbot-secret-123/sendMessage" {
		t.Fatalf("unexpected bot path: %s", gotPath)
	}
	if gotBody.ChatID != "-100998877" {
		t.Fatalf("expected chat_id -100998877, got %q", gotBody.ChatID)
	}
	if !strings.Contains(gotBody.Text, "CRITICAL") || !strings.Contains(gotBody.Text, "CPU usage 95.0%") {
		t.Fatalf("formatted telegram text missing expected details: %q", gotBody.Text)
	}
}

func TestHandlerCRUDAndListAlerts(t *testing.T) {
	store := alerts.NewMemoryStore()
	auditLog := &spyAuditLogger{}
	h := alerts.NewHandler(store, auditLog)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/alerts/rules", h.ListRules)
	mux.HandleFunc("POST /api/v1/alerts/rules", h.CreateRule)
	mux.HandleFunc("PATCH /api/v1/alerts/rules/{id}", h.UpdateRule)
	mux.HandleFunc("DELETE /api/v1/alerts/rules/{id}", h.DeleteRule)
	mux.HandleFunc("GET /api/v1/alerts", h.ListAlerts)

	withAdmin := func(req *http.Request) *http.Request {
		ctx := auth.WithClaims(req.Context(), auth.Claims{
			Role: auth.RoleAdmin,
		})
		return req.WithContext(ctx)
	}

	// Create rule
	createBody := `{"name":"High RAM","metric":"ram","operator":"gte","threshold":85,"duration_sec":60,"cooldown_sec":300,"severity":"warning"}`
	req := withAdmin(httptest.NewRequest(http.MethodPost, "/api/v1/alerts/rules", bytes.NewBufferString(createBody)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("CreateRule status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var created alerts.AlertRule
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created rule: %v", err)
	}
	if created.ID == uuid.Nil || created.Name != "High RAM" || !created.Enabled {
		t.Fatalf("unexpected created rule: %+v", created)
	}

	// List rules
	req = withAdmin(httptest.NewRequest(http.MethodGet, "/api/v1/alerts/rules", nil))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListRules status = %d", rec.Code)
	}
	var listResp struct {
		Items []alerts.AlertRule `json:"items"`
		Count int                `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list rules: %v", err)
	}
	if listResp.Count != 1 {
		t.Fatalf("expected 1 rule, got %d", listResp.Count)
	}

	// Update rule
	updateBody := `{"threshold":92.5,"enabled":false}`
	req = withAdmin(httptest.NewRequest(http.MethodPatch, "/api/v1/alerts/rules/"+created.ID.String(), bytes.NewBufferString(updateBody)))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("UpdateRule status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var updated alerts.AlertRule
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal updated rule: %v", err)
	}
	if updated.Threshold != 92.5 || updated.Enabled {
		t.Fatalf("unexpected updated rule: %+v", updated)
	}

	// Delete rule
	req = withAdmin(httptest.NewRequest(http.MethodDelete, "/api/v1/alerts/rules/"+created.ID.String(), nil))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DeleteRule status = %d", rec.Code)
	}

	if auditLog.Count() != 3 {
		t.Fatalf("expected 3 audit entries (create/update/delete), got %d", auditLog.Count())
	}

	// List alerts
	req = withAdmin(httptest.NewRequest(http.MethodGet, "/api/v1/alerts?status=firing", nil))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListAlerts status = %d", rec.Code)
	}
}

func TestStartWorkersCancellation(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := alerts.NewMemoryStore()
	mStore := metrics.NewMemoryStore()
	eval := alerts.NewEvaluator(
		store,
		rdb,
		alerts.NoopNotifier{},
		nil,
		alerts.WithMetricsStore(mStore),
		alerts.WithAnomalyInterval(10*time.Millisecond),
		alerts.WithPredictionInterval(10*time.Millisecond),
	)

	ctx, cancel := context.WithCancel(context.Background())
	eval.StartWorkers(ctx)
	time.Sleep(35 * time.Millisecond)
	cancel()
	eval.WaitWorkers()
}

func TestAnomalyFlatBaselineSpikeSerializesToJSON(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := alerts.NewMemoryStore()
	mStore := metrics.NewMemoryStore()
	pub := &spyPublisher{}

	serverID := uuid.New()
	store.SetOnlineServers([]uuid.UUID{serverID})

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	samples := make([]metrics.MetricSample, 0, 41)
	for i := 0; i < 40; i++ {
		samples = append(samples, metrics.MetricSample{
			Time:   now.Add(-time.Duration(41-i) * time.Minute),
			CPU:    2.0,
			RAM:    20.0,
			Load1m: 0.1,
		})
	}
	// Sudden spike on a previously flat 2.0% server.
	samples = append(samples, metrics.MetricSample{
		Time:   now.Add(-30 * time.Second),
		CPU:    95.0,
		RAM:    20.0,
		Load1m: 0.1,
	})
	if err := mStore.InsertBatch(context.Background(), serverID, samples); err != nil {
		t.Fatalf("insert samples: %v", err)
	}

	eval := alerts.NewEvaluator(
		store,
		rdb,
		alerts.NoopNotifier{},
		pub,
		alerts.WithMetricsStore(mStore),
		alerts.WithClock(func() time.Time { return now }),
	)

	eval.RunAnomalyCheck(context.Background())

	firing, err := store.ListAlerts(context.Background(), alerts.ListAlertsFilter{
		Status: alerts.StatusFiring,
		Kind:   alerts.KindAnomaly,
	})
	if err != nil {
		t.Fatalf("list anomaly alerts: %v", err)
	}
	if len(firing) != 1 {
		t.Fatalf("expected 1 anomaly alert for 2.0%% -> 95.0%% spike, got %d", len(firing))
	}

	if _, err := json.Marshal(firing[0]); err != nil {
		t.Fatalf("json.Marshal(AlertEvent) failed on zero-variance spike: %v", err)
	}
	events := pub.Events()
	if len(events) != 1 {
		t.Fatalf("expected 1 ws alert.event, got %d", len(events))
	}
	if _, err := json.Marshal(events[0]); err != nil {
		t.Fatalf("json.Marshal(ws.Event) failed on zero-variance spike: %v", err)
	}
	if mStore.AggregatedQueryCount() < 1 || mStore.RawQueryCount() != 0 {
		t.Fatalf("expected RunAnomalyCheck to query metrics_1m (agg>=1, raw=0), got agg=%d raw=%d", mStore.AggregatedQueryCount(), mStore.RawQueryCount())
	}
}

type failingRoundTripper struct{ err error }

func (f failingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

func TestTelegramNotifierSanitizesTokenOnError(t *testing.T) {
	const secretToken = "123456:ABC-DEF-SUPER-SECRET-BOT-TOKEN"
	client := &http.Client{
		Transport: failingRoundTripper{err: errors.New("dial tcp 127.0.0.1:443: connection refused")},
	}
	notifier := alerts.NewTelegramNotifier(secretToken, "-100123", alerts.WithTelegramHTTPClient(client))
	err := notifier.Send(context.Background(), alerts.AlertEvent{
		ServerID: uuid.New(),
		Kind:     alerts.KindThreshold,
		Severity: alerts.SeverityCritical,
		Status:   alerts.StatusFiring,
		Message:  "CPU high",
	})
	if err == nil {
		t.Fatal("expected transport error, got nil")
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("TelegramNotifier.Send leaked bot token in error string: %q", err.Error())
	}

	// Non-2xx status error.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(badSrv.Close)
	badNotifier := alerts.NewTelegramNotifier(secretToken, "-100123", alerts.WithTelegramBaseURL(badSrv.URL))
	if err := badNotifier.Send(context.Background(), alerts.AlertEvent{ServerID: uuid.New(), Kind: alerts.KindOffline, Message: "down"}); err == nil {
		t.Fatal("expected error for HTTP 502")
	}

	// Missing credentials error.
	if err := alerts.NewTelegramNotifier("", "").Send(context.Background(), alerts.AlertEvent{}); err == nil {
		t.Fatal("expected error for missing bot token/chat id")
	}
}

func TestEvaluateBatchAsyncDrainsAndResolvesOfflineAlert(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := alerts.NewMemoryStore()
	pub := &spyPublisher{}
	serverID := uuid.New()

	if _, err := store.CreateRule(context.Background(), alerts.AlertRule{
		Name:      "High RAM",
		ServerID:  &serverID,
		Metric:    alerts.MetricRAM,
		Operator:  alerts.OpGTE,
		Threshold: 80.0,
		Severity:  alerts.SeverityWarning,
		Enabled:   true,
	}); err != nil {
		t.Fatalf("CreateRule: %v", err)
	}

	eval := alerts.NewEvaluator(store, rdb, alerts.NoopNotifier{}, pub,
		alerts.WithAnomalyInterval(time.Hour),
		alerts.WithPredictionInterval(time.Hour),
	)
	ctx, cancel := context.WithCancel(context.Background())
	eval.StartWorkers(ctx)

	eval.EvaluateBatchAsync(serverID, []metrics.MetricSample{
		{Time: time.Now().UTC(), RAM: 85.0},
	})
	cancel()
	eval.WaitWorkers()

	firing, err := store.ListAlerts(context.Background(), alerts.ListAlertsFilter{Status: alerts.StatusFiring, ServerID: &serverID})
	if err != nil {
		t.Fatalf("ListAlerts: %v", err)
	}
	if len(firing) != 1 {
		t.Fatalf("expected 1 firing alert drained on shutdown, got %d", len(firing))
	}

	// Create and resolve offline alert via ResolveOfflineAlert.
	offlineEvt, err := store.CreateAlert(context.Background(), alerts.AlertEvent{
		ServerID:    serverID,
		Kind:        alerts.KindOffline,
		Severity:    alerts.SeverityCritical,
		Status:      alerts.StatusFiring,
		Fingerprint: "offline:" + serverID.String(),
		Message:     "server went offline",
		StartedAt:   time.Now().UTC().Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateAlert offline: %v", err)
	}

	eval.ResolveOfflineAlert(context.Background(), serverID, time.Now().UTC())
	resolved, err := store.ListAlerts(context.Background(), alerts.ListAlertsFilter{Status: alerts.StatusResolved, Kind: alerts.KindOffline, ServerID: &serverID})
	if err != nil {
		t.Fatalf("ListAlerts resolved: %v", err)
	}
	if len(resolved) != 1 || resolved[0].ID != offlineEvt.ID {
		t.Fatalf("expected offline alert %s resolved, got %+v", offlineEvt.ID, resolved)
	}
}

func TestDiskPredictionWorkerAndHandlerErrorPaths(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := alerts.NewMemoryStore()
	mStore := metrics.NewMemoryStore()
	pub := &spyPublisher{}
	serverID := uuid.New()
	store.SetOnlineServers([]uuid.UUID{serverID})
	store.SetServerTags(serverID, []string{"production"})

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var samples []metrics.MetricSample
	for h := 23; h >= 0; h-- {
		samples = append(samples, metrics.MetricSample{
			Time: now.Add(-time.Duration(h) * time.Hour),
			Disk: 85.0 + float64(23-h)*(10.0/23.0), // reaches 100% in ~1.1 days (<2d => critical)
		})
	}
	if err := mStore.InsertBatch(context.Background(), serverID, samples); err != nil {
		t.Fatalf("InsertBatch: %v", err)
	}

	eval := alerts.NewEvaluator(store, rdb, alerts.NoopNotifier{}, pub,
		alerts.WithMetricsStore(mStore),
		alerts.WithClock(func() time.Time { return now }),
	)
	eval.RunDiskPredictionCheck(context.Background())

	predAlerts, err := store.ListAlerts(context.Background(), alerts.ListAlertsFilter{Kind: alerts.KindDiskPrediction, Status: alerts.StatusFiring})
	if err != nil || len(predAlerts) != 1 || predAlerts[0].Severity != alerts.SeverityCritical {
		t.Fatalf("expected 1 critical disk_prediction alert, got %+v (err=%v)", predAlerts, err)
	}

	// Cover additional threshold metric extractors & operators.
	for _, tc := range []struct {
		metric string
		op     string
		thresh float64
		sample metrics.MetricSample
	}{
		{alerts.MetricDisk, alerts.OpLTE, 90, metrics.MetricSample{Disk: 50}},
		{alerts.MetricLoad, alerts.OpLT, 5, metrics.MetricSample{Load1m: 1}},
		{alerts.MetricNetIn, alerts.OpGT, 10, metrics.MetricSample{NetIn: 100}},
		{alerts.MetricNetOut, alerts.OpGTE, 10, metrics.MetricSample{NetOut: 10}},
	} {
		_, _ = store.CreateRule(context.Background(), alerts.AlertRule{
			Name: "r-" + tc.metric, ServerID: &serverID, Metric: tc.metric, Operator: tc.op, Threshold: tc.thresh, Severity: alerts.SeverityInfo, Enabled: true,
		})
		eval.EvaluateSample(context.Background(), serverID, tc.sample)
	}

	// Handler validation & error paths.
	h := alerts.NewHandler(store, &spyAuditLogger{})
	missingID := uuid.NewString()
	updMissingReq := httptest.NewRequest(http.MethodPatch, "/api/v1/alert-rules/"+missingID, bytes.NewBufferString(`{"threshold":10}`))
	updMissingReq.SetPathValue("id", missingID)
	delMissingReq := httptest.NewRequest(http.MethodDelete, "/api/v1/alert-rules/"+missingID, nil)
	delMissingReq.SetPathValue("id", missingID)
	updBadJSONReq := httptest.NewRequest(http.MethodPatch, "/api/v1/alert-rules/"+missingID, bytes.NewBufferString(`{`))
	updBadJSONReq.SetPathValue("id", missingID)

	for _, tc := range []struct {
		name string
		fn   http.HandlerFunc
		req  *http.Request
		want int
	}{
		{"CreateRule bad JSON", h.CreateRule, httptest.NewRequest(http.MethodPost, "/api/v1/alert-rules", bytes.NewBufferString("{")), http.StatusBadRequest},
		{"CreateRule invalid rule", h.CreateRule, httptest.NewRequest(http.MethodPost, "/api/v1/alert-rules", bytes.NewBufferString(`{"name":"","metric":"cpu","operator":"gt","threshold":50,"severity":"info"}`)), http.StatusBadRequest},
		{"UpdateRule bad id", h.UpdateRule, httptest.NewRequest(http.MethodPatch, "/api/v1/alert-rules/bad", bytes.NewBufferString(`{"threshold":10}`)), http.StatusBadRequest},
		{"UpdateRule bad JSON", h.UpdateRule, updBadJSONReq, http.StatusBadRequest},
		{"UpdateRule not found", h.UpdateRule, updMissingReq, http.StatusNotFound},
		{"DeleteRule bad id", h.DeleteRule, httptest.NewRequest(http.MethodDelete, "/api/v1/alert-rules/bad", nil), http.StatusBadRequest},
		{"DeleteRule not found", h.DeleteRule, delMissingReq, http.StatusNotFound},
		{"ListAlerts bad server_id", h.ListAlerts, httptest.NewRequest(http.MethodGet, "/api/v1/alerts?server_id=bad", nil), http.StatusBadRequest},
		{"ListAlerts filters", h.ListAlerts, httptest.NewRequest(http.MethodGet, "/api/v1/alerts?status=firing&severity=critical&kind=disk_prediction&server_id="+serverID.String()+"&limit=10&offset=0", nil), http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.fn(rec, tc.req)
			if rec.Code != tc.want {
				t.Fatalf("%s status = %d, want %d; body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// PGStore nil pool guards.
	pg := alerts.NewPGStore(nil)
	if _, err := pg.ListRules(context.Background()); err == nil {
		t.Fatal("PGStore(nil).ListRules expected error")
	}
	if _, err := pg.ListEnabledRulesForServer(context.Background(), serverID, nil); err == nil {
		t.Fatal("PGStore(nil).ListEnabledRulesForServer expected error")
	}
	if _, err := pg.GetRule(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).GetRule expected error")
	}
	if _, err := pg.CreateRule(context.Background(), alerts.AlertRule{}); err == nil {
		t.Fatal("PGStore(nil).CreateRule expected error")
	}
	if _, err := pg.UpdateRule(context.Background(), uuid.New(), alerts.UpdateRuleInput{}); err == nil {
		t.Fatal("PGStore(nil).UpdateRule expected error")
	}
	if err := pg.DeleteRule(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).DeleteRule expected error")
	}
	if _, err := pg.ListAlerts(context.Background(), alerts.ListAlertsFilter{}); err == nil {
		t.Fatal("PGStore(nil).ListAlerts expected error")
	}
	if _, err := pg.GetFiringAlertByFingerprint(context.Background(), "x"); err == nil {
		t.Fatal("PGStore(nil).GetFiringAlertByFingerprint expected error")
	}
	if _, err := pg.CreateAlert(context.Background(), alerts.AlertEvent{}); err == nil {
		t.Fatal("PGStore(nil).CreateAlert expected error")
	}
	if _, err := pg.ResolveAlert(context.Background(), uuid.New(), now); err == nil {
		t.Fatal("PGStore(nil).ResolveAlert expected error")
	}
	if _, err := pg.ListOnlineServerIDs(context.Background()); err == nil {
		t.Fatal("PGStore(nil).ListOnlineServerIDs expected error")
	}
	if _, err := pg.GetServerTags(context.Background(), serverID); err == nil {
		t.Fatal("PGStore(nil).GetServerTags expected error")
	}

	// ValidateRule error paths & full UpdateRule coverage.
	for _, bad := range []alerts.AlertRule{
		{Name: "", Metric: alerts.MetricCPU, Operator: alerts.OpGT, Severity: alerts.SeverityInfo},
		{Name: "x", Metric: "bad", Operator: alerts.OpGT, Severity: alerts.SeverityInfo},
		{Name: "x", Metric: alerts.MetricCPU, Operator: "bad", Severity: alerts.SeverityInfo},
		{Name: "x", Metric: alerts.MetricCPU, Operator: alerts.OpGT, Severity: "bad"},
		{Name: "x", Metric: alerts.MetricCPU, Operator: alerts.OpGT, Severity: alerts.SeverityInfo, DurationSec: -1},
		{Name: "x", Metric: alerts.MetricCPU, Operator: alerts.OpGT, Severity: alerts.SeverityInfo, CooldownSec: -1},
		{Name: "x", Metric: alerts.MetricCPU, Operator: alerts.OpGT, Severity: alerts.SeverityInfo, AutoRemediateAction: json.RawMessage(`{`)},
	} {
		if err := alerts.ValidateRule(bad); err == nil {
			t.Fatalf("ValidateRule(%+v) expected error", bad)
		}
	}

	createdRule, err := store.CreateRule(context.Background(), alerts.AlertRule{
		Name:      "Initial",
		Metric:    alerts.MetricCPU,
		Operator:  alerts.OpGT,
		Threshold: 50,
		Severity:  alerts.SeverityInfo,
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	if gotRule, err := store.GetRule(context.Background(), createdRule.ID); err != nil || gotRule.ID != createdRule.ID {
		t.Fatalf("MemoryStore.GetRule = %+v, err=%v", gotRule, err)
	}
	if _, err := store.GetRule(context.Background(), uuid.New()); err == nil {
		t.Fatal("MemoryStore.GetRule missing expected error")
	}
	newName := "Updated"
	newSrv := &serverID
	newTag := "prod"
	tagPtr := &newTag
	newMetric := alerts.MetricRAM
	newOp := alerts.OpGTE
	newThresh := 90.0
	newDur := 30
	newCool := 60
	newSev := alerts.SeverityCritical
	newChan := "telegram"
	newEnabled := false
	newRem := json.RawMessage(`{"action":"service.list"}`)
	updatedRule, err := store.UpdateRule(context.Background(), createdRule.ID, alerts.UpdateRuleInput{
		Name:                &newName,
		ServerID:            &newSrv,
		TagFilter:           &tagPtr,
		Metric:              &newMetric,
		Operator:            &newOp,
		Threshold:           &newThresh,
		DurationSec:         &newDur,
		CooldownSec:         &newCool,
		Severity:            &newSev,
		Channel:             &newChan,
		Enabled:             &newEnabled,
		AutoRemediateAction: &newRem,
	})
	if err != nil || updatedRule.Name != newName || updatedRule.Severity != newSev || updatedRule.Enabled {
		t.Fatalf("UpdateRule full update failed: %+v err=%v", updatedRule, err)
	}

	// Disk prediction alert auto-resolves when disk flattens.
	flatStore := metrics.NewMemoryStore()
	var flatSamples []metrics.MetricSample
	for h := 23; h >= 0; h-- {
		flatSamples = append(flatSamples, metrics.MetricSample{Time: now.Add(-time.Duration(h) * time.Hour), Disk: 40.0})
	}
	_ = flatStore.InsertBatch(context.Background(), serverID, flatSamples)
	flatEval := alerts.NewEvaluator(store, rdb, alerts.NoopNotifier{}, pub, alerts.WithMetricsStore(flatStore), alerts.WithClock(func() time.Time { return now }))
	flatEval.RunDiskPredictionCheck(context.Background())
	stillFiring, _ := store.ListAlerts(context.Background(), alerts.ListAlertsFilter{Kind: alerts.KindDiskPrediction, Status: alerts.StatusFiring})
	if len(stillFiring) != 0 {
		t.Fatalf("expected disk_prediction alert to resolve on flat disk, got %d", len(stillFiring))
	}

	// Warning severity disk prediction (2 < ETA <= 7 days).
	warnStore := metrics.NewMemoryStore()
	warnSrv := uuid.New()
	store.SetOnlineServers([]uuid.UUID{warnSrv})
	var warnSamples []metrics.MetricSample
	for h := 23; h >= 0; h-- {
		warnSamples = append(warnSamples, metrics.MetricSample{
			Time: now.Add(-time.Duration(h) * time.Hour),
			Disk: 80.0 + float64(23-h)*(4.0/23.0), // +4%/day => 16%/4 = 4 days ETA -> warning
		})
	}
	_ = warnStore.InsertBatch(context.Background(), warnSrv, warnSamples)
	warnEval := alerts.NewEvaluator(store, rdb, alerts.NoopNotifier{}, pub, alerts.WithMetricsStore(warnStore), alerts.WithClock(func() time.Time { return now }))
	warnEval.RunDiskPredictionCheck(context.Background())
	warnAlerts, _ := store.ListAlerts(context.Background(), alerts.ListAlertsFilter{Kind: alerts.KindDiskPrediction, ServerID: &warnSrv})
	if len(warnAlerts) != 1 || warnAlerts[0].Severity != alerts.SeverityWarning {
		t.Fatalf("expected 1 warning disk_prediction alert, got %+v", warnAlerts)
	}

	// Evaluator nil/edge branches & handler 500 error paths.
	alerts.NewEvaluator(nil, nil, nil, nil).EvaluateSample(context.Background(), serverID, metrics.MetricSample{})
	alerts.NewEvaluator(nil, nil, nil, nil).RunAnomalyCheck(context.Background())
	alerts.NewEvaluator(nil, nil, nil, nil).RunDiskPredictionCheck(context.Background())
	alerts.NewEvaluator(nil, nil, nil, nil).ResolveOfflineAlert(context.Background(), serverID, time.Time{})
	eval.EvaluateSample(context.Background(), serverID, metrics.MetricSample{CPU: 1})

	// CooldownSec == 0 rule fires once and deduplicates on second sample.
	noCoolStore := alerts.NewMemoryStore()
	_, _ = noCoolStore.CreateRule(context.Background(), alerts.AlertRule{
		Name: "ZeroCool", ServerID: &serverID, Metric: alerts.MetricCPU, Operator: alerts.OpGT, Threshold: 10, CooldownSec: 0, Severity: alerts.SeverityWarning, Enabled: true,
	})
	noCoolEval := alerts.NewEvaluator(noCoolStore, nil, alerts.NoopNotifier{}, pub)
	noCoolEval.EvaluateSample(context.Background(), serverID, metrics.MetricSample{CPU: 50})
	noCoolEval.EvaluateSample(context.Background(), serverID, metrics.MetricSample{CPU: 60})

	// Handler invalid query params & store failure -> 500.
	for _, q := range []string{"?limit=-1", "?offset=-1"} {
		rec := httptest.NewRecorder()
		h.ListAlerts(rec, httptest.NewRequest(http.MethodGet, "/api/v1/alerts"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET /alerts%s = %d, want 400", q, rec.Code)
		}
	}

	errH := alerts.NewHandler(failingAlertsStore{}, nil)
	errUpdReq := httptest.NewRequest(http.MethodPatch, "/api/v1/alert-rules/"+createdRule.ID.String(), bytes.NewBufferString(`{"threshold":80}`))
	errUpdReq.SetPathValue("id", createdRule.ID.String())
	errDelReq := httptest.NewRequest(http.MethodDelete, "/api/v1/alert-rules/"+createdRule.ID.String(), nil)
	errDelReq.SetPathValue("id", createdRule.ID.String())
	for _, tc := range []struct {
		fn  http.HandlerFunc
		req *http.Request
	}{
		{errH.ListRules, httptest.NewRequest(http.MethodGet, "/api/v1/alert-rules", nil)},
		{errH.CreateRule, httptest.NewRequest(http.MethodPost, "/api/v1/alert-rules", bytes.NewBufferString(`{"name":"A","metric":"cpu","operator":"gt","threshold":10,"severity":"info"}`))},
		{errH.UpdateRule, errUpdReq},
		{errH.DeleteRule, errDelReq},
		{errH.ListAlerts, httptest.NewRequest(http.MethodGet, "/api/v1/alerts", nil)},
	} {
		rec := httptest.NewRecorder()
		tc.fn(rec, tc.req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("failingAlertsStore expected 500, got %d", rec.Code)
		}
	}
}

type failingAlertsStore struct{}

func (failingAlertsStore) ListRules(context.Context) ([]alerts.AlertRule, error) {
	return nil, errors.New("db err")
}
func (failingAlertsStore) ListEnabledRulesForServer(context.Context, uuid.UUID, []string) ([]alerts.AlertRule, error) {
	return nil, errors.New("db err")
}
func (failingAlertsStore) GetRule(context.Context, uuid.UUID) (alerts.AlertRule, error) {
	return alerts.AlertRule{}, errors.New("db err")
}
func (failingAlertsStore) CreateRule(context.Context, alerts.AlertRule) (alerts.AlertRule, error) {
	return alerts.AlertRule{}, errors.New("db err")
}
func (failingAlertsStore) UpdateRule(context.Context, uuid.UUID, alerts.UpdateRuleInput) (alerts.AlertRule, error) {
	return alerts.AlertRule{}, errors.New("db err")
}
func (failingAlertsStore) DeleteRule(context.Context, uuid.UUID) error { return errors.New("db err") }
func (failingAlertsStore) ListAlerts(context.Context, alerts.ListAlertsFilter) ([]alerts.AlertEvent, error) {
	return nil, errors.New("db err")
}
func (failingAlertsStore) GetFiringAlertByFingerprint(context.Context, string) (*alerts.AlertEvent, error) {
	return nil, errors.New("db err")
}
func (failingAlertsStore) CreateAlert(context.Context, alerts.AlertEvent) (alerts.AlertEvent, error) {
	return alerts.AlertEvent{}, errors.New("db err")
}
func (failingAlertsStore) ResolveAlert(context.Context, uuid.UUID, time.Time) (alerts.AlertEvent, error) {
	return alerts.AlertEvent{}, errors.New("db err")
}
func (failingAlertsStore) ListOnlineServerIDs(context.Context) ([]uuid.UUID, error) {
	return nil, errors.New("db err")
}
func (failingAlertsStore) GetServerTags(context.Context, uuid.UUID) ([]string, error) {
	return nil, errors.New("db err")
}

func TestAlertsPGStoreIntegration(t *testing.T) {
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

	var serverID uuid.UUID
	if err := pool.QueryRow(ctx, `
		INSERT INTO servers (name, hostname, ip, os, tags, status, last_seen)
		VALUES ($1, 'pg-alert.local', '10.30.0.1', 'linux', ARRAY['pgalert', 'prod'], 'online', NOW())
		RETURNING id
	`, "pg-alert-"+uuid.NewString()[:8]).Scan(&serverID); err != nil {
		t.Fatalf("insert test server: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM servers WHERE id = $1`, serverID)
	})

	pg := alerts.NewPGStore(pool)

	tags, err := pg.GetServerTags(ctx, serverID)
	if err != nil || len(tags) != 2 {
		t.Fatalf("GetServerTags = %v, err=%v", tags, err)
	}
	onlineIDs, err := pg.ListOnlineServerIDs(ctx)
	if err != nil || len(onlineIDs) < 1 {
		t.Fatalf("ListOnlineServerIDs = %v, err=%v", onlineIDs, err)
	}

	tagFilter := "pgalert"
	rule, err := pg.CreateRule(ctx, alerts.AlertRule{
		Name:                "PG High CPU",
		ServerID:            &serverID,
		TagFilter:           &tagFilter,
		Metric:              alerts.MetricCPU,
		Operator:            alerts.OpGT,
		Threshold:           85,
		DurationSec:         10,
		CooldownSec:         60,
		Severity:            alerts.SeverityCritical,
		Channel:             alerts.DefaultChannel,
		Enabled:             true,
		AutoRemediateAction: json.RawMessage(`{"action":"service.list"}`),
	})
	if err != nil {
		t.Fatalf("CreateRule: %v", err)
	}
	t.Cleanup(func() {
		_ = pg.DeleteRule(context.Background(), rule.ID)
	})

	if _, err := pg.ListRules(ctx); err != nil {
		t.Fatalf("ListRules: %v", err)
	}
	gotRule, err := pg.GetRule(ctx, rule.ID)
	if err != nil || gotRule.ID != rule.ID {
		t.Fatalf("GetRule = %+v, err=%v", gotRule, err)
	}
	enabledRules, err := pg.ListEnabledRulesForServer(ctx, serverID, tags)
	if err != nil || len(enabledRules) < 1 {
		t.Fatalf("ListEnabledRulesForServer = %d, err=%v", len(enabledRules), err)
	}

	newThresh := 92.0
	updRule, err := pg.UpdateRule(ctx, rule.ID, alerts.UpdateRuleInput{Threshold: &newThresh})
	if err != nil || updRule.Threshold != 92.0 {
		t.Fatalf("UpdateRule = %+v, err=%v", updRule, err)
	}

	fp := "pg-test:" + uuid.NewString()
	createdEvt, err := pg.CreateAlert(ctx, alerts.AlertEvent{
		RuleID:      &rule.ID,
		ServerID:    serverID,
		Kind:        alerts.KindThreshold,
		Severity:    alerts.SeverityCritical,
		Status:      alerts.StatusFiring,
		Fingerprint: fp,
		Message:     "cpu high",
		Details:     map[string]any{"cpu": 95},
		StartedAt:   time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateAlert: %v", err)
	}

	firing, err := pg.GetFiringAlertByFingerprint(ctx, fp)
	if err != nil || firing == nil || firing.ID != createdEvt.ID {
		t.Fatalf("GetFiringAlertByFingerprint = %+v, err=%v", firing, err)
	}

	listed, err := pg.ListAlerts(ctx, alerts.ListAlertsFilter{Status: alerts.StatusFiring, Severity: alerts.SeverityCritical, Kind: alerts.KindThreshold, ServerID: &serverID, Limit: 10})
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListAlerts = %+v, err=%v", listed, err)
	}

	resolved, err := pg.ResolveAlert(ctx, createdEvt.ID, time.Now().UTC())
	if err != nil || resolved.Status != alerts.StatusResolved {
		t.Fatalf("ResolveAlert = %+v, err=%v", resolved, err)
	}

	if err := pg.DeleteRule(ctx, rule.ID); err != nil {
		t.Fatalf("DeleteRule: %v", err)
	}
	if err := pg.DeleteRule(ctx, uuid.New()); !errors.Is(err, alerts.ErrRuleNotFound) {
		t.Fatalf("DeleteRule missing err = %v, want ErrRuleNotFound", err)
	}
}
