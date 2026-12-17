package analytics

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/auth"
	"github.com/JiugeLi/soloapi/internal/httpx"
)

const maxExportRows = 5000

type logQueryFilter struct {
	WorkspaceID  uuid.UUID
	AppID        *uuid.UUID
	UserID       *uuid.UUID
	RequestID    string
	TaskID       string
	ProviderSlug string
	ModelSlug    string
	Kind         string
	StatusMode   string // "success", "error", "code", or ""
	StatusCode   int
	SearchQuery  string
	From         *time.Time
	To           *time.Time
	CursorTime   *time.Time
	CursorID     *uuid.UUID
	Limit        int
	Offset       int
	CanReadWS    bool
}

type logSummary struct {
	Total               int64 `json:"total"`
	SuccessCount        int64 `json:"success_count"`
	ErrorCount          int64 `json:"error_count"`
	TotalChargeNanoUSD  int64 `json:"total_charge_nano_usd"`
	TotalCostNanoUSD    int64 `json:"total_cost_nano_usd"`
	UnknownCostRequests int64 `json:"unknown_cost_requests"`
	CostComplete        bool  `json:"cost_complete"`
	TotalProfitNanoUSD  int64 `json:"total_profit_nano_usd"`
	AvgLatencyMS        int   `json:"avg_latency_ms"`
}

func (w *Writer) parseLogFilter(r *http.Request, authSvc *auth.Service, defaultLimit, maxLimit int) (logQueryFilter, int, string, string) {
	p, _ := auth.PrincipalFromContext(r.Context())
	q := r.URL.Query()

	wsParam := strings.TrimSpace(q.Get("workspace_id"))
	targetWS, err := auth.ResolveTargetWorkspace(r, p, wsParam)
	if err != nil {
		return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid workspace_id"
	}

	canReadWS, err := authSvc.CanAccessWorkspace(r.Context(), p, targetWS, "analytics:read")
	if err != nil {
		return logQueryFilter{}, http.StatusInternalServerError, "internal_error", err.Error()
	}
	if wsParam != "" && !canReadWS {
		return logQueryFilter{}, http.StatusForbidden, "forbidden", "missing required workspace permission: analytics:read"
	}

	f := logQueryFilter{
		WorkspaceID: targetWS,
		CanReadWS:   canReadWS,
	}
	if canReadWS {
		if rawApp := strings.TrimSpace(q.Get("app_id")); rawApp != "" {
			parsed, err := uuid.Parse(rawApp)
			if err != nil {
				return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid app_id"
			}
			f.AppID = &parsed
		}
		if rawUser := strings.TrimSpace(q.Get("user_id")); rawUser != "" {
			parsed, err := uuid.Parse(rawUser)
			if err != nil {
				return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid user_id"
			}
			f.UserID = &parsed
		}
	} else {
		if targetWS != p.WorkspaceID {
			return logQueryFilter{}, http.StatusForbidden, "forbidden", "cannot read logs of another workspace"
		}
		f.AppID = &p.AppID
		f.UserID = &p.UserID
	}

	f.RequestID = strings.TrimSpace(q.Get("request_id"))
	f.TaskID = strings.TrimSpace(q.Get("task_id"))
	f.ProviderSlug = strings.TrimSpace(firstNonEmpty(q.Get("provider"), q.Get("provider_slug")))
	f.ModelSlug = strings.TrimSpace(firstNonEmpty(q.Get("model"), q.Get("capability_slug")))
	f.Kind = strings.ToLower(strings.TrimSpace(firstNonEmpty(q.Get("kind"), q.Get("capability_kind"))))
	if f.Kind == "all" {
		f.Kind = ""
	}
	f.SearchQuery = strings.TrimSpace(q.Get("q"))

	statusRaw := strings.ToLower(strings.TrimSpace(q.Get("status")))
	switch statusRaw {
	case "", "all":
	case "success":
		f.StatusMode = "success"
	case "error":
		f.StatusMode = "error"
	default:
		code, err := strconv.Atoi(statusRaw)
		if err != nil || code < 100 || code > 599 {
			return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid status filter"
		}
		f.StatusMode = "code"
		f.StatusCode = code
	}

	if f.From, err = parseOptionalRFC3339(q.Get("from")); err != nil {
		return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid from timestamp"
	}
	if f.To, err = parseOptionalRFC3339(q.Get("to")); err != nil {
		return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid to timestamp"
	}

	if cur := strings.TrimSpace(q.Get("cursor")); cur != "" {
		parts := strings.SplitN(cur, "|", 2)
		if len(parts) != 2 {
			return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid cursor"
		}
		micro, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid cursor timestamp"
		}
		cid, err := uuid.Parse(parts[1])
		if err != nil {
			return logQueryFilter{}, http.StatusBadRequest, "bad_request", "invalid cursor id"
		}
		t := time.UnixMicro(micro).UTC()
		f.CursorTime = &t
		f.CursorID = &cid
	}

	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	f.Limit = limit

	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	f.Offset = offset
	return f, 0, "", ""
}

