package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/serverpulse/backend/internal/actions"
	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/demo"
	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/users"
	"github.com/serverpulse/backend/internal/ws"
)

// RouterDeps groups all dependencies wired into the HTTP router.
type RouterDeps struct {
	Config         platform.Config
	Redis          *redis.Client
	HealthHandler  http.HandlerFunc
	AuthMiddleware *auth.Middleware
	AuthHandler    *auth.Handler
	UsersHandler   *users.Handler
	ServersHandler *servers.Handler
	MetricsHandler *metrics.Handler
	MetricsStore   metrics.Store
	AlertsHandler  *alerts.Handler
	ActionsHandler *actions.Handler
	AuditHandler   *audit.Handler
	WSHub          *ws.Hub
	AllowedOrigins []string
}

// DiskPredictionResponse is returned by GET /api/v1/servers/{id}/prediction.
type DiskPredictionResponse struct {
	ServerID    uuid.UUID `json:"server_id"`
	ETADays     *float64  `json:"eta_days"`
	SlopePerDay float64   `json:"slope_per_day"`
	Status      string    `json:"status"`
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	if err := run(); err != nil {
		slog.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := platform.LoadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	pool, err := platform.NewDB(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer pool.Close()

	if err := platform.RunMigrations(ctx, pool); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}

	rdb := platform.NewRedis(cfg.RedisAddr, cfg.RedisPassword)
	defer func() { _ = rdb.Close() }()

	if err := rdb.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("ping redis: %w", err)
	}

	// Core stores & services.
	auditStore := audit.NewStore(pool)
	auditHandler := audit.NewHandler(auditStore)

	authSvc := auth.NewService(cfg, auth.NewPGUserStore(pool), rdb, auditStore)
	authHandler := auth.NewHandler(authSvc)
	authMW := auth.NewMiddleware(authSvc)

	usersStore := users.NewPGStore(pool)
	usersSvc := users.NewService(usersStore, auditStore, users.WithTokenInvalidator(authSvc))
	usersHandler := users.NewHandler(usersSvc)

	if cfg.InitialAdminEmail != "" && cfg.InitialAdminPassword != "" {
		if err := usersSvc.BootstrapAdmin(ctx, cfg.InitialAdminEmail, cfg.InitialAdminPassword); err != nil {
			slog.Warn("initial admin bootstrap skipped or failed", "error", err)
		}
	}

	if cfg.DemoMode {
		slog.Info("DEMO_MODE enabled; running idempotent demo seeder")
		if err := demo.SeedIfEnabled(ctx, pool); err != nil {
			return fmt.Errorf("seed demo data: %w", err)
		}
	}

	serversStore := servers.NewPGStore(pool)
	serversSvc := servers.NewService(serversStore, auditStore)
	serversHandler := servers.NewHandler(serversSvc)

	var notifier alerts.Notifier = alerts.NoopNotifier{}
	if cfg.TelegramBotToken != "" && cfg.TelegramChatID != "" {
		notifier = alerts.NewTelegramNotifier(cfg.TelegramBotToken, cfg.TelegramChatID)
	}

	allowedOrigins := resolveAllowedOrigins(cfg.DemoMode)
	hub := ws.NewHub(
		rdb,
		ws.WithContextTokenVerifier(authSvc.VerifyAccessToken),
		ws.WithOriginPatterns(wsOriginPatterns(allowedOrigins)),
	)
	if err := hub.Start(ctx); err != nil {
		return fmt.Errorf("start ws hub: %w", err)
	}
	defer func() { _ = hub.Close() }()

	metricsStore := metrics.NewPGStore(pool)
	alertsStore := alerts.NewPGStore(pool)
	alertsHandler := alerts.NewHandler(alertsStore, auditStore)

	actionsStore := actions.NewPGStore(pool)
	actionsSvc := actions.NewService(actionsStore, serversSvc, rdb, notifier, auditStore, hub)
	actionsHandler := actions.NewHandler(actionsSvc)

	alertsEval := alerts.NewEvaluator(
		alertsStore,
		rdb,
		notifier,
		hub,
		alerts.WithMetricsStore(metricsStore),
		alerts.WithRemediationTrigger(actionsSvc),
	)
	workerCtx, cancelWorkers := context.WithCancel(ctx)
	alertsEval.StartWorkers(workerCtx)
	defer alertsEval.WaitWorkers()
	defer cancelWorkers()

	metricsHandler := metrics.NewHandler(
		metricsStore,
		serversSvc,
		hub,
		metrics.WithTaskDequeuer(actionsSvc),
		metrics.WithOnBatchHook(alertsEval.EvaluateBatchAsync),
		metrics.WithOnRecoveryHook(alertsEval.ResolveOfflineAlert),
	)

	servers.StartHeartbeatMonitor(
		workerCtx,
		serversStore,
		servers.DefaultHeartbeatInterval,
		cfg.OfflineTimeout,
		makeOfflineCallback(workerCtx, alertsStore, notifier, hub),
	)

	router := NewRouter(RouterDeps{
		Config:         cfg,
		Redis:          rdb,
		HealthHandler:  platform.HealthHandler(pool, rdb),
		AuthMiddleware: authMW,
		AuthHandler:    authHandler,
		UsersHandler:   usersHandler,
		ServersHandler: serversHandler,
		MetricsHandler: metricsHandler,
		MetricsStore:   metricsStore,
		AlertsHandler:  alertsHandler,
		ActionsHandler: actionsHandler,
		AuditHandler:   auditHandler,
		WSHub:          hub,
		AllowedOrigins: allowedOrigins,
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("ServerPulse backend listening", "addr", srv.Addr, "demo_mode", cfg.DemoMode)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		slog.Info("shutting down ServerPulse backend")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return nil
}

// NewRouter constructs the chi/v5 HTTP router with CORS, rate limiting, RBAC, and all API routes.
func NewRouter(deps RouterDeps) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(securityHeadersMiddleware)
	r.Use(corsMiddleware(deps.AllowedOrigins))

	if deps.HealthHandler != nil {
		r.Get("/healthz", deps.HealthHandler)
	}
	r.Handle("/metrics", platform.MetricsHandler())

	authLimiter := platform.RateLimitMiddleware(deps.Redis, 20, time.Minute, deps.Config.TrustedProxies...)
	registerLimiter := platform.RateLimitMiddleware(deps.Redis, resolveRegisterRateLimit(), time.Minute, deps.Config.TrustedProxies...)
	ingestLimiter := platform.RateLimitMiddleware(deps.Redis, resolveIngestRateLimit(), time.Minute, deps.Config.TrustedProxies...)

	r.Route("/api/v1", func(r chi.Router) {
		// Auth endpoints (rate-limited).
		r.Route("/auth", func(r chi.Router) {
			r.Use(authLimiter)
			r.Post("/login", deps.AuthHandler.Login)
			r.Post("/refresh", deps.AuthHandler.Refresh)
			r.Post("/logout", deps.AuthHandler.Logout)
			r.Post("/demo-login", deps.AuthHandler.DemoLogin)
			r.With(deps.AuthMiddleware.Authenticate).Get("/me", deps.AuthHandler.Me)
		})

		// Agent endpoints (public enrollment or X-Agent-ID / X-Agent-Secret auth).
		r.With(registerLimiter).Post("/agent/register", deps.ServersHandler.RegisterAgent)
		r.With(ingestLimiter).Post("/agent/metrics", deps.MetricsHandler.Ingest)
		r.With(ingestLimiter).Post("/agent/tasks/{id}/result", withPathParams(deps.ActionsHandler.ReportTaskResult))

		// WebSocket live stream (authenticates via ws.WithContextTokenVerifier / ws.WithTokenVerifier).
		r.Get("/ws", deps.WSHub.ServeWS)

		// Authenticated user endpoints.
		r.Group(func(r chi.Router) {
			r.Use(deps.AuthMiddleware.Authenticate)

			// Read-only / all authenticated roles (viewer, operator, admin).
			r.Get("/servers", deps.ServersHandler.ListServers)
			r.Get("/servers/{id}", withPathParams(deps.ServersHandler.GetServer))
			r.Get("/servers/{id}/metrics", withPathParams(deps.MetricsHandler.Query))
			r.Get("/servers/{id}/prediction", withPathParams(diskPredictionHandler(deps.MetricsStore)))

			r.Get("/alert-rules", deps.AlertsHandler.ListRules)
			r.Get("/alerts", deps.AlertsHandler.ListAlerts)
			r.Get("/tasks", deps.ActionsHandler.ListTasks)
			r.Get("/audit-logs", deps.AuditHandler.List)

			// Operator & Admin endpoints.
			r.Group(func(r chi.Router) {
				r.Use(auth.RequireRole(auth.RoleAdmin, auth.RoleOperator))
				r.Post("/servers/{id}/actions", withPathParams(deps.ActionsHandler.CreateAction))
			})

			// Admin-only endpoints.
			r.Group(func(r chi.Router) {
				r.Use(auth.RequireRole(auth.RoleAdmin))

				r.Get("/users", deps.UsersHandler.List)
				r.Post("/users", deps.UsersHandler.Create)
				r.Patch("/users/{id}", withPathParams(deps.UsersHandler.Update))

				r.Post("/enroll/token", deps.ServersHandler.CreateEnrollmentToken)
				r.Patch("/servers/{id}", withPathParams(deps.ServersHandler.UpdateServer))
				r.Delete("/servers/{id}", withPathParams(deps.ServersHandler.DeleteServer))

				r.Post("/alert-rules", deps.AlertsHandler.CreateRule)
				r.Patch("/alert-rules/{id}", withPathParams(deps.AlertsHandler.UpdateRule))
				r.Delete("/alert-rules/{id}", withPathParams(deps.AlertsHandler.DeleteRule))

				r.Post("/tasks/{id}/approve", withPathParams(deps.ActionsHandler.ApproveTask))
				r.Post("/tasks/{id}/reject", withPathParams(deps.ActionsHandler.RejectTask))
			})
		})
	})

	return r
}

// withPathParams copies chi route parameters into net/http Request.SetPathValue
// so internal handlers using r.PathValue("id") work transparently with chi/v5.
func withPathParams(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rctx := chi.RouteContext(r.Context()); rctx != nil {
			for i, key := range rctx.URLParams.Keys {
				if i < len(rctx.URLParams.Values) {
					r.SetPathValue(key, rctx.URLParams.Values[i])
				}
			}
		}
		next.ServeHTTP(w, r)
	}
}

