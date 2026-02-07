package grpcserver

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/store"
	pb "github.com/drblury/remote-controller/gen/proto/remotecontroller/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestListAgentsRequiresAuthentication(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	_, err := srv.ListAgents(context.Background(), &pb.ListAgentsRequest{})
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected unauthenticated, got %v", status.Code(err))
	}
}

func TestCreateCommandForbiddenForViewer(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:viewer-user")
	if err := srv.store.EnsureOperator(ctx, "viewer-user", "Viewer User"); err != nil {
		t.Fatalf("ensure operator: %v", err)
	}
	if err := srv.store.EnsureRole(ctx, "viewer"); err != nil {
		t.Fatalf("ensure role: %v", err)
	}
	if err := srv.store.EnsureRoleBinding(ctx, "viewer-user", "viewer"); err != nil {
		t.Fatalf("ensure role binding: %v", err)
	}

	if err := srv.store.UpsertAgent(ctx, store.AgentRecord{
		ID:           "agent-viewer-test",
		Fingerprint:  "viewer-fingerprint",
		Hostname:     "host",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "1.0.0",
		Labels:       map[string]string{"env": "test"},
	}); err != nil {
		t.Fatalf("upsert agent: %v", err)
	}

	_, err := srv.CreateCommand(ctx, &pb.CreateCommandRequest{
		IdempotencyKey: "viewer-forbidden",
		Spec: &pb.CommandSpec{
			Executable: "/bin/echo",
			Args:       []string{"hello"},
		},
		AgentIds: []string{"agent-viewer-test"},
	})
	if err == nil {
		t.Fatal("expected permission denied error")
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected permission denied, got %v", status.Code(err))
	}
}

func TestListAuditEventsWritesPrivilegedReadAudit(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "dev-token")
	if _, err := srv.ListAuditEvents(ctx, &pb.ListAuditEventsRequest{PageSize: 10}); err != nil {
		t.Fatalf("list audit events: %v", err)
	}

	events, err := srv.store.ListAuditEvents(context.Background(), 100, 0)
	if err != nil {
		t.Fatalf("list audit events from store: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Action == "audit.list" && event.ActorID == "dev-admin" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected audit.list event to be recorded")
	}
}

func TestCreateCommandIdempotencyReturnsOriginalCommand(t *testing.T) {
	srv, cleanup := newTestServer(t)
	defer cleanup()

	ctx := withBearer(context.Background(), "operator:operator-user")
	if err := srv.store.EnsureOperator(ctx, "operator-user", "Operator User"); err != nil {
		t.Fatalf("ensure operator: %v", err)
	}
	if err := srv.store.EnsureRole(ctx, "operator"); err != nil {
		t.Fatalf("ensure role: %v", err)
	}
	if err := srv.store.EnsureRoleBinding(ctx, "operator-user", "operator"); err != nil {
		t.Fatalf("ensure role binding: %v", err)
	}
	if err := srv.store.UpsertAgent(ctx, store.AgentRecord{
		ID:           "agent-idem-1",
		Fingerprint:  "idem-fingerprint",
		Hostname:     "host",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "1.0.0",
		Labels:       map[string]string{"env": "test"},
	}); err != nil {
		t.Fatalf("upsert agent: %v", err)
	}

	request := &pb.CreateCommandRequest{
		IdempotencyKey: "api-idem-key",
		Spec: &pb.CommandSpec{
			Executable: "/bin/echo",
			Args:       []string{"hello"},
		},
		AgentIds: []string{"agent-idem-1"},
	}

	first, err := srv.CreateCommand(ctx, request)
	if err != nil {
		t.Fatalf("create command first: %v", err)
	}
	second, err := srv.CreateCommand(ctx, request)
	if err != nil {
		t.Fatalf("create command second: %v", err)
	}

	if first.Command.Id != second.Command.Id {
		t.Fatalf("expected same command ID, got %s and %s", first.Command.Id, second.Command.Id)
	}
	if !second.Deduplicated {
		t.Fatalf("expected second create to be deduplicated")
	}
}

func newTestServer(t *testing.T) (*Server, func()) {
	t.Helper()
	dsn, cleanupDB := mustCreateTestDatabase(t)

	st, err := store.New(dsn)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := store.ApplyMigrationsFromDir(ctx, st.DB(), migrationsDir(t)); err != nil {
		st.Close()
		cleanupDB()
		t.Fatalf("apply migrations: %v", err)
	}
	for _, role := range []string{"viewer", "operator", "admin"} {
		if err := st.EnsureRole(ctx, role); err != nil {
			st.Close()
			cleanupDB()
			t.Fatalf("ensure role %s: %v", role, err)
		}
	}
	if err := st.EnsureOperator(ctx, "dev-admin", "Development Admin"); err != nil {
		st.Close()
		cleanupDB()
		t.Fatalf("ensure dev operator: %v", err)
	}
	if err := st.EnsureRoleBinding(ctx, "dev-admin", "admin"); err != nil {
		st.Close()
		cleanupDB()
		t.Fatalf("ensure dev role binding: %v", err)
	}

	srv := New(st, "dev-token", slog.Default())
	cleanup := func() {
		_ = st.Close()
		cleanupDB()
	}
	return srv, cleanup
}

func withBearer(ctx context.Context, token string) context.Context {
	return metadata.NewIncomingContext(ctx, metadata.Pairs("authorization", "Bearer "+token))
}

func mustCreateTestDatabase(t *testing.T) (string, func()) {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = os.Getenv("DATABASE_URL")
	}
	if base == "" {
		t.Skip("TEST_DATABASE_URL or DATABASE_URL not set")
	}

	adminURL, dbName, err := deriveAdminDSN(base)
	if err != nil {
		t.Fatalf("derive admin dsn: %v", err)
	}

	adminDB, err := sql.Open("pgx", adminURL)
	if err != nil {
		t.Fatalf("open admin db: %v", err)
	}

	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
	testDBName := fmt.Sprintf("remote_controller_grpc_test_%d_%d", time.Now().UnixNano(), rnd.Intn(10000))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, testDBName)); err != nil {
		_ = adminDB.Close()
		t.Fatalf("create temp database: %v", err)
	}

	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s'`, testDBName))
		_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, testDBName))
		_ = adminDB.Close()
	}

	testURL, err := replaceDBName(base, dbName, testDBName)
	if err != nil {
		cleanup()
		t.Fatalf("replace database name: %v", err)
	}
	return testURL, cleanup
}

func deriveAdminDSN(dsn string) (adminDSN string, dbName string, err error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", "", err
	}
	path := strings.TrimPrefix(u.Path, "/")
	if path == "" {
		path = "postgres"
	}
	admin, err := replaceDBName(dsn, path, "postgres")
	if err != nil {
		return "", "", err
	}
	return admin, path, nil
}

func replaceDBName(dsn, _ string, newName string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	u.Path = "/" + newName
	return u.String(), nil
}

func migrationsDir(t *testing.T) string {
	t.Helper()
	return filepath.Clean(filepath.Join("..", "..", "migrations"))
}
