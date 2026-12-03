package servers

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
	StatusOnline  = "online"
	StatusOffline = "offline"

	DefaultEnrollmentTokenTTL = 15 * time.Minute
	DefaultHeartbeatInterval  = 10 * time.Second
	DefaultOfflineAfter       = 30 * time.Second
)

var (
	ErrServerNotFound     = errors.New("server not found")
	ErrAgentNotFound      = errors.New("agent not found")
	ErrInvalidAgentSecret = errors.New("invalid agent secret")
	ErrTokenInvalidOrUsed = errors.New("enrollment token is invalid, expired, or already used")
	ErrInvalidInput       = errors.New("invalid input")
)

// Capabilities lists the allowlisted services and containers reported by an agent.
type Capabilities struct {
	AllowedServices   []string `json:"allowed_services"`
	AllowedContainers []string `json:"allowed_containers"`
}

func normalizeCapabilities(c Capabilities) Capabilities {
	out := Capabilities{
		AllowedServices:   make([]string, 0, len(c.AllowedServices)),
		AllowedContainers: make([]string, 0, len(c.AllowedContainers)),
	}
	for _, s := range c.AllowedServices {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out.AllowedServices = append(out.AllowedServices, trimmed)
		}
	}
	for _, s := range c.AllowedContainers {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out.AllowedContainers = append(out.AllowedContainers, trimmed)
		}
	}
	return out
}

