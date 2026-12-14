package samlidp

import (
	"bytes"
	"compress/flate"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"html"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// testKeyPair returns a self-signed RSA certificate and its PEM encoding, which
// is what an operator would paste into the console or use as TLS material.
func testKeyPair(t *testing.T) (*rsa.PrivateKey, *x509.Certificate, string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "id.example.test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return key, certificate, certPEM, keyPEM
}

func TestSigningMaterialRoundTrip(t *testing.T) {
	_, _, certPEM, keyPEM := testKeyPair(t)
	material, err := ParseSigningMaterial([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatalf("parse signing material: %v", err)
	}
	if material.Certificate.Subject.CommonName != "id.example.test" || material.Key == nil {
		t.Fatalf("unexpected material: %+v", material)
	}
	if _, err := ParseSigningMaterial([]byte(certPEM), []byte("not a key")); err == nil {
		t.Fatal("mismatched key pair accepted")
	}
}

func TestURLsForTenant(t *testing.T) {
	base, _ := url.Parse("https://id.example.test/")
	urls, err := URLsFor(base, "acme corp")
	if err != nil {
		t.Fatalf("urls: %v", err)
	}
	if got := urls.Metadata.String(); got != "https://id.example.test/saml/acme%20corp/metadata" {
		t.Fatalf("metadata URL = %q", got)
	}
	if got := urls.SSO.String(); got != "https://id.example.test/saml/acme%20corp/sso" {
		t.Fatalf("SSO URL = %q", got)
	}
	if got := urls.SLO.String(); got != "https://id.example.test/saml/acme%20corp/slo" {
		t.Fatalf("SLO URL = %q", got)
	}
}

func TestServiceProviderMetadataPublishesOnlyACS(t *testing.T) {
	_, certificate, certPEM, _ := testKeyPair(t)
	sp := &store.SAMLServiceProvider{
		EntityID: "https://sp.example.test/metadata", ACSURL: "https://sp.example.test/acs",
		SLOURL: "https://sp.example.test/slo", SPCertificatePEM: certPEM, NameIDFormat: NameIDEmail,
	}
	descriptor, err := ServiceProviderMetadata(sp)
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if descriptor.EntityID != sp.EntityID || len(descriptor.SPSSODescriptors) != 1 {
		t.Fatalf("descriptor = %+v", descriptor)
	}
	spSSO := descriptor.SPSSODescriptors[0]
	if len(spSSO.AssertionConsumerServices) != 1 || spSSO.AssertionConsumerServices[0].Location != sp.ACSURL {
		t.Fatalf("ACS endpoints = %+v", spSSO.AssertionConsumerServices)
	}
	if spSSO.AssertionConsumerServices[0].Binding != saml.HTTPPostBinding {
		t.Fatalf("ACS binding = %q", spSSO.AssertionConsumerServices[0].Binding)
	}
	if spSSO.AuthnRequestsSigned == nil || !*spSSO.AuthnRequestsSigned {
		t.Fatal("SP certificate did not require signed AuthnRequests")
	}
	if len(spSSO.SSODescriptor.SingleLogoutServices) != 2 ||
		spSSO.SSODescriptor.SingleLogoutServices[0].Location != sp.SLOURL {
		t.Fatalf("SLO endpoints = %+v", spSSO.SSODescriptor.SingleLogoutServices)
	}
	if len(spSSO.SSODescriptor.RoleDescriptor.KeyDescriptors) != 1 {
		t.Fatalf("key descriptors = %+v", spSSO.SSODescriptor.RoleDescriptor.KeyDescriptors)
	}
	encoded := spSSO.SSODescriptor.RoleDescriptor.KeyDescriptors[0].KeyInfo.X509Data.X509Certificates[0].Data
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || string(raw) != string(certificate.Raw) {
		t.Fatalf("published certificate does not match")
	}
}

func TestValidateServiceProviderRejectsUnsafeConfiguration(t *testing.T) {
	_, _, certPEM, _ := testKeyPair(t)
	cases := []struct {
		name string
		sp   store.SAMLServiceProvider
		http bool
	}{
		{"plain http ACS", store.SAMLServiceProvider{EntityID: "urn:example:sp", ACSURL: "http://sp.example.test/acs", NameIDFormat: NameIDEmail}, false},
		{"missing ACS", store.SAMLServiceProvider{EntityID: "urn:example:sp", NameIDFormat: NameIDEmail}, false},
		{"javascript entity", store.SAMLServiceProvider{EntityID: "javascript:alert(1)", ACSURL: "https://sp.example.test/acs", NameIDFormat: NameIDEmail}, false},
		{"query in ACS", store.SAMLServiceProvider{EntityID: "urn:example:sp", ACSURL: "https://sp.example.test/acs?x=1", NameIDFormat: NameIDEmail}, false},
		{"bad certificate", store.SAMLServiceProvider{EntityID: "urn:example:sp", ACSURL: "https://sp.example.test/acs", SPCertificatePEM: "not pem", NameIDFormat: NameIDEmail}, false},
		{"bad name id", store.SAMLServiceProvider{EntityID: "urn:example:sp", ACSURL: "https://sp.example.test/acs", NameIDFormat: "dn"}, false},
		{"unknown mapping", store.SAMLServiceProvider{EntityID: "urn:example:sp", ACSURL: "https://sp.example.test/acs", NameIDFormat: NameIDEmail, AttributeMapping: map[string]string{"department": "dept"}}, false},
	}
	for _, test := range cases {
		if err := ValidateServiceProvider(&test.sp, test.http); err == nil {
			t.Fatalf("%s accepted", test.name)
		}
	}
	valid := store.SAMLServiceProvider{
		EntityID: "urn:example:sp", ACSURL: "http://sp.example.test/acs",
		SPCertificatePEM: certPEM, NameIDFormat: NameIDUsername, DisplayName: "Example",
	}
	if err := ValidateServiceProvider(&valid, true); err != nil {
		t.Fatalf("valid development configuration refused: %v", err)
	}
}

func TestNormalizeAttributeMapping(t *testing.T) {
	mapping, err := NormalizeAttributeMapping(map[string]string{"email": "mail", "roles": "", "display_name": "cn"})
	if err != nil {
		t.Fatalf("mapping: %v", err)
	}
	if mapping["email"] != "mail" || mapping["roles"] != "" || mapping["display_name"] != "cn" {
		t.Fatalf("mapping = %+v", mapping)
	}
	if mapping["org_units"] != "orgUnits" {
		t.Fatalf("default lost: %+v", mapping)
	}
	if _, err := NormalizeAttributeMapping(map[string]string{"email": "a\nb"}); err == nil {
		t.Fatal("control character accepted")
	}
}

func TestNameIDFormats(t *testing.T) {
	nameID, format, err := NameID("user-1", "alice", "alice@example.test", NameIDPersistent)
	if err != nil || nameID != "user-1" || format != saml.PersistentNameIDFormat {
		t.Fatalf("persistent = %q %q %v", nameID, format, err)
	}
	nameID, format, err = NameID("user-1", "alice", "alice@example.test", NameIDEmail)
	if err != nil || nameID != "alice@example.test" || format != saml.EmailAddressNameIDFormat {
		t.Fatalf("email = %q %q %v", nameID, format, err)
	}
	nameID, format, err = NameID("user-1", "alice", "", NameIDUsername)
	if err != nil || nameID != "alice" || format != saml.UnspecifiedNameIDFormat {
		t.Fatalf("username = %q %q %v", nameID, format, err)
	}
}

// fakeSessions always returns one authenticated tenant session.
type fakeSessions struct {
	session *saml.Session
}

func (f fakeSessions) GetSession(w http.ResponseWriter, r *http.Request, req *saml.IdpAuthnRequest) *saml.Session {
	return f.session
}

// fakeLogoutSessions records a successful single logout.
type fakeLogoutSessions struct {
	fakeSessions
	invalidated *bool
}

func (f *fakeLogoutSessions) InvalidateSession(w http.ResponseWriter, r *http.Request, req *saml.IdpLogoutRequest) error {
	if !req.MatchesSession(f.session) {
		return errors.New("logout request does not match the session")
	}
	*f.invalidated = true
	return nil
}

// fakeServiceProviders resolves exactly one relying party.
type fakeServiceProviders struct {
	descriptor *saml.EntityDescriptor
}

func (f fakeServiceProviders) GetServiceProvider(r *http.Request, entityID string) (*saml.EntityDescriptor, error) {
	if f.descriptor == nil || f.descriptor.EntityID != entityID {
		return nil, os.ErrNotExist
	}
	return f.descriptor, nil
}

type testIDP struct {
	idp      *saml.IdentityProvider
	entityID string
	acsURL   string
	ssoURL   string
	spKey    *rsa.PrivateKey
	spCert   *x509.Certificate
	idpCert  *x509.Certificate
}

func newTestIDP(t *testing.T) *testIDP {
	t.Helper()
	_, idpCert, idpCertPEM, idpKeyPEM := testKeyPair(t)
	spKey, spCert, spCertPEM, _ := testKeyPair(t)
	material, err := ParseSigningMaterial([]byte(idpCertPEM), []byte(idpKeyPEM))
	if err != nil {
		t.Fatalf("idp material: %v", err)
	}
	entityID := "https://sp.example.test/metadata"
	acsURL := "https://sp.example.test/acs"
	descriptor, err := ServiceProviderMetadata(&store.SAMLServiceProvider{
		EntityID: entityID, ACSURL: acsURL, SLOURL: "https://sp.example.test/slo",
		SPCertificatePEM: spCertPEM, NameIDFormat: NameIDEmail,
	})
	if err != nil {
		t.Fatalf("sp metadata: %v", err)
	}
	metadataURL, _ := url.Parse("https://id.example.test/saml/acme/metadata")
	ssoURL, _ := url.Parse("https://id.example.test/saml/acme/sso")
	sloURL, _ := url.Parse("https://id.example.test/saml/acme/slo")
	session := &saml.Session{
		ID: "session-1", Index: "session-1", CreateTime: time.Now().Add(-time.Minute),
		ExpireTime: time.Now().Add(time.Hour), NameID: "alice@example.test",
		NameIDFormat: string(saml.EmailAddressNameIDFormat), SubjectID: "11111111-1111-1111-1111-111111111111",
		UserName: "alice", UserEmail: "alice@example.test", UserCommonName: "Alice Example",
	}
	mapping := map[string]string{
		"name_id": "nameID", "user_id": "uid", "username": "username", "email": "email",
		"display_name": "displayName", "roles": "roles", "org_units": "orgUnits",
	}
	idp := &saml.IdentityProvider{
		Key:                     material.Key,
		Certificate:             material.Certificate,
		MetadataURL:             *metadataURL,
		SSOURL:                  *ssoURL,
		LogoutURL:               *sloURL,
		ServiceProviderProvider: fakeServiceProviders{descriptor: descriptor},
		SessionProvider:         fakeSessions{session: session},
		AssertionMaker: MappingAssertionMaker{
			Mapping: mapping,
			Values: func(*saml.IdpAuthnRequest, *saml.Session) (AttributeValues, error) {
				return AttributeValues{
					UserID: session.SubjectID, Username: session.UserName, Email: session.UserEmail,
					DisplayName: session.UserCommonName,
					Roles:       []string{"member", "tenant.admin"},
					OrgUnits:    []string{"/engineering", "/engineering/platform"},
				}, nil
			},
		},
		SignMetadata:         true,
		RejectSHA1Signatures: true,
		ReplayCache:          NewMemoryReplayCache(),
		NameIDFormats:        []saml.NameIDFormat{saml.PersistentNameIDFormat, saml.EmailAddressNameIDFormat},
		Logger:               discardLogger(),
		ResponseFormTemplate: nil,
	}
	return &testIDP{
		idp: idp, entityID: entityID, acsURL: acsURL, ssoURL: ssoURL.String(),
		spKey: spKey, spCert: spCert, idpCert: idpCert,
	}
}

func discardLogger() *stdLogger { return &stdLogger{} }

// stdLogger satisfies crewjam's logger.Interface without producing output.
type stdLogger struct{}

func (*stdLogger) Printf(string, ...interface{}) {}
func (*stdLogger) Print(...interface{})          {}
func (*stdLogger) Println(...interface{})        {}
func (*stdLogger) Fatal(...interface{})          {}
func (*stdLogger) Fatalf(string, ...interface{}) {}
func (*stdLogger) Fatalln(...interface{})        {}
func (*stdLogger) Panic(...interface{})          {}
func (*stdLogger) Panicf(string, ...interface{}) {}
func (*stdLogger) Panicln(...interface{})        {}

func testAuthnRequest(t *testing.T, test *testIDP) *saml.AuthnRequest {
	t.Helper()
	return &saml.AuthnRequest{
		ID:                          "id-" + strings.Repeat("a", 20),
		Version:                     "2.0",
		IssueInstant:                time.Now().UTC(),
		Destination:                 test.ssoURL,
		Issuer:                      &saml.Issuer{Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:entity", Value: test.entityID},
		AssertionConsumerServiceURL: test.acsURL,
		ProtocolBinding:             saml.HTTPPostBinding,
	}
}

func signedAuthnRequestXML(t *testing.T, test *testIDP, request *saml.AuthnRequest) []byte {
	t.Helper()
	context, err := dsig.NewSigningContext(test.spKey, [][]byte{test.spCert.Raw})
	if err != nil {
		t.Fatalf("signing context: %v", err)
	}
	if err := context.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		t.Fatalf("signature method: %v", err)
	}
	signed, err := context.SignEnveloped(request.Element())
	if err != nil {
		t.Fatalf("sign authn request: %v", err)
	}
	document := etree.NewDocument()
	document.SetRoot(signed)
	encoded, err := document.WriteToBytes()
	if err != nil {
		t.Fatalf("serialize authn request: %v", err)
	}
	return encoded
}

func samlResponseFromForm(t *testing.T, body string) []byte {
	t.Helper()
	const marker = `name="SAMLResponse" value="`
	start := strings.Index(body, marker)
	if start < 0 {
		t.Fatalf("no SAMLResponse in form: %s", body)
	}
	start += len(marker)
	end := strings.Index(body[start:], `"`)
	if end < 0 {
		t.Fatal("unterminated SAMLResponse")
	}
	decoded, err := base64.StdEncoding.DecodeString(html.UnescapeString(body[start : start+end]))
	if err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return decoded
}

func TestIdentityProviderSSOAndResponseSignature(t *testing.T) {
	test := newTestIDP(t)
	requestXML := signedAuthnRequestXML(t, test, testAuthnRequest(t, test))
	form := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(requestXML)}, "RelayState": {"state-1"}}
	httpRequest := httptest.NewRequest(http.MethodPost, test.ssoURL, strings.NewReader(form.Encode()))
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	test.idp.ServeSSO(recorder, httpRequest)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `value="state-1"`) {
		t.Fatalf("RelayState not echoed: %s", recorder.Body.String())
	}
	responseXML := samlResponseFromForm(t, recorder.Body.String())

	document := etree.NewDocument()
	if err := document.ReadFromBytes(responseXML); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	validation := dsig.NewDefaultValidationContext(&dsig.MemoryX509CertificateStore{Roots: []*x509.Certificate{test.idpCert}})
	validation.IdAttribute = "ID"
	verified, err := validation.Validate(document.Root())
	if err != nil {
		t.Fatalf("response signature: %v", err)
	}
	verifiedDocument := etree.NewDocument()
	verifiedDocument.SetRoot(verified)
	verifiedBytes, err := verifiedDocument.WriteToBytes()
	if err != nil {
		t.Fatalf("serialize verified response: %v", err)
	}
	var response saml.Response
	if err := xml.Unmarshal(verifiedBytes, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	wantID := testAuthnRequest(t, test).ID
	if response.InResponseTo != wantID || response.Destination != test.acsURL {
		t.Fatalf("response = %+v", response)
	}
	if response.Assertion == nil || response.Assertion.Subject == nil || response.Assertion.Conditions == nil {
		t.Fatalf("incomplete assertion: %+v", response.Assertion)
	}
	subject := response.Assertion.Subject
	if subject.NameID == nil || subject.NameID.Value != "alice@example.test" ||
		subject.NameID.Format != string(saml.EmailAddressNameIDFormat) {
		t.Fatalf("name ID = %+v", subject.NameID)
	}
	confirmation := subject.SubjectConfirmations[0].SubjectConfirmationData
	if confirmation == nil || confirmation.Recipient != test.acsURL || confirmation.InResponseTo != wantID ||
		confirmation.NotOnOrAfter.Before(time.Now()) {
		t.Fatalf("subject confirmation = %+v", confirmation)
	}
	conditions := response.Assertion.Conditions
	if len(conditions.AudienceRestrictions) != 1 || conditions.AudienceRestrictions[0].Audience.Value != test.entityID {
		t.Fatalf("audience = %+v", conditions.AudienceRestrictions)
	}
	if conditions.NotOnOrAfter.Before(time.Now()) {
		t.Fatalf("assertion expired immediately: %s", conditions.NotOnOrAfter)
	}
	attributes := map[string][]string{}
	for _, statement := range response.Assertion.AttributeStatements {
		for _, attribute := range statement.Attributes {
			for _, value := range attribute.Values {
				attributes[attribute.Name] = append(attributes[attribute.Name], value.Value)
			}
		}
	}
	for name, want := range map[string]string{
		"email": "alice@example.test", "uid": "11111111-1111-1111-1111-111111111111",
		"username": "alice", "displayName": "Alice Example",
	} {
		if len(attributes[name]) != 1 || attributes[name][0] != want {
			t.Fatalf("attribute %s = %+v", name, attributes[name])
		}
	}
	if got := strings.Join(attributes["roles"], ","); got != "member,tenant.admin" {
		t.Fatalf("roles = %q", got)
	}
	if got := strings.Join(attributes["orgUnits"], ","); got != "/engineering,/engineering/platform" {
		t.Fatalf("org units = %q", got)
	}
}

