package store

// Status is the lifecycle state of an instance. Deleted instances have no row.
type Status string

const (
	StatusPending      Status = "Pending"
	StatusProvisioning Status = "Provisioning"
	StatusReady        Status = "Ready"
	StatusFailed       Status = "Failed"
	StatusDeleting     Status = "Deleting"
	StatusFlagged      Status = "Flagged"
)
