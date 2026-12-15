package payment

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	ErrOrderNotFound       = errors.New("recharge order not found")
	ErrOrderInvalidState   = errors.New("order is not in required state")
	ErrOrderAlreadyPaid    = errors.New("order has already been paid")
	ErrPackageNotFound     = errors.New("credit package not found")
	ErrPackageArchived     = errors.New("archived credit package cannot be edited")
	ErrAccountNotFound     = errors.New("payment account not found")
	ErrAccountDisabled     = errors.New("payment channel is disabled or not configured")
	ErrInvalidSignature    = errors.New("invalid webhook signature")
	ErrIdempotencyConflict = errors.New("idempotency key reused with different parameters")
	ErrAmountMismatch      = errors.New("payment amount does not match order")
	ErrCurrencyMismatch    = errors.New("payment currency does not match order")
	ErrMerchantMismatch    = errors.New("payment merchant or workspace does not match order")
	ErrRefundNotFound      = errors.New("payment refund not found")
	ErrRefundInProgress    = errors.New("another refund is already in progress for this order")
	ErrRefundPending       = errors.New("refund is pending confirmation from payment provider")
	ErrRefundExhausted     = errors.New("no refundable amount remaining on order")
)

const defaultOrderExpiryTTL = 30 * time.Minute

// CreditPackage defines a purchasable credit pack scoped to a workspace + app.
type CreditPackage struct {
	ID            uuid.UUID  `json:"id"`
	WorkspaceID   uuid.UUID  `json:"workspace_id"`
	AppID         uuid.UUID  `json:"app_id"`
	Name          string     `json:"name"`
	CreditNanoUSD int64      `json:"credit_nano_usd"`
	PriceMinor    int64      `json:"price_minor"`
	Currency      string     `json:"currency"`
	IsActive      bool       `json:"is_active"`
	ArchivedAt    *time.Time `json:"archived_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// UpdatePackageInput defines mutable fields for an unarchived credit package.
type UpdatePackageInput struct {
	Name          *string `json:"name"`
	CreditNanoUSD *int64  `json:"credit_nano_usd"`
	PriceMinor    *int64  `json:"price_minor"`
	Currency      *string `json:"currency"`
	IsActive      *bool   `json:"is_active"`
}

// PaymentAccount represents a workspace-isolated payment processor configuration.
type PaymentAccount struct {
	ID               uuid.UUID       `json:"id"`
	WorkspaceID      uuid.UUID       `json:"workspace_id"`
	WebhookAccountID string          `json:"webhook_account_id"`
	Provider         string          `json:"provider"`
	Name             string          `json:"name"`
	MerchantID       string          `json:"merchant_id"`
	Status           string          `json:"status"`
	IsActive         bool            `json:"is_active"`
	PublicConfig     json.RawMessage `json:"public_config,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// PaymentMethodSummary exposes enabled workspace payment channels to end users without secrets.
type PaymentMethodSummary struct {
	AccountID  uuid.UUID `json:"account_id"`
	Provider   string    `json:"provider"`
	Name       string    `json:"name"`
	MerchantID string    `json:"merchant_id,omitempty"`
	Currency   string    `json:"currency,omitempty"`
}

// RechargeOrder tracks a user's credit purchase lifecycle.
type RechargeOrder struct {
	ID                uuid.UUID       `json:"id"`
	OrderNo           string          `json:"order_no"`
	WorkspaceID       uuid.UUID       `json:"workspace_id"`
	AppID             uuid.UUID       `json:"app_id"`
	UserID            uuid.UUID       `json:"user_id"`
	PackageID         *uuid.UUID      `json:"package_id,omitempty"`
	PaymentAccountID  *uuid.UUID      `json:"payment_account_id,omitempty"`
	Provider          string          `json:"provider"`
	MerchantID        string          `json:"merchant_id,omitempty"`
	PackageSnapshot   json.RawMessage `json:"package_snapshot,omitempty"`
	CreditNanoUSD     int64           `json:"credit_nano_usd"`
	PriceMinor        int64           `json:"price_minor"`
	Currency          string          `json:"currency"`
	Status            string          `json:"status"`
	ExternalOrderID   string          `json:"external_order_id"`
	CheckoutSessionID string          `json:"checkout_session_id,omitempty"`
	PaymentIntentID   string          `json:"payment_intent_id,omitempty"`
	CheckoutURL       string          `json:"checkout_url,omitempty"`
	RefundedMinor     int64           `json:"refunded_minor"`
	RefundStatus      string          `json:"refund_status"`
	RefundError       string          `json:"refund_error,omitempty"`
	ExpiresAt         *time.Time      `json:"expires_at,omitempty"`
	PaidAt            *time.Time      `json:"paid_at,omitempty"`
	CancelledAt       *time.Time      `json:"cancelled_at,omitempty"`
	RefundedAt        *time.Time      `json:"refunded_at,omitempty"`
	Metadata          json.RawMessage `json:"metadata,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

// CheckoutInput configures an online or manual credit-package checkout.
type CheckoutInput struct {
	WorkspaceID      uuid.UUID
	AppID            uuid.UUID
	UserID           uuid.UUID
	PackageID        uuid.UUID
	PaymentAccountID *uuid.UUID
	Provider         string
	IdempotencyKey   string
	ReturnPath       string
}

// CheckoutResult returns the created/reused order along with redirect or QR instructions.
type CheckoutResult struct {
	Order             RechargeOrder `json:"order"`
	Provider          string        `json:"provider"`
	CheckoutURL       string        `json:"checkout_url,omitempty"`
	QRCodeURL         string        `json:"qr_code_url,omitempty"`
	CheckoutSessionID string        `json:"checkout_session_id,omitempty"`
}

// Service manages credit packages, workspace-isolated payment accounts, orders, webhooks, and refunds.
type Service struct {
	pool               *pgxpool.Pool
	ledger             *billing.Ledger
	masterKey          []byte
	httpClient         *http.Client
	publicOrigin       string
	afterRefundConfirm func() error
}

// NewService creates a payment Service.
func NewService(pool *pgxpool.Pool, ledger *billing.Ledger, masterKey []byte) *Service {
	return &Service{
		pool:         pool,
		ledger:       ledger,
		masterKey:    masterKey,
		httpClient:   &http.Client{Timeout: defaultProviderTimeout},
		publicOrigin: "http://127.0.0.1:8080",
	}
}

// SetHTTPClient overrides the outbound HTTP client (e.g. for local sandbox/test servers).
func (s *Service) SetHTTPClient(client *http.Client) {
	if client != nil {
		s.httpClient = client
	}
}

// SetPublicOrigin sets the canonical origin used for checkout return URLs and webhook URLs.
func (s *Service) SetPublicOrigin(origin string) {
	if trimmed := strings.TrimRight(strings.TrimSpace(origin), "/"); trimmed != "" {
		s.publicOrigin = trimmed
	}
}

// SetAfterRefundProviderHook registers an optional test hook called after a refund provider call succeeds before local confirmation.
func (s *Service) SetAfterRefundProviderHook(fn func() error) {
	s.afterRefundConfirm = fn
}

func (s *Service) client() *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return &http.Client{Timeout: defaultProviderTimeout}
}

func normalizeBillingCurrency(raw string) (string, error) {
	cur := strings.ToUpper(strings.TrimSpace(raw))
	if cur == "" {
		cur = "USD"
	}
	if cur != "USD" && cur != "CNY" {
		return "", errors.New("currency must be USD or CNY")
	}
	return cur, nil
}

// CreatePackage creates a purchasable credit package.
func (s *Service) CreatePackage(ctx context.Context, wsID, appID uuid.UUID, name string, creditNanoUSD, priceMinor int64, currency string) (CreditPackage, error) {
	if strings.TrimSpace(name) == "" || creditNanoUSD <= 0 || priceMinor <= 0 {
		return CreditPackage{}, errors.New("valid name, credit_nano_usd, and price_minor are required")
	}
	currency, err := normalizeBillingCurrency(currency)
	if err != nil {
		return CreditPackage{}, err
	}
	var pkg CreditPackage
	err = s.pool.QueryRow(ctx, `
		INSERT INTO credit_packages (id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		RETURNING id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, archived_at, created_at, updated_at
	`, uuid.New(), wsID, appID, strings.TrimSpace(name), creditNanoUSD, priceMinor, strings.ToUpper(currency)).Scan(
		&pkg.ID, &pkg.WorkspaceID, &pkg.AppID, &pkg.Name, &pkg.CreditNanoUSD,
		&pkg.PriceMinor, &pkg.Currency, &pkg.IsActive, &pkg.ArchivedAt, &pkg.CreatedAt, &pkg.UpdatedAt,
	)
	return pkg, err
}

// ListPackages returns active (unarchived) packages for workspace + app.
func (s *Service) ListPackages(ctx context.Context, wsID, appID uuid.UUID) ([]CreditPackage, error) {
	return s.ListPackagesWithFilter(ctx, wsID, appID, false)
}

// ListPackagesWithFilter lists packages for workspace + app, optionally including archived packages.
func (s *Service) ListPackagesWithFilter(ctx context.Context, wsID, appID uuid.UUID, includeArchived bool) ([]CreditPackage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, archived_at, created_at, updated_at
		FROM credit_packages
		WHERE workspace_id = $1
		  AND ($2::uuid IS NULL OR app_id = $2)
		  AND ($3::boolean OR (is_active = true AND archived_at IS NULL))
		ORDER BY archived_at IS NOT NULL ASC, price_minor ASC, created_at DESC
	`, wsID, nullUUIDIfNil(appID), includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []CreditPackage{}
	for rows.Next() {
		var p CreditPackage
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.AppID, &p.Name, &p.CreditNanoUSD, &p.PriceMinor, &p.Currency, &p.IsActive, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func nullUUIDIfNil(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

// UpdatePackage modifies an unarchived credit package without mutating historical order snapshots.
func (s *Service) UpdatePackage(ctx context.Context, wsID, pkgID uuid.UUID, in UpdatePackageInput) (CreditPackage, error) {
	var cur CreditPackage
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, archived_at, created_at, updated_at
		FROM credit_packages
		WHERE id = $1 AND workspace_id = $2
	`, pkgID, wsID).Scan(
		&cur.ID, &cur.WorkspaceID, &cur.AppID, &cur.Name, &cur.CreditNanoUSD,
		&cur.PriceMinor, &cur.Currency, &cur.IsActive, &cur.ArchivedAt, &cur.CreatedAt, &cur.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CreditPackage{}, ErrPackageNotFound
		}
		return CreditPackage{}, err
	}
	if cur.ArchivedAt != nil {
		return CreditPackage{}, ErrPackageArchived
	}
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			return CreditPackage{}, errors.New("name cannot be empty")
		}
		cur.Name = trimmed
	}
	if in.CreditNanoUSD != nil {
		if *in.CreditNanoUSD <= 0 {
			return CreditPackage{}, errors.New("credit_nano_usd must be positive")
		}
		cur.CreditNanoUSD = *in.CreditNanoUSD
	}
	if in.PriceMinor != nil {
		if *in.PriceMinor <= 0 {
			return CreditPackage{}, errors.New("price_minor must be positive")
		}
		cur.PriceMinor = *in.PriceMinor
	}
	if in.Currency != nil {
		trimmed, err := normalizeBillingCurrency(*in.Currency)
		if err != nil {
			return CreditPackage{}, err
		}
		cur.Currency = trimmed
	}
	if in.IsActive != nil {
		cur.IsActive = *in.IsActive
	}

	err = s.pool.QueryRow(ctx, `
		UPDATE credit_packages
		SET name = $3,
		    credit_nano_usd = $4,
		    price_minor = $5,
		    currency = $6,
		    is_active = $7,
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND archived_at IS NULL
		RETURNING id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, archived_at, created_at, updated_at
	`, pkgID, wsID, cur.Name, cur.CreditNanoUSD, cur.PriceMinor, cur.Currency, cur.IsActive).Scan(
		&cur.ID, &cur.WorkspaceID, &cur.AppID, &cur.Name, &cur.CreditNanoUSD,
		&cur.PriceMinor, &cur.Currency, &cur.IsActive, &cur.ArchivedAt, &cur.CreatedAt, &cur.UpdatedAt,
	)
	return cur, err
}

// ArchivePackage soft-archives a package so it disappears from checkout catalogs while preserving historical order records.
func (s *Service) ArchivePackage(ctx context.Context, wsID, pkgID uuid.UUID) (CreditPackage, error) {
	var cur CreditPackage
	err := s.pool.QueryRow(ctx, `
		UPDATE credit_packages
		SET is_active = false,
		    archived_at = COALESCE(archived_at, NOW()),
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
		RETURNING id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, archived_at, created_at, updated_at
	`, pkgID, wsID).Scan(
		&cur.ID, &cur.WorkspaceID, &cur.AppID, &cur.Name, &cur.CreditNanoUSD,
		&cur.PriceMinor, &cur.Currency, &cur.IsActive, &cur.ArchivedAt, &cur.CreatedAt, &cur.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CreditPackage{}, ErrPackageNotFound
		}
		return CreditPackage{}, err
	}
	return cur, nil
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
	if config == nil {
		config = map[string]any{}
	}

	merchantID, err := s.resolveMerchantID(ctx, provider, config)
	if err != nil {
		return PaymentAccount{}, err
	}
	if merchantID != "" {
		config["merchant_id"] = merchantID
	}

	cfgBytes, err := json.Marshal(config)
	if err != nil {
		return PaymentAccount{}, err
	}
	pubCfgBytes, err := json.Marshal(buildPublicConfig(provider, merchantID, config))
	if err != nil {
		return PaymentAccount{}, err
	}

	acctID := uuid.New()
	webhookID := acctID.String()
	ct, nonce, err := crypto.EncryptAESGCM(s.masterKey, cfgBytes, accountAAD(wsID, acctID))
	if err != nil {
		return PaymentAccount{}, fmt.Errorf("encrypt payment config: %w", err)
	}

	var out PaymentAccount
	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var existingWebhookID string
		err := tx.QueryRow(ctx, `
			SELECT webhook_account_id
			FROM payment_accounts
			WHERE workspace_id = $1 AND provider = $2 AND is_active = true
			  AND ($3 = '' OR merchant_id = $3)
			ORDER BY created_at DESC
			LIMIT 1
		`, wsID, provider, merchantID).Scan(&existingWebhookID)
		if err == nil && existingWebhookID != "" {
			webhookID = existingWebhookID
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if _, err := tx.Exec(ctx, `
			UPDATE payment_accounts
			SET is_active = false, status = 'retired', updated_at = NOW()
			WHERE workspace_id = $1 AND provider = $2 AND status = 'active'
			  AND ($3 = '' OR merchant_id = $3)
		`, wsID, provider, merchantID); err != nil {
			return err
		}

		return tx.QueryRow(ctx, `
			INSERT INTO payment_accounts (
				id, workspace_id, webhook_account_id, provider, name, merchant_id,
				status, public_config, encrypted_config, nonce, is_active
			) VALUES ($1,$2,$3,$4,$5,$6,'active',$7,$8,$9,true)
			RETURNING id, workspace_id, webhook_account_id, provider, name, merchant_id,
				status, is_active, public_config, created_at, updated_at
		`, acctID, wsID, webhookID, provider, strings.TrimSpace(name), merchantID, pubCfgBytes, ct, nonce).Scan(
			&out.ID, &out.WorkspaceID, &out.WebhookAccountID, &out.Provider, &out.Name,
			&out.MerchantID, &out.Status, &out.IsActive, &out.PublicConfig, &out.CreatedAt, &out.UpdatedAt,
		)
	})
	return out, err
}

// UpdatePaymentAccount toggles enable/disable status or rotates credentials (creating a new revision while preserving webhook routing).
func (s *Service) UpdatePaymentAccount(ctx context.Context, wsID, accountID uuid.UUID, name *string, isActive *bool, config map[string]any) (PaymentAccount, error) {
	var (
		existing      PaymentAccount
		enc, nonce    []byte
		currentCfgMap map[string]any
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
		FROM payment_accounts
		WHERE id = $1 AND workspace_id = $2
	`, accountID, wsID).Scan(
		&existing.ID, &existing.WorkspaceID, &existing.WebhookAccountID, &existing.Provider, &existing.Name,
		&existing.MerchantID, &existing.Status, &existing.IsActive, &existing.PublicConfig,
		&enc, &nonce, &existing.CreatedAt, &existing.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PaymentAccount{}, ErrAccountNotFound
		}
		return PaymentAccount{}, err
	}

	if len(config) > 0 {
		plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(wsID, accountID))
		if err != nil {
			return PaymentAccount{}, err
		}
		if err := json.Unmarshal(plain, &currentCfgMap); err != nil {
			currentCfgMap = map[string]any{}
		}
		for k, v := range config {
			currentCfgMap[k] = v
		}
		merchantID, err := s.resolveMerchantID(ctx, existing.Provider, currentCfgMap)
		if err != nil {
			return PaymentAccount{}, err
		}
		if existing.MerchantID != "" && merchantID != "" && existing.MerchantID != merchantID {
			return PaymentAccount{}, ErrMerchantMismatch
		}
		if merchantID == "" {
			merchantID = existing.MerchantID
		}
		if merchantID != "" {
			currentCfgMap["merchant_id"] = merchantID
		}
		newName := existing.Name
		if name != nil && strings.TrimSpace(*name) != "" {
			newName = strings.TrimSpace(*name)
		}
		active := existing.IsActive
		if isActive != nil {
			active = *isActive
		}
		status := "disabled"
		if active {
			status = "active"
		}
		cfgBytes, err := json.Marshal(currentCfgMap)
		if err != nil {
			return PaymentAccount{}, err
		}
		pubBytes, err := json.Marshal(buildPublicConfig(existing.Provider, merchantID, currentCfgMap))
		if err != nil {
			return PaymentAccount{}, err
		}
		newID := uuid.New()
		ct, newNonce, err := crypto.EncryptAESGCM(s.masterKey, cfgBytes, accountAAD(wsID, newID))
		if err != nil {
			return PaymentAccount{}, err
		}
		var out PaymentAccount
		err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				UPDATE payment_accounts
				SET is_active = false, status = 'retired', updated_at = NOW()
				WHERE id = $1 AND workspace_id = $2
			`, accountID, wsID); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `
				INSERT INTO payment_accounts (
					id, workspace_id, webhook_account_id, provider, name, merchant_id,
					status, public_config, encrypted_config, nonce, is_active
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
				RETURNING id, workspace_id, webhook_account_id, provider, name, merchant_id,
					status, is_active, public_config, created_at, updated_at
			`, newID, wsID, existing.WebhookAccountID, existing.Provider, newName, merchantID,
				status, pubBytes, ct, newNonce, active).Scan(
				&out.ID, &out.WorkspaceID, &out.WebhookAccountID, &out.Provider, &out.Name,
				&out.MerchantID, &out.Status, &out.IsActive, &out.PublicConfig, &out.CreatedAt, &out.UpdatedAt,
			)
		})
		return out, err
	}

	var statusPtr *string
	if isActive != nil {
		st := "disabled"
		if *isActive {
			st = "active"
		}
		statusPtr = &st
	}
	var out PaymentAccount
	err = s.pool.QueryRow(ctx, `
		UPDATE payment_accounts
		SET
			name = COALESCE(NULLIF(TRIM($3), ''), name),
			is_active = COALESCE($4, is_active),
			status = COALESCE($5, status),
			updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
		RETURNING id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, created_at, updated_at
	`, accountID, wsID, name, isActive, statusPtr).Scan(
		&out.ID, &out.WorkspaceID, &out.WebhookAccountID, &out.Provider, &out.Name,
		&out.MerchantID, &out.Status, &out.IsActive, &out.PublicConfig, &out.CreatedAt, &out.UpdatedAt,
	)
	return out, err
}

// ListPaymentAccounts returns payment accounts for a workspace without exposing decrypted secrets.
func (s *Service) ListPaymentAccounts(ctx context.Context, wsID uuid.UUID) ([]PaymentAccount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, created_at, updated_at
		FROM payment_accounts
		WHERE workspace_id = $1 AND status <> 'retired'
		ORDER BY created_at DESC
	`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PaymentAccount{}
	for rows.Next() {
		var a PaymentAccount
		if err := rows.Scan(
			&a.ID, &a.WorkspaceID, &a.WebhookAccountID, &a.Provider, &a.Name, &a.MerchantID,
			&a.Status, &a.IsActive, &a.PublicConfig, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListEnabledMethods returns currently active workspace payment methods without exposing secrets.
func (s *Service) ListEnabledMethods(ctx context.Context, wsID uuid.UUID) ([]PaymentMethodSummary, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (provider) id, provider, name, merchant_id, COALESCE(public_config->>'currency', '')
		FROM payment_accounts
		WHERE workspace_id = $1 AND is_active = true AND status = 'active'
		ORDER BY provider, created_at DESC
	`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PaymentMethodSummary{}
	for rows.Next() {
		var m PaymentMethodSummary
		if err := rows.Scan(&m.AccountID, &m.Provider, &m.Name, &m.MerchantID, &m.Currency); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// CreateOrder creates a pending recharge order for a package (kept compatible for existing callers).
func (s *Service) CreateOrder(ctx context.Context, wsID, appID, userID, packageID uuid.UUID, paymentAccountID *uuid.UUID, provider string) (RechargeOrder, error) {
	pkg, err := s.loadActivePackage(ctx, wsID, appID, packageID)
	if err != nil {
		return RechargeOrder{}, err
	}
	if strings.TrimSpace(provider) == "" {
		provider = "manual"
	} else {
		provider = strings.ToLower(strings.TrimSpace(provider))
	}

	var merchantID string
	if paymentAccountID != nil {
		acct, err := s.loadAccountRow(ctx, *paymentAccountID)
		if err != nil || acct.WorkspaceID != wsID {
			return RechargeOrder{}, ErrAccountNotFound
		}
		if !acct.IsActive || acct.Status != "active" {
			return RechargeOrder{}, ErrAccountDisabled
		}
		merchantID = acct.MerchantID
		provider = acct.Provider
	}

	return s.insertPendingOrder(ctx, wsID, appID, userID, pkg, paymentAccountID, provider, merchantID, "")
}

// CreateCheckout initiates a real Stripe Checkout Session, WeChat Pay v3 Native QR order, or explicit Manual order.
func (s *Service) CreateCheckout(ctx context.Context, in CheckoutInput) (CheckoutResult, error) {
	pkg, err := s.loadActivePackage(ctx, in.WorkspaceID, in.AppID, in.PackageID)
	if err != nil {
		return CheckoutResult{}, err
	}

	idemKey := strings.TrimSpace(in.IdempotencyKey)
	requestedProvider := strings.ToLower(strings.TrimSpace(in.Provider))

	var acct PaymentAccount
	var cfg map[string]any
	if in.PaymentAccountID != nil {
		acct, cfg, err = s.decryptActiveAccountByID(ctx, in.WorkspaceID, *in.PaymentAccountID)
		if err != nil {
			return CheckoutResult{}, err
		}
		if requestedProvider != "" && requestedProvider != acct.Provider {
			return CheckoutResult{}, errors.New("provider does not match payment_account_id")
		}
	} else {
		if requestedProvider == "" {
			if strings.EqualFold(pkg.Currency, "CNY") || strings.EqualFold(pkg.Currency, "RMB") {
				requestedProvider = "wechat"
			} else {
				requestedProvider = "stripe"
			}
		}
		acct, cfg, err = s.decryptActiveAccountByProvider(ctx, in.WorkspaceID, requestedProvider)
		if err != nil {
			return CheckoutResult{}, err
		}
	}

	if idemKey != "" {
		existing, found, err := s.findOrderByClientIdempotency(ctx, in.WorkspaceID, in.AppID, in.UserID, idemKey)
		if err != nil {
			return CheckoutResult{}, err
		}
		if found {
			if existing.PackageID == nil || *existing.PackageID != pkg.ID || existing.Provider != acct.Provider {
				return CheckoutResult{}, ErrIdempotencyConflict
			}
			return buildCheckoutResult(existing), nil
		}
	}

	order, err := s.insertPendingOrder(ctx, in.WorkspaceID, in.AppID, in.UserID, pkg, &acct.ID, acct.Provider, acct.MerchantID, idemKey)
	if err != nil {
		if idemKey != "" {
			existing, found, findErr := s.findOrderByClientIdempotency(ctx, in.WorkspaceID, in.AppID, in.UserID, idemKey)
			if findErr == nil && found {
				if existing.PackageID == nil || *existing.PackageID != pkg.ID || existing.Provider != acct.Provider {
					return CheckoutResult{}, ErrIdempotencyConflict
				}
				return buildCheckoutResult(existing), nil
			}
		}
		return CheckoutResult{}, err
	}

	return s.initiateProviderCheckout(ctx, order, acct, cfg, pkg.Name, in.ReturnPath, "init")
}

// RetryOrderPayment re-initiates payment for a pending, expired, or failed order using an active channel of the same provider/merchant.
func (s *Service) RetryOrderPayment(ctx context.Context, wsID, appID, userID, orderID uuid.UUID, returnPath string) (CheckoutResult, error) {
	order, err := s.GetOrder(ctx, wsID, orderID, &userID)
	if err != nil {
		return CheckoutResult{}, err
	}
	if order.AppID != appID {
		return CheckoutResult{}, ErrOrderNotFound
	}
	if order.Status == "paid" || order.Status == "refunded" {
		return CheckoutResult{}, ErrOrderAlreadyPaid
	}
	if order.Status == "cancelled" {
		return CheckoutResult{}, ErrOrderInvalidState
	}

	if order.Status == "pending" && order.CheckoutURL != "" && (order.ExpiresAt == nil || time.Now().UTC().Before(*order.ExpiresAt)) {
		return buildCheckoutResult(order), nil
	}

	acct, cfg, err := s.resolveActiveAccountForRetry(ctx, wsID, order.PaymentAccountID, order.Provider, order.MerchantID)
	if err != nil {
		return CheckoutResult{}, err
	}

	newExpires := time.Now().UTC().Add(defaultOrderExpiryTTL)
	if err := s.pool.QueryRow(ctx, `
		UPDATE recharge_orders
		SET status = 'pending',
		    payment_account_id = $2,
		    merchant_id = COALESCE(NULLIF($3, ''), merchant_id),
		    expires_at = $4,
		    updated_at = NOW()
		WHERE id = $1 AND status IN ('pending', 'expired', 'failed')
		RETURNING status, payment_account_id, merchant_id, expires_at, updated_at
	`, order.ID, acct.ID, acct.MerchantID, newExpires).Scan(
		&order.Status, &order.PaymentAccountID, &order.MerchantID, &order.ExpiresAt, &order.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CheckoutResult{}, ErrOrderInvalidState
		}
		return CheckoutResult{}, err
	}

	pkgName := packageNameFromSnapshot(order.PackageSnapshot, order.OrderNo)
	attemptKey := strconv.FormatInt(time.Now().UnixNano(), 36)
	return s.initiateProviderCheckout(ctx, order, acct, cfg, pkgName, returnPath, attemptKey)
}

func (s *Service) initiateProviderCheckout(ctx context.Context, order RechargeOrder, acct PaymentAccount, cfg map[string]any, pkgName, returnPath, attemptSuffix string) (CheckoutResult, error) {
	switch acct.Provider {
	case "manual":
		return CheckoutResult{Order: order, Provider: "manual"}, nil

	case "stripe":
		secretKey, _ := cfg["secret_key"].(string)
		if strings.TrimSpace(secretKey) == "" {
			_ = s.markOrderFailed(ctx, order.ID, "stripe secret_key is not configured")
			return CheckoutResult{}, errors.New("stripe secret_key is not configured")
		}
		returnURL, cancelURL := s.buildCheckoutReturnURLs(order.ID, returnPath)
		expiresAt := time.Now().UTC().Add(defaultOrderExpiryTTL)
		if order.ExpiresAt != nil && order.ExpiresAt.After(time.Now().UTC().Add(time.Minute)) {
			expiresAt = *order.ExpiresAt
		}
		sess, err := stripeCreateCheckoutSession(ctx, s.client(), stripeAPIBase(cfg), secretKey, stripeCheckoutInput{
			OrderID:        order.ID.String(),
			OrderNo:        order.OrderNo,
			WorkspaceID:    order.WorkspaceID.String(),
			AppID:          order.AppID.String(),
			UserID:         order.UserID.String(),
			PackageName:    pkgName,
			Currency:       order.Currency,
			PriceMinor:     order.PriceMinor,
			SuccessURL:     returnURL,
			CancelURL:      cancelURL,
			ExpiresAt:      expiresAt,
			IdempotencyKey: order.ID.String() + "-" + attemptSuffix,
		})
		if err != nil {
			_ = s.markOrderFailed(ctx, order.ID, err.Error())
			return CheckoutResult{}, err
		}

		if err := s.pool.QueryRow(ctx, `
			UPDATE recharge_orders
			SET checkout_session_id = $2,
			    payment_intent_id = COALESCE(NULLIF($3, ''), payment_intent_id),
			    checkout_url = $4,
			    external_order_id = $2,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING checkout_session_id, payment_intent_id, checkout_url, external_order_id, updated_at
		`, order.ID, sess.ID, string(sess.PaymentIntent), sess.URL).Scan(
			&order.CheckoutSessionID, &order.PaymentIntentID, &order.CheckoutURL, &order.ExternalOrderID, &order.UpdatedAt,
		); err != nil {
			return CheckoutResult{}, err
		}
		return buildCheckoutResult(order), nil

	case "wechat":
		wcfg := extractWechatConfig(cfg)
		notifyURL := s.publicOrigin + "/api/v1/payment/webhooks/wechat/" + acct.WebhookAccountID
		expiresAt := time.Now().UTC().Add(defaultOrderExpiryTTL)
		if order.ExpiresAt != nil {
			expiresAt = *order.ExpiresAt
		}
		codeURL, err := wechatCreateNativeOrder(ctx, s.client(), wcfg, order.OrderNo, pkgName, notifyURL, order.PriceMinor, order.Currency, expiresAt)
		if err != nil {
			_ = s.markOrderFailed(ctx, order.ID, err.Error())
			return CheckoutResult{}, err
		}
		if err := s.pool.QueryRow(ctx, `
			UPDATE recharge_orders
			SET checkout_url = $2,
			    external_order_id = $3,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING checkout_url, external_order_id, updated_at
		`, order.ID, codeURL, order.OrderNo).Scan(&order.CheckoutURL, &order.ExternalOrderID, &order.UpdatedAt); err != nil {
			return CheckoutResult{}, err
		}
		return buildCheckoutResult(order), nil

	default:
		return CheckoutResult{}, errors.New("unsupported payment provider")
	}
}

// GetOrder loads an order within workspace (and optionally restricted to userID), working even if the channel was disabled.
func (s *Service) GetOrder(ctx context.Context, wsID, orderID uuid.UUID, userFilter *uuid.UUID) (RechargeOrder, error) {
	var order RechargeOrder
	err := scanOrderRow(s.pool.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM recharge_orders
		WHERE id = $1 AND workspace_id = $2 AND ($3::uuid IS NULL OR user_id = $3)
	`, orderID, wsID, userFilter), &order)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RechargeOrder{}, ErrOrderNotFound
		}
		return RechargeOrder{}, err
	}
	return order, nil
}

// SyncOrder queries the original provider for the order's current payment state and credits ONLY if verified paid.
func (s *Service) SyncOrder(ctx context.Context, wsID, orderID uuid.UUID, userFilter *uuid.UUID) (RechargeOrder, error) {
	order, err := s.GetOrder(ctx, wsID, orderID, userFilter)
	if err != nil {
		return RechargeOrder{}, err
	}
	if order.Status == "paid" || order.Status == "refunded" || order.Provider == "manual" {
		return order, nil
	}
	if order.PaymentAccountID == nil {
		return order, nil
	}

	acct, cfg, err := s.DecryptPaymentAccountConfigForOrder(ctx, *order.PaymentAccountID)
	if err != nil {
		return RechargeOrder{}, err
	}

	switch order.Provider {
	case "stripe":
		if order.CheckoutSessionID == "" {
			return order, nil
		}
		secretKey, _ := cfg["secret_key"].(string)
		sess, err := stripeGetCheckoutSession(ctx, s.client(), stripeAPIBase(cfg), secretKey, order.CheckoutSessionID)
		if err != nil {
			return RechargeOrder{}, err
		}
		if strings.EqualFold(sess.PaymentStatus, "paid") {
			return s.markOrderPaidVerified(ctx, verifiedPaymentInput{
				OrderID:           order.ID,
				WorkspaceID:       wsID,
				PaymentAccountID:  &acct.ID,
				Provider:          "stripe",
				MerchantID:        acct.MerchantID,
				ExpectedMinor:     sess.AmountTotal,
				ExpectedCurrency:  strings.ToUpper(sess.Currency),
				ExternalOrderID:   sess.ID,
				CheckoutSessionID: sess.ID,
				PaymentIntentID:   string(sess.PaymentIntent),
				Presentment:       sess.PresentmentDetails,
			})
		}
		if strings.EqualFold(sess.Status, "expired") && order.Status == "pending" {
			return s.updateOrderTerminalStatus(ctx, order.ID, "expired")
		}
		return order, nil

	case "wechat":
		wcfg := extractWechatConfig(cfg)
		st, err := wechatQueryOrder(ctx, s.client(), wcfg, order.OrderNo)
		if err != nil {
			return RechargeOrder{}, err
		}
		if st.MchID != "" && acct.MerchantID != "" && st.MchID != acct.MerchantID {
			return RechargeOrder{}, ErrMerchantMismatch
		}
		switch strings.ToUpper(st.TradeState) {
		case "SUCCESS":
			curr := st.Amount.Currency
			if curr == "" {
				curr = order.Currency
			}
			return s.markOrderPaidVerified(ctx, verifiedPaymentInput{
				OrderID:          order.ID,
				WorkspaceID:      wsID,
				PaymentAccountID: &acct.ID,
				Provider:         "wechat",
				MerchantID:       st.MchID,
				ExpectedMinor:    st.Amount.Total,
				ExpectedCurrency: strings.ToUpper(curr),
				ExternalOrderID:  st.TransactionID,
				PaymentIntentID:  st.TransactionID,
			})
		case "CLOSED", "REVOKED":
			if order.Status == "pending" {
				return s.updateOrderTerminalStatus(ctx, order.ID, "cancelled")
			}
		}
		return order, nil

	default:
		return order, nil
	}
}

// CancelOrder cancels an unpaid order, expiring the Stripe Checkout session or closing the WeChat order first.
// If the provider reports the order was already paid, it reconciles the payment and returns ErrOrderAlreadyPaid (409).
func (s *Service) CancelOrder(ctx context.Context, wsID, orderID uuid.UUID, userFilter *uuid.UUID) (RechargeOrder, error) {
	order, err := s.GetOrder(ctx, wsID, orderID, userFilter)
	if err != nil {
		return RechargeOrder{}, err
	}
	if order.Status == "paid" || order.Status == "refunded" {
		return order, ErrOrderAlreadyPaid
	}
	if order.Status == "cancelled" {
		return order, nil
	}
	if order.Status != "pending" && order.Status != "expired" && order.Status != "failed" {
		return order, ErrOrderInvalidState
	}

	if order.PaymentAccountID != nil && order.Provider != "manual" {
		acct, cfg, err := s.DecryptPaymentAccountConfigForOrder(ctx, *order.PaymentAccountID)
		if err != nil {
			return RechargeOrder{}, err
		}
		switch order.Provider {
		case "stripe":
			if order.CheckoutSessionID != "" {
				secretKey, _ := cfg["secret_key"].(string)
				base := stripeAPIBase(cfg)
				sess, expErr := stripeExpireCheckoutSession(ctx, s.client(), base, secretKey, order.CheckoutSessionID)
				if expErr != nil {
					currSess, getErr := stripeGetCheckoutSession(ctx, s.client(), base, secretKey, order.CheckoutSessionID)
					if getErr != nil {
						return RechargeOrder{}, expErr
					}
					sess = currSess
				}
				if strings.EqualFold(sess.PaymentStatus, "paid") || strings.EqualFold(sess.Status, "complete") {
					if strings.EqualFold(sess.PaymentStatus, "paid") {
						paidOrder, _ := s.markOrderPaidVerified(ctx, verifiedPaymentInput{
							OrderID:           order.ID,
							WorkspaceID:       wsID,
							PaymentAccountID:  &acct.ID,
							Provider:          "stripe",
							MerchantID:        acct.MerchantID,
							ExpectedMinor:     sess.AmountTotal,
							ExpectedCurrency:  strings.ToUpper(sess.Currency),
							ExternalOrderID:   sess.ID,
							CheckoutSessionID: sess.ID,
							PaymentIntentID:   string(sess.PaymentIntent),
							Presentment:       sess.PresentmentDetails,
						})
						return paidOrder, ErrOrderAlreadyPaid
					}
					return order, ErrOrderAlreadyPaid
				}
			}
		case "wechat":
			wcfg := extractWechatConfig(cfg)
			if closeErr := wechatCloseOrder(ctx, s.client(), wcfg, order.OrderNo); closeErr != nil {
				st, queryErr := wechatQueryOrder(ctx, s.client(), wcfg, order.OrderNo)
				if queryErr == nil && strings.EqualFold(st.TradeState, "SUCCESS") {
					curr := st.Amount.Currency
					if curr == "" {
						curr = order.Currency
					}
					paidOrder, _ := s.markOrderPaidVerified(ctx, verifiedPaymentInput{
						OrderID:          order.ID,
						WorkspaceID:      wsID,
						PaymentAccountID: &acct.ID,
						Provider:         "wechat",
						MerchantID:       st.MchID,
						ExpectedMinor:    st.Amount.Total,
						ExpectedCurrency: strings.ToUpper(curr),
						ExternalOrderID:  st.TransactionID,
						PaymentIntentID:  st.TransactionID,
					})
					return paidOrder, ErrOrderAlreadyPaid
				}
			}
		}
	}

	var updated RechargeOrder
	err = scanOrderRow(s.pool.QueryRow(ctx, `
		UPDATE recharge_orders
		SET status = 'cancelled', cancelled_at = COALESCE(cancelled_at, NOW()), updated_at = NOW()
		WHERE id = $1 AND status IN ('pending', 'expired', 'failed')
		RETURNING `+orderColumns, order.ID), &updated)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			curr, getErr := s.GetOrder(ctx, wsID, orderID, userFilter)
			if getErr == nil && (curr.Status == "paid" || curr.Status == "refunded") {
				return curr, ErrOrderAlreadyPaid
			}
			return RechargeOrder{}, ErrOrderInvalidState
		}
		return RechargeOrder{}, err
	}
	return updated, nil
}

// ExpirePendingOrders moves stale pending orders past expires_at to 'expired'.
func (s *Service) ExpirePendingOrders(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE recharge_orders
		SET status = 'expired', updated_at = NOW()
		WHERE status = 'pending' AND expires_at IS NOT NULL AND expires_at <= $1
	`, now.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// RunOrderExpiry periodically expires stale pending recharge orders until ctx is cancelled.
func (s *Service) RunOrderExpiry(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if _, err := s.ExpirePendingOrders(ctx, now); err != nil {
				slog.Warn("expire pending orders failed", "error", err)
			}
		}
	}
}

// ListOrders returns recharge orders scoped by workspace/app and optionally userID.
func (s *Service) ListOrders(ctx context.Context, wsID uuid.UUID, appID, userID *uuid.UUID) ([]RechargeOrder, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+orderColumns+`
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
		if err := scanOrderRow(rows, &o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// MarkOrderPaid atomically deduplicates payment events, marks the order paid, and credits the wallet.
// Used for manual admin confirmation and legacy callers; verifies amount/currency and labels manual confirmations in ledger metadata.
func (s *Service) MarkOrderPaid(ctx context.Context, orderID uuid.UUID, paymentAccountID *uuid.UUID, provider, externalEventID string, payload []byte) (RechargeOrder, error) {
	return s.markOrderPaidVerified(ctx, verifiedPaymentInput{
		OrderID:          orderID,
		PaymentAccountID: paymentAccountID,
		Provider:         provider,
		ExternalEventID:  externalEventID,
		Payload:          payload,
		Manual:           provider == "" || provider == "manual",
	})
}

type verifiedPaymentInput struct {
	OrderID           uuid.UUID
	WorkspaceID       uuid.UUID
	PaymentAccountID  *uuid.UUID
	Provider          string
	MerchantID        string
	ExternalEventID   string
	EventType         string
	ExternalOrderID   string
	CheckoutSessionID string
	PaymentIntentID   string
	ExpectedMinor     int64
	ExpectedCurrency  string
	Payload           []byte
	Presentment       map[string]any
	Manual            bool
}

func (s *Service) markOrderPaidVerified(ctx context.Context, in verifiedPaymentInput) (RechargeOrder, error) {
	var order RechargeOrder
	payload := in.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}

	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if in.PaymentAccountID != nil && in.ExternalEventID != "" {
			var existingStatus string
			err := tx.QueryRow(ctx, `
				SELECT status
				FROM payment_events
				WHERE payment_account_id = $1 AND provider = $2 AND external_event_id = $3
				FOR UPDATE
			`, *in.PaymentAccountID, in.Provider, in.ExternalEventID).Scan(&existingStatus)
			if err == nil {
				if existingStatus == "applied" {
					return scanOrderTx(ctx, tx, in.OrderID, &order)
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("check payment event: %w", err)
			}
		}

		if err := scanOrderTxForUpdate(ctx, tx, in.OrderID, &order); err != nil {
			return err
		}
		if in.WorkspaceID != uuid.Nil && order.WorkspaceID != in.WorkspaceID {
			return ErrMerchantMismatch
		}
		if in.Manual && order.Status == "cancelled" {
			return ErrOrderInvalidState
		}
		if in.MerchantID != "" && order.MerchantID != "" && order.MerchantID != in.MerchantID {
			return ErrMerchantMismatch
		}
		if in.ExpectedMinor > 0 && order.PriceMinor != in.ExpectedMinor {
			return ErrAmountMismatch
		}
		if in.ExpectedCurrency != "" && !strings.EqualFold(order.Currency, in.ExpectedCurrency) {
			return ErrCurrencyMismatch
		}

		if in.PaymentAccountID != nil && in.ExternalEventID != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO payment_events (
					id, payment_account_id, provider, external_event_id, order_id,
					event_type, status, checkout_session_id, payment_intent_id,
					amount_minor, currency, payload, applied_at
				) VALUES ($1,$2,$3,$4,$5,$6,'applied',$7,$8,$9,$10,$11,NOW())
				ON CONFLICT (payment_account_id, provider, external_event_id) DO UPDATE
				SET status = 'applied',
				    order_id = COALESCE(EXCLUDED.order_id, payment_events.order_id),
				    error_message = '',
				    applied_at = NOW()
			`, uuid.New(), *in.PaymentAccountID, in.Provider, in.ExternalEventID, in.OrderID,
				in.EventType, in.CheckoutSessionID, in.PaymentIntentID,
				nullableMinor(in.ExpectedMinor), in.ExpectedCurrency, payload); err != nil {
				return fmt.Errorf("record payment event: %w", err)
			}
		}

		if order.Status == "paid" || order.Status == "refunded" {
			_, err := billing.ApplyBalanceTx(ctx, tx, billing.CreditInput{
				WorkspaceID:    order.WorkspaceID,
				AppID:          order.AppID,
				UserID:         order.UserID,
				AmountNanoUSD:  order.CreditNanoUSD,
				EntryType:      "recharge",
				IdempotencyKey: "recharge:" + order.ID.String(),
				ReferenceType:  "recharge_order",
				ReferenceID:    order.ID.String(),
				Metadata:       buildRechargeLedgerMeta(order, in),
			})
			return err
		}

		switch order.Status {
		case "pending", "expired", "cancelled", "failed":
		default:
			return ErrOrderInvalidState
		}

		extID := in.ExternalOrderID
		if extID == "" {
			extID = in.ExternalEventID
		}
		var presentmentJSON []byte
		if len(in.Presentment) > 0 {
			presentmentJSON, _ = json.Marshal(map[string]any{"presentment_details": in.Presentment})
		}

		if err := tx.QueryRow(ctx, `
			UPDATE recharge_orders
			SET status = 'paid',
			    paid_at = COALESCE(paid_at, NOW()),
			    cancelled_at = NULL,
			    external_order_id = COALESCE(NULLIF($2, ''), external_order_id),
			    checkout_session_id = COALESCE(NULLIF($3, ''), checkout_session_id),
			    payment_intent_id = COALESCE(NULLIF($4, ''), payment_intent_id),
			    merchant_id = COALESCE(NULLIF($5, ''), merchant_id),
			    metadata = CASE WHEN $6::jsonb IS NOT NULL THEN COALESCE(metadata, '{}'::jsonb) || $6::jsonb ELSE metadata END,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING status, external_order_id, checkout_session_id, payment_intent_id, merchant_id, paid_at, cancelled_at, metadata, updated_at
		`, order.ID, extID, in.CheckoutSessionID, in.PaymentIntentID, in.MerchantID, presentmentJSON).Scan(
			&order.Status, &order.ExternalOrderID, &order.CheckoutSessionID, &order.PaymentIntentID,
			&order.MerchantID, &order.PaidAt, &order.CancelledAt, &order.Metadata, &order.UpdatedAt,
		); err != nil {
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
			Metadata:       buildRechargeLedgerMeta(order, in),
		})
		return err
	})
	return order, err
}

// DecryptPaymentAccountConfig loads and decrypts an active workspace payment account's JSON configuration.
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

// DecryptPaymentAccountConfigForOrder resolves credentials for an existing order even if the channel was disabled or rotated.
func (s *Service) DecryptPaymentAccountConfigForOrder(ctx context.Context, accountID uuid.UUID) (PaymentAccount, map[string]any, error) {
	var (
		acct       PaymentAccount
		enc, nonce []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
		FROM payment_accounts
		WHERE id = $1
	`, accountID).Scan(
		&acct.ID, &acct.WorkspaceID, &acct.WebhookAccountID, &acct.Provider, &acct.Name, &acct.MerchantID,
		&acct.Status, &acct.IsActive, &acct.PublicConfig, &enc, &nonce, &acct.CreatedAt, &acct.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PaymentAccount{}, nil, ErrAccountNotFound
		}
		return PaymentAccount{}, nil, err
	}

	if acct.Status == "retired" {
		var (
			newer      PaymentAccount
			nEnc, nNon []byte
		)
		err := s.pool.QueryRow(ctx, `
			SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
				status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
			FROM payment_accounts
			WHERE workspace_id = $1 AND provider = $2
			  AND (webhook_account_id = $3 OR ($4 <> '' AND merchant_id = $4))
			  AND status <> 'retired'
			ORDER BY is_active DESC, created_at DESC
			LIMIT 1
		`, acct.WorkspaceID, acct.Provider, acct.WebhookAccountID, acct.MerchantID).Scan(
			&newer.ID, &newer.WorkspaceID, &newer.WebhookAccountID, &newer.Provider, &newer.Name, &newer.MerchantID,
			&newer.Status, &newer.IsActive, &newer.PublicConfig, &nEnc, &nNon, &newer.CreatedAt, &newer.UpdatedAt,
		)
		if err == nil {
			acct = newer
			enc = nEnc
			nonce = nNon
		}
	}

	plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(acct.WorkspaceID, acct.ID))
	if err != nil {
		return PaymentAccount{}, nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return PaymentAccount{}, nil, err
	}
	return acct, cfg, nil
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

const orderColumns = `id, order_no, workspace_id, app_id, user_id, package_id, payment_account_id,
	provider, merchant_id, package_snapshot, credit_nano_usd, price_minor, currency, status,
	external_order_id, checkout_session_id, payment_intent_id, checkout_url,
	refunded_minor, refund_status, refund_error, expires_at, paid_at, cancelled_at, refunded_at,
	metadata, created_at, updated_at`

func scanOrderRow(row pgx.Row, o *RechargeOrder) error {
	return row.Scan(
		&o.ID, &o.OrderNo, &o.WorkspaceID, &o.AppID, &o.UserID, &o.PackageID, &o.PaymentAccountID,
		&o.Provider, &o.MerchantID, &o.PackageSnapshot, &o.CreditNanoUSD, &o.PriceMinor, &o.Currency, &o.Status,
		&o.ExternalOrderID, &o.CheckoutSessionID, &o.PaymentIntentID, &o.CheckoutURL,
		&o.RefundedMinor, &o.RefundStatus, &o.RefundError, &o.ExpiresAt, &o.PaidAt, &o.CancelledAt, &o.RefundedAt,
		&o.Metadata, &o.CreatedAt, &o.UpdatedAt,
	)
}

func scanOrderTx(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, order *RechargeOrder) error {
	err := scanOrderRow(tx.QueryRow(ctx, `SELECT `+orderColumns+` FROM recharge_orders WHERE id = $1`, orderID), order)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOrderNotFound
	}
	return err
}

