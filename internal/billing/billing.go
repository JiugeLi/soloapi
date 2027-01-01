package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
)

// NanoUSDPerUSD defines the integer unit scale: 1 USD = 1,000,000,000 nano-USD.
const NanoUSDPerUSD int64 = 1_000_000_000

var (
	ErrInsufficientBalance = errors.New("insufficient wallet balance")
	ErrHoldNotFound        = errors.New("wallet hold not found")
	ErrHoldNotActive       = errors.New("wallet hold is not active")
	ErrHoldKeyConflict     = errors.New("idempotency key belongs to another hold")
	ErrHoldKeyReused       = errors.New("idempotency key was already used by an existing hold")
	ErrBudgetExceeded      = errors.New("task hold budget exceeded")
	ErrDailyLimitExceeded  = errors.New("API key daily spend limit exceeded")
	ErrInvalidAmount       = errors.New("amount must be positive")
	ErrRedeemInvalid       = errors.New("redemption code is invalid, expired, or exhausted")
)

// HoldType distinguishes request-level holds from multi-call task-level budgets.
type HoldType string

const (
	HoldRequest HoldType = "request"
	HoldTask    HoldType = "task"
)

// Wallet represents a user's authoritative balance inside a specific workspace+app.
type Wallet struct {
	ID               uuid.UUID `json:"id"`
	WorkspaceID      uuid.UUID `json:"workspace_id"`
	AppID            uuid.UUID `json:"app_id"`
	UserID           uuid.UUID `json:"user_id"`
	BalanceNanoUSD   int64     `json:"balance_nano_usd"`
	ReservedNanoUSD  int64     `json:"reserved_nano_usd"`
	AvailableNanoUSD int64     `json:"available_nano_usd"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// LedgerEntry is an immutable append-only accounting record.
type LedgerEntry struct {
	ID                  uuid.UUID       `json:"id"`
	WalletID            uuid.UUID       `json:"wallet_id"`
	WorkspaceID         uuid.UUID       `json:"workspace_id"`
	AppID               uuid.UUID       `json:"app_id"`
	UserID              uuid.UUID       `json:"user_id"`
	EntryType           string          `json:"entry_type"`
	AmountNanoUSD       int64           `json:"amount_nano_usd"`
	BalanceAfterNanoUSD int64           `json:"balance_after_nano_usd"`
	IdempotencyKey      string          `json:"idempotency_key"`
	ReferenceType       string          `json:"reference_type"`
	ReferenceID         string          `json:"reference_id"`
	Metadata            json.RawMessage `json:"metadata"`
	CreatedAt           time.Time       `json:"created_at"`
}

// PricingSnapshot captures capability sale and fallback procurement rates at hold admission
// so in-flight requests and retries settle at their original pricing.
type PricingSnapshot struct {
	Kind                   string `json:"kind"`
	PricingUnit            string `json:"pricing_unit"`
	InputPriceNanoUSD      int64  `json:"input_price_nano_usd"`
	OutputPriceNanoUSD     int64  `json:"output_price_nano_usd"`
	CacheReadPriceNanoUSD  int64  `json:"cache_read_price_nano_usd"`
	CacheWritePriceNanoUSD int64  `json:"cache_write_price_nano_usd"`
	UnitPriceNanoUSD       int64  `json:"unit_price_nano_usd"`
	ProcurementNanoUSD     int64  `json:"procurement_nano_usd"`
}

// WalletHold represents a request or task budget reservation.
type WalletHold struct {
	APIKeyID              *uuid.UUID `json:"api_key_id,omitempty"`
	pendingCharge         *int64
	ID                    uuid.UUID        `json:"id"`
	WalletID              uuid.UUID        `json:"wallet_id"`
	WorkspaceID           uuid.UUID        `json:"workspace_id"`
	AppID                 uuid.UUID        `json:"app_id"`
	UserID                uuid.UUID        `json:"user_id"`
	HoldType              HoldType         `json:"hold_type"`
	IdempotencyKey        string           `json:"idempotency_key"`
	ReservedNanoUSD       int64            `json:"reserved_nano_usd"`
	ConsumedNanoUSD       int64            `json:"consumed_nano_usd"`
	IntendedChargeNanoUSD int64            `json:"intended_charge_nano_usd"`
	ActualNanoUSD         int64            `json:"actual_nano_usd"`
	UndercollectedNanoUSD int64            `json:"undercollected_nano_usd"`
	PinnedPricing         *PricingSnapshot `json:"pinned_pricing,omitempty"`
	Status                string           `json:"status"`
	ExpiresAt             time.Time        `json:"expires_at"`
	SettledAt             *time.Time       `json:"settled_at,omitempty"`
	CreatedAt             time.Time        `json:"created_at"`
}

// Ledger encapsulates all atomic PostgreSQL wallet and ledger operations.
type Ledger struct {
	pool *pgxpool.Pool
}

// NewLedger constructs a Ledger backed by the authoritative PostgreSQL pool.
func NewLedger(pool *pgxpool.Pool) *Ledger {
	return &Ledger{pool: pool}
}

// EnsureWalletTx creates the wallet row if missing and returns its current ID.
func EnsureWalletTx(ctx context.Context, tx pgx.Tx, workspaceID, appID, userID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO wallets (id, workspace_id, app_id, user_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (workspace_id, app_id, user_id) DO UPDATE SET updated_at = wallets.updated_at
		RETURNING id
	`, uuid.New(), workspaceID, appID, userID).Scan(&id)
	if err != nil {
		return uuid.Nil, fmt.Errorf("ensure wallet: %w", err)
	}
	return id, nil
}

