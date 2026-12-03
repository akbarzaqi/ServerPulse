package actions

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/serverpulse/backend/internal/servers"
)

const (
	ActionServiceList    = "service.list"
	ActionServiceRestart = "service.restart"
	ActionDockerList     = "docker.list"
	ActionDockerStart    = "docker.start"
	ActionDockerStop     = "docker.stop"
	ActionDockerLogs     = "docker.logs"

	DefaultDockerLogsTail = 100
	MinDockerLogsTail     = 1
	MaxDockerLogsTail     = 200
)

var (
	ErrUnknownAction    = errors.New("action is not in allowlist")
	ErrInvalidTarget    = errors.New("invalid action target")
	ErrTargetNotAllowed = errors.New("target is not in agent capabilities allowlist")
	ErrInvalidParams    = errors.New("invalid action parameters")

	targetNameRegex = regexp.MustCompile(`^[a-zA-Z0-9@._-]+$`)
)

// IsAllowedAction reports whether action is in the strict operational allowlist.
func IsAllowedAction(action string) bool {
	switch action {
	case ActionServiceList, ActionServiceRestart,
		ActionDockerList, ActionDockerStart, ActionDockerStop, ActionDockerLogs:
		return true
	default:
		return false
	}
}

// IsRiskyAction reports whether action mutates runtime state and requires dual-admin approval on production servers.
func IsRiskyAction(action string) bool {
	switch action {
	case ActionServiceRestart, ActionDockerStart, ActionDockerStop:
		return true
	default:
		return false
	}
}

// ValidateAction enforces the strict action allowlist, safe target regex, docker.logs tail bounds,
// and agent-advertised capabilities (failing closed when capabilities are present with empty allowlists).
func ValidateAction(action string, params map[string]any, caps *servers.Capabilities) error {
	if !IsAllowedAction(action) {
		return fmt.Errorf("%w: %q", ErrUnknownAction, action)
	}

	switch action {
	case ActionServiceList, ActionDockerList:
		return nil

	case ActionServiceRestart:
		target, err := extractTarget(params, "service")
		if err != nil {
			return err
		}
		if err := validateTargetName(target); err != nil {
			return err
		}
		if caps != nil && !containsString(caps.AllowedServices, target) {
			return fmt.Errorf("%w: service %q", ErrTargetNotAllowed, target)
		}
		return nil

	case ActionDockerStart, ActionDockerStop:
		target, err := extractTarget(params, "container")
		if err != nil {
			return err
		}
		if err := validateTargetName(target); err != nil {
			return err
		}
		if caps != nil && !containsString(caps.AllowedContainers, target) {
			return fmt.Errorf("%w: container %q", ErrTargetNotAllowed, target)
		}
		return nil

	case ActionDockerLogs:
		target, err := extractTarget(params, "container")
		if err != nil {
			return err
		}
		if err := validateTargetName(target); err != nil {
			return err
		}
		if caps != nil && !containsString(caps.AllowedContainers, target) {
			return fmt.Errorf("%w: container %q", ErrTargetNotAllowed, target)
		}
		if _, err := parseDockerLogsTail(params); err != nil {
			return err
		}
		return nil

	default:
		return fmt.Errorf("%w: %q", ErrUnknownAction, action)
	}
}

// normalizeParams returns a shallow copy of params with canonical target keys and defaults applied
// (e.g. target -> service/container, docker.logs tail=100).
func normalizeParams(action string, params map[string]any) map[string]any {
	out := make(map[string]any, len(params)+1)
	for k, v := range params {
		out[k] = v
	}
	switch action {
	case ActionServiceRestart:
		if target, err := extractTarget(params, "service"); err == nil && target != "" {
			out["service"] = target
			delete(out, "target")
		}
	case ActionDockerStart, ActionDockerStop, ActionDockerLogs:
		if target, err := extractTarget(params, "container"); err == nil && target != "" {
			out["container"] = target
			delete(out, "target")
		}
	}
	if action == ActionDockerLogs {
		tail, err := parseDockerLogsTail(params)
		if err == nil {
			out["tail"] = tail
		}
	}
	return out
}

// actionTargetKey builds the deterministic action key used for Redis remediation attempt tracking.
func actionTargetKey(action string, params map[string]any) string {
	switch action {
	case ActionServiceRestart:
		if target, err := extractTarget(params, "service"); err == nil && target != "" {
			return action + ":" + target
		}
	case ActionDockerStart, ActionDockerStop, ActionDockerLogs:
		if target, err := extractTarget(params, "container"); err == nil && target != "" {
			return action + ":" + target
		}
	}
	return action
}

func extractTarget(params map[string]any, primaryKey string) (string, error) {
	if params == nil {
		return "", fmt.Errorf("%w: %s is required", ErrInvalidTarget, primaryKey)
	}
	primaryVal, hasPrimary := params[primaryKey]
	targetVal, hasTarget := params["target"]

	var raw any
	switch {
	case hasPrimary && primaryVal != nil && hasTarget && targetVal != nil:
		pStr, pOK := primaryVal.(string)
		tStr, tOK := targetVal.(string)
		if !pOK || !tOK || pStr != tStr {
			return "", fmt.Errorf("%w: conflicting %s and target values", ErrInvalidTarget, primaryKey)
		}
		raw = pStr
	case hasPrimary && primaryVal != nil:
		raw = primaryVal
	case hasTarget && targetVal != nil:
		raw = targetVal
	default:
		return "", fmt.Errorf("%w: %s is required", ErrInvalidTarget, primaryKey)
	}

	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%w: %s must be a string", ErrInvalidTarget, primaryKey)
	}
	if s == "" {
		return "", fmt.Errorf("%w: %s cannot be empty", ErrInvalidTarget, primaryKey)
	}
	return s, nil
}

func validateTargetName(target string) error {
	if target == "" {
		return fmt.Errorf("%w: empty target", ErrInvalidTarget)
	}
	if strings.Contains(target, "..") || strings.HasPrefix(target, "-") {
		return fmt.Errorf("%w: unsafe target %q", ErrInvalidTarget, target)
	}
	if !targetNameRegex.MatchString(target) {
		return fmt.Errorf("%w: target %q contains disallowed characters", ErrInvalidTarget, target)
	}
	return nil
}

func parseDockerLogsTail(params map[string]any) (int, error) {
	if params == nil {
		return DefaultDockerLogsTail, nil
	}
	raw, exists := params["tail"]
	if !exists || raw == nil {
		return DefaultDockerLogsTail, nil
	}

	var tail int
	switch v := raw.(type) {
	case int:
		tail = v
	case int32:
		tail = int(v)
	case int64:
		tail = int(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, fmt.Errorf("%w: tail must be an integer", ErrInvalidParams)
		}
		tail = int(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%w: tail must be an integer", ErrInvalidParams)
		}
		tail = int(n)
	default:
		return 0, fmt.Errorf("%w: tail must be an integer", ErrInvalidParams)
	}

	if tail < MinDockerLogsTail || tail > MaxDockerLogsTail {
		return 0, fmt.Errorf("%w: tail must be between %d and %d", ErrInvalidParams, MinDockerLogsTail, MaxDockerLogsTail)
	}
	return tail, nil
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
