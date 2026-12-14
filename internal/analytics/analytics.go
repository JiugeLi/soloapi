package analytics

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// RequestLog represents one gateway request log entry persisted reliably.
type RequestLog struct {
	ID                    uuid.UUID       `json:"id"`
	RequestID             string          `json:"request_id"`
	WorkspaceID           uuid.UUID       `json:"workspace_id"`
	AppID                 uuid.UUID       `json:"app_id"`
	UserID                *uuid.UUID      `json:"user_id,omitempty"`
	APIKeyID              *uuid.UUID      `json:"api_key_id,omitempty"`
	TaskID                string          `json:"task_id"`
	CapabilityKind        string          `json:"capability_kind"`
	CapabilitySlug        string          `json:"capability_slug"`
	ProviderSlug          string          `json:"provider_slug"`
	Protocol              string          `json:"protocol"`
	StatusCode            int             `json:"status_code"`
	LatencyMS             int             `json:"latency_ms"`
	TTFBMS                int             `json:"ttfb_ms"`
	InputTokens           int             `json:"input_tokens"`
	OutputTokens          int             `json:"output_tokens"`
	CacheReadTokens       int             `json:"cache_read_tokens"`
	CacheWriteTokens      int             `json:"cache_write_tokens"`
	ChargeNanoUSD         int64           `json:"charge_nano_usd"`
	UndercollectedNanoUSD int64           `json:"undercollected_nano_usd"`
	CostNanoUSD           int64           `json:"cost_nano_usd"`
	ProfitNanoUSD         int64           `json:"profit_nano_usd"`
	UsageAnomaly          json.RawMessage `json:"usage_anomaly,omitempty"`
	ErrorMessage          string          `json:"error_message"`
	CreatedAt             time.Time       `json:"created_at"`
}

// WriterStats exposes durability counters for tests and diagnostics.
type WriterStats struct {
	Enqueued        int64 `json:"enqueued"`
	BatchFlushed    int64 `json:"batch_flushed"`
	OverflowWrites  int64 `json:"overflow_writes"`
	OutboxFallbacks int64 `json:"outbox_fallbacks"`
	OutboxReplayed  int64 `json:"outbox_replayed"`
}

// Writer asynchronously batches request_logs writes via pgx.CopyFrom and falls
// back to synchronous insert / durable outbox persistence if the channel is full.
type Writer struct {
	pool    *pgxpool.Pool
	ch      chan RequestLog
	flushCh chan chan struct{}
	done    chan struct{}

	closedMu   sync.RWMutex
	closed     bool
	closedOnce sync.Once

	enqueued        atomic.Int64
	batchFlushed    atomic.Int64
	overflowWrites  atomic.Int64
	outboxFallbacks atomic.Int64
	outboxReplayed  atomic.Int64
}

// NewWriter creates and starts an async batch Writer with a 4096-entry buffer.
func NewWriter(pool *pgxpool.Pool) *Writer {
	return NewWriterWithBuffer(pool, 4096)
}

// NewWriterWithBuffer creates a Writer with an explicit channel capacity.
func NewWriterWithBuffer(pool *pgxpool.Pool, bufferSize int) *Writer {
	if bufferSize <= 0 {
		bufferSize = 1
	}
	w := &Writer{
		pool:    pool,
		ch:      make(chan RequestLog, bufferSize),
		flushCh: make(chan chan struct{}, 16),
		done:    make(chan struct{}),
	}
	go w.loop()
	return w
}

// Stats returns a snapshot of durable writer counters.
func (w *Writer) Stats() WriterStats {
	return WriterStats{
		Enqueued:        w.enqueued.Load(),
		BatchFlushed:    w.batchFlushed.Load(),
		OverflowWrites:  w.overflowWrites.Load(),
		OutboxFallbacks: w.outboxFallbacks.Load(),
		OutboxReplayed:  w.outboxReplayed.Load(),
	}
}

