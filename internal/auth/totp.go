package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

const recoveryAlphabet = "ABCDEFGHJKMNPQRSTVWXYZ23456789"

func totpCode(secret []byte, at time.Time) string {
	counter := uint64(at.Unix() / 30)
	mac := hmac.New(sha1.New, secret)
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, counter)
	_, _ = mac.Write(buf)
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (int(sum[offset]&0x7f) << 24) |
		(int(sum[offset+1]) << 16) |
		(int(sum[offset+2]) << 8) |
		int(sum[offset+3])
	return fmt.Sprintf("%06d", value%1000000)
}

func verifyTOTP(secret []byte, code string, now time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return false
	}
	matched := false
	for delta := -1; delta <= 1; delta++ {
		expected := totpCode(secret, now.Add(time.Duration(delta)*30*time.Second))
		if subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			matched = true
		}
	}
	return matched
}

func encodeTOTPSecret(secret []byte) string {
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
}

func newRecoveryCode() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := make([]byte, len(buf))
	for i, b := range buf {
		out[i] = recoveryAlphabet[int(b)%len(recoveryAlphabet)]
	}
	return string(out), nil
}

// TOTPStatus reports whether TOTP is enabled for the actor.
func (s *Service) TOTPStatus(ctx context.Context, actorID string) (bool, error) {
	var enabled bool
	err := s.db.Pool.QueryRow(ctx, `SELECT totp_enabled FROM users WHERE actor_id = $1`, actorID).Scan(&enabled)
	return enabled, err
}

// SetupTOTP generates and stores a new (not yet enabled) TOTP secret.
func (s *Service) SetupTOTP(ctx context.Context, actor *identity.Actor) (string, string, error) {
	secret := make([]byte, 20)
	if _, err := rand.Read(secret); err != nil {
		return "", "", err
	}
	sealed, err := s.keyring.EncryptBytes(secret)
	if err != nil {
		return "", "", err
	}
	if _, err := s.db.Pool.Exec(ctx, `
		UPDATE users SET totp_secret_ciphertext = $2, totp_enabled = false WHERE actor_id = $1`,
		actor.ID, sealed); err != nil {
		return "", "", err
	}
	_, _ = s.db.Pool.Exec(ctx, `DELETE FROM totp_recovery_codes WHERE actor_id = $1`, actor.ID)
	encoded := encodeTOTPSecret(secret)
	label := url.PathEscape("Nexora:" + actor.Username + "@" + s.cfg.Domain())
	uri := "otpauth://totp/" + label + "?secret=" + url.QueryEscape(encoded) +
		"&issuer=" + url.QueryEscape("Nexora") + "&algorithm=SHA1&digits=6&period=30"
	return encoded, uri, nil
}

func (s *Service) loadTOTPSecret(ctx context.Context, actorID string) ([]byte, bool, error) {
	var ciphertext []byte
	var enabled bool
	if err := s.db.Pool.QueryRow(ctx, `
		SELECT totp_secret_ciphertext, totp_enabled FROM users WHERE actor_id = $1`, actorID).Scan(&ciphertext, &enabled); err != nil {
		return nil, false, err
	}
	if len(ciphertext) == 0 {
		return nil, enabled, nil
	}
	secret, err := s.keyring.DecryptBytes(ciphertext)
	if err != nil {
		return nil, false, err
	}
	return secret, enabled, nil
}

func (s *Service) verifySecondFactor(ctx context.Context, actorID, code string) error {
	secret, enabled, err := s.loadTOTPSecret(ctx, actorID)
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	code = strings.TrimSpace(code)
	if code == "" {
		return ErrTOTPRequired
	}
	if len(secret) > 0 && verifyTOTP(secret, code, time.Now().UTC()) {
		return nil
	}
	normalized := strings.ToUpper(strings.ReplaceAll(code, "-", ""))
	hash := hashToken(normalized)
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE totp_recovery_codes SET used_at = now()
		WHERE actor_id = $1 AND code_hash = $2 AND used_at IS NULL`, actorID, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return ErrInvalidCredentials
}

// EnableTOTP validates the first code and returns one-time recovery codes.
func (s *Service) EnableTOTP(ctx context.Context, actor *identity.Actor, code, ip string) ([]string, error) {
	secret, _, err := s.loadTOTPSecret(ctx, actor.ID)
	if err != nil {
		return nil, err
	}
	if len(secret) == 0 {
		return nil, fmt.Errorf("%w: start TOTP setup first", storage.ErrInvalidInput)
	}
	if !verifyTOTP(secret, code, time.Now().UTC()) {
		return nil, ErrInvalidCredentials
	}
	codes := make([]string, 0, 8)
	for i := 0; i < 8; i++ {
		code, err := newRecoveryCode()
		if err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET totp_enabled = true WHERE actor_id = $1`, actor.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM totp_recovery_codes WHERE actor_id = $1`, actor.ID); err != nil {
			return err
		}
		for _, code := range codes {
			if _, err := tx.Exec(ctx, `
				INSERT INTO totp_recovery_codes (actor_id, code_hash) VALUES ($1, $2)`,
				actor.ID, hashToken(code)); err != nil {
				return err
			}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "actor.totp.enable", TargetType: "actor", TargetID: actor.ID, IPAddress: ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// DisableTOTP requires a valid current TOTP or recovery code.
func (s *Service) DisableTOTP(ctx context.Context, actor *identity.Actor, code, ip string) error {
	if err := s.verifySecondFactor(ctx, actor.ID, code); err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET totp_enabled = false, totp_secret_ciphertext = NULL WHERE actor_id = $1`, actor.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM totp_recovery_codes WHERE actor_id = $1`, actor.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "actor.totp.disable", TargetType: "actor", TargetID: actor.ID, IPAddress: ip,
		})
	})
}
