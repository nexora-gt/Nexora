package identity

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nexora.dev/nexora/internal/storage"
)

const keyringMagic = "NXK1"

// Keyring holds one or more AES-256 master keys. New ciphertexts are always
// sealed with the primary key, while older ciphertexts remain decryptable with
// retained keys so rotation can happen online without downtime.
type Keyring struct {
	mu      sync.RWMutex
	path    string
	primary string
	keys    map[string][]byte
}

type keyringFile struct {
	Version int    `json:"version"`
	Primary string `json:"primary"`
	Keys    []struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	} `json:"keys"`
}

func keyFingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:8])
}

func validateMasterKey(key []byte) error {
	if len(key) != MasterKeySize {
		return fmt.Errorf("master key must be %d bytes, got %d", MasterKeySize, len(key))
	}
	return nil
}

// NewKeyring builds an in-memory keyring with a single primary key.
func NewKeyring(key []byte) *Keyring {
	copied := append([]byte(nil), key...)
	id := keyFingerprint(copied)
	return &Keyring{
		primary: id,
		keys:    map[string][]byte{id: copied},
	}
}

func parseKeyringData(data []byte) (*Keyring, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("master key file is empty")
	}
	if strings.HasPrefix(trimmed, "{") {
		var file keyringFile
		if err := json.Unmarshal([]byte(trimmed), &file); err != nil {
			return nil, fmt.Errorf("decode master keyring: %w", err)
		}
		if file.Version != 1 {
			return nil, fmt.Errorf("unsupported master keyring version %d", file.Version)
		}
		kr := &Keyring{primary: file.Primary, keys: map[string][]byte{}}
		for _, item := range file.Keys {
			key, err := base64.StdEncoding.DecodeString(item.Key)
			if err != nil {
				return nil, fmt.Errorf("decode master key %s: %w", item.ID, err)
			}
			if err := validateMasterKey(key); err != nil {
				return nil, err
			}
			if item.ID == "" {
				return nil, errors.New("master keyring entry has an empty id")
			}
			kr.keys[item.ID] = key
		}
		if len(kr.keys) == 0 || kr.keys[kr.primary] == nil {
			return nil, errors.New("master keyring has no primary key")
		}
		return kr, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		return nil, fmt.Errorf("decode master key: %w", err)
	}
	if err := validateMasterKey(decoded); err != nil {
		return nil, err
	}
	id := keyFingerprint(decoded)
	return &Keyring{primary: id, keys: map[string][]byte{id: decoded}}, nil
}

func readKeyringFile(path string) (*Keyring, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	kr, err := parseKeyringData(data)
	if err != nil {
		return nil, nil, err
	}
	kr.path = path
	return kr, data, nil
}

