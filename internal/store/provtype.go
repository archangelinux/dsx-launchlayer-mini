package store

// how an instance is provisioned; each type has its own quota and its own steps
type ProvType string

const (
	BareMetal ProvType = "bare_metal"
	VM        ProvType = "vm"
)
