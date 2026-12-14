package samlidp

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/crewjam/saml"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// RFC 3986 absolute URI with a scheme and no whitespace. SAML entity IDs are
// usually URLs or URNs.
func validateEntityID(entityID string) error {
	if entityID == "" {
		return errors.New("samlidp: entity ID is required")
	}
	if len(entityID) > 1024 {
		return errors.New("samlidp: entity ID is too long")
	}
	parsed, err := url.Parse(entityID)
	if err != nil || parsed.Scheme == "" {
		return errors.New("samlidp: entity ID must be an absolute URI")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "urn":
	default:
		return errors.New("samlidp: entity ID must use http, https or urn")
	}
	return nil
}

// validateEndpoint checks an ACS or SLO URL. It must be an absolute http(s) URL
// without credentials, query or fragment; plaintext is only allowed in
// development, when allowHTTP is set.
func validateEndpoint(label, raw string, allowHTTP bool) error {
	if raw == "" {
		return fmt.Errorf("samlidp: %s is required", label)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("samlidp: %s: %w", label, err)
	}
	if parsed.Host == "" {
		return fmt.Errorf("samlidp: %s must be an absolute URL", label)
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return fmt.Errorf("samlidp: %s must use https", label)
		}
	default:
		return fmt.Errorf("samlidp: %s must use http or https", label)
	}
	if parsed.User != nil {
		return fmt.Errorf("samlidp: %s must not carry credentials", label)
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("samlidp: %s must not carry a fragment", label)
	}
	if parsed.RawQuery != "" {
		return fmt.Errorf("samlidp: %s must not carry a query", label)
	}
	return nil
}

// ParseSPCertificate parses the optional SP signing certificate. An empty value
// means AuthnRequests need not be signed; an invalid one is a configuration
// error rather than an unsigned fallback.
func ParseSPCertificate(pemText string) (*x509.Certificate, error) {
	pemText = strings.TrimSpace(pemText)
	if pemText == "" {
		return nil, nil
	}
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("samlidp: service provider certificate is not PEM")
	}
	if block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("samlidp: service provider PEM block is %q, not a certificate", block.Type)
	}
	certificate, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("samlidp: parse service provider certificate: %w", err)
	}
	return certificate, nil
}

// ValidateServiceProvider rejects configuration that could redirect an
// assertion, disable signature verification unnoticed or break XML generation.
func ValidateServiceProvider(sp *store.SAMLServiceProvider, allowHTTP bool) error {
	if sp == nil {
		return errors.New("samlidp: service provider is required")
	}
	if err := validateEntityID(strings.TrimSpace(sp.EntityID)); err != nil {
		return err
	}
	if len(sp.DisplayName) > 200 {
		return errors.New("samlidp: display name is too long")
	}
	if err := validateEndpoint("ACS URL", sp.ACSURL, allowHTTP); err != nil {
		return err
	}
	if sp.SLOURL != "" {
		if err := validateEndpoint("SLO URL", sp.SLOURL, allowHTTP); err != nil {
			return err
		}
	}
	if _, err := ParseNameIDFormat(sp.NameIDFormat); err != nil {
		return err
	}
	if _, err := ParseSPCertificate(sp.SPCertificatePEM); err != nil {
		return err
	}
	if _, err := NormalizeAttributeMapping(sp.AttributeMapping); err != nil {
		return err
	}
	return nil
}

// ServiceProviderMetadata turns a stored row into the metadata the IdP uses to
// place the assertion and to verify AuthnRequests. Only the configured ACS URL
// is published, so a request can never redirect the response elsewhere.
func ServiceProviderMetadata(sp *store.SAMLServiceProvider) (*saml.EntityDescriptor, error) {
	certificate, err := ParseSPCertificate(sp.SPCertificatePEM)
	if err != nil {
		return nil, err
	}
	acsURL, err := url.Parse(sp.ACSURL)
	if err != nil || acsURL.Scheme == "" || acsURL.Host == "" {
		return nil, fmt.Errorf("samlidp: invalid ACS URL %q", sp.ACSURL)
	}
	signing := certificate != nil
	authnSigned := &signing
	defaultEndpoint := true
	descriptor := saml.SPSSODescriptor{
		SSODescriptor: saml.SSODescriptor{
			RoleDescriptor: saml.RoleDescriptor{
				ProtocolSupportEnumeration: "urn:oasis:names:tc:SAML:2.0:protocol",
			},
		},
		AuthnRequestsSigned: authnSigned,
		AssertionConsumerServices: []saml.IndexedEndpoint{{
			Binding:   saml.HTTPPostBinding,
			Location:  sp.ACSURL,
			Index:     0,
			IsDefault: &defaultEndpoint,
		}},
	}
	if sp.SLOURL != "" {
		descriptor.SSODescriptor.SingleLogoutServices = []saml.Endpoint{
			{Binding: saml.HTTPRedirectBinding, Location: sp.SLOURL},
			{Binding: saml.HTTPPostBinding, Location: sp.SLOURL},
		}
	}
	if certificate != nil {
		descriptor.SSODescriptor.RoleDescriptor.KeyDescriptors = []saml.KeyDescriptor{{
			Use: "signing",
			KeyInfo: saml.KeyInfo{X509Data: saml.X509Data{X509Certificates: []saml.X509Certificate{{
				Data: base64.StdEncoding.EncodeToString(certificate.Raw),
			}}}},
		}}
	}
	return &saml.EntityDescriptor{
		EntityID:         sp.EntityID,
		SPSSODescriptors: []saml.SPSSODescriptor{descriptor},
	}, nil
}
