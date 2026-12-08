package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
)

var (
	ErrOrderNotFound      = errors.New("recharge order not found")
	ErrOrderInvalidState  = errors.New("order is not in required state")
	ErrPackageNotFound    = errors.New("credit package not found")
	ErrAccountNotFound    = errors.New("payment account not found")
	ErrInvalidSignature   = errors.New("invalid webhook signature")
)

// CreditPackage defines a purchasable credit pack scoped to a workspace + app.
type CreditPackage struct {
	ID            uuid.UUID `json:"id"`
	WorkspaceID   uuid.UUID `json:"workspace_id"`
	AppID         uuid.UUID `json:"app_id"`
	Name          string    `json:"name"`
	CreditNanoUSD int64     `json:"credit_nano_usd"`
	PriceMinor    int64     `json:"price_minor"`
	Currency      string    `json:"currency"`
	IsActive      bool      `json:"is_active"`
	CreatedAt     time.Time `json:"created_at"`
}

// PaymentAccount represents a workspace-isolated payment processor configuration.
type PaymentAccount struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	Provider    string    `json:"provider"`
	Name        string    `json:"name"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

// RechargeOrder tracks a user's credit purchase lifecycle.
type RechargeOrder struct {
	ID               uuid.UUID  `json:"id"`
	WorkspaceID      uuid.UUID  `json:"workspace_id"`
	AppID            uuid.UUID  `json:"app_id"`
	UserID           uuid.UUID  `json:"user_id"`
	PackageID        *uuid.UUID `json:"package_id,omitempty"`
	PaymentAccountID *uuid.UUID `json:"payment_account_id,omitempty"`
	Provider         string     `json:"provider"`
	CreditNanoUSD    int64      `json:"credit_nano_usd"`
	PriceMinor       int64      `json:"price_minor"`
	Currency         string     `json:"currency"`
	Status           string     `json:"status"`
	ExternalOrderID  string     `json:"external_order_id"`
	PaidAt           *time.Time `json:"paid_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

// Service manages credit packages, workspace-isolated payment accounts, orders, webhooks, and refunds.
type Service struct {
	pool      *pgxpool.Pool
	ledger    *billing.Ledger
	masterKey []byte
}

// NewService creates a payment Service.
func NewService(pool *pgxpool.Pool, ledger *billing.Ledger, masterKey []byte) *Service {
	return &Service{
		pool:      pool,
		ledger:    ledger,
		masterKey: masterKey,
	}
}

// CreatePackage creates a purchasable credit package.
func (s *Service) CreatePackage(ctx context.Context, wsID, appID uuid.UUID, name string, creditNanoUSD, priceMinor int64, currency string) (CreditPackage, error) {
	if strings.TrimSpace(name) == "" || creditNanoUSD <= 0 || priceMinor <= 0 {
		return CreditPackage{}, errors.New("valid name, credit_nano_usd, and price_minor are required")
	}
	if currency == "" {
		currency = "USD"
	}
	var pkg CreditPackage
	err := s.pool.QueryRow(ctx, `
		INSERT INTO credit_packages (id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, created_at
	`, uuid.New(), wsID, appID, strings.TrimSpace(name), creditNanoUSD, priceMinor, strings.ToUpper(currency)).Scan(
		&pkg.ID, &pkg.WorkspaceID, &pkg.AppID, &pkg.Name, &pkg.CreditNanoUSD,
		&pkg.PriceMinor, &pkg.Currency, &pkg.IsActive, &pkg.CreatedAt,
	)
	return pkg, err
}