func scanOrderTxForUpdate(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, order *RechargeOrder) error {
	err := scanOrderRow(tx.QueryRow(ctx, `SELECT `+orderColumns+` FROM recharge_orders WHERE id = $1 FOR UPDATE`, orderID), order)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOrderNotFound
	}
	return err
}

func (s *Service) resolveMerchantID(ctx context.Context, provider string, cfg map[string]any) (string, error) {
	switch provider {
	case "stripe":
		if m, _ := cfg["merchant_id"].(string); strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m), nil
		}
		secretKey, _ := cfg["secret_key"].(string)
		skipVerify, _ := cfg["skip_account_verify"].(bool)
		if strings.TrimSpace(secretKey) != "" && !skipVerify {
			acctID, err := stripeGetAccount(ctx, s.client(), stripeAPIBase(cfg), strings.TrimSpace(secretKey))
			if err != nil {
				return "", fmt.Errorf("verify stripe account: %w", err)
			}
			return acctID, nil
		}
		return "", nil
	case "wechat":
		if m, _ := cfg["mch_id"].(string); strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m), nil
		}
		if m, _ := cfg["wechat_pay_mch_id"].(string); strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m), nil
		}
		if m, _ := cfg["merchant_id"].(string); strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m), nil
		}
		return "", nil
	default:
		if m, _ := cfg["merchant_id"].(string); strings.TrimSpace(m) != "" {
			return strings.TrimSpace(m), nil
		}
		return "manual", nil
	}
}

