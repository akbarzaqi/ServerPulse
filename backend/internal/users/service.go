package users

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
)

var (
	ErrNotFound     = errors.New("user not found")
	ErrEmailExists  = errors.New("email already exists")
	ErrInvalidInput = errors.New("invalid user input")
)

// User represents a ServerPulse user account.
type User struct {
	ID           uuid.UUID `json:"id"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
}

// CreateInput defines the payload for creating a new user.
type CreateInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

// UpdateInput defines the partial update payload for PATCH /api/v1/users/:id.
type UpdateInput struct {
	Role     *string `json:"role,omitempty"`
	IsActive *bool   `json:"is_active,omitempty"`
}

// Store defines persistence operations for user management.
type Store interface {
	Count(ctx context.Context) (int64, error)
	List(ctx context.Context) ([]User, error)
	GetByID(ctx context.Context, id uuid.UUID) (User, error)
	GetByEmail(ctx context.Context, email string) (User, error)
	Create(ctx context.Context, email, passwordHash, role string) (User, error)
	Update(ctx context.Context, id uuid.UUID, role *string, isActive *bool) (User, error)
}

// PGStore implements Store against PostgreSQL.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore creates a new PostgreSQL-backed user Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (s *PGStore) Count(ctx context.Context) (int64, error) {
	if s.pool == nil {
		return 0, errors.New("users store: nil database pool")
	}
	var count int64
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return 0, fmt.Errorf("users store: count: %w", err)
	}
	return count, nil
}

func (s *PGStore) List(ctx context.Context) ([]User, error) {
	if s.pool == nil {
		return nil, errors.New("users store: nil database pool")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, email, password_hash, role, is_active, created_at
		FROM users
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("users store: list: %w", err)
	}
	defer rows.Close()

	out := make([]User, 0)
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("users store: scan: %w", err)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("users store: rows: %w", err)
	}
	return out, nil
}

func (s *PGStore) GetByID(ctx context.Context, id uuid.UUID) (User, error) {
	if s.pool == nil {
		return User{}, errors.New("users store: nil database pool")
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id, email, password_hash, role, is_active, created_at
		FROM users
		WHERE id = $1
	`, id).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("users store: get by id: %w", err)
	}
	return u, nil
}

func (s *PGStore) GetByEmail(ctx context.Context, email string) (User, error) {
	if s.pool == nil {
		return User{}, errors.New("users store: nil database pool")
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id, email, password_hash, role, is_active, created_at
		FROM users
		WHERE email = $1
	`, email).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("users store: get by email: %w", err)
	}
	return u, nil
}

func (s *PGStore) Create(ctx context.Context, email, passwordHash, role string) (User, error) {
	if s.pool == nil {
		return User{}, errors.New("users store: nil database pool")
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, role)
		VALUES ($1, $2, $3)
		RETURNING id, email, password_hash, role, is_active, created_at
	`, email, passwordHash, role).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return User{}, ErrEmailExists
		}
		return User{}, fmt.Errorf("users store: create: %w", err)
	}
	return u, nil
}