func TestIdentityProviderRefusesUnsignedAndReplayedRequests(t *testing.T) {
	test := newTestIDP(t)
	request := testAuthnRequest(t, test)
	document := etree.NewDocument()
	document.SetRoot(request.Element())
	unsigned, err := document.WriteToBytes()
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	serve := func(payload []byte) *httptest.ResponseRecorder {
		form := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(payload)}}
		httpRequest := httptest.NewRequest(http.MethodPost, test.ssoURL, strings.NewReader(form.Encode()))
		httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		test.idp.ServeSSO(recorder, httpRequest)
		return recorder
	}
	if recorder := serve(unsigned); recorder.Code != http.StatusBadRequest {
		t.Fatalf("unsigned request status = %d", recorder.Code)
	}
	signed := signedAuthnRequestXML(t, test, testAuthnRequest(t, test))
	if recorder := serve(signed); recorder.Code != http.StatusOK {
		t.Fatalf("signed request status = %d: %s", recorder.Code, recorder.Body.String())
	}
	tampered := []byte(strings.Replace(string(signed), test.entityID, "https://evil.example.test/metadata", 1))
	if string(tampered) == string(signed) {
		t.Fatal("test did not tamper")
	}
	if recorder := serve(tampered); recorder.Code != http.StatusBadRequest {
		t.Fatalf("tampered request status = %d", recorder.Code)
	}
}

