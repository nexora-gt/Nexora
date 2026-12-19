package identity

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/storage"
)

// RotateMasterKeyFile re-encrypts all stored actor and instance private keys
// with a newly generated master key and atomically replaces keyPath. It returns
// the path of a backup copy of the old key. The service should be stopped
// before calling this function; it is exposed through the --rotate-master-key
// CLI flag.
func RotateMasterKeyFile(ctx context.Context, db *storage.DB, keyPath string) (string, error) {
	oldData, err := os.ReadFile(keyPath)
	if err != nil {
		return "", fmt.Errorf("read master key: %w", err)
	}
	oldRing, err := parseKeyringData(oldData)
	if err != nil {
		return "", fmt.Errorf("master key file is not a valid key: %w", err)
	}

	var keyID string
	var probeCipher []byte
	err = db.Pool.QueryRow(ctx, `
		SELECT key_id, private_key_ciphertext FROM instance_keys
		WHERE revoked_at IS NULL ORDER BY created_at DESC LIMIT 1`,
	).Scan(&keyID, &probeCipher)
	if err == nil {
		if _, decryptErr := oldRing.DecryptPrivateKey(probeCipher); decryptErr != nil {
			return "", fmt.Errorf("current master key cannot decrypt instance key %s: %w", keyID, decryptErr)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("load instance key: %w", err)
	}

	newKey := make([]byte, MasterKeySize)
	if _, err := io.ReadFull(rand.Reader, newKey); err != nil {
		return "", fmt.Errorf("generate new master key: %w", err)
	}

	type keyRow struct {
		id         string
		ciphertext []byte
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var actorRows []keyRow
	rows, err := tx.Query(ctx, `SELECT id::text, private_key_ciphertext FROM actor_keys WHERE private_key_ciphertext IS NOT NULL`)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var row keyRow
		if err := rows.Scan(&row.id, &row.ciphertext); err != nil {
			rows.Close()
			return "", err
		}
		actorRows = append(actorRows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}

	var instanceRows []keyRow
	rows, err = tx.Query(ctx, `SELECT id::text, private_key_ciphertext FROM instance_keys WHERE private_key_ciphertext IS NOT NULL`)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var row keyRow
		if err := rows.Scan(&row.id, &row.ciphertext); err != nil {
			rows.Close()
			return "", err
		}
		instanceRows = append(instanceRows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}

	for _, row := range actorRows {
		privateKey, err := oldRing.DecryptPrivateKey(row.ciphertext)
		if err != nil {
			return "", fmt.Errorf("decrypt actor key %s: %w", row.id, err)
		}
		sealed, err := EncryptPrivateKey(newKey, privateKey)
		if err != nil {
			return "", fmt.Errorf("encrypt actor key %s: %w", row.id, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE actor_keys SET private_key_ciphertext = $2 WHERE id = $1`, row.id, sealed); err != nil {
			return "", err
		}
	}
	for _, row := range instanceRows {
		privateKey, err := oldRing.DecryptPrivateKey(row.ciphertext)
		if err != nil {
			return "", fmt.Errorf("decrypt instance key %s: %w", row.id, err)
		}
		sealed, err := EncryptPrivateKey(newKey, privateKey)
		if err != nil {
			return "", fmt.Errorf("encrypt instance key %s: %w", row.id, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE instance_keys SET private_key_ciphertext = $2 WHERE id = $1`, row.id, sealed); err != nil {
			return "", err
		}
	}

	// Persist the new key before committing the database transaction. A backup
	// of the old key is kept so a failed commit can restore the old key file.
	dir := filepath.Dir(keyPath)
	backupPath := keyPath + ".bak-" + time.Now().UTC().Format("20060102-150405")
	if err := os.WriteFile(backupPath, oldData, 0o600); err != nil {
		return "", fmt.Errorf("write master key backup: %w", err)
	}
	_ = os.Chmod(backupPath, 0o600)

	tmp, err := os.CreateTemp(dir, ".nexora-master-key-*")
	if err != nil {
		return "", fmt.Errorf("create temporary master key: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(base64.StdEncoding.EncodeToString(newKey) + "\n"); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	_ = os.Chmod(tmpPath, 0o600)

	restoreOld := func() {
		_ = os.WriteFile(keyPath, oldData, 0o600)
	}
	if err := os.Rename(tmpPath, keyPath); err != nil {
		_ = os.Remove(tmpPath)
		restoreOld()
		return "", fmt.Errorf("replace master key file: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		restoreOld()
		return "", fmt.Errorf("commit re-encrypted keys (old key restored; backup at %s): %w", backupPath, err)
	}
	return backupPath, nil
}
