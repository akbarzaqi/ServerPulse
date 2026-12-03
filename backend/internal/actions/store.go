package actions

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
	StatusPendingApproval = "pending_approval"
	StatusQueued          = "queued"
	StatusDispatched      = "dispatched"
	StatusSucceeded       = "succeeded"
	StatusFailed          = "failed"
	StatusRejected        = "rejected"
	StatusExpired         = "expired"

	SourceManual          = "manual"
	SourceAutoRemediation = "auto_remediation"

	defaultTasksLimit = 100
	maxTasksLimit     = 500
)

var (
	ErrTaskNotFound          = errors.New("task not found")
	ErrInvalidTaskState      = errors.New("task is not in a valid state for this transition")
	ErrSelfApprovalForbidden = errors.New("requesting admin cannot approve their own task")
	ErrApprovalForbidden     = errors.New("admin role is required to approve or reject tasks")
	ErrTaskForbidden         = errors.New("task does not belong to this server")
)

// Task represents an operational command queued for a host agent.
type Task struct {
	ID               uuid.UUID       `json:"id"`
	ServerID         uuid.UUID       `json:"server_id"`
	Action           string          `json:"action"`
	Params           map[string]any  `json:"params"`
	Status           string          `json:"status"`
	RequiresApproval bool            `json:"requires_approval"`
	RequestedBy      *uuid.UUID      `json:"requested_by,omitempty"`
	ApprovedBy       *uuid.UUID      `json:"approved_by,omitempty"`
	Source           string          `json:"source"`
	Attempt          int             `json:"attempt"`
	Result           json.RawMessage `json:"result,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// ListTasksFilter specifies optional filters for listing tasks.
type ListTasksFilter struct {
	ServerID *uuid.UUID
	Status   string
	Source   string
	Limit    int
	Offset   int
}

// Store defines persistence operations for operational tasks.
type Store interface {
	CreateTask(ctx context.Context, task Task) (Task, error)
	GetTask(ctx context.Context, id uuid.UUID) (Task, error)
	ListTasks(ctx context.Context, filter ListTasksFilter) ([]Task, error)
	ApproveTask(ctx context.Context, id uuid.UUID, approverID uuid.UUID) (Task, error)
	RejectTask(ctx context.Context, id uuid.UUID) (Task, error)
	DequeueQueuedTasks(ctx context.Context, serverID uuid.UUID) ([]Task, error)
	CompleteTask(ctx context.Context, id uuid.UUID, serverID uuid.UUID, status string, result json.RawMessage) (Task, error)
}

// PGStore is a PostgreSQL-backed implementation of Store.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore creates a new PostgreSQL actions Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (s *PGStore) CreateTask(ctx context.Context, task Task) (Task, error) {
	if s.pool == nil {
		return Task{}, errors.New("actions store: nil database pool")
	}

	params := task.Params
	if params == nil {
		params = map[string]any{}
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return Task{}, fmt.Errorf("actions store: marshal params: %w", err)
	}

	source := task.Source
	if source == "" {
		source = SourceManual
	}
	attempt := task.Attempt
	if attempt <= 0 {
		attempt = 1
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO tasks (
			server_id, action, params, status, requires_approval,
			requested_by, approved_by, source, attempt
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, server_id, action, params, status, requires_approval,
		          requested_by, approved_by, source, attempt, result, created_at, updated_at
	`, task.ServerID, task.Action, paramsJSON, task.Status, task.RequiresApproval,
		task.RequestedBy, task.ApprovedBy, source, attempt)

	return scanTaskRow(row)
}

func (s *PGStore) GetTask(ctx context.Context, id uuid.UUID) (Task, error) {
	if s.pool == nil {
		return Task{}, errors.New("actions store: nil database pool")
	}
	row := s.pool.QueryRow(ctx, `
		SELECT id, server_id, action, params, status, requires_approval,
		       requested_by, approved_by, source, attempt, result, created_at, updated_at
		FROM tasks
		WHERE id = $1
	`, id)
	tk, err := scanTaskRow(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Task{}, ErrTaskNotFound
		}
		return Task{}, err
	}
	return tk, nil
}

