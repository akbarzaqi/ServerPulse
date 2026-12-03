package platform

import (
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultDemoJWTSecret is only allowed when DEMO_MODE=true.
	DefaultDemoJWTSecret = "dev-insecure-jwt-secret-change-in-production"
	// MinJWTSecretBytes is the minimum required JWT secret length when DEMO_MODE=false.
	MinJWTSecretBytes = 32
)

// Config holds runtime configuration for the ServerPulse backend.
type Config struct {
	Port                 string
	DatabaseURL          string
	RedisAddr            string
	RedisPassword        string
	JWTSecret            string
	DemoMode             bool
	OfflineTimeout       time.Duration
	RawRetentionDays     int
	AggRetentionDays     int
	InitialAdminEmail    string
	InitialAdminPassword string
	TelegramBotToken     string
	TelegramChatID       string
	TrustedProxies       []netip.Prefix
}

// LoadConfig reads configuration from environment variables and applies defaults.
func LoadConfig() (Config, error) {
	cfg := Config{
		Port:                 getEnv("PORT", "8080"),
		DatabaseURL:          getEnv("DATABASE_URL", "postgres://serverpulse:serverpulse@localhost:5432/serverpulse?sslmode=disable"),
		RedisAddr:            getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:        os.Getenv("REDIS_PASSWORD"),
		OfflineTimeout:       30 * time.Second,
		RawRetentionDays:     7,
		AggRetentionDays:     30,
		InitialAdminEmail:    os.Getenv("INITIAL_ADMIN_EMAIL"),
		InitialAdminPassword: os.Getenv("INITIAL_ADMIN_PASSWORD"),
		TelegramBotToken:     os.Getenv("TELEGRAM_BOT_TOKEN"),
		TelegramChatID:       os.Getenv("TELEGRAM_CHAT_ID"),
	}

	if v := os.Getenv("DEMO_MODE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid DEMO_MODE %q: %w", v, err)
		}
		cfg.DemoMode = b
	}

	jwtSecret := os.Getenv("JWT_SECRET")
	if cfg.DemoMode {
		if jwtSecret == "" {
			jwtSecret = DefaultDemoJWTSecret
		}
	} else {
		switch {
		case jwtSecret == "":
			return Config{}, fmt.Errorf("JWT_SECRET must be set when DEMO_MODE=false")
		case jwtSecret == DefaultDemoJWTSecret:
			return Config{}, fmt.Errorf("JWT_SECRET must not use the insecure default when DEMO_MODE=false")
		case len(jwtSecret) < MinJWTSecretBytes:
			return Config{}, fmt.Errorf("JWT_SECRET must be at least %d bytes when DEMO_MODE=false", MinJWTSecretBytes)
		}
	}
	cfg.JWTSecret = jwtSecret

	if v := os.Getenv("TRUSTED_PROXIES"); strings.TrimSpace(v) != "" {
		prefixes, err := ParseTrustedProxies(v)
		if err != nil {
			return Config{}, err
		}
		cfg.TrustedProxies = prefixes
	}

	if v := os.Getenv("OFFLINE_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid OFFLINE_TIMEOUT %q: %w", v, err)
		}
		if d <= 0 {
			return Config{}, fmt.Errorf("OFFLINE_TIMEOUT must be positive, got %v", d)
		}
		cfg.OfflineTimeout = d
	}

	if v := os.Getenv("RAW_RETENTION_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("invalid RAW_RETENTION_DAYS %q: must be a positive integer", v)
		}
		cfg.RawRetentionDays = n
	}

	if v := os.Getenv("AGG_RETENTION_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return Config{}, fmt.Errorf("invalid AGG_RETENTION_DAYS %q: must be a positive integer", v)
		}
		cfg.AggRetentionDays = n
	}

	return cfg, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// ParseTrustedProxies parses a comma-separated list of CIDRs or bare IP addresses into netip.Prefix values.
func ParseTrustedProxies(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("invalid TRUSTED_PROXIES entry %q: %w", s, err)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}