func cloneCapabilities(c *Capabilities) *Capabilities {
	if c == nil {
		return nil
	}
	cp := normalizeCapabilities(*c)
	return &cp
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

// Server represents a managed server in the registry.
type Server struct {
	ID           uuid.UUID     `json:"id"`
	Name         string        `json:"name"`
	Hostname     string        `json:"hostname"`
	IP           string        `json:"ip"`
	OS           string        `json:"os"`
	Tags         []string      `json:"tags"`
	Status       string        `json:"status"`
	LastSeen     *time.Time    `json:"last_seen,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
	Capabilities *Capabilities `json:"capabilities,omitempty"`
}

// Agent represents an enrolled host agent linked 1:1 with a server.
type Agent struct {
	ID           uuid.UUID    `json:"id"`
	ServerID     uuid.UUID    `json:"server_id"`
	SecretHash   string       `json:"-"`
	Version      string       `json:"version"`
	Capabilities Capabilities `json:"capabilities"`
	EnrolledAt   time.Time    `json:"enrolled_at"`
}

// EnrollmentToken represents a single-use, time-bounded enrollment token record.
type EnrollmentToken struct {
	ID         uuid.UUID  `json:"id"`
	TokenHash  string     `json:"-"`
	ServerName string     `json:"server_name"`
	Tags       []string   `json:"tags"`
	ExpiresAt  time.Time  `json:"expires_at"`
	UsedAt     *time.Time `json:"used_at,omitempty"`
	CreatedBy  *uuid.UUID `json:"created_by,omitempty"`
}

// ListServersFilter specifies optional query filters for ListServers.
type ListServersFilter struct {
	Status string
	Tag    string
	Search string
}

// UpdateServerInput specifies mutable fields for UpdateServer.
type UpdateServerInput struct {
	Name *string   `json:"name,omitempty"`
	Tags *[]string `json:"tags,omitempty"`
}

// Store defines the persistence contract for servers, agents, and enrollment tokens.
type Store interface {
	CreateEnrollmentToken(ctx context.Context, tok EnrollmentToken) (EnrollmentToken, error)
	RedeemEnrollmentToken(ctx context.Context, tokenHash, hostname, ip, osName, version string, caps Capabilities, agentSecretHash string) (Server, Agent, error)
	GetAgentByID(ctx context.Context, agentID uuid.UUID) (Agent, error)
	TouchHeartbeat(ctx context.Context, serverID uuid.UUID, caps *Capabilities) (bool, error)
	MarkOfflineServers(ctx context.Context, cutoff time.Time) ([]Server, error)
	ListServers(ctx context.Context, filter ListServersFilter) ([]Server, error)
	GetServer(ctx context.Context, id uuid.UUID) (Server, error)
	UpdateServer(ctx context.Context, id uuid.UUID, input UpdateServerInput) (Server, error)
	DeleteServer(ctx context.Context, id uuid.UUID) error
}

// PGStore is a PostgreSQL-backed implementation of Store.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore returns a new PostgreSQL server registry store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

func (s *PGStore) CreateEnrollmentToken(ctx context.Context, tok EnrollmentToken) (EnrollmentToken, error) {
	if s.pool == nil {
		return EnrollmentToken{}, errors.New("servers store: nil database pool")
	}
	tags := cloneStrings(tok.Tags)
	var out EnrollmentToken
	err := s.pool.QueryRow(ctx, `
		INSERT INTO enrollment_tokens (token_hash, server_name, tags, expires_at, created_by)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, token_hash, server_name, tags, expires_at, used_at, created_by
	`, tok.TokenHash, tok.ServerName, tags, tok.ExpiresAt, tok.CreatedBy).Scan(
		&out.ID, &out.TokenHash, &out.ServerName, &out.Tags, &out.ExpiresAt, &out.UsedAt, &out.CreatedBy,
	)
	if err != nil {
		return EnrollmentToken{}, fmt.Errorf("servers store: create enrollment token: %w", err)
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	return out, nil
}

// RedeemEnrollmentToken atomically marks a single-use token as redeemed and creates the server and agent.
func (s *PGStore) RedeemEnrollmentToken(
	ctx context.Context,
	tokenHash, hostname, ip, osName, version string,
	caps Capabilities,
	agentSecretHash string,
) (Server, Agent, error) {
	if s.pool == nil {
		return Server{}, Agent{}, errors.New("servers store: nil database pool")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Server{}, Agent{}, fmt.Errorf("servers store: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		tokID      uuid.UUID
		serverName string
		tags       []string
	)
	err = tx.QueryRow(ctx, `
		UPDATE enrollment_tokens
		SET used_at = NOW()
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > NOW()
		RETURNING id, server_name, tags
	`, tokenHash).Scan(&tokID, &serverName, &tags)
	if errors.Is(err, pgx.ErrNoRows) {
		return Server{}, Agent{}, ErrTokenInvalidOrUsed
	}
	if err != nil {
		return Server{}, Agent{}, fmt.Errorf("servers store: redeem enrollment token: %w", err)
	}
	if tags == nil {
		tags = []string{}
	}

	var srv Server
	err = tx.QueryRow(ctx, `
		INSERT INTO servers (name, hostname, ip, os, tags, status, last_seen)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
		RETURNING id, name, hostname, ip, os, tags, status, last_seen, created_at
	`, serverName, hostname, ip, osName, tags, StatusOnline).Scan(
		&srv.ID, &srv.Name, &srv.Hostname, &srv.IP, &srv.OS, &srv.Tags, &srv.Status, &srv.LastSeen, &srv.CreatedAt,
	)
	if err != nil {
		return Server{}, Agent{}, fmt.Errorf("servers store: insert server: %w", err)
	}
	if srv.Tags == nil {
		srv.Tags = []string{}
	}

	normCaps := normalizeCapabilities(caps)
	capsJSON, err := json.Marshal(normCaps)
	if err != nil {
		return Server{}, Agent{}, fmt.Errorf("servers store: marshal capabilities: %w", err)
	}

	var (
		ag      Agent
		rawCaps []byte
	)
	err = tx.QueryRow(ctx, `
		INSERT INTO agents (server_id, secret_hash, version, capabilities)
		VALUES ($1, $2, $3, $4)
		RETURNING id, server_id, secret_hash, version, capabilities, enrolled_at
	`, srv.ID, agentSecretHash, version, capsJSON).Scan(
		&ag.ID, &ag.ServerID, &ag.SecretHash, &ag.Version, &rawCaps, &ag.EnrolledAt,
	)
	if err != nil {
		return Server{}, Agent{}, fmt.Errorf("servers store: insert agent: %w", err)
	}
	if len(rawCaps) > 0 {
		_ = json.Unmarshal(rawCaps, &ag.Capabilities)
	}
	ag.Capabilities = normalizeCapabilities(ag.Capabilities)
	srv.Capabilities = cloneCapabilities(&ag.Capabilities)

	if err := tx.Commit(ctx); err != nil {
		return Server{}, Agent{}, fmt.Errorf("servers store: commit enrollment tx: %w", err)
	}

	return srv, ag, nil
}

func (s *PGStore) GetAgentByID(ctx context.Context, agentID uuid.UUID) (Agent, error) {
	if s.pool == nil {
		return Agent{}, errors.New("servers store: nil database pool")
	}
	var (
		ag      Agent
		rawCaps []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, server_id, secret_hash, version, capabilities, enrolled_at
		FROM agents
		WHERE id = $1
	`, agentID).Scan(&ag.ID, &ag.ServerID, &ag.SecretHash, &ag.Version, &rawCaps, &ag.EnrolledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Agent{}, ErrAgentNotFound
	}
	if err != nil {
		return Agent{}, fmt.Errorf("servers store: get agent: %w", err)
	}
	if len(rawCaps) > 0 {
		_ = json.Unmarshal(rawCaps, &ag.Capabilities)
	}
	ag.Capabilities = normalizeCapabilities(ag.Capabilities)
	return ag, nil
}

