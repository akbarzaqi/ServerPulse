package alerts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/ws"
)

const (
	defaultAnomalyInterval    = 60 * time.Second
	defaultPredictionInterval = 15 * time.Minute
	defaultAnomalyCooldown    = 5 * time.Minute
	defaultPredictionCooldown = 1 * time.Hour
	diskPredictionAlertDays   = 7.0
	diskPredictionCritDays    = 2.0
	defaultEvalWorkers        = 4
	defaultEvalShardCap       = 256
	defaultEvalTimeout        = 10 * time.Second
)

type evalBatchJob struct {
	serverID uuid.UUID
	samples  []metrics.MetricSample
}

// RemediationTrigger dispatches automated remediation tasks when a rule with auto_remediate_action fires.
type RemediationTrigger interface {
	Trigger(ctx context.Context, serverID uuid.UUID, rule AlertRule) error
}

// EvaluatorOption configures an Evaluator.
type EvaluatorOption func(*Evaluator)

// WithRemediationTrigger attaches a RemediationTrigger invoked when rules with auto_remediate_action fire.
func WithRemediationTrigger(trigger RemediationTrigger) EvaluatorOption {
	return func(e *Evaluator) {
		e.remediation = trigger
	}
}

// WithMetricsStore attaches a metrics.Store used by the anomaly and disk prediction background workers.
func WithMetricsStore(ms metrics.Store) EvaluatorOption {
	return func(e *Evaluator) {
		e.metricsStore = ms
	}
}

// WithClock overrides the clock used for timestamps and worker windows.
func WithClock(now func() time.Time) EvaluatorOption {
	return func(e *Evaluator) {
		if now != nil {
			e.now = now
		}
	}
}

// WithAnomalyInterval overrides the background anomaly worker tick interval (default 60s).
func WithAnomalyInterval(d time.Duration) EvaluatorOption {
	return func(e *Evaluator) {
		if d > 0 {
			e.anomalyInterval = d
		}
	}
}

// WithPredictionInterval overrides the background disk prediction worker tick interval (default 15m).
func WithPredictionInterval(d time.Duration) EvaluatorOption {
	return func(e *Evaluator) {
		if d > 0 {
			e.predictionInterval = d
		}
	}
}

// Evaluator evaluates threshold rules on incoming metrics and runs periodic anomaly & disk prediction workers.
type Evaluator struct {
	store              Store
	rdb                *redis.Client
	notifier           Notifier
	hub                ws.Publisher
	remediation        RemediationTrigger
	metricsStore       metrics.Store
	now                func() time.Time
	anomalyInterval    time.Duration
	predictionInterval time.Duration
	evalShards         []chan evalBatchJob

	wg sync.WaitGroup
}

