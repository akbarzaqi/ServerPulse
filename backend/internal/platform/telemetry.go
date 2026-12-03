package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

// Pinger represents a dependency whose liveness can be checked with Ping.
type Pinger interface {
	Ping(ctx context.Context) error
}

// HealthHandler returns an HTTP handler that verifies PostgreSQL/TimescaleDB
// and Redis readiness. Returns 200 {"status":"ok"} when healthy, or 503 otherwise.
func HealthHandler(pool *pgxpool.Pool, rdb *redis.Client) http.HandlerFunc {
	var db Pinger
	if pool != nil {
		db = pool
	}
	return healthHandler(db, rdb)
}

func healthHandler(db Pinger, rdb *redis.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		dbOK := db != nil && db.Ping(ctx) == nil
		redisOK := rdb != nil && rdb.Ping(ctx).Err() == nil

		w.Header().Set("Content-Type", "application/json")
		if dbOK && redisOK {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
			return
		}

		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "unavailable",
			"db":     dbOK,
			"redis":  redisOK,
		})
	}
}

// MetricsHandler exposes Prometheus metrics for the backend process.
func MetricsHandler() http.Handler {
	return promhttp.Handler()
}
