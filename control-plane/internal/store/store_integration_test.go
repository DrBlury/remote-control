package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestApplyMigrationsFromDir(t *testing.T) {
	dsn := mustCreateTestDatabase(t)
	st, err := New(dsn)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := ApplyMigrationsFromDir(ctx, st.DB(), migrationsDir(t)); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	var regclass sql.NullString
	if err := st.DB().QueryRowContext(ctx, `SELECT to_regclass('public.commands')`).Scan(&regclass); err != nil {
		t.Fatalf("query table existence: %v", err)
	}
	if !regclass.Valid || regclass.String == "" {
		t.Fatalf("expected commands table to exist")
	}
}

func TestCreateCommandIdempotency(t *testing.T) {
	dsn := mustCreateTestDatabase(t)
	st, err := New(dsn)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := ApplyMigrationsFromDir(ctx, st.DB(), migrationsDir(t)); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if err := st.EnsureRole(ctx, "operator"); err != nil {
		t.Fatalf("ensure role: %v", err)
	}
	if err := st.EnsureOperator(ctx, "alice", "Alice"); err != nil {
		t.Fatalf("ensure operator: %v", err)
	}
	if err := st.EnsureRoleBinding(ctx, "alice", "operator"); err != nil {
		t.Fatalf("ensure role binding: %v", err)
	}

	specJSON, _ := json.Marshal(map[string]any{
		"executable": "/bin/echo",
		"args":       []string{"hello"},
	})

	cmd1, dedup1, err := st.CreateCommand(ctx, "same-key", "alice", specJSON)
	if err != nil {
		t.Fatalf("create command first: %v", err)
	}
	if dedup1 {
		t.Fatalf("first create should not be deduplicated")
	}

	cmd2, dedup2, err := st.CreateCommand(ctx, "same-key", "alice", specJSON)
	if err != nil {
		t.Fatalf("create command second: %v", err)
	}
	if !dedup2 {
		t.Fatalf("second create should be deduplicated")
	}
	if cmd1.ID != cmd2.ID {
		t.Fatalf("expected same command ID on dedup, got %s vs %s", cmd1.ID, cmd2.ID)
	}
}