func buildPublicConfig(provider, merchantID string, cfg map[string]any) map[string]any {
	pub := map[string]any{
		"merchant_id": merchantID,
	}
	switch provider {
	case "stripe":
		if cur, _ := cfg["currency"].(string); strings.TrimSpace(cur) != "" {
			pub["currency"] = strings.ToUpper(strings.TrimSpace(cur))
		}
		if sk, _ := cfg["secret_key"].(string); sk != "" {
			pub["secret_key_hint"] = maskTail(sk)
		}
		if wh, _ := cfg["webhook_secret"].(string); wh != "" {
			pub["webhook_secret_hint"] = maskTail(wh)
		}
	case "wechat":
		wcfg := extractWechatConfig(cfg)
		pub["currency"] = "CNY"
		if wcfg.MchID != "" {
			pub["mch_id"] = wcfg.MchID
		}
		if wcfg.AppID != "" {
			pub["app_id"] = wcfg.AppID
		}
		if wcfg.SerialNo != "" {
			pub["serial_no"] = wcfg.SerialNo
		}
		if wcfg.PlatformPublicKeyID != "" {
			pub["platform_public_key_id"] = wcfg.PlatformPublicKeyID
		}
		if wcfg.APIv3Key != "" {
			pub["api_v3_key_hint"] = maskTail(wcfg.APIv3Key)
		}
	}
	return pub
}

