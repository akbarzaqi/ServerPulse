// Package executor runs allowlisted operational tasks without ever invoking a shell.
package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ActionServiceList    = "service.list"
	ActionServiceRestart = "service.restart"
	ActionDockerList     = "docker.list"
	ActionDockerStart    = "docker.start"
	ActionDockerStop     = "docker.stop"
	ActionDockerLogs     = "docker.logs"

	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"

	defaultTail    = 100
	maxTail        = 200
	maxOutputBytes = 64 * 1024
	commandTimeout = 30 * time.Second
)

var (
	ErrUnknownAction    = errors.New("executor: unknown action")
	ErrInvalidParams    = errors.New("executor: invalid params")
	ErrInvalidTarget    = errors.New("executor: invalid target name")
	ErrTargetNotAllowed = errors.New("executor: target not in local allowlist")

	targetRe = regexp.MustCompile(`^[a-zA-Z0-9@._-]+$`)
)

// Task is a command dispatched by the backend.
type Task struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params,omitempty"`
}

// ExecutionResult is reported back to the backend as the task result.
type ExecutionResult struct {
	Status string `json:"status"`
	Output string `json:"output"`
}

// CommandRunner executes a binary with a fixed argument slice (never via a shell).
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	var buf bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

// Executor validates and runs tasks against local allowlists.
type Executor struct {
	services   map[string]struct{}
	containers map[string]struct{}
	runner     CommandRunner
}

// Option configures an Executor.
type Option func(*Executor)

// WithRunner injects a CommandRunner (used in tests).
func WithRunner(r CommandRunner) Option {
	return func(e *Executor) {
		if r != nil {
			e.runner = r
		}
	}
}

// New builds an Executor. Empty allowlists reject every target (fail closed).
func New(allowedServices, allowedContainers []string, opts ...Option) *Executor {
	e := &Executor{
		services:   toSet(allowedServices),
		containers: toSet(allowedContainers),
		runner:     execRunner{},
	}
	for _, o := range opts {
		o(e)
	}
	return e
}

func toSet(in []string) map[string]struct{} {
	m := make(map[string]struct{}, len(in))
	for _, s := range in {
		m[s] = struct{}{}
	}
	return m
}

// validName enforces the strict name grammar before any allowlist lookup.
func validName(s string) bool {
	if !targetRe.MatchString(s) || strings.Contains(s, "..") || strings.HasPrefix(s, "-") {
		return false
	}
	return true
}

func resolve(raw string, allowed map[string]struct{}) (string, error) {
	if !validName(raw) {
		return "", fmt.Errorf("%w: %q", ErrInvalidTarget, raw)
	}
	if _, ok := allowed[raw]; !ok {
		return "", fmt.Errorf("%w: %q", ErrTargetNotAllowed, raw)
	}
	return raw, nil
}

// Execute validates and runs a task. Validation failures return a zero result and a sentinel error;
// command failures return a failed result together with the error.
func (e *Executor) Execute(ctx context.Context, t Task) (ExecutionResult, error) {
	switch t.Action {
	case ActionServiceList:
		return e.run(ctx, "systemctl", "list-units", "--type=service", "--no-pager", "--no-legend")
	case ActionDockerList:
		return e.run(ctx, "docker", "ps", "-a", "--format", "{{.Names}}\t{{.Status}}\t{{.Image}}")
	case ActionServiceRestart:
		var p struct {
			Service string `json:"service"`
		}
		if err := decode(t.Params, &p); err != nil {
			return ExecutionResult{}, err
		}
		name, err := resolve(p.Service, e.services)
		if err != nil {
			return ExecutionResult{}, err
		}
		return e.run(ctx, "systemctl", "restart", name)
	case ActionDockerStart, ActionDockerStop, ActionDockerLogs:
		var p struct {
			Container string `json:"container"`
			Tail      *int   `json:"tail"`
		}
		if err := decode(t.Params, &p); err != nil {
			return ExecutionResult{}, err
		}
		name, err := resolve(p.Container, e.containers)
		if err != nil {
			return ExecutionResult{}, err
		}
		switch t.Action {
		case ActionDockerStart:
			return e.run(ctx, "docker", "start", name)
		case ActionDockerStop:
			return e.run(ctx, "docker", "stop", name)
		}
		tail := defaultTail
		if p.Tail != nil {
			tail = *p.Tail
		}
		if tail < 1 || tail > maxTail {
			return ExecutionResult{}, fmt.Errorf("%w: tail must be 1..%d", ErrInvalidParams, maxTail)
		}
		return e.run(ctx, "docker", "logs", "--tail", strconv.Itoa(tail), name)
	default:
		return ExecutionResult{}, fmt.Errorf("%w: %q", ErrUnknownAction, t.Action)
	}
}

func decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: missing params", ErrInvalidParams)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidParams, err)
	}
	return nil
}

func (e *Executor) run(ctx context.Context, name string, args ...string) (ExecutionResult, error) {
	out, err := e.runner.Run(ctx, name, args...)
	if len(out) > maxOutputBytes {
		out = out[:maxOutputBytes]
	}
	if err != nil {
		return ExecutionResult{Status: StatusFailed, Output: string(out)}, fmt.Errorf("%s failed: %w", name, err)
	}
	return ExecutionResult{Status: StatusSucceeded, Output: string(out)}, nil
}
