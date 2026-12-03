package auth

import (
	"context"
	"net/http"
	"strings"
)

type contextKey struct{}

// WithClaims returns a child context carrying the authenticated JWT claims.
func WithClaims(ctx context.Context, claims Claims) context.Context {
	return context.WithValue(ctx, contextKey{}, claims)
}

// ClaimsFromContext extracts the authenticated JWT claims from ctx.
func ClaimsFromContext(ctx context.Context) (Claims, bool) {
	claims, ok := ctx.Value(contextKey{}).(Claims)
	return claims, ok
}

// Middleware validates Bearer access JWTs and enforces RBAC roles.
type Middleware struct {
	svc *Service
}

// NewMiddleware creates an auth Middleware backed by svc.
func NewMiddleware(svc *Service) *Middleware {
	return &Middleware{svc: svc}
}

// Authenticate parses the Authorization Bearer JWT and injects Claims into the request context.
func (m *Middleware) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(authHeader, "Bearer ") {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid authorization header"})
			return
		}
		tokenStr := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		claims, err := m.svc.ParseAccessToken(tokenStr)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired token"})
			return
		}
		invalid, err := m.svc.IsUserTokenInvalid(r.Context(), claims)
		if err != nil || invalid {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "token has been revoked"})
			return
		}

		ctx := WithClaims(r.Context(), claims)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireRole is a method wrapper around the package-level RequireRole middleware.
func (m *Middleware) RequireRole(roles ...string) func(http.Handler) http.Handler {
	return RequireRole(roles...)
}

// RequireRole enforces that the authenticated user in context has one of the allowed roles.
func RequireRole(roles ...string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		allowed[r] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, ok := ClaimsFromContext(r.Context())
			if !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			if _, ok := allowed[claims.Role]; !ok {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
