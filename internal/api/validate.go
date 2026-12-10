package api

import (
	"fmt"
	"strings"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

// a join script is a few kilobytes; the limit keeps user_data from becoming a file upload
// it sits under the 64 KiB the audit middleware copies, so an oversized value is refused by name rather than truncated
const maxUserData = 32 * 1024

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
	if len(req.UserData) > maxUserData {
		return &APIError{Code: "invalid_argument", Field: "user_data",
			Message: fmt.Sprintf("user_data must be at most %d bytes; you sent %d", maxUserData, len(req.UserData))}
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
