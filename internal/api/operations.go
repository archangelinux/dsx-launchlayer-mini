package api

import (
	"errors"
	"net/http"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

func (h *Handler) getOperation(w http.ResponseWriter, r *http.Request) {
	op, err := h.ops.GetOperation(r.Context(), orgFrom(r), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, APIError{Code: "not_found", Message: "operation not found"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 200, op)
}

// records an operation on an existing instance and answers 202; a repeat while one is active returns that one
func (h *Handler) startOperation(w http.ResponseWriter, r *http.Request, t store.OpType) {
	in, err := h.store.GetInstance(r.Context(), orgFrom(r), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, APIError{Code: "not_found", Message: "instance not found"})
		return
	}
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	if active, err := h.ops.FindActiveOperation(r.Context(), in.ID, t); err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	} else if active != nil {
		writeJSON(w, 202, instanceResponse{Instance: in, OperationID: active.ID})
		return
	}
	if t == store.OpReboot && in.Status != store.StatusReady {
		writeError(w, 409, APIError{Code: "not_ready", Message: "instance is " + string(in.Status) + "; only a Ready instance can be rebooted"})
		return
	}
	if t == store.OpDelete {
		if err := h.store.SetInstanceStatus(r.Context(), in.ID, store.StatusDeleting, ""); err != nil {
			writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
			return
		}
		in.Status = store.StatusDeleting
	}
	op, err := h.ops.CreateOperation(r.Context(), store.Operation{
		ID: store.NewID(), InstanceID: in.ID, OrgID: in.OrgID, Type: t,
	})
	if err != nil {
		writeError(w, 500, APIError{Code: "internal", Message: err.Error()})
		return
	}
	writeJSON(w, 202, instanceResponse{Instance: in, OperationID: op.ID})
}
