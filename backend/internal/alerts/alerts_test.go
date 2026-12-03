package alerts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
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
}
