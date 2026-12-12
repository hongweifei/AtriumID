package installer

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// ensureSelfSignedCertificate keeps a usable certificate for the current domain, generating one
// when the file is missing, expired or issued for another host.
func ensureSelfSignedCertificate(deployDir, domain string) (bool, error) {
	dir := filepath.Join(deployDir, "secrets", "tls")
	certPath := filepath.Join(dir, "tls.crt")
	if data, err := os.ReadFile(certPath); err == nil {
		if block, _ := pem.Decode(data); block != nil {
			if certificate, err := x509.ParseCertificate(block.Bytes); err == nil {
				if time.Until(certificate.NotAfter) > 30*24*time.Hour && certificateMatches(certificate, domain) {
					return false, nil
				}
			}
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return false, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: domain},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(825 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{domain, "matrix." + domain, "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return false, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "tls.key"), keyPEM, 0o600); err != nil {
		return false, err
	}
	return true, nil
}

func certificateMatches(certificate *x509.Certificate, domain string) bool {
	hasDomain := false
	hasMatrix := false
	for _, name := range certificate.DNSNames {
		if name == domain {
			hasDomain = true
		}
		if name == "matrix."+domain {
			hasMatrix = true
		}
	}
	return hasDomain && hasMatrix
}

// EnsureSelfSignedCertificate exposes certificate generation to the console settings page.
func EnsureSelfSignedCertificate(dataDir, domain string) (bool, error) {
	return ensureSelfSignedCertificate(dataDir, domain)
}

// WriteTLSPEM stores an uploaded certificate and key.
func WriteTLSPEM(dataDir, certPEM, keyPEM string) error {
	return writeTLSFiles(dataDir, certPEM, keyPEM)
}
