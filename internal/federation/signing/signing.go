package signing

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	SignatureInputHeader = "Signature-Input"
	SignatureHeader      = "Signature"
	NonceHeader          = "Nexora-Nonce"
	ContentDigestHeader  = "Content-Digest"
	DateHeader           = "Date"
	SignatureLabel       = "sig1"
	AlgorithmEd25519     = "ed25519"

	defaultLifetime = 5 * time.Minute
	maxLifetime     = 10 * time.Minute
)

var (
	ErrMissingSignature = errors.New("missing signature headers")
	ErrInvalidSignature = errors.New("invalid request signature")
	ErrExpiredSignature = errors.New("signature timestamp is outside the accepted window")
	ErrUnsupported      = errors.New("unsupported signature component")
	ErrDigestMismatch   = errors.New("content digest does not match body")
)

var componentNamePattern = regexp.MustCompile(`"([^"]+)"`)

// SignatureInfo is the parsed metadata from Signature-Input.
type SignatureInfo struct {
	KeyID      string
	Created    int64
	Expires    int64
	Components []string
}

// ContentDigest computes an RFC 9530 sha-256 Content-Digest value.
func ContentDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
}

// VerifyContentDigest checks a Content-Digest header against the body.
func VerifyContentDigest(body []byte, header string) error {
	expected := ContentDigest(body)
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(header)), []byte(expected)) != 1 {
		return ErrDigestMismatch
	}
	return nil
}

// SignRequest signs an outgoing HTTP request with an Ed25519 instance key.
// req.URL must be absolute. The body is read and restored.
func SignRequest(req *http.Request, keyID string, privateKey ed25519.PrivateKey, now time.Time) error {
	if req == nil || req.URL == nil || !req.URL.IsAbs() {
		return errors.New("request URL must be absolute for signing")
	}
	if len(privateKey) != ed25519.PrivateKeySize {
		return errors.New("invalid ed25519 private key")
	}
	if strings.TrimSpace(keyID) == "" {
		return errors.New("key ID is empty")
	}

	body, err := readAndRestoreBody(req)
	if err != nil {
		return err
	}
	now = now.UTC()
	date := now.Format(http.TimeFormat)
	nonce, err := generateNonce()
	if err != nil {
		return err
	}
	req.Header.Set(DateHeader, date)
	req.Header.Set(NonceHeader, nonce)

	components := []string{"@method", "@target-uri", "@authority"}
	if len(body) > 0 {
		req.Header.Set(ContentDigestHeader, ContentDigest(body))
		components = append(components, "content-digest")
	}
	components = append(components, "date", "nexora-nonce")

	targetURI := req.URL.String()
	authority := req.URL.Host
	paramsLine := formatSignatureParams(components, now, keyID)
	base := buildSignatureBase(req.Method, targetURI, authority, req.Header, components, paramsLine)
	signature := ed25519.Sign(privateKey, []byte(base))

	req.Header.Set(SignatureInputHeader, SignatureLabel+"="+paramsLine)
	req.Header.Set(SignatureHeader, SignatureLabel+"=:"+base64.StdEncoding.EncodeToString(signature)+":")
	return nil
}

func readAndRestoreBody(req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, fmt.Errorf("read request body: %w", err)
	}
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	return body, nil
}

func generateNonce() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func formatComponentList(components []string) string {
	quoted := make([]string, len(components))
	for i, component := range components {
		quoted[i] = strconv.Quote(component)
	}
	return "(" + strings.Join(quoted, " ") + ")"
}

func formatSignatureParams(components []string, now time.Time, keyID string) string {
	expires := now.Add(defaultLifetime)
	return fmt.Sprintf("%s;created=%d;expires=%d;keyid=%s;alg=%q",
		formatComponentList(components), now.Unix(), expires.Unix(), strconv.Quote(keyID), AlgorithmEd25519)
}

