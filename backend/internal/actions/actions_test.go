package actions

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

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/ws"
)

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

func (s *spyAuditLogger) Entries() []audit.Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]audit.Entry, len(s.entries))
	copy(out, s.entries)
	return out
}

type spyNotifier struct {
	mu     sync.Mutex
	events []alerts.AlertEvent
}

func (s *spyNotifier) Send(_ context.Context, evt alerts.AlertEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, evt)
	return nil
}

func (s *spyNotifier) Events() []alerts.AlertEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]alerts.AlertEvent, len(s.events))
	copy(out, s.events)
	return out
}

type spyHub struct {
	mu     sync.Mutex
	events []ws.Event
}

func (s *spyHub) Publish(_ context.Context, event ws.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func (s *spyHub) Events() []ws.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ws.Event, len(s.events))
	copy(out, s.events)
	return out
}

type testEnv struct {
	mr         *miniredis.Miniredis
	rdb        *redis.Client
	srvStore   *servers.MemoryStore
	srvSvc     *servers.Service
	taskStore  *MemoryStore
	auditLog   *spyAuditLogger
	notifier   *spyNotifier
	hub        *spyHub
	svc        *Service
	handler    *Handler
	mux        *http.ServeMux
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	auditLog := &spyAuditLogger{}
	srvStore := servers.NewMemoryStore()
	srvSvc := servers.NewService(srvStore, auditLog)
	taskStore := NewMemoryStore()
	notifier := &spyNotifier{}
	hub := &spyHub{}

	svc := NewService(taskStore, srvSvc, rdb, notifier, auditLog, hub)
	handler := NewHandler(svc)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/servers/{id}/actions", handler.CreateAction)
	mux.HandleFunc("GET /api/v1/tasks", handler.ListTasks)
	mux.HandleFunc("POST /api/v1/tasks/{id}/approve", handler.ApproveTask)
	mux.HandleFunc("POST /api/v1/tasks/{id}/reject", handler.RejectTask)
	mux.HandleFunc("POST /api/v1/agent/tasks/{id}/result", handler.ReportTaskResult)

	return &testEnv{
		mr:        mr,
		rdb:       rdb,
		srvStore:  srvStore,
		srvSvc:    srvSvc,
		taskStore: taskStore,
		auditLog:  auditLog,
		notifier:  notifier,
		hub:       hub,
		svc:       svc,
		handler:   handler,
		mux:       mux,
	}
}

func (e *testEnv) enrollServer(t *testing.T, name string, tags []string, caps servers.Capabilities) servers.RegisterAgentResult {
	t.Helper()
	ctx := context.Background()
	tok, err := e.srvSvc.CreateEnrollmentToken(ctx, servers.CreateEnrollmentTokenInput{
		ServerName: name,
		Tags:       tags,
	})
	if err != nil {
		t.Fatalf("create enrollment token: %v", err)
	}
	res, err := e.srvSvc.RegisterAgent(ctx, servers.RegisterAgentInput{
		Token:        tok.Token,
		Hostname:     name + ".local",
		IP:           "10.0.0.10",
		OS:           "linux",
		Version:      "0.1.0",
		Capabilities: caps,
	})
	if err != nil {
		t.Fatalf("register agent: %v", err)
	}
	return res
}

func claimsFor(userID uuid.UUID, role string) auth.Claims {
	return auth.Claims{
		Email: role + "@example.com",
		Role:  role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: userID.String(),
		},
	}
}

