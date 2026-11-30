package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

const planTTL = 5 * time.Minute

// validates a create request and checks quota without creating anything
// the plan id it returns is what an agent passes to create_instance
func (h *Handler) plan(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, 400, APIError{Code: "invalid_argument", Message: err.Error()})
		return
	}
	if e := validate(req); e != nil {
		writeError(w, 400, *e)
		return
	}
	org := orgFrom(r)
	err := h.store.CheckQuota(r.Context(), org, req.ProvType)
	if errors.Is(err, store.ErrQuotaExceeded) {
		writeError(w, 403, APIError{Code: "quota_exceeded", Message: req.ProvType + " quota reached for this organization"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	raw, _ := json.Marshal(req)
	plan, err := h.plans.CreatePlan(r.Context(), store.Plan{
		ID: store.NewID(), OrgID: org, Request: raw, ExpiresAt: time.Now().Add(planTTL),
	})
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 201, plan)
}
