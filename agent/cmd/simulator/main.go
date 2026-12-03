// Command simulator drives virtual ServerPulse agents: `--mode demo` attaches to the six seeded
// demo agents; `--mode load` enrolls N fresh agents and reports ingest latency percentiles.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/serverpulse/agent/internal/buffer"
	"github.com/serverpulse/agent/internal/client"
	"github.com/serverpulse/agent/internal/executor"
)

type demoAgent struct {
	agentID, secret string
	services        []string
	containers      []string
	cpu, ram, disk  float64
	diskStep        float64
	spikeEvery      int
}

// Mirrors backend/internal/demo/seeder.go DemoServers().
var demoAgents = []demoAgent{
	{"20000000-0000-4000-8000-000000000001", "demo-secret-prod-api-01", []string{"nginx", "serverpulse-api", "postgresql"}, []string{"api-gateway", "auth-service"}, 42, 58, 48, 0, 20},
	{"20000000-0000-4000-8000-000000000002", "demo-secret-prod-db-01", []string{"postgresql", "pgbouncer"}, []string{"timescaledb", "pg-exporter"}, 35, 72, 86, 0.002, 0},
	{"20000000-0000-4000-8000-000000000003", "demo-secret-prod-worker-01", []string{"worker-daemon", "redis"}, []string{"job-worker", "scheduler"}, 54, 61, 41, 0, 0},
	{"20000000-0000-4000-8000-000000000004", "demo-secret-staging-web-01", []string{"nginx", "node-web"}, []string{"web-frontend"}, 22, 40, 36, 0, 0},
	{"20000000-0000-4000-8000-000000000005", "demo-secret-staging-api-01", []string{"nginx", "serverpulse-api"}, []string{"api-staging"}, 28, 45, 39, 0, 0},
	{"20000000-0000-4000-8000-000000000006", "demo-secret-dev-cache-01", []string{"redis"}, []string{"redis-cache"}, 14, 32, 25, 0, 0},
}

type simRunner struct{}

func (simRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	return []byte(fmt.Sprintf("[simulated] %s %s\n", name, strings.Join(args, " "))), nil
}

// simAgent is one virtual agent: a metric generator, ring buffer and simulated executor.
type simAgent struct {
	cl         *client.Client
	exec       *executor.Executor
	caps       *client.Capabilities
	rb         *buffer.Ring[client.MetricSample]
	cpu, ram   float64
	disk       float64
	diskStep   float64
	spikeEvery int
	ticks      int
	boot       time.Time
	rng        *rand.Rand
}

func newSimAgent(baseURL, id, secret string, services, containers []string, cpu, ram, disk float64, seed int64, opts ...client.Option) *simAgent {
	return &simAgent{
		cl:   client.New(baseURL, id, secret, opts...),
		exec: executor.New(services, containers, executor.WithRunner(simRunner{})),
		caps: &client.Capabilities{AllowedServices: services, AllowedContainers: containers},
		rb:   buffer.New[client.MetricSample](buffer.DefaultCapacity),
		cpu:  cpu, ram: ram, disk: disk,
		boot: time.Now().Add(-time.Duration(rand.Int63n(30*24)) * time.Hour),
		rng:  rand.New(rand.NewSource(seed)),
	}
}

func clamp(v float64) float64 { return math.Max(0, math.Min(100, v)) }

func (a *simAgent) sample() client.MetricSample {
	now := time.Now().UTC()
	a.ticks++
	wave := math.Sin(float64(now.Unix())/300) * 6
	cpuVal := a.cpu + wave + a.rng.NormFloat64()*3
	if a.spikeEvery > 0 && a.ticks%a.spikeEvery == 0 {
		cpuVal = 90 + a.rng.Float64()*6
	}
	diskVal := a.disk + a.rng.Float64()*0.05
	if a.diskStep > 0 {
		a.disk = clamp(a.disk + a.diskStep)
		diskVal = a.disk
	}
	return client.MetricSample{
		Time:      now,
		CPU:       clamp(cpuVal),
		RAM:       clamp(a.ram + a.rng.NormFloat64()*1.2),
		Disk:      clamp(diskVal),
		NetIn:     int64(200_000 + a.rng.Intn(800_000)),
		NetOut:    int64(100_000 + a.rng.Intn(500_000)),
		Load1m:    math.Max(0, a.cpu/25+a.rng.NormFloat64()*0.2),
		UptimeSec: int64(now.Sub(a.boot).Seconds()),
	}
}