func buildSignatureBase(method, targetURI, authority string, headers http.Header, components []string, paramsLine string) string {
	var lines []string
	for _, component := range components {
		var value string
		switch component {
		case "@method":
			value = strings.ToUpper(method)
		case "@target-uri":
			value = targetURI
		case "@authority":
			value = authority
		default:
			value = strings.TrimSpace(headers.Get(component))
		}
		lines = append(lines, strconv.Quote(component)+": "+value)
	}
	lines = append(lines, `"@signature-params": `+paramsLine)
	return strings.Join(lines, "\n")
}

// VerifyRequest verifies an incoming NP/1 HTTP request. externalOrigin is the
// recipient's configured origin and is used to reconstruct @target-uri and
// @authority instead of trusting Host headers.
func VerifyRequest(req *http.Request, externalOrigin string, publicKey ed25519.PublicKey, now time.Time, skew time.Duration) (SignatureInfo, error) {
	if req == nil {
		return SignatureInfo{}, ErrMissingSignature
	}
	if len(publicKey) != ed25519.PublicKeySize {
		return SignatureInfo{}, errors.New("invalid ed25519 public key")
	}
	info, paramsLine, signature, err := parseHeaders(req.Header)
	if err != nil {
		return SignatureInfo{}, err
	}
	if info.KeyID == "" {
		return SignatureInfo{}, fmt.Errorf("%w: missing keyid", ErrInvalidSignature)
	}
	if info.Created == 0 || info.Expires == 0 {
		return SignatureInfo{}, fmt.Errorf("%w: missing created or expires", ErrInvalidSignature)
	}
	if info.Expires <= info.Created || time.Duration(info.Expires-info.Created)*time.Second > maxLifetime {
		return SignatureInfo{}, fmt.Errorf("%w: invalid signature lifetime", ErrInvalidSignature)
	}

	now = now.UTC()
	if now.Unix() < info.Created-int64(skew.Seconds()) || now.Unix() > info.Expires+int64(skew.Seconds()) {
		return SignatureInfo{}, ErrExpiredSignature
	}
	dateValue := strings.TrimSpace(req.Header.Get(DateHeader))
	if dateValue == "" {
		return SignatureInfo{}, fmt.Errorf("%w: missing Date", ErrInvalidSignature)
	}
	requestDate, err := http.ParseTime(dateValue)
	if err != nil {
		return SignatureInfo{}, fmt.Errorf("%w: invalid Date", ErrInvalidSignature)
	}
	diff := now.Sub(requestDate)
	if diff < 0 {
		diff = -diff
	}
	if diff > skew {
		return SignatureInfo{}, ErrExpiredSignature
	}
	if strings.TrimSpace(req.Header.Get(NonceHeader)) == "" {
		return SignatureInfo{}, fmt.Errorf("%w: missing nonce", ErrInvalidSignature)
	}

	body, err := readAndRestoreBody(req)
	if err != nil {
		return SignatureInfo{}, err
	}
	hasDigestComponent := contains(info.Components, "content-digest")
	if len(body) > 0 {
		if !hasDigestComponent {
			return SignatureInfo{}, fmt.Errorf("%w: content-digest is required for requests with a body", ErrInvalidSignature)
		}
		if err := VerifyContentDigest(body, req.Header.Get(ContentDigestHeader)); err != nil {
			return SignatureInfo{}, err
		}
	} else if hasDigestComponent {
		if err := VerifyContentDigest(body, req.Header.Get(ContentDigestHeader)); err != nil {
			return SignatureInfo{}, err
		}
	}

	origin, err := url.Parse(strings.TrimRight(externalOrigin, "/"))
	if err != nil || origin.Scheme == "" || origin.Host == "" {
		return SignatureInfo{}, errors.New("invalid external origin")
	}
	targetURI := origin.Scheme + "://" + origin.Host + req.URL.RequestURI()
	base := buildSignatureBase(req.Method, targetURI, origin.Host, req.Header, info.Components, paramsLine)
	if !ed25519.Verify(publicKey, []byte(base), signature) {
		return SignatureInfo{}, ErrInvalidSignature
	}
	return info, nil
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func parseHeaders(headers http.Header) (SignatureInfo, string, []byte, error) {
	input := strings.TrimSpace(headers.Get(SignatureInputHeader))
	if input == "" {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: missing Signature-Input", ErrMissingSignature)
	}
	signatureHeader := strings.TrimSpace(headers.Get(SignatureHeader))
	if signatureHeader == "" {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: missing Signature", ErrMissingSignature)
	}

	prefix := SignatureLabel + "="
	if !strings.HasPrefix(input, prefix) {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: unsupported Signature-Input label", ErrInvalidSignature)
	}
	rest := strings.TrimSpace(strings.TrimPrefix(input, prefix))
	if !strings.HasPrefix(rest, "(") {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: malformed component list", ErrInvalidSignature)
	}
	closeIdx := findClosingParen(rest)
	if closeIdx < 0 {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: unterminated component list", ErrInvalidSignature)
	}
	components, err := parseComponentList(rest[1:closeIdx])
	if err != nil {
		return SignatureInfo{}, "", nil, err
	}
	if len(components) == 0 {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: empty component list", ErrInvalidSignature)
	}
	paramsLine := rest
	params := parseParams(rest[closeIdx+1:])

	info := SignatureInfo{Components: components}
	if keyID, ok := params["keyid"]; ok {
		info.KeyID = keyID
	}
	if created, ok := params["created"]; ok {
		v, parseErr := strconv.ParseInt(created, 10, 64)
		if parseErr != nil {
			return SignatureInfo{}, "", nil, fmt.Errorf("%w: invalid created", ErrInvalidSignature)
		}
		info.Created = v
	}
	if expires, ok := params["expires"]; ok {
		v, parseErr := strconv.ParseInt(expires, 10, 64)
		if parseErr != nil {
			return SignatureInfo{}, "", nil, fmt.Errorf("%w: invalid expires", ErrInvalidSignature)
		}
		info.Expires = v
	}
	if alg, ok := params["alg"]; ok && alg != AlgorithmEd25519 {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: unsupported algorithm %q", ErrUnsupported, alg)
	}

	sigPrefix := SignatureLabel + "=:"
	sigValue := strings.TrimSpace(signatureHeader)
	if !strings.HasPrefix(sigValue, sigPrefix) || !strings.HasSuffix(sigValue, ":") {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: malformed Signature header", ErrInvalidSignature)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(sigValue, sigPrefix), ":"))
	if err != nil {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: invalid base64 signature", ErrInvalidSignature)
	}
	if len(raw) != ed25519.SignatureSize {
		return SignatureInfo{}, "", nil, fmt.Errorf("%w: invalid signature length", ErrInvalidSignature)
	}
	return info, paramsLine, raw, nil
}

func findClosingParen(value string) int {
	inQuotes := false
	for i, r := range value {
		switch r {
		case '"':
			inQuotes = !inQuotes
		case ')':
			if !inQuotes {
				return i
			}
		}
	}
	return -1
}

func parseComponentList(list string) ([]string, error) {
	matches := componentNamePattern.FindAllStringSubmatch(list, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("%w: no component names", ErrInvalidSignature)
	}
	components := make([]string, 0, len(matches))
	for _, match := range matches {
		name := strings.ToLower(match[1])
		switch name {
		case "@method", "@target-uri", "@authority", "content-digest", "date", "nexora-nonce":
			components = append(components, name)
		default:
			return nil, fmt.Errorf("%w: %s", ErrUnsupported, name)
		}
	}
	return components, nil
}

func parseParams(raw string) map[string]string {
	params := make(map[string]string)
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			if unquoted, err := strconv.Unquote(value); err == nil {
				value = unquoted
			}
		}
		params[key] = value
	}
	return params
}

// ParseKeyID returns the keyid from a request's Signature-Input header.
func ParseKeyID(req *http.Request) (string, error) {
	if req == nil {
		return "", ErrMissingSignature
	}
	info, _, _, err := parseHeaders(req.Header)
	if err != nil {
		return "", err
	}
	if info.KeyID == "" {
		return "", fmt.Errorf("%w: missing keyid", ErrInvalidSignature)
	}
	return info.KeyID, nil
}
