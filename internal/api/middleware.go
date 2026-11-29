package api

import (
	"context"
	"net/http"
)

type ctxKey string

const orgKey ctxKey = "org"

// uses the X-Org-ID header, will later be replaced with OAuth2 token
func withOrg(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org := r.Header.Get("X-Org-ID")
		if org == "" {
			writeError(w, 401, APIError{Code: "unauthenticated", Message: "X-Org-ID header is required"})
			return
		}
		ctx := context.WithValue(r.Context(), orgKey, org) //req.org = org
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func orgFrom(r *http.Request) string {
	org, _ := r.Context().Value(orgKey).(string)
	return org
}
