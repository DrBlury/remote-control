package service

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/drblury/remote-controller/agent/internal/config"
	"github.com/drblury/remote-controller/agent/internal/executor"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestRestartControlPlaneDuringExecutionSingleCompletion(t *testing.T) {
	tempDir := t.TempDir()
	certs := mustGenerateCerts(t, tempDir)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()

	exec := &countingExecutor{delay: 400 * time.Millisecond}
	cfg := config.Config{
		ControlPlaneAddress: addr,
		AgentID:             "agent-restart-test",
		AgentVersion:        "test",
		APIVersion:          "v1",
		CACertFile:          certs.caFile,
		ClientCertFile:      certs.clientCertFile,
		ClientKeyFile:       certs.clientKeyFile,
		HeartbeatInterval:   100 * time.Millisecond,
		BackoffBase:         50 * time.Millisecond,
		BackoffMax:          200 * time.Millisecond,
		BackoffJitter:       0,
		CheckpointPath:      filepath.Join(tempDir, "checkpoint.json"),
	}

	agentSvc, err := NewWithOptions(cfg, slog.Default(), Options{Executor: exec})
	if err != nil {
		t.Fatalf("new agent service: %v", err)
	}

	server1 := &scriptedAgentChannel{
		runJobToSend: &pb.RunJob{
			JobId:           "target-1",
			CommandTargetId: "target-1",
			Spec: &pb.CommandSpec{
				Executable: "/bin/echo",
				Args:       []string{"first"},
			},
		},
		receivedAck:    make(chan struct{}, 1),
		receivedStatus: make(chan *pb.JobStatus, 4),
	}
	grpc1, err := startScriptedServer(addr, certs, server1)
	if err != nil {
		t.Fatalf("start server1: %v", err)
	}

	agentCtx, cancelAgent := context.WithCancel(context.Background())
	defer cancelAgent()
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agentSvc.Run(agentCtx)
	}()

	select {
	case <-server1.receivedAck:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial job ack")
	}

	grpc1.Stop()

	// Wait long enough for first execution to finish and checkpoint to persist.
	time.Sleep(700 * time.Millisecond)

	server2 := &scriptedAgentChannel{
		runJobToSend: &pb.RunJob{
			JobId:           "target-1",
			CommandTargetId: "target-1",
			Spec: &pb.CommandSpec{
				Executable: "/bin/echo",
				Args:       []string{"redelivery"},
			},
		},
		receivedAck:    make(chan struct{}, 1),
		receivedStatus: make(chan *pb.JobStatus, 4),
	}
	grpc2, err := startScriptedServer(addr, certs, server2)
	if err != nil {
		t.Fatalf("start server2: %v", err)
	}
	defer grpc2.Stop()

	select {
	case status := <-server2.receivedStatus:
		if !status.Deduplicated {
			t.Fatalf("expected deduplicated status on redelivery")
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for deduplicated status on reconnect")
	}

	cancelAgent()
	select {
	case err := <-agentDone:
		if err != nil && err != context.Canceled {
			t.Fatalf("agent returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not stop")
	}

	if got := exec.CallCount(); got != 1 {
		t.Fatalf("expected single command execution, got %d", got)
	}
}

type countingExecutor struct {
	mu    sync.Mutex
	calls int
	delay time.Duration
}

func (c *countingExecutor) Execute(ctx context.Context, _ *pb.CommandSpec, onOutput func(stream string, payload []byte)) executor.Result {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()

	select {
	case <-ctx.Done():
		return executor.Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_CANCELLED, ExitCode: -1, ErrorReason: "cancelled"}
	case <-time.After(c.delay):
	}

	onOutput("stdout", []byte("done"))
	return executor.Result{Status: pb.CommandTargetStatus_COMMAND_TARGET_STATUS_SUCCEEDED, ExitCode: 0}
}

func (c *countingExecutor) CallCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type scriptedAgentChannel struct {
	pb.UnimplementedAgentChannelServer
	runJobToSend *pb.RunJob

	receivedAck    chan struct{}
	receivedStatus chan *pb.JobStatus
}

