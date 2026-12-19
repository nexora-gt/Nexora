package signing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func TestSignAndVerifyRequest(t *testing.T) {
	pub, priv := testKey(t)
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	body := []byte(`{"hello":"world"}`)
	req, err := http.NewRequest(http.MethodPost, "https://a.example/federation/v1/inbox", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if err := SignRequest(req, "https://a.example/federation/v1/keys/instance#key-1", priv, now); err != nil {
		t.Fatalf("SignRequest: %v", err)
	}
	if req.Header.Get(ContentDigestHeader) != ContentDigest(body) {
		t.Fatal("content digest header mismatch")
	}
	if _, err := VerifyRequest(req, "https://a.example", pub, now, 5*time.Minute); err != nil {
		t.Fatalf("VerifyRequest: %v", err)
	}
}

func TestVerifyRejectsTamperedBody(t *testing.T) {
	pub, priv := testKey(t)
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	req, _ := http.NewRequest(http.MethodPost, "https://a.example/federation/v1/inbox", strings.NewReader("original"))
	if err := SignRequest(req, "key-1", priv, now); err != nil {
		t.Fatal(err)
	}
	req.Body = io.NopCloser(strings.NewReader("tampered"))
	_, err := VerifyRequest(req, "https://a.example", pub, now, 5*time.Minute)
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("error = %v, want digest mismatch", err)
	}
}

func TestVerifyRejectsWrongKeyAndExpired(t *testing.T) {
	pub, priv := testKey(t)
	otherPub, _ := testKey(t)
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	req, _ := http.NewRequest(http.MethodGet, "https://a.example/users/alice", nil)
	if err := SignRequest(req, "key-1", priv, now); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRequest(req, "https://a.example", otherPub, now, 5*time.Minute); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("wrong key error = %v", err)
	}
	if _, err := VerifyRequest(req, "https://a.example", pub, now.Add(11*time.Minute), 5*time.Minute); !errors.Is(err, ErrExpiredSignature) {
		t.Fatalf("expired error = %v", err)
	}
}

func TestActorSignature(t *testing.T) {
	pub, priv := testKey(t)
	digest := ContentDigest([]byte(`{"type":"issue.comment"}`))
	header, err := SignActorHeader("https://a.example/users/alice#key-1", priv, digest)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := VerifyActorHeader(header, digest, pub)
	if err != nil {
		t.Fatalf("VerifyActorHeader: %v", err)
	}
	if parsed.KeyID != "https://a.example/users/alice#key-1" {
		t.Fatalf("key id = %q", parsed.KeyID)
	}
	if _, err := VerifyActorHeader(header, ContentDigest([]byte("different")), pub); !errors.Is(err, ErrInvalidActorSignature) {
		t.Fatalf("tampered digest error = %v", err)
	}
}
