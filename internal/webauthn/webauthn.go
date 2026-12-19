// Package webauthn implements the small subset of WebAuthn needed for Nexora
// passkeys: ES256 (P-256) credentials with "none" attestation and assertion
// verification. It has no external dependencies.
package webauthn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
)

const (
	FlagUserPresent  = 0x01
	FlagUserVerified = 0x04
	FlagAttestedData = 0x40
)

type ClientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

func ParseClientData(raw []byte) (ClientData, error) {
	var data ClientData
	if err := json.Unmarshal(raw, &data); err != nil {
		return ClientData{}, fmt.Errorf("decode client data: %w", err)
	}
	if data.Type == "" || data.Challenge == "" || data.Origin == "" {
		return ClientData{}, errors.New("client data is missing required fields")
	}
	return data, nil
}

// RPID extracts the WebAuthn relying-party id from a host[:port] domain.
func RPID(domain string) string {
	domain = strings.TrimSpace(domain)
	if host, _, err := net.SplitHostPort(domain); err == nil {
		return host
	}
	return strings.Trim(domain, "[]")
}

// DecodeAttestationObject extracts fmt and authData from an attestationObject.
func DecodeAttestationObject(raw []byte) (format string, authData []byte, err error) {
	value, rest, err := decodeCBOR(raw)
	if err != nil {
		return "", nil, fmt.Errorf("decode attestation object: %w", err)
	}
	if len(rest) != 0 {
		return "", nil, errors.New("attestation object has trailing bytes")
	}
	obj, ok := value.(map[any]any)
	if !ok {
		return "", nil, errors.New("attestation object is not a CBOR map")
	}
	format, _ = obj["fmt"].(string)
	if format == "" {
		return "", nil, errors.New("attestation object has no fmt")
	}
	authData, ok = obj["authData"].([]byte)
	if !ok || len(authData) == 0 {
		return "", nil, errors.New("attestation object has no authData")
	}
	return format, authData, nil
}

type AuthenticatorData struct {
	RPIDHash       []byte
	Flags          byte
	SignCount      uint32
	AAGUID         []byte
	CredentialID   []byte
	COSEKey        []byte
	PublicKey      *ecdsa.PublicKey
	PublicKeyBytes []byte // uncompressed point (0x04 || X || Y)
}

func ParseAuthenticatorData(data []byte) (*AuthenticatorData, error) {
	if len(data) < 37 {
		return nil, errors.New("authenticator data is too short")
	}
	parsed := &AuthenticatorData{
		RPIDHash:  append([]byte(nil), data[:32]...),
		Flags:     data[32],
		SignCount: binary.BigEndian.Uint32(data[33:37]),
	}
	if parsed.Flags&FlagAttestedData == 0 {
		return parsed, nil
	}
	if len(data) < 37+16+2 {
		return nil, errors.New("attested credential data is truncated")
	}
	parsed.AAGUID = append([]byte(nil), data[37:53]...)
	credLen := int(binary.BigEndian.Uint16(data[53:55]))
	if credLen == 0 || len(data) < 55+credLen+1 {
		return nil, errors.New("credential id is truncated")
	}
	parsed.CredentialID = append([]byte(nil), data[55:55+credLen]...)
	parsed.COSEKey = append([]byte(nil), data[55+credLen:]...)
	pub, uncompressed, err := parseCOSEKey(parsed.COSEKey)
	if err != nil {
		return nil, err
	}
	parsed.PublicKey = pub
	parsed.PublicKeyBytes = uncompressed
	return parsed, nil
}

func parseCOSEKey(raw []byte) (*ecdsa.PublicKey, []byte, error) {
	value, rest, err := decodeCBOR(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("decode COSE key: %w", err)
	}
	if len(rest) != 0 {
		return nil, nil, errors.New("COSE key has trailing bytes")
	}
	key, ok := value.(map[any]any)
	if !ok {
		return nil, nil, errors.New("COSE key is not a CBOR map")
	}
	kty, _ := key[int64(1)].(int64)
	alg, _ := key[int64(3)].(int64)
	crv, _ := key[int64(-1)].(int64)
	x, _ := key[int64(-2)].([]byte)
	y, _ := key[int64(-3)].([]byte)
	if kty != 2 || alg != -7 || crv != 1 {
		return nil, nil, errors.New("only ES256 (P-256) passkeys are supported")
	}
	if len(x) != 32 || len(y) != 32 {
		return nil, nil, errors.New("P-256 coordinates must be 32 bytes")
	}
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: newBigInt(x), Y: newBigInt(y)}
	if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
		return nil, nil, errors.New("COSE key point is not on P-256")
	}
	uncompressed := elliptic.Marshal(elliptic.P256(), pub.X, pub.Y)
	return pub, uncompressed, nil
}

