package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	MetricCPU    = "cpu"
	MetricRAM    = "ram"
	MetricDisk   = "disk"
	MetricLoad   = "load"
	MetricNetIn  = "net_in"
	MetricNetOut = "net_out"

	OpGT  = "gt"
	OpGTE = "gte"
	OpLT  = "lt"
	OpLTE = "lte"

	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"

	KindThreshold      = "threshold"
	KindAnomaly        = "anomaly"
	KindDiskPrediction = "disk_prediction"
	KindOffline        = "offline"

	StatusFiring   = "firing"
	StatusResolved = "resolved"

	DefaultChannel     = "telegram"
	DefaultCooldownSec = 300
	defaultAlertsLimit = 100
	maxAlertsLimit     = 500
)

var (
	ErrRuleNotFound  = errors.New("alert rule not found")
	ErrAlertNotFound = errors.New("alert not found")
	ErrInvalidInput  = errors.New("invalid alert rule input")
)

// AlertRule defines a threshold-based alerting rule stored in alert_rules.
type AlertRule struct {
	ID                  uuid.UUID       `json:"id"`
	Name                string          `json:"name"`
	ServerID            *uuid.UUID      `json:"server_id,omitempty"`
	TagFilter           *string         `json:"tag_filter,omitempty"`
	Metric              string          `json:"metric"`
	Operator            string          `json:"operator"`
	Threshold           float64         `json:"threshold"`
	DurationSec         int             `json:"duration_sec"`
	CooldownSec         int             `json:"cooldown_sec"`
	Severity            string          `json:"severity"`
	Channel             string          `json:"channel"`
	Enabled             bool            `json:"enabled"`
	AutoRemediateAction json.RawMessage `json:"auto_remediate_action,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
}

// UpdateRuleInput holds optional fields for patching an existing AlertRule.
type UpdateRuleInput struct {
	Name                *string          `json:"name,omitempty"`
	ServerID            **uuid.UUID      `json:"server_id,omitempty"`
	TagFilter           **string         `json:"tag_filter,omitempty"`
	Metric              *string          `json:"metric,omitempty"`
	Operator            *string          `json:"operator,omitempty"`
	Threshold           *float64         `json:"threshold,omitempty"`
	DurationSec         *int             `json:"duration_sec,omitempty"`
	CooldownSec         *int             `json:"cooldown_sec,omitempty"`
	Severity            *string          `json:"severity,omitempty"`
	Channel             *string          `json:"channel,omitempty"`
	Enabled             *bool            `json:"enabled,omitempty"`
	AutoRemediateAction *json.RawMessage `json:"auto_remediate_action,omitempty"`
}

// AlertEvent represents a firing or resolved alert stored in alerts and broadcast via WS/Telegram.
type AlertEvent struct {
	ID          uuid.UUID      `json:"id"`
	RuleID      *uuid.UUID     `json:"rule_id,omitempty"`
	ServerID    uuid.UUID      `json:"server_id"`
	Kind        string         `json:"kind"`
	Severity    string         `json:"severity"`
	Status      string         `json:"status"`
	Fingerprint string         `json:"fingerprint"`
	Message     string         `json:"message"`
	Details     map[string]any `json:"details"`
	StartedAt   time.Time      `json:"started_at"`
	ResolvedAt  *time.Time     `json:"resolved_at,omitempty"`
}

// ListAlertsFilter specifies optional filters for querying alerts.
type ListAlertsFilter struct {
	Status   string
	Severity string
	Kind     string
	ServerID *uuid.UUID
	Limit    int
	Offset   int
}

// Store defines persistence operations for alert rules and alert events.
type Store interface {
	ListRules(ctx context.Context) ([]AlertRule, error)
	ListEnabledRulesForServer(ctx context.Context, serverID uuid.UUID, serverTags []string) ([]AlertRule, error)
	GetRule(ctx context.Context, id uuid.UUID) (AlertRule, error)
	CreateRule(ctx context.Context, rule AlertRule) (AlertRule, error)
	UpdateRule(ctx context.Context, id uuid.UUID, input UpdateRuleInput) (AlertRule, error)
	DeleteRule(ctx context.Context, id uuid.UUID) error

	ListAlerts(ctx context.Context, filter ListAlertsFilter) ([]AlertEvent, error)
	GetFiringAlertByFingerprint(ctx context.Context, fingerprint string) (*AlertEvent, error)
	CreateAlert(ctx context.Context, evt AlertEvent) (AlertEvent, error)
	ResolveAlert(ctx context.Context, id uuid.UUID, resolvedAt time.Time) (AlertEvent, error)

	ListOnlineServerIDs(ctx context.Context) ([]uuid.UUID, error)
	GetServerTags(ctx context.Context, serverID uuid.UUID) ([]string, error)
}

// ValidateRule validates rule fields against database CHECK constraints.
func ValidateRule(rule AlertRule) error {
	if strings.TrimSpace(rule.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	switch rule.Metric {
	case MetricCPU, MetricRAM, MetricDisk, MetricLoad, MetricNetIn, MetricNetOut:
	default:
		return fmt.Errorf("%w: unsupported metric %q", ErrInvalidInput, rule.Metric)
	}
	switch rule.Operator {
	case OpGT, OpGTE, OpLT, OpLTE:
	default:
		return fmt.Errorf("%w: unsupported operator %q", ErrInvalidInput, rule.Operator)
	}
	switch rule.Severity {
	case SeverityInfo, SeverityWarning, SeverityCritical:
	default:
		return fmt.Errorf("%w: unsupported severity %q", ErrInvalidInput, rule.Severity)
	}
	if rule.DurationSec < 0 {
		return fmt.Errorf("%w: duration_sec must be non-negative", ErrInvalidInput)
	}
	if rule.CooldownSec < 0 {
		return fmt.Errorf("%w: cooldown_sec must be non-negative", ErrInvalidInput)
	}
	if len(rule.AutoRemediateAction) > 0 && !json.Valid(rule.AutoRemediateAction) {
		return fmt.Errorf("%w: auto_remediate_action must be valid JSON", ErrInvalidInput)
	}
	return nil
}

// PGStore is a PostgreSQL-backed implementation of Store.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore creates a new PostgreSQL alerts store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (s *PGStore) ListRules(ctx context.Context) ([]AlertRule, error) {
	if s.pool == nil {
		return nil, errors.New("alerts store: nil database pool")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, server_id, tag_filter, metric, operator, threshold,
		       duration_sec, cooldown_sec, severity, channel, enabled,
		       auto_remediate_action, created_at
		FROM alert_rules
		ORDER BY created_at DESC, id DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("alerts store: list rules: %w", err)
	}
	defer rows.Close()
	return scanRules(rows)
}

func (s *PGStore) ListEnabledRulesForServer(ctx context.Context, serverID uuid.UUID, serverTags []string) ([]AlertRule, error) {
	if s.pool == nil {
		return nil, errors.New("alerts store: nil database pool")
	}
	if serverTags == nil {
		serverTags = []string{}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, server_id, tag_filter, metric, operator, threshold,
		       duration_sec, cooldown_sec, severity, channel, enabled,
		       auto_remediate_action, created_at
		FROM alert_rules
		WHERE enabled = TRUE
		  AND (server_id IS NULL OR server_id = $1)
		  AND (tag_filter IS NULL OR tag_filter = '' OR tag_filter = ANY($2))
		ORDER BY created_at ASC
	`, serverID, serverTags)
	if err != nil {
		return nil, fmt.Errorf("alerts store: list enabled rules: %w", err)
	}
	defer rows.Close()
	return scanRules(rows)
}