// NewEvaluator creates a new alert Evaluator.
func NewEvaluator(store Store, rdb *redis.Client, notifier Notifier, hub ws.Publisher, opts ...EvaluatorOption) *Evaluator {
	if notifier == nil {
		notifier = NoopNotifier{}
	}
	shards := make([]chan evalBatchJob, defaultEvalWorkers)
	for i := range shards {
		shards[i] = make(chan evalBatchJob, defaultEvalShardCap)
	}
	e := &Evaluator{
		store:              store,
		rdb:                rdb,
		notifier:           notifier,
		hub:                hub,
		now:                func() time.Time { return time.Now().UTC() },
		anomalyInterval:    defaultAnomalyInterval,
		predictionInterval: defaultPredictionInterval,
		evalShards:         shards,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// EvaluateBatchAsync enqueues a metric batch for asynchronous threshold evaluation
// on a sharded worker pool, preserving per-server sample ordering without blocking HTTP ingest.
func (e *Evaluator) EvaluateBatchAsync(serverID uuid.UUID, samples []metrics.MetricSample) {
	if len(samples) == 0 || len(e.evalShards) == 0 {
		return
	}
	cp := make([]metrics.MetricSample, len(samples))
	copy(cp, samples)
	shard := e.evalShards[int(serverID[0])%len(e.evalShards)]
	select {
	case shard <- evalBatchJob{serverID: serverID, samples: cp}:
	default:
		slog.Warn("alerts evaluator: async queue full, dropping batch", "server_id", serverID, "samples", len(cp))
	}
}

// ResolveOfflineAlert resolves any active offline alert for serverID when it reconnects.
func (e *Evaluator) ResolveOfflineAlert(ctx context.Context, serverID uuid.UUID, ts time.Time) {
	if e.store == nil {
		return
	}
	if ts.IsZero() {
		ts = e.now().UTC()
	}
	e.resolveIfFiring(ctx, serverID, fmt.Sprintf("offline:%s", serverID), ts)
}

func (e *Evaluator) evalBatchDetached(job evalBatchJob) {
	evalCtx, cancel := context.WithTimeout(context.Background(), defaultEvalTimeout)
	defer cancel()
	for _, sm := range job.samples {
		e.EvaluateSample(evalCtx, job.serverID, sm)
	}
}

// EvaluateSample evaluates all enabled threshold rules matching serverID against sample.
func (e *Evaluator) EvaluateSample(ctx context.Context, serverID uuid.UUID, sample metrics.MetricSample) {
	if e.store == nil {
		return
	}

	tags, err := e.store.GetServerTags(ctx, serverID)
	if err != nil {
		slog.ErrorContext(ctx, "alerts evaluator: failed to load server tags", "server_id", serverID, "error", err)
	}

	rules, err := e.store.ListEnabledRulesForServer(ctx, serverID, tags)
	if err != nil {
		slog.ErrorContext(ctx, "alerts evaluator: failed to list enabled rules", "server_id", serverID, "error", err)
		return
	}

	ts := sample.Time.UTC()
	if ts.IsZero() {
		ts = e.now().UTC()
	}

	for _, rule := range rules {
		val, ok := extractMetricValue(sample, rule.Metric)
		if !ok {
			continue
		}
		e.evaluateRule(ctx, serverID, rule, val, ts)
	}
}

func (e *Evaluator) evaluateRule(ctx context.Context, serverID uuid.UUID, rule AlertRule, val float64, ts time.Time) {
	breachKey := fmt.Sprintf("alert:breach:%s:%s", rule.ID, serverID)
	fingerprint := fmt.Sprintf("threshold:%s:%s", rule.ID, serverID)
	cooldownKey := fmt.Sprintf("alert:cooldown:%s", fingerprint)

	breaching := matchesCondition(val, rule.Operator, rule.Threshold)
	if !breaching {
		if e.rdb != nil {
			if err := e.rdb.Del(ctx, breachKey).Err(); err != nil {
				slog.ErrorContext(ctx, "alerts evaluator: failed to clear breach key", "key", breachKey, "error", err)
			}
		}
		e.resolveIfFiring(ctx, serverID, fingerprint, ts)
		return
	}

	// Track continuous breach duration in Redis.
	if rule.DurationSec > 0 && e.rdb != nil {
		rawFirst, err := e.rdb.Get(ctx, breachKey).Result()
		if errors.Is(err, redis.Nil) {
			ttl := maxDuration(24*time.Hour, time.Duration(rule.DurationSec*2)*time.Second)
			if setErr := e.rdb.Set(ctx, breachKey, strconv.FormatInt(ts.Unix(), 10), ttl).Err(); setErr != nil {
				slog.ErrorContext(ctx, "alerts evaluator: failed to set breach key", "key", breachKey, "error", setErr)
			}
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to read breach key", "key", breachKey, "error", err)
			return
		}
		firstUnix, parseErr := strconv.ParseInt(rawFirst, 10, 64)
		if parseErr != nil {
			slog.ErrorContext(ctx, "alerts evaluator: invalid breach timestamp", "key", breachKey, "value", rawFirst, "error", parseErr)
			return
		}
		if ts.Unix()-firstUnix < int64(rule.DurationSec) {
			return
		}
	}

	// Enforce deduplication and cooldown in Redis.
	if rule.CooldownSec > 0 && e.rdb != nil {
		acquired, err := e.rdb.SetNX(ctx, cooldownKey, "1", time.Duration(rule.CooldownSec)*time.Second).Result()
		if err != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to acquire cooldown key", "key", cooldownKey, "error", err)
			return
		}
		if !acquired {
			return
		}
	} else {
		existing, err := e.store.GetFiringAlertByFingerprint(ctx, fingerprint)
		if err != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to check firing alert", "fingerprint", fingerprint, "error", err)
			return
		}
		if existing != nil {
			return
		}
	}

	existing, err := e.store.GetFiringAlertByFingerprint(ctx, fingerprint)
	if err != nil {
		slog.ErrorContext(ctx, "alerts evaluator: failed to check existing firing alert", "fingerprint", fingerprint, "error", err)
		return
	}

	var evt AlertEvent
	if existing != nil {
		evt = *existing
	} else {
		ruleID := rule.ID
		msg := fmt.Sprintf("Rule %q breached: %s=%.2f (%s %.2f)", rule.Name, rule.Metric, val, rule.Operator, rule.Threshold)
		created, createErr := e.store.CreateAlert(ctx, AlertEvent{
			RuleID:      &ruleID,
			ServerID:    serverID,
			Kind:        KindThreshold,
			Severity:    rule.Severity,
			Status:      StatusFiring,
			Fingerprint: fingerprint,
			Message:     msg,
			Details: map[string]any{
				"rule_name": rule.Name,
				"metric":    rule.Metric,
				"operator":  rule.Operator,
				"threshold": rule.Threshold,
				"value":     val,
			},
			StartedAt: ts,
		})
		if createErr != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to create alert", "rule_id", rule.ID, "server_id", serverID, "error", createErr)
			return
		}
		evt = created
	}

	e.emitNotificationAndWS(ctx, serverID, evt, ts)

	if hasAutoRemediation(rule) && e.remediation != nil {
		if err := e.remediation.Trigger(ctx, serverID, rule); err != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to trigger auto-remediation", "rule_id", rule.ID, "server_id", serverID, "error", err)
		}
	}
}

