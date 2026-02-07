package rbac

import (
	"testing"

	"github.com/drblury/remote-controller/control-plane/internal/auth"
)

func TestRequireAnyRoleAllowsExpectedRole(t *testing.T) {
	op := auth.Operator{ID: "alice", Roles: []string{"viewer", "operator"}}
	if err := RequireAnyRole(op, "admin", "operator"); err != nil {
		t.Fatalf("expected role check to pass: %v", err)
	}
}

func TestRequireAnyRoleDeniesMissingRole(t *testing.T) {
	op := auth.Operator{ID: "bob", Roles: []string{"viewer"}}
	if err := RequireAnyRole(op, "admin"); err == nil {
		t.Fatalf("expected role check to fail")
	}
}
