// Command agent is the ServerPulse Linux host agent (`enroll` and `run`).
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/serverpulse/agent/internal/buffer"
	"github.com/serverpulse/agent/internal/client"
	"github.com/serverpulse/agent/internal/collector"
	"github.com/serverpulse/agent/internal/config"
	"github.com/serverpulse/agent/internal/executor"
)

const (
	version            = "1.0.0"
	maxConcurrentTasks = 2
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "enroll":
		err = enroll(os.Args[2:])
	case "run":
		err = run(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: serverpulse-agent <enroll|run> [flags]")
	os.Exit(2)
}

func enroll(args []string) error {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	path := fs.String("config", config.DefaultPath, "config file to write")
	url := fs.String("url", os.Getenv("SERVERPULSE_URL"), "backend base URL")
	token := fs.String("token", os.Getenv("ENROLL_TOKEN"), "single-use enrollment token")
	services := fs.String("services", os.Getenv("ALLOWED_SERVICES"), "comma-separated allowed systemd services")
	containers := fs.String("containers", os.Getenv("ALLOWED_CONTAINERS"), "comma-separated allowed docker containers")
	_ = fs.Parse(args)
	if *url == "" || *token == "" {
		return fmt.Errorf("--url and --token are required")
	}
	host, _ := os.Hostname()
	cfg := config.Config{
		ServerURL:         *url,
		Interval:          config.DefaultInterval.String(),
		AllowedServices:   config.SplitList(*services),
		AllowedContainers: config.SplitList(*containers),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := client.Register(ctx, nil, *url, client.RegisterRequest{
		Token:    *token,
		Hostname: host,
		IP:       localIP(),
		OS:       runtime.GOOS + "/" + runtime.GOARCH,
		Version:  version,
		Capabilities: client.Capabilities{
			AllowedServices:   nonNil(cfg.AllowedServices),
			AllowedContainers: nonNil(cfg.AllowedContainers),
		},
	})
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	cfg.AgentID, cfg.AgentSecret = res.AgentID, res.AgentSecret
	if err := config.Save(*path, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Printf("enrolled as agent %s (server %s); config written to %s\n", res.AgentID, res.ServerID, *path)
	return nil
}

func run(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	path := fs.String("config", config.DefaultPath, "config file")
	_ = fs.Parse(args)
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cl := client.New(cfg.ServerURL, cfg.AgentID, cfg.AgentSecret)
	exec := executor.New(cfg.AllowedServices, cfg.AllowedContainers)
	col := collector.New()
	rb := buffer.New[client.MetricSample](buffer.DefaultCapacity)
	caps := &client.Capabilities{AllowedServices: nonNil(cfg.AllowedServices), AllowedContainers: nonNil(cfg.AllowedContainers)}
	backoff := client.NewBackoff(time.Second, time.Minute)
	var nextAttempt time.Time
	taskSlots := make(chan struct{}, maxConcurrentTasks) // slow tasks must not stall collection
	var taskWG sync.WaitGroup

	interval := cfg.IntervalDuration()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	slog.Info("agent running", "server", cfg.ServerURL, "interval", interval)

	for {
		select {
		case <-ctx.Done():
			taskWG.Wait()
			return nil
		case <-ticker.C:
		}
		sample := col.Collect(ctx)
		if time.Now().Before(nextAttempt) {
			rb.Push(sample)
			continue
		}
		resp, err := cl.PushAndFlush(ctx, rb, sample, caps)
		if err != nil {
			d := backoff.Next()
			nextAttempt = time.Now().Add(d)
			slog.Warn("send failed; buffering", "error", err, "buffered", rb.Len(), "retry_in", d)
			continue
		}
		backoff.Reset()
		nextAttempt = time.Time{}
		for _, t := range resp.Tasks {
			select {
			case taskSlots <- struct{}{}:
				taskWG.Add(1)
				go func(t client.QueuedTask) {
					defer taskWG.Done()
					defer func() { <-taskSlots }()
					handleTask(ctx, cl, exec, t)
				}(t)
			default:
				slog.Warn("task workers busy; reporting task as failed", "task", t.ID)
				taskWG.Add(1)
				go func(t client.QueuedTask) {
					defer taskWG.Done()
					reportCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_ = cl.ReportTaskResult(reportCtx, t.ID, executor.StatusFailed,
						executor.ExecutionResult{Status: executor.StatusFailed, Output: "agent busy; retry later"})
				}(t)
			}
		}
	}
}

func handleTask(ctx context.Context, cl *client.Client, exec *executor.Executor, t client.QueuedTask) {
	res, err := exec.Execute(ctx, executor.Task{ID: t.ID, Action: t.Action, Params: t.Params})
	if res.Status == "" { // rejected before execution
		res = executor.ExecutionResult{Status: executor.StatusFailed, Output: err.Error()}
	}
	if err != nil {
		slog.Warn("task failed", "task", t.ID, "action", t.Action, "error", err)
	}
	reportCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if rerr := cl.ReportTaskResult(reportCtx, t.ID, res.Status, res); rerr != nil {
		slog.Error("report task result failed", "task", t.ID, "error", rerr)
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func localIP() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	return ""
}
