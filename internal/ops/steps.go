package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/kubevirt"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/clients/nico"
	"github.com/archangelinux/dsx-launchlayer-mini/internal/store"
)

// the NICo operations the reconciler uses; *nico.Client satisfies it
type BareMetal interface {
	EnsureVPC(ctx context.Context, req nico.CreateVPCRequest) (nico.VPC, error)
	CreateInstance(ctx context.Context, req nico.CreateInstanceRequest) (nico.Instance, error)
	GetInstance(ctx context.Context, id string) (nico.Instance, error)
	DeleteInstance(ctx context.Context, id string) error
	RebootInstance(ctx context.Context, id string) error
}

// the KubeVirt operations the reconciler uses; *kubevirt.Client satisfies it
type VirtualMachines interface {
	EnsureNamespace(ctx context.Context, name string) error
	CreateVM(ctx context.Context, spec kubevirt.VMSpec) error
	GetVM(ctx context.Context, namespace, name string) (kubevirt.Status, error)
	DeleteVM(ctx context.Context, namespace, name string) error
	RestartVM(ctx context.Context, namespace, name string) error
}

// ids the dev stack assigned, read from .env
type Config struct {
	VMImages         map[string]string // our os_profile -> container disk image
	VMMemory         map[string]string // our instance_type -> guest memory, e.g. 512Mi
	SiteID           string
	VPCID            string            // when set, every instance uses this VPC and nothing is created
	SubnetID         string            // when set, instances attach to this subnet; otherwise NICo picks with autoNetwork
	VPCType          string            // NICo networkVirtualizationType, FLAT for the dev stack
	InstanceTypes    map[string]string // our instance_type -> NICo instanceTypeId
	OperatingSystems map[string]string // our os_profile -> NICo operatingSystemId
	Poll             time.Duration     // how often the reconciler ticks
	ReadyTimeout     time.Duration     // how long an instance may stay Provisioning before it fails
}

// marks an error the reconciler should retry; NICo errors carry their own classification
var ErrRetry = errors.New("retryable")

func retryable(err error) bool {
	return nico.IsRetryable(err) || errors.Is(err, ErrRetry)
}

// what one look at the provider says about an instance
type observation struct {
	Ready   bool
	Gone    bool   // the provider no longer has it
	Failed  string // the provider reports it broken, with the reason
	IP      string
	Console string
}

// the provider calls for one prov_type; the reconcile logic is the same for both
type backend interface {
	// idempotent; records provider ids on in as they are assigned, even when it then fails
	create(ctx context.Context, org store.Organization, in *store.Instance) error
	observe(ctx context.Context, org store.Organization, in store.Instance) (observation, error)
	// idempotent; an instance the provider no longer has counts as released
	release(ctx context.Context, org store.Organization, in store.Instance) error
	reboot(ctx context.Context, org store.Organization, in store.Instance) error
}

type bareMetal struct {
	nico   BareMetal
	config Config
}

func (b bareMetal) create(ctx context.Context, org store.Organization, in *store.Instance) error {
	if in.NICoVPCID == "" {
		if b.config.VPCID != "" {
			in.NICoVPCID = b.config.VPCID
		} else {
			vpc, err := b.nico.EnsureVPC(ctx, nico.CreateVPCRequest{
				Name: org.ID, SiteID: b.config.SiteID, NetworkVirtualizationType: b.config.VPCType,
			})
			if err != nil {
				return err
			}
			in.NICoVPCID = vpc.ID
		}
	}
	if in.NICoInstanceID != "" {
		return nil
	}
	typeID, ok := b.config.InstanceTypes[in.InstanceType]
	if !ok {
		return fmt.Errorf("no NICo instance type configured for %q", in.InstanceType)
	}
	osID, ok := b.config.OperatingSystems[in.OSProfile]
	if !ok {
		return fmt.Errorf("no NICo operating system configured for %q", in.OSProfile)
	}
	req := nico.CreateInstanceRequest{
		Name: in.ID, TenantID: org.NICoTenantID, VPCID: in.NICoVPCID,
		InstanceTypeID: typeID, OperatingSystemID: osID, UserData: in.UserData,
	}
	if b.config.SubnetID != "" {
		req.Interfaces = []nico.InterfaceRequest{{SubnetID: b.config.SubnetID}}
	} else {
		req.AutoNetwork = true
	}
	created, err := b.nico.CreateInstance(ctx, req)
	if err != nil {
		return err
	}
	in.NICoInstanceID = created.ID
	return nil
}