func (s *PGStore) TouchHeartbeat(ctx context.Context, serverID uuid.UUID, caps *Capabilities) (bool, error) {
	if s.pool == nil {
		return false, errors.New("servers store: nil database pool")
	}
	const touchQuery = `
		WITH prev AS (
			SELECT status FROM servers WHERE id = $2 FOR UPDATE
		)
		UPDATE servers s
		SET status = $1, last_seen = NOW()
		FROM prev
		WHERE s.id = $2
		RETURNING (prev.status = $3)
	`
	if caps == nil {
		var recovered bool
		err := s.pool.QueryRow(ctx, touchQuery, StatusOnline, serverID, StatusOffline).Scan(&recovered)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrServerNotFound
		}
		if err != nil {
			return false, fmt.Errorf("servers store: touch heartbeat: %w", err)
		}
		return recovered, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("servers store: begin heartbeat tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var recovered bool
	err = tx.QueryRow(ctx, touchQuery, StatusOnline, serverID, StatusOffline).Scan(&recovered)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrServerNotFound
	}
	if err != nil {
		return false, fmt.Errorf("servers store: touch heartbeat: %w", err)
	}

	capsJSON, err := json.Marshal(normalizeCapabilities(*caps))
	if err != nil {
		return false, fmt.Errorf("servers store: marshal capabilities: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE agents
		SET capabilities = $1
		WHERE server_id = $2
	`, capsJSON, serverID); err != nil {
		return false, fmt.Errorf("servers store: update agent capabilities: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("servers store: commit heartbeat tx: %w", err)
	}
	return recovered, nil
}

func (s *PGStore) MarkOfflineServers(ctx context.Context, cutoff time.Time) ([]Server, error) {
	if s.pool == nil {
		return nil, errors.New("servers store: nil database pool")
	}
	rows, err := s.pool.Query(ctx, `
		UPDATE servers
		SET status = $1
		WHERE status = $2
		  AND (last_seen IS NULL OR last_seen < $3)
		RETURNING id, name, hostname, ip, os, tags, status, last_seen, created_at
	`, StatusOffline, StatusOnline, cutoff)
	if err != nil {
		return nil, fmt.Errorf("servers store: mark offline servers: %w", err)
	}
	defer rows.Close()

	out := make([]Server, 0)
	for rows.Next() {
		var srv Server
		if err := rows.Scan(
			&srv.ID, &srv.Name, &srv.Hostname, &srv.IP, &srv.OS,
			&srv.Tags, &srv.Status, &srv.LastSeen, &srv.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("servers store: scan offline server: %w", err)
		}
		if srv.Tags == nil {
			srv.Tags = []string{}
		}
		out = append(out, srv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("servers store: offline rows: %w", err)
	}
	return out, nil
}

func (s *PGStore) ListServers(ctx context.Context, filter ListServersFilter) ([]Server, error) {
	if s.pool == nil {
		return nil, errors.New("servers store: nil database pool")
	}

	var (
		clauses []string
		args    []any
		argIdx  = 1
	)
	if st := strings.TrimSpace(filter.Status); st != "" {
		clauses = append(clauses, fmt.Sprintf("s.status = $%d", argIdx))
		args = append(args, st)
		argIdx++
	}
	if tag := strings.TrimSpace(filter.Tag); tag != "" {
		clauses = append(clauses, fmt.Sprintf("$%d = ANY(s.tags)", argIdx))
		args = append(args, tag)
		argIdx++
	}
	if q := strings.TrimSpace(filter.Search); q != "" {
		clauses = append(clauses, fmt.Sprintf("(s.name ILIKE $%d OR s.hostname ILIKE $%d OR s.ip ILIKE $%d)", argIdx, argIdx, argIdx))
		args = append(args, "%"+q+"%")
		argIdx++
	}

	query := `
		SELECT s.id, s.name, s.hostname, s.ip, s.os, s.tags, s.status, s.last_seen, s.created_at, a.capabilities
		FROM servers s
		LEFT JOIN agents a ON a.server_id = s.id
	`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY s.created_at DESC, s.name ASC"

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("servers store: list servers: %w", err)
	}
	defer rows.Close()

	out := make([]Server, 0)
	for rows.Next() {
		var (
			srv     Server
			rawCaps []byte
		)
		if err := rows.Scan(
			&srv.ID, &srv.Name, &srv.Hostname, &srv.IP, &srv.OS,
			&srv.Tags, &srv.Status, &srv.LastSeen, &srv.CreatedAt, &rawCaps,
		); err != nil {
			return nil, fmt.Errorf("servers store: scan server: %w", err)
		}
		if srv.Tags == nil {
			srv.Tags = []string{}
		}
		if len(rawCaps) > 0 {
			var c Capabilities
			if err := json.Unmarshal(rawCaps, &c); err == nil {
				norm := normalizeCapabilities(c)
				srv.Capabilities = &norm
			}
		}
		out = append(out, srv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("servers store: list rows: %w", err)
	}
	return out, nil
}

func (s *PGStore) GetServer(ctx context.Context, id uuid.UUID) (Server, error) {
	if s.pool == nil {
		return Server{}, errors.New("servers store: nil database pool")
	}
	var (
		srv     Server
		rawCaps []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT s.id, s.name, s.hostname, s.ip, s.os, s.tags, s.status, s.last_seen, s.created_at, a.capabilities
		FROM servers s
		LEFT JOIN agents a ON a.server_id = s.id
		WHERE s.id = $1
	`, id).Scan(
		&srv.ID, &srv.Name, &srv.Hostname, &srv.IP, &srv.OS,
		&srv.Tags, &srv.Status, &srv.LastSeen, &srv.CreatedAt, &rawCaps,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Server{}, ErrServerNotFound
	}
	if err != nil {
		return Server{}, fmt.Errorf("servers store: get server: %w", err)
	}
	if srv.Tags == nil {
		srv.Tags = []string{}
	}
	if len(rawCaps) > 0 {
		var c Capabilities
		if err := json.Unmarshal(rawCaps, &c); err == nil {
			norm := normalizeCapabilities(c)
			srv.Capabilities = &norm
		}
	}
	return srv, nil
}

func (s *PGStore) UpdateServer(ctx context.Context, id uuid.UUID, input UpdateServerInput) (Server, error) {
	if s.pool == nil {
		return Server{}, errors.New("servers store: nil database pool")
	}

	var (
		sets   []string
		args   []any
		argIdx = 1
	)
	if input.Name != nil {
		sets = append(sets, fmt.Sprintf("name = $%d", argIdx))
		args = append(args, strings.TrimSpace(*input.Name))
		argIdx++
	}
	if input.Tags != nil {
		sets = append(sets, fmt.Sprintf("tags = $%d", argIdx))
		args = append(args, cloneStrings(*input.Tags))
		argIdx++
	}
	if len(sets) == 0 {
		return s.GetServer(ctx, id)
	}

	args = append(args, id)
	query := fmt.Sprintf("UPDATE servers SET %s WHERE id = $%d", strings.Join(sets, ", "), argIdx)
	tag, err := s.pool.Exec(ctx, query, args...)
	if err != nil {
		return Server{}, fmt.Errorf("servers store: update server: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Server{}, ErrServerNotFound
	}
	return s.GetServer(ctx, id)
}

func (s *PGStore) DeleteServer(ctx context.Context, id uuid.UUID) error {
	if s.pool == nil {
		return errors.New("servers store: nil database pool")
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM servers WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("servers store: delete server: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrServerNotFound
	}
	return nil
}

// MemoryStore is a concurrency-safe in-memory Store intended for unit tests.
type MemoryStore struct {
	mu             sync.Mutex
	tokens         map[string]*EnrollmentToken // keyed by token_hash
	servers        map[uuid.UUID]*Server
	agents         map[uuid.UUID]*Agent // keyed by agent_id
	agentByServer  map[uuid.UUID]uuid.UUID
}

// NewMemoryStore creates an empty in-memory Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		tokens:        make(map[string]*EnrollmentToken),
		servers:       make(map[uuid.UUID]*Server),
		agents:        make(map[uuid.UUID]*Agent),
		agentByServer: make(map[uuid.UUID]uuid.UUID),
	}
}

// SetLastSeenForTest backdates or adjusts a server's last_seen timestamp for tests.
func (m *MemoryStore) SetLastSeenForTest(serverID uuid.UUID, t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if srv, ok := m.servers[serverID]; ok {
		ts := t.UTC()
		srv.LastSeen = &ts
	}
}

func (m *MemoryStore) CreateEnrollmentToken(_ context.Context, tok EnrollmentToken) (EnrollmentToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if tok.ID == uuid.Nil {
		tok.ID = uuid.New()
	}
	cp := EnrollmentToken{
		ID:         tok.ID,
		TokenHash:  tok.TokenHash,
		ServerName: tok.ServerName,
		Tags:       cloneStrings(tok.Tags),
		ExpiresAt:  tok.ExpiresAt.UTC(),
		UsedAt:     cloneTimePtr(tok.UsedAt),
		CreatedBy:  tok.CreatedBy,
	}
	m.tokens[cp.TokenHash] = &cp
	return cp, nil
}

func (m *MemoryStore) RedeemEnrollmentToken(
	_ context.Context,
	tokenHash, hostname, ip, osName, version string,
	caps Capabilities,
	agentSecretHash string,
) (Server, Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	tok, ok := m.tokens[tokenHash]
	if !ok || tok.UsedAt != nil || !tok.ExpiresAt.After(now) {
		return Server{}, Agent{}, ErrTokenInvalidOrUsed
	}

	usedAt := now
	tok.UsedAt = &usedAt

	normCaps := normalizeCapabilities(caps)
	lastSeen := now
	srv := &Server{
		ID:           uuid.New(),
		Name:         tok.ServerName,
		Hostname:     hostname,
		IP:           ip,
		OS:           osName,
		Tags:         cloneStrings(tok.Tags),
		Status:       StatusOnline,
		LastSeen:     &lastSeen,
		CreatedAt:    now,
		Capabilities: cloneCapabilities(&normCaps),
	}
	ag := &Agent{
		ID:           uuid.New(),
		ServerID:     srv.ID,
		SecretHash:   agentSecretHash,
		Version:      version,
		Capabilities: normCaps,
		EnrolledAt:   now,
	}

	m.servers[srv.ID] = srv
	m.agents[ag.ID] = ag
	m.agentByServer[srv.ID] = ag.ID

	return m.copyServer(srv), m.copyAgent(ag), nil
}

func (m *MemoryStore) GetAgentByID(_ context.Context, agentID uuid.UUID) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	ag, ok := m.agents[agentID]
	if !ok {
		return Agent{}, ErrAgentNotFound
	}
	return m.copyAgent(ag), nil
}