// LoadOrCreateKeyring loads a master key file (either the legacy single-key
// base64 format or a JSON keyring) and creates a legacy key file if missing.
func LoadOrCreateKeyring(path string) (*Keyring, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("master key path is empty")
	}
	kr, _, err := readKeyringFile(path)
	if err == nil {
		return kr, nil
	}
	if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read master key: %w", err)
	}
	key := make([]byte, MasterKeySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create master key directory: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	if err := os.WriteFile(path, []byte(encoded), 0o600); err != nil {
		return nil, fmt.Errorf("write master key: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	kr = NewKeyring(key)
	kr.path = path
	return kr, nil
}

// PrimaryKey returns a copy of the current primary key.
func (k *Keyring) PrimaryKey() []byte {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return append([]byte(nil), k.keys[k.primary]...)
}

// PrimaryID returns the id of the active encryption key.
func (k *Keyring) PrimaryID() string {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.primary
}

// EncryptPrivateKey seals privateKey with the primary key and prefixes the
// ciphertext with the key id so future rotations can still decrypt it.
func (k *Keyring) EncryptPrivateKey(privateKey []byte) ([]byte, error) {
	k.mu.RLock()
	id := k.primary
	key := append([]byte(nil), k.keys[id]...)
	k.mu.RUnlock()
	if len(id) > 255 {
		return nil, errors.New("master key id is too long")
	}
	sealed, err := EncryptPrivateKey(key, privateKey)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(keyringMagic)+1+len(id)+len(sealed))
	out = append(out, keyringMagic...)
	out = append(out, byte(len(id)))
	out = append(out, id...)
	out = append(out, sealed...)
	return out, nil
}

// DecryptPrivateKey opens a keyring-encoded ciphertext or a legacy single-key
// ciphertext. Legacy ciphertexts are tried against the primary key first and
// then every retained key.
func (k *Keyring) DecryptPrivateKey(ciphertext []byte) (ed25519.PrivateKey, error) {
	if len(ciphertext) >= len(keyringMagic)+1 && string(ciphertext[:len(keyringMagic)]) == keyringMagic {
		idLen := int(ciphertext[len(keyringMagic)])
		header := len(keyringMagic) + 1 + idLen
		if header > len(ciphertext) {
			return nil, errors.New("encrypted private key header is truncated")
		}
		id := string(ciphertext[len(keyringMagic)+1 : header])
		k.mu.RLock()
		key := k.keys[id]
		k.mu.RUnlock()
		if key == nil {
			return nil, fmt.Errorf("master key %s is not in the keyring", id)
		}
		return DecryptPrivateKey(key, ciphertext[header:])
	}
	k.mu.RLock()
	primary := append([]byte(nil), k.keys[k.primary]...)
	others := make([][]byte, 0, len(k.keys))
	for id, key := range k.keys {
		if id != k.primary {
			others = append(others, append([]byte(nil), key...))
		}
	}
	k.mu.RUnlock()
	if key, err := DecryptPrivateKey(primary, ciphertext); err == nil {
		return key, nil
	}
	for _, key := range others {
		if plain, err := DecryptPrivateKey(key, ciphertext); err == nil {
			return plain, nil
		}
	}
	return nil, errors.New("could not decrypt private key with any master key")
}

// Rotate generates a new primary master key, persists the extended keyring
// (keeping old keys for decryption), and switches the in-memory primary. It
// returns the new key id and the path of the backup of the previous key file.
// Database ciphertexts are not rewritten here; call ReencryptStoredKeys.
func (k *Keyring) Rotate() (newKeyID string, backupPath string, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	newKey := make([]byte, MasterKeySize)
	if _, err := io.ReadFull(rand.Reader, newKey); err != nil {
		return "", "", fmt.Errorf("generate new master key: %w", err)
	}
	newID := keyFingerprint(newKey)
	if _, exists := k.keys[newID]; exists {
		return "", "", errors.New("generated master key collides with an existing key")
	}
	nextKeys := make(map[string][]byte, len(k.keys)+1)
	for id, key := range k.keys {
		nextKeys[id] = key
	}
	nextKeys[newID] = newKey

	if k.path != "" {
		oldData, readErr := os.ReadFile(k.path)
		if readErr == nil {
			backupPath = k.path + ".bak-" + time.Now().UTC().Format("20060102-150405")
			if err := os.WriteFile(backupPath, oldData, 0o600); err != nil {
				return "", "", fmt.Errorf("write master key backup: %w", err)
			}
			_ = os.Chmod(backupPath, 0o600)
		} else if !os.IsNotExist(readErr) {
			return "", "", fmt.Errorf("read master key for backup: %w", readErr)
		}
		file := keyringFile{Version: 1, Primary: newID}
		for id, key := range nextKeys {
			file.Keys = append(file.Keys, struct {
				ID  string `json:"id"`
				Key string `json:"key"`
			}{ID: id, Key: base64.StdEncoding.EncodeToString(key)})
		}
		encoded, marshalErr := json.MarshalIndent(file, "", "  ")
		if marshalErr != nil {
			return "", "", marshalErr
		}
		tmp, tmpErr := os.CreateTemp(filepath.Dir(k.path), ".nexora-keyring-*")
		if tmpErr != nil {
			return "", "", fmt.Errorf("create temporary keyring: %w", tmpErr)
		}
		tmpPath := tmp.Name()
		if _, err := tmp.Write(append(encoded, '\n')); err != nil {
			tmp.Close()
			_ = os.Remove(tmpPath)
			return "", "", err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpPath)
			return "", "", err
		}
		_ = os.Chmod(tmpPath, 0o600)
		if err := os.Rename(tmpPath, k.path); err != nil {
			_ = os.Remove(tmpPath)
			return "", "", fmt.Errorf("replace master keyring: %w", err)
		}
	}

	k.keys = nextKeys
	k.primary = newID
	return newID, backupPath, nil
}