func (e *Evaluator) resolveIfFiring(ctx context.Context, serverID uuid.UUID, fingerprint string, ts time.Time) {
	firing, err := e.store.GetFiringAlertByFingerprint(ctx, fingerprint)
	if err != nil {
		slog.ErrorContext(ctx, "alerts evaluator: failed to look up firing alert", "fingerprint", fingerprint, "error", err)
		return
	}
	if firing == nil {
		return
	}
	resolved, err := e.store.ResolveAlert(ctx, firing.ID, ts)
	if err != nil {
		slog.ErrorContext(ctx, "alerts evaluator: failed to resolve alert", "alert_id", firing.ID, "error", err)
		return
	}
	e.emitNotificationAndWS(ctx, serverID, resolved, ts)
}

func (e *Evaluator) emitNotificationAndWS(ctx context.Context, serverID uuid.UUID, evt AlertEvent, ts time.Time) {
	if e.notifier != nil {
		if err := e.notifier.Send(ctx, evt); err != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to send notification", "alert_id", evt.ID, "server_id", serverID, "error", err)
		}
	}
	if e.hub != nil {
		if err := e.hub.Publish(ctx, ws.Event{
			Type:      "alert.event",
			ServerID:  serverID.String(),
			Timestamp: ts,
			Payload:   evt,
		}); err != nil {
			slog.ErrorContext(ctx, "alerts evaluator: failed to publish ws alert.event", "alert_id", evt.ID, "server_id", serverID, "error", err)
		}
	}
}

// StartWorkers launches the async batch evaluation workers, 60s anomaly detection loop,
// and 15m disk prediction loop. All loops stop cleanly and drain queued batches when ctx is canceled.
func (e *Evaluator) StartWorkers(ctx context.Context) {
	for _, shard := range e.evalShards {
		e.wg.Add(1)
		go func(ch <-chan evalBatchJob) {
			defer e.wg.Done()
			for {
				select {
				case <-ctx.Done():
					for {
						select {
						case job := <-ch:
							e.evalBatchDetached(job)
						default:
							return
						}
					}
				case job := <-ch:
					e.evalBatchDetached(job)
				}
			}
		}(shard)
	}

	e.wg.Add(2)

	go func() {
		defer e.wg.Done()
		ticker := time.NewTicker(e.anomalyInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.RunAnomalyCheck(ctx)
			}
		}
	}()

	go func() {
		defer e.wg.Done()
		ticker := time.NewTicker(e.predictionInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.RunDiskPredictionCheck(ctx)
			}
		}
	}()
}