func diskPredictionHandler(store metrics.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "metrics store not configured"})
			return
		}
		serverID, err := uuid.Parse(strings.TrimSpace(r.PathValue("id")))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server id"})
			return
		}

		since := time.Now().UTC().Add(-24 * time.Hour)
		points, err := store.QueryAggregated(r.Context(), serverID, since)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to query metrics for prediction"})
			return
		}
		if len(points) < alerts.PredictionMinPoints {
			if rawPts, rawErr := store.QueryRaw(r.Context(), serverID, since); rawErr == nil && len(rawPts) > len(points) {
				points = rawPts
			}
		}

		diskPts := make([]alerts.DiskPoint, len(points))
		for i, pt := range points {
			diskPts[i] = alerts.DiskPoint{Time: pt.Time, DiskPercent: pt.Disk}
		}

		etaDays, slope := alerts.PredictDiskExhaustion(diskPts)
		status := "ok"
		switch {
		case len(diskPts) < alerts.PredictionMinPoints || diskPts[len(diskPts)-1].Time.Sub(diskPts[0].Time) < alerts.PredictionMinSpan:
			status = "insufficient_data"
		case etaDays != nil && *etaDays <= 2.0:
			status = "critical"
		case etaDays != nil && *etaDays <= 7.0:
			status = "warning"
		}

		writeJSON(w, http.StatusOK, DiskPredictionResponse{
			ServerID:    serverID,
			ETADays:     etaDays,
			SlopePerDay: slope,
			Status:      status,
		})
	}
}

