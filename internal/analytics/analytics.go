package analytics

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RequestLog represents one gateway request log entry persisted asynchronously.
type RequestLog struct {
	ID             uuid.UUID  `json:"id"`
	RequestID      string     `json:"request_id"`
	WorkspaceID    uuid.UUID  `json:"workspace_id"`
	AppID          uuid.UUID  `json:"app_id"`
	UserID         *uuid.UUID `json:"user_id,omitempty"`
	APIKeyID       *uuid.UUID `json:"api_key_id,omitempty"`
	TaskID         string     `json:"task_id"`
	CapabilityKind string     `json:"capability_kind"`
	CapabilitySlug string     `json:"capability_slug"`
	ProviderSlug   string     `json:"provider_slug"`
	StatusCode     int        `json:"status_code"`
	LatencyMS      int        `json:"latency_ms"`
	TTFBMS         int        `json:"ttfb_ms"`
	InputTokens           int        `json:"input_tokens"`
	OutputTokens          int        `json:"output_tokens"`
	ChargeNanoUSD         int64      `json:"charge_nano_usd"`
	UndercollectedNanoUSD int64      `json:"undercollected_nano_usd"`
	CostNanoUSD           int64           `json:"cost_nano_usd"`
	ProfitNanoUSD         int64           `json:"profit_nano_usd"`
	UsageAnomaly          json.RawMessage `json:"usage_anomaly,omitempty"`
	ErrorMessage          string          `json:"error_message"`
	CreatedAt             time.Time       `json:"created_at"`
}

// Writer asynchronously batches request_logs writes via pgx.CopyFrom so hot paths never block on log I/O.
type Writer struct {
	pool   *pgxpool.Pool
	ch     chan RequestLog
	done   chan struct{}
	closed sync.Once
}

// NewWriter creates and starts an async batch Writer.
func NewWriter(pool *pgxpool.Pool) *Writer {
	w := &Writer{
		pool: pool,
		ch:   make(chan RequestLog, 4096),
		done: make(chan struct{}),
	}
	go w.loop()
	return w
}

// Enqueue pushes a log record without blocking the request path.
func (w *Writer) Enqueue(entry RequestLog) {
	if entry.ID == uuid.Nil {
		entry.ID = uuid.New()
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	entry.ProfitNanoUSD = entry.ChargeNanoUSD - entry.CostNanoUSD

	select {
	case w.ch <- entry:
	default:
		slog.Warn("request_logs channel full, dropping log", "request_id", entry.RequestID)
	}
}

// Close flushes all pending log entries and waits for the background loop to finish.
func (w *Writer) Close(ctx context.Context) {
	w.closed.Do(func() {
		close(w.ch)
	})
	select {
	case <-w.done:
	case <-ctx.Done():
	}
}

func (w *Writer) loop() {
	defer close(w.done)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	batch := make([]RequestLog, 0, 200)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		w.flushBatch(ctx, batch)
		cancel()
		batch = batch[:0]
	}

	for {
		select {
		case item, ok := <-w.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, item)
			if len(batch) >= 200 {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (w *Writer) flushBatch(ctx context.Context, batch []RequestLog) {
	rows := make([][]any, 0, len(batch))
	for _, r := range batch {
		var anomalyArg any
		if len(r.UsageAnomaly) > 0 {
			anomalyArg = []byte(r.UsageAnomaly)
		}
		rows = append(rows, []any{
			r.ID, r.RequestID, r.WorkspaceID, r.AppID, r.UserID, r.APIKeyID,
			r.TaskID, r.CapabilityKind, r.CapabilitySlug, r.ProviderSlug,
			r.StatusCode, r.LatencyMS, r.TTFBMS, r.InputTokens, r.OutputTokens,
			r.ChargeNanoUSD, r.UndercollectedNanoUSD, r.CostNanoUSD, r.ProfitNanoUSD, anomalyArg, r.ErrorMessage, r.CreatedAt,
		})
	}
	_, err := w.pool.CopyFrom(
		ctx,
		pgx.Identifier{"request_logs"},
		[]string{
			"id", "request_id", "workspace_id", "app_id", "user_id", "api_key_id",
			"task_id", "capability_kind", "capability_slug", "provider_slug",
			"status_code", "latency_ms", "ttfb_ms", "input_tokens", "output_tokens",
			"charge_nano_usd", "undercollected_nano_usd", "cost_nano_usd", "profit_nano_usd", "usage_anomaly", "error_message", "created_at",
		},
		pgx.CopyFromRows(rows),
	)
	if err != nil {
		slog.Error("flush request_logs batch failed", "count", len(batch), "error", err)
	}
}

// RegisterRoutes mounts request-logs query endpoints.
func (w *Writer) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)
		pr.Get("/api/v1/request-logs", w.handleListRequestLogs(authSvc))
	})
}

func (w *Writer) handleListRequestLogs(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 200 {
			limit = 50
		}

		wsParam := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
		targetWS, err := auth.ResolveTargetWorkspace(r, p, wsParam)
		if err != nil {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return
		}

		canReadWS, err := authSvc.CanAccessWorkspace(r.Context(), p, targetWS, "analytics:read")
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if wsParam != "" && !canReadWS {
			httpx.WriteError(rw, http.StatusForbidden, "forbidden", "missing required workspace permission: analytics:read")
			return
		}

		var (
			appID  *uuid.UUID
			userID *uuid.UUID
		)
		if canReadWS {
			if q := strings.TrimSpace(r.URL.Query().Get("app_id")); q != "" {
				parsed, err := uuid.Parse(q)
				if err != nil {
					httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid app_id")
					return
				}
				appID = &parsed
			}
		} else {
			if targetWS != p.WorkspaceID {
				httpx.WriteError(rw, http.StatusForbidden, "forbidden", "cannot read logs of another workspace")
				return
			}
			appID = &p.AppID
			userID = &p.UserID
		}

		rows, err := w.pool.Query(r.Context(), `
			SELECT id, request_id, workspace_id, app_id, user_id, api_key_id,
				task_id, capability_kind, capability_slug, provider_slug,
				status_code, latency_ms, ttfb_ms, input_tokens, output_tokens,
				charge_nano_usd, undercollected_nano_usd, cost_nano_usd, profit_nano_usd, usage_anomaly, error_message, created_at
			FROM request_logs
			WHERE workspace_id = $1
			  AND ($2::uuid IS NULL OR app_id = $2)
			  AND ($3::uuid IS NULL OR user_id = $3)
			ORDER BY created_at DESC
			LIMIT $4
		`, targetWS, appID, userID, limit)
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		logs := []RequestLog{}
		for rows.Next() {
			var l RequestLog
			if err := rows.Scan(
				&l.ID, &l.RequestID, &l.WorkspaceID, &l.AppID, &l.UserID, &l.APIKeyID,
				&l.TaskID, &l.CapabilityKind, &l.CapabilitySlug, &l.ProviderSlug,
				&l.StatusCode, &l.LatencyMS, &l.TTFBMS, &l.InputTokens, &l.OutputTokens,
				&l.ChargeNanoUSD, &l.UndercollectedNanoUSD, &l.CostNanoUSD, &l.ProfitNanoUSD, &l.UsageAnomaly, &l.ErrorMessage, &l.CreatedAt,
			); err != nil {
				httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			logs = append(logs, l)
		}
		httpx.WriteJSON(rw, http.StatusOK, map[string]any{"logs": logs})
	}
}