// WaitWorkers blocks until all goroutines started by StartWorkers have exited.
func (e *Evaluator) WaitWorkers() {
	e.wg.Wait()
}

// RunAnomalyCheck runs a single anomaly detection pass across all online servers.
func (e *Evaluator) RunAnomalyCheck(ctx context.Context) {
	if e.store == nil || e.metricsStore == nil {
		return
	}
	serverIDs, err := e.store.ListOnlineServerIDs(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "alerts anomaly worker: failed to list online servers", "error", err)
		return
	}

	now := e.now().UTC()
	since := now.Add(-1 * time.Hour)

	for _, serverID := range serverIDs {
		points, err := e.metricsStore.QueryAggregated(ctx, serverID, since)
		if err != nil {
			slog.ErrorContext(ctx, "alerts anomaly worker: failed to query metrics", "server_id", serverID, "error", err)
			continue
		}
		if len(points) < AnomalyMinBaselinePoints+1 {
			continue
		}

		baselinePts := points[:len(points)-1]
		currentPt := points[len(points)-1]

		cpuBase := make([]float64, len(baselinePts))
		ramBase := make([]float64, len(baselinePts))
		loadBase := make([]float64, len(baselinePts))
		for i, pt := range baselinePts {
			cpuBase[i] = pt.CPU
			ramBase[i] = pt.RAM
			loadBase[i] = pt.Load1m
		}

		e.handleAnomalyMetric(ctx, serverID, MetricCPU, cpuBase, currentPt.CPU, AnomalyMinFloorCPURAM, now)
		e.handleAnomalyMetric(ctx, serverID, MetricRAM, ramBase, currentPt.RAM, AnomalyMinFloorCPURAM, now)
		e.handleAnomalyMetric(ctx, serverID, MetricLoad, loadBase, currentPt.Load1m, AnomalyMinFloorLoad, now)
	}
}

func (e *Evaluator) handleAnomalyMetric(ctx context.Context, serverID uuid.UUID, metricName string, baseline []float64, current float64, minFloor float64, ts time.Time) {
	fingerprint := fmt.Sprintf("anomaly:%s:%s", metricName, serverID)
	isAnomaly, zScore := DetectAnomaly(baseline, current, minFloor)
	if !isAnomaly {
		e.resolveIfFiring(ctx, serverID, fingerprint, ts)
		return
	}

	if !e.acquireWorkerCooldown(ctx, fingerprint, defaultAnomalyCooldown) {
		return
	}

	if math.IsInf(zScore, 0) || math.IsNaN(zScore) {
		zScore = AnomalyFlatBaselineZScore
	}

	existing, err := e.store.GetFiringAlertByFingerprint(ctx, fingerprint)
	if err != nil {
		slog.ErrorContext(ctx, "alerts anomaly worker: failed to check firing alert", "fingerprint", fingerprint, "error", err)
		return
	}
	var evt AlertEvent
	if existing != nil {
		evt = *existing
	} else {
		created, createErr := e.store.CreateAlert(ctx, AlertEvent{
			ServerID:    serverID,
			Kind:        KindAnomaly,
			Severity:    SeverityWarning,
			Status:      StatusFiring,
			Fingerprint: fingerprint,
			Message:     fmt.Sprintf("Anomaly detected on %s: current=%.2f (z-score=%.2f)", metricName, current, zScore),
			Details: map[string]any{
				"metric":  metricName,
				"current": current,
				"z_score": zScore,
			},
			StartedAt: ts,
		})
		if createErr != nil {
			slog.ErrorContext(ctx, "alerts anomaly worker: failed to create alert", "server_id", serverID, "error", createErr)
			return
		}
		evt = created
	}
	e.emitNotificationAndWS(ctx, serverID, evt, ts)
}

