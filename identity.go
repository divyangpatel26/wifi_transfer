package main

// Device identity for computer-to-computer pairing.
//
// Each install has one long-lived ECDSA P-256 key. Its device ID is the
// SHA-256 of the public key (SubjectPublicKeyInfo), so it stays the same when
// the IP address, port or display name changes, and two computers with the
// same name are still told apart. The private key lives in the platform's
// secure storage (macOS Keychain, Windows DPAPI); see keystore_*.go.
//
// A fresh self-signed certificate is made from that key at each start and
// used on both ends of a mutual-TLS connection. Peers are never trusted
// through the certificate chain, only by the fingerprint of the key.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// keyStore saves the private key (PKCS#8 DER) in secure storage.
type keyStore interface {
	Load() ([]byte, error) // errKeyNotFound when there is none yet
	Save([]byte) error
}

var errKeyNotFound = errors.New("no saved device key")

type identity struct {
	ID   string // hex SHA-256 of the public key
	Cert tls.Certificate
}

// loadIdentity returns this device's identity, creating and saving a key the
// first time.
func loadIdentity(ks keyStore) (*identity, error) {
	var key *ecdsa.PrivateKey
	der, err := ks.Load()
	if err == nil {
		k, perr := x509.ParsePKCS8PrivateKey(der)
		if ek, ok := k.(*ecdsa.PrivateKey); perr == nil && ok {
			key = ek
		}
	} else if !errors.Is(err, errKeyNotFound) {
		return nil, err
	}
	if key == nil {
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err = x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		if err := ks.Save(der); err != nil {
			return nil, err
		}
	}
	return makeIdentity(key)
}

func makeIdentity(key *ecdsa.PrivateKey) (*identity, error) {
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(spki)
	id := hex.EncodeToString(sum[:])
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "wifitransfer-" + id[:16]},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().Add(20 * 365 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &identity{ID: id, Cert: tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}}, nil
}

// certID is the device ID of whoever presented this certificate.
func certID(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// memKeyStore keeps the key in memory (tests).
type memKeyStore struct{ der []byte }

func (m *memKeyStore) Load() ([]byte, error) {
	if m.der == nil {
		return nil, errKeyNotFound
	}
	return m.der, nil
}
func (m *memKeyStore) Save(b []byte) error { m.der = append([]byte(nil), b...); return nil }

// fileKeyStore keeps the key in a file readable only by the user. Used on
// systems without secure storage, and wrapped by the Windows DPAPI store.
type fileKeyStore struct {
	path   string
	seal   func([]byte) ([]byte, error) // nil: stored as is
	unseal func([]byte) ([]byte, error)
}

func (f fileKeyStore) Load() ([]byte, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	if f.unseal != nil {
		return f.unseal(b)
	}
	return b, nil
}

func (f fileKeyStore) Save(b []byte) error {
	if f.seal != nil {
		var err error
		if b, err = f.seal(b); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(f.path, b, 0o600)
}
