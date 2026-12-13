package oidc

import (
	"crypto"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// Claim validation failures.
var (
	ErrTokenMalformed = errors.New("oidc: token is malformed")
	ErrTokenSignature = errors.New("oidc: token signature is invalid")
	ErrTokenExpired   = errors.New("oidc: token has expired")
	ErrTokenIssuer    = errors.New("oidc: token issuer mismatch")
	ErrTokenAudience  = errors.New("oidc: token audience mismatch")
)

// AccessClaims is the access token payload.
type AccessClaims struct {
	Issuer    string   `json:"iss"`
	Subject   string   `json:"sub"`
	Audience  []string `json:"aud"`
	Expiry    int64    `json:"exp"`
	IssuedAt  int64    `json:"iat"`
	NotBefore int64    `json:"nbf,omitempty"`
	JTI       string   `json:"jti"`
	SessionID string   `json:"sid,omitempty"`
	TenantID  string   `json:"tenant_id"`
	ClientID  string   `json:"client_id"`
	Scope     string   `json:"scope"`
	AMR       []string `json:"amr,omitempty"`
	ACR       string   `json:"acr,omitempty"`
	E2EE      string   `json:"e2ee,omitempty"`
}

// IDClaims is the identity token payload.
type IDClaims struct {
	Issuer            string   `json:"iss"`
	Subject           string   `json:"sub"`
	Audience          string   `json:"aud"`
	Expiry            int64    `json:"exp"`
	IssuedAt          int64    `json:"iat"`
	Nonce             string   `json:"nonce,omitempty"`
	AuthTime          int64    `json:"auth_time"`
	AMR               []string `json:"amr,omitempty"`
	ACR               string   `json:"acr,omitempty"`
	Name              string   `json:"name,omitempty"`
	PreferredUsername string   `json:"preferred_username,omitempty"`
	Email             string   `json:"email,omitempty"`
	EmailVerified     bool     `json:"email_verified,omitempty"`
	SessionID         string   `json:"sid,omitempty"`
	TenantID          string   `json:"tenant_id,omitempty"`
}

// Issuer signs and verifies tokens with a rotating keyring.
type Issuer struct {
	mu       sync.RWMutex
	keys     *Keyring
	issuer   string
	audience string
	leeway   time.Duration
	now      func() time.Time
}

// NewIssuer builds a token issuer.
func NewIssuer(keys *Keyring, issuer, audience string, leeway time.Duration) *Issuer {
	return &Issuer{keys: keys, issuer: issuer, audience: audience, leeway: leeway, now: time.Now}
}

// IssuerURL is the issuer identifier.
func (i *Issuer) IssuerURL() string { return i.issuer }

// Keyring exposes the signing keys for discovery documents.
func (i *Issuer) Keyring() *Keyring {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.keys
}

// Reload reads the key directory again, merges it with the keys already loaded so
// existing tokens keep verifying, and optionally activates the named key.
func (i *Issuer) Reload(dir, activeKid string) (*Keyring, error) {
	disk, err := LoadKeyring(dir)
	if err != nil {
		return nil, err
	}
	return i.mergeReload(disk, activeKid)
}

// ReloadFile reads the configured single key file again with the same merge semantics
// as Reload, so a file-based signing key source supports online rotation too.
func (i *Issuer) ReloadFile(path, activeKid string) (*Keyring, error) {
	disk, err := LoadKeyringFile(path)
	if err != nil {
		return nil, err
	}
	return i.mergeReload(disk, activeKid)
}

// mergeReload swaps in the merged keyring and optionally activates one key.
func (i *Issuer) mergeReload(disk *Keyring, activeKid string) (*Keyring, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	merged := i.keys.Merge(disk)
	if activeKid != "" {
		if err := merged.SetActive(activeKid); err != nil {
			return nil, err
		}
	}
	i.keys = merged
	return merged, nil
}

func (i *Issuer) sign(claims any) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("oidc: marshal claims: %w", err)
	}
	key := i.Keyring().Active()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: key.Alg, Key: key.Private},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", key.Kid))
	if err != nil {
		return "", fmt.Errorf("oidc: new signer: %w", err)
	}
	object, err := signer.Sign(payload)
	if err != nil {
		return "", fmt.Errorf("oidc: sign: %w", err)
	}
	return object.CompactSerialize()
}

// SignAccess issues an access token.
func (i *Issuer) SignAccess(claims AccessClaims) (string, error) {
	claims.Issuer = i.issuer
	return i.sign(claims)
}

// SignID issues an identity token.
func (i *Issuer) SignID(claims IDClaims) (string, error) {
	claims.Issuer = i.issuer
	return i.sign(claims)
}

func (i *Issuer) payload(raw string) ([]byte, error) {
	object, err := jose.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256, jose.ES256})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTokenMalformed, err)
	}
	if len(object.Signatures) != 1 {
		return nil, ErrTokenMalformed
	}
	kid := object.Signatures[0].Header.KeyID
	key, ok := i.Keyring().Lookup(kid)
	if !ok {
		return nil, fmt.Errorf("%w: unknown kid %q", ErrTokenSignature, kid)
	}
	payload, err := object.Verify(key.Public.Key)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTokenSignature, err)
	}
	return payload, nil
}

// VerifyAccess validates an access token and returns its claims.
func (i *Issuer) VerifyAccess(raw string) (*AccessClaims, error) {
	payload, err := i.payload(raw)
	if err != nil {
		return nil, err
	}
	var claims AccessClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, ErrTokenMalformed
	}
	if claims.Issuer != i.issuer {
		return nil, ErrTokenIssuer
	}
	if !contains(claims.Audience, i.audience) {
		return nil, ErrTokenAudience
	}
	if i.now().After(time.Unix(claims.Expiry, 0).Add(i.leeway)) {
		return nil, ErrTokenExpired
	}
	return &claims, nil
}

// VerifyID validates an identity token.
func (i *Issuer) VerifyID(raw, audience string) (*IDClaims, error) {
	payload, err := i.payload(raw)
	if err != nil {
		return nil, err
	}
	var claims IDClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, ErrTokenMalformed
	}
	if claims.Issuer != i.issuer {
		return nil, ErrTokenIssuer
	}
	if audience != "" && claims.Audience != audience {
		return nil, ErrTokenAudience
	}
	if i.now().After(time.Unix(claims.Expiry, 0).Add(i.leeway)) {
		return nil, ErrTokenExpired
	}
	return &claims, nil
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func base64url(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

// ThumbprintKey is exported for tests that need a stable key identifier.
func ThumbprintKey(key crypto.PublicKey) (string, error) {
	webKey := jose.JSONWebKey{Key: key}
	sum, err := webKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64url(sum), nil
}

// SignClaims signs an arbitrary claim set, used for back-channel logout tokens.
func (i *Issuer) SignClaims(claims any) (string, error) { return i.sign(claims) }
