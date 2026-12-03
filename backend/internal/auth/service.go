package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/platform"
)

const (
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	RoleViewer   = "viewer"

	TokenTypeAccess  = "access"
	TokenTypeRefresh = "refresh"

	AccessTokenTTL    = 15 * time.Minute
	RefreshTokenTTL   = 7 * 24 * time.Hour
	RefreshCookieName = "sp_refresh_token"

	DemoUserEmail = "demo@serverpulse.local"

	revokedKeyPrefix = "auth:revoked:"
)

var (
	demoUserID = uuid.MustParse("00000000-0000-4000-8000-00000000de00")

	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrUserInactive       = errors.New("user account is inactive")
	ErrUserNotFound       = errors.New("user not found")
	ErrInvalidToken       = errors.New("invalid or expired token")
	ErrTokenRevoked       = errors.New("token has been revoked")
	ErrDemoDisabled       = errors.New("demo mode is disabled")
)

// Claims represents the JWT claims signed and verified by ServerPulse.
type Claims struct {
	Email     string `json:"email"`
	Role      string `json:"role"`
	TokenType string `json:"typ,omitempty"`
	jwt.RegisteredClaims
}

// User is the authenticated user projection read from the users table.
type User struct {
	ID           uuid.UUID `json:"id"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
}

// TokenPair contains an access token and refresh token.
type TokenPair struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int64
}

// UserStore loads user records for authentication.
type UserStore interface {
	GetByEmail(ctx context.Context, email string) (User, error)
	GetByID(ctx context.Context, id uuid.UUID) (User, error)
}

// PGUserStore implements UserStore against PostgreSQL.
type PGUserStore struct {
	pool *pgxpool.Pool
}

// NewPGUserStore returns a PostgreSQL-backed UserStore.
func NewPGUserStore(pool *pgxpool.Pool) *PGUserStore {
	return &PGUserStore{pool: pool}
}

func (s *PGUserStore) GetByEmail(ctx context.Context, email string) (User, error) {
	if s.pool == nil {
		return User{}, errors.New("auth user store: nil database pool")
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id, email, password_hash, role, is_active, created_at
		FROM users
		WHERE email = $1
	`, email).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("auth user store: get by email: %w", err)
	}
	return u, nil
}

func (s *PGUserStore) GetByID(ctx context.Context, id uuid.UUID) (User, error) {
	if s.pool == nil {
		return User{}, errors.New("auth user store: nil database pool")
	}
	var u User
	err := s.pool.QueryRow(ctx, `
		SELECT id, email, password_hash, role, is_active, created_at
		FROM users
		WHERE id = $1
	`, id).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &u.IsActive, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("auth user store: get by id: %w", err)
	}
	return u, nil
}

// Service handles credential verification, JWT signing/parsing, and Redis refresh-token revocation.
type Service struct {
	jwtSecret []byte
	demoMode  bool
	users     UserStore
	rdb       *redis.Client
	audit     audit.Logger
}

// NewService creates a new auth Service.
func NewService(cfg platform.Config, users UserStore, rdb *redis.Client, auditLogger audit.Logger) *Service {
	return &Service{
		jwtSecret: []byte(cfg.JWTSecret),
		demoMode:  cfg.DemoMode,
		users:     users,
		rdb:       rdb,
		audit:     auditLogger,
	}
}

// Login verifies email/password with bcrypt and issues an access + refresh JWT pair.
func (s *Service) Login(ctx context.Context, email, password string) (TokenPair, User, error) {
	normalized := strings.TrimSpace(strings.ToLower(email))
	if normalized == "" || password == "" {
		return TokenPair{}, User{}, ErrInvalidCredentials
	}
	if s.users == nil {
		return TokenPair{}, User{}, errors.New("auth service: nil user store")
	}

	u, err := s.users.GetByEmail(ctx, normalized)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return TokenPair{}, User{}, ErrInvalidCredentials
		}
		return TokenPair{}, User{}, err
	}

	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return TokenPair{}, User{}, ErrInvalidCredentials
	}
	if !u.IsActive {
		return TokenPair{}, User{}, ErrUserInactive
	}

	pair, err := s.issueTokenPair(u)
	if err != nil {
		return TokenPair{}, User{}, err
	}

	s.recordAudit(ctx, audit.Entry{
		UserID:     &u.ID,
		ActorType:  audit.ActorUser,
		Action:     "auth.login",
		TargetType: "user",
		TargetID:   u.ID.String(),
		Detail:     map[string]any{"email": u.Email, "role": u.Role},
	})

	return pair, u, nil
}

// DemoLogin issues a read-only viewer session when DEMO_MODE=true.
func (s *Service) DemoLogin(ctx context.Context) (TokenPair, User, error) {
	if !s.demoMode {
		return TokenPair{}, User{}, ErrDemoDisabled
	}

	var (
		u        User
		isDBUser bool
	)
	if s.users != nil {
		if found, err := s.users.GetByEmail(ctx, DemoUserEmail); err == nil && found.IsActive {
			u = found
			u.Role = RoleViewer
			isDBUser = true
		}
	}
	if !isDBUser {
		u = User{
			ID:        demoUserID,
			Email:     DemoUserEmail,
			Role:      RoleViewer,
			IsActive:  true,
			CreatedAt: time.Now().UTC(),
		}
	}

	pair, err := s.issueTokenPair(u)
	if err != nil {
		return TokenPair{}, User{}, err
	}

	entry := audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "auth.demo_login",
		TargetType: "user",
		TargetID:   u.ID.String(),
		Detail:     map[string]any{"email": u.Email, "role": u.Role},
	}
	if isDBUser {
		entry.UserID = &u.ID
		entry.ActorType = audit.ActorUser
	}
	s.recordAudit(ctx, entry)

	return pair, u, nil
}

