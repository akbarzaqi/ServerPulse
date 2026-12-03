package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/serverpulse/agent/internal/buffer"
)

func TestClientBackoffAndBufferFlush(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	var receivedBatches [][]MetricSample
	var gotAgentID, gotAgentSecret string
	var gotCaps *Capabilities

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agent/metrics" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotAgentID = r.Header.Get("X-Agent-ID")
		gotAgentSecret = r.Header.Get("X-Agent-Secret")

		n := attempts.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"backend unavailable"}`))
			return
		}

		var req IngestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode ingest request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		receivedBatches = append(receivedBatches, req.Samples)
		gotCaps = req.Capabilities

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(IngestResponse{
			Ack: true,
			Tasks: []QueuedTask{
				{
					ID:     "50000000-0000-4000-8000-000000000099",
					Action: "service.restart",
					Params: json.RawMessage(`{"service":"nginx"}`),
				},
			},
		})
	}))
	defer srv.Close()

	c := New(srv.URL, "agent-123", "secret-xyz", WithHTTPClient(srv.Client()))
	rb := buffer.New[MetricSample](buffer.DefaultCapacity)
	caps := &Capabilities{
		AllowedServices:   []string{"nginx"},
		AllowedContainers: []string{"api-gateway"},
	}

	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	s1 := MetricSample{Time: t0, CPU: 11.5, RAM: 40.0, Disk: 50.0}
	s2 := MetricSample{Time: t0.Add(10 * time.Second), CPU: 22.5, RAM: 41.0, Disk: 50.0}
	s3 := MetricSample{Time: t0.Add(20 * time.Second), CPU: 33.5, RAM: 42.0, Disk: 50.0}

	// Tick 1 -> backend 503 -> sample stays buffered.
	if _, err := c.PushAndFlush(context.Background(), rb, s1, caps); err == nil {
		t.Fatalf("tick 1: expected error on 503")
	}
	if rb.Len() != 1 {
		t.Fatalf("tick 1: expected 1 buffered sample, got %d", rb.Len())
	}

	// Tick 2 -> backend 503 -> 2 samples buffered.
	if _, err := c.PushAndFlush(context.Background(), rb, s2, caps); err == nil {
		t.Fatalf("tick 2: expected error on 503")
	}
	if rb.Len() != 2 {
		t.Fatalf("tick 2: expected 2 buffered samples, got %d", rb.Len())
	}

	// Tick 3 -> backend 200 -> flushes all 3 samples in one batch and receives queued tasks.
	resp, err := c.PushAndFlush(context.Background(), rb, s3, caps)
	if err != nil {
		t.Fatalf("tick 3: unexpected error: %v", err)
	}
	if rb.Len() != 0 {
		t.Fatalf("tick 3: expected empty buffer after flush, got %d", rb.Len())
	}
	if gotAgentID != "agent-123" || gotAgentSecret != "secret-xyz" {
		t.Fatalf("unexpected auth headers: id=%q secret=%q", gotAgentID, gotAgentSecret)
	}
	if gotCaps == nil || len(gotCaps.AllowedServices) != 1 || gotCaps.AllowedServices[0] != "nginx" {
		t.Fatalf("unexpected capabilities: %+v", gotCaps)
	}
	if len(receivedBatches) != 1 || len(receivedBatches[0]) != 3 {
		t.Fatalf("expected 1 batch of 3 samples, got %+v", receivedBatches)
	}
	if receivedBatches[0][0].CPU != 11.5 || receivedBatches[0][1].CPU != 22.5 || receivedBatches[0][2].CPU != 33.5 {
		t.Fatalf("expected FIFO sample order, got %+v", receivedBatches[0])
	}
	if !resp.Ack || len(resp.Tasks) != 1 || resp.Tasks[0].Action != "service.restart" {
		t.Fatalf("unexpected ingest response: %+v", resp)
	}
}

func TestBackoffExponentialCapped(t *testing.T) {
	t.Parallel()

	b := NewBackoff(1*time.Second, 60*time.Second)
	for attempt := 0; attempt < 10; attempt++ {
		d := b.Next()
		if d < 500*time.Millisecond || d > 75*time.Second {
			t.Fatalf("attempt %d: backoff %v out of expected jitter bounds", attempt, d)
		}
	}
	// After many attempts, delay stays capped around 60s (+/- jitter).
	for i := 0; i < 5; i++ {
		d := b.Next()
		if d > 75*time.Second {
			t.Fatalf("capped backoff exceeded max+jitter: %v", d)
		}
	}
	b.Reset()
	first := b.Next()
	if first > 2*time.Second {
		t.Fatalf("expected reset backoff near 1s, got %v", first)
	}
}

func TestBackoffNeverExceedsMax(t *testing.T) {
	t.Parallel()

	b := NewBackoff(1*time.Second, 60*time.Second)
	for i := 0; i < 1000; i++ {
		if d := b.Next(); d > 60*time.Second {
			t.Fatalf("iteration %d: delay %v exceeds 60s", i, d)
		}
	}
}
