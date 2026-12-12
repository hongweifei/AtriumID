package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
)

// ErrNoCredentials reports a WebAuthn ceremony without any registered authenticator.
var ErrNoCredentials = errors.New("auth: no WebAuthn credential is registered")

// WebAuthnConfig is the relying party identity.
type WebAuthnConfig struct {
	RPID          string
	RPDisplayName string
	RPOrigins     []string
}

// WebAuthnService drives registration and assertion ceremonies.
type WebAuthnService struct {
	wa *webauthn.WebAuthn
}

// NewWebAuthnService validates the relying party configuration.
func NewWebAuthnService(cfg WebAuthnConfig) (*WebAuthnService, error) {
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.RPID,
		RPDisplayName: cfg.RPDisplayName,
		RPOrigins:     cfg.RPOrigins,
	})
	if err != nil {
		return nil, fmt.Errorf("auth: webauthn config: %w", err)
	}
	return &WebAuthnService{wa: wa}, nil
}

// StoredCredential is the persisted form of an authenticator.
type StoredCredential struct {
	ID              uuid.UUID
	CredentialID    []byte
	PublicKey       []byte
	AttestationType string
	Transports      []string
	AAGUID          []byte
	SignCount       uint32
	CloneWarning    bool
	Attachment      string
	Name            string
	UserPresent     bool
	UserVerified    bool
	BackupEligible  bool
	BackupState     bool
}

func (c StoredCredential) kit() webauthn.Credential {
	transports := make([]protocol.AuthenticatorTransport, 0, len(c.Transports))
	for _, t := range c.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(t))
	}
	return webauthn.Credential{
		ID:              c.CredentialID,
		PublicKey:       c.PublicKey,
		AttestationType: c.AttestationType,
		Transport:       transports,
		Flags: webauthn.CredentialFlags{
			UserPresent:    c.UserPresent,
			UserVerified:   c.UserVerified,
			BackupEligible: c.BackupEligible,
			BackupState:    c.BackupState,
		},
		Authenticator: webauthn.Authenticator{
			AAGUID:       c.AAGUID,
			SignCount:    c.SignCount,
			CloneWarning: c.CloneWarning,
			Attachment:   protocol.AuthenticatorAttachment(c.Attachment),
		},
	}
}

// WebAuthnUser adapts an account to the library interface.
type WebAuthnUser struct {
	ID          uuid.UUID
	Username    string
	DisplayName string
	Credentials []StoredCredential
}

// WebAuthnID implements webauthn.User.
func (u WebAuthnUser) WebAuthnID() []byte {
	id := u.ID
	return id[:]
}

// WebAuthnName implements webauthn.User.
func (u WebAuthnUser) WebAuthnName() string { return u.Username }

// WebAuthnDisplayName implements webauthn.User.
func (u WebAuthnUser) WebAuthnDisplayName() string { return u.DisplayName }

// WebAuthnIcon implements webauthn.User.
func (u WebAuthnUser) WebAuthnIcon() string { return "" }

// WebAuthnCredentials implements webauthn.User.
func (u WebAuthnUser) WebAuthnCredentials() []webauthn.Credential {
	out := make([]webauthn.Credential, 0, len(u.Credentials))
	for _, c := range u.Credentials {
		out = append(out, c.kit())
	}
	return out
}

// BeginRegistration starts an authenticator registration ceremony.
func (s *WebAuthnService) BeginRegistration(user WebAuthnUser) (*protocol.CredentialCreation, *webauthn.SessionData, error) {
	options, session, err := s.wa.BeginRegistration(user,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			UserVerification: protocol.VerificationPreferred,
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("auth: webauthn begin registration: %w", err)
	}
	return options, session, nil
}

// FinishRegistration verifies the attestation and returns the credential to persist.
func (s *WebAuthnService) FinishRegistration(user WebAuthnUser, session webauthn.SessionData, r *http.Request) (StoredCredential, error) {
	credential, err := s.wa.FinishRegistration(user, session, r)
	if err != nil {
		return StoredCredential{}, fmt.Errorf("auth: webauthn finish registration: %w", err)
	}
	return toStored(credential), nil
}

// BeginAssertion starts an authentication ceremony for a known account.
func (s *WebAuthnService) BeginAssertion(user WebAuthnUser) (*protocol.CredentialAssertion, *webauthn.SessionData, error) {
	if len(user.Credentials) == 0 {
		return nil, nil, ErrNoCredentials
	}
	options, session, err := s.wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationPreferred))
	if err != nil {
		return nil, nil, fmt.Errorf("auth: webauthn begin login: %w", err)
	}
	return options, session, nil
}

// FinishAssertion verifies the assertion and returns the updated credential record.
func (s *WebAuthnService) FinishAssertion(user WebAuthnUser, session webauthn.SessionData, r *http.Request) (StoredCredential, error) {
	credential, err := s.wa.FinishLogin(user, session, r)
	if err != nil {
		return StoredCredential{}, fmt.Errorf("auth: webauthn finish login: %w", err)
	}
	return toStored(credential), nil
}

// BeginDiscoverableAssertion starts a usernameless ceremony for passkey login.
func (s *WebAuthnService) BeginDiscoverableAssertion() (*protocol.CredentialAssertion, *webauthn.SessionData, error) {
	options, session, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationPreferred))
	if err != nil {
		return nil, nil, fmt.Errorf("auth: webauthn begin discoverable: %w", err)
	}
	return options, session, nil
}

// DiscoverableUserHandler resolves a user handle presented by an authenticator.
type DiscoverableUserHandler func(rawID, userHandle []byte) (WebAuthnUser, error)

// FinishDiscoverableAssertion verifies a usernameless assertion.
func (s *WebAuthnService) FinishDiscoverableAssertion(session webauthn.SessionData, r *http.Request, resolve DiscoverableUserHandler) (WebAuthnUser, StoredCredential, error) {
	user, credential, err := s.wa.FinishPasskeyLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		resolved, err := resolve(rawID, userHandle)
		if err != nil {
			return nil, err
		}
		return resolved, nil
	}, session, r)
	if err != nil {
		return WebAuthnUser{}, StoredCredential{}, fmt.Errorf("auth: webauthn finish discoverable: %w", err)
	}
	return user.(WebAuthnUser), toStored(credential), nil
}

// SessionToJSON serialises ceremony state for storage.
func SessionToJSON(session *webauthn.SessionData) ([]byte, error) {
	return json.Marshal(session)
}

// SessionFromJSON restores ceremony state.
func SessionFromJSON(raw []byte) (*webauthn.SessionData, error) {
	var session webauthn.SessionData
	if err := json.Unmarshal(raw, &session); err != nil {
		return nil, fmt.Errorf("auth: webauthn session: %w", err)
	}
	return &session, nil
}

func toStored(credential *webauthn.Credential) StoredCredential {
	transports := make([]string, 0, len(credential.Transport))
	for _, t := range credential.Transport {
		transports = append(transports, string(t))
	}
	return StoredCredential{
		CredentialID:    credential.ID,
		PublicKey:       credential.PublicKey,
		AttestationType: credential.AttestationType,
		Transports:      transports,
		AAGUID:          credential.Authenticator.AAGUID,
		SignCount:       credential.Authenticator.SignCount,
		CloneWarning:    credential.Authenticator.CloneWarning,
		Attachment:      string(credential.Authenticator.Attachment),
		UserPresent:     credential.Flags.UserPresent,
		UserVerified:    credential.Flags.UserVerified,
		BackupEligible:  credential.Flags.BackupEligible,
		BackupState:     credential.Flags.BackupState,
	}
}