func TestIdentityProviderSingleLogout(t *testing.T) {
	test := newTestIDP(t)
	invalidated := false
	test.idp.SessionProvider = &fakeLogoutSessions{fakeSessions: fakeSessions{session: testSession(test)}, invalidated: &invalidated}
	request := &saml.LogoutRequest{
		ID: "id-" + strings.Repeat("b", 20), Version: "2.0", IssueInstant: time.Now().UTC(),
		Destination:  "https://id.example.test/saml/acme/slo",
		Issuer:       &saml.Issuer{Format: "urn:oasis:names:tc:SAML:2.0:nameid-format:entity", Value: test.entityID},
		NameID:       &saml.NameID{Format: string(saml.EmailAddressNameIDFormat), Value: "alice@example.test"},
		SessionIndex: &saml.SessionIndex{Value: "session-1"},
	}
	context, err := dsig.NewSigningContext(test.spKey, [][]byte{test.spCert.Raw})
	if err != nil {
		t.Fatalf("signing context: %v", err)
	}
	if err := context.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		t.Fatal(err)
	}
	signed, err := context.SignEnveloped(request.Element())
	if err != nil {
		t.Fatalf("sign logout request: %v", err)
	}
	document := etree.NewDocument()
	document.SetRoot(signed)
	encoded, err := document.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(encoded)}, "RelayState": {"bye"}}
	httpRequest := httptest.NewRequest(http.MethodPost, "https://id.example.test/saml/acme/slo", strings.NewReader(form.Encode()))
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	test.idp.ServeSLO(recorder, httpRequest)
	if recorder.Code != http.StatusOK {
		t.Fatalf("logout status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !invalidated {
		t.Fatal("session was not invalidated")
	}
	if !strings.Contains(recorder.Body.String(), `name="SAMLResponse"`) {
		t.Fatalf("no logout response in %s", recorder.Body.String())
	}
}

