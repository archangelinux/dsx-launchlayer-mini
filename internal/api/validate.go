package api

import (
	"strings"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

var instanceTypes = map[store.ProvType][]string{
	store.BareMetal: {"bm-gpu-8x"},
	store.VM:        {"vm-small", "vm-medium"},
}

func validate(req CreateRequest) *APIError {
	if req.Label == "" {
		return &APIError{Code: "invalid_argument", Field: "label",
			Message: "label is required"}
	}
	if req.OSProfile == "" {
		return &APIError{Code: "invalid_argument", Field: "os_profile",
			Message: "os_profile is required"}
	}
	allowed, ok := instanceTypes[req.ProvType]
	if !ok {
		return &APIError{Code: "invalid_argument", Field: "prov_type",
			Message: "prov_type must be bare_metal or vm; you sent " + string(req.ProvType)}
	}
	for _, t := range allowed {
		if req.InstanceType == t {
			return nil
		}
	}
	return &APIError{Code: "invalid_argument", Field: "instance_type",
		Message: "instance_type for " + string(req.ProvType) + " must be one of " + strings.Join(allowed, ", ") + "; you sent " + req.InstanceType}
}