// GetWallet fetches (or lazily initializes) a user's wallet.
func (l *Ledger) GetWallet(ctx context.Context, workspaceID, appID, userID uuid.UUID) (Wallet, error) {
	var w Wallet
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		if _, err := EnsureWalletTx(ctx, tx, workspaceID, appID, userID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			SELECT id, workspace_id, app_id, user_id, balance_nano_usd, reserved_nano_usd, updated_at
			FROM wallets
			WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3
		`, workspaceID, appID, userID).Scan(
			&w.ID, &w.WorkspaceID, &w.AppID, &w.UserID,
			&w.BalanceNanoUSD, &w.ReservedNanoUSD, &w.UpdatedAt,
		)
	})
	if err != nil {
		return Wallet{}, err
	}
	w.AvailableNanoUSD = w.BalanceNanoUSD - w.ReservedNanoUSD
	return w, nil
}

// CreditInput specifies an atomic, idempotent balance credit.
type CreditInput struct {
	WorkspaceID    uuid.UUID
	AppID          uuid.UUID
	UserID         uuid.UUID
	AmountNanoUSD  int64
	EntryType      string
	IdempotencyKey string
	ReferenceType  string
	ReferenceID    string
	Metadata       map[string]any
}

// Credit atomically adds funds to a wallet and writes an immutable ledger entry.
func (l *Ledger) Credit(ctx context.Context, in CreditInput) (Wallet, error) {
	if in.AmountNanoUSD <= 0 {
		return Wallet{}, ErrInvalidAmount
	}
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		return Wallet{}, errors.New("idempotency_key is required")
	}
	if in.EntryType == "" {
		in.EntryType = "admin_credit"
	}

	metaBytes, err := marshalMetadata(in.Metadata)
	if err != nil {
		return Wallet{}, err
	}

	var out Wallet
	err = db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		walletID, err := EnsureWalletTx(ctx, tx, in.WorkspaceID, in.AppID, in.UserID)
		if err != nil {
			return err
		}
		w, err := creditInTx(ctx, tx, walletID, in, metaBytes)
		if err != nil {
			return err
		}
		out = w
		return nil
	})
	return out, err
}

// ApplyBalanceTx atomically applies a positive or negative balance delta inside an existing transaction,
// creating the wallet if needed and writing an idempotent ledger entry. Refunds may result in negative balance.
func ApplyBalanceTx(ctx context.Context, tx pgx.Tx, in CreditInput) (Wallet, error) {
	if in.AmountNanoUSD == 0 {
		return Wallet{}, ErrInvalidAmount
	}
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		return Wallet{}, errors.New("idempotency_key is required")
	}
	metaBytes, err := marshalMetadata(in.Metadata)
	if err != nil {
		return Wallet{}, err
	}
	walletID, err := EnsureWalletTx(ctx, tx, in.WorkspaceID, in.AppID, in.UserID)
	if err != nil {
		return Wallet{}, err
	}
	return creditInTx(ctx, tx, walletID, in, metaBytes)
}

func creditInTx(ctx context.Context, tx pgx.Tx, walletID uuid.UUID, in CreditInput, metaBytes []byte) (Wallet, error) {
	var w Wallet
	err := tx.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, user_id, balance_nano_usd, reserved_nano_usd, updated_at
		FROM wallets WHERE id = $1 FOR UPDATE
	`, walletID).Scan(&w.ID, &w.WorkspaceID, &w.AppID, &w.UserID, &w.BalanceNanoUSD, &w.ReservedNanoUSD, &w.UpdatedAt)
	if err != nil {
		return Wallet{}, fmt.Errorf("lock wallet: %w", err)
	}

	var existingID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM ledger_entries WHERE idempotency_key = $1`, in.IdempotencyKey).Scan(&existingID)
	if err == nil {
		w.AvailableNanoUSD = w.BalanceNanoUSD - w.ReservedNanoUSD
		return w, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Wallet{}, fmt.Errorf("check credit idempotency: %w", err)
	}

	newBalance := w.BalanceNanoUSD + in.AmountNanoUSD
	if err := tx.QueryRow(ctx, `
		UPDATE wallets
		SET balance_nano_usd = $2, updated_at = NOW()
		WHERE id = $1
		RETURNING balance_nano_usd, reserved_nano_usd, updated_at
	`, walletID, newBalance).Scan(&w.BalanceNanoUSD, &w.ReservedNanoUSD, &w.UpdatedAt); err != nil {
		return Wallet{}, fmt.Errorf("update wallet credit: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO ledger_entries (
			id, wallet_id, workspace_id, app_id, user_id,
			entry_type, amount_nano_usd, balance_after_nano_usd,
			idempotency_key, reference_type, reference_id, metadata
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
	`, uuid.New(), walletID, w.WorkspaceID, w.AppID, w.UserID,
		in.EntryType, in.AmountNanoUSD, newBalance,
		in.IdempotencyKey, in.ReferenceType, in.ReferenceID, metaBytes,
	); err != nil {
		return Wallet{}, fmt.Errorf("insert ledger credit: %w", err)
	}

	w.AvailableNanoUSD = w.BalanceNanoUSD - w.ReservedNanoUSD
	return w, nil
}