// ReencryptStoredKeys rewrites every stored actor and instance private key
// with the current primary master key in a single transaction. Old keys remain
// in the keyring, so the operation is safe to retry after a crash.
func ReencryptStoredKeys(ctx context.Context, db *storage.DB, keyring *Keyring) (int, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	type tableRef struct {
		table string
		id    string
	}
	tables := []tableRef{
		{table: "actor_keys", id: "id"},
		{table: "instance_keys", id: "id"},
	}
	total := 0
	for _, ref := range tables {
		rows, err := tx.Query(ctx, `SELECT `+ref.id+`::text, private_key_ciphertext FROM `+ref.table+` WHERE private_key_ciphertext IS NOT NULL ORDER BY `+ref.id+` FOR UPDATE`)
		if err != nil {
			return 0, err
		}
		type rowData struct {
			id         string
			ciphertext []byte
		}
		var batch []rowData
		for rows.Next() {
			var item rowData
			if err := rows.Scan(&item.id, &item.ciphertext); err != nil {
				rows.Close()
				return 0, err
			}
			batch = append(batch, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, item := range batch {
			plain, err := keyring.DecryptPrivateKey(item.ciphertext)
			if err != nil {
				return 0, fmt.Errorf("decrypt %s %s: %w", ref.table, item.id, err)
			}
			sealed, err := keyring.EncryptPrivateKey(plain)
			if err != nil {
				return 0, fmt.Errorf("encrypt %s %s: %w", ref.table, item.id, err)
			}
			if _, err := tx.Exec(ctx, `UPDATE `+ref.table+` SET private_key_ciphertext = $2 WHERE id = $1`, item.id, sealed); err != nil {
				return 0, err
			}
			total++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return total, nil
}

// KeysEqual compares two 32-byte keys in constant time.
func KeysEqual(a, b []byte) bool {
	return subtle.ConstantTimeCompare(a, b) == 1
}

const bytesMagic = "NXB1"

func encryptRaw(key, plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plain, nil), nil
}

func decryptRaw(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize() {
		return nil, errors.New("ciphertext is too short")
	}
	nonce, sealed := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	return gcm.Open(nil, nonce, sealed, nil)
}

// EncryptBytes seals arbitrary secret bytes with the primary key.
func (k *Keyring) EncryptBytes(plain []byte) ([]byte, error) {
	k.mu.RLock()
	id := k.primary
	key := append([]byte(nil), k.keys[id]...)
	k.mu.RUnlock()
	sealed, err := encryptRaw(key, plain)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(bytesMagic)+1+len(id)+len(sealed))
	out = append(out, bytesMagic...)
	out = append(out, byte(len(id)))
	out = append(out, id...)
	out = append(out, sealed...)
	return out, nil
}

// DecryptBytes opens a byte envelope produced by EncryptBytes.
func (k *Keyring) DecryptBytes(ciphertext []byte) ([]byte, error) {
	if len(ciphertext) < len(bytesMagic)+1 || string(ciphertext[:len(bytesMagic)]) != bytesMagic {
		return nil, errors.New("invalid encrypted bytes envelope")
	}
	idLen := int(ciphertext[len(bytesMagic)])
	header := len(bytesMagic) + 1 + idLen
	if header > len(ciphertext) {
		return nil, errors.New("encrypted bytes header is truncated")
	}
	id := string(ciphertext[len(bytesMagic)+1 : header])
	k.mu.RLock()
	key := k.keys[id]
	k.mu.RUnlock()
	if key == nil {
		return nil, fmt.Errorf("master key %s is not in the keyring", id)
	}
	return decryptRaw(key, ciphertext[header:])
}
