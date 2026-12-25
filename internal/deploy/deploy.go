package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
)

var (
	ErrIntegrationNotFound        = errors.New("deploy integration not found")
	ErrAppNotFound                = errors.New("app not found in workspace")
	ErrDeploymentNotFound         = errors.New("deployment not found")
	ErrDeploymentInProgress       = errors.New("another deployment or rollback is already in progress for this app")
	ErrInvalidRollbackTarget      = errors.New("only previously active deployments with a valid worker version can be rolled back to")
	ErrAlreadyActive              = errors.New("deployment is already active")
	ErrRollbackVerificationFailed = errors.New("remote cloudflare active version did not match rollback target")
)

// deployCols lists the columns scanned into AppDeployment.
const deployCols = `id, app_id, workspace_id, integration_id, worker_name, custom_domain,
	deployed_url, version_tag, worker_version_id, script_sha256, rollback_from_id,
	verified_at, status, steps_log, error_message, created_by, created_at, updated_at, runtime_token_hash`

const (
	verifyActiveAttempts = 3
	verifyActiveBackoff  = 250 * time.Millisecond
	restoreTimeout       = 10 * time.Second
	// operationTimeout bounds a deployment or rollback after its in-flight row is committed.
	// The operation is detached from the request context so a client disconnect cannot leave
	// the row stuck in running/rolling_back and block every later deploy with a conflict.
	operationTimeout = 5 * time.Minute
	// statusWriteTimeout bounds terminal status writes so a failed or timed-out operation still
	// records its outcome even after the operation context itself has ended.
	statusWriteTimeout = 15 * time.Second
	// inflightStaleAfter is how old an in-flight row must be before it can be reclaimed.
	// Deployments and rollbacks are bounded by operationTimeout once their row is committed
	// and refresh updated_at as they progress, so a row still running/rolling_back after
	// this window cannot belong to a live operation. Without this bound, a row orphaned by
	// a crash or a failed terminal status write would permanently block the App's later
	// deployments and rollbacks on the one-inflight-per-App index.
	inflightStaleAfter = operationTimeout + time.Minute
	// staleReconcileTimeout bounds each remote active-version read (and optional restore)
	// performed while reclaiming a stale in-flight row, so a slow Cloudflare API cannot
	// stall the next deploy or rollback.
	staleReconcileTimeout = 5 * time.Second
)

type sqlExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// reclaimStaleInflightRows marks orphaned in-flight rows as terminal so the
// one-inflight-per-App index stops rejecting later deployments and rollbacks. A stale
// running deployment becomes failed; a stale rolling_back rollback returns to its
// pre-claim rolled_back state. Both carry a retry instruction. A nil appID sweeps
// every App. Rows younger than inflightStaleAfter are never touched.
func reclaimStaleInflightRows(ctx context.Context, q sqlExecer, appID *uuid.UUID) (int64, error) {
	var appParam any
	if appID != nil {
		appParam = *appID
	}
	tag, err := q.Exec(ctx, `
		UPDATE app_deployments
		SET status = CASE WHEN status = 'rolling_back' THEN 'rolled_back' ELSE 'failed' END,
			error_message = CASE WHEN status = 'rolling_back'
				THEN 'rollback was interrupted before completion; retry the rollback'
				ELSE 'deployment was interrupted before completion; retry the deployment' END,
			updated_at = NOW()
		WHERE status IN ('running', 'rolling_back')
		  AND updated_at < NOW() - $1::int * interval '1 second'
		  AND ($2::uuid IS NULL OR app_id = $2::uuid)
	`, int(inflightStaleAfter/time.Second), appParam)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// staleInflightCandidate is a stale in-flight row whose interrupted operation may already
// have activated its recorded remote version.
type staleInflightCandidate struct {
	id              uuid.UUID
	appID           uuid.UUID
	workspaceID     uuid.UUID
	integrationID   *uuid.UUID
	workerName      string
	workerVersionID string
	wasRollback     bool
}

// staleInflightCandidates lists stale in-flight rows that recorded a remote version, so
// recovery can compare the remote active version before only clearing the local row.
func (s *Service) staleInflightCandidates(ctx context.Context, appID *uuid.UUID) ([]staleInflightCandidate, error) {
	var appParam any
	if appID != nil {
		appParam = *appID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, app_id, workspace_id, integration_id, worker_name, worker_version_id,
		       status = 'rolling_back'
		FROM app_deployments
		WHERE status IN ('running', 'rolling_back')
		  AND updated_at < NOW() - $1::int * interval '1 second'
		  AND integration_id IS NOT NULL
		  AND COALESCE(worker_version_id, '') <> ''
		  AND ($2::uuid IS NULL OR app_id = $2::uuid)
	`, int(inflightStaleAfter/time.Second), appParam)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []staleInflightCandidate
	for rows.Next() {
		var c staleInflightCandidate
		if err := rows.Scan(&c.id, &c.appID, &c.workspaceID, &c.integrationID, &c.workerName, &c.workerVersionID, &c.wasRollback); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// reconcileStaleRemote compares the remote active Worker version against the version an
// interrupted deployment or rollback recorded. Activation happens before verification and
// before the App token switch, so a process that dies in between leaves the remote Worker
// serving a version whose token Core has not accepted. When the remote still serves that
// version, re-activate the previously recorded active version so the live App keeps
// matching the accepted token. It returns the error message for the reclaimed row and
// whether remote state needed reconciliation. On any read failure the caller keeps the
// generic retry message, which matches the behavior without remote verification.
func (s *Service) reconcileStaleRemote(ctx context.Context, c staleInflightCandidate) (string, bool) {
	action := "deployment"
	retry := "retry the deployment"
	restoredPrefix := "restored previous active version "
	if c.wasRollback {
		action = "rollback"
		retry = "retry the rollback"
		restoredPrefix = "restored active version "
	}
	defaultMsg := action + " was interrupted before completion; " + retry
	if c.integrationID == nil {
		return defaultMsg, false
	}
	rctx, cancel := context.WithTimeout(ctx, staleReconcileTimeout)
	defer cancel()
	accountID, plainToken, err := s.loadIntegrationToken(rctx, c.workspaceID, *c.integrationID)
	if err != nil {
		return defaultMsg, false
	}
	var previousVersionID string
	if err := s.pool.QueryRow(rctx, `
		SELECT COALESCE(worker_version_id, '') FROM app_deployments
		WHERE app_id = $1 AND id <> $2 AND status = 'active' AND COALESCE(worker_version_id, '') <> ''
		ORDER BY updated_at DESC LIMIT 1
	`, c.appID, c.id).Scan(&previousVersionID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return defaultMsg, false
	}
	active, err := s.cf.GetActiveWorkerDeployment(rctx, accountID, plainToken, c.workerName)
	if err != nil {
		return defaultMsg, false
	}
	if active.VersionID != c.workerVersionID {
		return defaultMsg, false
	}
	if previousVersionID == "" {
		return fmt.Sprintf("%s was interrupted after activating version %s and there is no previous active version to restore; %s", action, c.workerVersionID, retry), true
	}
	if err := s.restoreActiveVersion(rctx, accountID, plainToken, c.workerName, previousVersionID); err != nil {
		return fmt.Sprintf("%s was interrupted after activating version %s; remote active version is unverified and restoring previous version %s failed: %v; %s", action, c.workerVersionID, previousVersionID, err, retry), true
	}
	return fmt.Sprintf("%s was interrupted after activating version %s; %s%s; %s", action, c.workerVersionID, restoredPrefix, previousVersionID, retry), true
}

// recoverStaleInflight reclaims orphaned in-flight rows and reconciles the remote Worker
// when the interrupted operation already activated its version.
func (s *Service) recoverStaleInflight(ctx context.Context, appID *uuid.UUID) (int64, error) {
	candidates, err := s.staleInflightCandidates(ctx, appID)
	if err != nil {
		return 0, err
	}
	messages := make(map[uuid.UUID]string)
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		if msg, ok := s.reconcileStaleRemote(ctx, c); ok {
			messages[c.id] = msg
		}
	}
	var total int64
	staleSecs := int(inflightStaleAfter / time.Second)
	for id, msg := range messages {
		tag, err := s.pool.Exec(ctx, `
			UPDATE app_deployments
			SET status = CASE WHEN status = 'rolling_back' THEN 'rolled_back' ELSE 'failed' END,
				error_message = $2, updated_at = NOW()
			WHERE id = $1 AND status IN ('running', 'rolling_back')
			  AND updated_at < NOW() - $3::int * interval '1 second'
		`, id, msg, staleSecs)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
	}
	rest, err := reclaimStaleInflightRows(ctx, s.pool, appID)
	if err != nil {
		return total, err
	}
	return total + rest, nil
}

// RecoverStaleInflight sweeps interrupted deployment and rollback rows at server startup
// so an App left blocked by a crashed process accepts new deploys or rollbacks without
// manual SQL, and restores the previously active version when the crashed operation had
// already activated a new remote version. It is safe to run alongside live requests and
// across instances because it only reclaims rows older than the bounded operation window.
func (s *Service) RecoverStaleInflight(ctx context.Context) (int64, error) {
	sweepCtx, cancel := context.WithTimeout(ctx, statusWriteTimeout)
	defer cancel()
	return s.recoverStaleInflight(sweepCtx, nil)
}

// detachedWriteContext returns a bounded context that is not cancelled when the caller or the
// operation context ends, so terminal deployment state is still persisted.
func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), statusWriteTimeout)
}

// getActiveVersionForVerify reads the remote active Worker deployment, retrying transient read
// errors so a brief Cloudflare API failure after activation does not decide the outcome.
func (s *Service) getActiveVersionForVerify(ctx context.Context, accountID, plainToken, workerName string) (ActiveWorkerDeployment, error) {
	var lastErr error
	for attempt := 1; attempt <= verifyActiveAttempts; attempt++ {
		active, err := s.cf.GetActiveWorkerDeployment(ctx, accountID, plainToken, workerName)
		if err == nil {
			return active, nil
		}
		lastErr = err
		if attempt == verifyActiveAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return ActiveWorkerDeployment{}, fmt.Errorf("%w (request cancelled while retrying: %v)", lastErr, ctx.Err())
		case <-time.After(verifyActiveBackoff):
		}
	}
	return ActiveWorkerDeployment{}, fmt.Errorf("%w (after %d attempts)", lastErr, verifyActiveAttempts)
}

// restoreActiveVersion best-effort re-activates the version that was live before an activation
// whose verification failed. It uses a detached context so a disconnected client cannot prevent
// the compensating request. The error reports whether the remote state was restored.
func (s *Service) restoreActiveVersion(ctx context.Context, accountID, plainToken, workerName, versionID string) error {
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	defer cancel()
	_, err := s.cf.ActivateWorkerVersion(restoreCtx, accountID, plainToken, workerName, versionID)
	return err
}

// Integration represents a workspace's Cloudflare deployment integration (token never returned).
type Integration struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	Provider    string    `json:"provider"`
	AccountID   string    `json:"account_id"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

// StepLog records one executed step in an App deployment or rollback pipeline.
type StepLog struct {
	Step       string    `json:"step"`
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	FinishedAt time.Time `json:"finished_at"`
}

// AppDeployment represents one published Cloudflare Worker deployment of a SoloAPI App.
type AppDeployment struct {
	ID              uuid.UUID  `json:"id"`
	AppID           uuid.UUID  `json:"app_id"`
	WorkspaceID     uuid.UUID  `json:"workspace_id"`
	IntegrationID   *uuid.UUID `json:"integration_id,omitempty"`
	WorkerName      string     `json:"worker_name"`
	CustomDomain    string     `json:"custom_domain"`
	DeployedURL     string     `json:"deployed_url"`
	VersionTag      string     `json:"version_tag"`
	WorkerVersionID string     `json:"worker_version_id"`
	ScriptSHA256    string     `json:"script_sha256"`
	RollbackFromID  *uuid.UUID `json:"rollback_from_id,omitempty"`
	VerifiedAt      *time.Time `json:"verified_at,omitempty"`
	Status          string     `json:"status"`
	StepsLog        []StepLog  `json:"steps_log"`
	ErrorMessage    string     `json:"error_message,omitempty"`
	CreatedBy       *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	RuntimeToken    string     `json:"runtime_token,omitempty"`

	// runtimeTokenHash is the hash of the SOLOAPI_RUNTIME_TOKEN bound into this
	// deployment's Worker version, kept server-side so rollback can restore it.
	runtimeTokenHash string
}

// Service manages optional Cloudflare Workers publishing and verified rollbacks for user Apps.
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

func (s *Service) loadIntegrationToken(ctx context.Context, wsID, integrationID uuid.UUID) (string, string, error) {
	var (
		accountID string
		encToken  []byte
		nonce     []byte
		isActive  bool
	)
	err := s.pool.QueryRow(ctx, `
		SELECT account_id, encrypted_token, nonce, is_active
		FROM deploy_integrations
		WHERE id = $1 AND workspace_id = $2
	`, integrationID, wsID).Scan(&accountID, &encToken, &nonce, &isActive)
	if err != nil || !isActive {
		if err == nil || errors.Is(err, pgx.ErrNoRows) {
			return "", "", ErrIntegrationNotFound
		}
		return "", "", err
	}
	plainToken, err := crypto.DecryptAESGCM(s.masterKey, encToken, nonce, integrationAAD(wsID, integrationID))
	if err != nil {
		return "", "", fmt.Errorf("decrypt integration token: %w", err)
	}
	return accountID, string(plainToken), nil
}

// DeployApp publishes an App version to Cloudflare Workers, activates and verifies it remotely,
// binds an optional custom domain, rotates SOLOAPI_RUNTIME_TOKEN, and records immutable version history.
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

	accountID, plainToken, err := s.loadIntegrationToken(ctx, in.WorkspaceID, in.IntegrationID)
	if err != nil {
		return AppDeployment{}, err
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

	script := in.WorkerScript
	if strings.TrimSpace(script) == "" {
		script = StarterWorkerScript
	}
	sum := sha256.Sum256([]byte(script))
	scriptSHA := hex.EncodeToString(sum[:])

	rawRuntimeSecret, err := crypto.RandomHex(24)
	if err != nil {
		return AppDeployment{}, err
	}
	runtimeToken := "rt_solo_" + rawRuntimeSecret
	tokenHash := crypto.HashToken(runtimeToken)

	depID := uuid.New()
	// Create the in-flight row on a context detached from request cancellation: a client that
	// disconnects while the INSERT is in flight must not leave an orphaned running row either.
	insertCtx, cancelInsert := detachedWriteContext(ctx)
	defer cancelInsert()
	// Release rows orphaned by an earlier crash or failed terminal write before inserting,
	// otherwise the one-inflight-per-App index would reject this deploy forever.
	if _, err := s.recoverStaleInflight(insertCtx, &in.AppID); err != nil {
		return AppDeployment{}, fmt.Errorf("recover stale deployments: %w", err)
	}
	_, err = s.pool.Exec(insertCtx, `
		INSERT INTO app_deployments (
			id, app_id, workspace_id, integration_id, worker_name, custom_domain, version_tag,
			script_sha256, script_content, status, created_by, runtime_token_hash
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'running',$10,$11)
	`, depID, in.AppID, in.WorkspaceID, in.IntegrationID, workerName, customDomain, versionTag, scriptSHA, script, in.CreatedBy, tokenHash)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "app_deployments_one_inflight_per_app_idx" {
			return AppDeployment{}, ErrDeploymentInProgress
		}
		return AppDeployment{}, fmt.Errorf("create deployment row: %w", err)
	}

	// Once the running row is committed the deployment is a durable remote operation. Detach
	// it from the client request so a disconnect cannot abandon it half-applied or leave the
	// row holding the per-App in-flight slot.
	opCtx, cancelOp := context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
	defer cancelOp()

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
		writeCtx, cancelWrite := detachedWriteContext(opCtx)
		defer cancelWrite()
		_, _ = s.pool.Exec(writeCtx, `
			UPDATE app_deployments
			SET status = 'failed', steps_log = $2, error_message = $3, updated_at = NOW()
			WHERE id = $1
		`, depID, stepsBytes, stepErr.Error())
		dep, _ := s.getDeployment(writeCtx, depID)
		return dep, stepErr
	}

	// Step 1: validate
	if err := s.cf.VerifyToken(opCtx, accountID, plainToken); err != nil {
		return failDeployment("validate", err)
	}
	appendStep("validate", "ok", "cloudflare account and token verified")

	// Step 2: upload_worker version
	uploadRes, err := s.cf.UploadWorker(opCtx, UploadWorkerInput{
		AccountID:    accountID,
		APIToken:     plainToken,
		WorkerName:   workerName,
		WorkerScript: script,
		VersionTag:   versionTag,
		Bindings: map[string]string{
			"SOLOAPI_BASE_URL":      s.publicOrigin,
			"SOLOAPI_APP_ID":        in.AppID.String(),
			"SOLOAPI_RUNTIME_TOKEN": runtimeToken,
		},
	})
	if err != nil {
		return failDeployment("upload_worker", err)
	}
	if _, err := s.pool.Exec(opCtx, `
		UPDATE app_deployments SET worker_version_id = $2, updated_at = NOW() WHERE id = $1
	`, depID, uploadRes.VersionID); err != nil {
		return failDeployment("upload_worker", err)
	}
	appendStep("upload_worker", "ok", "uploaded immutable version "+uploadRes.VersionID)

	// Remember the version currently active remotely so a verification failure after activation
	// can restore it instead of leaving the remote Worker on a token Core does not accept.
	var previousVersionID string
	if err := s.pool.QueryRow(opCtx, `
		SELECT COALESCE(worker_version_id, '') FROM app_deployments
		WHERE app_id = $1 AND status = 'active' AND id <> $2 AND COALESCE(worker_version_id, '') <> ''
		ORDER BY updated_at DESC LIMIT 1
	`, in.AppID, depID).Scan(&previousVersionID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return failDeployment("load_previous_active", fmt.Errorf("load previous active version: %w", err))
	}

	// Step 3: activate_version
	if _, err := s.cf.ActivateWorkerVersion(opCtx, accountID, plainToken, workerName, uploadRes.VersionID); err != nil {
		return failDeployment("activate_version", err)
	}
	appendStep("activate_version", "ok", "activated version "+uploadRes.VersionID)

	// Step 4: verify_active remotely
	activeDep, err := s.getActiveVersionForVerify(opCtx, accountID, plainToken, workerName)
	if err != nil {
		// Activation completed but the remote active version could not be read. The Worker may
		// already serve the new version, whose runtime token Core has not accepted. Restore the
		// previously active version when one exists; retrying the deployment is always safe.
		if previousVersionID != "" {
			if restoreErr := s.restoreActiveVersion(opCtx, accountID, plainToken, workerName, previousVersionID); restoreErr != nil {
				appendStep("restore_previous_active", "failed", restoreErr.Error())
				return failDeployment("verify_active", fmt.Errorf("%w; remote active version is unverified and restoring previous version %s failed: %v; retry the deployment", err, previousVersionID, restoreErr))
			}
			appendStep("restore_previous_active", "ok", "re-activated previous version "+previousVersionID)
			return failDeployment("verify_active", fmt.Errorf("%w; restored previous active version %s; retry the deployment", err, previousVersionID))
		}
		return failDeployment("verify_active", fmt.Errorf("%w; remote active version is unverified; retry the deployment", err))
	}
	if activeDep.VersionID != uploadRes.VersionID {
		return failDeployment("verify_active", fmt.Errorf("expected active version %s, got %s", uploadRes.VersionID, activeDep.VersionID))
	}
	appendStep("verify_active", "ok", "verified remote version "+activeDep.VersionID)
	// The uploaded version is now the remote active version, so its bound token becomes the
	// App's accepted runtime token. Persisting it here, before optional domain binding, keeps
	// the live worker authenticated if bind_domain fails. Failures before this point leave
	// apps.runtime_token_hash on the previously live deployment.
	if _, err := s.pool.Exec(opCtx, `
		UPDATE apps SET runtime_token_hash = $2, updated_at = NOW() WHERE id = $1
	`, in.AppID, tokenHash); err != nil {
		return failDeployment("verify_active", fmt.Errorf("activate runtime token: %w", err))
	}

	// Step 5: bind_domain (optional)
	deployedURL := fmt.Sprintf("https://%s.workers.dev", workerName)
	if customDomain != "" {
		if err := s.cf.BindCustomDomain(opCtx, accountID, plainToken, workerName, customDomain); err != nil {
			return failDeployment("bind_domain", err)
		}
		deployedURL = "https://" + customDomain
		appendStep("bind_domain", "ok", "bound custom domain "+customDomain)
	}

	stepsBytes, _ := json.Marshal(steps)
	statusCtx, cancelStatus := detachedWriteContext(opCtx)
	defer cancelStatus()
	err = db.WithTx(statusCtx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(statusCtx, `
			UPDATE app_deployments
			SET status = 'rolled_back', updated_at = NOW()
			WHERE app_id = $1 AND status = 'active' AND id <> $2
		`, in.AppID, depID); err != nil {
			return err
		}
		if _, err := tx.Exec(statusCtx, `
			UPDATE app_deployments
			SET status = 'active', deployed_url = $2, steps_log = $3, verified_at = NOW(), error_message = '', updated_at = NOW()
			WHERE id = $1
		`, depID, deployedURL, stepsBytes); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return AppDeployment{}, err
	}

	dep, err := s.getDeployment(statusCtx, depID)
	if err != nil {
		return AppDeployment{}, err
	}
	dep.RuntimeToken = runtimeToken
	return dep, nil
}

// ListAppDeployments lists deployment records for an App.
func (s *Service) ListAppDeployments(ctx context.Context, appID uuid.UUID) ([]AppDeployment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+deployCols+`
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

// RollbackDeployment executes a real Cloudflare Worker version rollback, verifies the remote
// active version matches the target deployment's version ID, and only then updates PostgreSQL.
func (s *Service) RollbackDeployment(ctx context.Context, wsID, deploymentID uuid.UUID) (AppDeployment, error) {
	var target AppDeployment
	// Claim the in-flight slot on a bounded context detached from request cancellation so a
	// disconnect cannot commit rolling_back without the rest of the rollback running.
	startCtx, cancelStart := detachedWriteContext(ctx)
	defer cancelStart()
	// Reclaim an orphaned in-flight row for this App before claiming the rollback slot, and
	// restore the previously active remote version when the interrupted operation had already
	// activated its target. This runs before the claim transaction so remote checks never
	// hold row locks.
	var appID uuid.UUID
	if err := s.pool.QueryRow(startCtx, `
		SELECT app_id FROM app_deployments WHERE id = $1
	`, deploymentID).Scan(&appID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return AppDeployment{}, ErrDeploymentNotFound
		}
		return AppDeployment{}, err
	}
	if _, err := s.recoverStaleInflight(startCtx, &appID); err != nil {
		return AppDeployment{}, err
	}
	err := db.WithTx(startCtx, s.pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(startCtx, `
			SELECT `+deployCols+` FROM app_deployments WHERE id = $1 FOR UPDATE
		`, deploymentID)
		dep, err := scanDeployment(row)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrDeploymentNotFound
			}
			return err
		}
		if dep.WorkspaceID != wsID {
			return ErrDeploymentNotFound
		}
		if dep.Status == "active" {
			return ErrAlreadyActive
		}
		if dep.Status == "running" || dep.Status == "rolling_back" {
			return ErrDeploymentInProgress
		}
		if dep.Status != "rolled_back" || strings.TrimSpace(dep.WorkerVersionID) == "" {
			return ErrInvalidRollbackTarget
		}
		if dep.IntegrationID == nil {
			return ErrIntegrationNotFound
		}

		// Acquire per-app inflight lock via unique partial index and 'rolling_back' state.
		if _, err := tx.Exec(startCtx, `
			UPDATE app_deployments SET status = 'rolling_back', updated_at = NOW() WHERE id = $1
		`, deploymentID); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "app_deployments_one_inflight_per_app_idx" {
				return ErrDeploymentInProgress
			}
			return err
		}
		dep.Status = "rolling_back"
		target = dep
		return nil
	})
	if err != nil {
		return AppDeployment{}, err
	}

	// Same as DeployApp: once the rolling_back row is committed, a client disconnect must not
	// abandon the remote rollback or leave the per-App in-flight slot held forever.
	opCtx, cancelOp := context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
	defer cancelOp()

	steps := append([]StepLog{}, target.StepsLog...)
	appendStep := func(step, status, msg string) {
		steps = append(steps, StepLog{
			Step:       step,
			Status:     status,
			Message:    msg,
			FinishedAt: time.Now().UTC(),
		})
	}
	failRollback := func(step string, stepErr error) (AppDeployment, error) {
		appendStep(step, "failed", stepErr.Error())
		stepsBytes, _ := json.Marshal(steps)
		writeCtx, cancelWrite := detachedWriteContext(opCtx)
		defer cancelWrite()
		// Revert target back to 'rolled_back' and preserve the active row unchanged.
		_, _ = s.pool.Exec(writeCtx, `
			UPDATE app_deployments
			SET status = 'rolled_back', steps_log = $2, error_message = $3, updated_at = NOW()
			WHERE id = $1 AND status = 'rolling_back'
		`, deploymentID, stepsBytes, stepErr.Error())
		dep, _ := s.getDeployment(writeCtx, deploymentID)
		return dep, stepErr
	}

	accountID, plainToken, err := s.loadIntegrationToken(opCtx, target.WorkspaceID, *target.IntegrationID)
	if err != nil {
		return failRollback("rollback_auth", err)
	}
	if err := s.cf.VerifyToken(opCtx, accountID, plainToken); err != nil {
		return failRollback("rollback_validate", err)
	}

	// Remember the currently active version so a verification failure after activating the
	// rollback target can restore it, keeping the remote Worker aligned with the token Core
	// still accepts.
	var currentActiveVersionID string
	if err := s.pool.QueryRow(opCtx, `
		SELECT COALESCE(worker_version_id, '') FROM app_deployments
		WHERE app_id = $1 AND status = 'active' AND id <> $2 AND COALESCE(worker_version_id, '') <> ''
		ORDER BY updated_at DESC LIMIT 1
	`, target.AppID, deploymentID).Scan(&currentActiveVersionID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return failRollback("rollback_verify", fmt.Errorf("load current active version: %w", err))
	}

	if _, err := s.cf.ActivateWorkerVersion(opCtx, accountID, plainToken, target.WorkerName, target.WorkerVersionID); err != nil {
		return failRollback("rollback_activate", err)
	}
	appendStep("rollback_activate", "ok", "activated target version "+target.WorkerVersionID)

	activeDep, err := s.getActiveVersionForVerify(opCtx, accountID, plainToken, target.WorkerName)
	if err != nil {
		if currentActiveVersionID != "" {
			if restoreErr := s.restoreActiveVersion(opCtx, accountID, plainToken, target.WorkerName, currentActiveVersionID); restoreErr != nil {
				appendStep("rollback_restore_previous", "failed", restoreErr.Error())
				return failRollback("rollback_verify", fmt.Errorf("%w; remote active version is unverified and restoring active version %s failed: %v; retry the rollback", err, currentActiveVersionID, restoreErr))
			}
			appendStep("rollback_restore_previous", "ok", "re-activated active version "+currentActiveVersionID)
			return failRollback("rollback_verify", fmt.Errorf("%w; restored active version %s; retry the rollback", err, currentActiveVersionID))
		}
		return failRollback("rollback_verify", err)
	}
	if activeDep.VersionID != target.WorkerVersionID {
		return failRollback("rollback_verify", fmt.Errorf("%w: expected %s, got %s", ErrRollbackVerificationFailed, target.WorkerVersionID, activeDep.VersionID))
	}
	appendStep("rollback_verify", "ok", "verified remote active version "+activeDep.VersionID)

	if target.CustomDomain != "" {
		if err := s.cf.BindCustomDomain(opCtx, accountID, plainToken, target.WorkerName, target.CustomDomain); err != nil {
			return failRollback("rollback_bind_domain", err)
		}
		appendStep("rollback_bind_domain", "ok", "verified custom domain "+target.CustomDomain)
	}

	stepsBytes, _ := json.Marshal(steps)
	statusCtx, cancelStatus := detachedWriteContext(opCtx)
	defer cancelStatus()
	err = db.WithTx(statusCtx, s.pool, func(tx pgx.Tx) error {
		var prevActiveID *uuid.UUID
		var currentActive uuid.UUID
		scanErr := tx.QueryRow(statusCtx, `
			SELECT id FROM app_deployments
			WHERE app_id = $1 AND status = 'active' AND id <> $2
			ORDER BY updated_at DESC LIMIT 1
			FOR UPDATE
		`, target.AppID, deploymentID).Scan(&currentActive)
		if scanErr == nil {
			prevActiveID = &currentActive
		} else if !errors.Is(scanErr, pgx.ErrNoRows) {
			return scanErr
		}

		if _, err := tx.Exec(statusCtx, `
			UPDATE app_deployments SET status = 'rolled_back', updated_at = NOW()
			WHERE app_id = $1 AND status = 'active' AND id <> $2
		`, target.AppID, deploymentID); err != nil {
			return err
		}
		if _, err := tx.Exec(statusCtx, `
			UPDATE app_deployments
			SET status = 'active', rollback_from_id = $2, verified_at = NOW(),
				steps_log = $3, error_message = '', updated_at = NOW()
			WHERE id = $1
		`, deploymentID, prevActiveID, stepsBytes); err != nil {
			return err
		}
		// The re-activated version carries the token bound at its upload time, so restore
		// that token as the App's accepted runtime token. Deployments recorded before
		// migration 0017 have no stored hash and leave the current token in place.
		if target.runtimeTokenHash != "" {
			if _, err := tx.Exec(statusCtx, `
				UPDATE apps SET runtime_token_hash = $2, updated_at = NOW() WHERE id = $1
			`, target.AppID, target.runtimeTokenHash); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return AppDeployment{}, err
	}
	return s.getDeployment(statusCtx, deploymentID)
}

func (s *Service) getDeployment(ctx context.Context, depID uuid.UUID) (AppDeployment, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+deployCols+`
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
		&d.DeployedURL, &d.VersionTag, &d.WorkerVersionID, &d.ScriptSHA256, &d.RollbackFromID,
		&d.VerifiedAt, &d.Status, &stepsJSON, &d.ErrorMessage, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt,
		&d.runtimeTokenHash,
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