func maskTail(v string) string {
	v = strings.TrimSpace(v)
	if len(v) <= 4 {
		return "****"
	}
	return "****" + v[len(v)-4:]
}

func (s *Service) loadActivePackage(ctx context.Context, wsID, appID, packageID uuid.UUID) (CreditPackage, error) {
	var pkg CreditPackage
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, name, credit_nano_usd, price_minor, currency, is_active, archived_at, created_at, updated_at
		FROM credit_packages
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3 AND is_active = true AND archived_at IS NULL
	`, packageID, wsID, appID).Scan(
		&pkg.ID, &pkg.WorkspaceID, &pkg.AppID, &pkg.Name, &pkg.CreditNanoUSD,
		&pkg.PriceMinor, &pkg.Currency, &pkg.IsActive, &pkg.ArchivedAt, &pkg.CreatedAt, &pkg.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CreditPackage{}, ErrPackageNotFound
		}
		return CreditPackage{}, err
	}
	return pkg, nil
}

func (s *Service) loadAccountRow(ctx context.Context, accountID uuid.UUID) (PaymentAccount, error) {
	var a PaymentAccount
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, created_at, updated_at
		FROM payment_accounts WHERE id = $1
	`, accountID).Scan(
		&a.ID, &a.WorkspaceID, &a.WebhookAccountID, &a.Provider, &a.Name, &a.MerchantID,
		&a.Status, &a.IsActive, &a.PublicConfig, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PaymentAccount{}, ErrAccountNotFound
		}
		return PaymentAccount{}, err
	}
	return a, nil
}