// tick sends one sample (plus any buffered backlog) and answers returned tasks.
func (a *simAgent) tick(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	resp, err := a.cl.PushAndFlush(ctx, a.rb, a.sample(), a.caps)
	lat := time.Since(start)
	if err != nil {
		return lat, err
	}
	for _, t := range resp.Tasks {
		res, xerr := a.exec.Execute(ctx, executor.Task{ID: t.ID, Action: t.Action, Params: t.Params})
		if res.Status == "" && xerr != nil {
			res = executor.ExecutionResult{Status: executor.StatusFailed, Output: xerr.Error()}
		}
		if rerr := a.cl.ReportTaskResult(ctx, t.ID, res.Status, res); rerr != nil {
			slog.Warn("task result report failed", "task", t.ID, "error", rerr)
		}
	}
	return lat, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	mode := flag.String("mode", "demo", "demo | load")
	url := flag.String("url", envOr("SERVERPULSE_URL", "http://localhost:8080"), "backend base URL")
	count := flag.Int("count", envInt("SIMULATOR_COUNT", 500), "number of agents (load mode)")
	interval := flag.Duration("interval", envDur("SIMULATOR_INTERVAL", 10*time.Second), "send interval")
	duration := flag.Duration("duration", 60*time.Second, "run duration (load mode)")
	email := flag.String("email", "admin@demo.local", "admin email (load mode)")
	password := flag.String("password", "demo123456", "admin password (load mode)")
	_ = flag.CommandLine.Parse(os.Args[1:])

	if *interval <= 0 {
		fmt.Fprintln(os.Stderr, "error: --interval must be greater than 0")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch *mode {
	case "demo":
		runDemo(ctx, *url, *interval)
	case "load":
		if err := runLoad(ctx, *url, *count, *interval, *duration, *email, *password); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown --mode", *mode)
		os.Exit(2)
	}
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(k)); err == nil && d > 0 {
		return d
	}
	return def
}

func runDemo(ctx context.Context, url string, interval time.Duration) {
	slog.Info("demo mode: attaching to seeded agents", "agents", len(demoAgents), "interval", interval)
	var wg sync.WaitGroup
	for i, d := range demoAgents {
		wg.Add(1)
		go func(i int, d demoAgent) {
			defer wg.Done()
			a := newSimAgent(url, d.agentID, d.secret, d.services, d.containers, d.cpu, d.ram, d.disk, int64(i+1))
			a.diskStep = d.diskStep
			a.spikeEvery = d.spikeEvery
			backoff := client.NewBackoff(time.Second, time.Minute)
			wait := time.Duration(rand.Int63n(int64(interval)))
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				if _, err := a.tick(ctx); err != nil {
					wait = backoff.Next()
					slog.Warn("demo agent send failed", "agent", d.agentID, "error", err, "retry_in", wait)
					continue
				}
				backoff.Reset()
				wait = interval
			}
		}(i, d)
	}
	wg.Wait()
}

type loadStats struct {
	mu        sync.Mutex
	latencies []time.Duration
	errors    int
	enrollErr int
}

func (s *loadStats) record(lat time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.errors++
		return
	}
	s.latencies = append(s.latencies, lat)
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	return sorted[idx]
}

