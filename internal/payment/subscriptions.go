package payment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/billing"
	"github.com/JiugeLi/soloapi/internal/db"
)

var (
	ErrPlanNotFound             = errors.New("membership plan not found")
	ErrPlanArchived             = errors.New("archived membership plan cannot be used or modified")
	ErrSubscriptionNotFound     = errors.New("subscription not found")
	ErrSubscriptionConflict     = errors.New("user already has an active or past-due subscription")
	ErrSubscriptionInvalidState = errors.New("subscription is not in a valid state for this operation")
)

// MembershipPlan defines a recurring membership tier with periodic wallet credit and/or request quota.
type MembershipPlan struct {
	ID                   uuid.UUID  `json:"id"`
	WorkspaceID          uuid.UUID  `json:"workspace_id"`
	AppID                uuid.UUID  `json:"app_id"`
	Slug                 string     `json:"slug"`
	Name                 string     `json:"name"`
	Description          string     `json:"description"`
	BillingInterval      string     `json:"billing_interval"`
	PriceMinor           int64      `json:"price_minor"`
	Currency             string     `json:"currency"`
	MonthlyCreditNanoUSD int64      `json:"monthly_credit_nano_usd"`
	MonthlyRequestQuota  int        `json:"monthly_request_quota"`
	ProviderPriceID      string     `json:"provider_price_id,omitempty"`
	IsActive             bool       `json:"is_active"`
	ArchivedAt           *time.Time `json:"archived_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

// CreatePlanInput configures a new MembershipPlan.
type CreatePlanInput struct {
	WorkspaceID          uuid.UUID
	AppID                uuid.UUID
	Slug                 string
	Name                 string
	Description          string
	BillingInterval      string
	PriceMinor           int64
	Currency             string
	MonthlyCreditNanoUSD int64
	MonthlyRequestQuota  int
	ProviderPriceID      string
}

// UpdatePlanInput updates mutable fields of an unarchived MembershipPlan.
type UpdatePlanInput struct {
	Name                 *string `json:"name"`
	Description          *string `json:"description"`
	PriceMinor           *int64  `json:"price_minor"`
	Currency             *string `json:"currency"`
	MonthlyCreditNanoUSD *int64  `json:"monthly_credit_nano_usd"`
	MonthlyRequestQuota  *int    `json:"monthly_request_quota"`
	ProviderPriceID      *string `json:"provider_price_id"`
	IsActive             *bool   `json:"is_active"`
}

// UserSubscription tracks a user's recurring membership lifecycle.
type UserSubscription struct {
	ID                     uuid.UUID  `json:"id"`
	WorkspaceID            uuid.UUID  `json:"workspace_id"`
	AppID                  uuid.UUID  `json:"app_id"`
	UserID                 uuid.UUID  `json:"user_id"`
	PlanID                 uuid.UUID  `json:"plan_id"`
	PlanSlug               string     `json:"plan_slug,omitempty"`
	PlanName               string     `json:"plan_name,omitempty"`
	PaymentAccountID       *uuid.UUID `json:"payment_account_id,omitempty"`
	Provider               string     `json:"provider"`
	ProviderCustomerID     string     `json:"provider_customer_id,omitempty"`
	ProviderSubscriptionID string     `json:"provider_subscription_id,omitempty"`
	Status                 string     `json:"status"`
	CancelAtPeriodEnd      bool       `json:"cancel_at_period_end"`
	CurrentPeriodStart     *time.Time `json:"current_period_start,omitempty"`
	CurrentPeriodEnd       *time.Time `json:"current_period_end,omitempty"`
	CancelledAt            *time.Time `json:"cancelled_at,omitempty"`
	LatestInvoiceID        string     `json:"latest_invoice_id,omitempty"`
	CreatedAt              time.Time  `json:"created_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

// SubscribeInput starts a new subscription for a unified user.
type SubscribeInput struct {
	WorkspaceID uuid.UUID
	AppID       uuid.UUID
	UserID      uuid.UUID
	PlanID      uuid.UUID
	Provider    string
	ReturnPath  string
}

// SubscribeResult returns the created subscription and optional Stripe checkout redirect details.
type SubscribeResult struct {
	Subscription      UserSubscription `json:"subscription"`
	Provider          string           `json:"provider"`
	CheckoutURL       string           `json:"checkout_url,omitempty"`
	CheckoutSessionID string           `json:"checkout_session_id,omitempty"`
}

// CreatePlan creates a membership plan inside workspace + app.
func (s *Service) CreatePlan(ctx context.Context, in CreatePlanInput) (MembershipPlan, error) {
	in.Slug = strings.ToLower(strings.TrimSpace(in.Slug))
	in.Name = strings.TrimSpace(in.Name)
	if in.Slug == "" || in.Name == "" || in.PriceMinor <= 0 {
		return MembershipPlan{}, errors.New("valid slug, name, and positive price_minor are required")
	}
	if in.MonthlyCreditNanoUSD < 0 || in.MonthlyRequestQuota < 0 {
		return MembershipPlan{}, errors.New("monthly_credit_nano_usd and monthly_request_quota must be non-negative")
	}
	interval := strings.ToLower(strings.TrimSpace(in.BillingInterval))
	if interval == "" {
		interval = "month"
	}
	if interval != "month" && interval != "year" {
		return MembershipPlan{}, errors.New("billing_interval must be month or year")
	}
	currency, err := normalizeBillingCurrency(in.Currency)
	if err != nil {
		return MembershipPlan{}, err
	}

	var p MembershipPlan
	err = s.pool.QueryRow(ctx, `
		INSERT INTO membership_plans (
			id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id,
			is_active, archived_at, created_at, updated_at
	`, uuid.New(), in.WorkspaceID, in.AppID, in.Slug, in.Name, strings.TrimSpace(in.Description),
		interval, in.PriceMinor, currency, in.MonthlyCreditNanoUSD, in.MonthlyRequestQuota, strings.TrimSpace(in.ProviderPriceID),
	).Scan(
		&p.ID, &p.WorkspaceID, &p.AppID, &p.Slug, &p.Name, &p.Description,
		&p.BillingInterval, &p.PriceMinor, &p.Currency,
		&p.MonthlyCreditNanoUSD, &p.MonthlyRequestQuota, &p.ProviderPriceID,
		&p.IsActive, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt,
	)
	return p, err
}

// ListPlans returns membership plans for workspace + app.
func (s *Service) ListPlans(ctx context.Context, wsID, appID uuid.UUID, includeArchived bool) ([]MembershipPlan, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id,
			is_active, archived_at, created_at, updated_at
		FROM membership_plans
		WHERE workspace_id = $1
		  AND ($2::uuid IS NULL OR app_id = $2)
		  AND ($3::boolean OR (is_active = true AND archived_at IS NULL))
		ORDER BY archived_at IS NOT NULL ASC, price_minor ASC, created_at DESC
	`, wsID, nullUUIDIfNil(appID), includeArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []MembershipPlan{}
	for rows.Next() {
		var p MembershipPlan
		if err := rows.Scan(
			&p.ID, &p.WorkspaceID, &p.AppID, &p.Slug, &p.Name, &p.Description,
			&p.BillingInterval, &p.PriceMinor, &p.Currency,
			&p.MonthlyCreditNanoUSD, &p.MonthlyRequestQuota, &p.ProviderPriceID,
			&p.IsActive, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdatePlan modifies an unarchived membership plan.
func (s *Service) UpdatePlan(ctx context.Context, wsID, planID uuid.UUID, in UpdatePlanInput) (MembershipPlan, error) {
	var cur MembershipPlan
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id,
			is_active, archived_at, created_at, updated_at
		FROM membership_plans
		WHERE id = $1 AND workspace_id = $2
	`, planID, wsID).Scan(
		&cur.ID, &cur.WorkspaceID, &cur.AppID, &cur.Slug, &cur.Name, &cur.Description,
		&cur.BillingInterval, &cur.PriceMinor, &cur.Currency,
		&cur.MonthlyCreditNanoUSD, &cur.MonthlyRequestQuota, &cur.ProviderPriceID,
		&cur.IsActive, &cur.ArchivedAt, &cur.CreatedAt, &cur.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MembershipPlan{}, ErrPlanNotFound
		}
		return MembershipPlan{}, err
	}
	if cur.ArchivedAt != nil {
		return MembershipPlan{}, ErrPlanArchived
	}
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			return MembershipPlan{}, errors.New("name cannot be empty")
		}
		cur.Name = trimmed
	}
	if in.Description != nil {
		cur.Description = strings.TrimSpace(*in.Description)
	}
	if in.PriceMinor != nil {
		if *in.PriceMinor <= 0 {
			return MembershipPlan{}, errors.New("price_minor must be positive")
		}
		cur.PriceMinor = *in.PriceMinor
	}
	if in.Currency != nil {
		normalized, err := normalizeBillingCurrency(*in.Currency)
		if err != nil {
			return MembershipPlan{}, err
		}
		cur.Currency = normalized
	}
	if in.MonthlyCreditNanoUSD != nil {
		if *in.MonthlyCreditNanoUSD < 0 {
			return MembershipPlan{}, errors.New("monthly_credit_nano_usd must be non-negative")
		}
		cur.MonthlyCreditNanoUSD = *in.MonthlyCreditNanoUSD
	}
	if in.MonthlyRequestQuota != nil {
		if *in.MonthlyRequestQuota < 0 {
			return MembershipPlan{}, errors.New("monthly_request_quota must be non-negative")
		}
		cur.MonthlyRequestQuota = *in.MonthlyRequestQuota
	}
	if in.ProviderPriceID != nil {
		cur.ProviderPriceID = strings.TrimSpace(*in.ProviderPriceID)
	}
	if in.IsActive != nil {
		cur.IsActive = *in.IsActive
	}

	err = s.pool.QueryRow(ctx, `
		UPDATE membership_plans
		SET name = $3, description = $4, price_minor = $5, currency = $6,
		    monthly_credit_nano_usd = $7, monthly_request_quota = $8, provider_price_id = $9,
		    is_active = $10, updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND archived_at IS NULL
		RETURNING id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id,
			is_active, archived_at, created_at, updated_at
	`, planID, wsID, cur.Name, cur.Description, cur.PriceMinor, cur.Currency,
		cur.MonthlyCreditNanoUSD, cur.MonthlyRequestQuota, cur.ProviderPriceID, cur.IsActive,
	).Scan(
		&cur.ID, &cur.WorkspaceID, &cur.AppID, &cur.Slug, &cur.Name, &cur.Description,
		&cur.BillingInterval, &cur.PriceMinor, &cur.Currency,
		&cur.MonthlyCreditNanoUSD, &cur.MonthlyRequestQuota, &cur.ProviderPriceID,
		&cur.IsActive, &cur.ArchivedAt, &cur.CreatedAt, &cur.UpdatedAt,
	)
	return cur, err
}