// ReserveInput specifies a pre-authorization hold for a single request or a task budget.
type ReserveInput struct {
	APIKeyID       uuid.UUID
	WorkspaceID    uuid.UUID
	AppID          uuid.UUID
	UserID         uuid.UUID
	HoldType       HoldType
	AmountNanoUSD  int64
	IdempotencyKey string
	TTL            time.Duration
	PinnedPricing  *PricingSnapshot
	// RejectExisting refuses to hand back an existing hold for the same idempotency
	// key. Metered requests set it so a replayed key cannot run a second upstream
	// call against a hold that is already settled or released. Task creation leaves
	// it false to keep its idempotent retry.
	RejectExisting bool
}

// Reserve atomically locks the wallet row, checks available balance, and creates a hold.
func (l *Ledger) Reserve(ctx context.Context, in ReserveInput) (WalletHold, error) {
	if in.AmountNanoUSD <= 0 {
		return WalletHold{}, ErrInvalidAmount
	}
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		return WalletHold{}, errors.New("idempotency_key is required")
	}
	if in.HoldType == "" {
		in.HoldType = HoldRequest
	}
	if in.TTL <= 0 {
		if in.HoldType == HoldTask {
			in.TTL = 30 * time.Minute
		} else {
			in.TTL = requestHoldTTL
		}
	}

	var hold WalletHold
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		walletID, err := EnsureWalletTx(ctx, tx, in.WorkspaceID, in.AppID, in.UserID)
		if err != nil {
			return err
		}

		var balance, reserved int64
		var createdAt time.Time
		if err := tx.QueryRow(ctx, `
			SELECT balance_nano_usd, reserved_nano_usd, clock_timestamp()
			FROM wallets WHERE id = $1 FOR UPDATE
		`, walletID).Scan(&balance, &reserved, &createdAt); err != nil {
			return fmt.Errorf("lock wallet for reserve: %w", err)
		}

		var keyID *uuid.UUID
		if in.APIKeyID != uuid.Nil {
			keyID = &in.APIKeyID
		}
		existing, err := scanWalletHold(tx.QueryRow(ctx, `SELECT `+walletHoldColumns+` FROM wallet_holds WHERE idempotency_key = $1`, in.IdempotencyKey))
		if err == nil {
			if existing.WalletID != walletID || existing.HoldType != in.HoldType || existing.ReservedNanoUSD != in.AmountNanoUSD || !sameAPIKey(existing.APIKeyID, keyID) {
				return ErrHoldKeyConflict
			}
			if in.RejectExisting {
				return ErrHoldKeyReused
			}
			hold = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if balance <= reserved || balance-reserved < in.AmountNanoUSD {
			return ErrInsufficientBalance
		}

		if keyID != nil {
			remaining, err := remainingKeySpend(ctx, tx, *keyID, walletID, createdAt, uuid.Nil)
			if err != nil {
				return err
			}
			if in.AmountNanoUSD > remaining {
				return ErrDailyLimitExceeded
			}
		}

		if _, err := tx.Exec(ctx, `
			UPDATE wallets
			SET reserved_nano_usd = reserved_nano_usd + $2, updated_at = NOW()
			WHERE id = $1
		`, walletID, in.AmountNanoUSD); err != nil {
			return fmt.Errorf("increment reserved_nano_usd: %w", err)
		}

		var pinnedBytes []byte
		if in.PinnedPricing != nil {
			b, err := json.Marshal(in.PinnedPricing)
			if err != nil {
				return fmt.Errorf("marshal pinned_pricing: %w", err)
			}
			pinnedBytes = b
		}

		hold, err = scanWalletHold(tx.QueryRow(ctx, `
			INSERT INTO wallet_holds (
				id, wallet_id, workspace_id, app_id, user_id,
				hold_type, idempotency_key, reserved_nano_usd, pinned_pricing, status, expires_at, api_key_id, created_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'active',$10,$11,$12)
			RETURNING `+walletHoldColumns,
			uuid.New(), walletID, in.WorkspaceID, in.AppID, in.UserID, string(in.HoldType),
			in.IdempotencyKey, in.AmountNanoUSD, pinnedBytes, createdAt.Add(in.TTL), keyID, createdAt,
		))
		if err != nil {
			return fmt.Errorf("insert wallet_hold: %w", err)
		}
		return nil
	})
	return hold, err
}

