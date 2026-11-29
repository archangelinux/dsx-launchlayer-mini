package store

// lifecycle state of an instance
// deleted instances have no row
type Status string

const (
	StatusPending      Status = "Pending"
	StatusProvisioning Status = "Provisioning"
	StatusReady        Status = "Ready"
	StatusFailed       Status = "Failed"
	StatusDeleting     Status = "Deleting"
	StatusFlagged      Status = "Flagged"
)
