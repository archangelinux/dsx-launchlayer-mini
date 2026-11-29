package api

import "net/http"

func NewRouter(h *Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/instances", h.create)
	mux.HandleFunc("GET /v1/instances", h.list)
	mux.HandleFunc("GET /v1/instances/{id}", h.get)
	mux.HandleFunc("DELETE /v1/instances/{id}", h.delete)
	return withOrg(mux)
}