// Logout revokes the supplied refresh token JTI in Redis until its expiration.
func (s *Service) Logout(ctx context.Context, refreshToken string, actor *Claims) error {
	var targetID string
	var actorUID *uuid.UUID
	actorType := audit.ActorSystem

	if actor != nil {
		targetID = actor.Subject
		if uid, err := uuid.Parse(actor.Subject); err == nil && uid != demoUserID {
			actorUID = &uid
			actorType = audit.ActorUser
		}
	}

	if refreshToken != "" {
		claims, err := s.parseToken(refreshToken, TokenTypeRefresh)
		if err == nil && claims.ID != "" {
			if targetID == "" {
				targetID = claims.Subject
			}
			if actorUID == nil {
				if uid, parseErr := uuid.Parse(claims.Subject); parseErr == nil && uid != demoUserID {
					actorUID = &uid
					actorType = audit.ActorUser
				}
			}
			if err := s.revokeJTI(ctx, claims.ID, claims.ExpiresAt); err != nil {
				return err
			}
		}
	}

	if targetID == "" {
		targetID = "anonymous"
	}
	s.recordAudit(ctx, audit.Entry{
		UserID:     actorUID,
		ActorType:  actorType,
		Action:     "auth.logout",
		TargetType: "user",
		TargetID:   targetID,
		Detail:     map[string]any{},
	})

	return nil
}

// ParseAccessToken verifies an HS256 access JWT and returns its claims.
func (s *Service) ParseAccessToken(tokenStr string) (Claims, error) {
	return s.parseToken(tokenStr, TokenTypeAccess)
}

// ParseRefreshToken verifies an HS256 refresh JWT and checks Redis revocation state.
func (s *Service) ParseRefreshToken(ctx context.Context, tokenStr string) (Claims, error) {
	claims, err := s.parseToken(tokenStr, TokenTypeRefresh)
	if err != nil {
		return Claims{}, err
	}
	revoked, err := s.IsRevoked(ctx, claims.ID)
	if err != nil {
		return Claims{}, err
	}
	if revoked {
		return Claims{}, ErrTokenRevoked
	}
	return claims, nil
}

// IsRevoked reports whether a refresh token JTI has been revoked in Redis.
func (s *Service) IsRevoked(ctx context.Context, jti string) (bool, error) {
	if s.rdb == nil || jti == "" {
		return false, nil
	}
	n, err := s.rdb.Exists(ctx, revokedKeyPrefix+jti).Result()
	if err != nil {
		return false, fmt.Errorf("auth service: check revoked jti: %w", err)
	}
	return n > 0, nil
}

func (s *Service) revokeJTI(ctx context.Context, jti string, exp *jwt.NumericDate) error {
	if s.rdb == nil || jti == "" {
		return nil
	}
	ttl := RefreshTokenTTL
	if exp != nil {
		remaining := time.Until(exp.Time)
		if remaining <= 0 {
			return nil
		}
		ttl = remaining
	}
	if err := s.rdb.Set(ctx, revokedKeyPrefix+jti, "1", ttl).Err(); err != nil {
		return fmt.Errorf("auth service: revoke jti: %w", err)
	}
	return nil
}

func (s *Service) issueTokenPair(u User) (TokenPair, error) {
	now := time.Now().UTC()

	accessToken, err := s.signToken(Claims{
		Email:     u.Email,
		Role:      u.Role,
		TokenType: TokenTypeAccess,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   u.ID.String(),
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(AccessTokenTTL)),
		},
	})
	if err != nil {
		return TokenPair{}, fmt.Errorf("auth service: sign access token: %w", err)
	}

	refreshToken, err := s.signToken(Claims{
		Email:     u.Email,
		Role:      u.Role,
		TokenType: TokenTypeRefresh,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   u.ID.String(),
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(RefreshTokenTTL)),
		},
	})
	if err != nil {
		return TokenPair{}, fmt.Errorf("auth service: sign refresh token: %w", err)
	}

	return TokenPair{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    int64(AccessTokenTTL.Seconds()),
	}, nil
}

func (s *Service) signToken(claims Claims) (string, error) {
	if len(s.jwtSecret) == 0 {
		return "", errors.New("empty jwt secret")
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(s.jwtSecret)
}

func (s *Service) parseToken(tokenStr, expectedType string) (Claims, error) {
	if len(s.jwtSecret) == 0 {
		return Claims{}, ErrInvalidToken
	}
	if strings.TrimSpace(tokenStr) == "" {
		return Claims{}, ErrInvalidToken
	}

	var claims Claims
	token, err := jwt.ParseWithClaims(tokenStr, &claims, func(t *jwt.Token) (any, error) {
		if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %s", t.Method.Alg())
		}
		return s.jwtSecret, nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !token.Valid {
		return Claims{}, ErrInvalidToken
	}
	if expectedType != "" && claims.TokenType != expectedType {
		return Claims{}, ErrInvalidToken
	}
	if claims.Subject == "" {
		return Claims{}, ErrInvalidToken
	}
	return claims, nil
}

func (s *Service) recordAudit(ctx context.Context, entry audit.Entry) {
	if s.audit == nil {
		return
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		slog.ErrorContext(ctx, "failed to record audit log", "action", entry.Action, "target_id", entry.TargetID, "error", err)
	}
}
