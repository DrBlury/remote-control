package rbac

import (
	"strings"

	"github.com/drblury/remote-controller/control-plane/internal/auth"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func RequireAnyRole(op auth.Operator, allowed ...string) error {
	set := make(map[string]struct{}, len(op.Roles))
	for _, role := range op.Roles {
		set[strings.ToLower(role)] = struct{}{}
	}

	for _, role := range allowed {
		if _, ok := set[strings.ToLower(role)]; ok {
			return nil
		}
	}
	return status.Error(codes.PermissionDenied, "operator role is not allowed")
}
