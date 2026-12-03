package executor

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type recordedCall struct {
	name string
	args []string
}

type fakeRunner struct {
	calls  []recordedCall
	output string
	err    error
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	cp := make([]string, len(args))
	copy(cp, args)
	f.calls = append(f.calls, recordedCall{name: name, args: cp})
	return []byte(f.output), f.err
}

func TestExecutorStrictAllowlistAndNoShell(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{output: "restarted ok\n"}
	exec := New([]string{"nginx", "postgresql"}, []string{"api-gateway", "redis-cache"}, WithRunner(runner))

	// 1. Allowed service.restart invokes systemctl directly with exact arg slice ["restart", "nginx"] (no shell).
	res, err := exec.Execute(context.Background(), Task{
		ID:     "task-1",
		Action: ActionServiceRestart,
		Params: json.RawMessage(`{"service":"nginx"}`),
	})
	if err != nil {
		t.Fatalf("expected allowed service.restart to succeed, got error: %v", err)
	}
	if res.Status != StatusSucceeded {
		t.Fatalf("expected status %q, got %q", StatusSucceeded, res.Status)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected 1 runner call, got %d", len(runner.calls))
	}
	if runner.calls[0].name != "systemctl" {
		t.Fatalf("expected binary %q (never a shell), got %q", "systemctl", runner.calls[0].name)
	}
	wantArgs := []string{"restart", "nginx"}
	if !reflect.DeepEqual(runner.calls[0].args, wantArgs) {
		t.Fatalf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}

	// 2. Disallowed service name must be rejected without invoking runner.
	_, err = exec.Execute(context.Background(), Task{
		ID:     "task-2",
		Action: ActionServiceRestart,
		Params: json.RawMessage(`{"service":"sshd"}`),
	})
	if !errors.Is(err, ErrTargetNotAllowed) {
		t.Fatalf("expected ErrTargetNotAllowed for sshd, got %v", err)
	}

	// 3. Injection strings, path traversal, and leading flags must all be rejected.
	badTargets := []string{
		"nginx; id",
		"nginx && cat /etc/shadow",
		"$(whoami)",
		"`id`",
		"../nginx",
		"-f",
		"--no-block",
		"nginx|nc",
		"nginx\nid",
	}
	for _, bad := range badTargets {
		params, _ := json.Marshal(map[string]any{"service": bad})
		_, err := exec.Execute(context.Background(), Task{
			ID:     "task-bad",
			Action: ActionServiceRestart,
			Params: params,
		})
		if !errors.Is(err, ErrInvalidTarget) {
			t.Fatalf("target %q: expected ErrInvalidTarget, got %v", bad, err)
		}
	}

	if len(runner.calls) != 1 {
		t.Fatalf("runner must not be called for rejected tasks; got %d calls", len(runner.calls))
	}
}

func TestExecutorAllAllowlistedActionsAndDockerLogsTail(t *testing.T) {
	t.Parallel()

	runner := &fakeRunner{output: "ok"}
	exec := New([]string{"nginx"}, []string{"api-gateway"}, WithRunner(runner))

	// service.list
	if _, err := exec.Execute(context.Background(), Task{ID: "t1", Action: ActionServiceList}); err != nil {
		t.Fatalf("service.list failed: %v", err)
	}
	// docker.list
	if _, err := exec.Execute(context.Background(), Task{ID: "t2", Action: ActionDockerList}); err != nil {
		t.Fatalf("docker.list failed: %v", err)
	}
	// docker.start
	if _, err := exec.Execute(context.Background(), Task{
		ID:     "t3",
		Action: ActionDockerStart,
		Params: json.RawMessage(`{"container":"api-gateway"}`),
	}); err != nil {
		t.Fatalf("docker.start failed: %v", err)
	}
	// docker.stop
	if _, err := exec.Execute(context.Background(), Task{
		ID:     "t4",
		Action: ActionDockerStop,
		Params: json.RawMessage(`{"container":"api-gateway"}`),
	}); err != nil {
		t.Fatalf("docker.stop failed: %v", err)
	}
	// docker.logs with explicit tail=50
	if _, err := exec.Execute(context.Background(), Task{
		ID:     "t5",
		Action: ActionDockerLogs,
		Params: json.RawMessage(`{"container":"api-gateway","tail":50}`),
	}); err != nil {
		t.Fatalf("docker.logs failed: %v", err)
	}
	// docker.logs with default tail (100)
	if _, err := exec.Execute(context.Background(), Task{
		ID:     "t6",
		Action: ActionDockerLogs,
		Params: json.RawMessage(`{"container":"api-gateway"}`),
	}); err != nil {
		t.Fatalf("docker.logs default tail failed: %v", err)
	}

	// Verify exact commands and no shell invocation.
	wantCalls := []recordedCall{
		{name: "systemctl", args: []string{"list-units", "--type=service", "--no-pager", "--no-legend"}},
		{name: "docker", args: []string{"ps", "-a", "--format", "{{.Names}}\t{{.Status}}\t{{.Image}}"}},
		{name: "docker", args: []string{"start", "api-gateway"}},
		{name: "docker", args: []string{"stop", "api-gateway"}},
		{name: "docker", args: []string{"logs", "--tail", "50", "api-gateway"}},
		{name: "docker", args: []string{"logs", "--tail", "100", "api-gateway"}},
	}
	if !reflect.DeepEqual(runner.calls, wantCalls) {
		t.Fatalf("calls = %#v, want %#v", runner.calls, wantCalls)
	}

	// docker.logs out-of-range tail rejected.
	for _, raw := range []string{
		`{"container":"api-gateway","tail":0}`,
		`{"container":"api-gateway","tail":-5}`,
		`{"container":"api-gateway","tail":201}`,
		`{"container":"api-gateway","tail":"50"}`,
	} {
		_, err := exec.Execute(context.Background(), Task{
			ID:     "t-tail-bad",
			Action: ActionDockerLogs,
			Params: json.RawMessage(raw),
		})
		if !errors.Is(err, ErrInvalidParams) {
			t.Fatalf("params %s: expected ErrInvalidParams, got %v", raw, err)
		}
	}

	// Disallowed container rejected.
	_, err := exec.Execute(context.Background(), Task{
		ID:     "t-c-bad",
		Action: ActionDockerStop,
		Params: json.RawMessage(`{"container":"postgres"}`),
	})
	if !errors.Is(err, ErrTargetNotAllowed) {
		t.Fatalf("expected ErrTargetNotAllowed for postgres, got %v", err)
	}

	// Unknown action rejected.
	_, err = exec.Execute(context.Background(), Task{
		ID:     "t-act-bad",
		Action: "shell.exec",
		Params: json.RawMessage(`{"cmd":"id"}`),
	})
	if !errors.Is(err, ErrUnknownAction) {
		t.Fatalf("expected ErrUnknownAction, got %v", err)
	}

	// Command failure maps to failed ExecutionResult without nil error.
	failRunner := &fakeRunner{output: "unit not found", err: errors.New("exit status 5")}
	failExec := New([]string{"nginx"}, nil, WithRunner(failRunner))
	res, err := failExec.Execute(context.Background(), Task{
		ID:     "t-fail",
		Action: ActionServiceRestart,
		Params: json.RawMessage(`{"service":"nginx"}`),
	})
	if err == nil {
		t.Fatalf("expected error on command failure")
	}
	if res.Status != StatusFailed || !strings.Contains(res.Output, "unit not found") {
		t.Fatalf("unexpected failed result: %+v", res)
	}
}