// ConsumeTaskHoldInput records a sub-call charge against an active task-level budget
// without touching or locking the parent wallet row.
type ConsumeTaskHoldInput struct {
	HoldID         uuid.UUID
	CapabilityKind string
	CapabilitySlug string
	RequestID      string
	ChargeNanoUSD  int64
	CostNanoUSD    int64
	Units          map[string]any
}

// ConsumeTaskHold atomically deducts from a task hold's pre-reserved budget and logs a usage_record.
func (l *Ledger) ConsumeTaskHold(ctx context.Context, in ConsumeTaskHoldInput) (WalletHold, error) {
	if in.ChargeNanoUSD < 0 {
		return WalletHold{}, ErrInvalidAmount
	}
	unitsBytes, err := marshalMetadata(in.Units)
	if err != nil {
		return WalletHold{}, err
	}

	var hold WalletHold
	err = db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		hold, err = scanWalletHold(tx.QueryRow(ctx, `
			SELECT `+walletHoldColumns+` FROM wallet_holds
			WHERE id = $1 AND expires_at > clock_timestamp()
			FOR UPDATE
		`, in.HoldID))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrHoldNotFound
			}
			return fmt.Errorf("lock task hold: %w", err)
		}
		if hold.Status != "active" || hold.HoldType != HoldTask {
			return ErrHoldNotActive
		}
		if in.ChargeNanoUSD > hold.ReservedNanoUSD-hold.ConsumedNanoUSD {
			return ErrBudgetExceeded
		}

		if err := tx.QueryRow(ctx, `
			UPDATE wallet_holds
			SET consumed_nano_usd = consumed_nano_usd + $2, updated_at = NOW()
			WHERE id = $1
			RETURNING consumed_nano_usd
		`, hold.ID, in.ChargeNanoUSD).Scan(&hold.ConsumedNanoUSD); err != nil {
			return fmt.Errorf("update task hold consumption: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO usage_records (
				id, hold_id, workspace_id, app_id, user_id,
				capability_kind, capability_slug, request_id,
				charge_nano_usd, cost_nano_usd, units
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		`, uuid.New(), hold.ID, hold.WorkspaceID, hold.AppID, hold.UserID,
			in.CapabilityKind, in.CapabilitySlug, in.RequestID,
			in.ChargeNanoUSD, in.CostNanoUSD, unitsBytes,
		); err != nil {
			return fmt.Errorf("insert usage_record: %w", err)
		}
		return nil
	})
	return hold, err
}

// SettleHold finalizes an active hold, releases reserved funds, and debits actualNanoUSD
// (or consumed_nano_usd when actualNanoUSD < 0 for task holds). Idempotent once settled.
func (l *Ledger) SettleHold(ctx context.Context, holdID uuid.UUID, actualNanoUSD int64, idempotencyKey string) (WalletHold, error) {
	var hold WalletHold
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		var err error
		hold, err = lockWalletHold(ctx, tx, holdID)
		if err != nil {
			return err
		}
		return settleHoldTx(ctx, tx, &hold, actualNanoUSD, idempotencyKey)
	})
	return hold, err
}

func settleHoldTx(ctx context.Context, tx pgx.Tx, hold *WalletHold, charge int64, idempotencyKey string) error {
	if hold.Status == "settled" {
		return nil
	}
	if hold.Status != "active" && hold.Status != "settling" {
		return ErrHoldNotActive
	}
	if strings.TrimSpace(idempotencyKey) == "" {
		idempotencyKey = "settle:" + hold.ID.String()
	}
	if hold.pendingCharge != nil {
		charge = *hold.pendingCharge
	} else if charge < 0 {
		charge = hold.ConsumedNanoUSD
	}

	intendedCharge := max(0, charge)

	var balance, reserved int64
	if err := tx.QueryRow(ctx, `
		SELECT balance_nano_usd, reserved_nano_usd
		FROM wallets WHERE id = $1 FOR UPDATE
	`, hold.WalletID).Scan(&balance, &reserved); err != nil {
		return fmt.Errorf("lock wallet for settle: %w", err)
	}

	newReserved := max(0, reserved-hold.ReservedNanoUSD)
	// A request may use unreserved balance to cover an overage. Funds
	// pledged to other holds stay available for those holds to settle.
	if balance <= newReserved {
		charge = 0
	} else {
		charge = max(0, min(intendedCharge, balance-newReserved))
	}
	if hold.APIKeyID != nil && charge > 0 {
		remaining, err := remainingKeySpend(ctx, tx, *hold.APIKeyID, hold.WalletID, hold.CreatedAt, hold.ID)
		if err != nil {
			return err
		}
		charge = min(charge, remaining)
	}
	undercollected := max(0, intendedCharge-charge)
	newBalance := balance - charge

	if _, err := tx.Exec(ctx, `
		UPDATE wallets
		SET balance_nano_usd = $2, reserved_nano_usd = $3, updated_at = NOW()
		WHERE id = $1
	`, hold.WalletID, newBalance, newReserved); err != nil {
		return fmt.Errorf("update wallet on settle: %w", err)
	}

	if charge > 0 || undercollected > 0 {
		ledgerMeta := []byte("{}")
		if undercollected > 0 {
			ledgerMeta, _ = json.Marshal(map[string]any{
				"intended_charge_nano_usd": intendedCharge,
				"actual_charge_nano_usd":   charge,
				"undercollected_nano_usd":  undercollected,
			})
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO ledger_entries (
				id, wallet_id, workspace_id, app_id, user_id,
				entry_type, amount_nano_usd, balance_after_nano_usd,
				idempotency_key, reference_type, reference_id, metadata
			) VALUES ($1,$2,$3,$4,$5,'settle',$6,$7,$8,'wallet_hold',$9,$10)
		`, uuid.New(), hold.WalletID, hold.WorkspaceID, hold.AppID, hold.UserID,
			-charge, newBalance, idempotencyKey, hold.ID.String(), ledgerMeta,
		); err != nil {
			return fmt.Errorf("insert settle ledger entry: %w", err)
		}
	}

	if err := tx.QueryRow(ctx, `
		UPDATE wallet_holds
		SET status = 'settled', pending_charge_nano_usd = NULL,
			intended_charge_nano_usd = $2, actual_nano_usd = $3, undercollected_nano_usd = $4,
			settled_at = NOW(), updated_at = NOW()
		WHERE id = $1
		RETURNING intended_charge_nano_usd, actual_nano_usd, undercollected_nano_usd, status, settled_at
	`, hold.ID, intendedCharge, charge, undercollected).Scan(
		&hold.IntendedChargeNanoUSD, &hold.ActualNanoUSD, &hold.UndercollectedNanoUSD, &hold.Status, &hold.SettledAt,
	); err != nil {
		return fmt.Errorf("mark hold settled: %w", err)
	}
	return nil
}