func (f logQueryFilter) whereSQL(includeCursor bool) (string, []any) {
	clauses := []string{"workspace_id = $1"}
	args := []any{f.WorkspaceID}
	add := func(expr string, val any) {
		args = append(args, val)
		clauses = append(clauses, fmt.Sprintf(expr, len(args)))
	}

	if f.AppID != nil {
		add("app_id = $%d", *f.AppID)
	}
	if f.UserID != nil {
		add("user_id = $%d", *f.UserID)
	}
	if f.RequestID != "" {
		add("request_id = $%d", f.RequestID)
	}
	if f.TaskID != "" {
		add("task_id = $%d", f.TaskID)
	}
	if f.ProviderSlug != "" {
		add("LOWER(provider_slug) = LOWER($%d)", f.ProviderSlug)
	}
	if f.ModelSlug != "" {
		add("LOWER(capability_slug) = LOWER($%d)", f.ModelSlug)
	}
	if f.Kind != "" {
		add("capability_kind = $%d", f.Kind)
	}
	switch f.StatusMode {
	case "success":
		clauses = append(clauses, "status_code >= 200 AND status_code < 400")
	case "error":
		clauses = append(clauses, "status_code >= 400")
	case "code":
		add("status_code = $%d", f.StatusCode)
	}
	if f.From != nil {
		add("created_at >= $%d", *f.From)
	}
	if f.To != nil {
		add("created_at <= $%d", *f.To)
	}
	if f.SearchQuery != "" {
		args = append(args, "%"+f.SearchQuery+"%")
		n := len(args)
		clauses = append(clauses, fmt.Sprintf(
			"(request_id ILIKE $%d OR task_id ILIKE $%d OR capability_slug ILIKE $%d OR provider_slug ILIKE $%d OR error_message ILIKE $%d)",
			n, n, n, n, n,
		))
	}
	if includeCursor && f.CursorTime != nil && f.CursorID != nil {
		args = append(args, *f.CursorTime, *f.CursorID)
		clauses = append(clauses, fmt.Sprintf("(created_at, id) < ($%d, $%d)", len(args)-1, len(args)))
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func scanRequestLogRow(row pgx.Row) (RequestLog, error) {
	var l RequestLog
	err := row.Scan(
		&l.ID, &l.RequestID, &l.WorkspaceID, &l.AppID, &l.UserID, &l.APIKeyID,
		&l.TaskID, &l.CapabilityKind, &l.CapabilitySlug, &l.ProviderSlug, &l.Protocol,
		&l.StatusCode, &l.LatencyMS, &l.TTFBMS, &l.InputTokens, &l.OutputTokens,
		&l.CacheReadTokens, &l.CacheWriteTokens,
		&l.ChargeNanoUSD, &l.UndercollectedNanoUSD, &l.CostNanoUSD, &l.CostKnown, &l.ProfitNanoUSD, &l.UsageAnomaly, &l.ErrorMessage, &l.CreatedAt,
	)
	return l, err
}

func (w *Writer) handleListRequestLogs(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		f, status, code, msg := w.parseLogFilter(r, authSvc, 50, 200)
		if status != 0 {
			httpx.WriteError(rw, status, code, msg)
			return
		}

		baseWhere, baseArgs := f.whereSQL(false)
		var sum logSummary
		if err := w.pool.QueryRow(r.Context(), `
			SELECT
				COUNT(*),
				COUNT(*) FILTER (WHERE status_code >= 200 AND status_code < 400),
				COUNT(*) FILTER (WHERE status_code >= 400),
				COALESCE(SUM(charge_nano_usd), 0),
				COALESCE(SUM(cost_nano_usd), 0),
				COUNT(*) FILTER (WHERE NOT cost_known),
				COALESCE(SUM(profit_nano_usd), 0),
				COALESCE(ROUND(AVG(latency_ms)), 0)::int
			FROM request_logs
		`+baseWhere, baseArgs...).Scan(
			&sum.Total,
			&sum.SuccessCount,
			&sum.ErrorCount,
			&sum.TotalChargeNanoUSD,
			&sum.TotalCostNanoUSD,
			&sum.UnknownCostRequests,
			&sum.TotalProfitNanoUSD,
			&sum.AvgLatencyMS,
		); err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		sum.CostComplete = sum.UnknownCostRequests == 0

		pageWhere, pageArgs := f.whereSQL(true)
		limitArgIdx := len(pageArgs) + 1
		offsetArgIdx := len(pageArgs) + 2
		pageArgs = append(pageArgs, f.Limit)
		querySQL := `
			SELECT id, request_id, workspace_id, app_id, user_id, api_key_id,
				task_id, capability_kind, capability_slug, provider_slug, protocol,
				status_code, latency_ms, ttfb_ms, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens,
				charge_nano_usd, undercollected_nano_usd, cost_nano_usd, cost_known, profit_nano_usd, usage_anomaly, error_message, created_at
			FROM request_logs
		` + pageWhere + fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d", limitArgIdx)
		if f.CursorTime == nil && f.Offset > 0 {
			pageArgs = append(pageArgs, f.Offset)
			querySQL += fmt.Sprintf(" OFFSET $%d", offsetArgIdx)
		}

		rows, err := w.pool.Query(r.Context(), querySQL, pageArgs...)
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		logs := []RequestLog{}
		for rows.Next() {
			l, err := scanRequestLogRow(rows)
			if err != nil {
				httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			logs = append(logs, l)
		}
		if err := rows.Err(); err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		var nextCursor string
		if len(logs) > 0 {
			last := logs[len(logs)-1]
			nextCursor = strconv.FormatInt(last.CreatedAt.UTC().UnixMicro(), 10) + "|" + last.ID.String()
		}
		hasMore := false
		if f.CursorTime != nil {
			hasMore = len(logs) == f.Limit
		} else {
			hasMore = int64(f.Offset+len(logs)) < sum.Total
		}

		httpx.WriteJSON(rw, http.StatusOK, map[string]any{
			"logs":        logs,
			"total":       sum.Total,
			"limit":       f.Limit,
			"offset":      f.Offset,
			"has_more":    hasMore,
			"next_cursor": nextCursor,
			"summary":     sum,
		})
	}
}

func (w *Writer) handleGetRequestLog(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFromContext(r.Context())
		rawID := strings.TrimSpace(chi.URLParam(r, "id"))
		if rawID == "" {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "missing request log id")
			return
		}

		l, err := scanRequestLogRow(w.pool.QueryRow(r.Context(), `
			SELECT id, request_id, workspace_id, app_id, user_id, api_key_id,
				task_id, capability_kind, capability_slug, provider_slug, protocol,
				status_code, latency_ms, ttfb_ms, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens,
				charge_nano_usd, undercollected_nano_usd, cost_nano_usd, cost_known, profit_nano_usd, usage_anomaly, error_message, created_at
			FROM request_logs
			WHERE request_id = $1 OR id::text = $1
			LIMIT 1
		`, rawID))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				httpx.WriteError(rw, http.StatusNotFound, "not_found", "request log not found")
				return
			}
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		canReadWS, err := authSvc.CanAccessWorkspace(r.Context(), p, l.WorkspaceID, "analytics:read")
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if !canReadWS {
			if l.WorkspaceID != p.WorkspaceID || l.AppID != p.AppID || l.UserID == nil || *l.UserID != p.UserID {
				httpx.WriteError(rw, http.StatusForbidden, "forbidden", "cannot inspect another tenant request log")
				return
			}
		}

		hasCapture := false
		if canReadWS {
			_ = w.pool.QueryRow(r.Context(), `
				SELECT EXISTS(SELECT 1 FROM request_session_captures WHERE request_id = $1 AND expires_at > NOW())
			`, l.RequestID).Scan(&hasCapture)
		}

		httpx.WriteJSON(rw, http.StatusOK, map[string]any{
			"log":         l,
			"has_capture": hasCapture,
		})
	}
}

