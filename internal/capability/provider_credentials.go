package capability

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/crypto"
)

var (
	ErrProviderCredentialsUnavailable = errors.New("provider has no usable key for this request")
	ErrUpstreamModelUnavailable       = errors.New("upstream key cannot serve the configured model")
)

// ProviderCredential is the public metadata for an active key.
type ProviderCredential struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// ProviderCredentialInput supplies a new secret. It is never returned in an API response.
type ProviderCredentialInput struct {
	Name   string `json:"name"`
	APIKey string `json:"api_key"`
}

type UpstreamCredential struct {
	id     uuid.UUID
	secret string
}

// PrimaryAPIKey keeps non-model calls on their existing credential.
func (route RouteCandidate) PrimaryAPIKey() string {
	if len(route.Credentials) == 0 {
		return ""
	}
	return route.Credentials[0].secret
}

type modelCredential struct {
	routeID                        uuid.UUID
	baseURL, path, model, protocol string
	keyID                          uuid.UUID
}

func (route RouteCandidate) modelCredential(keyID uuid.UUID) modelCredential {
	return modelCredential{
		routeID: route.RouteID, baseURL: route.BaseURL, path: route.UpstreamPath,
		model: route.UpstreamModel, protocol: route.UpstreamProtocol, keyID: keyID,
	}
}

type credentialRotation struct {
	next          int
	cooldown      map[uuid.UUID]time.Time
	modelCooldown map[modelCredential]time.Time
}

func (state *credentialRotation) cooling(keyID uuid.UUID, route *RouteCandidate, now time.Time) bool {
	if now.Before(state.cooldown[keyID]) {
		return true
	}
	return route != nil && now.Before(state.modelCooldown[route.modelCredential(keyID)])
}

// Caller holds the store lock. Keyless upstreams can also reject a model.
func (s *Store) hasModelCredentials(route RouteCandidate, now time.Time) bool {
	state := s.credentialRotation[route.ProviderID]
	if state == nil {
		return true
	}
	if len(route.Credentials) == 0 {
		return !state.cooling(uuid.Nil, &route, now)
	}
	for _, key := range route.Credentials {
		if !state.cooling(key.id, &route, now) {
			return true
		}
	}
	return false
}

const activeCredentialMetadata = `COALESCE((
	SELECT jsonb_agg(jsonb_build_object('id', id, 'name', name) ORDER BY created_at, id)
	FROM provider_credentials
	WHERE provider_id = p.id AND workspace_id = p.workspace_id AND is_active
), '[]'::jsonb)`