func (b bareMetal) observe(ctx context.Context, _ store.Organization, in store.Instance) (observation, error) {
	if in.NICoInstanceID == "" {
		return observation{Gone: true}, nil
	}
	cur, err := b.nico.GetInstance(ctx, in.NICoInstanceID)
	if nico.IsNotFound(err) {
		return observation{Gone: true}, nil
	}
	if err != nil {
		return observation{}, err
	}
	switch cur.Status {
	case nico.InstanceReady:
		return observation{Ready: true, IP: cur.IP(), Console: cur.SerialConsoleURL}, nil
	case nico.InstanceError:
		return observation{Failed: "NICo reports instance " + in.NICoInstanceID + " in Error"}, nil
	}
	return observation{}, nil
}

func (b bareMetal) release(ctx context.Context, _ store.Organization, in store.Instance) error {
	if in.NICoInstanceID == "" {
		return nil
	}
	return b.nico.DeleteInstance(ctx, in.NICoInstanceID)
}

func (b bareMetal) reboot(ctx context.Context, _ store.Organization, in store.Instance) error {
	if in.NICoInstanceID == "" {
		return fmt.Errorf("instance %s has no NICo instance to reboot", in.ID)
	}
	return b.nico.RebootInstance(ctx, in.NICoInstanceID)
}

// the vm backend mirrors bare metal with the namespace in place of the VPC
type virtualMachines struct {
	vms    VirtualMachines
	config Config
}

func (v virtualMachines) create(ctx context.Context, org store.Organization, in *store.Instance) error {
	image, ok := v.config.VMImages[in.OSProfile]
	if !ok {
		return fmt.Errorf("no VM image configured for os_profile %q", in.OSProfile)
	}
	memory, ok := v.config.VMMemory[in.InstanceType]
	if !ok {
		return fmt.Errorf("no VM size configured for instance_type %q", in.InstanceType)
	}
	ns := kubevirt.NamespaceFor(org.ID)
	if err := v.vms.EnsureNamespace(ctx, ns); err != nil {
		return err
	}
	return v.vms.CreateVM(ctx, kubevirt.VMSpec{Namespace: ns, Name: in.ID, Image: image, Memory: memory, UserData: in.UserData})
}

func (v virtualMachines) observe(ctx context.Context, org store.Organization, in store.Instance) (observation, error) {
	ns := kubevirt.NamespaceFor(org.ID)
	st, err := v.vms.GetVM(ctx, ns, in.ID)
	if err != nil {
		return observation{}, err
	}
	if !st.Exists {
		return observation{Gone: true}, nil
	}
	if st.Ready {
		return observation{Ready: true, IP: st.IP, Console: "virtctl console -n " + ns + " " + in.ID}, nil
	}
	return observation{}, nil
}

func (v virtualMachines) release(ctx context.Context, org store.Organization, in store.Instance) error {
	return v.vms.DeleteVM(ctx, kubevirt.NamespaceFor(org.ID), in.ID)
}

func (v virtualMachines) reboot(ctx context.Context, org store.Organization, in store.Instance) error {
	return v.vms.RestartVM(ctx, kubevirt.NamespaceFor(org.ID), in.ID)
}

// stands in for KubeVirt when no cluster is configured: creates fail with the reason, deletes have nothing to release
type noCluster struct{}

var errNoCluster = errors.New("vm instances are not available: no Kubernetes cluster with KubeVirt is configured")

func (noCluster) create(context.Context, store.Organization, *store.Instance) error {
	return errNoCluster
}
func (noCluster) observe(context.Context, store.Organization, store.Instance) (observation, error) {
	return observation{Gone: true}, nil
}
func (noCluster) release(context.Context, store.Organization, store.Instance) error { return nil }
func (noCluster) reboot(context.Context, store.Organization, store.Instance) error {
	return errNoCluster
}
