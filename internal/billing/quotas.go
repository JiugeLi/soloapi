package billing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/db"
)

const defaultQuotaHoldTTL = 10 * time.Minute

var (
	ErrQuotaGrantNotFound = errors.New("quota grant not found")
	ErrQuotaHoldNotFound  = errors.New("quota hold not found")
	ErrQuotaHoldNotActive = errors.New("quota hold is not active")
	ErrQuotaKeyReused     = errors.New("idempotency key was already used by an existing quota hold")
)

// QuotaGrant represents a per-user request-count quota allowance.
type QuotaGrant struct {
	ID            uuid.UUID  `json:"id"`
	WorkspaceID   uuid.UUID  `json:"workspace_id"`
	AppID         uuid.UUID  `json:"app_id"`
	UserID        uuid.UUID  `json:"user_id"`
	Name          string     `json:"name"`
	LimitCount    int        `json:"limit_count"`
	UsedCount     int        `json:"used_count"`
	ReservedCount int        `json:"reserved_count"`
	AllowedModels []string   `json:"allowed_models"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	IsActive      bool       `json:"is_active"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Remaining returns unused and unreserved request capacity.
func (g QuotaGrant) Remaining() int {
	rem := g.LimitCount - g.UsedCount - g.ReservedCount
	if rem < 0 {
		return 0
	}
	return rem
}

// QuotaHold represents an in-flight request reservation against a QuotaGrant.
type QuotaHold struct {
	ID             uuid.UUID  `json:"id"`
	QuotaGrantID   uuid.UUID  `json:"quota_grant_id"`
	WorkspaceID    uuid.UUID  `json:"workspace_id"`
	AppID          uuid.UUID  `json:"app_id"`
	UserID         uuid.UUID  `json:"user_id"`
	IdempotencyKey string     `json:"idempotency_key"`
	Status         string     `json:"status"`
	ExpiresAt      time.Time  `json:"expires_at"`
	SettledAt      *time.Time `json:"settled_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// CreateQuotaGrantInput configures a new request-quota grant for a user.
type CreateQuotaGrantInput struct {
	WorkspaceID   uuid.UUID
	AppID         uuid.UUID
	UserID        uuid.UUID
	Name          string
	LimitCount    int
	AllowedModels []string
	ExpiresAt     *time.Time
}

func normalizeQuotaModels(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// CreateQuotaGrant creates a request-quota grant for a unified user.
func (l *Ledger) CreateQuotaGrant(ctx context.Context, in CreateQuotaGrantInput) (QuotaGrant, error) {
	return createQuotaGrant(ctx, l.pool, in)
}

// CreateQuotaGrantTx creates a request-quota grant inside an existing transaction.
func CreateQuotaGrantTx(ctx context.Context, tx pgx.Tx, in CreateQuotaGrantInput) (QuotaGrant, error) {
	return createQuotaGrant(ctx, tx, in)
}

type quotaGrantQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func createQuotaGrant(ctx context.Context, q quotaGrantQuerier, in CreateQuotaGrantInput) (QuotaGrant, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || in.LimitCount <= 0 {
		return QuotaGrant{}, errors.New("valid name and positive limit_count are required")
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(time.Now()) {
		return QuotaGrant{}, errors.New("expires_at must be in the future")
	}
	models := normalizeQuotaModels(in.AllowedModels)

	var g QuotaGrant
	err := q.QueryRow(ctx, `
		INSERT INTO quota_grants (id, workspace_id, app_id, user_id, name, limit_count, allowed_models, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		RETURNING id, workspace_id, app_id, user_id, name, limit_count, used_count, reserved_count, allowed_models, expires_at, is_active, created_at, updated_at
	`, uuid.New(), in.WorkspaceID, in.AppID, in.UserID, in.Name, in.LimitCount, models, in.ExpiresAt).Scan(
		&g.ID, &g.WorkspaceID, &g.AppID, &g.UserID, &g.Name,
		&g.LimitCount, &g.UsedCount, &g.ReservedCount, &g.AllowedModels,
		&g.ExpiresAt, &g.IsActive, &g.CreatedAt, &g.UpdatedAt,
	)
	if err != nil {
		return QuotaGrant{}, fmt.Errorf("insert quota_grant: %w", err)
	}
	if g.AllowedModels == nil {
		g.AllowedModels = []string{}
	}
	return g, nil
}

// ListQuotaGrants returns quota grants for a workspace (and optional userID).
func (l *Ledger) ListQuotaGrants(ctx context.Context, workspaceID, appID uuid.UUID, userID *uuid.UUID) ([]QuotaGrant, error) {
	rows, err := l.pool.Query(ctx, `
		SELECT id, workspace_id, app_id, user_id, name, limit_count, used_count, reserved_count, allowed_models, expires_at, is_active, created_at, updated_at
		FROM quota_grants
		WHERE workspace_id = $1
		  AND ($2::uuid IS NULL OR app_id = $2)
		  AND ($3::uuid IS NULL OR user_id = $3)
		ORDER BY expires_at ASC NULLS LAST, created_at DESC
	`, workspaceID, nullableUUID(appID), userID)
	if err != nil {
		return nil, fmt.Errorf("list quota grants: %w", err)
	}
	defer rows.Close()

	out := []QuotaGrant{}
	for rows.Next() {
		var g QuotaGrant
		if err := rows.Scan(
			&g.ID, &g.WorkspaceID, &g.AppID, &g.UserID, &g.Name,
			&g.LimitCount, &g.UsedCount, &g.ReservedCount, &g.AllowedModels,
			&g.ExpiresAt, &g.IsActive, &g.CreatedAt, &g.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if g.AllowedModels == nil {
			g.AllowedModels = []string{}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func nullableUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// ReserveQuota atomically reserves 1 request from the earliest-expiring matching QuotaGrant,
// returning (nil, nil) if no active grant applies so callers can fall back to wallet balance.
// Each idempotency key maps to at most one quota hold: an existing active, settled or released
// hold for the key returns ErrQuotaKeyReused so a replayed request cannot reserve another
// grant unit or fall through to a new wallet hold.
func (l *Ledger) ReserveQuota(ctx context.Context, workspaceID, appID, userID uuid.UUID, modelSlug, idempotencyKey string) (*QuotaHold, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = "quota:" + uuid.NewString()
	}
	modelSlug = strings.ToLower(strings.TrimSpace(modelSlug))

	var out *QuotaHold
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		var existing QuotaHold
		err := tx.QueryRow(ctx, `
			SELECT id, quota_grant_id, workspace_id, app_id, user_id, idempotency_key, status, expires_at, settled_at, created_at
			FROM quota_holds
			WHERE idempotency_key = $1
			FOR UPDATE
		`, idempotencyKey).Scan(
			&existing.ID, &existing.QuotaGrantID, &existing.WorkspaceID, &existing.AppID,
			&existing.UserID, &existing.IdempotencyKey, &existing.Status, &existing.ExpiresAt, &existing.SettledAt, &existing.CreatedAt,
		)
		if err == nil {
			// Do not hand back an active hold or treat a settled/released key as unused:
			// either path lets a replayed request reach the upstream a second time.
			return ErrQuotaKeyReused
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		var grantID uuid.UUID
		err = tx.QueryRow(ctx, `
			SELECT id
			FROM quota_grants
			WHERE workspace_id = $1
			  AND app_id = $2
			  AND user_id = $3
			  AND is_active = true
			  AND (expires_at IS NULL OR expires_at > NOW())
			  AND (used_count + reserved_count) < limit_count
			  AND (cardinality(allowed_models) = 0 OR $4 = ANY(allowed_models) OR '*' = ANY(allowed_models))
			ORDER BY expires_at ASC NULLS LAST, created_at ASC
			LIMIT 1
			FOR UPDATE
		`, workspaceID, appID, userID, modelSlug).Scan(&grantID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("select quota grant: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			UPDATE quota_grants
			SET reserved_count = reserved_count + 1, updated_at = NOW()
			WHERE id = $1
		`, grantID); err != nil {
			return fmt.Errorf("reserve quota grant: %w", err)
		}

		var hold QuotaHold
		expiresAt := time.Now().UTC().Add(defaultQuotaHoldTTL)
		err = tx.QueryRow(ctx, `
			INSERT INTO quota_holds (id, quota_grant_id, workspace_id, app_id, user_id, idempotency_key, status, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,'active',$7)
			RETURNING id, quota_grant_id, workspace_id, app_id, user_id, idempotency_key, status, expires_at, settled_at, created_at
		`, uuid.New(), grantID, workspaceID, appID, userID, idempotencyKey, expiresAt).Scan(
			&hold.ID, &hold.QuotaGrantID, &hold.WorkspaceID, &hold.AppID,
			&hold.UserID, &hold.IdempotencyKey, &hold.Status, &hold.ExpiresAt, &hold.SettledAt, &hold.CreatedAt,
		)
		if err != nil {
			return fmt.Errorf("insert quota hold: %w", err)
		}
		out = &hold
		return nil
	})
	return out, err
}

