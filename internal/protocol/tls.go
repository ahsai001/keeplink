package protocol

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"strings"
	"time"
)

// LoadOrCreateServerTLS loads an existing TLS keypair or auto-generates a
// 10-year ECDSA P-256 self-signed certificate. Returns the TLS 1.3 config
// and the certificate's SHA-256 fingerprint (lowercase hex).
func LoadOrCreateServerTLS(certFile, keyFile string) (*tls.Config, string, error) {
	if certFile == "" {
		certFile = "keeplink.crt"
	}
	if keyFile == "" {
		keyFile = "keeplink.key"
	}

	if _, err := os.Stat(certFile); errors.Is(err, os.ErrNotExist) {
		if err := generateSelfSignedCert(certFile, keyFile); err != nil {
			return nil, "", err
		}
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, "", fmt.Errorf("load tls keypair: %w", err)
	}
	if len(cert.Certificate) == 0 {
		return nil, "", errors.New("empty certificate chain")
	}

	sum := sha256.Sum256(cert.Certificate[0])
	fp := hex.EncodeToString(sum[:])

	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	}
	return cfg, fp, nil
}

// NewClientTLSConfig builds a TLS 1.3 client config. If pinSHA256 is non-empty,
// it enforces strict certificate fingerprint pinning against MITM attacks.
func NewClientTLSConfig(pinSHA256 string) (*tls.Config, error) {
	normPin := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(pinSHA256), ":", ""))
	var expected []byte
	if normPin != "" {
		var err error
		expected, err = hex.DecodeString(normPin)
		if err != nil || len(expected) != sha256.Size {
			return nil, fmt.Errorf("invalid tls_pin_sha256 (must be 64 hex chars)")
		}
	}

	return &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // Verified via VerifyConnection fingerprint pinning
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server presented no TLS certificate")
			}
			if len(expected) == 0 {
				return nil
			}
			actual := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare(actual[:], expected) != 1 {
				return fmt.Errorf("tls certificate fingerprint mismatch: got %s", hex.EncodeToString(actual[:]))
			}
			return nil
		},
	}, nil
}

func generateSelfSignedCert(certFile, keyFile string) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "keeplink",
			Organization: []string{"KeepLink"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"localhost", "keeplink"},
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}

	certOut, err := os.OpenFile(certFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer certOut.Close()
	if err := pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		return err
	}

	keyOut, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer keyOut.Close()
	return pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})
}