func (s *Service) decryptActiveAccountByID(ctx context.Context, wsID, accountID uuid.UUID) (PaymentAccount, map[string]any, error) {
	var (
		acct       PaymentAccount
		enc, nonce []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
		FROM payment_accounts
		WHERE id = $1 AND workspace_id = $2
	`, accountID, wsID).Scan(
		&acct.ID, &acct.WorkspaceID, &acct.WebhookAccountID, &acct.Provider, &acct.Name, &acct.MerchantID,
		&acct.Status, &acct.IsActive, &acct.PublicConfig, &enc, &nonce, &acct.CreatedAt, &acct.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PaymentAccount{}, nil, ErrAccountNotFound
		}
		return PaymentAccount{}, nil, err
	}
	if !acct.IsActive || acct.Status != "active" {
		return PaymentAccount{}, nil, ErrAccountDisabled
	}
	plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(wsID, acct.ID))
	if err != nil {
		return PaymentAccount{}, nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return PaymentAccount{}, nil, err
	}
	return acct, cfg, nil
}

func (s *Service) decryptActiveAccountByProvider(ctx context.Context, wsID uuid.UUID, provider string) (PaymentAccount, map[string]any, error) {
	var (
		acct       PaymentAccount
		enc, nonce []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
		FROM payment_accounts
		WHERE workspace_id = $1 AND provider = $2 AND is_active = true AND status = 'active'
		ORDER BY created_at DESC
		LIMIT 1
	`, wsID, provider).Scan(
		&acct.ID, &acct.WorkspaceID, &acct.WebhookAccountID, &acct.Provider, &acct.Name, &acct.MerchantID,
		&acct.Status, &acct.IsActive, &acct.PublicConfig, &enc, &nonce, &acct.CreatedAt, &acct.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PaymentAccount{}, nil, ErrAccountDisabled
		}
		return PaymentAccount{}, nil, err
	}
	plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(wsID, acct.ID))
	if err != nil {
		return PaymentAccount{}, nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return PaymentAccount{}, nil, err
	}
	return acct, cfg, nil
}

