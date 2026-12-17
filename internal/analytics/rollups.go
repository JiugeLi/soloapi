package analytics

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

// HourlyRollup represents one pre-aggregated hour bucket in usage_hourly_rollups.
type HourlyRollup struct {
	BucketHour            time.Time `json:"bucket_hour"`
	WorkspaceID           uuid.UUID `json:"workspace_id"`
	AppID                 uuid.UUID `json:"app_id"`
	CapabilityKind        string    `json:"capability_kind"`
	RequestCount          int64     `json:"request_count"`
	ErrorCount            int64     `json:"error_count"`
	ChargeNanoUSD         int64     `json:"charge_nano_usd"`
	UndercollectedNanoUSD int64     `json:"undercollected_nano_usd"`
	CostNanoUSD           int64     `json:"cost_nano_usd"`
	UnknownCostRequests   int64     `json:"unknown_cost_requests"`
	ProfitNanoUSD         int64     `json:"profit_nano_usd"`
	InputTokens           int64     `json:"input_tokens"`
	OutputTokens          int64     `json:"output_tokens"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// RollupRebuildResult summarizes an idempotent rollup rebuild and ledger reconciliation.
type RollupRebuildResult struct {
	BucketsUpdated          int64 `json:"buckets_updated"`
	TotalRequests           int64 `json:"total_requests"`
	ErrorCount              int64 `json:"error_count"`
	TotalChargeNanoUSD      int64 `json:"total_charge_nano_usd"`
	TotalUndercollectedNano int64 `json:"total_undercollected_nano_usd"`
	TotalCostNanoUSD        int64 `json:"total_cost_nano_usd"`
	UnknownCostRequests     int64 `json:"unknown_cost_requests"`
	TotalProfitNanoUSD      int64 `json:"total_profit_nano_usd"`
	LedgerSettledNanoUSD    int64 `json:"ledger_settled_nano_usd"`
	ReconciledDiffNanoUSD   int64 `json:"reconciled_diff_nano_usd"`
}

// RunRollupScheduler periodically rebuilds recent hourly rollups and drains the outbox.
func (w *Writer) RunRollupScheduler(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if _, err := w.DrainOutbox(runCtx); err != nil {
				slog.Warn("periodic outbox drain failed", "error", err)
			}
			if _, err := w.PurgeExpiredSessionCaptures(runCtx); err != nil {
				slog.Warn("periodic expired session capture cleanup failed", "error", err)
			}
			if _, err := w.RebuildHourlyRollups(runCtx, nil, nil, nil); err != nil {
				slog.Warn("periodic hourly rollup rebuild failed", "error", err)
			}
			cancel()
		}
	}
}

// RebuildHourlyRollups idempotently recomputes usage_hourly_rollups from request_logs
// within optional workspace and hour-aligned [from, to] bounds and reconciles against settled ledger totals.
func (w *Writer) RebuildHourlyRollups(ctx context.Context, workspaceID *uuid.UUID, from, to *time.Time) (RollupRebuildResult, error) {
	var fromHour, toHour *time.Time
	if from != nil {
		h := from.UTC().Truncate(time.Hour)
		fromHour = &h
	}
	if to != nil {
		h := to.UTC().Truncate(time.Hour).Add(time.Hour)
		toHour = &h
	}

	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return RollupRebuildResult{}, err
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if _, err := tx.Exec(ctx, `
		DELETE FROM usage_hourly_rollups
		WHERE ($1::uuid IS NULL OR workspace_id = $1)
		  AND ($2::timestamptz IS NULL OR bucket_hour >= $2)
		  AND ($3::timestamptz IS NULL OR bucket_hour < $3)
	`, workspaceID, fromHour, toHour); err != nil {
		return RollupRebuildResult{}, err
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO usage_hourly_rollups (
			bucket_hour, workspace_id, app_id, capability_kind,
			request_count, error_count, charge_nano_usd, cost_nano_usd, unknown_cost_requests, profit_nano_usd,
			undercollected_nano_usd, input_tokens, output_tokens, updated_at
		)
		SELECT
			date_trunc('hour', created_at) AS bucket_hour,
			workspace_id,
			app_id,
			capability_kind,
			COUNT(*),
			COUNT(*) FILTER (WHERE status_code >= 400),
			COALESCE(SUM(charge_nano_usd), 0),
			COALESCE(SUM(cost_nano_usd), 0),
			COUNT(*) FILTER (WHERE NOT cost_known),
			COALESCE(SUM(profit_nano_usd), 0),
			COALESCE(SUM(undercollected_nano_usd), 0),
			COALESCE(SUM(input_tokens), 0),
			COALESCE(SUM(output_tokens), 0),
			NOW()
		FROM request_logs
		WHERE ($1::uuid IS NULL OR workspace_id = $1)
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		  AND ($3::timestamptz IS NULL OR created_at < $3)
		GROUP BY 1, 2, 3, 4
	`, workspaceID, fromHour, toHour)
	if err != nil {
		return RollupRebuildResult{}, err
	}

	var res RollupRebuildResult
	res.BucketsUpdated = tag.RowsAffected()

	if err := tx.QueryRow(ctx, `
		SELECT
			COALESCE(SUM(request_count), 0),
			COALESCE(SUM(error_count), 0),
			COALESCE(SUM(charge_nano_usd), 0),
			COALESCE(SUM(undercollected_nano_usd), 0),
			COALESCE(SUM(cost_nano_usd), 0),
			COALESCE(SUM(unknown_cost_requests), 0),
			COALESCE(SUM(profit_nano_usd), 0)
		FROM usage_hourly_rollups
		WHERE ($1::uuid IS NULL OR workspace_id = $1)
		  AND ($2::timestamptz IS NULL OR bucket_hour >= $2)
		  AND ($3::timestamptz IS NULL OR bucket_hour < $3)
	`, workspaceID, fromHour, toHour).Scan(
		&res.TotalRequests,
		&res.ErrorCount,
		&res.TotalChargeNanoUSD,
		&res.TotalUndercollectedNano,
		&res.TotalCostNanoUSD,
		&res.UnknownCostRequests,
		&res.TotalProfitNanoUSD,
	); err != nil {
		return RollupRebuildResult{}, err
	}

	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(-amount_nano_usd), 0)
		FROM ledger_entries
		WHERE entry_type = 'settle'
		  AND ($1::uuid IS NULL OR workspace_id = $1)
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		  AND ($3::timestamptz IS NULL OR created_at < $3)
	`, workspaceID, fromHour, toHour).Scan(&res.LedgerSettledNanoUSD); err != nil {
		return RollupRebuildResult{}, err
	}
	res.ReconciledDiffNanoUSD = res.TotalChargeNanoUSD - res.LedgerSettledNanoUSD

	if err := tx.Commit(ctx); err != nil {
		return RollupRebuildResult{}, err
	}
	return res, nil
}

// ListHourlyRollups returns aggregated hourly rollup buckets filtered by workspace scope and optional filters.
func (w *Writer) ListHourlyRollups(ctx context.Context, workspaceIDs []uuid.UUID, appID *uuid.UUID, from, to *time.Time, limit int) ([]HourlyRollup, error) {
	if limit <= 0 || limit > 500 {
		limit = 168
	}
	var allowedArg any
	if workspaceIDs != nil {
		allowedArg = workspaceIDs
	}

	rows, err := w.pool.Query(ctx, `
		SELECT bucket_hour, workspace_id, app_id, capability_kind,
			request_count, error_count, charge_nano_usd, undercollected_nano_usd,
			cost_nano_usd, unknown_cost_requests, profit_nano_usd, input_tokens, output_tokens, updated_at
		FROM usage_hourly_rollups
		WHERE ($1::uuid[] IS NULL OR workspace_id = ANY($1))
		  AND ($2::uuid IS NULL OR app_id = $2)
		  AND ($3::timestamptz IS NULL OR bucket_hour >= $3)
		  AND ($4::timestamptz IS NULL OR bucket_hour <= $4)
		ORDER BY bucket_hour DESC, workspace_id, capability_kind
		LIMIT $5
	`, allowedArg, appID, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []HourlyRollup{}
	for rows.Next() {
		var r HourlyRollup
		if err := rows.Scan(
			&r.BucketHour, &r.WorkspaceID, &r.AppID, &r.CapabilityKind,
			&r.RequestCount, &r.ErrorCount, &r.ChargeNanoUSD, &r.UndercollectedNanoUSD,
			&r.CostNanoUSD, &r.UnknownCostRequests, &r.ProfitNanoUSD, &r.InputTokens, &r.OutputTokens, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (w *Writer) handleListRollups(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		allowedIDs, ok := resolveAnalyticsScope(rw, r, authSvc)
		if !ok {
			return
		}
		var appID *uuid.UUID
		if q := strings.TrimSpace(r.URL.Query().Get("app_id")); q != "" {
			parsed, err := uuid.Parse(q)
			if err != nil {
				httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid app_id")
				return
			}
			appID = &parsed
		}
		from, err := parseOptionalRFC3339(r.URL.Query().Get("from"))
		if err != nil {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid from timestamp")
			return
		}
		to, err := parseOptionalRFC3339(r.URL.Query().Get("to"))
		if err != nil {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid to timestamp")
			return
		}
		rollups, err := w.ListHourlyRollups(r.Context(), allowedIDs, appID, from, to, 168)
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		httpx.WriteJSON(rw, http.StatusOK, map[string]any{"rollups": rollups})
	}
}

func (w *Writer) handleRebuildRollups(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		var body struct {
			WorkspaceID string `json:"workspace_id"`
			From        string `json:"from"`
			To          string `json:"to"`
		}
		if r.ContentLength > 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				httpx.WriteError(rw, http.StatusBadRequest, "bad_request", err.Error())
				return
			}
		}
		wsParam := strings.TrimSpace(body.WorkspaceID)
		if wsParam == "" {
			wsParam = strings.TrimSpace(r.URL.Query().Get("workspace_id"))
		}

		var allowedSet []uuid.UUID
		if wsParam != "" {
			id, err := uuid.Parse(wsParam)
			if err != nil {
				httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid workspace_id")
				return
			}
			ok, err := authSvc.CanAccessWorkspace(r.Context(), p, id, "analytics:read")
			if err != nil {
				httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			if !ok {
				httpx.WriteError(rw, http.StatusForbidden, "forbidden", "missing required permission: analytics:read")
				return
			}
			allowedSet = []uuid.UUID{id}
		} else {
			allowed, isOwner, err := authSvc.AllowedWorkspaces(r.Context(), p, "analytics:read")
			if err != nil {
				httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			if !isOwner {
				if len(allowed) == 0 {
					httpx.WriteError(rw, http.StatusForbidden, "forbidden", "missing required permission: analytics:read")
					return
				}
				allowedSet = allowed
			}
		}

		fromStr := strings.TrimSpace(body.From)
		if fromStr == "" {
			fromStr = strings.TrimSpace(r.URL.Query().Get("from"))
		}
		toStr := strings.TrimSpace(body.To)
		if toStr == "" {
			toStr = strings.TrimSpace(r.URL.Query().Get("to"))
		}
		from, err := parseOptionalRFC3339(fromStr)
		if err != nil {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid from timestamp")
			return
		}
		to, err := parseOptionalRFC3339(toStr)
		if err != nil {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid to timestamp")
			return
		}

		if _, err := w.DrainOutbox(r.Context()); err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		var combined RollupRebuildResult
		if allowedSet == nil {
			res, err := w.RebuildHourlyRollups(r.Context(), nil, from, to)
			if err != nil {
				httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			combined = res
		} else {
			for _, id := range allowedSet {
				wsID := id
				res, err := w.RebuildHourlyRollups(r.Context(), &wsID, from, to)
				if err != nil {
					httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
					return
				}
				combined.BucketsUpdated += res.BucketsUpdated
				combined.TotalRequests += res.TotalRequests
				combined.ErrorCount += res.ErrorCount
				combined.TotalChargeNanoUSD += res.TotalChargeNanoUSD
				combined.TotalUndercollectedNano += res.TotalUndercollectedNano
				combined.TotalCostNanoUSD += res.TotalCostNanoUSD
				combined.UnknownCostRequests += res.UnknownCostRequests
				combined.TotalProfitNanoUSD += res.TotalProfitNanoUSD
				combined.LedgerSettledNanoUSD += res.LedgerSettledNanoUSD
			}
			combined.ReconciledDiffNanoUSD = combined.TotalChargeNanoUSD - combined.LedgerSettledNanoUSD
		}
		httpx.WriteJSON(rw, http.StatusOK, combined)
	}
}

func resolveAnalyticsScope(rw http.ResponseWriter, r *http.Request, authSvc *auth.Service) ([]uuid.UUID, bool) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wsParam := strings.TrimSpace(r.URL.Query().Get("workspace_id"))
	if wsParam != "" {
		id, err := uuid.Parse(wsParam)
		if err != nil {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "invalid workspace_id")
			return nil, false
		}
		ok, err := authSvc.CanAccessWorkspace(r.Context(), p, id, "analytics:read")
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return nil, false
		}
		if !ok {
			httpx.WriteError(rw, http.StatusForbidden, "forbidden", "missing required permission: analytics:read")
			return nil, false
		}
		return []uuid.UUID{id}, true
	}

	allowed, isOwner, err := authSvc.AllowedWorkspaces(r.Context(), p, "analytics:read")
	if err != nil {
		httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
		return nil, false
	}
	if !isOwner && len(allowed) == 0 {
		httpx.WriteError(rw, http.StatusForbidden, "forbidden", "missing required permission: analytics:read")
		return nil, false
	}
	if isOwner {
		return nil, true
	}
	return allowed, true
}

func parseOptionalRFC3339(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, err
	}
	u := t.UTC()
	return &u, nil
}
