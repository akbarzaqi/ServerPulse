package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	ActorUser   = "user"
	ActorSystem = "system"
	ActorAgent  = "agent"

	defaultListLimit = 100
	maxListLimit     = 500
)

// Entry represents a single immutable audit log record.
type Entry struct {
	ID         int64          `json:"id"`
	UserID     *uuid.UUID     `json:"user_id,omitempty"`
	ActorType  string         `json:"actor_type"`
	Action     string         `json:"action"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	Detail     map[string]any `json:"detail"`
	CreatedAt  time.Time      `json:"created_at"`
}

// ListFilter specifies optional filters for querying audit_logs.
type ListFilter struct {
	Action string
	Actor  string
	From   *time.Time
	To     *time.Time
	Limit  int
	Offset int
}

// Logger is the append-only audit logging interface consumed by other packages.
type Logger interface {
	Record(ctx context.Context, entry Entry) error
}

// Repository combines append-only audit recording with read-only querying.
type Repository interface {
	Logger
	List(ctx context.Context, filter ListFilter) ([]Entry, error)
}

// Store is a PostgreSQL-backed append-only audit log store.
// It intentionally exposes no Update or Delete methods; PostgreSQL also enforces
// immutability via the trg_audit_logs_immutable trigger.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a new PostgreSQL audit Store.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Record inserts a new immutable row into audit_logs.
func (s *Store) Record(ctx context.Context, entry Entry) error {
	if s.pool == nil {
		return errors.New("audit store: nil database pool")
	}

	actorType := strings.TrimSpace(entry.ActorType)
	if actorType == "" {
		if entry.UserID != nil {
			actorType = ActorUser
		} else {
			actorType = ActorSystem
		}
	}
	switch actorType {
	case ActorUser, ActorSystem, ActorAgent:
	default:
		return fmt.Errorf("audit store: invalid actor_type %q", actorType)
	}

	if strings.TrimSpace(entry.Action) == "" {
		return errors.New("audit store: action is required")
	}
	if strings.TrimSpace(entry.TargetType) == "" {
		return errors.New("audit store: target_type is required")
	}
	if strings.TrimSpace(entry.TargetID) == "" {
		return errors.New("audit store: target_id is required")
	}

	detail := entry.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	detailJSON, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("audit store: marshal detail: %w", err)
	}

	_, err = s.pool.Exec(ctx, `
		INSERT INTO audit_logs (user_id, actor_type, action, target_type, target_id, detail)
		VALUES ($1, $2, $3, $4, $5, $6)
	`, entry.UserID, actorType, entry.Action, entry.TargetType, entry.TargetID, detailJSON)
	if err != nil {
		return fmt.Errorf("audit store: insert: %w", err)
	}
	return nil
}

// List queries audit_logs with optional action, actor, and time range filters.
func (s *Store) List(ctx context.Context, filter ListFilter) ([]Entry, error) {
	if s.pool == nil {
		return nil, errors.New("audit store: nil database pool")
	}

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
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

	if a := strings.TrimSpace(filter.Action); a != "" {
		clauses = append(clauses, fmt.Sprintf("action = $%d", argIdx))
		args = append(args, a)
		argIdx++
	}
	if actor := strings.TrimSpace(filter.Actor); actor != "" {
		clauses = append(clauses, fmt.Sprintf("(user_id::text = $%d OR actor_type = $%d)", argIdx, argIdx))
		args = append(args, actor)
		argIdx++
	}
	if filter.From != nil {
		clauses = append(clauses, fmt.Sprintf("created_at >= $%d", argIdx))
		args = append(args, *filter.From)
		argIdx++
	}
	if filter.To != nil {
		clauses = append(clauses, fmt.Sprintf("created_at <= $%d", argIdx))
		args = append(args, *filter.To)
		argIdx++
	}

	query := `SELECT id, user_id, actor_type, action, target_type, target_id, detail, created_at FROM audit_logs`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d", argIdx, argIdx+1)
	args = append(args, limit, offset)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("audit store: query: %w", err)
	}
	defer rows.Close()

	entries := make([]Entry, 0)
	for rows.Next() {
		var (
			e         Entry
			rawDetail []byte
		)
		if err := rows.Scan(&e.ID, &e.UserID, &e.ActorType, &e.Action, &e.TargetType, &e.TargetID, &rawDetail, &e.CreatedAt); err != nil {
			return nil, fmt.Errorf("audit store: scan: %w", err)
		}
		if len(rawDetail) > 0 {
			if err := json.Unmarshal(rawDetail, &e.Detail); err != nil {
				return nil, fmt.Errorf("audit store: unmarshal detail: %w", err)
			}
		} else {
			e.Detail = map[string]any{}
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit store: rows: %w", err)
	}

	return entries, nil
}
