package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/db"
)

const (
	requestHoldTTL       = 5 * time.Minute
	holdRecoveryInterval = time.Minute
)

// SettleRequestHold records the measured charge before trying to debit the
// wallet. A new process can finish a settlement left between the two commits.
func (l *Ledger) SettleRequestHold(ctx context.Context, holdID uuid.UUID, charge int64) (WalletHold, error) {
	if charge < 0 {
		return WalletHold{}, ErrInvalidAmount
	}
	tag, err := l.pool.Exec(ctx, `
		UPDATE wallet_holds
		SET status = 'settling', pending_charge_nano_usd = $2,
			expires_at = clock_timestamp(), updated_at = clock_timestamp()
		WHERE id = $1 AND hold_type = 'request' AND status = 'active'
	`, holdID, charge)
	if err != nil {
		return WalletHold{}, fmt.Errorf("record request charge: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// A retry can find a durable charge or a completed settlement.
		var eligible bool
		if err := l.pool.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM wallet_holds WHERE id = $1 AND hold_type = 'request'
				AND (pending_charge_nano_usd IS NOT NULL OR status = 'settled'))
		`, holdID).Scan(&eligible); err != nil {
			return WalletHold{}, err
		}
		if !eligible {
			return WalletHold{}, ErrHoldNotActive
		}
	}
	return l.SettleHold(ctx, holdID, charge, "")
}

// KeepRequestHoldAlive renews a gateway reservation while its request is in
// flight. A hard process stop leaves the lease to expire in PostgreSQL.
func (l *Ledger) KeepRequestHoldAlive(ctx context.Context, holdID uuid.UUID) context.CancelFunc {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		tick := time.NewTicker(holdRecoveryInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				renewCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				tag, err := l.pool.Exec(renewCtx, `
					UPDATE wallet_holds
					SET expires_at = GREATEST(expires_at, clock_timestamp() + $2 * interval '1 second')
					WHERE id = $1 AND hold_type = 'request' AND status = 'active'
				`, holdID, int(requestHoldTTL.Seconds()))
				stop()
				if err != nil {
					if ctx.Err() == nil {
						slog.Warn("request hold renewal failed", "hold_id", holdID, "error", err)
					}
				} else if tag.RowsAffected() == 0 {
					return
				}
			}
		}
	}()
	return cancel
}

// RecoverStaleHolds finishes recorded charges and releases unused funds from
// expired holds. Each hold is locked and rechecked independently.
func (l *Ledger) RecoverStaleHolds(ctx context.Context) (int, error) {
	rows, err := l.pool.Query(ctx, `
		SELECT id FROM wallet_holds
		WHERE status IN ('active', 'settling') AND expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 100
	`)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, err
	}

	var recovered int
	var recoveryErr error
	for _, id := range ids {
		var handled bool
		err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
			hold, err := scanWalletHold(tx.QueryRow(ctx, `
				SELECT `+walletHoldColumns+` FROM wallet_holds
				WHERE id = $1 AND status IN ('active', 'settling') AND expires_at <= clock_timestamp()
				FOR UPDATE SKIP LOCKED
			`, id))
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			handled = true
			if hold.pendingCharge != nil || (hold.HoldType == HoldTask && hold.ConsumedNanoUSD > 0) {
				return settleHoldTx(ctx, tx, &hold, -1, "")
			}
			return releaseHoldTx(ctx, tx, &hold)
		})
		if err != nil {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("recover hold %s: %w", id, err))
		} else if handled {
			recovered++
		}
		if ctx.Err() != nil {
			break
		}
	}
	return recovered, recoveryErr
}

// RunHoldRecovery sweeps on startup and periodically until shutdown.
func (l *Ledger) RunHoldRecovery(ctx context.Context) {
	tick := time.NewTicker(holdRecoveryInterval)
	defer tick.Stop()
	for ctx.Err() == nil {
		sweepCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		recovered, err := l.RecoverStaleHolds(sweepCtx)
		qRecovered, qErr := l.ReclaimExpiredQuotaHolds(sweepCtx)
		cancel()
		err = errors.Join(err, qErr)
		recovered += qRecovered
		if err != nil && ctx.Err() == nil {
			slog.Error("wallet hold recovery failed", "error", err)
		}
		if recovered > 0 {
			slog.Info("recovered wallet holds", "count", recovered)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