func (w *Writer) handleExportRequestLogs(authSvc *auth.Service) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		f, status, code, msg := w.parseLogFilter(r, authSvc, maxExportRows, maxExportRows)
		if status != 0 {
			httpx.WriteError(rw, status, code, msg)
			return
		}
		format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
		if format == "" {
			format = "csv"
		}
		if format != "csv" && format != "jsonl" {
			httpx.WriteError(rw, http.StatusBadRequest, "bad_request", "format must be csv or jsonl")
			return
		}

		whereSQL, args := f.whereSQL(false)
		args = append(args, f.Limit)
		rows, err := w.pool.Query(r.Context(), `
			SELECT id, request_id, workspace_id, app_id, user_id, api_key_id,
				task_id, capability_kind, capability_slug, provider_slug, protocol,
				status_code, latency_ms, ttfb_ms, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens,
				charge_nano_usd, undercollected_nano_usd, cost_nano_usd, cost_known, profit_nano_usd, usage_anomaly, error_message, created_at
			FROM request_logs
		`+whereSQL+fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d", len(args)), args...)
		if err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		defer rows.Close()

		var logs []RequestLog
		for rows.Next() {
			l, err := scanRequestLogRow(rows)
			if err != nil {
				httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
				return
			}
			l.ErrorMessage = RedactText(l.ErrorMessage)
			logs = append(logs, l)
		}
		if err := rows.Err(); err != nil {
			httpx.WriteError(rw, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}

		if format == "jsonl" {
			rw.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
			rw.Header().Set("Content-Disposition", `attachment; filename="soloapi-request-logs.jsonl"`)
			rw.WriteHeader(http.StatusOK)
			enc := json.NewEncoder(rw)
			for _, l := range logs {
				_ = enc.Encode(l)
			}
			return
		}

		rw.Header().Set("Content-Type", "text/csv; charset=utf-8")
		rw.Header().Set("Content-Disposition", `attachment; filename="soloapi-request-logs.csv"`)
		rw.WriteHeader(http.StatusOK)
		cw := csv.NewWriter(rw)
		_ = cw.Write([]string{
			"id", "request_id", "workspace_id", "app_id", "user_id", "task_id",
			"capability_kind", "capability_slug", "provider_slug", "protocol",
			"status_code", "latency_ms", "ttfb_ms", "input_tokens", "output_tokens",
			"cache_read_tokens", "cache_write_tokens",
			"charge_nano_usd", "undercollected_nano_usd", "cost_nano_usd", "cost_known", "profit_nano_usd",
			"error_message", "created_at",
		})
		for _, l := range logs {
			uid := ""
			if l.UserID != nil {
				uid = l.UserID.String()
			}
			_ = cw.Write([]string{
				l.ID.String(), l.RequestID, l.WorkspaceID.String(), l.AppID.String(), uid, l.TaskID,
				l.CapabilityKind, l.CapabilitySlug, l.ProviderSlug, l.Protocol,
				strconv.Itoa(l.StatusCode), strconv.Itoa(l.LatencyMS), strconv.Itoa(l.TTFBMS),
				strconv.Itoa(l.InputTokens), strconv.Itoa(l.OutputTokens),
				strconv.Itoa(l.CacheReadTokens), strconv.Itoa(l.CacheWriteTokens),
				strconv.FormatInt(l.ChargeNanoUSD, 10),
				strconv.FormatInt(l.UndercollectedNanoUSD, 10),
				strconv.FormatInt(l.CostNanoUSD, 10),
				strconv.FormatBool(l.CostKnown),
				strconv.FormatInt(l.ProfitNanoUSD, 10),
				l.ErrorMessage,
				l.CreatedAt.UTC().Format(time.RFC3339Nano),
			})
		}
		cw.Flush()
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
