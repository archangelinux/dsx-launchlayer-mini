package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

type ctxKey string

const (
	orgKey       ctxKey = "org"
	requestIDKey ctxKey = "request-id"
)

// reads or creates X-Request-ID, echoes it in the response, and stores it in the context
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" {
			id = store.NewID()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

func requestIDFrom(r *http.Request) string {
	id, _ := r.Context().Value(requestIDKey).(string)
	return id
}

// captures the status code a handler wrote
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// records every mutating request after it completes, with the body it carried
// runs inside withOrg so the organization is known
func withAudit(audit store.AuditStore, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		r.Body = io.NopCloser(bytes.NewReader(body))
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		audit.WriteAudit(r.Context(), store.AuditEntry{
			ID: store.NewID(), OrgID: orgFrom(r), Method: r.Method, Path: r.URL.Path,
			Tool: r.Header.Get("X-Agent-Tool"), RequestID: requestIDFrom(r), Status: sw.status, Body: body,
		})
	})
}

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