// SettleQuota consumes 1 reserved request on the QuotaGrant. Idempotent.
func (l *Ledger) SettleQuota(ctx context.Context, holdID uuid.UUID) error {
	return db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		var (
			grantID uuid.UUID
			status  string
		)
		err := tx.QueryRow(ctx, `
			SELECT quota_grant_id, status FROM quota_holds WHERE id = $1 FOR UPDATE
		`, holdID).Scan(&grantID, &status)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrQuotaHoldNotFound
			}
			return err
		}
		if status == "settled" {
			return nil
		}
		if status != "active" {
			return ErrQuotaHoldNotActive
		}
		if _, err := tx.Exec(ctx, `
			UPDATE quota_grants
			SET reserved_count = GREATEST(0, reserved_count - 1),
			    used_count = used_count + 1,
			    updated_at = NOW()
			WHERE id = $1
		`, grantID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE quota_holds SET status = 'settled', settled_at = NOW() WHERE id = $1`, holdID)
		return err
	})
}

// ReleaseQuota returns an unused quota reservation back to the QuotaGrant. Idempotent.
func (l *Ledger) ReleaseQuota(ctx context.Context, holdID uuid.UUID) error {
	return db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		var (
			grantID uuid.UUID
			status  string
		)
		err := tx.QueryRow(ctx, `
			SELECT quota_grant_id, status FROM quota_holds WHERE id = $1 FOR UPDATE
		`, holdID).Scan(&grantID, &status)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrQuotaHoldNotFound
			}
			return err
		}
		if status == "released" {
			return nil
		}
		if status != "active" {
			return ErrQuotaHoldNotActive
		}
		if _, err := tx.Exec(ctx, `
			UPDATE quota_grants
			SET reserved_count = GREATEST(0, reserved_count - 1),
			    updated_at = NOW()
			WHERE id = $1
		`, grantID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE quota_holds SET status = 'released', settled_at = NOW() WHERE id = $1`, holdID)
		return err
	})
}

// ReclaimExpiredQuotaHolds releases active quota holds whose expiration timestamp has passed.
func (l *Ledger) ReclaimExpiredQuotaHolds(ctx context.Context) (int, error) {
	rows, err := l.pool.Query(ctx, `
		SELECT id FROM quota_holds
		WHERE status = 'active' AND expires_at < clock_timestamp()
		LIMIT 200
	`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	recovered := 0
	for _, id := range ids {
		if err := l.ReleaseQuota(ctx, id); err == nil {
			recovered++
		}
	}
	return recovered, nil
}