func TestCompleteTargetIsCAS(t *testing.T) {
	dsn := mustCreateTestDatabase(t)
	st, err := New(dsn)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := ApplyMigrationsFromDir(ctx, st.DB(), migrationsDir(t)); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if err := st.EnsureRole(ctx, "operator"); err != nil {
		t.Fatalf("ensure role: %v", err)
	}
	if err := st.EnsureOperator(ctx, "bob", "Bob"); err != nil {
		t.Fatalf("ensure operator: %v", err)
	}
	if err := st.EnsureRoleBinding(ctx, "bob", "operator"); err != nil {
		t.Fatalf("ensure role binding: %v", err)
	}
	if err := st.UpsertAgent(ctx, AgentRecord{
		ID:           "agent-1",
		Fingerprint:  "fp-1",
		Hostname:     "host1",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "test",
		Labels:       map[string]string{"env": "test"},
	}); err != nil {
		t.Fatalf("upsert agent: %v", err)
	}

	specJSON, _ := json.Marshal(map[string]any{"executable": "/bin/echo", "args": []string{"ok"}})
	cmd, _, err := st.CreateCommand(ctx, "key-1", "bob", specJSON)
	if err != nil {
		t.Fatalf("create command: %v", err)
	}
	targets, err := st.CreateCommandTargets(ctx, cmd.ID, []string{"agent-1"})
	if err != nil {
		t.Fatalf("create targets: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("expected one target")
	}

	if _, err := st.MarkTargetRunning(ctx, targets[0].ID); err != nil {
		t.Fatalf("mark target running: %v", err)
	}

	exitCode := int32(0)
	changed, err := st.CompleteTarget(ctx, targets[0].ID, TargetStatusSucceeded, &exitCode, "")
	if err != nil {
		t.Fatalf("complete target first: %v", err)
	}
	if !changed {
		t.Fatalf("first completion should change state")
	}

	changed, err = st.CompleteTarget(ctx, targets[0].ID, TargetStatusFailed, nil, "duplicate")
	if err != nil {
		t.Fatalf("complete target second: %v", err)
	}
	if changed {
		t.Fatalf("second completion should be ignored by CAS")
	}

	target, err := st.GetTarget(ctx, targets[0].ID)
	if err != nil {
		t.Fatalf("get target: %v", err)
	}
	if target.Status != TargetStatusSucceeded {
		t.Fatalf("expected succeeded status, got %s", target.Status)
	}
}

func TestCommandStateMachineTransitions(t *testing.T) {
	dsn := mustCreateTestDatabase(t)
	st, err := New(dsn)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := ApplyMigrationsFromDir(ctx, st.DB(), migrationsDir(t)); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if err := st.EnsureRole(ctx, "operator"); err != nil {
		t.Fatalf("ensure role: %v", err)
	}
	if err := st.EnsureOperator(ctx, "eve", "Eve"); err != nil {
		t.Fatalf("ensure operator: %v", err)
	}
	if err := st.EnsureRoleBinding(ctx, "eve", "operator"); err != nil {
		t.Fatalf("ensure role binding: %v", err)
	}
	if err := st.UpsertAgent(ctx, AgentRecord{
		ID:           "agent-sm-1",
		Fingerprint:  "fp-sm-1",
		Hostname:     "host-sm-1",
		OS:           "linux",
		Arch:         "amd64",
		AgentVersion: "test",
		Labels:       map[string]string{"env": "test"},
	}); err != nil {
		t.Fatalf("upsert agent: %v", err)
	}

	specJSON, _ := json.Marshal(map[string]any{"executable": "/bin/echo", "args": []string{"sm"}})
	cmd, _, err := st.CreateCommand(ctx, "sm-key", "eve", specJSON)
	if err != nil {
		t.Fatalf("create command: %v", err)
	}

	targets, err := st.CreateCommandTargets(ctx, cmd.ID, []string{"agent-sm-1"})
	if err != nil {
		t.Fatalf("create command targets: %v", err)
	}
	if len(targets) != 1 {
		t.Fatalf("expected one target")
	}

	command, err := st.GetCommand(ctx, cmd.ID)
	if err != nil {
		t.Fatalf("get command: %v", err)
	}
	if command.Status != CommandStatusPending {
		t.Fatalf("expected pending after create, got %s", command.Status)
	}

	assigned, err := st.MarkTargetAssigned(ctx, targets[0].ID)
	if err != nil {
		t.Fatalf("mark assigned: %v", err)
	}
	if !assigned {
		t.Fatalf("expected target to transition to assigned")
	}
	command, err = st.GetCommand(ctx, cmd.ID)
	if err != nil {
		t.Fatalf("get command after assigned: %v", err)
	}
	if command.Status != CommandStatusRunning {
		t.Fatalf("expected running after assignment, got %s", command.Status)
	}

	exitCode := int32(2)
	completed, err := st.CompleteTarget(ctx, targets[0].ID, TargetStatusFailed, &exitCode, "failed")
	if err != nil {
		t.Fatalf("complete target: %v", err)
	}
	if !completed {
		t.Fatalf("expected completion to change target")
	}
	command, err = st.GetCommand(ctx, cmd.ID)
	if err != nil {
		t.Fatalf("get command after completion: %v", err)
	}
	if command.Status != CommandStatusFailed {
		t.Fatalf("expected failed after failed target, got %s", command.Status)
	}
}

func mustCreateTestDatabase(t *testing.T) string {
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
	testDBName := fmt.Sprintf("remote_controller_test_%d_%d", time.Now().UnixNano(), rnd.Intn(10000))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf(`CREATE DATABASE "%s"`, testDBName)); err != nil {
		adminDB.Close()
		t.Fatalf("create temp database: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s'`, testDBName))
		_, _ = adminDB.ExecContext(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s"`, testDBName))
		_ = adminDB.Close()
	})

	testURL, err := replaceDBName(base, dbName, testDBName)
	if err != nil {
		t.Fatalf("replace database name: %v", err)
	}
	return testURL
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

func replaceDBName(dsn, oldName, newName string) (string, error) {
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
