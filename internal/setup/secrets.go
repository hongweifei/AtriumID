package setup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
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

// randomHex returns size cryptographically random bytes encoded as lowercase hex.
func randomHex(size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

// EnsureMatrixSecrets keeps existing Matrix credentials and generates the missing
// application-service and administrator tokens for matrix and archive deployments.
// It never rotates a value that is already configured.
func (a *Answers) EnsureMatrixSecrets(existing map[string]string) error {
	if a.Mode != ModeMatrix && a.Mode != ModeArchive {
		return nil
	}
	reuse := func(current, key string) string {
		if current != "" {
			return current
		}
		return existing[key]
	}
	a.MatrixASToken = reuse(a.MatrixASToken, "ATRIUM_MATRIX_AS_TOKEN")
	a.MatrixHSToken = reuse(a.MatrixHSToken, "ATRIUM_MATRIX_HS_TOKEN")
	a.MatrixAdminToken = reuse(a.MatrixAdminToken, "ATRIUM_MATRIX_ADMIN_TOKEN")

	var err error
	if a.MatrixASToken == "" {
		if a.MatrixASToken, err = randomHex(32); err != nil {
			return err
		}
	}
	if a.MatrixHSToken == "" {
		for {
			token, err := randomHex(32)
			if err != nil {
				return err
			}
			if token != a.MatrixASToken {
				a.MatrixHSToken = token
				break
			}
		}
	}
	if a.MatrixAdminToken == "" {
		for {
			token, err := randomHex(32)
			if err != nil {
				return err
			}
			if token != a.MatrixASToken && token != a.MatrixHSToken {
				a.MatrixAdminToken = token
				break
			}
		}
	}
	return nil
}

// matrixDeployRootFor resolves the deployment directory that owns deploy/matrix.
// ATRIUM_MATRIX_DEPLOY_DIR points at <deployDir>/matrix; a bundle directory is
// accepted only when it carries the matrix tree itself. It returns "" when the
// caller has no deployment directory, leaving bootstrap.json as the fallback.
func matrixDeployRootFor(bundleDir string, values map[string]string) string {
	if matrixDir := filepath.Clean(values["ATRIUM_MATRIX_DEPLOY_DIR"]); values["ATRIUM_MATRIX_DEPLOY_DIR"] != "" && filepath.Base(matrixDir) == "matrix" {
		if info, err := os.Stat(matrixDir); err == nil && info.IsDir() {
			return filepath.Dir(matrixDir)
		}
	}
	if bundleDir != "" {
		if info, err := os.Stat(filepath.Join(bundleDir, "matrix")); err == nil && info.IsDir() {
			return bundleDir
		}
	}
	return ""
}

// applyMatrixManagement applies the platform defaults for the current host.
func applyMatrixManagement(env map[string]string, a Answers, bundleDir string) {
	applyMatrixManagementFor(env, a, bundleDir, nil, runtime.GOOS)
}

// applyMatrixManagementFor points the native installer at a local Matrix control
// tree only on POSIX hosts. Windows cannot run deploy/matrix/control.sh, so it
// never enables local management; a configured remote control URL is left for
// config validation, otherwise management is explicitly disabled. Native local
// management requires the complete deploy/matrix tree on the host and Docker.
func applyMatrixManagementFor(env map[string]string, a Answers, bundleDir string, existing map[string]string, goos string) {
	remoteURL := existing["ATRIUM_MATRIX_CONTROL_URL"]
	if remoteURL == "" {
		remoteURL = env["ATRIUM_MATRIX_CONTROL_URL"]
	}
	if remoteURL == "" {
		remoteURL = os.Getenv("ATRIUM_MATRIX_CONTROL_URL")
	}
	if goos == "windows" {
		if remoteURL == "" {
			env["ATRIUM_MATRIX_MANAGE"] = "false"
		}
		return
	}
	if bundleDir != "" {
		script := filepath.Join(bundleDir, "matrix", "control.sh")
		if info, err := os.Stat(script); err == nil && info.Mode().IsRegular() {
			env["ATRIUM_MATRIX_MANAGE"] = "true"
			env["ATRIUM_MATRIX_CONTROL_SCRIPT"] = script
			env["ATRIUM_MATRIX_DEPLOY_DIR"] = filepath.Join(bundleDir, "matrix")
			return
		}
	}
	if remoteURL != "" {
		return
	}
	env["ATRIUM_MATRIX_MANAGE"] = "false"
}

// writeMatrixClientSecret stores the matrix OIDC client secret where
// deploy/matrix/setup.sh and the MAS compose file expect it. It only writes
// when the deployment directory already carries a matrix stack and never
// overwrites an existing file, so reconfiguring keeps the registered secret.
func writeMatrixClientSecret(deployDir, secret string) error {
	if deployDir == "" || secret == "" {
		return nil
	}
	matrixDir := filepath.Join(deployDir, "matrix")
	info, err := os.Stat(matrixDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	dir := filepath.Join(matrixDir, "data", "mas", "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, "oidc-client-secret")
	if _, err := os.Stat(path); err == nil {
		return os.Chmod(path, 0o600)
	} else if !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(secret); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}