func (s *scriptedAgentChannel) ControlStream(stream pb.AgentChannel_ControlStreamServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	if first.GetHello() == nil {
		return fmt.Errorf("expected hello")
	}
	if err := stream.Send(&pb.ServerEnvelope{Payload: &pb.ServerEnvelope_HelloAck{HelloAck: &pb.ServerHelloAck{SessionId: "session", ServerTime: timestamppb.Now()}}}); err != nil {
		return err
	}

	// Read reconcile message if sent.
	_, _ = stream.Recv()

	if s.runJobToSend != nil {
		if err := stream.Send(&pb.ServerEnvelope{Payload: &pb.ServerEnvelope_RunJob{RunJob: s.runJobToSend}}); err != nil {
			return err
		}
	}

	for {
		in, err := stream.Recv()
		if err != nil {
			return err
		}
		switch payload := in.Payload.(type) {
		case *pb.AgentEnvelope_JobAck:
			select {
			case s.receivedAck <- struct{}{}:
			default:
			}
		case *pb.AgentEnvelope_JobStatus:
			select {
			case s.receivedStatus <- payload.JobStatus:
			default:
			}
		}
	}
}

type testCertFiles struct {
	caFile         string
	serverCertFile string
	serverKeyFile  string
	clientCertFile string
	clientKeyFile  string
}

func mustGenerateCerts(t *testing.T, dir string) testCertFiles {
	t.Helper()

	caCert, caKey := mustCreateCA(t)
	serverCertPEM, serverKeyPEM := mustCreateSignedCert(t, caCert, caKey, true, []string{"127.0.0.1", "localhost"})
	clientCertPEM, clientKeyPEM := mustCreateSignedCert(t, caCert, caKey, false, nil)

	caPath := filepath.Join(dir, "ca.crt")
	serverCertPath := filepath.Join(dir, "server.crt")
	serverKeyPath := filepath.Join(dir, "server.key")
	clientCertPath := filepath.Join(dir, "client.crt")
	clientKeyPath := filepath.Join(dir, "client.key")

	mustWrite(t, caPath, caCert)
	mustWrite(t, serverCertPath, serverCertPEM)
	mustWrite(t, serverKeyPath, serverKeyPEM)
	mustWrite(t, clientCertPath, clientCertPEM)
	mustWrite(t, clientKeyPath, clientKeyPEM)

	return testCertFiles{
		caFile:         caPath,
		serverCertFile: serverCertPath,
		serverKeyFile:  serverKeyPath,
		clientCertFile: clientCertPath,
		clientKeyFile:  clientKeyPath,
	}
}

func startScriptedServer(addr string, certs testCertFiles, handler pb.AgentChannelServer) (*grpc.Server, error) {
	certificate, err := tls.LoadX509KeyPair(certs.serverCertFile, certs.serverKeyFile)
	if err != nil {
		return nil, err
	}
	caPEM, err := os.ReadFile(certs.caFile)
	if err != nil {
		return nil, err
	}
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("append ca")
	}

	tlsConfig := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{certificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    caPool,
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsConfig)))
	pb.RegisterAgentChannelServer(server, handler)
	go server.Serve(listener)
	return server, nil
}

func mustCreateCA(t *testing.T) ([]byte, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate ca key: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), key
}

func mustCreateSignedCert(t *testing.T, caCertPEM []byte, caKey *rsa.PrivateKey, server bool, sans []string) ([]byte, []byte) {
	t.Helper()
	caBlock, _ := pem.Decode(caCertPEM)
	if caBlock == nil {
		t.Fatalf("decode ca cert")
	}
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		t.Fatalf("parse ca cert: %v", err)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}

	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "test-cert"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
	}
	if server {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		for _, san := range sans {
			if ip := net.ParseIP(san); ip != nil {
				tpl.IPAddresses = append(tpl.IPAddresses, ip)
			} else {
				tpl.DNSNames = append(tpl.DNSNames, san)
			}
		}
	} else {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}

	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create signed cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return certPEM, keyPEM
}

func mustWrite(t *testing.T, path string, payload []byte) {
	t.Helper()
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
