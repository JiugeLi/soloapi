package capability

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// InitialUpstream accepts either a complete endpoint or an existing provider.
// Never copy this input into public capability metadata.
type InitialUpstream struct {
	URL        string    `json:"url"`
	APIKey     string    `json:"api_key"`
	ProviderID uuid.UUID `json:"provider_id"`
	Path       string    `json:"path"`
}

func (s *Store) bindInitialUpstream(ctx context.Context, tx pgx.Tx, c Capability, in InitialUpstream) error {
	if c.Kind == "model" {
		return errors.New("use model routing for models")
	}
	id := in.ProviderID
	path := strings.TrimSpace(in.Path)
	if id == uuid.Nil {
		u, err := url.Parse(strings.TrimSpace(in.URL))
		if err != nil || path != "" || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
			return errors.New("provide an HTTP(S) endpoint without credentials, query or fragment")
		}
		// Preserve the exact escaped path, including a trailing slash.
		path = u.EscapedPath()
		baseURL := u.Scheme + "://" + u.Host
		protocol := "http"
		if c.Kind == "mcp" {
			// The reusable MCP connection identifies a server, including its path.
			lower := strings.ToLower(strings.TrimRight(u.Path, "/"))
			if strings.HasSuffix(lower, "/v1/messages") || strings.HasSuffix(lower, "/v1/messages/count_tokens") {
				return errors.New("unsupported server endpoint")
			}
			protocol = "mcp"
			baseURL += path
			path = ""
		}
		provider, err := s.insertProvider(ctx, tx, CreateProviderInput{
			WorkspaceID: c.WorkspaceID,
			Slug:        c.Kind + "-" + c.ID.String(),
			Name:        c.Slug + " · " + u.Host,
			Protocol:    protocol,
			BaseURL:     baseURL,
			APIKey:      strings.TrimSpace(in.APIKey),
		})
		if err != nil {
			return err
		}
		id = provider.ID
	} else {
		if in.URL != "" || in.APIKey != "" || (path != "" && !strings.HasPrefix(path, "/")) || strings.ContainsAny(path, "?#") {
			return errors.New("provide an existing provider and optional path only")
		}
		var valid bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM providers WHERE id=$1 AND workspace_id=$2 AND is_enabled
			  AND (protocol='http' OR (protocol='mcp' AND $3='mcp'))
		)`, id, c.WorkspaceID, c.Kind).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return errors.New("provider is unavailable for this capability")
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO capability_routes (id, capability_id, provider_id, upstream_path) VALUES ($1,$2,$3,$4)`, uuid.New(), c.ID, id, path)
	return err
}