func (s *Service) resolveActiveAccountForRetry(ctx context.Context, wsID uuid.UUID, pinnedID *uuid.UUID, provider, merchantID string) (PaymentAccount, map[string]any, error) {
	if pinnedID != nil {
		acct, cfg, err := s.decryptActiveAccountByID(ctx, wsID, *pinnedID)
		if err == nil {
			return acct, cfg, nil
		}
	}
	var (
		acct       PaymentAccount
		enc, nonce []byte
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, webhook_account_id, provider, name, merchant_id,
			status, is_active, public_config, encrypted_config, nonce, created_at, updated_at
		FROM payment_accounts
		WHERE workspace_id = $1 AND provider = $2 AND is_active = true AND status = 'active'
		  AND ($3 = '' OR merchant_id = '' OR merchant_id = $3)
		ORDER BY created_at DESC
		LIMIT 1
	`, wsID, provider, merchantID).Scan(
		&acct.ID, &acct.WorkspaceID, &acct.WebhookAccountID, &acct.Provider, &acct.Name, &acct.MerchantID,
		&acct.Status, &acct.IsActive, &acct.PublicConfig, &enc, &nonce, &acct.CreatedAt, &acct.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PaymentAccount{}, nil, ErrAccountDisabled
		}
		return PaymentAccount{}, nil, err
	}
	plain, err := crypto.DecryptAESGCM(s.masterKey, enc, nonce, accountAAD(wsID, acct.ID))
	if err != nil {
		return PaymentAccount{}, nil, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(plain, &cfg); err != nil {
		return PaymentAccount{}, nil, err
	}
	return acct, cfg, nil
}

func (s *Service) insertPendingOrder(ctx context.Context, wsID, appID, userID uuid.UUID, pkg CreditPackage, paymentAccountID *uuid.UUID, provider, merchantID, clientIdemKey string) (RechargeOrder, error) {
	orderID := uuid.New()
	orderNo := "ORD-" + strings.ToUpper(strings.ReplaceAll(orderID.String(), "-", ""))
	expiresAt := time.Now().UTC().Add(defaultOrderExpiryTTL)
	snapBytes, _ := json.Marshal(map[string]any{
		"package_id":      pkg.ID.String(),
		"name":            pkg.Name,
		"credit_nano_usd": pkg.CreditNanoUSD,
		"price_minor":     pkg.PriceMinor,
		"currency":        pkg.Currency,
	})
	var idemPtr *string
	if clientIdemKey != "" {
		idemPtr = &clientIdemKey
	}

	var order RechargeOrder
	err := scanOrderRow(s.pool.QueryRow(ctx, `
		INSERT INTO recharge_orders (
			id, order_no, workspace_id, app_id, user_id, package_id, payment_account_id,
			provider, merchant_id, package_snapshot, credit_nano_usd, price_minor, currency,
			status, client_idempotency_key, expires_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,'pending',$14,$15)
		RETURNING `+orderColumns,
		orderID, orderNo, wsID, appID, userID, pkg.ID, paymentAccountID,
		provider, merchantID, snapBytes, pkg.CreditNanoUSD, pkg.PriceMinor, pkg.Currency,
		idemPtr, expiresAt,
	), &order)
	return order, err
}

func (s *Service) findOrderByClientIdempotency(ctx context.Context, wsID, appID, userID uuid.UUID, idemKey string) (RechargeOrder, bool, error) {
	var order RechargeOrder
	err := scanOrderRow(s.pool.QueryRow(ctx, `
		SELECT `+orderColumns+`
		FROM recharge_orders
		WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3 AND client_idempotency_key = $4
	`, wsID, appID, userID, idemKey), &order)
	if errors.Is(err, pgx.ErrNoRows) {
		return RechargeOrder{}, false, nil
	}
	if err != nil {
		return RechargeOrder{}, false, err
	}
	return order, true, nil
}

func (s *Service) markOrderFailed(ctx context.Context, orderID uuid.UUID, reason string) error {
	metaPatch, _ := json.Marshal(map[string]any{"checkout_error": reason})
	_, err := s.pool.Exec(ctx, `
		UPDATE recharge_orders
		SET status = 'failed',
		    metadata = COALESCE(metadata, '{}'::jsonb) || $2::jsonb,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, orderID, metaPatch)
	return err
}