// ReleaseHold cancels an active hold and returns reserved funds to the wallet. Idempotent.
func (l *Ledger) ReleaseHold(ctx context.Context, holdID uuid.UUID) (WalletHold, error) {
	var hold WalletHold
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		var err error
		hold, err = lockWalletHold(ctx, tx, holdID)
		if err != nil {
			return err
		}
		return releaseHoldTx(ctx, tx, &hold)
	})
	return hold, err
}

func releaseHoldTx(ctx context.Context, tx pgx.Tx, hold *WalletHold) error {
	if hold.Status == "released" {
		return nil
	}
	if hold.pendingCharge != nil || (hold.Status != "active" && hold.Status != "settling") {
		return ErrHoldNotActive
	}

	if _, err := tx.Exec(ctx, `
		UPDATE wallets
		SET reserved_nano_usd = GREATEST(0, reserved_nano_usd - $2), updated_at = NOW()
		WHERE id = $1
	`, hold.WalletID, hold.ReservedNanoUSD); err != nil {
		return fmt.Errorf("release wallet reserve: %w", err)
	}

	if err := tx.QueryRow(ctx, `
		UPDATE wallet_holds
		SET status = 'released', settled_at = NOW(), updated_at = NOW()
		WHERE id = $1
		RETURNING status, settled_at
	`, hold.ID).Scan(&hold.Status, &hold.SettledAt); err != nil {
		return fmt.Errorf("mark hold released: %w", err)
	}
	return nil
}

// RedemptionCodeItem describes an admin-visible redemption code (without exposing the plaintext secret).
type RedemptionCodeItem struct {
	ID            uuid.UUID  `json:"id"`
	WorkspaceID   uuid.UUID  `json:"workspace_id"`
	AppID         uuid.UUID  `json:"app_id"`
	CodeHint      string     `json:"code_hint"`
	BatchLabel    string     `json:"batch_label"`
	CreditNanoUSD int64      `json:"credit_nano_usd"`
	MaxUses       int        `json:"max_uses"`
	UsedCount     int        `json:"used_count"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	IsActive      bool       `json:"is_active"`
	DisabledAt    *time.Time `json:"disabled_at,omitempty"`
	CreatedBy     *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

// GeneratedRedemptionCode returns the plaintext code once when generated.
type GeneratedRedemptionCode struct {
	ID            uuid.UUID  `json:"id"`
	Code          string     `json:"code"`
	CodeHint      string     `json:"code_hint"`
	BatchLabel    string     `json:"batch_label"`
	CreditNanoUSD int64      `json:"credit_nano_usd"`
	MaxUses       int        `json:"max_uses"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
}

// RedemptionHistoryItem records a code redemption event for admin and user history views.
type RedemptionHistoryItem struct {
	ID               uuid.UUID `json:"id"`
	RedemptionCodeID uuid.UUID `json:"redemption_code_id"`
	CodeHint         string    `json:"code_hint"`
	BatchLabel       string    `json:"batch_label"`
	WorkspaceID      uuid.UUID `json:"workspace_id"`
	AppID            uuid.UUID `json:"app_id"`
	UserID           uuid.UUID `json:"user_id"`
	UserEmail        string    `json:"user_email"`
	CreditNanoUSD    int64     `json:"credit_nano_usd"`
	RedeemedAt       time.Time `json:"redeemed_at"`
}