func (s *PGStore) Update(ctx context.Context, id uuid.UUID, role *string, isActive *bool) (User, error) {
	if s.pool == nil {
		return User{}, errors.New("users store: nil database pool")
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		UPDATE users
		SET role = COALESCE($2, role),
		    is_active = COALESCE($3, is_active)
		WHERE id = $1
		RETURNING id, email, password_hash, role, is_active, created_at
	`, id, role, isActive).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("users store: update: %w", err)
	}
	return u, nil
}

// TokenInvalidator invalidates previously issued JWTs for a user when role or active state changes.
type TokenInvalidator interface {
	InvalidateUser(ctx context.Context, userID uuid.UUID) error
}

// ServiceOption configures a users Service.
type ServiceOption func(*Service)

// WithTokenInvalidator attaches a TokenInvalidator invoked when user role or is_active changes.
func WithTokenInvalidator(inv TokenInvalidator) ServiceOption {
	return func(s *Service) {
		s.invalidator = inv
	}
}

// Service implements user management business logic and audit logging.
type Service struct {
	store       Store
	audit       audit.Logger
	invalidator TokenInvalidator
}

// NewService creates a new users Service.
func NewService(store Store, auditLogger audit.Logger, opts ...ServiceOption) *Service {
	s := &Service{
		store: store,
		audit: auditLogger,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// BootstrapAdmin creates the initial admin user only when the users table is empty.
func (s *Service) BootstrapAdmin(ctx context.Context, email, password string) error {
	count, err := s.store.Count(ctx)
	if err != nil {
		return fmt.Errorf("bootstrap admin: count users: %w", err)
	}
	if count > 0 {
		return nil
	}

	normalized := strings.TrimSpace(strings.ToLower(email))
	if !isValidEmail(normalized) || len(password) < 8 {
		return fmt.Errorf("%w: valid email and password (>= 8 chars) required for bootstrap admin", ErrInvalidInput)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return fmt.Errorf("%w: password exceeds maximum length of 72 bytes", ErrInvalidInput)
		}
		return fmt.Errorf("bootstrap admin: hash password: %w", err)
	}

	u, err := s.store.Create(ctx, normalized, string(hash), auth.RoleAdmin)
	if err != nil {
		if errors.Is(err, ErrEmailExists) {
			return nil
		}
		return fmt.Errorf("bootstrap admin: create user: %w", err)
	}

	s.recordAudit(ctx, audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "user.bootstrap_admin",
		TargetType: "user",
		TargetID:   u.ID.String(),
		Detail:     map[string]any{"email": u.Email, "role": u.Role},
	})
	return nil
}

// List returns all users.
func (s *Service) List(ctx context.Context) ([]User, error) {
	return s.store.List(ctx)
}

// Create validates input, hashes the password with bcrypt, creates the user, and records an audit log entry.
func (s *Service) Create(ctx context.Context, actorID *uuid.UUID, input CreateInput) (User, error) {
	email := strings.TrimSpace(strings.ToLower(input.Email))
	if !isValidEmail(email) {
		return User{}, fmt.Errorf("%w: invalid email", ErrInvalidInput)
	}
	if len(input.Password) < 8 {
		return User{}, fmt.Errorf("%w: password must be at least 8 characters", ErrInvalidInput)
	}
	role := strings.TrimSpace(strings.ToLower(input.Role))
	if !isValidRole(role) {
		return User{}, fmt.Errorf("%w: role must be admin, operator, or viewer", ErrInvalidInput)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		if errors.Is(err, bcrypt.ErrPasswordTooLong) {
			return User{}, fmt.Errorf("%w: password exceeds maximum length of 72 bytes", ErrInvalidInput)
		}
		return User{}, fmt.Errorf("users service: hash password: %w", err)
	}

	u, err := s.store.Create(ctx, email, string(hash), role)
	if err != nil {
		return User{}, err
	}

	actorType := audit.ActorSystem
	if actorID != nil {
		actorType = audit.ActorUser
	}
	s.recordAudit(ctx, audit.Entry{
		UserID:     actorID,
		ActorType:  actorType,
		Action:     "user.create",
		TargetType: "user",
		TargetID:   u.ID.String(),
		Detail:     map[string]any{"email": u.Email, "role": u.Role},
	})
	return u, nil
}

// Update modifies a user's role and/or active status and records an audit log entry.
func (s *Service) Update(ctx context.Context, actorID *uuid.UUID, targetID uuid.UUID, input UpdateInput) (User, error) {
	if input.Role == nil && input.IsActive == nil {
		return User{}, fmt.Errorf("%w: at least one of role or is_active is required", ErrInvalidInput)
	}

	var normalizedRole *string
	detail := map[string]any{}

	if input.Role != nil {
		r := strings.TrimSpace(strings.ToLower(*input.Role))
		if !isValidRole(r) {
			return User{}, fmt.Errorf("%w: role must be admin, operator, or viewer", ErrInvalidInput)
		}
		normalizedRole = &r
		detail["role"] = r
	}
	if input.IsActive != nil {
		detail["is_active"] = *input.IsActive
	}

	prev, err := s.store.GetByID(ctx, targetID)
	if err != nil {
		return User{}, err
	}

	u, err := s.store.Update(ctx, targetID, normalizedRole, input.IsActive)
	if err != nil {
		return User{}, err
	}

	if s.invalidator != nil && (prev.Role != u.Role || prev.IsActive != u.IsActive) {
		if invErr := s.invalidator.InvalidateUser(ctx, u.ID); invErr != nil {
			slog.ErrorContext(ctx, "failed to invalidate user tokens after update", "user_id", u.ID, "error", invErr)
		}
	}

	actorType := audit.ActorSystem
	if actorID != nil {
		actorType = audit.ActorUser
	}
	s.recordAudit(ctx, audit.Entry{
		UserID:     actorID,
		ActorType:  actorType,
		Action:     "user.update",
		TargetType: "user",
		TargetID:   u.ID.String(),
		Detail:     detail,
	})
	return u, nil
}

func (s *Service) recordAudit(ctx context.Context, entry audit.Entry) {
	if s.audit == nil {
		return
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		slog.ErrorContext(ctx, "failed to record audit log", "action", entry.Action, "target_id", entry.TargetID, "error", err)
	}
}

func isValidEmail(email string) bool {
	at := strings.IndexByte(email, '@')
	return at > 0 && at < len(email)-1 && !strings.ContainsAny(email, " \t\n\r")
}

func isValidRole(role string) bool {
	switch role {
	case auth.RoleAdmin, auth.RoleOperator, auth.RoleViewer:
		return true
	default:
		return false
	}
}