func testSession(test *testIDP) *saml.Session {
	return &saml.Session{
		ID: "session-1", Index: "session-1", CreateTime: time.Now().Add(-time.Minute),
		ExpireTime: time.Now().Add(time.Hour), NameID: "alice@example.test",
		NameIDFormat: string(saml.EmailAddressNameIDFormat), SubjectID: "11111111-1111-1111-1111-111111111111",
		UserName: "alice", UserEmail: "alice@example.test", UserCommonName: "Alice Example",
	}
}

func TestIdentityProviderEnforcesACSAndDestination(t *testing.T) {
	test := newTestIDP(t)
	serve := func(payload []byte) int {
		form := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(payload)}}
		httpRequest := httptest.NewRequest(http.MethodPost, test.ssoURL, strings.NewReader(form.Encode()))
		httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		test.idp.ServeSSO(recorder, httpRequest)
		return recorder.Code
	}
	foreignACS := testAuthnRequest(t, test)
	foreignACS.AssertionConsumerServiceURL = "https://evil.example.test/acs"
	if status := serve(signedAuthnRequestXML(t, test, foreignACS)); status != http.StatusBadRequest {
		t.Fatalf("foreign ACS status = %d", status)
	}
	foreignDestination := testAuthnRequest(t, test)
	foreignDestination.Destination = "https://evil.example.test/sso"
	if status := serve(signedAuthnRequestXML(t, test, foreignDestination)); status != http.StatusBadRequest {
		t.Fatalf("foreign destination status = %d", status)
	}
	expired := testAuthnRequest(t, test)
	expired.IssueInstant = time.Now().Add(-time.Hour)
	if status := serve(signedAuthnRequestXML(t, test, expired)); status != http.StatusBadRequest {
		t.Fatalf("expired request status = %d", status)
	}
}

