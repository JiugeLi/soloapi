package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/JiugeLi/soloapi/internal/crypto"
	"github.com/JiugeLi/soloapi/internal/db"
)

const (
	codeTTL             = 15 * time.Minute
	codeRateLimitWindow = 15 * time.Minute
	codeRateLimitMax    = 3
)

var (
	ErrCodeRateLimited = errors.New("too many verification requests; please retry later")
	ErrInvalidCode     = errors.New("invalid or expired verification code")
)

// SessionItem summarizes a user's active login session without exposing its token hash.
type SessionItem struct {
	ID        uuid.UUID `json:"id"`
	IsCurrent bool      `json:"is_current"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

func randomSixDigitCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func (s *Service) checkCodeRateLimit(ctx context.Context, workspaceID, appID uuid.UUID, email, purpose string) error {
	var recent int
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM auth_verification_codes
		WHERE workspace_id = $1
		  AND app_id = $2
		  AND email = $3
		  AND purpose = $4
		  AND created_at > $5
	`, workspaceID, appID, email, purpose, time.Now().UTC().Add(-codeRateLimitWindow)).Scan(&recent)
	if err != nil {
		return fmt.Errorf("check code rate limit: %w", err)
	}
	if recent >= codeRateLimitMax {
		return ErrCodeRateLimited
	}
	return nil
}

// RequestEmailVerification issues a rate-limited single-use 6-digit verification code for the signed-in user.
func (s *Service) RequestEmailVerification(ctx context.Context, p Principal) error {
	email := strings.ToLower(strings.TrimSpace(p.Email))
	if err := s.checkCodeRateLimit(ctx, p.WorkspaceID, p.AppID, email, "email_verify"); err != nil {
		return err
	}
	code, err := randomSixDigitCode()
	if err != nil {
		return fmt.Errorf("generate verification code: %w", err)
	}
	now := time.Now().UTC()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO auth_verification_codes (
			id, workspace_id, app_id, user_id, email, purpose, code_hash, expires_at, created_at
		) VALUES ($1,$2,$3,$4,$5,'email_verify',$6,$7,$8)
	`, uuid.New(), p.WorkspaceID, p.AppID, p.UserID, email, crypto.HashToken(code), now.Add(codeTTL), now); err != nil {
		return fmt.Errorf("store verification code: %w", err)
	}
	return s.mailer.Send(ctx, EmailMessage{
		To:      email,
		Purpose: "email_verify",
		Code:    code,
		Subject: "SoloAPI Email Verification Code",
		Body:    fmt.Sprintf("Your SoloAPI email verification code is %s. It expires in 15 minutes.", code),
	})
}

// VerifyEmail consumes a single-use verification code and stamps users.email_verified_at.
func (s *Service) VerifyEmail(ctx context.Context, p Principal, code string) error {
	normalized := strings.TrimSpace(code)
	if normalized == "" {
		return ErrInvalidCode
	}
	codeHash := crypto.HashToken(normalized)
	email := strings.ToLower(strings.TrimSpace(p.Email))

	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var codeID uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT id
			FROM auth_verification_codes
			WHERE workspace_id = $1
			  AND app_id = $2
			  AND user_id = $3
			  AND email = $4
			  AND purpose = 'email_verify'
			  AND code_hash = $5
			  AND used_at IS NULL
			  AND expires_at > NOW()
			ORDER BY created_at DESC
			LIMIT 1
			FOR UPDATE
		`, p.WorkspaceID, p.AppID, p.UserID, email, codeHash).Scan(&codeID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvalidCode
			}
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth_verification_codes SET used_at = NOW() WHERE id = $1`, codeID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE users SET email_verified_at = NOW(), updated_at = NOW() WHERE id = $1`, p.UserID)
		return err
	})
}