func (m *MemoryStore) TouchHeartbeat(_ context.Context, serverID uuid.UUID, caps *Capabilities) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	srv, ok := m.servers[serverID]
	if !ok {
		return false, ErrServerNotFound
	}
	recovered := srv.Status == StatusOffline
	now := time.Now().UTC()
	srv.Status = StatusOnline
	srv.LastSeen = &now

	if caps != nil {
		norm := normalizeCapabilities(*caps)
		srv.Capabilities = cloneCapabilities(&norm)
		if agID, ok := m.agentByServer[serverID]; ok {
			if ag, exists := m.agents[agID]; exists {
				ag.Capabilities = norm
			}
		}
	}
	return recovered, nil
}

func (m *MemoryStore) MarkOfflineServers(_ context.Context, cutoff time.Time) ([]Server, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]Server, 0)
	for _, srv := range m.servers {
		if srv.Status != StatusOnline {
			continue
		}
		if srv.LastSeen == nil || srv.LastSeen.Before(cutoff) {
			srv.Status = StatusOffline
			out = append(out, m.copyServer(srv))
		}
	}
	return out, nil
}

func (m *MemoryStore) ListServers(_ context.Context, filter ListServersFilter) ([]Server, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	statusFilter := strings.TrimSpace(filter.Status)
	tagFilter := strings.TrimSpace(filter.Tag)
	searchFilter := strings.ToLower(strings.TrimSpace(filter.Search))

	out := make([]Server, 0, len(m.servers))
	for _, srv := range m.servers {
		if statusFilter != "" && srv.Status != statusFilter {
			continue
		}
		if tagFilter != "" && !containsString(srv.Tags, tagFilter) {
			continue
		}
		if searchFilter != "" {
			if !strings.Contains(strings.ToLower(srv.Name), searchFilter) &&
				!strings.Contains(strings.ToLower(srv.Hostname), searchFilter) &&
				!strings.Contains(strings.ToLower(srv.IP), searchFilter) {
				continue
			}
		}
		out = append(out, m.copyServer(srv))
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Name < out[j].Name
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (m *MemoryStore) GetServer(_ context.Context, id uuid.UUID) (Server, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	srv, ok := m.servers[id]
	if !ok {
		return Server{}, ErrServerNotFound
	}
	return m.copyServer(srv), nil
}

func (m *MemoryStore) UpdateServer(_ context.Context, id uuid.UUID, input UpdateServerInput) (Server, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	srv, ok := m.servers[id]
	if !ok {
		return Server{}, ErrServerNotFound
	}
	if input.Name != nil {
		srv.Name = strings.TrimSpace(*input.Name)
	}
	if input.Tags != nil {
		srv.Tags = cloneStrings(*input.Tags)
	}
	return m.copyServer(srv), nil
}

func (m *MemoryStore) DeleteServer(_ context.Context, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.servers[id]; !ok {
		return ErrServerNotFound
	}
	delete(m.servers, id)
	if agID, ok := m.agentByServer[id]; ok {
		delete(m.agents, agID)
		delete(m.agentByServer, id)
	}
	return nil
}

func (m *MemoryStore) copyServer(srv *Server) Server {
	return Server{
		ID:           srv.ID,
		Name:         srv.Name,
		Hostname:     srv.Hostname,
		IP:           srv.IP,
		OS:           srv.OS,
		Tags:         cloneStrings(srv.Tags),
		Status:       srv.Status,
		LastSeen:     cloneTimePtr(srv.LastSeen),
		CreatedAt:    srv.CreatedAt,
		Capabilities: cloneCapabilities(srv.Capabilities),
	}
}

func (m *MemoryStore) copyAgent(ag *Agent) Agent {
	return Agent{
		ID:           ag.ID,
		ServerID:     ag.ServerID,
		SecretHash:   ag.SecretHash,
		Version:      ag.Version,
		Capabilities: normalizeCapabilities(ag.Capabilities),
		EnrolledAt:   ag.EnrolledAt,
	}
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