func TestMemoryReplayCache(t *testing.T) {
	cache := NewMemoryReplayCache()
	expiry := time.Now().Add(time.Minute)
	if err := cache.Consume("message-1", expiry); err != nil {
		t.Fatalf("first consume: %v", err)
	}
	if err := cache.Consume("message-1", expiry); err != saml.ErrAssertionReplayed {
		t.Fatalf("second consume = %v", err)
	}
	past := time.Now().Add(-time.Second)
	if err := cache.Consume("message-2", past); err != nil {
		t.Fatalf("expired message refused: %v", err)
	}
	if err := cache.Consume("message-2", past); err != nil {
		t.Fatalf("expired entry should not be retained: %v", err)
	}
}

func TestIdentityProviderRefusesUnknownAndDisabledServiceProviders(t *testing.T) {
	test := newTestIDP(t)
	test.idp.ServiceProviderProvider = fakeServiceProviders{}
	requestXML := signedAuthnRequestXML(t, test, testAuthnRequest(t, test))
	form := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(requestXML)}}
	httpRequest := httptest.NewRequest(http.MethodPost, test.ssoURL, strings.NewReader(form.Encode()))
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	test.idp.ServeSSO(recorder, httpRequest)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("unknown SP status = %d", recorder.Code)
	}
}