func runLoad(ctx context.Context, url string, count int, interval, duration time.Duration, email, password string) error {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 512
	tr.MaxIdleConnsPerHost = 512
	hc := &http.Client{
		Timeout:   30 * time.Second,
		Transport: tr,
	}
	token, err := adminToken(ctx, hc, url, email, password)
	if err != nil {
		return err
	}
	slog.Info("load mode", "agents", count, "interval", interval, "duration", duration)

	stats := &loadStats{}
	sem := make(chan struct{}, 50)
	var wg sync.WaitGroup
	var agentsMu sync.Mutex
	var agents []*simAgent
	runID := time.Now().Unix()

	// Phase 1: enroll everyone; the --duration clock starts only afterwards.
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			creds, err := enrollOne(ctx, hc, url, token, fmt.Sprintf("load-%d-%04d", runID, i))
			<-sem
			if err != nil {
				stats.mu.Lock()
				stats.enrollErr++
				stats.mu.Unlock()
				slog.Warn("enroll failed", "agent", i, "error", err)
				return
			}
			a := newSimAgent(url, creds.AgentID, creds.AgentSecret, []string{"nginx"}, []string{"app"},
				10+rand.Float64()*60, 30+rand.Float64()*50, 20+rand.Float64()*50, int64(i)+runID, client.WithHTTPClient(hc))
			agentsMu.Lock()
			agents = append(agents, a)
			agentsMu.Unlock()
		}(i)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Phase 2: stream for the configured duration.
	runCtx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	start := time.Now()
	for _, a := range agents {
		wg.Add(1)
		go func(a *simAgent) {
			defer wg.Done()
			// Spread first sends across one interval to avoid a synchronized burst.
			next := time.After(time.Duration(rand.Int63n(int64(interval))))
			for {
				select {
				case <-runCtx.Done():
					return
				case <-next:
				}
				lat, err := a.tick(runCtx)
				if runCtx.Err() != nil {
					return
				}
				stats.record(lat, err)
				next = time.After(interval)
			}
		}(a)
	}
	wg.Wait()

	stats.mu.Lock()
	defer stats.mu.Unlock()
	sort.Slice(stats.latencies, func(i, j int) bool { return stats.latencies[i] < stats.latencies[j] })
	total := len(stats.latencies) + stats.errors
	rate := 0.0
	if total > 0 {
		rate = float64(stats.errors) / float64(total) * 100
	}
	fmt.Printf("agents requested:   %d (enroll failures: %d)\n", count, stats.enrollErr)
	fmt.Printf("elapsed:            %s\n", time.Since(start).Round(time.Millisecond))
	fmt.Printf("ingest requests:    %d (errors: %d)\n", total, stats.errors)
	fmt.Printf("latency p50/p95/p99: %s / %s / %s\n",
		percentile(stats.latencies, 50).Round(time.Millisecond),
		percentile(stats.latencies, 95).Round(time.Millisecond),
		percentile(stats.latencies, 99).Round(time.Millisecond))
	fmt.Printf("error rate:         %.2f%%\n", rate)
	return nil
}

func apiPost(ctx context.Context, hc *http.Client, u, bearer string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return &client.StatusError{Code: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// adminToken logs in as admin, falling back to /auth/demo-login.
func adminToken(ctx context.Context, hc *http.Client, url, email, password string) (string, error) {
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	err := apiPost(ctx, hc, url+"/api/v1/auth/login", "", map[string]string{"email": email, "password": password}, &tok)
	if err != nil || tok.AccessToken == "" {
		slog.Warn("admin login failed; trying demo-login", "error", err)
		tok.AccessToken = ""
		if err2 := apiPost(ctx, hc, url+"/api/v1/auth/demo-login", "", nil, &tok); err2 != nil {
			return "", fmt.Errorf("admin login and demo-login both failed: %v / %v", err, err2)
		}
	}
	if tok.AccessToken == "" {
		return "", fmt.Errorf("no access token returned")
	}
	return tok.AccessToken, nil
}

func enrollOne(ctx context.Context, hc *http.Client, url, bearer, name string) (*client.RegisterResult, error) {
	var et struct {
		Token string `json:"token"`
	}
	if err := apiPost(ctx, hc, url+"/api/v1/enroll/token", bearer, map[string]any{"server_name": name, "tags": []string{"loadtest"}}, &et); err != nil {
		return nil, fmt.Errorf("enrollment token: %w", err)
	}
	return client.Register(ctx, hc, url, client.RegisterRequest{
		Token: et.Token, Hostname: name + ".sim.internal", IP: "10.99.0.1", OS: "simulated", Version: "sim",
		Capabilities: client.Capabilities{AllowedServices: []string{"nginx"}, AllowedContainers: []string{"app"}},
	})
}