// ListPackages returns active packages for workspace + app.
func (s *Service) ListPackages(ctx context.Context, wsID, appID uuid.UUID) ([]CreditPackage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, created_at
		FROM credit_packages
		WHERE workspace_id = $1 AND app_id = $2 AND is_active = true
		ORDER BY price_minor ASC
	`, wsID, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []CreditPackage{}
	for rows.Next() {
		var p CreditPackage
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.AppID, &p.Name, &p.CreditNanoUSD, &p.PriceMinor, &p.Currency, &p.IsActive, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreatePaymentAccount stores a workspace-scoped payment provider configuration encrypted with AES-256-GCM.
func (s *Service) CreatePaymentAccount(ctx context.Context, wsID uuid.UUID, provider, name string, config map[string]any) (PaymentAccount, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider != "stripe" && provider != "wechat" && provider != "manual" {
		return PaymentAccount{}, errors.New("provider must be stripe, wechat, or manual")
	}
	if strings.TrimSpace(name) == "" {
		name = provider + "-default"
	}
	cfgBytes, err := json.Marshal(config)
	if err != nil {
		return PaymentAccount{}, err
	}
	acctID := uuid.New()
	ct, nonce, err := crypto.EncryptAESGCM(s.masterKey, cfgBytes, accountAAD(wsID, acctID))
	if err != nil {
		return PaymentAccount{}, fmt.Errorf("encrypt payment config: %w", err)
	}

	var out PaymentAccount
	err = s.pool.QueryRow(ctx, `
		INSERT INTO payment_accounts (id, workspace_id, provider, name, encrypted_config, nonce)
		VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING id, workspace_id, provider, name, is_active, created_at
	`, acctID, wsID, provider, name, ct, nonce).Scan(
		&out.ID, &out.WorkspaceID, &out.Provider, &out.Name, &out.IsActive, &out.CreatedAt,
	)
	return out, err
}

// ListPaymentAccounts returns payment accounts for a workspace without exposing decrypted secrets.
func (s *Service) ListPaymentAccounts(ctx context.Context, wsID uuid.UUID) ([]PaymentAccount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, provider, name, is_active, created_at
		FROM payment_accounts
		WHERE workspace_id = $1
		ORDER BY created_at DESC
	`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PaymentAccount{}
	for rows.Next() {
		var a PaymentAccount
		if err := rows.Scan(&a.ID, &a.WorkspaceID, &a.Provider, &a.Name, &a.IsActive, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateOrder creates a pending recharge order for a package.
func (s *Service) CreateOrder(ctx context.Context, wsID, appID, userID, packageID uuid.UUID, paymentAccountID *uuid.UUID, provider string) (RechargeOrder, error) {
	var pkg CreditPackage
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, created_at
		FROM credit_packages
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND is_active = true
	`, packageID, wsID, appID).Scan(
		&pkg.ID, &pkg.WorkspaceID, &pkg.AppID, &pkg.Name, &pkg.CreditNanoUSD,
		&pkg.PriceMinor, &pkg.Currency, &pkg.IsActive, &pkg.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RechargeOrder{}, ErrPackageNotFound
		}
		return RechargeOrder{}, err
	}
	if provider == "" {
		provider = "manual"
	}

	var order RechargeOrder
	err = s.pool.QueryRow(ctx, `
		INSERT INTO recharge_orders (
			id, workspace_id, app_id, user_id, package_id, payment_account_id,
			provider, credit_nano_usd, price_minor, currency, status
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending')
		RETURNING id, workspace_id, app_id, user_id, package_id, payment_account_id,
			provider, credit_nano_usd, price_minor, currency, status, external_order_id, paid_at, created_at
	`, uuid.New(), wsID, appID, userID, pkg.ID, paymentAccountID,
		provider, pkg.CreditNanoUSD, pkg.PriceMinor, pkg.Currency,
	).Scan(
		&order.ID, &order.WorkspaceID, &order.AppID, &order.UserID, &order.PackageID, &order.PaymentAccountID,
		&order.Provider, &order.CreditNanoUSD, &order.PriceMinor, &order.Currency, &order.Status,
		&order.ExternalOrderID, &order.PaidAt, &order.CreatedAt,
	)
	return order, err
}

// ListOrders returns recharge orders scoped by workspace/app and optionally userID.
func (s *Service) ListOrders(ctx context.Context, wsID uuid.UUID, appID, userID *uuid.UUID) ([]RechargeOrder, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, app_id, user_id, package_id, payment_account_id,
			provider, credit_nano_usd, price_minor, currency, status, external_order_id, paid_at, created_at
		FROM recharge_orders
		WHERE workspace_id = $1
		  AND ($2::uuid IS NULL OR app_id = $2)
		  AND ($3::uuid IS NULL OR user_id = $3)
		ORDER BY created_at DESC
		LIMIT 200
	`, wsID, appID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []RechargeOrder{}
	for rows.Next() {
		var o RechargeOrder
		if err := rows.Scan(
			&o.ID, &o.WorkspaceID, &o.AppID, &o.UserID, &o.PackageID, &o.PaymentAccountID,
			&o.Provider, &o.CreditNanoUSD, &o.PriceMinor, &o.Currency, &o.Status,
			&o.ExternalOrderID, &o.PaidAt, &o.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// MarkOrderPaid atomically deduplicates payment events, marks the order paid, and credits the wallet.
func (s *Service) MarkOrderPaid(ctx context.Context, orderID uuid.UUID, paymentAccountID *uuid.UUID, provider, externalEventID string, payload []byte) (RechargeOrder, error) {
	var order RechargeOrder
	if len(payload) == 0 {
		payload = []byte("{}")
	}

	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if paymentAccountID != nil && externalEventID != "" {
			tag, err := tx.Exec(ctx, `
				INSERT INTO payment_events (id, payment_account_id, provider, external_event_id, order_id, payload)
				VALUES ($1,$2,$3,$4,$5,$6)
				ON CONFLICT (payment_account_id, provider, external_event_id) DO NOTHING
			`, uuid.New(), *paymentAccountID, provider, externalEventID, orderID, payload)
			if err != nil {
				return fmt.Errorf("record payment event: %w", err)
			}
			if tag.RowsAffected() == 0 {
				// Duplicate webhook: load order and return idempotently.
				return scanOrderTx(ctx, tx, orderID, &order)
			}
		}

		if err := tx.QueryRow(ctx, `
			SELECT id, workspace_id, app_id, user_id, package_id, payment_account_id,
				provider, credit_nano_usd, price_minor, currency, status, external_order_id, paid_at, created_at
			FROM recharge_orders
			WHERE id = $1
			FOR UPDATE
		`, orderID).Scan(
			&order.ID, &order.WorkspaceID, &order.AppID, &order.UserID, &order.PackageID, &order.PaymentAccountID,
			&order.Provider, &order.CreditNanoUSD, &order.PriceMinor, &order.Currency, &order.Status,
			&order.ExternalOrderID, &order.PaidAt, &order.CreatedAt,
		); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrOrderNotFound
			}
			return err
		}

		if order.Status == "paid" {
			return nil
		}
		if order.Status != "pending" {
			return ErrOrderInvalidState
		}

		if err := tx.QueryRow(ctx, `
			UPDATE recharge_orders
			SET status = 'paid',
				paid_at = NOW(),
				external_order_id = COALESCE(NULLIF($2, ''), external_order_id)
			WHERE id = $1
			RETURNING status, external_order_id, paid_at
		`, order.ID, externalEventID).Scan(&order.Status, &order.ExternalOrderID, &order.PaidAt); err != nil {
			return fmt.Errorf("mark order paid: %w", err)
		}

		_, err := billing.ApplyBalanceTx(ctx, tx, billing.CreditInput{
			WorkspaceID:    order.WorkspaceID,
			AppID:          order.AppID,
			UserID:         order.UserID,
			AmountNanoUSD:  order.CreditNanoUSD,
			EntryType:      "recharge",
			IdempotencyKey: "recharge:" + order.ID.String(),
			ReferenceType:  "recharge_order",
			ReferenceID:    order.ID.String(),
		})
		return err
	})
	return order, err
}

// RefundOrder atomically refunds a paid order, reversing credits (negative balance allowed for audit).
func (s *Service) RefundOrder(ctx context.Context, orderID uuid.UUID) (RechargeOrder, error) {
	var order RechargeOrder
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT id, workspace_id, app_id, user_id, package_id, payment_account_id,
				provider, credit_nano_usd, price_minor, currency, status, external_order_id, paid_at, created_at
			FROM recharge_orders
			WHERE id = $1
			FOR UPDATE
		`, orderID).Scan(
			&order.ID, &order.WorkspaceID, &order.AppID, &order.UserID, &order.PackageID, &order.PaymentAccountID,
			&order.Provider, &order.CreditNanoUSD, &order.PriceMinor, &order.Currency, &order.Status,
			&order.ExternalOrderID, &order.PaidAt, &order.CreatedAt,
		); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrOrderNotFound
			}
			return err
		}

		if order.Status == "refunded" {
			return nil
		}
		if order.Status != "paid" {
			return ErrOrderInvalidState
		}

		if _, err := tx.Exec(ctx, `UPDATE recharge_orders SET status = 'refunded' WHERE id = $1`, order.ID); err != nil {
			return err
		}
		order.Status = "refunded"

		_, err := billing.ApplyBalanceTx(ctx, tx, billing.CreditInput{
			WorkspaceID:    order.WorkspaceID,
			AppID:          order.AppID,
			UserID:         order.UserID,
			AmountNanoUSD:  -order.CreditNanoUSD,
			EntryType:      "refund",
			IdempotencyKey: "refund:" + order.ID.String(),
			ReferenceType:  "recharge_order",
			ReferenceID:    order.ID.String(),
		})
		return err
	})
	return order, err
}

// DecryptPaymentAccountConfig loads and decrypts a workspace payment account's JSON configuration.
func (s *Service) DecryptPaymentAccountConfig(ctx context.Context, accountID uuid.UUID) (uuid.UUID, string, map[string]any, error) {
	var (
		wsID     uuid.UUID
		provider string
		enc      []byte
		nonce    []byte
		isActive bool
	)
	err := s.pool.QueryRow(ctx, `
		SELECT workspace_id, provider, encrypted_config, nonce, is_active
		FROM payment_accounts WHERE id = $1
	`, accountID).Scan(&wsID, &provider, &enc, &nonce, &isActive)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", nil, ErrAccountNotFound
		}
		return uuid.Nil, "", nil, err
	}
	if !isActive {
		return uuid.Nil, "", nil, ErrAccountNotFound
	}
	plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(wsID, accountID))
	if err != nil {
		return uuid.Nil, "", nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return uuid.Nil, "", nil, err
	}
	return wsID, provider, cfg, nil
}

// VerifyStripeSignature validates a Stripe-Signature header (`t=...,v1=...`) within a 5-minute tolerance.
func VerifyStripeSignature(sigHeader string, body []byte, secret string, now time.Time) error {
	if secret == "" || sigHeader == "" {
		return ErrInvalidSignature
	}
	var (
		tsStr string
		v1s   []string
	)
	for _, part := range strings.Split(sigHeader, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			tsStr = kv[1]
		case "v1":
			v1s = append(v1s, kv[1])
		}
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || len(v1s) == 0 {
		return ErrInvalidSignature
	}
	diff := now.Unix() - ts
	if diff < -300 || diff > 300 {
		return ErrInvalidSignature
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(tsStr))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := mac.Sum(nil)

	for _, candHex := range v1s {
		cand, err := hex.DecodeString(candHex)
		if err == nil && hmac.Equal(cand, expected) {
			return nil
		}
	}
	return ErrInvalidSignature
}

func scanOrderTx(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, order *RechargeOrder) error {
	return tx.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, user_id, package_id, payment_account_id,
			provider, credit_nano_usd, price_minor, currency, status, external_order_id, paid_at, created_at
		FROM recharge_orders WHERE id = $1
	`, orderID).Scan(
		&order.ID, &order.WorkspaceID, &order.AppID, &order.UserID, &order.PackageID, &order.PaymentAccountID,
		&order.Provider, &order.CreditNanoUSD, &order.PriceMinor, &order.Currency, &order.Status,
		&order.ExternalOrderID, &order.PaidAt, &order.CreatedAt,
	)
}

func accountAAD(wsID, acctID uuid.UUID) []byte {
	return []byte(wsID.String() + ":" + acctID.String())
}
