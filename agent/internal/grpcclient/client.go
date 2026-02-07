package grpcclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"

	"github.com/drblury/remote-controller/agent/internal/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func Dial(ctx context.Context, cfg config.Config) (*grpc.ClientConn, error) {
	tlsConfig, err := loadTLSConfig(cfg)
	if err != nil {
		return nil, err
	}

	return grpc.DialContext(
		ctx,
		cfg.ControlPlaneAddress,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
	)
}

func loadTLSConfig(cfg config.Config) (*tls.Config, error) {
	caPEM, err := os.ReadFile(cfg.CACertFile)
	if err != nil {
		return nil, fmt.Errorf("read CA cert: %w", err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("append CA cert")
	}

	cert, err := tls.LoadX509KeyPair(cfg.ClientCertFile, cfg.ClientKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load client key pair: %w", err)
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      pool,
		Certificates: []tls.Certificate{cert},
	}, nil
}
