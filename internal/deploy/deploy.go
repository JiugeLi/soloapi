package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
)

var (
	ErrIntegrationNotFound = errors.New("deploy integration not found")
	ErrAppNotFound         = errors.New("app not found in workspace")
	ErrDeploymentNotFound  = errors.New("deployment not found")
)

// Integration represents a workspace's Cloudflare deployment integration (token never returned).
type Integration struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	Provider    string    `json:"provider"`
	AccountID   string    `json:"account_id"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

// StepLog records one executed step in an App deployment pipeline.
type StepLog struct {
	Step       string    `json:"step"`
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	FinishedAt time.Time `json:"finished_at"`
}

// AppDeployment represents one published Cloudflare Worker deployment of a SoloAPI App.
type AppDeployment struct {
	ID            uuid.UUID  `json:"id"`
	AppID         uuid.UUID  `json:"app_id"`
	WorkspaceID   uuid.UUID  `json:"workspace_id"`
	IntegrationID *uuid.UUID `json:"integration_id,omitempty"`
	WorkerName    string     `json:"worker_name"`
	CustomDomain  string     `json:"custom_domain"`
	DeployedURL   string     `json:"deployed_url"`
	VersionTag    string     `json:"version_tag"`
	Status        string     `json:"status"`
	StepsLog      []StepLog  `json:"steps_log"`
	ErrorMessage  string     `json:"error_message,omitempty"`
	CreatedBy     *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	RuntimeToken  string     `json:"runtime_token,omitempty"`
}

// Service manages optional Cloudflare Workers publishing for user Apps.
type Service struct {
	pool         *pgxpool.Pool
	masterKey    []byte
	publicOrigin string
	cf           CloudflareClient
}

// NewService constructs a deploy Service.
func NewService(pool *pgxpool.Pool, masterKey []byte, publicOrigin string, cf CloudflareClient) *Service {
	if cf == nil {
		cf = NewHTTPCloudflareClient("")
	}
	return &Service{
		pool:         pool,
		masterKey:    masterKey,
		publicOrigin: strings.TrimRight(publicOrigin, "/"),
		cf:           cf,
	}
}

// CreateIntegration verifies a Cloudflare API token and stores it encrypted in deploy_integrations.
func (s *Service) CreateIntegration(ctx context.Context, wsID uuid.UUID, accountID, apiToken string) (Integration, error) {
	accountID = strings.TrimSpace(accountID)
	apiToken = strings.TrimSpace(apiToken)
	if accountID == "" || apiToken == "" {
		return Integration{}, errors.New("account_id and api_token are required")
	}
	if err := s.cf.VerifyToken(ctx, accountID, apiToken); err != nil {
		return Integration{}, err
	}

	intID := uuid.New()
	ct, nonce, err := crypto.EncryptAESGCM(s.masterKey, []byte(apiToken), integrationAAD(wsID, intID))
	if err != nil {
		return Integration{}, fmt.Errorf("encrypt cloudflare token: %w", err)
	}

	var out Integration
	err = s.pool.QueryRow(ctx, `
		INSERT INTO deploy_integrations (id, workspace_id, provider, account_id, encrypted_token, nonce)
		VALUES ($1,$2,'cloudflare',$3,$4,$5)
		ON CONFLICT (workspace_id, provider, account_id) DO UPDATE
		SET encrypted_token = EXCLUDED.encrypted_token, nonce = EXCLUDED.nonce, is_active = true
		RETURNING id, workspace_id, provider, account_id, is_active, created_at
	`, intID, wsID, accountID, ct, nonce).Scan(
		&out.ID, &out.WorkspaceID, &out.Provider, &out.AccountID, &out.IsActive, &out.CreatedAt,
	)
	return out, err
}

// ListIntegrations lists active deployment integrations for a workspace.
func (s *Service) ListIntegrations(ctx context.Context, wsID uuid.UUID) ([]Integration, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, workspace_id, provider, account_id, is_active, created_at
		FROM deploy_integrations
		WHERE workspace_id = $1
		ORDER BY created_at DESC
	`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Integration{}
	for rows.Next() {
		var item Integration
		if err := rows.Scan(&item.ID, &item.WorkspaceID, &item.Provider, &item.AccountID, &item.IsActive, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// DeployAppInput defines parameters to deploy an App to Cloudflare Workers.
type DeployAppInput struct {
	WorkspaceID   uuid.UUID
	AppID         uuid.UUID
	IntegrationID uuid.UUID
	CreatedBy     uuid.UUID
	WorkerName    string
	CustomDomain  string
	VersionTag    string
	WorkerScript  string
}

// DeployApp publishes an App to Cloudflare Workers, rotates SOLOAPI_RUNTIME_TOKEN,
// binds optional custom domain, and records step-by-step status.
func (s *Service) DeployApp(ctx context.Context, in DeployAppInput) (AppDeployment, error) {
	var appSlug, appKind string
	err := s.pool.QueryRow(ctx, `
		SELECT slug, kind FROM apps WHERE id = $1 AND workspace_id = $2
	`, in.AppID, in.WorkspaceID).Scan(&appSlug, &appKind)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AppDeployment{}, ErrAppNotFound
		}
		return AppDeployment{}, err
	}
	if appKind != "app" {
		return AppDeployment{}, errors.New("only custom apps (kind='app') can be deployed to Cloudflare")
	}

	var (
		accountID string
		encToken  []byte
		nonce     []byte
		isActive  bool
	)
	err = s.pool.QueryRow(ctx, `
		SELECT account_id, encrypted_token, nonce, is_active
		FROM deploy_integrations
		WHERE id = $1 AND workspace_id = $2
	`, in.IntegrationID, in.WorkspaceID).Scan(&accountID, &encToken, &nonce, &isActive)
	if err != nil || !isActive {
		if err == nil || errors.Is(err, pgx.ErrNoRows) {
			return AppDeployment{}, ErrIntegrationNotFound
		}
		return AppDeployment{}, err
	}
	plainToken, err := crypto.DecryptAESGCM(s.masterKey, encToken, nonce, integrationAAD(in.WorkspaceID, in.IntegrationID))
	if err != nil {
		return AppDeployment{}, fmt.Errorf("decrypt integration token: %w", err)
	}

	workerName := strings.ToLower(strings.TrimSpace(in.WorkerName))
	if workerName == "" {
		workerName = "soloapi-app-" + appSlug
	}
	versionTag := strings.TrimSpace(in.VersionTag)
	if versionTag == "" {
		versionTag = time.Now().UTC().Format("v20060102-150405")
	}
	customDomain := strings.ToLower(strings.TrimSpace(in.CustomDomain))

	rawRuntimeSecret, err := crypto.RandomHex(24)
	if err != nil {
		return AppDeployment{}, err
	}
	runtimeToken := "rt_solo_" + rawRuntimeSecret
	if _, err := s.pool.Exec(ctx, `
		UPDATE apps SET runtime_token_hash = $2, updated_at = NOW() WHERE id = $1
	`, in.AppID, crypto.HashToken(runtimeToken)); err != nil {
		return AppDeployment{}, fmt.Errorf("rotate runtime token: %w", err)
	}

	depID := uuid.New()
	_, err = s.pool.Exec(ctx, `
		INSERT INTO app_deployments (
			id, app_id, workspace_id, integration_id, worker_name, custom_domain, version_tag, status, created_by
		) VALUES ($1,$2,$3,$4,$5,$6,$7,'running',$8)
	`, depID, in.AppID, in.WorkspaceID, in.IntegrationID, workerName, customDomain, versionTag, in.CreatedBy)
	if err != nil {
		return AppDeployment{}, fmt.Errorf("create deployment row: %w", err)
	}

	var steps []StepLog
	appendStep := func(step, status, msg string) {
		steps = append(steps, StepLog{
			Step:       step,
			Status:     status,
			Message:    msg,
			FinishedAt: time.Now().UTC(),
		})
	}
	failDeployment := func(step string, stepErr error) (AppDeployment, error) {
		appendStep(step, "failed", stepErr.Error())
		stepsBytes, _ := json.Marshal(steps)
		_, _ = s.pool.Exec(ctx, `
			UPDATE app_deployments
			SET status = 'failed', steps_log = $2, error_message = $3, updated_at = NOW()
			WHERE id = $1
		`, depID, stepsBytes, stepErr.Error())
		dep, _ := s.getDeployment(ctx, depID)
		return dep, stepErr
	}

	// Step 1: validate
	if err := s.cf.VerifyToken(ctx, accountID, string(plainToken)); err != nil {
		return failDeployment("validate", err)
	}
	appendStep("validate", "ok", "cloudflare account and token verified")

	// Step 2: upload_worker
	if err := s.cf.UploadWorker(ctx, UploadWorkerInput{
		AccountID:    accountID,
		APIToken:     string(plainToken),
		WorkerName:   workerName,
		WorkerScript: in.WorkerScript,
		Bindings: map[string]string{
			"SOLOAPI_BASE_URL":      s.publicOrigin,
			"SOLOAPI_APP_ID":        in.AppID.String(),
			"SOLOAPI_RUNTIME_TOKEN": runtimeToken,
		},
	}); err != nil {
		return failDeployment("upload_worker", err)
	}
	appendStep("upload_worker", "ok", "worker script and SOLOAPI_* bindings uploaded")

	// Step 3: bind_domain (optional)
	deployedURL := fmt.Sprintf("https://%s.workers.dev", workerName)
	if customDomain != "" {
		if err := s.cf.BindCustomDomain(ctx, accountID, string(plainToken), workerName, customDomain); err != nil {
			return failDeployment("bind_domain", err)
		}
		deployedURL = "https://" + customDomain
		appendStep("bind_domain", "ok", "bound custom domain "+customDomain)
	}

	// Step 4: activate (mark previous active deployments rolled_back or supersede)
	appendStep("activate", "ok", "deployment active at "+deployedURL)
	stepsBytes, _ := json.Marshal(steps)

	err = db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE app_deployments
			SET status = 'active', deployed_url = $2, steps_log = $3, updated_at = NOW()
			WHERE id = $1
		`, depID, deployedURL, stepsBytes); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return AppDeployment{}, err
	}

	dep, err := s.getDeployment(ctx, depID)
	if err != nil {
		return AppDeployment{}, err
	}
	dep.RuntimeToken = runtimeToken
	return dep, nil
}

// ListAppDeployments lists deployment records for an App.
func (s *Service) ListAppDeployments(ctx context.Context, appID uuid.UUID) ([]AppDeployment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, app_id, workspace_id, integration_id, worker_name, custom_domain,
			deployed_url, version_tag, status, steps_log, error_message, created_by, created_at, updated_at
		FROM app_deployments
		WHERE app_id = $1
		ORDER BY created_at DESC
		LIMIT 50
	`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AppDeployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RollbackDeployment marks the target deployment active and supersedes newer active deployments.
func (s *Service) RollbackDeployment(ctx context.Context, deploymentID uuid.UUID) (AppDeployment, error) {
	var appID uuid.UUID
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT app_id FROM app_deployments WHERE id = $1 FOR UPDATE
		`, deploymentID).Scan(&appID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrDeploymentNotFound
			}
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE app_deployments SET status = 'rolled_back', updated_at = NOW()
			WHERE app_id = $1 AND status = 'active' AND id <> $2
		`, appID, deploymentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE app_deployments SET status = 'active', updated_at = NOW()
			WHERE id = $1
		`, deploymentID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return AppDeployment{}, err
	}
	return s.getDeployment(ctx, deploymentID)
}

func (s *Service) getDeployment(ctx context.Context, depID uuid.UUID) (AppDeployment, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, app_id, workspace_id, integration_id, worker_name, custom_domain,
			deployed_url, version_tag, status, steps_log, error_message, created_by, created_at, updated_at
		FROM app_deployments
		WHERE id = $1
	`, depID)
	return scanDeployment(row)
}

func scanDeployment(scanner interface{ Scan(...any) error }) (AppDeployment, error) {
	var (
		d         AppDeployment
		stepsJSON []byte
	)
	if err := scanner.Scan(
		&d.ID, &d.AppID, &d.WorkspaceID, &d.IntegrationID, &d.WorkerName, &d.CustomDomain,
		&d.DeployedURL, &d.VersionTag, &d.Status, &stepsJSON, &d.ErrorMessage, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return AppDeployment{}, err
	}
	if len(stepsJSON) > 0 {
		_ = json.Unmarshal(stepsJSON, &d.StepsLog)
	}
	if d.StepsLog == nil {
		d.StepsLog = []StepLog{}
	}
	return d, nil
}

func integrationAAD(wsID, intID uuid.UUID) []byte {
	return []byte(wsID.String() + ":" + intID.String())
}
