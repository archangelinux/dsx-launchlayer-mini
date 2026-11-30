package api

import (
	"net/http"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

func NewRouter(h *Handler, verifier TokenVerifier, orgs store.OrganizationStore, audit store.AuditStore) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/plans", h.plan)
	mux.HandleFunc("POST /v1/instances", h.create)
	mux.HandleFunc("GET /v1/instances", h.list)
	mux.HandleFunc("GET /v1/instances/{id}", h.get)
	mux.HandleFunc("DELETE /v1/instances/{id}", h.delete)
	mux.HandleFunc("POST /v1/instances/{id}/reboot", h.reboot)
	mux.HandleFunc("GET /v1/instances/{id}/console", h.console)
	mux.HandleFunc("GET /v1/operations/{id}", h.getOperation)
	return withRequestID(withOrg(verifier, orgs, withAudit(audit, mux)))
}
