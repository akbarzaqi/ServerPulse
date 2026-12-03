package platform

import (
	"fmt"
	"os"
	"strconv"
	"time"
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
}

// LoadConfig reads configuration from environment variables and applies defaults.
func LoadConfig() (Config, error) {
	cfg := Config{
		Port:                 getEnv("PORT", "8080"),
		DatabaseURL:          getEnv("DATABASE_URL", "postgres://serverpulse:serverpulse@localhost:5432/serverpulse?sslmode=disable"),
		RedisAddr:            getEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:        os.Getenv("REDIS_PASSWORD"),
		JWTSecret:            getEnv("JWT_SECRET", "dev-insecure-jwt-secret-change-in-production"),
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
