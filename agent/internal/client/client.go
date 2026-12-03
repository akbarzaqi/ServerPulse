// Package client talks to the ServerPulse backend agent API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/serverpulse/agent/internal/buffer"
)

// MetricSample mirrors backend metrics.MetricSample.
type MetricSample struct {
	Time      time.Time `json:"time"`
	CPU       float64   `json:"cpu"`
	RAM       float64   `json:"ram"`
	Disk      float64   `json:"disk"`
	NetIn     int64     `json:"net_in"`
	NetOut    int64     `json:"net_out"`
	Load1m    float64   `json:"load_1m"`
	UptimeSec int64     `json:"uptime_sec"`
}

// Capabilities is the local allowlist advertised to the backend.
type Capabilities struct {
	AllowedServices   []string `json:"allowed_services"`
	AllowedContainers []string `json:"allowed_containers"`
}

// IngestRequest is the body of POST /api/v1/agent/metrics.
type IngestRequest struct {
	Samples      []MetricSample `json:"samples"`
	Capabilities *Capabilities  `json:"capabilities,omitempty"`
}

// QueuedTask is a pending command returned in the ingest response.
type QueuedTask struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params,omitempty"`
}

// IngestResponse is the body returned by the metrics endpoint.
type IngestResponse struct {
	Ack   bool         `json:"ack"`
	Tasks []QueuedTask `json:"tasks"`
}

// RegisterRequest is the body of POST /api/v1/agent/register.
type RegisterRequest struct {
	Token        string       `json:"token"`
	Hostname     string       `json:"hostname"`
	IP           string       `json:"ip"`
	OS           string       `json:"os"`
	Version      string       `json:"version"`
	Capabilities Capabilities `json:"capabilities"`
}

// RegisterResult holds the permanent credentials issued on enrollment.
type RegisterResult struct {
	ServerID    string `json:"server_id"`
	AgentID     string `json:"agent_id"`
	AgentSecret string `json:"agent_secret"`
}

// StatusError is returned for non-2xx backend responses.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string { return fmt.Sprintf("backend returned %d: %s", e.Code, e.Body) }

// Client is an authenticated agent API client.
type Client struct {
	baseURL string
	agentID string
	secret  string
	http    *http.Client
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) {
		if h != nil {
			c.http = h
		}
	}
}

// New creates a Client.
func New(baseURL, agentID, secret string, opts ...Option) *Client {
	c := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		agentID: agentID,
		secret:  secret,
		http:    &http.Client{Timeout: 15 * time.Second},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

func (c *Client) post(ctx context.Context, path string, body, out any, auth bool) error {
	return postJSON(ctx, c.http, c.baseURL+path, body, out, func(r *http.Request) {
		if auth {
			r.Header.Set("X-Agent-ID", c.agentID)
			r.Header.Set("X-Agent-Secret", c.secret)
		}
	})
}

func postJSON(ctx context.Context, h *http.Client, u string, body, out any, mutate func(*http.Request)) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if mutate != nil {
		mutate(req)
	}
	resp, err := h.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Register enrolls an agent using a single-use enrollment token (no agent auth headers).
func Register(ctx context.Context, h *http.Client, baseURL string, req RegisterRequest) (*RegisterResult, error) {
	if h == nil {
		h = &http.Client{Timeout: 15 * time.Second}
	}
	var res RegisterResult
	u, err := url.JoinPath(baseURL, "/api/v1/agent/register")
	if err != nil {
		return nil, err
	}
	if err := postJSON(ctx, h, u, req, &res, nil); err != nil {
		return nil, err
	}
	return &res, nil
}

// SendMetrics posts a batch (plus capabilities) and returns queued tasks.
func (c *Client) SendMetrics(ctx context.Context, samples []MetricSample, caps *Capabilities) (*IngestResponse, error) {
	var res IngestResponse
	if err := c.post(ctx, "/api/v1/agent/metrics", IngestRequest{Samples: samples, Capabilities: caps}, &res, true); err != nil {
		return nil, err
	}
	return &res, nil
}

// ReportTaskResult posts a task result. result is marshalled as the JSON "result" field.
func (c *Client) ReportTaskResult(ctx context.Context, taskID, status string, result any) error {
	body := map[string]any{"status": status}
	if result != nil {
		body["result"] = result
	}
	return c.post(ctx, "/api/v1/agent/tasks/"+url.PathEscape(taskID)+"/result", body, nil, true)
}

// PushAndFlush buffers the sample, then tries to send everything buffered as one batch.
// On failure the drained samples are re-queued in order and the error is returned.
func (c *Client) PushAndFlush(ctx context.Context, rb *buffer.Ring[MetricSample], s MetricSample, caps *Capabilities) (*IngestResponse, error) {
	rb.Push(s)
	return c.Flush(ctx, rb, caps)
}

// Flush sends all buffered samples in one batch (backend max batch is 500; the ring is capped at 360 by default).
func (c *Client) Flush(ctx context.Context, rb *buffer.Ring[MetricSample], caps *Capabilities) (*IngestResponse, error) {
	batch := rb.Drain()
	if len(batch) == 0 {
		return &IngestResponse{Ack: true}, nil
	}
	res, err := c.SendMetrics(ctx, batch, caps)
	if err != nil {
		rb.Prepend(batch)
		return nil, err
	}
	return res, nil
}

// Backoff yields exponentially growing delays with jitter, capped at max.
type Backoff struct {
	mu      sync.Mutex
	base    time.Duration
	max     time.Duration
	attempt int
}

// NewBackoff creates a Backoff (e.g. 1s -> 60s).
func NewBackoff(base, max time.Duration) *Backoff {
	return &Backoff{base: base, max: max}
}

// Next returns the next delay: min(base*2^n, max) scaled by a jitter factor in [0.75, 1.25), then clamped to max.
func (b *Backoff) Next() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.base
	for i := 0; i < b.attempt && d < b.max; i++ {
		d *= 2
	}
	if d > b.max {
		d = b.max
	}
	b.attempt++
	j := time.Duration(float64(d) * (0.75 + rand.Float64()*0.5))
	if j > b.max {
		j = b.max
	}
	return j
}

// Reset restarts the sequence after a successful request.
func (b *Backoff) Reset() {
	b.mu.Lock()
	b.attempt = 0
	b.mu.Unlock()
}
