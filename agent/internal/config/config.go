// Package config loads and saves agent configuration (YAML file with env overrides).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultPath is where `enroll` writes the config.
const DefaultPath = "/etc/serverpulse/agent.yaml"

// DefaultInterval is the metrics collection interval.
const DefaultInterval = 10 * time.Second

// Config is the agent configuration.
type Config struct {
	ServerURL         string   `yaml:"server_url"`
	AgentID           string   `yaml:"agent_id"`
	AgentSecret       string   `yaml:"agent_secret"`
	Interval          string   `yaml:"interval,omitempty"`
	AllowedServices   []string `yaml:"allowed_services"`
	AllowedContainers []string `yaml:"allowed_containers"`
}

// IntervalDuration parses Interval, falling back to DefaultInterval.
func (c Config) IntervalDuration() time.Duration {
	if d, err := time.ParseDuration(c.Interval); err == nil && d > 0 {
		return d
	}
	return DefaultInterval
}

// Load reads the YAML file at path (missing file is fine) and applies env overrides.
func Load(path string) (Config, error) {
	var c Config
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(data, &c); err != nil {
				return c, fmt.Errorf("parse %s: %w", path, err)
			}
		case !errors.Is(err, os.ErrNotExist):
			return c, err
		}
	}
	ApplyEnv(&c, os.Getenv)
	return c, nil
}

// ApplyEnv overrides fields from SERVERPULSE_URL, AGENT_ID, AGENT_SECRET, INTERVAL,
// ALLOWED_SERVICES and ALLOWED_CONTAINERS (comma-separated lists).
func ApplyEnv(c *Config, get func(string) string) {
	if v := get("SERVERPULSE_URL"); v != "" {
		c.ServerURL = v
	}
	if v := get("AGENT_ID"); v != "" {
		c.AgentID = v
	}
	if v := get("AGENT_SECRET"); v != "" {
		c.AgentSecret = v
	}
	if v := get("INTERVAL"); v != "" {
		c.Interval = v
	}
	if v := get("ALLOWED_SERVICES"); v != "" {
		c.AllowedServices = SplitList(v)
	}
	if v := get("ALLOWED_CONTAINERS"); v != "" {
		c.AllowedContainers = SplitList(v)
	}
}

// SplitList splits a comma-separated list, trimming blanks.
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Validate checks that the fields required to run are present.
func (c Config) Validate() error {
	if c.ServerURL == "" || c.AgentID == "" || c.AgentSecret == "" {
		return errors.New("config requires server_url, agent_id and agent_secret (run `agent enroll` first)")
	}
	return nil
}

// Save writes the config with mode 0600 (it contains the agent secret).
func Save(path string, c Config) error {
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}