// Enqueue pushes a log record onto the async queue, persisting synchronously or
// via request_log_outbox on queue saturation so billable records are never dropped.
func (w *Writer) Enqueue(entry RequestLog) {
	if entry.ID == uuid.Nil {
		entry.ID = uuid.New()
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	entry.ProfitNanoUSD = entry.ChargeNanoUSD - entry.CostNanoUSD
	w.enqueued.Add(1)

	w.closedMu.RLock()
	if w.closed {
		w.closedMu.RUnlock()
		w.persistOverflow(entry)
		return
	}
	select {
	case w.ch <- entry:
		w.closedMu.RUnlock()
	default:
		w.closedMu.RUnlock()
		w.persistOverflow(entry)
	}
}

// Flush blocks until all currently queued entries are flushed and outbox rows are drained.
func (w *Writer) Flush(ctx context.Context) error {
	w.closedMu.RLock()
	isClosed := w.closed
	w.closedMu.RUnlock()
	if isClosed {
		select {
		case <-w.done:
			_, _ = w.DrainOutbox(ctx)
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	ack := make(chan struct{})
	select {
	case w.flushCh <- ack:
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}

	select {
	case <-ack:
		_, _ = w.DrainOutbox(ctx)
		return nil
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close flushes all pending log entries and waits for the background loop to finish.
func (w *Writer) Close(ctx context.Context) {
	w.closedOnce.Do(func() {
		w.closedMu.Lock()
		w.closed = true
		close(w.ch)
		w.closedMu.Unlock()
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

	drainQueued := func() {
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
			default:
				flush()
				return
			}
		}
	}

	tickCount := 0
	for {
		select {
		case item, ok := <-w.ch:
			if !ok {
				flush()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = w.DrainOutbox(ctx)
				cancel()
				return
			}
			batch = append(batch, item)
			if len(batch) >= 200 {
				flush()
			}
		case ack := <-w.flushCh:
			drainQueued()
			close(ack)
		case <-ticker.C:
			flush()
			tickCount++
			if tickCount%10 == 0 {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_, _ = w.DrainOutbox(ctx)
				cancel()
			}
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
			r.TaskID, r.CapabilityKind, r.CapabilitySlug, r.ProviderSlug, r.Protocol,
			r.StatusCode, r.LatencyMS, r.TTFBMS, r.InputTokens, r.OutputTokens,
			r.CacheReadTokens, r.CacheWriteTokens,
			r.ChargeNanoUSD, r.UndercollectedNanoUSD, r.CostNanoUSD, r.ProfitNanoUSD, anomalyArg, r.ErrorMessage, r.CreatedAt,
		})
	}
	_, err := w.pool.CopyFrom(
		ctx,
		pgx.Identifier{"request_logs"},
		[]string{
			"id", "request_id", "workspace_id", "app_id", "user_id", "api_key_id",
			"task_id", "capability_kind", "capability_slug", "provider_slug", "protocol",
			"status_code", "latency_ms", "ttfb_ms", "input_tokens", "output_tokens",
			"cache_read_tokens", "cache_write_tokens",
			"charge_nano_usd", "undercollected_nano_usd", "cost_nano_usd", "profit_nano_usd", "usage_anomaly", "error_message", "created_at",
		},
		pgx.CopyFromRows(rows),
	)
	if err == nil {
		w.batchFlushed.Add(int64(len(batch)))
		return
	}
	slog.Warn("copy request_logs batch failed, falling back to row-level outbox persistence", "count", len(batch), "error", err)
	for _, r := range batch {
		w.persistSingleOrOutbox(ctx, r)
	}
}

func (w *Writer) persistOverflow(entry RequestLog) {
	w.overflowWrites.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	w.persistSingleOrOutbox(ctx, entry)
}

func (w *Writer) insertSingle(ctx context.Context, r RequestLog) error {
	var anomalyArg any
	if len(r.UsageAnomaly) > 0 {
		anomalyArg = []byte(r.UsageAnomaly)
	}
	_, err := w.pool.Exec(ctx, `
		INSERT INTO request_logs (
			id, request_id, workspace_id, app_id, user_id, api_key_id,
			task_id, capability_kind, capability_slug, provider_slug, protocol,
			status_code, latency_ms, ttfb_ms, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens,
			charge_nano_usd, undercollected_nano_usd, cost_nano_usd, profit_nano_usd,
			usage_anomaly, error_message, created_at
		) VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10, $11,
			$12, $13, $14, $15, $16,
			$17, $18,
			$19, $20, $21, $22,
			$23, $24, $25
		)
		ON CONFLICT (request_id) DO NOTHING
	`,
		r.ID, r.RequestID, r.WorkspaceID, r.AppID, r.UserID, r.APIKeyID,
		r.TaskID, r.CapabilityKind, r.CapabilitySlug, r.ProviderSlug, r.Protocol,
		r.StatusCode, r.LatencyMS, r.TTFBMS, r.InputTokens, r.OutputTokens,
		r.CacheReadTokens, r.CacheWriteTokens,
		r.ChargeNanoUSD, r.UndercollectedNanoUSD, r.CostNanoUSD, r.ProfitNanoUSD,
		anomalyArg, r.ErrorMessage, r.CreatedAt,
	)
	return err
}

func (w *Writer) persistSingleOrOutbox(ctx context.Context, entry RequestLog) {
	if err := w.insertSingle(ctx, entry); err == nil {
		w.batchFlushed.Add(1)
		return
	} else {
		payload, mErr := json.Marshal(entry)
		if mErr != nil {
			slog.Error("marshal request_log outbox payload failed", "request_id", entry.RequestID, "error", mErr)
			return
		}
		_, outErr := w.pool.Exec(ctx, `
			INSERT INTO request_log_outbox (id, request_id, payload, attempts, last_error, next_retry_at)
			VALUES ($1, $2, $3, 1, $4, NOW() + INTERVAL '5 seconds')
			ON CONFLICT (request_id) DO NOTHING
		`, uuid.New(), entry.RequestID, payload, err.Error())
		if outErr != nil {
			slog.Error("persist request_log outbox failed", "request_id", entry.RequestID, "error", outErr, "insert_err", err)
			return
		}
		w.outboxFallbacks.Add(1)
	}
}

// DrainOutbox replays due entries from request_log_outbox into request_logs idempotently.
func (w *Writer) DrainOutbox(ctx context.Context) (int, error) {
	type outboxRow struct {
		ID       uuid.UUID
		Payload  []byte
		Attempts int
	}
	rows, err := w.pool.Query(ctx, `
		SELECT id, payload, attempts
		FROM request_log_outbox
		WHERE next_retry_at <= NOW()
		ORDER BY created_at ASC
		LIMIT 200
	`)
	if err != nil {
		return 0, err
	}
	var items []outboxRow
	for rows.Next() {
		var row outboxRow
		if err := rows.Scan(&row.ID, &row.Payload, &row.Attempts); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	replayed := 0
	for _, item := range items {
		var entry RequestLog
		if err := json.Unmarshal(item.Payload, &entry); err != nil {
			_, _ = w.pool.Exec(ctx, `DELETE FROM request_log_outbox WHERE id = $1`, item.ID)
			continue
		}
		if entry.ID == uuid.Nil {
			entry.ID = uuid.New()
		}
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = time.Now().UTC()
		}
		entry.ProfitNanoUSD = entry.ChargeNanoUSD - entry.CostNanoUSD
		if err := w.insertSingle(ctx, entry); err != nil {
			delaySecs := 1 << min(item.Attempts+1, 8)
			if delaySecs > 300 {
				delaySecs = 300
			}
			_, _ = w.pool.Exec(ctx, `
				UPDATE request_log_outbox
				SET attempts = attempts + 1,
				    last_error = $2,
				    next_retry_at = NOW() + make_interval(secs => $3)
				WHERE id = $1
			`, item.ID, err.Error(), delaySecs)
			continue
		}
		if _, err := w.pool.Exec(ctx, `DELETE FROM request_log_outbox WHERE id = $1`, item.ID); err == nil {
			replayed++
			w.outboxReplayed.Add(1)
		}
	}
	return replayed, nil
}

// RegisterRoutes mounts request-logs and hourly rollup query endpoints.
func (w *Writer) RegisterRoutes(r chi.Router, authSvc *auth.Service) {
	r.Group(func(pr chi.Router) {
		pr.Use(authSvc.RequireAuth)
		pr.Get("/api/v1/request-logs", w.handleListRequestLogs(authSvc))
		pr.Get("/api/v1/analytics/rollups", w.handleListRollups(authSvc))
		pr.Post("/api/v1/analytics/rollups/rebuild", w.handleRebuildRollups(authSvc))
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
				task_id, capability_kind, capability_slug, provider_slug, protocol,
				status_code, latency_ms, ttfb_ms, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens,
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
				&l.TaskID, &l.CapabilityKind, &l.CapabilitySlug, &l.ProviderSlug, &l.Protocol,
				&l.StatusCode, &l.LatencyMS, &l.TTFBMS, &l.InputTokens, &l.OutputTokens,
				&l.CacheReadTokens, &l.CacheWriteTokens,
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
