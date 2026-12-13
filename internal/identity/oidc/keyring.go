// Package oidc implements JSON Web Token issuance and key management for the account server.
package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// ErrNoSigningKey reports an empty key directory.
var ErrNoSigningKey = errors.New("oidc: no signing key is available")

// SigningKey is one key pair published in the JWKS.
type SigningKey struct {
	Kid       string
	Alg       jose.SignatureAlgorithm
	Private   crypto.Signer
	Public    jose.JSONWebKey
	NotBefore time.Time
}

// Keyring holds all usable keys, newest first. The newest key signs, every key verifies.
type Keyring struct {
	keys   []*SigningKey
	active *SigningKey
}

// LoadKeyring reads every PEM file in dir. A file name beginning with an RFC 3339 basic
// timestamp (20060102T150405Z) orders the key explicitly; otherwise the modification time is
// used. The newest key signs, unless ActiveSigningKid names another one.
func LoadKeyring(dir string) (*Keyring, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("oidc: read key dir: %w", err)
	}
	var keys []*SigningKey
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".pem") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		key, err := loadKey(path)
		if err != nil {
			return nil, err
		}
		key.NotBefore, err = keyTimestamp(entry)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, ErrNoSigningKey
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].NotBefore.Equal(keys[j].NotBefore) {
			return keys[i].Kid < keys[j].Kid
		}
		return keys[i].NotBefore.After(keys[j].NotBefore)
	})
	return &Keyring{keys: keys, active: keys[0]}, nil
}

// LoadKeyringFile reads a single PEM signing key. The same timestamp ordering rules apply,
// so a KMS agent can publish one key file without creating a directory.
func LoadKeyringFile(path string) (*Keyring, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("oidc: stat %s: %w", path, err)
	}
	key, err := loadKey(path)
	if err != nil {
		return nil, err
	}
	key.NotBefore = keyTimestampFrom(filepath.Base(path), info.ModTime())
	return &Keyring{keys: []*SigningKey{key}, active: key}, nil
}

// keyTimestamp derives the ordering instant of a key file.
func keyTimestamp(entry os.DirEntry) (time.Time, error) {
	info, err := entry.Info()
	if err != nil {
		return time.Time{}, fmt.Errorf("oidc: stat %s: %w", entry.Name(), err)
	}
	return keyTimestampFrom(entry.Name(), info.ModTime()), nil
}

func keyTimestampFrom(name string, modified time.Time) time.Time {
	layout := "20060102T150405Z"
	if index := strings.IndexByte(name, '-'); index == len(layout) {
		if parsed, err := time.Parse(layout, name[:index]); err == nil {
			return parsed
		}
	}
	return modified
}

func loadKey(path string) (*SigningKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("oidc: read %s: %w", path, err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("oidc: %s is not PEM", path)
	}
	var signer crypto.Signer
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("oidc: parse %s: %w", path, err)
		}
		signer = key
	case "EC PRIVATE KEY":
		key, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("oidc: parse %s: %w", path, err)
		}
		signer = key
	case "PRIVATE KEY":
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("oidc: parse %s: %w", path, err)
		}
		cast, ok := key.(crypto.Signer)
		if !ok {
			return nil, fmt.Errorf("oidc: %s does not hold a signer", path)
		}
		signer = cast
	default:
		return nil, fmt.Errorf("oidc: %s has unsupported PEM type %q", path, block.Type)
	}
	var alg jose.SignatureAlgorithm
	switch pub := signer.Public().(type) {
	case *rsa.PublicKey:
		if pub.N.BitLen() < 2048 {
			return nil, fmt.Errorf("oidc: %s RSA key is shorter than 2048 bits", path)
		}
		alg = jose.RS256
	case *ecdsa.PublicKey:
		if pub.Curve.Params().BitSize != 256 {
			return nil, fmt.Errorf("oidc: %s ECDSA key must use P-256", path)
		}
		alg = jose.ES256
	default:
		return nil, fmt.Errorf("oidc: %s uses an unsupported key type", path)
	}
	webKey := jose.JSONWebKey{Key: signer.Public(), Algorithm: string(alg), Use: "sig"}
	kid, err := webKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("oidc: thumbprint %s: %w", path, err)
	}
	webKey.KeyID = base64url(kid)
	return &SigningKey{Kid: webKey.KeyID, Alg: alg, Private: signer, Public: webKey}, nil
}

// Merge combines keys from another keyring, keeping every key from both for
// verification. The current active key stays active when it still exists.
func (k *Keyring) Merge(other *Keyring) *Keyring {
	byKid := make(map[string]*SigningKey, len(k.keys)+len(other.keys))
	for _, key := range k.keys {
		byKid[key.Kid] = key
	}
	for _, key := range other.keys {
		byKid[key.Kid] = key
	}
	keys := make([]*SigningKey, 0, len(byKid))
	for _, key := range byKid {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].NotBefore.Equal(keys[j].NotBefore) {
			return keys[i].Kid < keys[j].Kid
		}
		return keys[i].NotBefore.After(keys[j].NotBefore)
	})
	active := keys[0]
	if k.active != nil {
		for _, key := range keys {
			if key.Kid == k.active.Kid {
				active = key
				break
			}
		}
	}
	return &Keyring{keys: keys, active: active}
}

// SetActive selects the signing key by identifier.
func (k *Keyring) SetActive(kid string) error {
	for _, key := range k.keys {
		if key.Kid == kid {
			k.active = key
			return nil
		}
	}
	return fmt.Errorf("oidc: signing key %q not found", kid)
}

// Active returns the key used for new signatures.
func (k *Keyring) Active() *SigningKey { return k.active }

// Keys returns every key, newest first.
func (k *Keyring) Keys() []*SigningKey { return k.keys }

// Lookup resolves a key identifier.
func (k *Keyring) Lookup(kid string) (*SigningKey, bool) {
	for _, key := range k.keys {
		if key.Kid == kid {
			return key, true
		}
	}
	return nil, false
}

// JWKS renders the public keys.
func (k *Keyring) JWKS() jose.JSONWebKeySet {
	set := jose.JSONWebKeySet{Keys: make([]jose.JSONWebKey, 0, len(k.keys))}
	for _, key := range k.keys {
		set.Keys = append(set.Keys, key.Public)
	}
	return set
}

// Algorithms lists the signature algorithms of the published keys without duplicates.
func (k *Keyring) Algorithms() []string {
	seen := map[string]struct{}{}
	var out []string
	for _, key := range k.keys {
		alg := string(key.Alg)
		if _, ok := seen[alg]; ok {
			continue
		}
		seen[alg] = struct{}{}
		out = append(out, alg)
	}
	sort.Strings(out)
	return out
}