func TestAllowlistRejectsInjectionAndUnknownActions(t *testing.T) {
	caps := &servers.Capabilities{
		AllowedServices:   []string{"nginx", "postgresql@16"},
		AllowedContainers: []string{"api-web", "redis_cache"},
	}

	cases := []struct {
		name    string
		action  string
		params  map[string]any
		caps    *servers.Capabilities
		wantErr error
	}{
		{
			name:    "unknown action shell.exec",
			action:  "shell.exec",
			params:  map[string]any{"cmd": "id"},
			caps:    caps,
			wantErr: ErrUnknownAction,
		},
		{
			name:    "command injection in service name",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "nginx; rm -rf /"},
			caps:    caps,
			wantErr: ErrInvalidTarget,
		},
		{
			name:    "path traversal in service name",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "../etc/passwd"},
			caps:    caps,
			wantErr: ErrInvalidTarget,
		},
		{
			name:    "double dot without slash",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "nginx..bad"},
			caps:    caps,
			wantErr: ErrInvalidTarget,
		},
		{
			name:    "leading dash flag injection",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "--all"},
			caps:    caps,
			wantErr: ErrInvalidTarget,
		},
		{
			name:    "service not in agent capabilities",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "sshd"},
			caps:    caps,
			wantErr: ErrTargetNotAllowed,
		},
		{
			name:    "container not in agent capabilities",
			action:  ActionDockerStop,
			params:  map[string]any{"container": "postgres"},
			caps:    caps,
			wantErr: ErrTargetNotAllowed,
		},
		{
			name:   "empty allowed_services fails closed on monitoring-only host",
			action: ActionServiceRestart,
			params: map[string]any{"service": "nginx"},
			caps: &servers.Capabilities{
				AllowedServices:   []string{},
				AllowedContainers: []string{"api-web"},
			},
			wantErr: ErrTargetNotAllowed,
		},
		{
			name:   "empty allowed_containers fails closed on monitoring-only host",
			action: ActionDockerStart,
			params: map[string]any{"container": "api-web"},
			caps: &servers.Capabilities{
				AllowedServices:   []string{"nginx"},
				AllowedContainers: []string{},
			},
			wantErr: ErrTargetNotAllowed,
		},
		{
			name:   "empty allowed_containers fails closed for docker.logs",
			action: ActionDockerLogs,
			params: map[string]any{"container": "api-web"},
			caps: &servers.Capabilities{
				AllowedServices:   []string{"nginx"},
				AllowedContainers: []string{},
			},
			wantErr: ErrTargetNotAllowed,
		},
		{
			name:    "docker.logs tail exceeds 200",
			action:  ActionDockerLogs,
			params:  map[string]any{"container": "api-web", "tail": 250},
			caps:    caps,
			wantErr: ErrInvalidParams,
		},
		{
			name:    "docker.logs tail below 1",
			action:  ActionDockerLogs,
			params:  map[string]any{"container": "api-web", "tail": 0},
			caps:    caps,
			wantErr: ErrInvalidParams,
		},
		{
			name:    "allowlisted nginx accepted",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "nginx"},
			caps:    caps,
			wantErr: nil,
		},
		{
			name:    "allowlisted systemd template unit accepted",
			action:  ActionServiceRestart,
			params:  map[string]any{"service": "postgresql@16"},
			caps:    caps,
			wantErr: nil,
		},
		{
			name:    "allowlisted docker.logs with valid tail accepted",
			action:  ActionDockerLogs,
			params:  map[string]any{"container": "api-web", "tail": 50},
			caps:    caps,
			wantErr: nil,
		},
		{
			name:    "service.list requires no target",
			action:  ActionServiceList,
			params:  nil,
			caps:    caps,
			wantErr: nil,
		},
		{
			name:    "docker.list requires no target",
			action:  ActionDockerList,
			params:  map[string]any{},
			caps:    caps,
			wantErr: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAction(tc.action, tc.params, tc.caps)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("expected nil error, got %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestProductionManualActionRequiresDualAdminApproval(t *testing.T) {
	env := newTestEnv(t)
	prod := env.enrollServer(t, "prod-web-1", []string{"production", "web"}, servers.Capabilities{
		AllowedServices: []string{"nginx"},
	})

	admin1 := uuid.New()
	admin2 := uuid.New()
	operator := uuid.New()

	// 1. Admin 1 requests manual service.restart on production server -> pending_approval
	body, _ := json.Marshal(map[string]any{
		"action": ActionServiceRestart,
		"params": map[string]any{"service": "nginx"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/servers/"+prod.ServerID.String()+"/actions", bytes.NewReader(body))
	req = req.WithContext(auth.WithClaims(req.Context(), claimsFor(admin1, auth.RoleAdmin)))
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", rec.Code, rec.Body.String())
	}
	var created Task
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created task: %v", err)
	}
	if created.Status != StatusPendingApproval {
		t.Fatalf("expected status %q, got %q", StatusPendingApproval, created.Status)
	}
	if !created.RequiresApproval {
		t.Fatalf("expected requires_approval=true")
	}
	if created.RequestedBy == nil || *created.RequestedBy != admin1 {
		t.Fatalf("expected requested_by=%s, got %v", admin1, created.RequestedBy)
	}

	// 2. Requesting admin trying to approve their own task -> 403 ErrSelfApprovalForbidden
	selfApproveReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+created.ID.String()+"/approve", nil)
	selfApproveReq = selfApproveReq.WithContext(auth.WithClaims(selfApproveReq.Context(), claimsFor(admin1, auth.RoleAdmin)))
	selfRec := httptest.NewRecorder()
	env.mux.ServeHTTP(selfRec, selfApproveReq)

	if selfRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on self-approval, got %d: %s", selfRec.Code, selfRec.Body.String())
	}

	// 3. Operator trying to approve -> 403
	opApproveReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+created.ID.String()+"/approve", nil)
	opApproveReq = opApproveReq.WithContext(auth.WithClaims(opApproveReq.Context(), claimsFor(operator, auth.RoleOperator)))
	opRec := httptest.NewRecorder()
	env.mux.ServeHTTP(opRec, opApproveReq)

	if opRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for operator approval, got %d: %s", opRec.Code, opRec.Body.String())
	}

	// 4. Second admin approves -> transitions to queued and writes audit log
	approveReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+created.ID.String()+"/approve", nil)
	approveReq = approveReq.WithContext(auth.WithClaims(approveReq.Context(), claimsFor(admin2, auth.RoleAdmin)))
	approveRec := httptest.NewRecorder()
	env.mux.ServeHTTP(approveRec, approveReq)

	if approveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on second admin approval, got %d: %s", approveRec.Code, approveRec.Body.String())
	}
	var approved Task
	if err := json.Unmarshal(approveRec.Body.Bytes(), &approved); err != nil {
		t.Fatalf("decode approved task: %v", err)
	}
	if approved.Status != StatusQueued {
		t.Fatalf("expected status %q, got %q", StatusQueued, approved.Status)
	}
	if approved.ApprovedBy == nil || *approved.ApprovedBy != admin2 {
		t.Fatalf("expected approved_by=%s, got %v", admin2, approved.ApprovedBy)
	}

	foundApproveAudit := false
	for _, entry := range env.auditLog.Entries() {
		if entry.Action == "task.approve" && entry.TargetID == created.ID.String() && entry.ActorType == audit.ActorUser {
			if entry.UserID != nil && *entry.UserID == admin2 {
				foundApproveAudit = true
			}
		}
	}
	if !foundApproveAudit {
		t.Fatalf("expected audit log entry for task.approve by admin2")
	}

	// 5. Re-approving an already queued task returns 409 Conflict
	reApproveReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+created.ID.String()+"/approve", nil)
	reApproveReq = reApproveReq.WithContext(auth.WithClaims(reApproveReq.Context(), claimsFor(admin2, auth.RoleAdmin)))
	reApproveRec := httptest.NewRecorder()
	env.mux.ServeHTTP(reApproveRec, reApproveReq)
	if reApproveRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on re-approve, got %d: %s", reApproveRec.Code, reApproveRec.Body.String())
	}

	// 6. RejectTask by admin transitions pending_approval -> rejected
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/servers/"+prod.ServerID.String()+"/actions", bytes.NewReader(body))
	req2 = req2.WithContext(auth.WithClaims(req2.Context(), claimsFor(admin1, auth.RoleAdmin)))
	rec2 := httptest.NewRecorder()
	env.mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated {
		t.Fatalf("expected 201 for second task, got %d", rec2.Code)
	}
	var pending2 Task
	_ = json.Unmarshal(rec2.Body.Bytes(), &pending2)

	rejectReq := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+pending2.ID.String()+"/reject", nil)
	rejectReq = rejectReq.WithContext(auth.WithClaims(rejectReq.Context(), claimsFor(admin2, auth.RoleAdmin)))
	rejectRec := httptest.NewRecorder()
	env.mux.ServeHTTP(rejectRec, rejectReq)
	if rejectRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on reject, got %d: %s", rejectRec.Code, rejectRec.Body.String())
	}
	var rejected Task
	_ = json.Unmarshal(rejectRec.Body.Bytes(), &rejected)
	if rejected.Status != StatusRejected {
		t.Fatalf("expected status %q, got %q", StatusRejected, rejected.Status)
	}

	// 7. ListTasks filters by status=rejected
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/tasks?status=rejected&server_id="+prod.ServerID.String(), nil)
	listRec := httptest.NewRecorder()
	env.mux.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on list tasks, got %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []Task `json:"items"`
		Count int    `json:"count"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list tasks: %v", err)
	}
	if listResp.Count != 1 || len(listResp.Items) != 1 || listResp.Items[0].ID != pending2.ID {
		t.Fatalf("expected 1 rejected task %s, got count=%d items=%+v", pending2.ID, listResp.Count, listResp.Items)
	}
}

func TestReadOnlyAndStagingActionsQueueImmediately(t *testing.T) {
	env := newTestEnv(t)
	prod := env.enrollServer(t, "prod-api-1", []string{"production"}, servers.Capabilities{
		AllowedServices:   []string{"nginx"},
		AllowedContainers: []string{"api"},
	})
	staging := env.enrollServer(t, "staging-api-1", []string{"staging"}, servers.Capabilities{
		AllowedServices: []string{"nginx"},
	})

	opID := uuid.New()
	ctx := context.Background()

	// Read-only service.list on production queues immediately
	t1, err := env.svc.CreateManualAction(ctx, CreateActionInput{
		ServerID:    prod.ServerID,
		Action:      ActionServiceList,
		RequestedBy: &opID,
	})
	if err != nil {
		t.Fatalf("service.list on prod failed: %v", err)
	}
	if t1.Status != StatusQueued || t1.RequiresApproval {
		t.Fatalf("expected queued without approval, got status=%s requires_approval=%v", t1.Status, t1.RequiresApproval)
	}

	// Read-only docker.logs on production queues immediately with default tail=100
	t2, err := env.svc.CreateManualAction(ctx, CreateActionInput{
		ServerID:    prod.ServerID,
		Action:      ActionDockerLogs,
		Params:      map[string]any{"container": "api"},
		RequestedBy: &opID,
	})
	if err != nil {
		t.Fatalf("docker.logs on prod failed: %v", err)
	}
	if t2.Status != StatusQueued || t2.RequiresApproval {
		t.Fatalf("expected queued without approval for docker.logs, got status=%s requires_approval=%v", t2.Status, t2.RequiresApproval)
	}
	if tail, ok := t2.Params["tail"]; !ok || tail != DefaultDockerLogsTail {
		t.Fatalf("expected default tail=%d, got %v", DefaultDockerLogsTail, tail)
	}

	// Risky service.restart on staging queues immediately (and normalizes target -> service)
	t3, err := env.svc.CreateManualAction(ctx, CreateActionInput{
		ServerID:    staging.ServerID,
		Action:      ActionServiceRestart,
		Params:      map[string]any{"target": "nginx"},
		RequestedBy: &opID,
	})
	if err != nil {
		t.Fatalf("service.restart on staging failed: %v", err)
	}
	if t3.Status != StatusQueued || t3.RequiresApproval {
		t.Fatalf("expected queued without approval on staging, got status=%s requires_approval=%v", t3.Status, t3.RequiresApproval)
	}
	if svcName, ok := t3.Params["service"]; !ok || svcName != "nginx" {
		t.Fatalf("expected normalized service=nginx, got %v", t3.Params)
	}
	if _, hasAlias := t3.Params["target"]; hasAlias {
		t.Fatalf("expected target alias to be removed after normalization, got %v", t3.Params)
	}
}

func TestAutoRemediationMax3RetriesAndEscalation(t *testing.T) {
	env := newTestEnv(t)
	prod := env.enrollServer(t, "prod-worker-1", []string{"production"}, servers.Capabilities{
		AllowedServices: []string{"nginx"},
	})

	rule := alerts.AlertRule{
		ID:                  uuid.New(),
		Name:                "High CPU Auto-Restart",
		Metric:              alerts.MetricCPU,
		Operator:            alerts.OpGT,
		Threshold:           90,
		Severity:            alerts.SeverityCritical,
		Enabled:             true,
		AutoRemediateAction: json.RawMessage(`{"action":"service.restart","params":{"service":"nginx"}}`),
	}

	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if err := env.svc.Trigger(ctx, prod.ServerID, rule); err != nil {
			t.Fatalf("attempt %d failed: %v", i, err)
		}
	}

	tasks, err := env.svc.ListTasks(ctx, ListTasksFilter{ServerID: &prod.ServerID})
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	if len(tasks) != 3 {
		t.Fatalf("expected 3 auto-remediation tasks, got %d", len(tasks))
	}
	for _, tk := range tasks {
		if tk.Status != StatusQueued {
			t.Fatalf("expected auto-remediation task to be queued immediately on prod, got %s", tk.Status)
		}
		if tk.RequiresApproval {
			t.Fatalf("expected auto-remediation requires_approval=false")
		}
		if tk.Source != SourceAutoRemediation {
			t.Fatalf("expected source=%s, got %s", SourceAutoRemediation, tk.Source)
		}
	}

	// Verify Redis key exists with TTL <= 1h
	expectedKey := "remediation:attempts:" + prod.ServerID.String() + ":service.restart:nginx"
	if !env.mr.Exists(expectedKey) {
		t.Fatalf("expected redis key %q to exist", expectedKey)
	}
	ttl := env.mr.TTL(expectedKey)
	if ttl <= 0 || ttl > time.Hour {
		t.Fatalf("expected redis TTL in (0, 1h], got %v", ttl)
	}

	// Verify 3 system audit entries so far
	systemQueuedAudits := 0
	for _, entry := range env.auditLog.Entries() {
		if entry.ActorType == audit.ActorSystem && entry.Action == "task.auto_remediation.queued" {
			systemQueuedAudits++
		}
	}
	if systemQueuedAudits != 3 {
		t.Fatalf("expected 3 system audit entries, got %d", systemQueuedAudits)
	}

	// 4th trigger: must NOT queue a task, must send critical escalation via Notifier + audit log
	if err := env.svc.Trigger(ctx, prod.ServerID, rule); err != nil {
		t.Fatalf("4th trigger returned unexpected error: %v", err)
	}

	tasksAfter, err := env.svc.ListTasks(ctx, ListTasksFilter{ServerID: &prod.ServerID})
	if err != nil {
		t.Fatalf("list tasks after 4th trigger: %v", err)
	}
	if len(tasksAfter) != 3 {
		t.Fatalf("expected still 3 tasks after 4th trigger, got %d", len(tasksAfter))
	}

	notifs := env.notifier.Events()
	if len(notifs) != 1 {
		t.Fatalf("expected 1 critical escalation notification, got %d", len(notifs))
	}
	if notifs[0].Severity != alerts.SeverityCritical {
		t.Fatalf("expected escalation severity %q, got %q", alerts.SeverityCritical, notifs[0].Severity)
	}
	if notifs[0].ServerID != prod.ServerID {
		t.Fatalf("expected escalation server_id=%s, got %s", prod.ServerID, notifs[0].ServerID)
	}

	foundEscalationAudit := false
	for _, entry := range env.auditLog.Entries() {
		if entry.ActorType == audit.ActorSystem && entry.Action == "task.auto_remediation.escalated" {
			foundEscalationAudit = true
		}
	}
	if !foundEscalationAudit {
		t.Fatalf("expected system audit log entry for escalation")
	}
}

func TestDequeueAndReportTaskResult(t *testing.T) {
	env := newTestEnv(t)
	srv1 := env.enrollServer(t, "staging-1", []string{"staging"}, servers.Capabilities{
		AllowedServices: []string{"nginx"},
	})
	srv2 := env.enrollServer(t, "staging-2", []string{"staging"}, servers.Capabilities{
		AllowedServices: []string{"nginx"},
	})

	opID := uuid.New()
	ctx := context.Background()

	task, err := env.svc.CreateManualAction(ctx, CreateActionInput{
		ServerID:    srv1.ServerID,
		Action:      ActionServiceRestart,
		Params:      map[string]any{"service": "nginx"},
		RequestedBy: &opID,
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}

	// First dequeue returns the task and transitions it to dispatched
	dequeued, err := env.svc.DequeueForServer(ctx, srv1.ServerID)
	if err != nil {
		t.Fatalf("dequeue: %v", err)
	}
	if len(dequeued) != 1 || dequeued[0].ID != task.ID {
		t.Fatalf("expected 1 dequeued task %s, got %+v", task.ID, dequeued)
	}

	// Second dequeue returns empty
	dequeuedAgain, err := env.svc.DequeueForServer(ctx, srv1.ServerID)
	if err != nil {
		t.Fatalf("second dequeue: %v", err)
	}
	if len(dequeuedAgain) != 0 {
		t.Fatalf("expected 0 tasks on second dequeue, got %d", len(dequeuedAgain))
	}

	// Wrong agent credentials -> 401
	resBody, _ := json.Marshal(map[string]any{
		"status": StatusSucceeded,
		"result": map[string]any{"output": "restarted"},
	})
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+task.ID.String()+"/result", bytes.NewReader(resBody))
	unauthReq.Header.Set("X-Agent-ID", srv1.AgentID.String())
	unauthReq.Header.Set("X-Agent-Secret", "wrong-secret")
	unauthRec := httptest.NewRecorder()
	env.mux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong secret, got %d", unauthRec.Code)
	}

	// Another server's agent reporting result for srv1's task -> 403
	crossReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+task.ID.String()+"/result", bytes.NewReader(resBody))
	crossReq.Header.Set("X-Agent-ID", srv2.AgentID.String())
	crossReq.Header.Set("X-Agent-Secret", srv2.AgentSecret)
	crossRec := httptest.NewRecorder()
	env.mux.ServeHTTP(crossRec, crossReq)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-server agent report, got %d: %s", crossRec.Code, crossRec.Body.String())
	}

	// Owning agent reports succeeded -> 200, audit log, ws task.update
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+task.ID.String()+"/result", bytes.NewReader(resBody))
	okReq.Header.Set("X-Agent-ID", srv1.AgentID.String())
	okReq.Header.Set("X-Agent-Secret", srv1.AgentSecret)
	okRec := httptest.NewRecorder()
	env.mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on owning agent report, got %d: %s", okRec.Code, okRec.Body.String())
	}

	var completed Task
	if err := json.Unmarshal(okRec.Body.Bytes(), &completed); err != nil {
		t.Fatalf("decode completed task: %v", err)
	}
	if completed.Status != StatusSucceeded {
		t.Fatalf("expected status %q, got %q", StatusSucceeded, completed.Status)
	}

	foundAgentAudit := false
	for _, entry := range env.auditLog.Entries() {
		if entry.ActorType == audit.ActorAgent && entry.Action == "task.result" && entry.TargetID == task.ID.String() {
			foundAgentAudit = true
		}
	}
	if !foundAgentAudit {
		t.Fatalf("expected agent audit log entry for task.result")
	}

	foundWS := false
	for _, evt := range env.hub.Events() {
		if evt.Type == "task.update" && evt.ServerID == srv1.ServerID.String() {
			foundWS = true
		}
	}
	if !foundWS {
		t.Fatalf("expected ws task.update event")
	}
}

func TestValidateActionFailsClosedWhenCapsNilAndEdgeCases(t *testing.T) {
	// Targeted actions MUST fail closed when capabilities are nil.
	for _, tc := range []struct {
		action string
		params map[string]any
	}{
		{ActionServiceRestart, map[string]any{"service": "nginx"}},
		{ActionDockerStart, map[string]any{"container": "api"}},
		{ActionDockerStop, map[string]any{"container": "api"}},
		{ActionDockerLogs, map[string]any{"container": "api"}},
	} {
		if err := ValidateAction(tc.action, tc.params, nil); !errors.Is(err, ErrTargetNotAllowed) {
			t.Fatalf("ValidateAction(%s, caps=nil) = %v, want ErrTargetNotAllowed", tc.action, err)
		}
	}

	// Read-only list actions remain allowed with nil capabilities.
	for _, action := range []string{ActionServiceList, ActionDockerList} {
		if err := ValidateAction(action, nil, nil); err != nil {
			t.Fatalf("ValidateAction(%s, caps=nil) = %v, want nil", action, err)
		}
	}

	// Target extraction & tail parsing edge cases.
	caps := &servers.Capabilities{AllowedServices: []string{"nginx"}, AllowedContainers: []string{"api"}}
	if err := ValidateAction(ActionServiceRestart, map[string]any{"service": "nginx", "target": "other"}, caps); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("conflicting target err = %v, want ErrInvalidTarget", err)
	}
	if err := ValidateAction(ActionServiceRestart, map[string]any{"service": 123}, caps); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("non-string target err = %v, want ErrInvalidTarget", err)
	}
	if err := ValidateAction(ActionDockerLogs, map[string]any{"container": "api", "tail": float64(50.5)}, caps); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("fractional tail err = %v, want ErrInvalidParams", err)
	}
	if err := ValidateAction(ActionDockerLogs, map[string]any{"container": "api", "tail": json.Number("10")}, caps); err != nil {
		t.Fatalf("json.Number tail err = %v, want nil", err)
	}
	if got := actionTargetKey(ActionDockerStart, map[string]any{"container": "api"}); got != "docker.start:api" {
		t.Fatalf("actionTargetKey = %q, want docker.start:api", got)
	}
}

func TestActionsHandlerAndStoreErrorPaths(t *testing.T) {
	env := newTestEnv(t)
	srv := env.enrollServer(t, "staging-err", []string{"staging"}, servers.Capabilities{
		AllowedServices:   []string{"nginx"},
		AllowedContainers: []string{"api"},
	})

	adminID := uuid.New()
	adminClaims := auth.Claims{Role: auth.RoleAdmin, Email: "admin@test"}
	adminClaims.Subject = adminID.String()

	// CreateAction error cases.
	for _, tc := range []struct {
		name string
		path string
		body string
		with bool
		want int
	}{
		{"bad server id", "/api/v1/servers/bad/actions", `{"action":"service.list"}`, true, http.StatusBadRequest},
		{"bad JSON", "/api/v1/servers/" + srv.ServerID.String() + "/actions", `{`, true, http.StatusBadRequest},
		{"unknown action", "/api/v1/servers/" + srv.ServerID.String() + "/actions", `{"action":"rm.rf"}`, true, http.StatusBadRequest},
		{"target not allowed", "/api/v1/servers/" + srv.ServerID.String() + "/actions", `{"action":"service.restart","params":{"service":"mysql"}}`, true, http.StatusBadRequest},
		{"server not found", "/api/v1/servers/" + uuid.NewString() + "/actions", `{"action":"service.list"}`, true, http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
		if tc.with {
			req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
		}
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s status = %d, want %d; body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}

	// ListTasks with filters & invalid query params.
	recList := httptest.NewRecorder()
	env.mux.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?server_id=bad", nil))
	if recList.Code != http.StatusBadRequest {
		t.Fatalf("ListTasks bad server_id = %d, want 400", recList.Code)
	}
	recListOK := httptest.NewRecorder()
	env.mux.ServeHTTP(recListOK, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?server_id="+srv.ServerID.String()+"&status=queued&source=manual", nil))
	if recListOK.Code != http.StatusOK {
		t.Fatalf("ListTasks valid = %d, want 200", recListOK.Code)
	}

	// Approve/Reject/ReportTaskResult error cases.
	for _, path := range []string{"/api/v1/tasks/bad/approve", "/api/v1/tasks/bad/reject"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s bad id = %d, want 400", path, rec.Code)
		}
	}
	rejectMissing := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+uuid.NewString()+"/reject", nil)
	rejectMissing = rejectMissing.WithContext(auth.WithClaims(rejectMissing.Context(), adminClaims))
	recReject := httptest.NewRecorder()
	env.mux.ServeHTTP(recReject, rejectMissing)
	if recReject.Code != http.StatusNotFound {
		t.Fatalf("reject missing task = %d, want 404", recReject.Code)
	}

	// ReportTaskResult bad JSON & invalid status.
	badRes := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+uuid.NewString()+"/result", bytes.NewBufferString("{"))
	badRes.Header.Set("X-Agent-ID", srv.AgentID.String())
	badRes.Header.Set("X-Agent-Secret", srv.AgentSecret)
	recBadRes := httptest.NewRecorder()
	env.mux.ServeHTTP(recBadRes, badRes)
	if recBadRes.Code != http.StatusBadRequest {
		t.Fatalf("ReportTaskResult bad json = %d, want 400", recBadRes.Code)
	}

	// MemoryStore GetTask & WithClock.
	clkSvc := NewService(env.taskStore, env.srvSvc, env.rdb, nil, nil, nil, WithClock(func() time.Time { return time.Unix(1000, 0).UTC() }))
	tk, err := clkSvc.CreateManualAction(context.Background(), CreateActionInput{ServerID: srv.ServerID, Action: ActionServiceList})
	if err != nil {
		t.Fatalf("CreateManualAction: %v", err)
	}
	if got, err := env.taskStore.GetTask(context.Background(), tk.ID); err != nil || got.ID != tk.ID {
		t.Fatalf("MemoryStore.GetTask = %+v, err=%v", got, err)
	}

	// PGStore nil pool guards.
	pg := NewPGStore(nil)
	if _, err := pg.CreateTask(context.Background(), Task{}); err == nil {
		t.Fatal("PGStore(nil).CreateTask expected error")
	}
	if _, err := pg.GetTask(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).GetTask expected error")
	}
	if _, err := pg.ListTasks(context.Background(), ListTasksFilter{}); err == nil {
		t.Fatal("PGStore(nil).ListTasks expected error")
	}
	if _, err := pg.ApproveTask(context.Background(), uuid.New(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).ApproveTask expected error")
	}
	if _, err := pg.RejectTask(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).RejectTask expected error")
	}
	if _, err := pg.DequeueQueuedTasks(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).DequeueQueuedTasks expected error")
	}
	if _, err := pg.CompleteTask(context.Background(), uuid.New(), uuid.New(), StatusSucceeded, nil); err == nil {
		t.Fatal("PGStore(nil).CompleteTask expected error")
	}

	// ListTasks query validation & filters.
	for _, q := range []string{"?limit=-1", "?offset=-1"} {
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tasks"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET /tasks%s = %d, want 400", q, rec.Code)
		}
	}
	recFilter := httptest.NewRecorder()
	env.mux.ServeHTTP(recFilter, httptest.NewRequest(http.MethodGet, "/api/v1/tasks?limit=10&offset=0", nil))
	if recFilter.Code != http.StatusOK {
		t.Fatalf("GET /tasks?limit=10&offset=0 = %d, want 200", recFilter.Code)
	}

	// Approve/Reject auth & state conflict paths.
	prod := env.enrollServer(t, "prod-conflict", []string{"production"}, servers.Capabilities{AllowedServices: []string{"nginx"}})
	opID := uuid.New()
	pending, err := env.svc.CreateManualAction(context.Background(), CreateActionInput{
		ServerID: prod.ServerID, Action: ActionServiceRestart, Params: map[string]any{"service": "nginx"}, RequestedBy: &opID,
	})
	if err != nil {
		t.Fatalf("create pending task: %v", err)
	}

	// Unauthenticated approve/reject -> 401.
	for _, path := range []string{"/api/v1/tasks/" + pending.ID.String() + "/approve", "/api/v1/tasks/" + pending.ID.String() + "/reject"} {
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth %s = %d, want 401", path, rec.Code)
		}
	}

	// Operator approve/reject -> 403.
	opClaims := auth.Claims{Role: auth.RoleOperator}
	opClaims.Subject = uuid.NewString()
	for _, path := range []string{"/api/v1/tasks/" + pending.ID.String() + "/approve", "/api/v1/tasks/" + pending.ID.String() + "/reject"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req = req.WithContext(auth.WithClaims(req.Context(), opClaims))
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("operator %s = %d, want 403", path, rec.Code)
		}
	}

	// Reject once -> 200; reject again -> 409 conflict.
	rejReq1 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+pending.ID.String()+"/reject", nil)
	rejReq1 = rejReq1.WithContext(auth.WithClaims(rejReq1.Context(), adminClaims))
	rejRec1 := httptest.NewRecorder()
	env.mux.ServeHTTP(rejRec1, rejReq1)
	if rejRec1.Code != http.StatusOK {
		t.Fatalf("first reject = %d, want 200", rejRec1.Code)
	}
	rejReq2 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+pending.ID.String()+"/reject", nil)
	rejReq2 = rejReq2.WithContext(auth.WithClaims(rejReq2.Context(), adminClaims))
	rejRec2 := httptest.NewRecorder()
	env.mux.ServeHTTP(rejRec2, rejReq2)
	if rejRec2.Code != http.StatusConflict {
		t.Fatalf("second reject = %d, want 409", rejRec2.Code)
	}

	// ReportTaskResult validation & missing task.
	badStatusReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+pending.ID.String()+"/result", bytes.NewBufferString(`{"status":"weird"}`))
	badStatusReq.Header.Set("X-Agent-ID", prod.AgentID.String())
	badStatusReq.Header.Set("X-Agent-Secret", prod.AgentSecret)
	badStatusRec := httptest.NewRecorder()
	env.mux.ServeHTTP(badStatusRec, badStatusReq)
	if badStatusRec.Code != http.StatusBadRequest {
		t.Fatalf("bad result status = %d, want 400", badStatusRec.Code)
	}

	missingTaskReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+uuid.NewString()+"/result", bytes.NewBufferString(`{"status":"succeeded"}`))
	missingTaskReq.Header.Set("X-Agent-ID", prod.AgentID.String())
	missingTaskReq.Header.Set("X-Agent-Secret", prod.AgentSecret)
	missingTaskRec := httptest.NewRecorder()
	env.mux.ServeHTTP(missingTaskRec, missingTaskReq)
	if missingTaskRec.Code != http.StatusNotFound {
		t.Fatalf("missing task result = %d, want 404", missingTaskRec.Code)
	}

	// Trigger error paths & flat auto_remediate_action payload.
	if err := env.svc.Trigger(context.Background(), prod.ServerID, alerts.AlertRule{AutoRemediateAction: nil}); err == nil {
		t.Fatal("Trigger with empty auto_remediate_action expected error")
	}
	if err := env.svc.Trigger(context.Background(), prod.ServerID, alerts.AlertRule{AutoRemediateAction: json.RawMessage(`{`)}); err == nil {
		t.Fatal("Trigger with invalid JSON expected error")
	}
	if err := env.svc.Trigger(context.Background(), prod.ServerID, alerts.AlertRule{
		ID:                  uuid.New(),
		Name:                "flat",
		AutoRemediateAction: json.RawMessage(`{"action":"service.restart","service":"nginx"}`),
	}); err != nil {
		t.Fatalf("Trigger flat payload err = %v", err)
	}

	// Nil service guards.
	nilSvc := NewService(nil, nil, nil, nil, nil, nil)
	if _, err := nilSvc.VerifyAgent(context.Background(), "", ""); err == nil {
		t.Fatal("nilSvc.VerifyAgent expected error")
	}
	if _, err := nilSvc.CreateManualAction(context.Background(), CreateActionInput{}); err == nil {
		t.Fatal("nilSvc.CreateManualAction expected error")
	}
	if _, err := nilSvc.ListTasks(context.Background(), ListTasksFilter{}); err == nil {
		t.Fatal("nilSvc.ListTasks expected error")
	}
	if _, err := nilSvc.ApproveTask(context.Background(), uuid.New(), adminClaims); err == nil {
		t.Fatal("nilSvc.ApproveTask expected error")
	}
	if _, err := nilSvc.RejectTask(context.Background(), uuid.New(), adminClaims); err == nil {
		t.Fatal("nilSvc.RejectTask expected error")
	}
	if _, err := nilSvc.DequeueForServer(context.Background(), uuid.New()); err == nil {
		t.Fatal("nilSvc.DequeueForServer expected error")
	}
	if _, err := nilSvc.ReportTaskResult(context.Background(), uuid.New(), uuid.New(), StatusSucceeded, nil); err == nil {
		t.Fatal("nilSvc.ReportTaskResult expected error")
	}
	if err := nilSvc.Trigger(context.Background(), uuid.New(), alerts.AlertRule{}); err == nil {
		t.Fatal("nilSvc.Trigger expected error")
	}

	// Extra allowlist & tail branch coverage.
	caps := &servers.Capabilities{AllowedServices: []string{"nginx"}, AllowedContainers: []string{"api"}}
	if got := actionTargetKey(ActionServiceList, nil); got != ActionServiceList {
		t.Fatalf("actionTargetKey(service.list) = %q", got)
	}
	if err := ValidateAction(ActionDockerLogs, map[string]any{"container": "api", "tail": int32(5)}, caps); err != nil {
		t.Fatalf("int32 tail err = %v", err)
	}
	if err := ValidateAction(ActionDockerLogs, map[string]any{"container": "api", "tail": int64(5)}, caps); err != nil {
		t.Fatalf("int64 tail err = %v", err)
	}
	if err := ValidateAction(ActionDockerLogs, map[string]any{"container": "api", "tail": "bad"}, caps); !errors.Is(err, ErrInvalidParams) {
		t.Fatalf("string tail err = %v, want ErrInvalidParams", err)
	}
	if err := ValidateAction(ActionServiceRestart, map[string]any{"service": ""}, caps); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("empty service err = %v, want ErrInvalidTarget", err)
	}
	if np := normalizeParams(ActionServiceRestart, map[string]any{"target": "nginx"}); np["service"] != "nginx" {
		t.Fatalf("normalizeParams service target alias = %+v", np)
	}
	if np := normalizeParams(ActionDockerLogs, map[string]any{"target": "api"}); np["container"] != "api" || np["tail"] != DefaultDockerLogsTail {
		t.Fatalf("normalizeParams docker.logs target alias = %+v", np)
	}
	if got := actionTargetKey(ActionDockerLogs, map[string]any{"container": "api"}); got != "docker.logs:api" {
		t.Fatalf("actionTargetKey(docker.logs) = %q", got)
	}

	// Handler nil-svc & edge validation paths.
	nilH := NewHandler(nil)
	for _, tc := range []struct {
		fn  http.HandlerFunc
		req *http.Request
	}{
		{nilH.CreateAction, httptest.NewRequest(http.MethodPost, "/", nil)},
		{nilH.ListTasks, httptest.NewRequest(http.MethodGet, "/", nil)},
		{nilH.ApproveTask, httptest.NewRequest(http.MethodPost, "/", nil)},
		{nilH.RejectTask, httptest.NewRequest(http.MethodPost, "/", nil)},
		{nilH.ReportTaskResult, httptest.NewRequest(http.MethodPost, "/", nil)},
	} {
		rec := httptest.NewRecorder()
		tc.fn(rec, tc.req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("nil handler expected 500, got %d", rec.Code)
		}
	}

	// CreateAction missing claims -> 401, invalid subject -> 401.
	unauthRec := httptest.NewRecorder()
	env.handler.CreateAction(unauthRec, httptest.NewRequest(http.MethodPost, "/api/v1/servers/"+srv.ServerID.String()+"/actions", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("CreateAction unauth = %d, want 401", unauthRec.Code)
	}
	badSubReq := httptest.NewRequest(http.MethodPost, "/api/v1/servers/"+srv.ServerID.String()+"/actions", nil)
	badSubReq = badSubReq.WithContext(auth.WithClaims(badSubReq.Context(), auth.Claims{Role: auth.RoleAdmin}))
	badSubRec := httptest.NewRecorder()
	env.handler.CreateAction(badSubRec, badSubReq)
	if badSubRec.Code != http.StatusUnauthorized {
		t.Fatalf("CreateAction invalid subject = %d, want 401", badSubRec.Code)
	}

	// ReportTaskResult bad task uuid -> 400.
	badTaskReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/not-a-uuid/result", bytes.NewBufferString(`{"status":"succeeded"}`))
	badTaskReq.SetPathValue("id", "not-a-uuid")
	badTaskReq.Header.Set("X-Agent-ID", srv.AgentID.String())
	badTaskReq.Header.Set("X-Agent-Secret", srv.AgentSecret)
	badTaskRec := httptest.NewRecorder()
	env.handler.ReportTaskResult(badTaskRec, badTaskReq)
	if badTaskRec.Code != http.StatusBadRequest {
		t.Fatalf("ReportTaskResult bad task uuid = %d, want 400", badTaskRec.Code)
	}
}

func TestActionsPGStoreIntegration(t *testing.T) {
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

	var serverID, admin1, admin2 uuid.UUID
	if err := pool.QueryRow(ctx, `
		INSERT INTO servers (name, hostname, ip, os, tags, status)
		VALUES ($1, 'pg-act.local', '10.40.0.1', 'linux', ARRAY['production'], 'online')
		RETURNING id
	`, "pg-act-"+uuid.NewString()[:8]).Scan(&serverID); err != nil {
		t.Fatalf("insert test server: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, role) VALUES ($1, 'h', 'admin') RETURNING id
	`, "pg-adm1-"+uuid.NewString()+"@example.com").Scan(&admin1); err != nil {
		t.Fatalf("insert admin1: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, role) VALUES ($1, 'h', 'admin') RETURNING id
	`, "pg-adm2-"+uuid.NewString()+"@example.com").Scan(&admin2); err != nil {
		t.Fatalf("insert admin2: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM servers WHERE id = $1`, serverID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`, []uuid.UUID{admin1, admin2})
	})

	pg := NewPGStore(pool)

	// 1. Pending task -> self-approval blocked -> second admin approves -> dequeue -> complete.
	t1, err := pg.CreateTask(ctx, Task{
		ServerID:         serverID,
		Action:           ActionServiceRestart,
		Params:           map[string]any{"service": "nginx"},
		Status:           StatusPendingApproval,
		RequiresApproval: true,
		RequestedBy:      &admin1,
		Source:           SourceManual,
		Attempt:          1,
	})
	if err != nil {
		t.Fatalf("CreateTask t1: %v", err)
	}

	got, err := pg.GetTask(ctx, t1.ID)
	if err != nil || got.ID != t1.ID {
		t.Fatalf("GetTask = %+v, err=%v", got, err)
	}
	if _, err := pg.ApproveTask(ctx, t1.ID, admin1); !errors.Is(err, ErrSelfApprovalForbidden) {
		t.Fatalf("self ApproveTask err = %v, want ErrSelfApprovalForbidden", err)
	}
	approved, err := pg.ApproveTask(ctx, t1.ID, admin2)
	if err != nil || approved.Status != StatusQueued {
		t.Fatalf("ApproveTask = %+v, err=%v", approved, err)
	}

	dequeued, err := pg.DequeueQueuedTasks(ctx, serverID)
	if err != nil || len(dequeued) != 1 || dequeued[0].Status != StatusDispatched {
		t.Fatalf("DequeueQueuedTasks = %+v, err=%v", dequeued, err)
	}

	completed, err := pg.CompleteTask(ctx, t1.ID, serverID, StatusSucceeded, json.RawMessage(`{"ok":true}`))
	if err != nil || completed.Status != StatusSucceeded {
		t.Fatalf("CompleteTask = %+v, err=%v", completed, err)
	}

	// 2. Second pending task -> RejectTask + ListTasks filters.
	t2, err := pg.CreateTask(ctx, Task{
		ServerID:         serverID,
		Action:           ActionDockerStop,
		Params:           map[string]any{"container": "api"},
		Status:           StatusPendingApproval,
		RequiresApproval: true,
		RequestedBy:      &admin1,
		Source:           SourceManual,
		Attempt:          1,
	})
	if err != nil {
		t.Fatalf("CreateTask t2: %v", err)
	}
	rejected, err := pg.RejectTask(ctx, t2.ID)
	if err != nil || rejected.Status != StatusRejected {
		t.Fatalf("RejectTask = %+v, err=%v", rejected, err)
	}

	listed, err := pg.ListTasks(ctx, ListTasksFilter{ServerID: &serverID, Source: SourceManual, Limit: 10})
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListTasks = %d, err=%v", len(listed), err)
	}
}
