package identity

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/storage"
)

// Store provides persistence for actors and keys.
type Store struct {
	db *storage.DB
}

func NewStore(db *storage.DB) *Store {
	return &Store{db: db}
}

const actorColumns = `
	id::text, uri, kind, username, instance_domain,
	display_name, bio, avatar_url, is_admin,
	created_at, updated_at, deleted_at`

func scanActor(row pgx.Row) (Actor, error) {
	var a Actor
	err := row.Scan(
		&a.ID, &a.URI, &a.Kind, &a.Username, &a.InstanceDomain,
		&a.DisplayName, &a.Bio, &a.AvatarURL, &a.IsAdmin,
		&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Actor{}, storage.ErrNotFound
	}
	if err != nil {
		return Actor{}, err
	}
	return a, nil
}

func (s *Store) GetActorByID(ctx context.Context, q storage.DBTX, id string) (Actor, error) {
	a, err := scanActor(q.QueryRow(ctx, `SELECT `+actorColumns+` FROM actors WHERE id = $1`, id))
	if err != nil {
		return Actor{}, fmt.Errorf("get actor by id: %w", err)
	}
	return a, nil
}

func (s *Store) GetActorByURI(ctx context.Context, q storage.DBTX, uri string) (Actor, error) {
	a, err := scanActor(q.QueryRow(ctx, `SELECT `+actorColumns+` FROM actors WHERE uri = $1`, uri))
	if err != nil {
		return Actor{}, fmt.Errorf("get actor by uri: %w", err)
	}
	return a, nil
}

func (s *Store) GetActorByUsername(ctx context.Context, q storage.DBTX, domain, username string) (Actor, error) {
	a, err := scanActor(q.QueryRow(ctx,
		`SELECT `+actorColumns+` FROM actors WHERE instance_domain = $1 AND username = $2`,
		domain, username,
	))
	if err != nil {
		return Actor{}, fmt.Errorf("get actor by username: %w", err)
	}
	return a, nil
}