func makeOfflineCallback(
	parentCtx context.Context,
	alertsStore alerts.Store,
	notifier alerts.Notifier,
	hub ws.Publisher,
) func(servers.Server) {
	return func(srv servers.Server) {
		ctx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
		defer cancel()

		now := time.Now().UTC()
		fingerprint := fmt.Sprintf("offline:%s", srv.ID)

		if alertsStore != nil {
			existing, err := alertsStore.GetFiringAlertByFingerprint(ctx, fingerprint)
			if err != nil {
				slog.ErrorContext(ctx, "offline monitor: failed to check firing alert", "server_id", srv.ID, "error", err)
			} else if existing == nil {
				evt, createErr := alertsStore.CreateAlert(ctx, alerts.AlertEvent{
					ServerID:    srv.ID,
					Kind:        alerts.KindOffline,
					Severity:    alerts.SeverityCritical,
					Status:      alerts.StatusFiring,
					Fingerprint: fingerprint,
					Message:     fmt.Sprintf("Server %s (%s) went offline", srv.Name, srv.IP),
					Details: map[string]any{
						"server_name": srv.Name,
						"ip":          srv.IP,
					},
					StartedAt: now,
				})
				if createErr != nil {
					slog.ErrorContext(ctx, "offline monitor: failed to create offline alert", "server_id", srv.ID, "error", createErr)
				} else {
					if notifier != nil {
						if err := notifier.Send(ctx, evt); err != nil {
							slog.ErrorContext(ctx, "offline monitor: failed to notify offline alert", "server_id", srv.ID, "error", err)
						}
					}
					if hub != nil {
						_ = hub.Publish(ctx, ws.Event{
							Type:      "alert.event",
							ServerID:  srv.ID.String(),
							Timestamp: now,
							Payload:   evt,
						})
					}
				}
			}
		}

		if hub != nil {
			if err := hub.Publish(ctx, ws.Event{
				Type:      "server.status",
				ServerID:  srv.ID.String(),
				Timestamp: now,
				Payload: map[string]any{
					"status": servers.StatusOffline,
					"server": srv,
				},
			}); err != nil {
				slog.ErrorContext(ctx, "offline monitor: failed to publish server.status", "server_id", srv.ID, "error", err)
			}
		}
	}
}