// CreateRedemptionCode creates a new single-use or multi-use redemption code and returns its plaintext code once.
func (l *Ledger) CreateRedemptionCode(ctx context.Context, workspaceID, appID, createdBy uuid.UUID, creditNanoUSD int64, maxUses int, expiresAt *time.Time) (string, uuid.UUID, error) {
	items, err := l.BulkCreateRedemptionCodes(ctx, workspaceID, appID, createdBy, 1, creditNanoUSD, maxUses, expiresAt, "")
	if err != nil {
		return "", uuid.Nil, err
	}
	return items[0].Code, items[0].ID, nil
}

// BulkCreateRedemptionCodes generates count redemption codes atomically inside one transaction.
func (l *Ledger) BulkCreateRedemptionCodes(
	ctx context.Context,
	workspaceID, appID, createdBy uuid.UUID,
	count int,
	creditNanoUSD int64,
	maxUses int,
	expiresAt *time.Time,
	batchLabel string,
) ([]GeneratedRedemptionCode, error) {
	if count <= 0 || count > 500 {
		return nil, errors.New("count must be between 1 and 500")
	}
	if creditNanoUSD <= 0 {
		return nil, ErrInvalidAmount
	}
	if maxUses <= 0 {
		maxUses = 1
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return nil, errors.New("expires_at must be in the future")
	}
	batchLabel = strings.TrimSpace(batchLabel)

	out := make([]GeneratedRedemptionCode, 0, count)
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		for range count {
			rawSuffix, err := crypto.RandomHex(12)
			if err != nil {
				return err
			}
			rawCode := "SOLO-" + strings.ToUpper(rawSuffix)
			codeHash := crypto.HashToken(rawCode)
			codeHint := rawCode[:9] + "..." + rawCode[len(rawCode)-4:]
			codeID := uuid.New()
			if _, err := tx.Exec(ctx, `
				INSERT INTO redemption_codes (
					id, workspace_id, app_id, code_hash, code_hint, batch_label,
					credit_nano_usd, max_uses, expires_at, created_by
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
			`, codeID, workspaceID, appID, codeHash, codeHint, batchLabel, creditNanoUSD, maxUses, expiresAt, createdBy); err != nil {
				return fmt.Errorf("insert redemption_code: %w", err)
			}
			out = append(out, GeneratedRedemptionCode{
				ID:            codeID,
				Code:          rawCode,
				CodeHint:      codeHint,
				BatchLabel:    batchLabel,
				CreditNanoUSD: creditNanoUSD,
				MaxUses:       maxUses,
				ExpiresAt:     expiresAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ListRedemptionCodes returns admin redemption code metadata (excluding hashes/secrets).
func (l *Ledger) ListRedemptionCodes(ctx context.Context, workspaceID uuid.UUID, appID *uuid.UUID, limit int) ([]RedemptionCodeItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := l.pool.Query(ctx, `
		SELECT id, workspace_id, app_id, code_hint, batch_label, credit_nano_usd,
			max_uses, used_count, expires_at, is_active, disabled_at, created_by, created_at
		FROM redemption_codes
		WHERE workspace_id = $1
		  AND ($2::uuid IS NULL OR app_id = $2)
		ORDER BY created_at DESC
		LIMIT $3
	`, workspaceID, appID, limit)
	if err != nil {
		return nil, fmt.Errorf("list redemption codes: %w", err)
	}
	defer rows.Close()

	items := []RedemptionCodeItem{}
	for rows.Next() {
		var c RedemptionCodeItem
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.AppID, &c.CodeHint, &c.BatchLabel, &c.CreditNanoUSD,
			&c.MaxUses, &c.UsedCount, &c.ExpiresAt, &c.IsActive, &c.DisabledAt, &c.CreatedBy, &c.CreatedAt,
		); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

// SetRedemptionCodeActive enables or disables a redemption code in workspaceID.
func (l *Ledger) SetRedemptionCodeActive(ctx context.Context, workspaceID, codeID uuid.UUID, active bool) (RedemptionCodeItem, error) {
	var c RedemptionCodeItem
	err := l.pool.QueryRow(ctx, `
		UPDATE redemption_codes
		SET is_active = $3,
		    disabled_at = CASE WHEN $3 THEN NULL ELSE COALESCE(disabled_at, NOW()) END
		WHERE id = $1 AND workspace_id = $2
		RETURNING id, workspace_id, app_id, code_hint, batch_label, credit_nano_usd,
			max_uses, used_count, expires_at, is_active, disabled_at, created_by, created_at
	`, codeID, workspaceID, active).Scan(
		&c.ID, &c.WorkspaceID, &c.AppID, &c.CodeHint, &c.BatchLabel, &c.CreditNanoUSD,
		&c.MaxUses, &c.UsedCount, &c.ExpiresAt, &c.IsActive, &c.DisabledAt, &c.CreatedBy, &c.CreatedAt,
	)
	return c, err
}

// ListRedemptionHistory returns code redemption history filtered by workspace and optionally userID.
func (l *Ledger) ListRedemptionHistory(ctx context.Context, workspaceID uuid.UUID, userID *uuid.UUID, limit int) ([]RedemptionHistoryItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := l.pool.Query(ctx, `
		SELECT h.id, h.redemption_code_id, c.code_hint, c.batch_label, h.workspace_id,
			h.app_id, h.user_id, u.email, h.credit_nano_usd, h.redeemed_at
		FROM redemption_code_uses h
		JOIN redemption_codes c ON c.id = h.redemption_code_id
		JOIN users u ON u.id = h.user_id
		WHERE h.workspace_id = $1
		  AND ($2::uuid IS NULL OR h.user_id = $2)
		ORDER BY h.redeemed_at DESC
		LIMIT $3
	`, workspaceID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list redemption history: %w", err)
	}
	defer rows.Close()

	out := []RedemptionHistoryItem{}
	for rows.Next() {
		var item RedemptionHistoryItem
		if err := rows.Scan(
			&item.ID, &item.RedemptionCodeID, &item.CodeHint, &item.BatchLabel, &item.WorkspaceID,
			&item.AppID, &item.UserID, &item.UserEmail, &item.CreditNanoUSD, &item.RedeemedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// RedeemCode atomically validates, increments usage, credits the user wallet, and writes a ledger entry.
func (l *Ledger) RedeemCode(ctx context.Context, workspaceID, appID, userID uuid.UUID, rawCode string) (Wallet, int64, error) {
	normalized := strings.ToUpper(strings.TrimSpace(rawCode))
	if normalized == "" {
		return Wallet{}, 0, ErrRedeemInvalid
	}
	codeHash := crypto.HashToken(normalized)

	var (
		outWallet Wallet
		credited  int64
	)
	err := db.WithTx(ctx, l.pool, func(tx pgx.Tx) error {
		var (
			codeID     uuid.UUID
			creditAmt  int64
			maxUses    int
			usedCount  int
			expiresAt  *time.Time
			isActive   bool
			disabledAt *time.Time
		)
		err := tx.QueryRow(ctx, `
			SELECT id, credit_nano_usd, max_uses, used_count, expires_at, is_active, disabled_at
			FROM redemption_codes
			WHERE code_hash = $1 AND workspace_id = $2 AND app_id = $3
			FOR UPDATE
		`, codeHash, workspaceID, appID).Scan(&codeID, &creditAmt, &maxUses, &usedCount, &expiresAt, &isActive, &disabledAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRedeemInvalid
			}
			return fmt.Errorf("lock redemption code: %w", err)
		}

		if !isActive || disabledAt != nil || usedCount >= maxUses || (expiresAt != nil && time.Now().UTC().After(*expiresAt)) {
			return ErrRedeemInvalid
		}

		newUsed := usedCount + 1
		if _, err := tx.Exec(ctx, `
			UPDATE redemption_codes SET used_count = $2 WHERE id = $1
		`, codeID, newUsed); err != nil {
			return fmt.Errorf("increment redemption code: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO redemption_code_uses (id, redemption_code_id, workspace_id, app_id, user_id, credit_nano_usd)
			VALUES ($1,$2,$3,$4,$5,$6)
		`, uuid.New(), codeID, workspaceID, appID, userID, creditAmt); err != nil {
			return fmt.Errorf("record redemption use: %w", err)
		}

		walletID, err := EnsureWalletTx(ctx, tx, workspaceID, appID, userID)
		if err != nil {
			return err
		}

		idemKey := fmt.Sprintf("redeem:%s:%d", codeID.String(), newUsed)
		w, err := creditInTx(ctx, tx, walletID, CreditInput{
			WorkspaceID:    workspaceID,
			AppID:          appID,
			UserID:         userID,
			AmountNanoUSD:  creditAmt,
			EntryType:      "redeem",
			IdempotencyKey: idemKey,
			ReferenceType:  "redemption_code",
			ReferenceID:    codeID.String(),
		}, []byte("{}"))
		if err != nil {
			return err
		}

		outWallet = w
		credited = creditAmt
		return nil
	})
	return outWallet, credited, err
}

// ListLedger returns paginated ledger entries for a wallet in descending chronological order.
func (l *Ledger) ListLedger(ctx context.Context, walletID uuid.UUID, limit int) ([]LedgerEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := l.pool.Query(ctx, `
		SELECT id, wallet_id, workspace_id, app_id, user_id,
			entry_type, amount_nano_usd, balance_after_nano_usd,
			idempotency_key, reference_type, reference_id, metadata, created_at
		FROM ledger_entries
		WHERE wallet_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT $2
	`, walletID, limit)
	if err != nil {
		return nil, fmt.Errorf("list ledger: %w", err)
	}
	defer rows.Close()

	var entries []LedgerEntry
	for rows.Next() {
		var e LedgerEntry
		if err := rows.Scan(
			&e.ID, &e.WalletID, &e.WorkspaceID, &e.AppID, &e.UserID,
			&e.EntryType, &e.AmountNanoUSD, &e.BalanceAfterNanoUSD,
			&e.IdempotencyKey, &e.ReferenceType, &e.ReferenceID, &e.Metadata, &e.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan ledger entry: %w", err)
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// ReconcileWallet verifies that ledger_entries sum equals wallet balance and active holds sum equals reserved balance.
func (l *Ledger) ReconcileWallet(ctx context.Context, walletID uuid.UUID) error {
	var balance, reserved, ledgerSum, activeHoldSum int64
	err := l.pool.QueryRow(ctx, `
		SELECT
			w.balance_nano_usd,
			w.reserved_nano_usd,
			COALESCE((SELECT SUM(amount_nano_usd) FROM ledger_entries WHERE wallet_id = w.id), 0),
			COALESCE((SELECT SUM(reserved_nano_usd) FROM wallet_holds WHERE wallet_id = w.id AND status IN ('active','settling')), 0)
		FROM wallets w
		WHERE w.id = $1
	`, walletID).Scan(&balance, &reserved, &ledgerSum, &activeHoldSum)
	if err != nil {
		return fmt.Errorf("reconcile query: %w", err)
	}
	if balance != ledgerSum {
		return fmt.Errorf("ledger mismatch for wallet %s: balance=%d ledger_sum=%d", walletID, balance, ledgerSum)
	}
	if reserved != activeHoldSum {
		return fmt.Errorf("reserve mismatch for wallet %s: reserved=%d active_holds=%d", walletID, reserved, activeHoldSum)
	}
	return nil
}

const walletHoldColumns = `id, wallet_id, workspace_id, app_id, user_id,
	hold_type, idempotency_key, reserved_nano_usd, consumed_nano_usd,
	intended_charge_nano_usd, actual_nano_usd, undercollected_nano_usd,
	pinned_pricing, status, expires_at, settled_at, created_at, api_key_id, pending_charge_nano_usd`

func scanWalletHold(row pgx.Row) (WalletHold, error) {
	var (
		hold        WalletHold
		pinnedBytes []byte
	)
	err := row.Scan(
		&hold.ID, &hold.WalletID, &hold.WorkspaceID, &hold.AppID, &hold.UserID,
		&hold.HoldType, &hold.IdempotencyKey, &hold.ReservedNanoUSD, &hold.ConsumedNanoUSD,
		&hold.IntendedChargeNanoUSD, &hold.ActualNanoUSD, &hold.UndercollectedNanoUSD,
		&pinnedBytes, &hold.Status, &hold.ExpiresAt, &hold.SettledAt, &hold.CreatedAt,
		&hold.APIKeyID, &hold.pendingCharge,
	)
	if err == nil && len(pinnedBytes) > 0 {
		var snap PricingSnapshot
		if json.Unmarshal(pinnedBytes, &snap) == nil {
			hold.PinnedPricing = &snap
		}
	}
	return hold, err
}

func lockWalletHold(ctx context.Context, tx pgx.Tx, holdID uuid.UUID) (WalletHold, error) {
	hold, err := scanWalletHold(tx.QueryRow(ctx, `SELECT `+walletHoldColumns+` FROM wallet_holds WHERE id = $1 FOR UPDATE`, holdID))
	if errors.Is(err, pgx.ErrNoRows) {
		return WalletHold{}, ErrHoldNotFound
	}
	return hold, err
}

func sameAPIKey(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// remainingKeySpend counts reservations and actual debits on their UTC reservation day.
// The caller must own the wallet lock, including when calculating a settlement overage.
func remainingKeySpend(ctx context.Context, tx pgx.Tx, keyID, walletID uuid.UUID, createdAt time.Time, settlingID uuid.UUID) (int64, error) {
	var limit *int64
	if err := tx.QueryRow(ctx, `
		SELECT k.daily_limit_nano_usd
		FROM api_keys k JOIN wallets w ON (w.workspace_id, w.app_id, w.user_id) = (k.workspace_id, k.app_id, k.user_id)
		WHERE k.id = $1 AND w.id = $2
	`, keyID, walletID).Scan(&limit); err != nil {
		return 0, fmt.Errorf("load wallet API key limit: %w", err)
	}
	if limit == nil {
		return math.MaxInt64, nil
	}
	if *limit <= 0 {
		return 0, nil
	}

	day := createdAt.UTC().Truncate(24 * time.Hour)
	var remaining int64
	err := tx.QueryRow(ctx, `
		SELECT GREATEST(0, $5::bigint - COALESCE(SUM(CASE status
			WHEN 'settled' THEN actual_nano_usd
			ELSE reserved_nano_usd
		END), 0))::bigint
		FROM wallet_holds
		WHERE api_key_id = $1 AND created_at >= $2 AND created_at < $3 AND id <> $4
		  AND status IN ('active','settling','settled')
	`, keyID, day, day.Add(24*time.Hour), settlingID, *limit).Scan(&remaining)
	return remaining, err
}

func marshalMetadata(m map[string]any) ([]byte, error) {
	if len(m) == 0 {
		return []byte("{}"), nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("marshal metadata: %w", err)
	}
	return b, nil
}
