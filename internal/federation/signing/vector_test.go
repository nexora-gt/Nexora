package signing

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type signatureVector struct {
	Method         string `json:"method"`
	URL            string `json:"url"`
	ExternalOrigin string `json:"externalOrigin"`
	PublicKey      string `json:"publicKey"`
	Date           string `json:"date"`
	Nonce          string `json:"nonce"`
	ContentDigest  string `json:"contentDigest"`
	SignatureInput string `json:"signatureInput"`
	Signature      string `json:"signature"`
	Body           string `json:"body"`
	VerifyAt       string `json:"verifyAt"`
}

func TestSignatureVector(t *testing.T) {
	path := filepath.Join("..", "..", "..", "protocol", "np", "v1", "test-vectors", "signature-ed25519.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read vector: %v", err)
	}
	var vector signatureVector
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatalf("parse vector: %v", err)
	}
	publicKey, err := base64.StdEncoding.DecodeString(vector.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	verifyAt, err := time.Parse(time.RFC3339, vector.VerifyAt)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(vector.Method, vector.URL, strings.NewReader(vector.Body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(DateHeader, vector.Date)
	req.Header.Set(NonceHeader, vector.Nonce)
	req.Header.Set(ContentDigestHeader, vector.ContentDigest)
	req.Header.Set(SignatureInputHeader, vector.SignatureInput)
	req.Header.Set(SignatureHeader, vector.Signature)

	info, err := VerifyRequest(req, vector.ExternalOrigin, publicKey, verifyAt, 5*time.Minute)
	if err != nil {
		t.Fatalf("VerifyRequest: %v", err)
	}
	if info.KeyID != "https://a.example/federation/v1/keys/instance#key-1" {
		t.Fatalf("key id = %q", info.KeyID)
	}
}