func (s *Store) InsertActor(ctx context.Context, q storage.DBTX, a Actor) error {
	_, err := q.Exec(ctx, `
		INSERT INTO actors (id, uri, kind, username, instance_domain, display_name, bio, avatar_url, is_admin, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		a.ID, a.URI, a.Kind, a.Username, a.InstanceDomain,
		a.DisplayName, a.Bio, a.AvatarURL, a.IsAdmin, a.CreatedAt, a.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert actor: %w", err)
	}
	return nil
}

func (s *Store) InsertUser(ctx context.Context, q storage.DBTX, actorID, passwordHash, email string) error {
	_, err := q.Exec(ctx,
		`INSERT INTO users (actor_id, password_hash, email) VALUES ($1, $2, NULLIF($3, ''))`,
		actorID, passwordHash, email,
	)
	if err != nil {
		return fmt.Errorf("insert user: %w", err)
	}
	return nil
}

func (s *Store) InsertKey(ctx context.Context, q storage.DBTX, k Key, privateKeyCiphertext []byte) error {
	_, err := q.Exec(ctx, `
		INSERT INTO actor_keys (id, actor_id, key_id, algorithm, public_key, private_key_ciphertext, created_at, revoked_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		k.ID, k.ActorID, k.KeyID, k.Algorithm, k.PublicKey, privateKeyCiphertext, k.CreatedAt, k.RevokedAt,
	)
	if err != nil {
		return fmt.Errorf("insert actor key: %w", err)
	}
	return nil
}

func (s *Store) GetActiveKey(ctx context.Context, q storage.DBTX, actorID string) (Key, []byte, error) {
	var k Key
	var ciphertext []byte
	err := q.QueryRow(ctx, `
		SELECT id::text, actor_id::text, key_id, algorithm, public_key, private_key_ciphertext, created_at, revoked_at
		FROM actor_keys
		WHERE actor_id = $1 AND revoked_at IS NULL AND private_key_ciphertext IS NOT NULL
		ORDER BY created_at DESC
		LIMIT 1`, actorID,
	).Scan(&k.ID, &k.ActorID, &k.KeyID, &k.Algorithm, &k.PublicKey, &ciphertext, &k.CreatedAt, &k.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Key{}, nil, storage.ErrNotFound
	}
	if err != nil {
		return Key{}, nil, fmt.Errorf("get active actor key: %w", err)
	}
	return k, ciphertext, nil
}

func (s *Store) ListPublicKeys(ctx context.Context, q storage.DBTX, actorID string) ([]Key, error) {
	rows, err := q.Query(ctx, `
		SELECT id::text, actor_id::text, key_id, algorithm, public_key, created_at, revoked_at
		FROM actor_keys
		WHERE actor_id = $1
		ORDER BY created_at`, actorID)
	if err != nil {
		return nil, fmt.Errorf("list actor keys: %w", err)
	}
	defer rows.Close()
	var keys []Key
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k.ID, &k.ActorID, &k.KeyID, &k.Algorithm, &k.PublicKey, &k.CreatedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (s *Store) UpdateProfile(ctx context.Context, q storage.DBTX, actorID, displayName, bio, avatarURL string) error {
	_, err := q.Exec(ctx, `
		UPDATE actors
		SET display_name = $2, bio = $3, avatar_url = $4, updated_at = now()
		WHERE id = $1`, actorID, displayName, bio, avatarURL)
	if err != nil {
		return fmt.Errorf("update actor profile: %w", err)
	}
	return nil
}

// InstanceKey is the instance-level signing key.
type InstanceKey struct {
	ID        string
	KeyID     string
	Algorithm string
	PublicKey []byte
	CreatedAt time.Time
	RevokedAt *time.Time
}

// EnsureInstanceKey loads the active instance key or creates the first one.
func (s *Store) EnsureInstanceKey(ctx context.Context, q storage.DBTX, origin string, keyring *Keyring) (InstanceKey, []byte, error) {
	var k InstanceKey
	var ciphertext []byte
	err := q.QueryRow(ctx, `
		SELECT id::text, key_id, algorithm, public_key, private_key_ciphertext, created_at, revoked_at
		FROM instance_keys
		WHERE revoked_at IS NULL
		ORDER BY created_at DESC
		LIMIT 1`,
	).Scan(&k.ID, &k.KeyID, &k.Algorithm, &k.PublicKey, &ciphertext, &k.CreatedAt, &k.RevokedAt)
	if err == nil {
		return k, ciphertext, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return InstanceKey{}, nil, fmt.Errorf("load instance key: %w", err)
	}

	publicKey, privateKey, err := GenerateEd25519Key()
	if err != nil {
		return InstanceKey{}, nil, err
	}
	sealed, err := keyring.EncryptPrivateKey(privateKey)
	if err != nil {
		return InstanceKey{}, nil, err
	}
	k = InstanceKey{
		ID:        NewID(),
		KeyID:     InstanceKeyID(origin, 1),
		Algorithm: KeyAlgorithmEd25519,
		PublicKey: publicKey,
		CreatedAt: time.Now().UTC(),
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO instance_keys (id, key_id, algorithm, public_key, private_key_ciphertext, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		k.ID, k.KeyID, k.Algorithm, k.PublicKey, sealed, k.CreatedAt,
	); err != nil {
		return InstanceKey{}, nil, fmt.Errorf("insert instance key: %w", err)
	}
	return k, sealed, nil
}

// DecryptInstanceKey returns the private key bytes for an instance key.
func DecryptInstanceKey(masterKey, ciphertext []byte) ([]byte, error) {
	key, err := DecryptPrivateKey(masterKey, ciphertext)
	if err != nil {
		return nil, err
	}
	return key, nil
}

func keyVersion(keyID string) int {
	idx := strings.LastIndex(keyID, "#key-")
	if idx < 0 {
		return 0
	}
	version, err := strconv.Atoi(keyID[idx+len("#key-"):])
	if err != nil {
		return 0
	}
	return version
}

// RotateActorKey creates a new active Ed25519 key for an actor and marks
// previous actor keys as revoked. Historical keys remain stored for audit.
func (s *Store) RotateActorKey(ctx context.Context, actorID, origin, username string, keyring *Keyring) (Key, error) {
	publicKey, privateKey, err := GenerateEd25519Key()
	if err != nil {
		return Key{}, err
	}
	sealed, err := keyring.EncryptPrivateKey(privateKey)
	if err != nil {
		return Key{}, err
	}
	now := time.Now().UTC()
	var newKey Key
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT key_id FROM actor_keys WHERE actor_id = $1`, actorID)
		if err != nil {
			return err
		}
		maxVersion := 0
		for rows.Next() {
			var keyID string
			if err := rows.Scan(&keyID); err != nil {
				rows.Close()
				return err
			}
			if v := keyVersion(keyID); v > maxVersion {
				maxVersion = v
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		newKey = Key{
			ID:        NewID(),
			ActorID:   actorID,
			KeyID:     ActorKeyID(origin, username, maxVersion+1),
			Algorithm: KeyAlgorithmEd25519,
			PublicKey: publicKey,
			CreatedAt: now,
		}
		if _, err := tx.Exec(ctx, `
			UPDATE actor_keys SET revoked_at = now()
			WHERE actor_id = $1 AND revoked_at IS NULL`, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO actor_keys (id, actor_id, key_id, algorithm, public_key, private_key_ciphertext, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			newKey.ID, newKey.ActorID, newKey.KeyID, newKey.Algorithm, newKey.PublicKey, sealed, newKey.CreatedAt,
		); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: ActorURI(origin, username), Action: "actor.key.rotate", TargetType: "actor", TargetID: actorID,
			Metadata: map[string]any{"keyId": newKey.KeyID},
		})
	})
	if err != nil {
		return Key{}, err
	}
	return newKey, nil
}

// RotateInstanceKey creates a new active instance signing key and marks older
// instance keys as revoked. The returned bytes are the sealed private key.
func (s *Store) RotateInstanceKey(ctx context.Context, origin string, keyring *Keyring) (InstanceKey, []byte, error) {
	publicKey, privateKey, err := GenerateEd25519Key()
	if err != nil {
		return InstanceKey{}, nil, err
	}
	sealed, err := keyring.EncryptPrivateKey(privateKey)
	if err != nil {
		return InstanceKey{}, nil, err
	}
	now := time.Now().UTC()
	var newKey InstanceKey
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT key_id FROM instance_keys`)
		if err != nil {
			return err
		}
		maxVersion := 0
		for rows.Next() {
			var keyID string
			if err := rows.Scan(&keyID); err != nil {
				rows.Close()
				return err
			}
			if v := keyVersion(keyID); v > maxVersion {
				maxVersion = v
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		newKey = InstanceKey{
			ID:        NewID(),
			KeyID:     InstanceKeyID(origin, maxVersion+1),
			Algorithm: KeyAlgorithmEd25519,
			PublicKey: publicKey,
			CreatedAt: now,
		}
		if _, err := tx.Exec(ctx, `UPDATE instance_keys SET revoked_at = now() WHERE revoked_at IS NULL`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO instance_keys (id, key_id, algorithm, public_key, private_key_ciphertext, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			newKey.ID, newKey.KeyID, newKey.Algorithm, newKey.PublicKey, sealed, newKey.CreatedAt,
		); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: origin, Action: "instance.key.rotate", TargetType: "instance", TargetID: origin,
			Metadata: map[string]any{"keyId": newKey.KeyID},
		})
	})
	if err != nil {
		return InstanceKey{}, nil, err
	}
	return newKey, sealed, nil
}