// ArchivePlan soft-archives a membership plan without affecting existing subscriptions.
func (s *Service) ArchivePlan(ctx context.Context, wsID, planID uuid.UUID) (MembershipPlan, error) {
	var p MembershipPlan
	err := s.pool.QueryRow(ctx, `
		UPDATE membership_plans
		SET is_active = false, archived_at = COALESCE(archived_at, NOW()), updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
		RETURNING id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id,
			is_active, archived_at, created_at, updated_at
	`, planID, wsID).Scan(
		&p.ID, &p.WorkspaceID, &p.AppID, &p.Slug, &p.Name, &p.Description,
		&p.BillingInterval, &p.PriceMinor, &p.Currency,
		&p.MonthlyCreditNanoUSD, &p.MonthlyRequestQuota, &p.ProviderPriceID,
		&p.IsActive, &p.ArchivedAt, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return MembershipPlan{}, ErrPlanNotFound
		}
		return MembershipPlan{}, err
	}
	return p, nil
}

// Subscribe initiates a recurring membership subscription via Stripe Checkout or manual activation.
// Users with an existing 'active' or 'past_due' subscription are blocked until it is cancelled.
func (s *Service) Subscribe(ctx context.Context, in SubscribeInput) (SubscribeResult, error) {
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	if provider == "" {
		provider = "stripe"
	}
	if provider != "stripe" && provider != "manual" {
		return SubscribeResult{}, errors.New("subscription provider must be stripe or manual")
	}

	var hasConflict bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM user_subscriptions
			WHERE workspace_id = $1 AND app_id = $2 AND user_id = $3
			  AND status IN ('active', 'past_due')
		)
	`, in.WorkspaceID, in.AppID, in.UserID).Scan(&hasConflict); err != nil {
		return SubscribeResult{}, err
	}
	if hasConflict {
		return SubscribeResult{}, ErrSubscriptionConflict
	}

	var plan MembershipPlan
	err := s.pool.QueryRow(ctx, `
		SELECT id, workspace_id, app_id, slug, name, description,
			billing_interval, price_minor, currency,
			monthly_credit_nano_usd, monthly_request_quota, provider_price_id,
			is_active, archived_at, created_at, updated_at
		FROM membership_plans
		WHERE id = $1 AND workspace_id = $2 AND app_id = $3
	`, in.PlanID, in.WorkspaceID, in.AppID).Scan(
		&plan.ID, &plan.WorkspaceID, &plan.AppID, &plan.Slug, &plan.Name, &plan.Description,
		&plan.BillingInterval, &plan.PriceMinor, &plan.Currency,
		&plan.MonthlyCreditNanoUSD, &plan.MonthlyRequestQuota, &plan.ProviderPriceID,
		&plan.IsActive, &plan.ArchivedAt, &plan.CreatedAt, &plan.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SubscribeResult{}, ErrPlanNotFound
		}
		return SubscribeResult{}, err
	}
	if !plan.IsActive || plan.ArchivedAt != nil {
		return SubscribeResult{}, ErrPlanArchived
	}

	var (
		acct *PaymentAccount
		cfg  map[string]any
	)
	if provider == "stripe" {
		a, c, err := s.decryptActiveAccountByProvider(ctx, in.WorkspaceID, "stripe")
		if err != nil {
			return SubscribeResult{}, err
		}
		acct = &a
		cfg = c
	}

	subID := uuid.New()
	var acctID *uuid.UUID
	if acct != nil {
		acctID = &acct.ID
	}

	var sub UserSubscription
	err = s.pool.QueryRow(ctx, `
		INSERT INTO user_subscriptions (
			id, workspace_id, app_id, user_id, plan_id, payment_account_id, provider, status
		) VALUES ($1,$2,$3,$4,$5,$6,$7,'incomplete')
		RETURNING id, workspace_id, app_id, user_id, plan_id, payment_account_id,
			provider, provider_customer_id, provider_subscription_id, status,
			cancel_at_period_end, current_period_start, current_period_end, cancelled_at, latest_invoice_id, created_at, updated_at
	`, subID, in.WorkspaceID, in.AppID, in.UserID, plan.ID, acctID, provider).Scan(
		&sub.ID, &sub.WorkspaceID, &sub.AppID, &sub.UserID, &sub.PlanID, &sub.PaymentAccountID,
		&sub.Provider, &sub.ProviderCustomerID, &sub.ProviderSubscriptionID, &sub.Status,
		&sub.CancelAtPeriodEnd, &sub.CurrentPeriodStart, &sub.CurrentPeriodEnd, &sub.CancelledAt, &sub.LatestInvoiceID, &sub.CreatedAt, &sub.UpdatedAt,
	)
	if err != nil {
		return SubscribeResult{}, err
	}
	sub.PlanSlug = plan.Slug
	sub.PlanName = plan.Name

	if provider == "manual" {
		now := time.Now().UTC()
		end := now.AddDate(0, 1, 0)
		if plan.BillingInterval == "year" {
			end = now.AddDate(1, 0, 0)
		}
		settled, err := s.settleSubscriptionInvoicePaid(ctx, in.WorkspaceID, "manual", "manual-"+subID.String()+"-init", "", subID.String(), plan.PriceMinor, plan.Currency, &now, &end)
		if err != nil {
			return SubscribeResult{}, err
		}
		if settled != nil {
			sub = *settled
		}
		return SubscribeResult{Subscription: sub, Provider: "manual"}, nil
	}

	secretKey, _ := cfg["secret_key"].(string)
	if strings.TrimSpace(secretKey) == "" {
		return SubscribeResult{}, errors.New("stripe secret_key is not configured")
	}
	retPath := strings.TrimSpace(in.ReturnPath)
	if retPath == "" || !strings.HasPrefix(retPath, "/") {
		retPath = "/portal/credits"
	}
	successURL := s.publicOrigin + retPath + "?subscription_id=" + sub.ID.String() + "&result=success"
	cancelURL := s.publicOrigin + retPath + "?subscription_id=" + sub.ID.String() + "&result=cancel"

	sess, err := stripeCreateSubscriptionCheckoutSession(ctx, s.client(), stripeAPIBase(cfg), secretKey, stripeSubscriptionCheckoutInput{
		SubscriptionID:  sub.ID.String(),
		WorkspaceID:     in.WorkspaceID.String(),
		AppID:           in.AppID.String(),
		UserID:          in.UserID.String(),
		PlanName:        plan.Name,
		ProviderPriceID: plan.ProviderPriceID,
		Interval:        plan.BillingInterval,
		Currency:        plan.Currency,
		PriceMinor:      plan.PriceMinor,
		SuccessURL:      successURL,
		CancelURL:       cancelURL,
		IdempotencyKey:  sub.ID.String(),
	})
	if err != nil {
		return SubscribeResult{}, err
	}
	return SubscribeResult{
		Subscription:      sub,
		Provider:          "stripe",
		CheckoutURL:       sess.URL,
		CheckoutSessionID: sess.ID,
	}, nil
}

// ListSubscriptions lists subscriptions scoped to workspace (and optionally userID).
func (s *Service) ListSubscriptions(ctx context.Context, wsID uuid.UUID, userID *uuid.UUID) ([]UserSubscription, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.workspace_id, s.app_id, s.user_id, s.plan_id, p.slug, p.name, s.payment_account_id,
			s.provider, s.provider_customer_id, s.provider_subscription_id, s.status,
			s.cancel_at_period_end, s.current_period_start, s.current_period_end, s.cancelled_at, s.latest_invoice_id,
			s.created_at, s.updated_at
		FROM user_subscriptions s
		JOIN membership_plans p ON p.id = s.plan_id
		WHERE s.workspace_id = $1
		  AND ($2::uuid IS NULL OR s.user_id = $2)
		ORDER BY s.created_at DESC
	`, wsID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []UserSubscription{}
	for rows.Next() {
		var sub UserSubscription
		if err := rows.Scan(
			&sub.ID, &sub.WorkspaceID, &sub.AppID, &sub.UserID, &sub.PlanID, &sub.PlanSlug, &sub.PlanName, &sub.PaymentAccountID,
			&sub.Provider, &sub.ProviderCustomerID, &sub.ProviderSubscriptionID, &sub.Status,
			&sub.CancelAtPeriodEnd, &sub.CurrentPeriodStart, &sub.CurrentPeriodEnd, &sub.CancelledAt, &sub.LatestInvoiceID,
			&sub.CreatedAt, &sub.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

func (s *Service) loadSubscriptionForMutation(ctx context.Context, wsID, subID uuid.UUID, userID *uuid.UUID) (UserSubscription, error) {
	var sub UserSubscription
	err := s.pool.QueryRow(ctx, `
		SELECT s.id, s.workspace_id, s.app_id, s.user_id, s.plan_id, p.slug, p.name, s.payment_account_id,
			s.provider, s.provider_customer_id, s.provider_subscription_id, s.status,
			s.cancel_at_period_end, s.current_period_start, s.current_period_end, s.cancelled_at, s.latest_invoice_id,
			s.created_at, s.updated_at
		FROM user_subscriptions s
		JOIN membership_plans p ON p.id = s.plan_id
		WHERE s.id = $1 AND s.workspace_id = $2
		  AND ($3::uuid IS NULL OR s.user_id = $3)
	`, subID, wsID, userID).Scan(
		&sub.ID, &sub.WorkspaceID, &sub.AppID, &sub.UserID, &sub.PlanID, &sub.PlanSlug, &sub.PlanName, &sub.PaymentAccountID,
		&sub.Provider, &sub.ProviderCustomerID, &sub.ProviderSubscriptionID, &sub.Status,
		&sub.CancelAtPeriodEnd, &sub.CurrentPeriodStart, &sub.CurrentPeriodEnd, &sub.CancelledAt, &sub.LatestInvoiceID,
		&sub.CreatedAt, &sub.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserSubscription{}, ErrSubscriptionNotFound
		}
		return UserSubscription{}, err
	}
	return sub, nil
}

// CancelSubscription schedules period-end cancellation (default) or immediate cancellation.
func (s *Service) CancelSubscription(ctx context.Context, wsID, subID uuid.UUID, userID *uuid.UUID, immediate bool) (UserSubscription, error) {
	sub, err := s.loadSubscriptionForMutation(ctx, wsID, subID, userID)
	if err != nil {
		return UserSubscription{}, err
	}
	if sub.Status == "cancelled" {
		return sub, nil
	}

	if sub.Provider == "stripe" && sub.ProviderSubscriptionID != "" && sub.PaymentAccountID != nil {
		_, cfg, err := s.decryptActiveAccountByID(ctx, wsID, *sub.PaymentAccountID)
		if err != nil {
			return UserSubscription{}, err
		}
		if secretKey, _ := cfg["secret_key"].(string); strings.TrimSpace(secretKey) != "" {
			if immediate {
				if err := stripeCancelSubscriptionImmediate(ctx, s.client(), stripeAPIBase(cfg), secretKey, sub.ProviderSubscriptionID); err != nil {
					return UserSubscription{}, err
				}
			} else {
				if err := stripeUpdateSubscriptionCancelAtPeriodEnd(ctx, s.client(), stripeAPIBase(cfg), secretKey, sub.ProviderSubscriptionID, true); err != nil {
					return UserSubscription{}, err
				}
			}
		}
	}

	var query string
	if immediate {
		query = `
			UPDATE user_subscriptions
			SET status = 'cancelled', cancel_at_period_end = false, cancelled_at = NOW(), updated_at = NOW()
			WHERE id = $1
			RETURNING status, cancel_at_period_end, cancelled_at, updated_at
		`
	} else {
		query = `
			UPDATE user_subscriptions
			SET cancel_at_period_end = true, updated_at = NOW()
			WHERE id = $1
			RETURNING status, cancel_at_period_end, cancelled_at, updated_at
		`
	}
	if err := s.pool.QueryRow(ctx, query, sub.ID).Scan(&sub.Status, &sub.CancelAtPeriodEnd, &sub.CancelledAt, &sub.UpdatedAt); err != nil {
		return UserSubscription{}, err
	}
	return sub, nil
}

// ResumeSubscription clears cancel_at_period_end on an active subscription.
func (s *Service) ResumeSubscription(ctx context.Context, wsID, subID uuid.UUID, userID *uuid.UUID) (UserSubscription, error) {
	sub, err := s.loadSubscriptionForMutation(ctx, wsID, subID, userID)
	if err != nil {
		return UserSubscription{}, err
	}
	if sub.Status != "active" || !sub.CancelAtPeriodEnd {
		return UserSubscription{}, ErrSubscriptionInvalidState
	}

	if sub.Provider == "stripe" && sub.ProviderSubscriptionID != "" && sub.PaymentAccountID != nil {
		_, cfg, err := s.decryptActiveAccountByID(ctx, wsID, *sub.PaymentAccountID)
		if err != nil {
			return UserSubscription{}, err
		}
		if secretKey, _ := cfg["secret_key"].(string); strings.TrimSpace(secretKey) != "" {
			if err := stripeUpdateSubscriptionCancelAtPeriodEnd(ctx, s.client(), stripeAPIBase(cfg), secretKey, sub.ProviderSubscriptionID, false); err != nil {
				return UserSubscription{}, err
			}
		}
	}

	err = s.pool.QueryRow(ctx, `
		UPDATE user_subscriptions
		SET cancel_at_period_end = false, updated_at = NOW()
		WHERE id = $1
		RETURNING cancel_at_period_end, updated_at
	`, sub.ID).Scan(&sub.CancelAtPeriodEnd, &sub.UpdatedAt)
	return sub, err
}

func (s *Service) bindStripeCheckoutSubscription(ctx context.Context, wsID uuid.UUID, localSubIDStr, providerSubID, customerID string) (*UserSubscription, error) {
	localID, err := uuid.Parse(strings.TrimSpace(localSubIDStr))
	if err != nil {
		return nil, ErrSubscriptionNotFound
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE user_subscriptions
		SET provider_subscription_id = COALESCE(NULLIF($3, ''), provider_subscription_id),
		    provider_customer_id = COALESCE(NULLIF($4, ''), provider_customer_id),
		    updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2
	`, localID, wsID, strings.TrimSpace(providerSubID), strings.TrimSpace(customerID)); err != nil {
		return nil, err
	}
	sub, err := s.loadSubscriptionForMutation(ctx, wsID, localID, nil)
	if err != nil {
		return nil, err
	}
	return &sub, nil
}

func (s *Service) resolveSubscriptionRow(ctx context.Context, wsID uuid.UUID, provider, providerSubID, fallbackSubID string) (UserSubscription, MembershipPlan, error) {
	var (
		sub  UserSubscription
		plan MembershipPlan
	)
	var fallbackUUID uuid.UUID
	if parsed, err := uuid.Parse(strings.TrimSpace(fallbackSubID)); err == nil {
		fallbackUUID = parsed
	}
	err := s.pool.QueryRow(ctx, `
		SELECT s.id, s.workspace_id, s.app_id, s.user_id, s.plan_id, s.payment_account_id,
			s.provider, s.provider_customer_id, s.provider_subscription_id, s.status,
			s.cancel_at_period_end, s.current_period_start, s.current_period_end, s.cancelled_at, s.latest_invoice_id,
			s.created_at, s.updated_at,
			p.id, p.slug, p.name, p.billing_interval, p.monthly_credit_nano_usd, p.monthly_request_quota
		FROM user_subscriptions s
		JOIN membership_plans p ON p.id = s.plan_id
		WHERE s.workspace_id = $1
		  AND (
			($2 <> '' AND s.provider = $3 AND s.provider_subscription_id = $2)
			OR ($4::uuid IS NOT NULL AND s.id = $4)
		  )
		ORDER BY s.created_at DESC
		LIMIT 1
	`, wsID, strings.TrimSpace(providerSubID), provider, nullUUIDIfNil(fallbackUUID)).Scan(
		&sub.ID, &sub.WorkspaceID, &sub.AppID, &sub.UserID, &sub.PlanID, &sub.PaymentAccountID,
		&sub.Provider, &sub.ProviderCustomerID, &sub.ProviderSubscriptionID, &sub.Status,
		&sub.CancelAtPeriodEnd, &sub.CurrentPeriodStart, &sub.CurrentPeriodEnd, &sub.CancelledAt, &sub.LatestInvoiceID,
		&sub.CreatedAt, &sub.UpdatedAt,
		&plan.ID, &plan.Slug, &plan.Name, &plan.BillingInterval, &plan.MonthlyCreditNanoUSD, &plan.MonthlyRequestQuota,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserSubscription{}, MembershipPlan{}, ErrSubscriptionNotFound
		}
		return UserSubscription{}, MembershipPlan{}, err
	}
	sub.PlanSlug = plan.Slug
	sub.PlanName = plan.Name
	return sub, plan, nil
}

// settleSubscriptionInvoicePaid deduplicates on (workspace_id, provider, provider_invoice_id)
// so duplicate webhooks or replays never grant duplicate credits or quota allowances.
// The invoice claim, subscription update, wallet credit and quota grant commit in one
// transaction, so a transient failure rolls all of them back for a later retry.
func (s *Service) settleSubscriptionInvoicePaid(
	ctx context.Context,
	wsID uuid.UUID,
	provider, invoiceID, providerSubID, fallbackSubID string,
	amountPaid int64,
	currency string,
	periodStart, periodEnd *time.Time,
) (*UserSubscription, error) {
	invoiceID = strings.TrimSpace(invoiceID)
	if invoiceID == "" {
		return nil, errors.New("invoice missing id")
	}
	sub, plan, err := s.resolveSubscriptionRow(ctx, wsID, provider, providerSubID, fallbackSubID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(currency) == "" {
		currency = "USD"
	}

	alreadySettled := false
	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var claimedInvoiceRowID uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO subscription_invoices (
				id, subscription_id, workspace_id, app_id, user_id,
				provider, provider_invoice_id, status, amount_minor, currency, period_start, period_end
			) VALUES ($1,$2,$3,$4,$5,$6,$7,'paid',$8,$9,$10,$11)
			ON CONFLICT (workspace_id, provider, provider_invoice_id) DO NOTHING
			RETURNING id
		`, uuid.New(), sub.ID, sub.WorkspaceID, sub.AppID, sub.UserID,
			provider, invoiceID, amountPaid, strings.ToUpper(currency), periodStart, periodEnd,
		).Scan(&claimedInvoiceRowID)
		if errors.Is(err, pgx.ErrNoRows) {
			alreadySettled = true
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			UPDATE user_subscriptions
			SET status = 'active',
			    provider_subscription_id = COALESCE(NULLIF($2, ''), provider_subscription_id),
			    current_period_start = COALESCE($3, current_period_start),
			    current_period_end = COALESCE($4, current_period_end),
			    latest_invoice_id = $5,
			    updated_at = NOW()
			WHERE id = $1
			RETURNING status, provider_subscription_id, current_period_start, current_period_end, latest_invoice_id, updated_at
		`, sub.ID, strings.TrimSpace(providerSubID), periodStart, periodEnd, invoiceID).Scan(
			&sub.Status, &sub.ProviderSubscriptionID, &sub.CurrentPeriodStart, &sub.CurrentPeriodEnd, &sub.LatestInvoiceID, &sub.UpdatedAt,
		); err != nil {
			return err
		}

		if plan.MonthlyCreditNanoUSD > 0 {
			if _, err := billing.ApplyBalanceTx(ctx, tx, billing.CreditInput{
				WorkspaceID:    sub.WorkspaceID,
				AppID:          sub.AppID,
				UserID:         sub.UserID,
				AmountNanoUSD:  plan.MonthlyCreditNanoUSD,
				EntryType:      "recharge",
				IdempotencyKey: fmt.Sprintf("sub_invoice:%s:%s", provider, invoiceID),
				ReferenceType:  "subscription_invoice",
				ReferenceID:    claimedInvoiceRowID.String(),
				Metadata: map[string]any{
					"plan_id":             plan.ID,
					"plan_slug":           plan.Slug,
					"provider_invoice_id": invoiceID,
				},
			}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE subscription_invoices SET credited_nano_usd = $2 WHERE id = $1`, claimedInvoiceRowID, plan.MonthlyCreditNanoUSD); err != nil {
				return err
			}
		}

		if plan.MonthlyRequestQuota > 0 {
			grant, err := billing.CreateQuotaGrantTx(ctx, tx, billing.CreateQuotaGrantInput{
				WorkspaceID: sub.WorkspaceID,
				AppID:       sub.AppID,
				UserID:      sub.UserID,
				Name:        fmt.Sprintf("%s (%s)", plan.Name, invoiceID),
				LimitCount:  plan.MonthlyRequestQuota,
				ExpiresAt:   periodEnd,
			})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE subscription_invoices SET quota_grant_id = $2 WHERE id = $1`, claimedInvoiceRowID, grant.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if alreadySettled {
		cur, err := s.loadSubscriptionForMutation(ctx, wsID, sub.ID, nil)
		if err != nil {
			return nil, err
		}
		return &cur, nil
	}
	return &sub, nil
}

func (s *Service) reconcileStripeInvoiceFailed(ctx context.Context, wsID uuid.UUID, invoiceID, providerSubID, fallbackSubID string, amountDue int64, currency string) (*UserSubscription, error) {
	sub, _, err := s.resolveSubscriptionRow(ctx, wsID, "stripe", providerSubID, fallbackSubID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(currency) == "" {
		currency = "USD"
	}
	_, _ = s.pool.Exec(ctx, `
		INSERT INTO subscription_invoices (
			id, subscription_id, workspace_id, app_id, user_id,
			provider, provider_invoice_id, status, amount_minor, currency
		) VALUES ($1,$2,$3,$4,$5,'stripe',$6,'failed',$7,$8)
		ON CONFLICT (workspace_id, provider, provider_invoice_id) DO NOTHING
	`, uuid.New(), sub.ID, sub.WorkspaceID, sub.AppID, sub.UserID, strings.TrimSpace(invoiceID), amountDue, strings.ToUpper(currency))

	err = s.pool.QueryRow(ctx, `
		UPDATE user_subscriptions
		SET status = 'past_due',
		    latest_invoice_id = COALESCE(NULLIF($2, ''), latest_invoice_id),
		    updated_at = NOW()
		WHERE id = $1
		RETURNING status, latest_invoice_id, updated_at
	`, sub.ID, strings.TrimSpace(invoiceID)).Scan(&sub.Status, &sub.LatestInvoiceID, &sub.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &sub, nil
}

func (s *Service) reconcileStripeSubscriptionSync(
	ctx context.Context,
	wsID uuid.UUID,
	providerSubID, fallbackSubID, stripeStatus string,
	cancelAtPeriodEnd bool,
	periodStart, periodEnd *time.Time,
	deleted bool,
) (*UserSubscription, error) {
	sub, _, err := s.resolveSubscriptionRow(ctx, wsID, "stripe", providerSubID, fallbackSubID)
	if err != nil {
		return nil, err
	}

	localStatus := sub.Status
	if deleted {
		localStatus = "cancelled"
		cancelAtPeriodEnd = false
	} else {
		switch strings.ToLower(strings.TrimSpace(stripeStatus)) {
		case "active", "trialing":
			localStatus = "active"
		case "past_due", "unpaid":
			localStatus = "past_due"
		case "canceled", "cancelled", "incomplete_expired":
			localStatus = "cancelled"
		case "incomplete":
			localStatus = "incomplete"
		}
	}

	var cancelledAtArg any
	if localStatus == "cancelled" {
		now := time.Now().UTC()
		cancelledAtArg = now
	}
	err = s.pool.QueryRow(ctx, `
		UPDATE user_subscriptions
		SET status = $2,
		    cancel_at_period_end = $3,
		    current_period_start = COALESCE($4, current_period_start),
		    current_period_end = COALESCE($5, current_period_end),
		    cancelled_at = COALESCE(cancelled_at, $6),
		    updated_at = NOW()
		WHERE id = $1
		RETURNING status, cancel_at_period_end, current_period_start, current_period_end, cancelled_at, updated_at
	`, sub.ID, localStatus, cancelAtPeriodEnd, periodStart, periodEnd, cancelledAtArg).Scan(
		&sub.Status, &sub.CancelAtPeriodEnd, &sub.CurrentPeriodStart, &sub.CurrentPeriodEnd, &sub.CancelledAt, &sub.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &sub, nil
}
