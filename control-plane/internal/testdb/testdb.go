// Package testdb creates isolated, migrated PostgreSQL databases for
// integration tests. Tests are skipped unless TEST_DATABASE_URL (or
// DATABASE_URL) points at a reachable server.
package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/drblury/remote-controller/control-plane/internal/store"
	"github.com/google/uuid"
)

// New returns a store backed by a fresh database with migrations applied and
// the standard roles created. The database is dropped when the test ends.
func New(t *testing.T) *store.Store {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		base = os.Getenv("DATABASE_URL")
	}
	if base == "" {
		t.Skip("TEST_DATABASE_URL or DATABASE_URL not set")
	}

	adminURL, err := withDatabase(base, "postgres")
	if err != nil {
		t.Fatalf("derive admin dsn: %v", err)
	}
	adminDB, err := sql.Open("pgx", adminURL)
	if err != nil {
		t.Fatalf("open admin db: %v", err)
	}
	name := "remote_controller_test_" + uuid.NewString()[:8] + fmt.Sprintf("_%d", time.Now().UnixNano()%1_000_000)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, name)); err != nil {
		_ = adminDB.Close()
		t.Fatalf("create test database: %v", err)
	}

	testURL, err := withDatabase(base, name)
	if err != nil {
		t.Fatalf("derive test dsn: %v", err)
	}
	st, err := store.New(testURL)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s'`, name))
		_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, name))
		_ = adminDB.Close()
	})

	if err := store.ApplyMigrationsFromDir(ctx, st.DB(), MigrationsDir()); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	for _, role := range []string{"viewer", "operator", "admin"} {
		if err := st.EnsureRole(ctx, role); err != nil {
			t.Fatalf("ensure role %s: %v", role, err)
		}
	}
	return st
}

// MigrationsDir returns the absolute path of control-plane/migrations.
func MigrationsDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "migrations")
}

func withDatabase(dsn, name string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}
