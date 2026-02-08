package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadTLSConfigSecureModeRequiresMaterials(t *testing.T) {
	_, err := loadTLSConfig("", "", "", false)
	if err == nil {
		t.Fatal("expected error when TLS files are missing in secure mode")
	}
}

func TestLoadTLSConfigInsecureModeAllowsMissingMaterials(t *testing.T) {
	cfg, err := loadTLSConfig("", "", "", true)
	if err != nil {
		t.Fatalf("expected missing TLS materials to be allowed in insecure mode: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected nil TLS config in insecure mode with no files")
	}
}

func TestLoadTLSConfigEnforcesStrictMTLS(t *testing.T) {
	dir := t.TempDir()
	caPath, certPath, keyPath := mustWriteTestCerts(t, dir)

	cfg, err := loadTLSConfig(caPath, certPath, keyPath, false)
	if err != nil {
		t.Fatalf("load TLS config: %v", err)
	}
	if cfg == nil {
		t.Fatal("expected non-nil TLS config")
	}
	if cfg.MinVersion != tls.VersionTLS13 {
		t.Fatalf("expected TLS 1.3 min version, got %d", cfg.MinVersion)
	}
	if cfg.ClientAuth != tls.RequireAndVerifyClientCert {
		t.Fatalf("expected strict mTLS, got %v", cfg.ClientAuth)
	}
	if cfg.ClientCAs == nil {
		t.Fatal("expected CA pool")
	}
}

func TestValidatePresenceThresholds(t *testing.T) {
	tests := []struct {
		name         string
		staleAfter   time.Duration
		offlineAfter time.Duration
		expectError  string
	}{
		{
			name:         "valid thresholds",
			staleAfter:   30 * time.Second,
			offlineAfter: 2 * time.Minute,
		},
		{
			name:         "stale non positive",
			staleAfter:   0,
			offlineAfter: 2 * time.Minute,
			expectError:  "stale threshold",
		},
		{
			name:         "offline non positive",
			staleAfter:   30 * time.Second,
			offlineAfter: 0,
			expectError:  "offline threshold must be > 0",
		},
		{
			name:         "offline must exceed stale",
			staleAfter:   2 * time.Minute,
			offlineAfter: 1 * time.Minute,
			expectError:  "greater than stale",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			err := validatePresenceThresholds(tt.staleAfter, tt.offlineAfter)
			if tt.expectError == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q", tt.expectError)
			}
			if !strings.Contains(err.Error(), tt.expectError) {
				t.Fatalf("expected error containing %q, got %v", tt.expectError, err)
			}
		})
	}
}

func mustWriteTestCerts(t *testing.T, dir string) (string, string, string) {
	t.Helper()

	caCertPEM, caKey := mustCreateCA(t)
	serverCertPEM, serverKeyPEM := mustCreateSignedServerCert(t, caCertPEM, caKey)

	caPath := filepath.Join(dir, "ca.crt")
	serverCertPath := filepath.Join(dir, "server.crt")
	serverKeyPath := filepath.Join(dir, "server.key")

	if err := os.WriteFile(caPath, caCertPEM, 0o644); err != nil {
		t.Fatalf("write ca cert: %v", err)
	}
	if err := os.WriteFile(serverCertPath, serverCertPEM, 0o644); err != nil {
		t.Fatalf("write server cert: %v", err)
	}
	if err := os.WriteFile(serverKeyPath, serverKeyPEM, 0o600); err != nil {
		t.Fatalf("write server key: %v", err)
	}
	return caPath, serverCertPath, serverKeyPath
}

func mustCreateCA(t *testing.T) ([]byte, *rsa.PrivateKey) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate ca key: %v", err)
	}

	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "remote-controller-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create ca certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), key
}

func mustCreateSignedServerCert(t *testing.T, caCertPEM []byte, caKey *rsa.PrivateKey) ([]byte, []byte) {
	t.Helper()

	caBlock, _ := pem.Decode(caCertPEM)
	if caBlock == nil {
		t.Fatal("decode ca cert")
	}
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		t.Fatalf("parse ca cert: %v", err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<61))
	if err != nil {
		t.Fatalf("generate serial: %v", err)
	}

	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server certificate: %v", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return certPEM, keyPEM
}
