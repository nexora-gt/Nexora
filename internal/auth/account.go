package auth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

// NormalizeEmail validates and canonicalizes an email address. An empty string
// is allowed and means "no email address configured".
func NormalizeEmail(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return "", nil
	}
	if len(value) > 254 || strings.ContainsAny(value, "\r\n\t ") {
		return "", ErrInvalidEmail
	}
	parsed, err := mail.ParseAddress(value)
	if err != nil || strings.ToLower(parsed.Address) != value || parsed.Name != "" {
		return "", ErrInvalidEmail
	}
	parts := strings.Split(value, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || !strings.Contains(parts[1], ".") {
		return "", ErrInvalidEmail
	}
	return value, nil
}

// GetEmail returns the private email address for a local actor, if any.
func (s *Service) GetEmail(ctx context.Context, actorID string) (string, error) {
	var email *string
	err := s.db.Pool.QueryRow(ctx, `SELECT email FROM users WHERE actor_id = $1`, actorID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalidToken
	}
	if err != nil {
		return "", fmt.Errorf("get email: %w", err)
	}
	if email == nil {
		return "", nil
	}
	return *email, nil
}

// SetEmail updates the private email address for a local actor.
func (s *Service) SetEmail(ctx context.Context, actorID, rawEmail string, actorURI, ip string) (string, error) {
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return "", err
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE users SET email_verified_at = CASE WHEN lower(COALESCE(email, '')) = lower(COALESCE(NULLIF($2, ''), '')) THEN email_verified_at ELSE NULL END, email = NULLIF($2, '') WHERE actor_id = $1`, actorID, email)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrEmailTaken
			}
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.email.update", TargetType: "actor", TargetID: actorID,
			Metadata: map[string]any{"configured": email != ""}, IPAddress: ip,
		})
	})
	if err != nil {
		return "", err
	}
	return email, nil
}

// ChangePassword verifies the current password and installs a new one. All
// other browser sessions are revoked; keepSessionID (when non-empty) survives.
func (s *Service) ChangePassword(ctx context.Context, actorID, currentPassword, newPassword, keepSessionID, actorURI, ip string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}
	var currentHash string
	err := s.db.Pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE actor_id = $1`, actorID).Scan(&currentHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidCredentials
	}
	if err != nil {
		return fmt.Errorf("load password: %w", err)
	}
	ok, err := VerifyPassword(currentPassword, currentHash)
	if err != nil || !ok {
		return ErrInvalidCredentials
	}
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE actor_id = $1`, actorID, newHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM sessions WHERE actor_id = $1 AND ($2 = '' OR id::text <> $2)`,
			actorID, keepSessionID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.password.change", TargetType: "actor", TargetID: actorID, IPAddress: ip,
		})
	})
}

// RequestPasswordReset creates a single-use reset token when the email matches
// a local account. It returns an empty token when no account matches so the
// caller can respond identically and avoid account enumeration.
func (s *Service) RequestPasswordReset(ctx context.Context, rawEmail string) (rawToken string, actorURI string, err error) {
	email, err := NormalizeEmail(rawEmail)
	if err != nil || email == "" {
		return "", "", nil
	}
	var actorID string
	err = s.db.Pool.QueryRow(ctx, `
		SELECT a.id::text, a.uri
		FROM users u
		JOIN actors a ON a.id = u.actor_id
		WHERE lower(u.email) = $1 AND a.kind = 'local' AND a.deleted_at IS NULL`,
		email,
	).Scan(&actorID, &actorURI)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("lookup password reset account: %w", err)
	}
	rawToken, err = randomURLSafe(32)
	if err != nil {
		return "", "", fmt.Errorf("generate reset token: %w", err)
	}
	ttlMinutes := s.cfg.PasswordResetTTLMinutes
	if ttlMinutes <= 0 {
		ttlMinutes = 60
	}
	expires := time.Now().UTC().Add(time.Duration(ttlMinutes) * time.Minute)
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM password_reset_tokens WHERE actor_id = $1 AND (used_at IS NOT NULL OR expires_at <= now())`, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO password_reset_tokens (id, actor_id, token_hash, expires_at)
			VALUES ($1, $2, $3, $4)`,
			identity.NewID(), actorID, hashToken(rawToken), expires); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.password_reset.request", TargetType: "actor", TargetID: actorID,
			Metadata: map[string]any{"expiresAt": expires},
		})
	})
	if err != nil {
		return "", "", err
	}
	return rawToken, actorURI, nil
}