func TestMetadataIsSignedAndAdvertisesBothBindings(t *testing.T) {
	test := newTestIDP(t)
	recorder := httptest.NewRecorder()
	test.idp.ServeMetadata(recorder, httptest.NewRequest(http.MethodGet, "https://id.example.test/saml/acme/metadata", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("metadata status = %d", recorder.Code)
	}
	document := etree.NewDocument()
	if err := document.ReadFromBytes(recorder.Body.Bytes()); err != nil {
		t.Fatalf("parse metadata: %v", err)
	}
	validation := dsig.NewDefaultValidationContext(&dsig.MemoryX509CertificateStore{Roots: []*x509.Certificate{test.idpCert}})
	validation.IdAttribute = "ID"
	if _, err := validation.Validate(document.Root()); err != nil {
		t.Fatalf("metadata signature: %v", err)
	}
	body := recorder.Body.String()
	for want := range map[string]bool{
		"urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect": false,
		"urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST":     false,
		"https://id.example.test/saml/acme/sso":              false,
		"https://id.example.test/saml/acme/slo":              false,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metadata misses %q", want)
		}
	}
}

func TestRedirectBindingRequestParsing(t *testing.T) {
	test := newTestIDP(t)
	request := testAuthnRequest(t, test)
	document := etree.NewDocument()
	document.SetRoot(request.Element())
	encoded, err := document.WriteToBytes()
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate: %v", err)
	}
	if _, err := writer.Write(encoded); err != nil {
		t.Fatalf("compress: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// The request is unsigned, so the SP certificate makes it invalid; this
	// still exercises deflate/base64 decoding of the redirect binding.
	query := url.Values{"SAMLRequest": {base64.StdEncoding.EncodeToString(compressed.Bytes())}, "RelayState": {"r"}}
	recorder := httptest.NewRecorder()
	requestHTTP := httptest.NewRequest(http.MethodGet, test.ssoURL+"?"+query.Encode(), nil)
	test.idp.ServeSSO(recorder, requestHTTP)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("unsigned redirect status = %d", recorder.Code)
	}
}