// RequestPasswordReset issues a rate-limited single-use password reset code for an active user.
// Unknown or disabled accounts still record rate-limit probes without leaking account existence.
func (s *Service) RequestPasswordReset(ctx context.Context, workspaceID, appID uuid.UUID, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return errors.New("email is required")
	}
	if err := s.checkAppActive(ctx, workspaceID, appID); err != nil {
		return err
	}
	if err := s.checkCodeRateLimit(ctx, workspaceID, appID, email, "password_reset"); err != nil {
		return err
	}

	var (
		userID uuid.UUID
		status string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT id, status FROM users
		WHERE workspace_id = $1 AND app_id = $2 AND email = $3
	`, workspaceID, appID, email).Scan(&userID, &status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if status != "active" {
		return nil
	}

	code, err := randomSixDigitCode()
	if err != nil {
		return fmt.Errorf("generate reset code: %w", err)
	}
	now := time.Now().UTC()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO auth_verification_codes (
			id, workspace_id, app_id, user_id, email, purpose, code_hash, expires_at, created_at
		) VALUES ($1,$2,$3,$4,$5,'password_reset',$6,$7,$8)
	`, uuid.New(), workspaceID, appID, userID, email, crypto.HashToken(code), now.Add(codeTTL), now); err != nil {
		return fmt.Errorf("store reset code: %w", err)
	}
	return s.mailer.Send(ctx, EmailMessage{
		To:      email,
		Purpose: "password_reset",
		Code:    code,
		Subject: "SoloAPI Password Reset Code",
		Body:    fmt.Sprintf("Your SoloAPI password reset code is %s. It expires in 15 minutes.", code),
	})
}

// ResetPassword validates code, updates password hash, marks the code used, and revokes all active sessions.
func (s *Service) ResetPassword(ctx context.Context, workspaceID, appID uuid.UUID, email, code, newPassword string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	code = strings.TrimSpace(code)
	if email == "" || code == "" {
		return ErrInvalidCode
	}
	if err := s.checkAppActive(ctx, workspaceID, appID); err != nil {
		return err
	}
	if len(newPassword) < 8 {
		return errors.New("new password must be at least 8 characters")
	}
	newHash, err := crypto.HashPassword(newPassword)
	if err != nil {
		return err
	}
	codeHash := crypto.HashToken(code)

	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			codeID uuid.UUID
			userID uuid.UUID
		)
		err := tx.QueryRow(ctx, `
			SELECT c.id, c.user_id
			FROM auth_verification_codes c
			JOIN users u ON u.id = c.user_id
			WHERE c.workspace_id = $1
			  AND c.app_id = $2
			  AND c.email = $3
			  AND c.purpose = 'password_reset'
			  AND c.code_hash = $4
			  AND c.used_at IS NULL
			  AND c.expires_at > NOW()
			  AND u.status = 'active'
			ORDER BY c.created_at DESC
			LIMIT 1
			FOR UPDATE OF c
		`, workspaceID, appID, email, codeHash).Scan(&codeID, &userID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvalidCode
			}
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE auth_verification_codes SET used_at = NOW() WHERE id = $1`, codeID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = NOW() WHERE id = $1`, userID, newHash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE auth_sessions SET revoked_at = NOW()
			WHERE user_id = $1 AND revoked_at IS NULL
		`, userID); err != nil {
			return err
		}
		return nil
	})
}

// ListUserSessions returns all active, non-expired sessions for userID.
func (s *Service) ListUserSessions(ctx context.Context, userID, currentSessionID uuid.UUID) ([]SessionItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, expires_at, created_at
		FROM auth_sessions
		WHERE user_id = $1
		  AND revoked_at IS NULL
		  AND expires_at > NOW()
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []SessionItem{}
	for rows.Next() {
		var item SessionItem
		if err := rows.Scan(&item.ID, &item.ExpiresAt, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.IsCurrent = item.ID == currentSessionID
		out = append(out, item)
	}
	return out, rows.Err()
}

// RevokeUserSession revokes a specific session belonging to userID.
func (s *Service) RevokeUserSession(ctx context.Context, userID, sessionID uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE auth_sessions
		SET revoked_at = NOW()
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
	`, sessionID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
