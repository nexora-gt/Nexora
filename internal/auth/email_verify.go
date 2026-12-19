package auth

import (
	"context"
	"errors"
	"net"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

func (s *Service) EmailVerified(ctx context.Context, actorID string) (bool, error) {
	var verified bool
	err := s.db.Pool.QueryRow(ctx, `SELECT email_verified_at IS NOT NULL FROM users WHERE actor_id = $1`, actorID).Scan(&verified)
	return verified, err
}

func (s *Service) RequestEmailVerification(ctx context.Context, actorID, actorURI, ip string) (string, string, error) {
	var email *string
	err := s.db.Pool.QueryRow(ctx, `SELECT email FROM users WHERE actor_id = $1`, actorID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) || email == nil || strings.TrimSpace(*email) == "" {
		return "", "", ErrInvalidEmail
	}
	rawToken, err := randomURLSafe(32)
	if err != nil {
		return "", "", err
	}
	expires := time.Now().UTC().Add(24 * time.Hour)
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM email_verification_tokens WHERE actor_id = $1 OR expires_at <= now()`, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO email_verification_tokens (id, actor_id, email, token_hash, expires_at)
			VALUES ($1, $2, $3, $4, $5)`, identity.NewID(), actorID, *email, hashToken(rawToken), expires); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.email.verify.request", TargetType: "actor", TargetID: actorID, IPAddress: ip,
		})
	})
	if err != nil {
		return "", "", err
	}
	return rawToken, *email, nil
}

func (s *Service) VerifyEmail(ctx context.Context, rawToken, ip string) error {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return ErrInvalidToken
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var tokenID, actorID, email, actorURI string
		err := tx.QueryRow(ctx, `
			SELECT t.id::text, t.actor_id::text, t.email, a.uri
			FROM email_verification_tokens t JOIN actors a ON a.id = t.actor_id
			WHERE t.token_hash = $1 AND t.expires_at > now()
			FOR UPDATE OF t`, hashToken(rawToken)).Scan(&tokenID, &actorID, &email, &actorURI)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidToken
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE users SET email_verified_at = now()
			WHERE actor_id = $1 AND lower(COALESCE(email, '')) = lower($2)`, actorID, email); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM email_verification_tokens WHERE id = $1`, tokenID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actorURI, Action: "actor.email.verify", TargetType: "actor", TargetID: actorID, IPAddress: ip,
		})
	})
}

func (s *Service) SendEmailVerification(to, rawToken string) error {
	if !s.SMTPConfigured() {
		return errors.New("smtp is not configured")
	}
	link := s.cfg.ExternalURL + "/verify-email?token=" + url.QueryEscape(rawToken)
	host := strings.TrimSpace(s.cfg.SMTPHost)
	port := s.cfg.SMTPPort
	if port <= 0 {
		port = 587
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var auth smtp.Auth
	if s.cfg.SMTPUsername != "" {
		auth = smtp.PlainAuth("", s.cfg.SMTPUsername, s.cfg.SMTPPassword, host)
	}
	message := "From: " + s.cfg.SMTPFrom + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: Verify your " + s.cfg.InstanceName + " email\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		"Confirm your email address:\n" + link + "\n"
	return smtp.SendMail(addr, auth, s.cfg.SMTPFrom, []string{to}, []byte(message))
}
