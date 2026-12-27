package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/JiugeLi/soloapi/internal/account"
	"github.com/JiugeLi/soloapi/internal/analytics"
	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/capability"
	"github.com/JiugeLi/soloapi/internal/config"
	"github.com/JiugeLi/soloapi/internal/db"
	"github.com/JiugeLi/soloapi/internal/deploy"
	"github.com/JiugeLi/soloapi/internal/gateway"
	"github.com/JiugeLi/soloapi/internal/httpx"
	"github.com/JiugeLi/soloapi/internal/payment"
	"github.com/JiugeLi/soloapi/internal/redisx"
	"github.com/JiugeLi/soloapi/migrations"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("failed to connect database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool, migrations.FS); err != nil {
		slog.Error("failed to run migrations", "error", err)
		os.Exit(1)
	}

	authSvc := auth.NewService(pool)
	// Production resolves Workspaces from Host / custom_domain only, so an anonymous
	// caller cannot select another tenant with X-SoloAPI-Workspace-Slug.
	authSvc.SetDevWorkspaceHeaderEnabled(cfg.Env != "prod")
	if cfg.SMTPHost != "" {
		authSvc.SetMailer(auth.NewSMTPMailer(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass, cfg.SMTPFrom))
	}
	ledger := billing.NewLedger(pool)
	recoveryDone := make(chan struct{})
	go func() {
		defer close(recoveryDone)
		ledger.RunHoldRecovery(ctx)
	}()
	accountHandler := account.NewHandler(pool)
	runtimeHandler := account.NewRuntimeHandler(pool, authSvc, ledger)
	capStore := capability.NewStore(pool, cfg.MasterEncryptionKey)
	analyticsWriter := analytics.NewWriter(pool)
	rollupDone := make(chan struct{})
	go func() {
		defer close(rollupDone)
		analyticsWriter.RunRollupScheduler(ctx)
	}()
	gatewayHandler := gateway.NewHandler(pool, capStore, ledger, analyticsWriter, cfg.MasterEncryptionKey)
	gatewayHandler.SetModelRequestMaxBytes(cfg.ModelRequestMaxBytes)
	if cfg.RedisURL != "" {
		rc, err := redisx.NewClientLazy(cfg.RedisURL)
		if err != nil {
			slog.Warn("invalid REDIS_URL; continuing in single-instance memory mode", "error", err)
		} else {
			defer rc.Close()
			if pErr := rc.Ping(ctx); pErr != nil {
				slog.Warn("redis unreachable at startup; running with resilient PostgreSQL/memory fallback", "error", pErr)
			} else {
				slog.Info("redis optional acceleration enabled")
			}
			capStore.SetRedis(rc)
			gatewayHandler.SetRedis(rc)
		}
	}
	videoDone := make(chan struct{})
	go func() {
		defer close(videoDone)
		gatewayHandler.RunVideoReconciliation(ctx)
	}()
	paymentSvc := payment.NewService(pool, ledger, cfg.MasterEncryptionKey)
	paymentSvc.SetPublicOrigin(cfg.PublicOrigin)
	expiryDone := make(chan struct{})
	go func() {
		defer close(expiryDone)
		paymentSvc.RunOrderExpiry(ctx)
	}()
	deploySvc := deploy.NewService(pool, cfg.MasterEncryptionKey, cfg.PublicOrigin, nil)
	if n, err := deploySvc.RecoverStaleInflight(ctx); err != nil {
		slog.Warn("stale deployment recovery failed", "error", err)
	} else if n > 0 {
		slog.Info("recovered interrupted deployments and rollbacks", "count", n)
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware)
	r.Use(authSvc.WorkspaceMiddleware)

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := pool.Ping(r.Context()); err != nil {
			httpx.WriteError(w, http.StatusServiceUnavailable, "db_unavailable", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})

	authSvc.RegisterRoutes(r)
	ledger.RegisterRoutes(r, authSvc)
	accountHandler.RegisterRoutes(r, authSvc)
	runtimeHandler.RegisterRoutes(r)
	capStore.RegisterRoutes(r, authSvc)
	analyticsWriter.RegisterRoutes(r, authSvc)
	gatewayHandler.RegisterRoutes(r, authSvc)
	paymentSvc.RegisterRoutes(r, authSvc)
	deploySvc.RegisterRoutes(r, authSvc)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		slog.Info("soloapi server listening", "port", cfg.Port, "env", cfg.Env)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "error", err)
	}
	analyticsWriter.Close(shutdownCtx)
	<-rollupDone
	<-recoveryDone
	<-expiryDone
	<-videoDone
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, x-api-key, Content-Type, Content-Encoding, X-SoloAPI-Workspace-Slug, X-SoloAPI-Admin-Workspace, X-SoloAPI-Task-Id, X-SoloAPI-App-Id, X-SoloAPI-CSRF, Mcp-Session-Id, Idempotency-Key")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