func (s *PGStore) GetRule(ctx context.Context, id uuid.UUID) (AlertRule, error) {
	if s.pool == nil {
		return AlertRule{}, errors.New("alerts store: nil database pool")
	}
	var (
		r         AlertRule
		rawAction []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, server_id, tag_filter, metric, operator, threshold,
		       duration_sec, cooldown_sec, severity, channel, enabled,
		       auto_remediate_action, created_at
		FROM alert_rules
		WHERE id = $1
	`, id).Scan(
		&r.ID, &r.Name, &r.ServerID, &r.TagFilter, &r.Metric, &r.Operator, &r.Threshold,
		&r.DurationSec, &r.CooldownSec, &r.Severity, &r.Channel, &r.Enabled,
		&rawAction, &r.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AlertRule{}, ErrRuleNotFound
		}
		return AlertRule{}, fmt.Errorf("alerts store: get rule: %w", err)
	}
	if len(rawAction) > 0 {
		r.AutoRemediateAction = json.RawMessage(rawAction)
	}
	return r, nil
}

func (s *PGStore) CreateRule(ctx context.Context, rule AlertRule) (AlertRule, error) {
	if s.pool == nil {
		return AlertRule{}, errors.New("alerts store: nil database pool")
	}
	rule.Name = strings.TrimSpace(rule.Name)
	if strings.TrimSpace(rule.Channel) == "" {
		rule.Channel = DefaultChannel
	}
	if err := ValidateRule(rule); err != nil {
		return AlertRule{}, err
	}
	var actionArg any
	if len(rule.AutoRemediateAction) > 0 && string(bytesTrim(rule.AutoRemediateAction)) != "null" {
		actionArg = []byte(rule.AutoRemediateAction)
	}
	var (
		created   AlertRule
		rawAction []byte
	)
	err := s.pool.QueryRow(ctx, `
		INSERT INTO alert_rules (
			name, server_id, tag_filter, metric, operator, threshold,
			duration_sec, cooldown_sec, severity, channel, enabled, auto_remediate_action
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id, name, server_id, tag_filter, metric, operator, threshold,
		          duration_sec, cooldown_sec, severity, channel, enabled,
		          auto_remediate_action, created_at
	`, rule.Name, rule.ServerID, rule.TagFilter, rule.Metric, rule.Operator, rule.Threshold,
		rule.DurationSec, rule.CooldownSec, rule.Severity, rule.Channel, rule.Enabled, actionArg,
	).Scan(
		&created.ID, &created.Name, &created.ServerID, &created.TagFilter,
		&created.Metric, &created.Operator, &created.Threshold,
		&created.DurationSec, &created.CooldownSec, &created.Severity,
		&created.Channel, &created.Enabled, &rawAction, &created.CreatedAt,
	)
	if err != nil {
		return AlertRule{}, fmt.Errorf("alerts store: create rule: %w", err)
	}
	if len(rawAction) > 0 {
		created.AutoRemediateAction = json.RawMessage(rawAction)
	}
	return created, nil
}

func (s *PGStore) UpdateRule(ctx context.Context, id uuid.UUID, input UpdateRuleInput) (AlertRule, error) {
	current, err := s.GetRule(ctx, id)
	if err != nil {
		return AlertRule{}, err
	}
	merged, err := applyRuleUpdate(current, input)
	if err != nil {
		return AlertRule{}, err
	}
	var actionArg any
	if len(merged.AutoRemediateAction) > 0 && string(bytesTrim(merged.AutoRemediateAction)) != "null" {
		actionArg = []byte(merged.AutoRemediateAction)
	}
	var (
		updated   AlertRule
		rawAction []byte
	)
	err = s.pool.QueryRow(ctx, `
		UPDATE alert_rules
		SET name = $2,
		    server_id = $3,
		    tag_filter = $4,
		    metric = $5,
		    operator = $6,
		    threshold = $7,
		    duration_sec = $8,
		    cooldown_sec = $9,
		    severity = $10,
		    channel = $11,
		    enabled = $12,
		    auto_remediate_action = $13
		WHERE id = $1
		RETURNING id, name, server_id, tag_filter, metric, operator, threshold,
		          duration_sec, cooldown_sec, severity, channel, enabled,
		          auto_remediate_action, created_at
	`, id, merged.Name, merged.ServerID, merged.TagFilter, merged.Metric, merged.Operator,
		merged.Threshold, merged.DurationSec, merged.CooldownSec, merged.Severity,
		merged.Channel, merged.Enabled, actionArg,
	).Scan(
		&updated.ID, &updated.Name, &updated.ServerID, &updated.TagFilter,
		&updated.Metric, &updated.Operator, &updated.Threshold,
		&updated.DurationSec, &updated.CooldownSec, &updated.Severity,
		&updated.Channel, &updated.Enabled, &rawAction, &updated.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AlertRule{}, ErrRuleNotFound
		}
		return AlertRule{}, fmt.Errorf("alerts store: update rule: %w", err)
	}
	if len(rawAction) > 0 {
		updated.AutoRemediateAction = json.RawMessage(rawAction)
	}
	return updated, nil
}

func (s *PGStore) DeleteRule(ctx context.Context, id uuid.UUID) error {
	if s.pool == nil {
		return errors.New("alerts store: nil database pool")
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM alert_rules WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("alerts store: delete rule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRuleNotFound
	}
	return nil
}

func (s *PGStore) ListAlerts(ctx context.Context, filter ListAlertsFilter) ([]AlertEvent, error) {
	if s.pool == nil {
		return nil, errors.New("alerts store: nil database pool")
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultAlertsLimit
	}
	if limit > maxAlertsLimit {
		limit = maxAlertsLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	var (
		clauses []string
		args    []any
		argIdx  = 1
	)
	if st := strings.TrimSpace(filter.Status); st != "" {
		clauses = append(clauses, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, st)
		argIdx++
	}
	if sev := strings.TrimSpace(filter.Severity); sev != "" {
		clauses = append(clauses, fmt.Sprintf("severity = $%d", argIdx))
		args = append(args, sev)
		argIdx++
	}
	if k := strings.TrimSpace(filter.Kind); k != "" {
		clauses = append(clauses, fmt.Sprintf("kind = $%d", argIdx))
		args = append(args, k)
		argIdx++
	}
	if filter.ServerID != nil {
		clauses = append(clauses, fmt.Sprintf("server_id = $%d", argIdx))
		args = append(args, *filter.ServerID)
		argIdx++
	}

	query := `
		SELECT id, rule_id, server_id, kind, severity, status, fingerprint,
		       message, details, started_at, resolved_at
		FROM alerts`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY started_at DESC, id DESC LIMIT $%d OFFSET $%d", argIdx, argIdx+1)
	args = append(args, limit, offset)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("alerts store: list alerts: %w", err)
	}
	defer rows.Close()

	events := make([]AlertEvent, 0)
	for rows.Next() {
		evt, err := scanAlertRow(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, evt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts store: alert rows: %w", err)
	}
	return events, nil
}

func (s *PGStore) GetFiringAlertByFingerprint(ctx context.Context, fingerprint string) (*AlertEvent, error) {
	if s.pool == nil {
		return nil, errors.New("alerts store: nil database pool")
	}
	row := s.pool.QueryRow(ctx, `
		SELECT id, rule_id, server_id, kind, severity, status, fingerprint,
		       message, details, started_at, resolved_at
		FROM alerts
		WHERE fingerprint = $1 AND status = 'firing'
		ORDER BY started_at DESC
		LIMIT 1
	`, fingerprint)
	evt, err := scanAlertRow(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &evt, nil
}

func (s *PGStore) CreateAlert(ctx context.Context, evt AlertEvent) (AlertEvent, error) {
	if s.pool == nil {
		return AlertEvent{}, errors.New("alerts store: nil database pool")
	}
	details := evt.Details
	if details == nil {
		details = map[string]any{}
	}
	detailsJSON, err := json.Marshal(details)
	if err != nil {
		return AlertEvent{}, fmt.Errorf("alerts store: marshal details: %w", err)
	}
	startedAt := evt.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	status := evt.Status
	if status == "" {
		status = StatusFiring
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO alerts (
			rule_id, server_id, kind, severity, status, fingerprint,
			message, details, started_at, resolved_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING id, rule_id, server_id, kind, severity, status, fingerprint,
		          message, details, started_at, resolved_at
	`, evt.RuleID, evt.ServerID, evt.Kind, evt.Severity, status, evt.Fingerprint,
		evt.Message, detailsJSON, startedAt.UTC(), evt.ResolvedAt)
	return scanAlertRow(row)
}

func (s *PGStore) ResolveAlert(ctx context.Context, id uuid.UUID, resolvedAt time.Time) (AlertEvent, error) {
	if s.pool == nil {
		return AlertEvent{}, errors.New("alerts store: nil database pool")
	}
	if resolvedAt.IsZero() {
		resolvedAt = time.Now().UTC()
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE alerts
		SET status = 'resolved', resolved_at = $2
		WHERE id = $1
		RETURNING id, rule_id, server_id, kind, severity, status, fingerprint,
		          message, details, started_at, resolved_at
	`, id, resolvedAt.UTC())
	evt, err := scanAlertRow(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AlertEvent{}, ErrAlertNotFound
		}
		return AlertEvent{}, err
	}
	return evt, nil
}

func (s *PGStore) ListOnlineServerIDs(ctx context.Context) ([]uuid.UUID, error) {
	if s.pool == nil {
		return nil, errors.New("alerts store: nil database pool")
	}
	rows, err := s.pool.Query(ctx, `SELECT id FROM servers WHERE status = 'online'`)
	if err != nil {
		return nil, fmt.Errorf("alerts store: list online servers: %w", err)
	}
	defer rows.Close()
	ids := make([]uuid.UUID, 0)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("alerts store: scan online server id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts store: online server rows: %w", err)
	}
	return ids, nil
}

func (s *PGStore) GetServerTags(ctx context.Context, serverID uuid.UUID) ([]string, error) {
	if s.pool == nil {
		return nil, errors.New("alerts store: nil database pool")
	}
	var tags []string
	err := s.pool.QueryRow(ctx, `SELECT tags FROM servers WHERE id = $1`, serverID).Scan(&tags)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("alerts store: get server tags: %w", err)
	}
	return tags, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRules(rows pgx.Rows) ([]AlertRule, error) {
	rules := make([]AlertRule, 0)
	for rows.Next() {
		var (
			r         AlertRule
			rawAction []byte
		)
		if err := rows.Scan(
			&r.ID, &r.Name, &r.ServerID, &r.TagFilter, &r.Metric, &r.Operator, &r.Threshold,
			&r.DurationSec, &r.CooldownSec, &r.Severity, &r.Channel, &r.Enabled,
			&rawAction, &r.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("alerts store: scan rule: %w", err)
		}
		if len(rawAction) > 0 {
			r.AutoRemediateAction = json.RawMessage(rawAction)
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("alerts store: rule rows: %w", err)
	}
	return rules, nil
}

func scanAlertRow(row rowScanner) (AlertEvent, error) {
	var (
		evt        AlertEvent
		rawDetails []byte
	)
	if err := row.Scan(
		&evt.ID, &evt.RuleID, &evt.ServerID, &evt.Kind, &evt.Severity, &evt.Status,
		&evt.Fingerprint, &evt.Message, &rawDetails, &evt.StartedAt, &evt.ResolvedAt,
	); err != nil {
		return AlertEvent{}, err
	}
	if len(rawDetails) > 0 {
		if err := json.Unmarshal(rawDetails, &evt.Details); err != nil {
			return AlertEvent{}, fmt.Errorf("alerts store: unmarshal details: %w", err)
		}
	} else {
		evt.Details = map[string]any{}
	}
	return evt, nil
}

func applyRuleUpdate(current AlertRule, input UpdateRuleInput) (AlertRule, error) {
	if input.Name != nil {
		current.Name = strings.TrimSpace(*input.Name)
	}
	if input.ServerID != nil {
		current.ServerID = *input.ServerID
	}
	if input.TagFilter != nil {
		current.TagFilter = *input.TagFilter
	}
	if input.Metric != nil {
		current.Metric = *input.Metric
	}
	if input.Operator != nil {
		current.Operator = *input.Operator
	}
	if input.Threshold != nil {
		current.Threshold = *input.Threshold
	}
	if input.DurationSec != nil {
		current.DurationSec = *input.DurationSec
	}
	if input.CooldownSec != nil {
		current.CooldownSec = *input.CooldownSec
	}
	if input.Severity != nil {
		current.Severity = *input.Severity
	}
	if input.Channel != nil {
		ch := strings.TrimSpace(*input.Channel)
		if ch != "" {
			current.Channel = ch
		}
	}
	if input.Enabled != nil {
		current.Enabled = *input.Enabled
	}
	if input.AutoRemediateAction != nil {
		current.AutoRemediateAction = *input.AutoRemediateAction
	}
	if err := ValidateRule(current); err != nil {
		return AlertRule{}, err
	}
	return current, nil
}

func bytesTrim(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

// MemoryStore is a concurrency-safe in-memory Store for unit tests.
type MemoryStore struct {
	mu            sync.RWMutex
	rules         map[uuid.UUID]AlertRule
	alerts        map[uuid.UUID]AlertEvent
	onlineServers []uuid.UUID
	serverTags    map[uuid.UUID][]string
}

// NewMemoryStore creates an empty in-memory alerts Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		rules:      make(map[uuid.UUID]AlertRule),
		alerts:     make(map[uuid.UUID]AlertEvent),
		serverTags: make(map[uuid.UUID][]string),
	}
}

// SetOnlineServers configures the online server list returned to background workers in tests.
func (m *MemoryStore) SetOnlineServers(ids []uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onlineServers = append([]uuid.UUID(nil), ids...)
}

// SetServerTags configures tags for a server in tests.
func (m *MemoryStore) SetServerTags(serverID uuid.UUID, tags []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.serverTags[serverID] = append([]string(nil), tags...)
}

func (m *MemoryStore) ListRules(_ context.Context) ([]AlertRule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AlertRule, 0, len(m.rules))
	for _, r := range m.rules {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) ListEnabledRulesForServer(_ context.Context, serverID uuid.UUID, serverTags []string) ([]AlertRule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	tagSet := make(map[string]struct{}, len(serverTags))
	for _, t := range serverTags {
		tagSet[t] = struct{}{}
	}
	out := make([]AlertRule, 0)
	for _, r := range m.rules {
		if !r.Enabled {
			continue
		}
		if r.ServerID != nil && *r.ServerID != serverID {
			continue
		}
		if r.TagFilter != nil && *r.TagFilter != "" {
			if _, ok := tagSet[*r.TagFilter]; !ok {
				continue
			}
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) GetRule(_ context.Context, id uuid.UUID) (AlertRule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.rules[id]
	if !ok {
		return AlertRule{}, ErrRuleNotFound
	}
	return r, nil
}

func (m *MemoryStore) CreateRule(_ context.Context, rule AlertRule) (AlertRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if strings.TrimSpace(rule.Channel) == "" {
		rule.Channel = DefaultChannel
	}
	if err := ValidateRule(rule); err != nil {
		return AlertRule{}, err
	}
	if rule.ID == uuid.Nil {
		rule.ID = uuid.New()
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now().UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules[rule.ID] = rule
	return rule, nil
}

func (m *MemoryStore) UpdateRule(_ context.Context, id uuid.UUID, input UpdateRuleInput) (AlertRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.rules[id]
	if !ok {
		return AlertRule{}, ErrRuleNotFound
	}
	merged, err := applyRuleUpdate(current, input)
	if err != nil {
		return AlertRule{}, err
	}
	m.rules[id] = merged
	return merged, nil
}

func (m *MemoryStore) DeleteRule(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.rules[id]; !ok {
		return ErrRuleNotFound
	}
	delete(m.rules, id)
	return nil
}

func (m *MemoryStore) ListAlerts(_ context.Context, filter ListAlertsFilter) ([]AlertEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AlertEvent, 0, len(m.alerts))
	for _, evt := range m.alerts {
		if filter.Status != "" && evt.Status != filter.Status {
			continue
		}
		if filter.Severity != "" && evt.Severity != filter.Severity {
			continue
		}
		if filter.Kind != "" && evt.Kind != filter.Kind {
			continue
		}
		if filter.ServerID != nil && evt.ServerID != *filter.ServerID {
			continue
		}
		out = append(out, evt)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt.After(out[j].StartedAt)
	})
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= len(out) {
		return []AlertEvent{}, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultAlertsLimit
	}
	if limit > maxAlertsLimit {
		limit = maxAlertsLimit
	}
	end := offset + limit
	if end > len(out) {
		end = len(out)
	}
	return out[offset:end], nil
}

func (m *MemoryStore) GetFiringAlertByFingerprint(_ context.Context, fingerprint string) (*AlertEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest *AlertEvent
	for _, evt := range m.alerts {
		if evt.Fingerprint == fingerprint && evt.Status == StatusFiring {
			cp := evt
			if latest == nil || cp.StartedAt.After(latest.StartedAt) {
				latest = &cp
			}
		}
	}
	return latest, nil
}

func (m *MemoryStore) CreateAlert(_ context.Context, evt AlertEvent) (AlertEvent, error) {
	if evt.ID == uuid.Nil {
		evt.ID = uuid.New()
	}
	if evt.Status == "" {
		evt.Status = StatusFiring
	}
	if evt.StartedAt.IsZero() {
		evt.StartedAt = time.Now().UTC()
	}
	if evt.Details == nil {
		evt.Details = map[string]any{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.alerts[evt.ID] = evt
	return evt, nil
}

func (m *MemoryStore) ResolveAlert(_ context.Context, id uuid.UUID, resolvedAt time.Time) (AlertEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	evt, ok := m.alerts[id]
	if !ok {
		return AlertEvent{}, ErrAlertNotFound
	}
	if resolvedAt.IsZero() {
		resolvedAt = time.Now().UTC()
	}
	ts := resolvedAt.UTC()
	evt.Status = StatusResolved
	evt.ResolvedAt = &ts
	m.alerts[id] = evt
	return evt, nil
}

func (m *MemoryStore) ListOnlineServerIDs(_ context.Context) ([]uuid.UUID, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]uuid.UUID, len(m.onlineServers))
	copy(out, m.onlineServers)
	return out, nil
}

func (m *MemoryStore) GetServerTags(_ context.Context, serverID uuid.UUID) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	tags := m.serverTags[serverID]
	out := make([]string, len(tags))
	copy(out, tags)
	return out, nil
}