func (s *PGStore) ListTasks(ctx context.Context, filter ListTasksFilter) ([]Task, error) {
	if s.pool == nil {
		return nil, errors.New("actions store: nil database pool")
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultTasksLimit
	}
	if limit > maxTasksLimit {
		limit = maxTasksLimit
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
	if filter.ServerID != nil {
		clauses = append(clauses, fmt.Sprintf("server_id = $%d", argIdx))
		args = append(args, *filter.ServerID)
		argIdx++
	}
	if st := strings.TrimSpace(filter.Status); st != "" {
		clauses = append(clauses, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, st)
		argIdx++
	}
	if src := strings.TrimSpace(filter.Source); src != "" {
		clauses = append(clauses, fmt.Sprintf("source = $%d", argIdx))
		args = append(args, src)
		argIdx++
	}

	query := `
		SELECT id, server_id, action, params, status, requires_approval,
		       requested_by, approved_by, source, attempt, result, created_at, updated_at
		FROM tasks`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d", argIdx, argIdx+1)
	args = append(args, limit, offset)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("actions store: list tasks: %w", err)
	}
	defer rows.Close()

	tasks := make([]Task, 0)
	for rows.Next() {
		tk, err := scanTaskRow(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, tk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("actions store: task rows: %w", err)
	}
	return tasks, nil
}

func (s *PGStore) ApproveTask(ctx context.Context, id uuid.UUID, approverID uuid.UUID) (Task, error) {
	if s.pool == nil {
		return Task{}, errors.New("actions store: nil database pool")
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE tasks
		SET status = $1, approved_by = $2, updated_at = NOW()
		WHERE id = $3 AND status = $4 AND (requested_by IS NULL OR requested_by <> $2)
		RETURNING id, server_id, action, params, status, requires_approval,
		          requested_by, approved_by, source, attempt, result, created_at, updated_at
	`, StatusQueued, approverID, id, StatusPendingApproval)
	tk, err := scanTaskRow(row)
	if err == nil {
		return tk, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Task{}, err
	}

	// Disambiguate why no row was updated.
	existing, getErr := s.GetTask(ctx, id)
	if getErr != nil {
		return Task{}, getErr
	}
	if existing.Status != StatusPendingApproval {
		return Task{}, ErrInvalidTaskState
	}
	if existing.RequestedBy != nil && *existing.RequestedBy == approverID {
		return Task{}, ErrSelfApprovalForbidden
	}
	return Task{}, ErrInvalidTaskState
}

func (s *PGStore) RejectTask(ctx context.Context, id uuid.UUID) (Task, error) {
	if s.pool == nil {
		return Task{}, errors.New("actions store: nil database pool")
	}
	row := s.pool.QueryRow(ctx, `
		UPDATE tasks
		SET status = $1, updated_at = NOW()
		WHERE id = $2 AND status = $3
		RETURNING id, server_id, action, params, status, requires_approval,
		          requested_by, approved_by, source, attempt, result, created_at, updated_at
	`, StatusRejected, id, StatusPendingApproval)
	tk, err := scanTaskRow(row)
	if err == nil {
		return tk, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Task{}, err
	}

	existing, getErr := s.GetTask(ctx, id)
	if getErr != nil {
		return Task{}, getErr
	}
	if existing.Status != StatusPendingApproval {
		return Task{}, ErrInvalidTaskState
	}
	return Task{}, ErrInvalidTaskState
}

func (s *PGStore) DequeueQueuedTasks(ctx context.Context, serverID uuid.UUID) ([]Task, error) {
	if s.pool == nil {
		return nil, errors.New("actions store: nil database pool")
	}
	rows, err := s.pool.Query(ctx, `
		WITH next_tasks AS (
			SELECT id
			FROM tasks
			WHERE server_id = $1 AND status = $2
			ORDER BY created_at ASC, id ASC
			FOR UPDATE SKIP LOCKED
		)
		UPDATE tasks t
		SET status = $3, updated_at = NOW()
		FROM next_tasks
		WHERE t.id = next_tasks.id
		RETURNING t.id, t.server_id, t.action, t.params, t.status, t.requires_approval,
		          t.requested_by, t.approved_by, t.source, t.attempt, t.result, t.created_at, t.updated_at
	`, serverID, StatusQueued, StatusDispatched)
	if err != nil {
		return nil, fmt.Errorf("actions store: dequeue tasks: %w", err)
	}
	defer rows.Close()

	tasks := make([]Task, 0)
	for rows.Next() {
		tk, err := scanTaskRow(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, tk)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("actions store: dequeue rows: %w", err)
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].CreatedAt.Equal(tasks[j].CreatedAt) {
			return tasks[i].ID.String() < tasks[j].ID.String()
		}
		return tasks[i].CreatedAt.Before(tasks[j].CreatedAt)
	})
	return tasks, nil
}

func (s *PGStore) CompleteTask(ctx context.Context, id uuid.UUID, serverID uuid.UUID, status string, result json.RawMessage) (Task, error) {
	if s.pool == nil {
		return Task{}, errors.New("actions store: nil database pool")
	}
	var resultArg any
	if len(result) > 0 {
		resultArg = []byte(result)
	}

	row := s.pool.QueryRow(ctx, `
		UPDATE tasks
		SET status = $1, result = $2, updated_at = NOW()
		WHERE id = $3 AND server_id = $4 AND status = $5
		RETURNING id, server_id, action, params, status, requires_approval,
		          requested_by, approved_by, source, attempt, result, created_at, updated_at
	`, status, resultArg, id, serverID, StatusDispatched)
	tk, err := scanTaskRow(row)
	if err == nil {
		return tk, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Task{}, err
	}

	existing, getErr := s.GetTask(ctx, id)
	if getErr != nil {
		return Task{}, getErr
	}
	if existing.ServerID != serverID {
		return Task{}, ErrTaskForbidden
	}
	return Task{}, ErrInvalidTaskState
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTaskRow(row rowScanner) (Task, error) {
	var (
		tk        Task
		rawParams []byte
		rawResult []byte
	)
	if err := row.Scan(
		&tk.ID, &tk.ServerID, &tk.Action, &rawParams, &tk.Status, &tk.RequiresApproval,
		&tk.RequestedBy, &tk.ApprovedBy, &tk.Source, &tk.Attempt, &rawResult, &tk.CreatedAt, &tk.UpdatedAt,
	); err != nil {
		return Task{}, err
	}
	if len(rawParams) > 0 {
		if err := json.Unmarshal(rawParams, &tk.Params); err != nil {
			return Task{}, fmt.Errorf("actions store: unmarshal params: %w", err)
		}
	} else {
		tk.Params = map[string]any{}
	}
	if len(rawResult) > 0 {
		tk.Result = json.RawMessage(rawResult)
	}
	return tk, nil
}

// MemoryStore is a concurrency-safe in-memory Store intended for unit tests.
type MemoryStore struct {
	mu    sync.Mutex
	tasks map[uuid.UUID]*Task
}

// NewMemoryStore creates an empty in-memory actions Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		tasks: make(map[uuid.UUID]*Task),
	}
}

func (m *MemoryStore) CreateTask(_ context.Context, task Task) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	if task.ID == uuid.Nil {
		task.ID = uuid.New()
	}
	if task.Source == "" {
		task.Source = SourceManual
	}
	if task.Attempt <= 0 {
		task.Attempt = 1
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = task.CreatedAt
	}

	cp := cloneTask(task)
	m.tasks[cp.ID] = &cp
	return cloneTask(cp), nil
}

func (m *MemoryStore) GetTask(_ context.Context, id uuid.UUID) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tk, ok := m.tasks[id]
	if !ok {
		return Task{}, ErrTaskNotFound
	}
	return cloneTask(*tk), nil
}

func (m *MemoryStore) ListTasks(_ context.Context, filter ListTasksFilter) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]Task, 0, len(m.tasks))
	for _, tk := range m.tasks {
		if filter.ServerID != nil && tk.ServerID != *filter.ServerID {
			continue
		}
		if filter.Status != "" && tk.Status != filter.Status {
			continue
		}
		if filter.Source != "" && tk.Source != filter.Source {
			continue
		}
		out = append(out, cloneTask(*tk))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID.String() > out[j].ID.String()
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})

	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= len(out) {
		return []Task{}, nil
	}
	out = out[offset:]

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultTasksLimit
	}
	if limit > maxTasksLimit {
		limit = maxTasksLimit
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ApproveTask(_ context.Context, id uuid.UUID, approverID uuid.UUID) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tk, ok := m.tasks[id]
	if !ok {
		return Task{}, ErrTaskNotFound
	}
	if tk.Status != StatusPendingApproval {
		return Task{}, ErrInvalidTaskState
	}
	if tk.RequestedBy != nil && *tk.RequestedBy == approverID {
		return Task{}, ErrSelfApprovalForbidden
	}

	approverCopy := approverID
	tk.Status = StatusQueued
	tk.ApprovedBy = &approverCopy
	tk.UpdatedAt = time.Now().UTC()
	return cloneTask(*tk), nil
}

func (m *MemoryStore) RejectTask(_ context.Context, id uuid.UUID) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tk, ok := m.tasks[id]
	if !ok {
		return Task{}, ErrTaskNotFound
	}
	if tk.Status != StatusPendingApproval {
		return Task{}, ErrInvalidTaskState
	}

	tk.Status = StatusRejected
	tk.UpdatedAt = time.Now().UTC()
	return cloneTask(*tk), nil
}

func (m *MemoryStore) DequeueQueuedTasks(_ context.Context, serverID uuid.UUID) ([]Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	out := make([]Task, 0)
	for _, tk := range m.tasks {
		if tk.ServerID == serverID && tk.Status == StatusQueued {
			tk.Status = StatusDispatched
			tk.UpdatedAt = now
			out = append(out, cloneTask(*tk))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID.String() < out[j].ID.String()
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) CompleteTask(_ context.Context, id uuid.UUID, serverID uuid.UUID, status string, result json.RawMessage) (Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tk, ok := m.tasks[id]
	if !ok {
		return Task{}, ErrTaskNotFound
	}
	if tk.ServerID != serverID {
		return Task{}, ErrTaskForbidden
	}
	if tk.Status != StatusDispatched {
		return Task{}, ErrInvalidTaskState
	}

	tk.Status = status
	if len(result) > 0 {
		cp := make([]byte, len(result))
		copy(cp, result)
		tk.Result = json.RawMessage(cp)
	}
	tk.UpdatedAt = time.Now().UTC()
	return cloneTask(*tk), nil
}

func cloneTask(tk Task) Task {
	cp := tk
	if tk.Params != nil {
		cp.Params = make(map[string]any, len(tk.Params))
		for k, v := range tk.Params {
			cp.Params[k] = v
		}
	} else {
		cp.Params = map[string]any{}
	}
	if tk.RequestedBy != nil {
		id := *tk.RequestedBy
		cp.RequestedBy = &id
	}
	if tk.ApprovedBy != nil {
		id := *tk.ApprovedBy
		cp.ApprovedBy = &id
	}
	if len(tk.Result) > 0 {
		res := make([]byte, len(tk.Result))
		copy(res, tk.Result)
		cp.Result = json.RawMessage(res)
	}
	return cp
}
