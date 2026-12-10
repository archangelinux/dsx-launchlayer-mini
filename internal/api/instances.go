package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

type CreateRequest struct {
	Label        string         `json:"label"`
	ProvType     store.ProvType `json:"prov_type"`
	InstanceType string         `json:"instance_type"`
	OSProfile    string         `json:"os_profile"`
	// cloud-init the machine runs at first boot; a Cluster API provider sends the node's join script here
	UserData string `json:"user_data,omitempty"`
}

type Handler struct {
	store store.InstanceStore
	ops   store.OperationStore
	plans store.PlanStore
}

func NewHandler(s store.InstanceStore, ops store.OperationStore, plans store.PlanStore) *Handler {
	return &Handler{store: s, ops: ops, plans: plans}
}

// a create body is either the request itself or a plan id from POST /v1/plans
type createBody struct {
	CreateRequest
	PlanID string `json:"plan_id"`
}

// an instance together with the operation that is provisioning or changing it
type instanceResponse struct {
	store.Instance
	OperationID string `json:"operation_id,omitempty"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var body createBody
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, 400, APIError{Code: "invalid_argument", Message: err.Error()})
		return
	}
	req := body.CreateRequest
	if body.PlanID != "" {
		plan, err := h.plans.GetPlan(r.Context(), orgFrom(r), body.PlanID)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, 404, APIError{Code: "not_found", Field: "plan_id", Message: "plan not found or expired; call POST /v1/plans again"})
			return
		}
		if err != nil {
			writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
			return
		}
		json.Unmarshal(plan.Request, &req)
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
		ID:             store.NewID(),
		OrgID:          org,
		Label:          req.Label,
		ProvType:       req.ProvType,
		InstanceType:   req.InstanceType,
		OSProfile:      req.OSProfile,
		UserData:       req.UserData,
		Status:         store.StatusPending,
		IdempotencyKey: key,
	}

	created, op, err := h.store.CreateInstance(r.Context(), in)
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
		writeError(w, 403, APIError{Code: "quota_exceeded", Message: string(req.ProvType) + " quota reached for this organization"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 202, instanceResponse{Instance: created, OperationID: op.ID})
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

// a delete is an operation: the row stays, marked Deleting, until the engine has released everything
func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	h.startOperation(w, r, store.OpDelete)
}

func (h *Handler) reboot(w http.ResponseWriter, r *http.Request) {
	h.startOperation(w, r, store.OpReboot)
}

func (h *Handler) console(w http.ResponseWriter, r *http.Request) {
	in, err := h.store.GetInstance(r.Context(), orgFrom(r), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, APIError{Code: "not_found", Message: "instance not found"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	if in.ConsoleURL == "" {
		writeError(w, 409, APIError{Code: "not_ready", Message: "instance has no console yet; its status is " + string(in.Status)})
		return
	}
	writeJSON(w, 200, map[string]string{"serial_console_url": in.ConsoleURL})
}
