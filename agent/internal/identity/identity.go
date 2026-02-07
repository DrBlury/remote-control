package identity

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"runtime"
)

type HostInfo struct {
	Hostname string
	OS       string
	Arch     string
}

func CertificateFingerprint(certFile string) (string, error) {
	pemBytes, err := os.ReadFile(certFile)
	if err != nil {
		return "", fmt.Errorf("read cert file: %w", err)
	}

	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return "", fmt.Errorf("decode PEM cert")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("parse cert: %w", err)
	}

	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:]), nil
}

func CurrentHostInfo() HostInfo {
	hostname, _ := os.Hostname()
	return HostInfo{
		Hostname: hostname,
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
	}
}
