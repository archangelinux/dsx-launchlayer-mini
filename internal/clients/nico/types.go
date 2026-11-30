package nico

// JSON tags match NICo's field names

type Machine struct {
	ID             string `json:"id"`
	Status         string `json:"status"`
	InstanceTypeID string `json:"instanceTypeId"`
}

type VPC struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	SiteID string `json:"siteId"`
	Status string `json:"status"`
}

type Interface struct {
	IPAddresses []string `json:"ipAddresses"`
	Status      string   `json:"status"`
}

type Instance struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Status           string      `json:"status"`
	MachineID        string      `json:"machineId"`
	VPCID            string      `json:"vpcId"`
	SerialConsoleURL string      `json:"serialConsoleUrl"`
	Interfaces       []Interface `json:"interfaces"`
}

// instance statuses NICo reports
const (
	InstanceReady       = "Ready"
	InstanceError       = "Error"
	InstanceTerminating = "Terminating"
)

type CreateVPCRequest struct {
	Name                      string `json:"name"`
	SiteID                    string `json:"siteId"`
	NetworkVirtualizationType string `json:"networkVirtualizationType,omitempty"`
}

// one network attachment; exactly one of the ids is set
type InterfaceRequest struct {
	SubnetID    string `json:"subnetId,omitempty"`
	VPCPrefixID string `json:"vpcPrefixId,omitempty"`
	VPCID       string `json:"vpcId,omitempty"`
}

// either Interfaces or AutoNetwork is set; a FLAT VPC on the dev stack takes AutoNetwork, nico-sim needs a subnet
type CreateInstanceRequest struct {
	Name              string             `json:"name"`
	TenantID          string             `json:"tenantId"`
	VPCID             string             `json:"vpcId"`
	InstanceTypeID    string             `json:"instanceTypeId"`
	OperatingSystemID string             `json:"operatingSystemId"`
	UserData          string             `json:"userData,omitempty"`
	Interfaces        []InterfaceRequest `json:"interfaces,omitempty"`
	AutoNetwork       bool               `json:"autoNetwork,omitempty"`
}

// body of a PATCH /instance/{id} that reboots the machine
type rebootRequest struct {
	TriggerReboot bool `json:"triggerReboot"`
}

// error body NICo returns on every non-2xx response
type apiError struct {
	Source    string `json:"source"`
	Message   string `json:"message"`
	Retryable *bool  `json:"retryable"`
}
