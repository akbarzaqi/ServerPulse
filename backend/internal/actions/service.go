package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/ws"
)

const (
	MaxRemediationAttempts = 3
	RemediationAttemptTTL  = 1 * time.Hour

	productionTag = "production"
)

// ServerLookup defines the subset of servers.Service needed by actions.Service.
type ServerLookup interface {
	GetServer(ctx context.Context, id uuid.UUID) (servers.Server, error)
	VerifyAgent(ctx context.Context, agentID, secret string) (uuid.UUID, error)
}

// CreateActionInput holds parameters for manually requesting an operational action on a server.
type CreateActionInput struct {
	ServerID    uuid.UUID
	Action      string
	Params      map[string]any
	RequestedBy *uuid.UUID
}

// AutoRemediationSpec is the JSON structure stored in alert_rules.auto_remediate_action.
type AutoRemediationSpec struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty"`
}

// ServiceOption configures an actions Service.
type ServiceOption func(*Service)

// WithClock overrides the clock used for timestamps.
func WithClock(now func() time.Time) ServiceOption {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

var incrWithTTLScript = redis.NewScript(`
local c = redis.call('INCR', KEYS[1])
if c == 1 or redis.call('TTL', KEYS[1]) < 0 then
	redis.call('EXPIRE', KEYS[1], ARGV[1])
end
return c
`)

// Service orchestrates allowlisted operational actions, dual-admin production approvals,
// bounded auto-remediation, task dequeuing, and agent result reporting.
type Service struct {
	store    Store
	servers  ServerLookup
	rdb      *redis.Client
	notifier alerts.Notifier
	audit    audit.Logger
	hub      ws.Publisher
	now      func() time.Time
}

var (
	_ metrics.TaskDequeuer      = (*Service)(nil)
	_ alerts.RemediationTrigger = (*Service)(nil)
)

// NewService creates a new actions Service.
func NewService(
	store Store,
	serverLookup ServerLookup,
	rdb *redis.Client,
	notifier alerts.Notifier,
	auditLogger audit.Logger,
	hub ws.Publisher,
	opts ...ServiceOption,
) *Service {
	if notifier == nil {
		notifier = alerts.NoopNotifier{}
	}
	s := &Service{
		store:    store,
		servers:  serverLookup,
		rdb:      rdb,
		notifier: notifier,
		audit:    auditLogger,
		hub:      hub,
		now:      func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// VerifyAgent delegates agent credential verification to the server registry service.
func (s *Service) VerifyAgent(ctx context.Context, agentID, secret string) (uuid.UUID, error) {
	if s.servers == nil {
		return uuid.Nil, errors.New("actions service: nil server lookup")
	}
	return s.servers.VerifyAgent(ctx, agentID, secret)
}

// CreateManualAction validates and queues (or holds for dual-admin approval) a manual operational action.
func (s *Service) CreateManualAction(ctx context.Context, input CreateActionInput) (Task, error) {
	if s.store == nil || s.servers == nil {
		return Task{}, errors.New("actions service: not configured")
	}

	srv, err := s.servers.GetServer(ctx, input.ServerID)
	if err != nil {
		return Task{}, err
	}

	if err := ValidateAction(input.Action, input.Params, srv.Capabilities); err != nil {
		return Task{}, err
	}
	params := normalizeParams(input.Action, input.Params)

	status := StatusQueued
	requiresApproval := false
	if IsRiskyAction(input.Action) && hasTag(srv.Tags, productionTag) {
		status = StatusPendingApproval
		requiresApproval = true
	}

	created, err := s.store.CreateTask(ctx, Task{
		ServerID:         input.ServerID,
		Action:           input.Action,
		Params:           params,
		Status:           status,
		RequiresApproval: requiresApproval,
		RequestedBy:      input.RequestedBy,
		Source:           SourceManual,
		Attempt:          1,
	})
	if err != nil {
		return Task{}, err
	}

	actorType := audit.ActorSystem
	if input.RequestedBy != nil {
		actorType = audit.ActorUser
	}
	s.recordAudit(ctx, audit.Entry{
		UserID:     input.RequestedBy,
		ActorType:  actorType,
		Action:     "task.create",
		TargetType: "task",
		TargetID:   created.ID.String(),
		Detail: map[string]any{
			"server_id":         created.ServerID.String(),
			"action":            created.Action,
			"params":            created.Params,
			"status":            created.Status,
			"requires_approval": created.RequiresApproval,
			"source":            created.Source,
		},
	})
	s.publishTaskUpdate(ctx, created)

	return created, nil
}

// ListTasks queries tasks matching filter.
func (s *Service) ListTasks(ctx context.Context, filter ListTasksFilter) ([]Task, error) {
	if s.store == nil {
		return nil, errors.New("actions service: nil store")
	}
	return s.store.ListTasks(ctx, filter)
}

// ApproveTask enforces admin role and dual-admin separation (approved_by != requested_by),
// transitioning a pending_approval task to queued.
func (s *Service) ApproveTask(ctx context.Context, taskID uuid.UUID, actor auth.Claims) (Task, error) {
	if s.store == nil {
		return Task{}, errors.New("actions service: nil store")
	}
	if actor.Role != auth.RoleAdmin {
		return Task{}, ErrApprovalForbidden
	}
	approverID, err := uuid.Parse(strings.TrimSpace(actor.Subject))
	if err != nil {
		return Task{}, ErrApprovalForbidden
	}

	updated, err := s.store.ApproveTask(ctx, taskID, approverID)
	if err != nil {
		return Task{}, err
	}

	s.recordAudit(ctx, audit.Entry{
		UserID:     &approverID,
		ActorType:  audit.ActorUser,
		Action:     "task.approve",
		TargetType: "task",
		TargetID:   updated.ID.String(),
		Detail: map[string]any{
			"server_id":    updated.ServerID.String(),
			"action":       updated.Action,
			"requested_by": uuidPtrString(updated.RequestedBy),
			"approved_by":  approverID.String(),
		},
	})
	s.publishTaskUpdate(ctx, updated)

	return updated, nil
}

// RejectTask enforces admin role and transitions a pending_approval task to rejected.
func (s *Service) RejectTask(ctx context.Context, taskID uuid.UUID, actor auth.Claims) (Task, error) {
	if s.store == nil {
		return Task{}, errors.New("actions service: nil store")
	}
	if actor.Role != auth.RoleAdmin {
		return Task{}, ErrApprovalForbidden
	}
	rejectorID, err := uuid.Parse(strings.TrimSpace(actor.Subject))
	if err != nil {
		return Task{}, ErrApprovalForbidden
	}

	updated, err := s.store.RejectTask(ctx, taskID)
	if err != nil {
		return Task{}, err
	}

	s.recordAudit(ctx, audit.Entry{
		UserID:     &rejectorID,
		ActorType:  audit.ActorUser,
		Action:     "task.reject",
		TargetType: "task",
		TargetID:   updated.ID.String(),
		Detail: map[string]any{
			"server_id":   updated.ServerID.String(),
			"action":      updated.Action,
			"rejected_by": rejectorID.String(),
		},
	})
	s.publishTaskUpdate(ctx, updated)

	return updated, nil
}

// DequeueForServer implements metrics.TaskDequeuer by atomically transitioning queued tasks to dispatched.
func (s *Service) DequeueForServer(ctx context.Context, serverID uuid.UUID) ([]metrics.QueuedTask, error) {
	if s.store == nil {
		return nil, errors.New("actions service: nil store")
	}
	tasks, err := s.store.DequeueQueuedTasks(ctx, serverID)
	if err != nil {
		return nil, err
	}

	queued := make([]metrics.QueuedTask, 0, len(tasks))
	for _, tk := range tasks {
		rawParams, marshalErr := json.Marshal(tk.Params)
		if marshalErr != nil {
			rawParams = json.RawMessage(`{}`)
		}
		queued = append(queued, metrics.QueuedTask{
			ID:     tk.ID,
			Action: tk.Action,
			Params: rawParams,
		})
		s.publishTaskUpdate(ctx, tk)
	}
	return queued, nil
}

// ReportTaskResult records the terminal execution outcome reported by an authenticated host agent.
func (s *Service) ReportTaskResult(ctx context.Context, taskID uuid.UUID, serverID uuid.UUID, status string, result json.RawMessage) (Task, error) {
	if s.store == nil {
		return Task{}, errors.New("actions service: nil store")
	}
	if status != StatusSucceeded && status != StatusFailed {
		return Task{}, fmt.Errorf("%w: status must be %q or %q", ErrInvalidParams, StatusSucceeded, StatusFailed)
	}
	if len(result) == 0 {
		result = json.RawMessage(`{}`)
	} else if !json.Valid(result) {
		return Task{}, fmt.Errorf("%w: result must be valid JSON", ErrInvalidParams)
	}

	updated, err := s.store.CompleteTask(ctx, taskID, serverID, status, result)
	if err != nil {
		return Task{}, err
	}

	s.recordAudit(ctx, audit.Entry{
		ActorType:  audit.ActorAgent,
		Action:     "task.result",
		TargetType: "task",
		TargetID:   updated.ID.String(),
		Detail: map[string]any{
			"server_id": updated.ServerID.String(),
			"action":    updated.Action,
			"status":    updated.Status,
			"source":    updated.Source,
			"attempt":   updated.Attempt,
		},
	})
	s.publishTaskUpdate(ctx, updated)

	return updated, nil
}

// Trigger implements alerts.RemediationTrigger (Option A):
// Enqueues allowlisted auto-remediation tasks directly (no manual approval even on production)
// up to MaxRemediationAttempts (3) within a 1-hour Redis window. On the 4th+ trigger, no task is
// queued and a critical escalation is dispatched via Notifier.
func (s *Service) Trigger(ctx context.Context, serverID uuid.UUID, rule alerts.AlertRule) error {
	if s.store == nil || s.servers == nil {
		return errors.New("actions service: not configured")
	}
	if s.rdb == nil {
		return errors.New("actions service: redis client required for bounded auto-remediation")
	}

	spec, err := parseAutoRemediationSpec(rule.AutoRemediateAction)
	if err != nil {
		return err
	}

	srv, err := s.servers.GetServer(ctx, serverID)
	if err != nil {
		return err
	}

	if err := ValidateAction(spec.Action, spec.Params, srv.Capabilities); err != nil {
		return err
	}
	params := normalizeParams(spec.Action, spec.Params)
	actionKey := actionTargetKey(spec.Action, params)
	redisKey := fmt.Sprintf("remediation:attempts:%s:%s", serverID.String(), actionKey)

	attempt, err := incrWithTTLScript.Run(ctx, s.rdb, []string{redisKey}, int(RemediationAttemptTTL.Seconds())).Int64()
	if err != nil {
		return fmt.Errorf("actions service: increment remediation counter: %w", err)
	}

	now := s.now().UTC()
	if attempt > MaxRemediationAttempts {
		ruleID := rule.ID
		escEvt := alerts.AlertEvent{
			ID:          uuid.New(),
			RuleID:      &ruleID,
			ServerID:    serverID,
			Kind:        alerts.KindThreshold,
			Severity:    alerts.SeverityCritical,
			Status:      alerts.StatusFiring,
			Fingerprint: fmt.Sprintf("remediation:escalated:%s:%s", serverID.String(), actionKey),
			Message: fmt.Sprintf(
				"Auto-remediation %q on server %s exhausted max %d attempts (trigger #%d) for rule %q; manual intervention required",
				actionKey, srv.Name, MaxRemediationAttempts, attempt, rule.Name,
			),
			Details: map[string]any{
				"rule_id":      rule.ID.String(),
				"rule_name":    rule.Name,
				"action":       spec.Action,
				"params":       params,
				"attempt":      attempt,
				"max_attempts": MaxRemediationAttempts,
			},
			StartedAt: now,
		}
		if err := s.notifier.Send(ctx, escEvt); err != nil {
			slog.ErrorContext(ctx, "failed to send auto-remediation escalation", "server_id", serverID, "action", actionKey, "error", err)
		}
		s.recordAudit(ctx, audit.Entry{
			ActorType:  audit.ActorSystem,
			Action:     "task.auto_remediation.escalated",
			TargetType: "server",
			TargetID:   serverID.String(),
			Detail: map[string]any{
				"rule_id":      rule.ID.String(),
				"rule_name":    rule.Name,
				"action":       spec.Action,
				"params":       params,
				"attempt":      attempt,
				"max_attempts": MaxRemediationAttempts,
			},
		})
		return nil
	}

	created, err := s.store.CreateTask(ctx, Task{
		ServerID:         serverID,
		Action:           spec.Action,
		Params:           params,
		Status:           StatusQueued,
		RequiresApproval: false,
		Source:           SourceAutoRemediation,
		Attempt:          int(attempt),
	})
	if err != nil {
		return err
	}

	s.recordAudit(ctx, audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "task.auto_remediation.queued",
		TargetType: "task",
		TargetID:   created.ID.String(),
		Detail: map[string]any{
			"server_id": serverID.String(),
			"rule_id":   rule.ID.String(),
			"rule_name": rule.Name,
			"action":    created.Action,
			"params":    created.Params,
			"attempt":   created.Attempt,
		},
	})
	s.publishTaskUpdate(ctx, created)

	return nil
}

func (s *Service) recordAudit(ctx context.Context, entry audit.Entry) {
	if s.audit == nil {
		return
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		slog.ErrorContext(ctx, "failed to record task audit log", "action", entry.Action, "target_id", entry.TargetID, "error", err)
	}
}

func (s *Service) publishTaskUpdate(ctx context.Context, tk Task) {
	if s.hub == nil {
		return
	}
	if err := s.hub.Publish(ctx, ws.Event{
		Type:      "task.update",
		ServerID:  tk.ServerID.String(),
		Timestamp: s.now().UTC(),
		Payload:   tk,
	}); err != nil {
		slog.ErrorContext(ctx, "failed to publish ws task.update event", "task_id", tk.ID, "server_id", tk.ServerID, "error", err)
	}
}

func parseAutoRemediationSpec(raw json.RawMessage) (AutoRemediationSpec, error) {
	if len(raw) == 0 {
		return AutoRemediationSpec{}, fmt.Errorf("%w: empty auto_remediate_action", ErrInvalidParams)
	}
	var spec AutoRemediationSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return AutoRemediationSpec{}, fmt.Errorf("%w: invalid auto_remediate_action JSON: %v", ErrInvalidParams, err)
	}
	spec.Action = strings.TrimSpace(spec.Action)
	if spec.Action == "" {
		return AutoRemediationSpec{}, fmt.Errorf("%w: auto_remediate_action.action is required", ErrInvalidParams)
	}
	if spec.Params == nil {
		// Support flat payloads like {"action":"service.restart","service":"nginx"}.
		var flat map[string]any
		if err := json.Unmarshal(raw, &flat); err == nil {
			delete(flat, "action")
			delete(flat, "params")
			if len(flat) > 0 {
				spec.Params = flat
			}
		}
	}
	return spec, nil
}

func hasTag(tags []string, want string) bool {
	for _, t := range tags {
		if strings.EqualFold(strings.TrimSpace(t), want) {
			return true
		}
	}
	return false
}

func uuidPtrString(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}
