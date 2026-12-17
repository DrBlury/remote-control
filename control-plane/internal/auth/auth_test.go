package auth

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeRoleStore struct {
	roles map[string][]string
}

func (f *fakeRoleStore) EnsureOperator(context.Context, string, string) error { return nil }

func (f *fakeRoleStore) ListRolesForOperator(_ context.Context, operatorID string) ([]string, error) {
	return f.roles[operatorID], nil
}

func TestOperatorImpersonationTokensRejectedUnlessEnabled(t *testing.T) {
	st := &fakeRoleStore{roles: map[string][]string{"dev-admin": {"admin"}}}
	a, err := NewWithConfig(context.Background(), Config{DevToken: "secret-dev-token"}, st)
	if err != nil {
		t.Fatalf("new authenticator: %v", err)
	}
	_, err = a.Authenticate(context.Background(), "Bearer operator:dev-admin")
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected unauthenticated for impersonation token, got %v", err)
	}

	dev := New("secret-dev-token", st)
	op, err := dev.Authenticate(context.Background(), "Bearer operator:dev-admin")
	if err != nil {
		t.Fatalf("dev authenticator should accept impersonation tokens: %v", err)
	}
	if op.ID != "dev-admin" {
		t.Fatalf("unexpected operator %q", op.ID)
	}
}

func TestStaticTokensResolveOperator(t *testing.T) {
	st := &fakeRoleStore{roles: map[string][]string{"alice": {"viewer"}}}
	a, err := NewWithConfig(context.Background(), Config{StaticTokens: []StaticToken{{OperatorID: "alice", Roles: []string{"viewer"}, Token: "alice-token-0123456789"}}}, st)
	if err != nil {
		t.Fatalf("new authenticator: %v", err)
	}
	op, err := a.Authenticate(context.Background(), "Bearer alice-token-0123456789")
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if op.ID != "alice" || len(op.Roles) != 1 || op.Roles[0] != "viewer" {
		t.Fatalf("unexpected operator %+v", op)
	}
	if _, err := a.Authenticate(context.Background(), "Bearer wrong-token"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected unauthenticated for wrong token, got %v", err)
	}
	if _, err := a.Authenticate(context.Background(), "Basic abc"); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected unauthenticated for non-bearer scheme, got %v", err)
	}
}

func TestParseStaticTokens(t *testing.T) {
	tokens, err := ParseStaticTokens(strings.NewReader(`
# comment
alice:viewer:alice-token-0123456789
bob:operator, admin :bob-token-0123456789:with-colon
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(tokens) != 2 {
		t.Fatalf("expected 2 tokens, got %d", len(tokens))
	}
	if tokens[1].Token != "bob-token-0123456789:with-colon" || len(tokens[1].Roles) != 2 {
		t.Fatalf("unexpected second token %+v", tokens[1])
	}

	for _, bad := range []string{
		"alice:viewer",
		"alice:superuser:alice-token-0123456789",
		"alice:viewer:short",
		":viewer:alice-token-0123456789",
		"alice::alice-token-0123456789",
		"a:viewer:dup-token-0123456789\nb:viewer:dup-token-0123456789",
	} {
		if _, err := ParseStaticTokens(strings.NewReader(bad)); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}