// RunDiskPredictionCheck runs a single OLS disk exhaustion prediction pass across all online servers.
func (e *Evaluator) RunDiskPredictionCheck(ctx context.Context) {
	if e.store == nil || e.metricsStore == nil {
		return
	}
	serverIDs, err := e.store.ListOnlineServerIDs(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "alerts disk prediction worker: failed to list online servers", "error", err)
		return
	}

	now := e.now().UTC()
	since := now.Add(-24 * time.Hour)

	for _, serverID := range serverIDs {
		points, err := e.metricsStore.QueryAggregated(ctx, serverID, since)
		if err != nil {
			slog.ErrorContext(ctx, "alerts disk prediction worker: failed to query metrics", "server_id", serverID, "error", err)
			continue
		}
		diskPts := make([]DiskPoint, len(points))
		for i, pt := range points {
			diskPts[i] = DiskPoint{Time: pt.Time, DiskPercent: pt.Disk}
		}

		fingerprint := fmt.Sprintf("disk_prediction:%s", serverID)
		etaDays, slopePerDay := PredictDiskExhaustion(diskPts)
		if etaDays == nil || *etaDays > diskPredictionAlertDays {
			e.resolveIfFiring(ctx, serverID, fingerprint, now)
			continue
		}

		if !e.acquireWorkerCooldown(ctx, fingerprint, defaultPredictionCooldown) {
			continue
		}

		severity := SeverityWarning
		if *etaDays <= diskPredictionCritDays {
			severity = SeverityCritical
		}

		existing, err := e.store.GetFiringAlertByFingerprint(ctx, fingerprint)
		if err != nil {
			slog.ErrorContext(ctx, "alerts disk prediction worker: failed to check firing alert", "fingerprint", fingerprint, "error", err)
			continue
		}
		var evt AlertEvent
		if existing != nil {
			evt = *existing
		} else {
			created, createErr := e.store.CreateAlert(ctx, AlertEvent{
				ServerID:    serverID,
				Kind:        KindDiskPrediction,
				Severity:    severity,
				Status:      StatusFiring,
				Fingerprint: fingerprint,
				Message:     fmt.Sprintf("Disk predicted to reach 100%% in %.2f days (slope=%.2f%%/day)", *etaDays, slopePerDay),
				Details: map[string]any{
					"eta_days":      *etaDays,
					"slope_per_day": slopePerDay,
				},
				StartedAt: now,
			})
			if createErr != nil {
				slog.ErrorContext(ctx, "alerts disk prediction worker: failed to create alert", "server_id", serverID, "error", createErr)
				continue
			}
			evt = created
		}
		e.emitNotificationAndWS(ctx, serverID, evt, now)
	}
}

func (e *Evaluator) acquireWorkerCooldown(ctx context.Context, fingerprint string, cooldown time.Duration) bool {
	if e.rdb == nil {
		return true
	}
	cooldownKey := fmt.Sprintf("alert:cooldown:%s", fingerprint)
	acquired, err := e.rdb.SetNX(ctx, cooldownKey, "1", cooldown).Result()
	if err != nil {
		slog.ErrorContext(ctx, "alerts worker: failed to acquire cooldown key", "key", cooldownKey, "error", err)
		return false
	}
	return acquired
}

func extractMetricValue(sample metrics.MetricSample, metric string) (float64, bool) {
	switch metric {
	case MetricCPU:
		return sample.CPU, true
	case MetricRAM:
		return sample.RAM, true
	case MetricDisk:
		return sample.Disk, true
	case MetricLoad:
		return sample.Load1m, true
	case MetricNetIn:
		return float64(sample.NetIn), true
	case MetricNetOut:
		return float64(sample.NetOut), true
	default:
		return 0, false
	}
}

func matchesCondition(val float64, op string, threshold float64) bool {
	switch op {
	case OpGT:
		return val > threshold
	case OpGTE:
		return val >= threshold
	case OpLT:
		return val < threshold
	case OpLTE:
		return val <= threshold
	default:
		return false
	}
}

func hasAutoRemediation(rule AlertRule) bool {
	trimmed := strings.TrimSpace(string(rule.AutoRemediateAction))
	return trimmed != "" && trimmed != "null" && trimmed != "{}"
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}
