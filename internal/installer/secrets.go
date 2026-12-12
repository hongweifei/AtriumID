package installer

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
)

// serverSecrets carries the long-lived material shared by every native deployment.
type serverSecrets struct {
	FieldKey       string
	AdminToken     string
	AdminTokenHash string
	SigningDir     string
	CertFile       string
	KeyFile        string
}

func prepareServerSecrets(existing map[string]string, dataDir string) (serverSecrets, error) {
	secrets := serverSecrets{
		FieldKey:       existing["ATRIUM_FIELD_KEY"],
		AdminTokenHash: existing["ATRIUM_ADMIN_TOKEN_SHA256"],
		SigningDir:     existing["ATRIUM_SIGNING_KEY_DIR"],
		CertFile:       filepath.Join(dataDir, "secrets", "tls", "tls.crt"),
		KeyFile:        filepath.Join(dataDir, "secrets", "tls", "tls.key"),
	}
	if secrets.SigningDir == "" {
		secrets.SigningDir = filepath.Join(dataDir, "secrets", "signing")
	}
	if secrets.FieldKey == "" {
		value, err := randomBase64(32)
		if err != nil {
			return secrets, err
		}
		secrets.FieldKey = value
	}
	if secrets.AdminTokenHash == "" {
		if err := issueAdminToken(&secrets); err != nil {
			return secrets, err
		}
	}
	if err := ensureSigningKey(secrets.SigningDir); err != nil {
		return secrets, err
	}
	return secrets, nil
}

func issueAdminToken(secrets *serverSecrets) error {
	token, err := randomBase64(32)
	if err != nil {
		return err
	}
	secrets.AdminToken = token
	sum := sha256.Sum256([]byte(token))
	secrets.AdminTokenHash = hex.EncodeToString(sum[:])
	return nil
}
