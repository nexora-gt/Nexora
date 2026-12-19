package identity

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
)

func TestKeyringRotateAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	kr, err := LoadOrCreateKeyring(path)
	if err != nil {
		t.Fatalf("LoadOrCreateKeyring: %v", err)
	}
	_, privateKey, err := GenerateEd25519Key()
	if err != nil {
		t.Fatal(err)
	}
	oldCipher, err := kr.EncryptPrivateKey(privateKey)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	oldPrimary := kr.PrimaryID()
	if oldPrimary == "" {
		t.Fatal("empty primary key id")
	}

	newID, backupPath, err := kr.Rotate()
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if newID == oldPrimary {
		t.Fatal("rotation did not change primary key id")
	}
	if backupPath == "" {
		t.Fatal("rotation returned no backup path")
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup missing: %v", err)
	}

	// Old ciphertext remains decryptable after rotation, new ciphertext uses the new key.
	plain, err := kr.DecryptPrivateKey(oldCipher)
	if err != nil || string(plain) != string(privateKey) {
		t.Fatalf("old ciphertext decrypt after rotate: %v", err)
	}
	newCipher, err := kr.EncryptPrivateKey(privateKey)
	if err != nil {
		t.Fatalf("encrypt with rotated key: %v", err)
	}
	if string(newCipher) == string(oldCipher) {
		t.Fatal("ciphertext unchanged after rotation")
	}

	// Reloading the JSON keyring retains both keys and the new primary.
	reloaded, err := LoadOrCreateKeyring(path)
	if err != nil {
		t.Fatalf("reload keyring: %v", err)
	}
	if reloaded.PrimaryID() != newID {
		t.Fatalf("reloaded primary = %q, want %q", reloaded.PrimaryID(), newID)
	}
	if _, err := reloaded.DecryptPrivateKey(oldCipher); err != nil {
		t.Fatalf("reloaded keyring cannot decrypt old ciphertext: %v", err)
	}
	if _, err := reloaded.DecryptPrivateKey(newCipher); err != nil {
		t.Fatalf("reloaded keyring cannot decrypt new ciphertext: %v", err)
	}
	if len(reloaded.PrimaryKey()) != MasterKeySize {
		t.Fatal("reloaded primary key has wrong size")
	}
}

func TestKeyringLegacyCompatibility(t *testing.T) {
	_, privateKey, err := GenerateEd25519Key()
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, MasterKeySize)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	legacyCipher, err := EncryptPrivateKey(raw, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	kr := NewKeyring(raw)
	plain, err := kr.DecryptPrivateKey(legacyCipher)
	if err != nil || string(plain) != string(privateKey) {
		t.Fatalf("legacy ciphertext decrypt: %v", err)
	}
	// Rotating keeps legacy ciphertext decryptable from retained keys.
	if _, _, err := kr.Rotate(); err != nil {
		t.Fatal(err)
	}
	plain, err = kr.DecryptPrivateKey(legacyCipher)
	if err != nil || string(plain) != string(privateKey) {
		t.Fatalf("legacy ciphertext decrypt after rotate: %v", err)
	}
}
