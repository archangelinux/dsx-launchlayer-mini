package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

type CreateRequest struct {
	Label        string `json:"label"`
	ProvType     string `json:"prov_type"`
	InstanceType string `json:"instance_type"`
	OSProfile    string `json:"os_profile"`
}

type Handler struct{ store store.InstanceStore }

func NewHandler(s store.InstanceStore) *Handler {
	return &Handler{store: s}
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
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
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeError(w, 400, APIError{Code: "invalid_argument", Field: "Idempotency-Key", Message: "Idempotency-Key header is required"})
		return
	}

	in := store.Instance{
		ID:             newID(),
		OrgID:          org,
		Label:          req.Label,
		ProvType:       req.ProvType,
		InstanceType:   req.InstanceType,
		OSProfile:      req.OSProfile,
		Status:         store.StatusPending,
		IdempotencyKey: key,
	}

	created, err := h.store.CreateInstance(r.Context(), in)
	if errors.Is(err, store.ErrDuplicateKey) {
		existing, err := h.store.GetInstanceByKey(r.Context(), org, key)
		if err != nil {
			writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
			return
		}
		writeJSON(w, 200, existing)
		return
	}
	if errors.Is(err, store.ErrQuotaExceeded) {
		writeError(w, 403, APIError{Code: "quota_exceeded", Message: req.ProvType + " quota reached for this organization"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 202, created)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	in, err := h.store.GetInstance(r.Context(), orgFrom(r), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, APIError{Code: "not_found", Message: "instance not found"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 200, in)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListInstances(r.Context(), orgFrom(r))
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"instances": items})
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	err := h.store.DeleteInstance(r.Context(), orgFrom(r), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, APIError{Code: "not_found", Message: "instance not found"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	w.WriteHeader(204)
}
