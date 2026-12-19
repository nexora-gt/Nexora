package identity

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	KeyAlgorithmEd25519 = "ed25519"
	MasterKeySize       = 32
)

// LoadOrCreateMasterKey loads a 32-byte base64 master key from path, creating
// it with restrictive permissions when it does not exist.
func LoadOrCreateMasterKey(path string) ([]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("master key path is empty")
	}
	data, err := os.ReadFile(path)
	if err == nil {
		kr, parseErr := parseKeyringData(data)
		if parseErr != nil {
			return nil, parseErr
		}
		return kr.PrimaryKey(), nil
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
	return key, nil
}

// GenerateEd25519Key returns a raw 32-byte public key and a 64-byte private key.
func GenerateEd25519Key() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate ed25519 key: %w", err)
	}
	return publicKey, privateKey, nil
}

// EncryptPrivateKey seals a private key with AES-256-GCM. The returned value
// is nonce || ciphertext.
func EncryptPrivateKey(masterKey, privateKey []byte) ([]byte, error) {
	if len(masterKey) != MasterKeySize {
		return nil, fmt.Errorf("master key must be %d bytes", MasterKeySize)
	}
	block, err := aes.NewCipher(masterKey)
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
	return gcm.Seal(nonce, nonce, privateKey, nil), nil
}

// DecryptPrivateKey opens a value produced by EncryptPrivateKey.
func DecryptPrivateKey(masterKey, ciphertext []byte) (ed25519.PrivateKey, error) {
	if len(masterKey) != MasterKeySize {
		return nil, fmt.Errorf("master key must be %d bytes", MasterKeySize)
	}
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize() {
		return nil, errors.New("encrypted private key is too short")
	}
	nonce, sealed := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt private key: %w", err)
	}
	if len(plain) != ed25519.PrivateKeySize {
		return nil, errors.New("decrypted private key has invalid length")
	}
	return ed25519.PrivateKey(plain), nil
}

func EncodePublicKey(publicKey ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(publicKey)
}

func DecodePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("public key must be %d bytes, got %d", ed25519.PublicKeySize, len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

func ActorKeyID(origin, username string, version int) string {
	return fmt.Sprintf("%s#key-%d", ActorURI(origin, username), version)
}

func InstanceKeyID(origin string, version int) string {
	return fmt.Sprintf("%s/federation/v1/keys/instance#key-%d", NormalizeOrigin(origin), version)
}
