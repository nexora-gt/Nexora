package signing

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const ActorSignatureHeader = "Nexora-Actor-Signature"

var ErrInvalidActorSignature = errors.New("invalid actor signature")

// ActorSigningInput returns the exact bytes signed by an actor key.
func ActorSigningInput(contentDigest string) []byte {
	return []byte("nexora-activity-v1\n" + strings.TrimSpace(contentDigest))
}

// SignActorHeader signs the Content-Digest value of an activity with an actor key.
func SignActorHeader(keyID string, privateKey ed25519.PrivateKey, contentDigest string) (string, error) {
	if strings.TrimSpace(keyID) == "" {
		return "", errors.New("actor key ID is empty")
	}
	if len(privateKey) != ed25519.PrivateKeySize {
		return "", errors.New("invalid actor ed25519 private key")
	}
	if strings.TrimSpace(contentDigest) == "" {
		return "", errors.New("content digest is empty")
	}
	signature := ed25519.Sign(privateKey, ActorSigningInput(contentDigest))
	return fmt.Sprintf("keyid=%s,alg=%q,signature=%s",
		strconv.Quote(keyID), AlgorithmEd25519, strconv.Quote(base64.StdEncoding.EncodeToString(signature))), nil
}

// ActorSignature is the parsed Nexora-Actor-Signature header.
type ActorSignature struct {
	KeyID     string
	Algorithm string
	Signature []byte
}

// ParseActorHeader parses a Nexora-Actor-Signature header value.
func ParseActorHeader(header string) (ActorSignature, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return ActorSignature{}, fmt.Errorf("%w: missing header", ErrInvalidActorSignature)
	}
	parts, err := splitHeaderParams(header)
	if err != nil {
		return ActorSignature{}, err
	}
	result := ActorSignature{
		KeyID:     parts["keyid"],
		Algorithm: parts["alg"],
	}
	if result.KeyID == "" {
		return ActorSignature{}, fmt.Errorf("%w: missing keyid", ErrInvalidActorSignature)
	}
	if result.Algorithm != AlgorithmEd25519 {
		return ActorSignature{}, fmt.Errorf("%w: unsupported algorithm %q", ErrInvalidActorSignature, result.Algorithm)
	}
	sig, err := base64.StdEncoding.DecodeString(parts["signature"])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return ActorSignature{}, fmt.Errorf("%w: malformed signature", ErrInvalidActorSignature)
	}
	result.Signature = sig
	return result, nil
}

// VerifyActorHeader verifies a Nexora-Actor-Signature header against a digest.
func VerifyActorHeader(header, contentDigest string, publicKey ed25519.PublicKey) (ActorSignature, error) {
	parsed, err := ParseActorHeader(header)
	if err != nil {
		return ActorSignature{}, err
	}
	if len(publicKey) != ed25519.PublicKeySize {
		return ActorSignature{}, errors.New("invalid actor public key")
	}
	if !ed25519.Verify(publicKey, ActorSigningInput(contentDigest), parsed.Signature) {
		return ActorSignature{}, fmt.Errorf("%w: verification failed", ErrInvalidActorSignature)
	}
	return parsed, nil
}

func splitHeaderParams(header string) (map[string]string, error) {
	params := make(map[string]string)
	var current strings.Builder
	inQuotes := false
	escaped := false
	flush := func() error {
		part := strings.TrimSpace(current.String())
		current.Reset()
		if part == "" {
			return nil
		}
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			return fmt.Errorf("%w: malformed parameter", ErrInvalidActorSignature)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				return fmt.Errorf("%w: malformed quoted value", ErrInvalidActorSignature)
			}
			value = unquoted
		}
		params[key] = value
		return nil
	}
	for _, r := range header {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
		case r == '\\' && inQuotes:
			current.WriteRune(r)
			escaped = true
		case r == '"':
			inQuotes = !inQuotes
			current.WriteRune(r)
		case r == ',' && !inQuotes:
			if err := flush(); err != nil {
				return nil, err
			}
		default:
			current.WriteRune(r)
		}
	}
	if inQuotes {
		return nil, fmt.Errorf("%w: unterminated quote", ErrInvalidActorSignature)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return params, nil
}
