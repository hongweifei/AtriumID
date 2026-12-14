// Package samlidp implements the SAML 2.0 identity provider role for atrium:
// signing material, tenant-scoped relying party metadata, attribute mapping
// and the reusable parts of the SAML HTTP surface.
package samlidp

import (
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/crewjam/saml"
)

// NameID format keys accepted from the console and stored in the database.
const (
	NameIDPersistent = "persistent"
	NameIDEmail      = "email"
	NameIDUsername   = "username"
)

// attributeKeys are the logical fields a mapping may address. name_id is
// available but not sent by default: it is already the assertion Subject.
var attributeKeys = []string{"name_id", "user_id", "username", "email", "display_name", "roles", "org_units"}

// defaultAttributeMapping is used when a relying party has no mapping.
var defaultAttributeMapping = map[string]string{
	"user_id":      "uid",
	"username":     "username",
	"email":        "email",
	"display_name": "displayName",
	"roles":        "roles",
	"org_units":    "orgUnits",
}

// SigningMaterial is the IdP key pair. It is used both for the TLS endpoint and
// for signing SAML metadata, assertions and logout responses.
type SigningMaterial struct {
	Certificate *x509.Certificate
	Key         crypto.Signer
}

// LoadSigningMaterial reads a PEM certificate and private key. When either path
// is empty it falls back to the process TLS material.
func LoadSigningMaterial(certFile, keyFile string) (*SigningMaterial, error) {
	if strings.TrimSpace(certFile) == "" || strings.TrimSpace(keyFile) == "" {
		return nil, errors.New("samlidp: certificate and key files are required")
	}
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return nil, fmt.Errorf("samlidp: read certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("samlidp: read key: %w", err)
	}
	return ParseSigningMaterial(certPEM, keyPEM)
}

// ParseSigningMaterial parses a PEM certificate and private key, verifying that
// they form a pair.
func ParseSigningMaterial(certPEM, keyPEM []byte) (*SigningMaterial, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("samlidp: load key pair: %w", err)
	}
	certificate, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("samlidp: parse certificate: %w", err)
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, errors.New("samlidp: private key cannot sign")
	}
	return &SigningMaterial{Certificate: certificate, Key: signer}, nil
}

// URLs are the tenant-scoped SAML endpoints.
type URLs struct {
	Metadata url.URL
	SSO      url.URL
	SLO      url.URL
}

// URLsFor derives the tenant endpoints from the public issuer base URL.
func URLsFor(base *url.URL, tenantSlug string) (URLs, error) {
	if base == nil {
		return URLs{}, errors.New("samlidp: issuer URL is not configured")
	}
	if strings.TrimSpace(tenantSlug) == "" {
		return URLs{}, errors.New("samlidp: tenant slug is empty")
	}
	root := strings.TrimSuffix(base.String(), "/") + "/saml/" + url.PathEscape(tenantSlug)
	parse := func(path string) (url.URL, error) {
		parsed, err := url.Parse(root + path)
		if err != nil {
			return url.URL{}, fmt.Errorf("samlidp: build %s URL: %w", path, err)
		}
		return *parsed, nil
	}
	metadata, err := parse("/metadata")
	if err != nil {
		return URLs{}, err
	}
	sso, err := parse("/sso")
	if err != nil {
		return URLs{}, err
	}
	slo, err := parse("/slo")
	if err != nil {
		return URLs{}, err
	}
	return URLs{Metadata: metadata, SSO: sso, SLO: slo}, nil
}

// ParseNameIDFormat maps the stored key to the SAML format URI.
func ParseNameIDFormat(value string) (saml.NameIDFormat, error) {
	switch strings.TrimSpace(value) {
	case NameIDPersistent:
		return saml.PersistentNameIDFormat, nil
	case NameIDEmail:
		return saml.EmailAddressNameIDFormat, nil
	case NameIDUsername:
		return saml.UnspecifiedNameIDFormat, nil
	default:
		return "", fmt.Errorf("samlidp: unsupported NameID format %q", value)
	}
}

// NameID returns the subject identifier and its format for one account.
func NameID(accountID, username, email, formatKey string) (string, saml.NameIDFormat, error) {
	format, err := ParseNameIDFormat(formatKey)
	if err != nil {
		return "", "", err
	}
	switch formatKey {
	case NameIDPersistent:
		return accountID, format, nil
	case NameIDEmail:
		if strings.TrimSpace(email) == "" {
			return "", "", errors.New("samlidp: account has no email address")
		}
		return email, format, nil
	default:
		return username, format, nil
	}
}