// Callers lock the provider row before editing its active credentials.
func (s *Store) addProviderCredentials(ctx context.Context, tx pgx.Tx, workspaceID, providerID uuid.UUID, inputs []ProviderCredentialInput) error {
	if len(inputs) == 0 {
		return nil
	}
	aad := credentialAAD(workspaceID, providerID)
	rows, err := tx.Query(ctx, `
		SELECT encrypted_secret, nonce FROM provider_credentials
		WHERE provider_id = $1 AND workspace_id = $2 AND is_active
	`, providerID, workspaceID)
	if err != nil {
		return err
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var encrypted, nonce []byte
		if err := rows.Scan(&encrypted, &nonce); err != nil {
			rows.Close()
			return err
		}
		secret, err := crypto.DecryptAESGCM(s.masterKey, encrypted, nonce, aad)
		if err != nil {
			rows.Close()
			return fmt.Errorf("decrypt existing credential: %w", err)
		}
		existing[string(secret)] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, input := range inputs {
		key := strings.TrimSpace(input.APIKey)
		if key == "" || strings.ContainsAny(key, "\r\n") {
			return errors.New("each credential requires a single non-empty API key")
		}
		if existing[key] {
			return errors.New("this API key is already configured for the provider")
		}
		existing[key] = true
		name := strings.TrimSpace(input.Name)
		if name == "" {
			name = "default"
		}
		encrypted, nonce, err := crypto.EncryptAESGCM(s.masterKey, []byte(key), aad)
		if err != nil {
			return fmt.Errorf("encrypt credential: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO provider_credentials (id, provider_id, workspace_id, name, encrypted_secret, nonce)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, uuid.New(), providerID, workspaceID, name, encrypted, nonce); err != nil {
			return fmt.Errorf("insert credential: %w", err)
		}
	}
	return nil
}

func (s *Store) decryptProviderCredentials(workspaceID, providerID uuid.UUID, ids []uuid.UUID, encrypted, nonces [][]byte) ([]UpstreamCredential, error) {
	keys := make([]UpstreamCredential, 0, len(ids))
	aad := credentialAAD(workspaceID, providerID)
	for i, id := range ids {
		secret, err := crypto.DecryptAESGCM(s.masterKey, encrypted[i], nonces[i], aad)
		if err != nil {
			return nil, fmt.Errorf("decrypt provider credential: %w", err)
		}
		keys = append(keys, UpstreamCredential{id: id, secret: string(secret)})
	}
	return keys, nil
}

const activeCredentialJoin = `
	LEFT JOIN LATERAL (
		SELECT array_agg(id ORDER BY weight DESC, created_at, id) AS ids,
		       array_agg(encrypted_secret ORDER BY weight DESC, created_at, id) AS secrets,
		       array_agg(nonce ORDER BY weight DESC, created_at, id) AS nonces
		FROM provider_credentials
		WHERE provider_id = p.id AND workspace_id = p.workspace_id AND is_active
	) pc ON true
`

// WithModelCredentials rotates keys and tracks model rejections on the route that received them.
func (s *Store) WithModelCredentials(ctx context.Context, route RouteCandidate, send func(string) (*http.Response, error)) (*http.Response, error) {
	return s.withProviderCredentials(ctx, route.ProviderID, route.Credentials, &route, send)
}

func (s *Store) withProviderCredentials(ctx context.Context, providerID uuid.UUID, keys []UpstreamCredential, route *RouteCandidate, send func(string) (*http.Response, error)) (*http.Response, error) {
	if len(keys) == 0 {
		if route == nil {
			return send("")
		}
		keys = []UpstreamCredential{{}}
	}

	s.mu.Lock()
	state := s.credentialRotation[providerID]
	if state == nil {
		state = &credentialRotation{
			cooldown: make(map[uuid.UUID]time.Time), modelCooldown: make(map[modelCredential]time.Time),
		}
		s.credentialRotation[providerID] = state
	}
	now := time.Now()
	for id, until := range state.cooldown {
		if !now.Before(until) {
			delete(state.cooldown, id)
		}
	}
	for scope, until := range state.modelCooldown {
		if !now.Before(until) {
			delete(state.modelCooldown, scope)
		}
	}
	start := state.next % len(keys)
	for i := range keys {
		index := (start + i) % len(keys)
		if !state.cooling(keys[index].id, route, now) {
			start = index
			break
		}
	}
	state.next = (start + 1) % len(keys)
	s.mu.Unlock()

	for i := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := keys[(start+i)%len(keys)]
		s.mu.RLock()
		cooling := state.cooling(key.id, route, time.Now())
		s.mu.RUnlock()
		if cooling {
			continue
		}
		resp, err := send(key.secret)
		if route != nil && errors.Is(err, ErrUpstreamModelUnavailable) {
			s.mu.Lock()
			state.modelCooldown[route.modelCredential(key.id)] = time.Now().Add(30 * time.Second)
			s.mu.Unlock()
			continue
		}
		if err != nil || key.id == uuid.Nil {
			return resp, err
		}
		now := time.Now()
		var until time.Time
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired:
			until = now.Add(5 * time.Minute)
		case http.StatusTooManyRequests:
			until = providerRetryTime(now, resp.Header.Get("Retry-After"))
		default:
			return resp, nil
		}
		s.mu.Lock()
		if until.After(state.cooldown[key.id]) {
			state.cooldown[key.id] = until
		}
		s.mu.Unlock()
		_ = resp.Body.Close()
	}
	return nil, ErrProviderCredentialsUnavailable
}

func providerRetryTime(now time.Time, retryAfter string) time.Time {
	if delay, err := time.ParseDuration(retryAfter + "s"); err == nil && delay >= 0 {
		return now.Add(delay)
	}
	if until, err := http.ParseTime(retryAfter); err == nil && until.After(now) {
		return until
	}
	return now.Add(30 * time.Second)
}

func loadProviderCredentialsMetadata(ctx context.Context, tx pgx.Tx, p *Provider) error {
	err := tx.QueryRow(ctx, `SELECT `+activeCredentialMetadata+` FROM providers p WHERE p.id = $1`, p.ID).Scan(&p.Credentials)
	p.HasSecret = len(p.Credentials) > 0
	return err
}
