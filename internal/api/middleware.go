package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

type ctxKey string

const orgKey ctxKey = "org"

// resolves the Authorization header to an organization, or explains why it cannot
func authenticate(ctx context.Context, verifier TokenVerifier, orgs store.OrganizationStore, header string) (store.Organization, *APIError) {
	raw, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || raw == "" {
		return store.Organization{}, &APIError{Code: "unauthenticated", Message: "Authorization: Bearer <token> header is required"}
	}
	clientID, err := verifier.ClientID(ctx, raw)
	if err != nil {
		return store.Organization{}, &APIError{Code: "unauthenticated", Message: "invalid token: " + err.Error()}
	}
	org, err := orgs.GetOrgByClientID(ctx, clientID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Organization{}, &APIError{Code: "unauthenticated", Message: "no organization for client " + clientID}
	}
	if err != nil {
		return store.Organization{}, &APIError{Code: "internal", Message: err.Error()}
	}
	return org, nil
}

// maps an APIError code to its HTTP status
func statusFor(e *APIError) int {
	if e.Code == "internal" {
		return 500
	}
	return 401
}

// authenticates the request and stores the organization ID in the context
func withOrg(verifier TokenVerifier, orgs store.OrganizationStore, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, e := authenticate(r.Context(), verifier, orgs, r.Header.Get("Authorization"))
		if e != nil {
			writeError(w, statusFor(e), *e)
			return
		}
		ctx := context.WithValue(r.Context(), orgKey, org.ID) //req.org = org
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func orgFrom(r *http.Request) string {
	org, _ := r.Context().Value(orgKey).(string)
	return org
}