func (s *Service) updateOrderTerminalStatus(ctx context.Context, orderID uuid.UUID, status string) (RechargeOrder, error) {
	var order RechargeOrder
	err := scanOrderRow(s.pool.QueryRow(ctx, `
		UPDATE recharge_orders
		SET status = $2,
		    cancelled_at = CASE WHEN $2 = 'cancelled' THEN COALESCE(cancelled_at, NOW()) ELSE cancelled_at END,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
		RETURNING `+orderColumns, orderID, status), &order)
	if errors.Is(err, pgx.ErrNoRows) {
		return RechargeOrder{}, ErrOrderInvalidState
	}
	return order, err
}

func (s *Service) buildCheckoutReturnURLs(orderID uuid.UUID, returnPath string) (string, string) {
	path := strings.TrimSpace(returnPath)
	if path == "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		path = "/portal/credits"
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return s.publicOrigin + path + sep + "checkout_order=" + orderID.String(),
		s.publicOrigin + path + sep + "checkout_cancelled=" + orderID.String()
}

func buildCheckoutResult(order RechargeOrder) CheckoutResult {
	res := CheckoutResult{
		Order:             order,
		Provider:          order.Provider,
		CheckoutSessionID: order.CheckoutSessionID,
	}
	switch order.Provider {
	case "stripe":
		res.CheckoutURL = order.CheckoutURL
	case "wechat":
		res.QRCodeURL = order.CheckoutURL
	}
	return res
}

func packageNameFromSnapshot(raw json.RawMessage, fallback string) string {
	var snap struct {
		Name string `json:"name"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &snap) == nil && strings.TrimSpace(snap.Name) != "" {
		return snap.Name
	}
	return "SoloAPI Credits " + fallback
}

func buildRechargeLedgerMeta(order RechargeOrder, in verifiedPaymentInput) map[string]any {
	meta := map[string]any{
		"provider":            order.Provider,
		"order_no":            order.OrderNo,
		"merchant_id":         order.MerchantID,
		"manual_confirmation": in.Manual,
	}
	if in.CheckoutSessionID != "" {
		meta["checkout_session_id"] = in.CheckoutSessionID
	}
	if in.PaymentIntentID != "" {
		meta["payment_intent_id"] = in.PaymentIntentID
	}
	return meta
}

func nullableMinor(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	return &v
}

func accountAAD(wsID, acctID uuid.UUID) []byte {
	return []byte(wsID.String() + ":" + acctID.String())
}