// PublicKeyFromUncompressed reconstructs a P-256 public key from its 65-byte
// uncompressed point representation.
func PublicKeyFromUncompressed(raw []byte) (*ecdsa.PublicKey, error) {
	if len(raw) != 65 || raw[0] != 4 {
		return nil, errors.New("invalid P-256 uncompressed public key")
	}
	x := newBigInt(raw[1:33])
	y := newBigInt(raw[33:65])
	if !elliptic.P256().IsOnCurve(x, y) {
		return nil, errors.New("public key point is not on P-256")
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
}

// VerifyAssertion verifies a WebAuthn assertion signature. The signed message
// is authenticatorData || SHA-256(clientDataJSON).
func VerifyAssertion(pub *ecdsa.PublicKey, authData, clientDataJSON, signature []byte) error {
	clientHash := sha256.Sum256(clientDataJSON)
	signed := make([]byte, 0, len(authData)+len(clientHash))
	signed = append(signed, authData...)
	signed = append(signed, clientHash[:]...)
	digest := sha256.Sum256(signed)
	if !ecdsa.VerifyASN1(pub, digest[:], signature) {
		return errors.New("passkey signature verification failed")
	}
	return nil
}

// --- Minimal definite-length CBOR decoder ---

func decodeCBOR(data []byte) (any, []byte, error) {
	if len(data) == 0 {
		return nil, nil, errors.New("unexpected end of CBOR data")
	}
	initial := data[0]
	major := initial >> 5
	additional := initial & 0x1f
	rest := data[1:]

	uintVal := func(additional byte, rest []byte) (uint64, []byte, error) {
		switch {
		case additional < 24:
			return uint64(additional), rest, nil
		case additional == 24:
			if len(rest) < 1 {
				return 0, nil, errors.New("truncated CBOR uint8")
			}
			return uint64(rest[0]), rest[1:], nil
		case additional == 25:
			if len(rest) < 2 {
				return 0, nil, errors.New("truncated CBOR uint16")
			}
			return uint64(binary.BigEndian.Uint16(rest[:2])), rest[2:], nil
		case additional == 26:
			if len(rest) < 4 {
				return 0, nil, errors.New("truncated CBOR uint32")
			}
			return uint64(binary.BigEndian.Uint32(rest[:4])), rest[4:], nil
		case additional == 27:
			if len(rest) < 8 {
				return 0, nil, errors.New("truncated CBOR uint64")
			}
			return binary.BigEndian.Uint64(rest[:8]), rest[8:], nil
		default:
			return 0, nil, fmt.Errorf("unsupported CBOR additional info %d", additional)
		}
	}

	length, rest, err := uintVal(additional, rest)
	if err != nil {
		return nil, nil, err
	}

	switch major {
	case 0:
		return int64(length), rest, nil
	case 1:
		return -1 - int64(length), rest, nil
	case 2:
		if length > uint64(len(rest)) {
			return nil, nil, errors.New("truncated CBOR byte string")
		}
		return append([]byte(nil), rest[:length]...), rest[length:], nil
	case 3:
		if length > uint64(len(rest)) {
			return nil, nil, errors.New("truncated CBOR text string")
		}
		return string(rest[:length]), rest[length:], nil
	case 4:
		if length > uint64(len(rest)) {
			return nil, nil, errors.New("truncated CBOR array")
		}
		arr := make([]any, 0, length)
		for i := uint64(0); i < length; i++ {
			var item any
			item, rest, err = decodeCBOR(rest)
			if err != nil {
				return nil, nil, err
			}
			arr = append(arr, item)
		}
		return arr, rest, nil
	case 5:
		if length > uint64(len(rest)) {
			return nil, nil, errors.New("truncated CBOR map")
		}
		m := make(map[any]any, length)
		for i := uint64(0); i < length; i++ {
			var key, value any
			key, rest, err = decodeCBOR(rest)
			if err != nil {
				return nil, nil, err
			}
			value, rest, err = decodeCBOR(rest)
			if err != nil {
				return nil, nil, err
			}
			switch key.(type) {
			case int64, string:
				m[key] = value
			default:
				return nil, nil, errors.New("unsupported CBOR map key type")
			}
		}
		return m, rest, nil
	case 6:
		// Tags are not used by the WebAuthn structures we parse.
		return decodeCBOR(rest)
	case 7:
		switch additional {
		case 20:
			return false, rest, nil
		case 21:
			return true, rest, nil
		case 22, 23:
			return nil, rest, nil
		default:
			return nil, nil, fmt.Errorf("unsupported CBOR simple value %d", additional)
		}
	default:
		return nil, nil, fmt.Errorf("unsupported CBOR major type %d", major)
	}
}

func newBigInt(b []byte) *big.Int {
	return new(big.Int).SetBytes(b)
}
