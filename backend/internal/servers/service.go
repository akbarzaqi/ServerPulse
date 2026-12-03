package servers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
)

const secretByteLength = 32

// CreateEnrollmentTokenInput holds parameters for generating a single-use enrollment token.
type CreateEnrollmentTokenInput struct {
	ServerName string
	Tags       []string
	TTL        time.Duration
	CreatedBy  *uuid.UUID
}

// EnrollmentTokenResult contains the one-time raw enrollment token returned to the admin.
type EnrollmentTokenResult struct {
	ID         uuid.UUID `json:"id"`
	Token      string    `json:"token"`
	ServerName string    `json:"server_name"`
	Tags       []string  `json:"tags"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// RegisterAgentInput holds the payload submitted by an agent redeeming an enrollment token.
type RegisterAgentInput struct {
	Token        string       `json:"token"`
	Hostname     string       `json:"hostname"`
	IP           string       `json:"ip"`
	OS           string       `json:"os"`
	Version      string       `json:"version"`
	Capabilities Capabilities `json:"capabilities"`
}

// RegisterAgentResult returns the permanent agent credentials issued upon enrollment.
type RegisterAgentResult struct {
	ServerID    uuid.UUID `json:"server_id"`
	AgentID     uuid.UUID `json:"agent_id"`
	AgentSecret string    `json:"agent_secret"`
	Server      Server    `json:"server"`
}

// Service implements server registry, single-use agent enrollment, and agent authentication.
type Service struct {
	store Store
	audit audit.Logger
}

// NewService creates a new server registry Service.
func NewService(store Store, auditLogger audit.Logger) *Service {
	return &Service{
		store: store,
		audit: auditLogger,
	}
}

// HashSecret returns the lowercase hex-encoded SHA-256 digest of raw.
func HashSecret(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func generateRandomSecret() (string, error) {
	buf := make([]byte, secretByteLength)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("servers service: generate random secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// CreateEnrollmentToken generates a 32-byte single-use token (default 15m TTL) and stores its SHA-256 hash.
func (s *Service) CreateEnrollmentToken(ctx context.Context, input CreateEnrollmentTokenInput) (EnrollmentTokenResult, error) {
	if s.store == nil {
		return EnrollmentTokenResult{}, errors.New("servers service: nil store")
	}
	name := strings.TrimSpace(input.ServerName)
	if name == "" {
		return EnrollmentTokenResult{}, fmt.Errorf("%w: server_name is required", ErrInvalidInput)
	}

	ttl := input.TTL
	if ttl <= 0 {
		ttl = DefaultEnrollmentTokenTTL
	}

	rawToken, err := generateRandomSecret()
	if err != nil {
		return EnrollmentTokenResult{}, err
	}

	now := time.Now().UTC()
	tok, err := s.store.CreateEnrollmentToken(ctx, EnrollmentToken{
		TokenHash:  HashSecret(rawToken),
		ServerName: name,
		Tags:       sanitizeTags(input.Tags),
		ExpiresAt:  now.Add(ttl),
		CreatedBy:  input.CreatedBy,
	})
	if err != nil {
		return EnrollmentTokenResult{}, err
	}

	actorType := audit.ActorSystem
	if input.CreatedBy != nil {
		actorType = audit.ActorUser
	}
	s.recordAudit(ctx, audit.Entry{
		UserID:     input.CreatedBy,
		ActorType:  actorType,
		Action:     "server.enrollment_token.create",
		TargetType: "enrollment_token",
		TargetID:   tok.ID.String(),
		Detail: map[string]any{
			"server_name": tok.ServerName,
			"tags":        tok.Tags,
			"expires_at":  tok.ExpiresAt.Format(time.RFC3339),
		},
	})

	return EnrollmentTokenResult{
		ID:         tok.ID,
		Token:      rawToken,
		ServerName: tok.ServerName,
		Tags:       tok.Tags,
		ExpiresAt:  tok.ExpiresAt,
	}, nil
}

// RegisterAgent atomically redeems a single-use enrollment token and issues a permanent 32-byte agent secret.
func (s *Service) RegisterAgent(ctx context.Context, input RegisterAgentInput) (RegisterAgentResult, error) {
	if s.store == nil {
		return RegisterAgentResult{}, errors.New("servers service: nil store")
	}
	rawToken := strings.TrimSpace(input.Token)
	if rawToken == "" {
		return RegisterAgentResult{}, ErrTokenInvalidOrUsed
	}

	agentSecret, err := generateRandomSecret()
	if err != nil {
		return RegisterAgentResult{}, err
	}

	srv, ag, err := s.store.RedeemEnrollmentToken(
		ctx,
		HashSecret(rawToken),
		strings.TrimSpace(input.Hostname),
		strings.TrimSpace(input.IP),
		strings.TrimSpace(input.OS),
		strings.TrimSpace(input.Version),
		normalizeCapabilities(input.Capabilities),
		HashSecret(agentSecret),
	)
	if err != nil {
		return RegisterAgentResult{}, err
	}

	s.recordAudit(ctx, audit.Entry{
		ActorType:  audit.ActorAgent,
		Action:     "server.agent.enroll",
		TargetType: "server",
		TargetID:   srv.ID.String(),
		Detail: map[string]any{
			"agent_id": ag.ID.String(),
			"hostname": srv.Hostname,
			"ip":       srv.IP,
			"version":  ag.Version,
		},
	})

	return RegisterAgentResult{
		ServerID:    srv.ID,
		AgentID:     ag.ID,
		AgentSecret: agentSecret,
		Server:      srv,
	}, nil
}

// VerifyAgent authenticates an agent using constant-time SHA-256 secret comparison and returns its server_id.
func (s *Service) VerifyAgent(ctx context.Context, agentID, secret string) (uuid.UUID, error) {
	if s.store == nil {
		return uuid.Nil, errors.New("servers service: nil store")
	}
	uid, err := uuid.Parse(strings.TrimSpace(agentID))
	if err != nil || secret == "" {
		return uuid.Nil, ErrInvalidAgentSecret
	}

	ag, err := s.store.GetAgentByID(ctx, uid)
	if err != nil {
		if errors.Is(err, ErrAgentNotFound) {
			return uuid.Nil, ErrInvalidAgentSecret
		}
		return uuid.Nil, err
	}

	expectedHash := []byte(ag.SecretHash)
	actualHash := []byte(HashSecret(secret))
	if len(expectedHash) != len(actualHash) || subtle.ConstantTimeCompare(expectedHash, actualHash) != 1 {
		return uuid.Nil, ErrInvalidAgentSecret
	}

	return ag.ServerID, nil
}

// TouchHeartbeat refreshes a server's online status, last_seen timestamp, and optional capabilities.
// It returns true if the server transitioned from offline to online.
func (s *Service) TouchHeartbeat(ctx context.Context, serverID uuid.UUID, caps *Capabilities) (bool, error) {
	if s.store == nil {
		return false, errors.New("servers service: nil store")
	}
	return s.store.TouchHeartbeat(ctx, serverID, caps)
}

// ListServers returns servers matching the optional filter.
func (s *Service) ListServers(ctx context.Context, filter ListServersFilter) ([]Server, error) {
	if s.store == nil {
		return nil, errors.New("servers service: nil store")
	}
	return s.store.ListServers(ctx, filter)
}

// GetServer returns a single server by ID.
func (s *Service) GetServer(ctx context.Context, id uuid.UUID) (Server, error) {
	if s.store == nil {
		return Server{}, errors.New("servers service: nil store")
	}
	return s.store.GetServer(ctx, id)
}

// UpdateServer updates a server's mutable metadata and writes an audit entry.
func (s *Service) UpdateServer(ctx context.Context, id uuid.UUID, input UpdateServerInput, actor *auth.Claims) (Server, error) {
	if s.store == nil {
		return Server{}, errors.New("servers service: nil store")
	}
	if input.Name != nil && strings.TrimSpace(*input.Name) == "" {
		return Server{}, fmt.Errorf("%w: name cannot be empty", ErrInvalidInput)
	}
	if input.Tags != nil {
		cleaned := sanitizeTags(*input.Tags)
		input.Tags = &cleaned
	}

	srv, err := s.store.UpdateServer(ctx, id, input)
	if err != nil {
		return Server{}, err
	}

	actorID, actorType := actorFromClaims(actor)
	s.recordAudit(ctx, audit.Entry{
		UserID:     actorID,
		ActorType:  actorType,
		Action:     "server.update",
		TargetType: "server",
		TargetID:   srv.ID.String(),
		Detail: map[string]any{
			"name": srv.Name,
			"tags": srv.Tags,
		},
	})
	return srv, nil
}

// DeleteServer removes a server from the registry and writes an audit entry.
func (s *Service) DeleteServer(ctx context.Context, id uuid.UUID, actor *auth.Claims) error {
	if s.store == nil {
		return errors.New("servers service: nil store")
	}
	if err := s.store.DeleteServer(ctx, id); err != nil {
		return err
	}

	actorID, actorType := actorFromClaims(actor)
	s.recordAudit(ctx, audit.Entry{
		UserID:     actorID,
		ActorType:  actorType,
		Action:     "server.delete",
		TargetType: "server",
		TargetID:   id.String(),
		Detail:     map[string]any{},
	})
	return nil
}

func (s *Service) recordAudit(ctx context.Context, entry audit.Entry) {
	if s.audit == nil {
		return
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		slog.ErrorContext(ctx, "failed to record audit log", "action", entry.Action, "target_id", entry.TargetID, "error", err)
	}
}

func sanitizeTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, t := range tags {
		cleaned := strings.TrimSpace(t)
		if cleaned == "" {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

func actorFromClaims(claims *auth.Claims) (*uuid.UUID, string) {
	if claims == nil {
		return nil, audit.ActorSystem
	}
	if uid, err := uuid.Parse(claims.Subject); err == nil {
		return &uid, audit.ActorUser
	}
	return nil, audit.ActorSystem
}