func resolveIngestRateLimit() int {
	return resolvePositiveIntEnv("INGEST_RATE_LIMIT_PER_MIN", 6000)
}

func resolveRegisterRateLimit() int {
	return resolvePositiveIntEnv("REGISTER_RATE_LIMIT_PER_MIN", 1000)
}

func resolvePositiveIntEnv(key string, defaultLimit int) int {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return defaultLimit
}

func resolveAllowedOrigins(demoMode bool) []string {
	var origins []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		origins = append(origins, trimmed)
	}

	if demoMode {
		add("http://localhost:3000")
		add("http://127.0.0.1:3000")
	}
	if appURL := os.Getenv("NEXT_PUBLIC_APP_URL"); appURL != "" {
		add(appURL)
	}
	if extra := os.Getenv("CORS_ALLOWED_ORIGINS"); extra != "" {
		for _, item := range strings.Split(extra, ",") {
			add(item)
		}
	}
	return origins
}

func wsOriginPatterns(allowedOrigins []string) []string {
	patterns := make([]string, 0, len(allowedOrigins))
	for _, raw := range allowedOrigins {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if trimmed == "" {
			continue
		}
		if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" && u.Host != "" {
			patterns = append(patterns, u.Scheme+"://"+u.Host)
			continue
		}
		patterns = append(patterns, trimmed)
	}
	return patterns
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func corsMiddleware(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		allowed[strings.TrimRight(strings.TrimSpace(o), "/")] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", "Origin")
			origin := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/")
			if origin != "" {
				if _, ok := allowed[origin]; ok {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Set("Access-Control-Allow-Credentials", "true")
					w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
					w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Agent-ID, X-Agent-Secret")
				}
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
