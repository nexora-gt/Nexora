//go:build integration

package tests

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"testing"
)

type cborEntry struct {
	key any
	val []byte
}

func cborHead(major byte, n uint64) []byte {
	prefix := major << 5
	switch {
	case n < 24:
		return []byte{prefix | byte(n)}
	case n <= 0xff:
		return []byte{prefix | 24, byte(n)}
	case n <= 0xffff:
		out := []byte{prefix | 25, 0, 0}
		binary.BigEndian.PutUint16(out[1:], uint16(n))
		return out
	case n <= 0xffffffff:
		out := []byte{prefix | 26, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(out[1:], uint32(n))
		return out
	default:
		out := []byte{prefix | 27, 0, 0, 0, 0, 0, 0, 0, 0}
		binary.BigEndian.PutUint64(out[1:], n)
		return out
	}
}

func cborInt(v int64) []byte {
	if v >= 0 {
		return cborHead(0, uint64(v))
	}
	return cborHead(1, uint64(-1-v))
}

func cborBytes(b []byte) []byte {
	return append(cborHead(2, uint64(len(b))), b...)
}

func cborText(s string) []byte {
	return append(cborHead(3, uint64(len(s))), []byte(s)...)
}

func cborMap(entries []cborEntry) []byte {
	out := cborHead(5, uint64(len(entries)))
	for _, entry := range entries {
		switch k := entry.key.(type) {
		case int64:
			out = append(out, cborInt(k)...)
		case int:
			out = append(out, cborInt(int64(k))...)
		case string:
			out = append(out, cborText(k)...)
		default:
			panic("unsupported cbor key")
		}
		out = append(out, entry.val...)
	}
	return out
}

func pad32(v []byte) []byte {
	out := make([]byte, 32)
	copy(out[32-len(v):], v)
	return out
}

func TestPasskeyRegistrationAndLoginIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Passkeys", urlA)

	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credID := make([]byte, 32)
	if _, err := rand.Read(credID); err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString

	// Registration options.
	var options struct {
		Challenge string `json:"challenge"`
		RP        struct {
			ID string `json:"id"`
		} `json:"rp"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/passkeys/options", map[string]any{}, &options); status != http.StatusOK || options.Challenge == "" {
		t.Fatalf("passkey options status=%d options=%+v", status, options)
	}
	rpID := options.RP.ID
	x := pad32(priv.X.Bytes())
	y := pad32(priv.Y.Bytes())
	coseKey := cborMap([]cborEntry{
		{key: int64(1), val: cborInt(2)},
		{key: int64(3), val: cborInt(-7)},
		{key: int64(-1), val: cborInt(1)},
		{key: int64(-2), val: cborBytes(x)},
		{key: int64(-3), val: cborBytes(y)},
	})
	rpHash := sha256.Sum256([]byte(rpID))
	var authData bytes.Buffer
	authData.Write(rpHash[:])
	authData.WriteByte(0x41) // UP | AT
	authData.Write([]byte{0, 0, 0, 0})
	authData.Write(make([]byte, 16)) // AAGUID
	credLen := make([]byte, 2)
	binary.BigEndian.PutUint16(credLen, uint16(len(credID)))
	authData.Write(credLen)
	authData.Write(credID)
	authData.Write(coseKey)

	attestation := cborMap([]cborEntry{
		{key: "fmt", val: cborText("none")},
		{key: "attStmt", val: cborMap(nil)},
		{key: "authData", val: cborBytes(authData.Bytes())},
	})
	clientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   options.Challenge,
		"origin":      inst.url,
		"crossOrigin": false,
	})
	var created struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/passkeys", map[string]any{
		"name": "Test key",
		"credential": map[string]any{
			"id":    b64(credID),
			"rawId": b64(credID),
			"type":  "public-key",
			"response": map[string]any{
				"clientDataJSON":    b64(clientData),
				"attestationObject": b64(attestation),
			},
		},
	}, &created); status != http.StatusCreated || created.ID == "" {
		t.Fatalf("register passkey status=%d created=%+v", status, created)
	}

	var listed struct {
		Passkeys []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"passkeys"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/user/passkeys", nil, &listed); status != http.StatusOK || len(listed.Passkeys) != 1 || listed.Passkeys[0].Name != "Test key" {
		t.Fatalf("list passkeys status=%d list=%+v", status, listed)
	}

	// Login options and assertion.
	anon := newSession(t)
	var loginOptions struct {
		Challenge        string `json:"challenge"`
		RPID             string `json:"rpId"`
		AllowCredentials []struct {
			ID string `json:"id"`
		} `json:"allowCredentials"`
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/passkey/options", map[string]any{
		"username": "alice",
	}, &loginOptions); status != http.StatusOK || loginOptions.Challenge == "" || len(loginOptions.AllowCredentials) != 1 {
		t.Fatalf("passkey login options status=%d options=%+v", status, loginOptions)
	}
	if loginOptions.AllowCredentials[0].ID != b64(credID) {
		t.Fatalf("allow credential id = %q", loginOptions.AllowCredentials[0].ID)
	}
	assertionClientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   loginOptions.Challenge,
		"origin":      inst.url,
		"crossOrigin": false,
	})
	loginAuthData := bytes.NewBuffer(nil)
	loginAuthData.Write(rpHash[:])
	loginAuthData.WriteByte(0x01) // UP
	loginAuthData.Write([]byte{0, 0, 0, 1})
	clientHash := sha256.Sum256(assertionClientData)
	signed := append(append([]byte(nil), loginAuthData.Bytes()...), clientHash[:]...)
	digest := sha256.Sum256(signed)
	signature, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	loginPayload := map[string]any{
		"username": "alice",
		"credential": map[string]any{
			"id":    b64(credID),
			"rawId": b64(credID),
			"type":  "public-key",
			"response": map[string]any{
				"clientDataJSON":    b64(assertionClientData),
				"authenticatorData": b64(loginAuthData.Bytes()),
				"signature":         b64(signature),
			},
		},
	}
	var loggedIn authResponse
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/passkey/login", loginPayload, &loggedIn); status != http.StatusOK || loggedIn.Actor.Username != "alice" || loggedIn.CSRFToken == "" {
		t.Fatalf("passkey login status=%d resp=%+v", status, loggedIn)
	}
	if status := doJSON(t, anon, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusOK {
		t.Fatalf("session after passkey login status = %d", status)
	}
	// Replaying the same assertion is rejected (challenge consumed).
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/passkey/login", loginPayload, nil); status != http.StatusUnauthorized {
		t.Fatalf("replayed passkey assertion status = %d, want 401", status)
	}
	// Wrong signature is rejected.
	var badOptions struct {
		Challenge string `json:"challenge"`
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/passkey/options", map[string]any{"username": "alice"}, &badOptions); status != http.StatusOK {
		t.Fatalf("second passkey options status = %d", status)
	}
	badClientData, _ := json.Marshal(map[string]any{
		"type": "webauthn.get", "challenge": badOptions.Challenge, "origin": inst.url, "crossOrigin": false,
	})
	badAuthData := bytes.NewBuffer(nil)
	badAuthData.Write(rpHash[:])
	badAuthData.WriteByte(0x01)
	badAuthData.Write([]byte{0, 0, 0, 2})
	badSignature := append([]byte(nil), signature...)
	badSignature[0] ^= 0xff
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/passkey/login", map[string]any{
		"username": "alice",
		"credential": map[string]any{
			"id": b64(credID), "rawId": b64(credID), "type": "public-key",
			"response": map[string]any{
				"clientDataJSON": b64(badClientData), "authenticatorData": b64(badAuthData.Bytes()), "signature": b64(badSignature),
			},
		},
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("bad signature passkey login status = %d, want 401", status)
	}

	// Delete passkey.
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/user/passkeys/"+created.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete passkey status = %d", status)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/passkey/options", map[string]any{"username": "alice"}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("passkey options after delete status = %d, want 422", status)
	}
}
