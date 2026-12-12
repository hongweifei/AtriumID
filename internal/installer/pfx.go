package installer

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"

	pkcs12 "software.sslmate.com/src/go-pkcs12"
)

// decodePFX converts a base64-encoded PKCS#12 bundle into PEM certificate chain and key.
func decodePFX(encoded, password string) ([]byte, []byte, error) {
	if encoded == "" {
		return nil, nil, errors.New("未提供 PFX 内容")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, nil, errors.New("PFX 内容不是合法的 base64")
	}
	key, certificate, chain, err := pkcs12.DecodeChain(data, password)
	if err != nil || certificate == nil || key == nil {
		// Some bundles carry attributes that strict chain decoding rejects.
		key, certificate, err = pkcs12.Decode(data, password)
		if err != nil {
			return nil, nil, err
		}
		chain = nil
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
	for _, ca := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})...)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("私钥编码失败：%w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, nil
}