// AttributeValues carries the directory facts an assertion may expose.
type AttributeValues struct {
	UserID      string
	Username    string
	Email       string
	DisplayName string
	Roles       []string
	OrgUnits    []string
}

// NormalizeAttributeMapping validates a console submission and fills defaults.
// An empty mapping means every default attribute. A mapping maps a logical key
// to the outbound SAML attribute name; an empty value disables the attribute.
func NormalizeAttributeMapping(mapping map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(defaultAttributeMapping))
	for key, value := range defaultAttributeMapping {
		out[key] = value
	}
	for key, value := range mapping {
		key = strings.TrimSpace(key)
		if !contains(attributeKeys, key) {
			return nil, fmt.Errorf("samlidp: unknown attribute mapping key %q", key)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			out[key] = ""
			continue
		}
		if len(value) > 1024 {
			return nil, fmt.Errorf("samlidp: attribute name for %q is too long", key)
		}
		for _, r := range value {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("samlidp: attribute name for %q contains a control character", key)
			}
		}
		out[key] = value
	}
	return out, nil
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// BuildAttributes renders the configured attributes. NameID is only added as a
// regular attribute when a mapping asks for it; it always remains the Subject.
func BuildAttributes(mapping map[string]string, nameID string, values AttributeValues) []saml.Attribute {
	var attributes []saml.Attribute
	add := func(key string, values []string) {
		name, ok := mapping[key]
		if !ok || name == "" || len(values) == 0 {
			return
		}
		attributeValues := make([]saml.AttributeValue, 0, len(values))
		for _, value := range values {
			attributeValues = append(attributeValues, saml.AttributeValue{Type: "xs:string", Value: value})
		}
		attributes = append(attributes, saml.Attribute{
			Name:       name,
			NameFormat: "urn:oasis:names:tc:SAML:2.0:attrname-format:basic",
			Values:     attributeValues,
		})
	}
	single := func(value string) []string {
		if value == "" {
			return nil
		}
		return []string{value}
	}
	add("name_id", single(nameID))
	add("user_id", single(values.UserID))
	add("username", single(values.Username))
	add("email", single(values.Email))
	add("display_name", single(values.DisplayName))
	add("roles", values.Roles)
	add("org_units", values.OrgUnits)
	return attributes
}

// MappingAssertionMaker keeps the protocol fields (audience, recipient,
// InResponseTo, NotOnOrAfter, AuthnStatement) of the library's default
// assertion and replaces the attribute statement with the mapped directory
// attributes of the relying party.
type MappingAssertionMaker struct {
	Mapping map[string]string
	Values  func(*saml.IdpAuthnRequest, *saml.Session) (AttributeValues, error)
}

// MakeAssertion implements saml.AssertionMaker.
func (m MappingAssertionMaker) MakeAssertion(req *saml.IdpAuthnRequest, session *saml.Session) error {
	if err := (saml.DefaultAssertionMaker{}).MakeAssertion(req, session); err != nil {
		return err
	}
	if req.Assertion == nil {
		return errors.New("samlidp: assertion was not built")
	}
	values, err := m.Values(req, session)
	if err != nil {
		return err
	}
	mapping := m.Mapping
	if mapping == nil {
		mapping = defaultAttributeMapping
	}
	req.Assertion.AttributeStatements = []saml.AttributeStatement{{
		Attributes: BuildAttributes(mapping, session.NameID, values),
	}}
	return nil
}

// MemoryReplayCache records consumed SAML message IDs until they expire. It is
// safe for concurrent use and bounded by the validity window of the messages it
// accepts.
type MemoryReplayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
	lastGC  time.Time
}

// NewMemoryReplayCache returns an empty cache.
func NewMemoryReplayCache() *MemoryReplayCache {
	return &MemoryReplayCache{entries: map[string]time.Time{}}
}

// Consume implements saml.AssertionReplayCache.
func (c *MemoryReplayCache) Consume(key string, expiresAt time.Time) error {
	if c == nil {
		return nil
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastGC.IsZero() || now.Sub(c.lastGC) > time.Minute {
		for entry, expiry := range c.entries {
			if now.After(expiry) {
				delete(c.entries, entry)
			}
		}
		c.lastGC = now
	}
	if expiry, ok := c.entries[key]; ok && now.Before(expiry) {
		return saml.ErrAssertionReplayed
	}
	c.entries[key] = expiresAt
	return nil
}