// ResetPassword consumes a reset token and sets a new password. Every existing
// session for the account is revoked.
func (s *Service) ResetPassword(ctx context.Context, rawToken, newPassword, ip string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return ErrInvalidToken
	}
	newHash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var tokenID, actorID, actorURI string
		err := tx.QueryRow(ctx, `
			SELECT t.id::text, t.actor_id::text, a.uri
			FROM password_reset_tokens t
			JOIN actors a ON a.id = t.actor_id
			WHERE t.token_hash = $1 AND t.used_at IS NULL AND t.expires_at > now()
			  AND a.kind = 'local' AND a.deleted_at IS NULL
			FOR UPDATE OF t`,
			hashToken(rawToken),
		).Scan(&tokenID, &actorID, &actorURI)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE actor_id = $1`, actorID, newHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		if _, err := tx.Exec(ctx, `UPDATE password_reset_tokens SET used_at = now() WHERE id = $1`, tokenID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE actor_id = $1`, actorID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.password_reset.complete", TargetType: "actor", TargetID: actorID,
			IPAddress: ip,
		})
	})
}

// SMTPConfigured reports whether outbound email delivery is configured.
func (s *Service) SMTPConfigured() bool {
	return strings.TrimSpace(s.cfg.SMTPHost) != ""
}

// SendPasswordResetEmail delivers the reset link over SMTP.
func (s *Service) SendPasswordResetEmail(to, rawToken string) error {
	if !s.SMTPConfigured() {
		return errors.New("smtp is not configured")
	}
	link := s.cfg.ExternalURL + "/reset-password?token=" + url.QueryEscape(rawToken)
	host := strings.TrimSpace(s.cfg.SMTPHost)
	smtpPort := s.cfg.SMTPPort
	if smtpPort <= 0 {
		smtpPort = 587
	}
	addr := net.JoinHostPort(host, strconv.Itoa(smtpPort))
	var auth smtp.Auth
	if s.cfg.SMTPUsername != "" {
		auth = smtp.PlainAuth("", s.cfg.SMTPUsername, s.cfg.SMTPPassword, host)
	}
	ttlMinutes := s.cfg.PasswordResetTTLMinutes
	if ttlMinutes <= 0 {
		ttlMinutes = 60
	}
	subject := "Reset your " + s.cfg.InstanceName + " password"
	body := "A password reset was requested for your account.\n\n" +
		"Open this link within " + strconv.Itoa(ttlMinutes) + " minutes:\n" +
		link + "\n\n" +
		"If you did not request this, you can ignore this email.\n"
	message := "From: " + s.cfg.SMTPFrom + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" + body
	return smtp.SendMail(addr, auth, s.cfg.SMTPFrom, []string{to}, []byte(message))
}

// DeleteAccount soft-deletes a local actor after verifying its password. The
// last active administrator cannot be deleted.
func (s *Service) DeleteAccount(ctx context.Context, actorID, password, actorURI, ip string) error {
	var passwordHash string
	var isAdmin bool
	err := s.db.Pool.QueryRow(ctx, `
		SELECT u.password_hash, a.is_admin FROM users u JOIN actors a ON a.id = u.actor_id
		WHERE u.actor_id = $1 AND a.deleted_at IS NULL`, actorID).Scan(&passwordHash, &isAdmin)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.ErrNotFound
	}
	if err != nil {
		return err
	}
	ok, err := VerifyPassword(password, passwordHash)
	if err != nil || !ok {
		return ErrInvalidCredentials
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if isAdmin {
			var admins int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM actors WHERE kind = 'local' AND is_admin AND deleted_at IS NULL`).Scan(&admins); err != nil {
				return err
			}
			if admins <= 1 {
				return fmt.Errorf("%w: cannot delete the last administrator", storage.ErrInvalidInput)
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE actors SET deleted_at = now(), updated_at = now() WHERE id = $1`, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE actor_id = $1`, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE api_tokens SET revoked_at = now() WHERE actor_id = $1 AND revoked_at IS NULL`, actorID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.delete", TargetType: "actor", TargetID: actorID, IPAddress: ip,
		})
	})
}
