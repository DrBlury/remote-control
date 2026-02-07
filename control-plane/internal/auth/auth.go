package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type ctxKey string

const operatorCtxKey ctxKey = "operator"

type Operator struct {
	ID    string
	Roles []string
}

type RoleStore interface {
	EnsureOperator(ctx context.Context, operatorID, displayName string) error
	ListRolesForOperator(ctx context.Context, operatorID string) ([]string, error)
}

type Config struct {
	DevToken     string
	OIDCIssuer   string
	OIDCAudience string
}

type Authenticator struct {
	devToken string
	store    RoleStore

	oidcVerifier *oidc.IDTokenVerifier
}

func New(devToken string, store RoleStore) *Authenticator {
	return &Authenticator{devToken: devToken, store: store}
}

func NewWithConfig(ctx context.Context, cfg Config, store RoleStore) (*Authenticator, error) {
	auth := &Authenticator{
		devToken: cfg.DevToken,
		store:    store,
	}
	if cfg.OIDCIssuer == "" {
		return auth, nil
	}

	provider, err := oidc.NewProvider(ctx, cfg.OIDCIssuer)
	if err != nil {
		return nil, fmt.Errorf("initialize OIDC provider: %w", err)
	}
	if cfg.OIDCAudience == "" {
		return nil, fmt.Errorf("OIDC audience is required when OIDC issuer is configured")
	}

	auth.oidcVerifier = provider.Verifier(&oidc.Config{
		ClientID: cfg.OIDCAudience,
	})
	return auth, nil
}

func (a *Authenticator) RequireOperator(ctx context.Context) (Operator, error) {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return Operator{}, status.Error(codes.Unauthenticated, "missing metadata")
	}

	authHeader := first(md.Get("authorization"))
	if authHeader == "" {
		return Operator{}, status.Error(codes.Unauthenticated, "missing authorization header")
	}
	if !strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		return Operator{}, status.Error(codes.Unauthenticated, "authorization must be bearer token")
	}
	token := strings.TrimSpace(authHeader[len("Bearer "):])
	if token == "" {
		return Operator{}, status.Error(codes.Unauthenticated, "empty bearer token")
	}

	operatorID, displayName, err := a.resolveToken(ctx, token)
	if err != nil {
		return Operator{}, status.Error(codes.Unauthenticated, err.Error())
	}

	if err := a.store.EnsureOperator(ctx, operatorID, displayName); err != nil {
		return Operator{}, status.Errorf(codes.Internal, "ensure operator: %v", err)
	}
	roles, err := a.store.ListRolesForOperator(ctx, operatorID)
	if err != nil {
		return Operator{}, status.Errorf(codes.Internal, "list operator roles: %v", err)
	}
	if len(roles) == 0 && token == a.devToken {
		roles = []string{"admin"}
	}
	if len(roles) == 0 {
		return Operator{}, status.Error(codes.PermissionDenied, "operator has no roles")
	}

	op := Operator{ID: operatorID, Roles: roles}
	return op, nil
}

func (a *Authenticator) resolveToken(ctx context.Context, token string) (operatorID string, displayName string, err error) {
	if a.devToken != "" && token == a.devToken {
		return "dev-admin", "Development Admin", nil
	}
	if strings.HasPrefix(token, "operator:") {
		value := strings.TrimPrefix(token, "operator:")
		if value == "" {
			return "", "", errors.New("invalid operator token")
		}
		return value, value, nil
	}

	if a.oidcVerifier != nil {
		idToken, err := a.oidcVerifier.Verify(ctx, token)
		if err != nil {
			return "", "", fmt.Errorf("invalid OIDC token")
		}
		var claims struct {
			Subject           string `json:"sub"`
			Name              string `json:"name"`
			Email             string `json:"email"`
			PreferredUsername string `json:"preferred_username"`
		}
		if err := idToken.Claims(&claims); err != nil {
			return "", "", fmt.Errorf("parse OIDC claims")
		}
		operatorID = strings.TrimSpace(claims.Subject)
		if operatorID == "" {
			operatorID = strings.TrimSpace(claims.Email)
		}
		if operatorID == "" {
			operatorID = strings.TrimSpace(claims.PreferredUsername)
		}
		if operatorID == "" {
			return "", "", fmt.Errorf("OIDC token missing subject")
		}

		displayName = strings.TrimSpace(claims.Name)
		if displayName == "" {
			displayName = strings.TrimSpace(claims.Email)
		}
		if displayName == "" {
			displayName = operatorID
		}
		return operatorID, displayName, nil
	}

	return "", "", fmt.Errorf("invalid token")
}

func WithOperator(ctx context.Context, op Operator) context.Context {
	return context.WithValue(ctx, operatorCtxKey, op)
}

func OperatorFromContext(ctx context.Context) (Operator, bool) {
	op, ok := ctx.Value(operatorCtxKey).(Operator)
	return op, ok
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
