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

// the NICo operations the steps use; *nico.Client satisfies it
type BareMetal interface {
	EnsureVPC(ctx context.Context, req nico.CreateVPCRequest) (nico.VPC, error)
	CreateInstance(ctx context.Context, req nico.CreateInstanceRequest) (nico.Instance, error)
	GetInstance(ctx context.Context, id string) (nico.Instance, error)
	DeleteInstance(ctx context.Context, id string) error
	RebootInstance(ctx context.Context, id string) error
}

// the KubeVirt operations the vm steps use; *kubevirt.Client satisfies it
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
	VPCID            string            // when set, every instance uses this VPC and ensure_vpc creates nothing
	SubnetID         string            // when set, instances attach to this subnet; otherwise NICo picks with autoNetwork
	VPCType          string            // NICo networkVirtualizationType, FLAT for the dev stack
	InstanceTypes    map[string]string // our instance_type -> NICo instanceTypeId
	OperatingSystems map[string]string // our os_profile -> NICo operatingSystemId
	Poll             time.Duration     // how often wait_ready asks NICo
	ReadyTimeout     time.Duration     // how long wait_ready waits before giving up
}

// what a step receives besides the instance
type Env struct {
	Org   store.Organization
	Renew func(ctx context.Context) // extends the operation's lease during long waits
}

type Step struct {
	Name string
	Run  func(ctx context.Context, in *store.Instance, env Env) error
	Undo func(ctx context.Context, in *store.Instance, env Env) error
}

// marks an error the engine should retry; NICo errors carry their own classification
var ErrRetry = errors.New("retryable")

// the step bodies and the dependencies they need
type Steps struct {
	Instances store.InstanceStore
	NICo      BareMetal
	VMs       VirtualMachines // nil when no cluster is configured
	Config    Config
}

// the ordered steps for one operation; a delete runs the undo of a create
func (s *Steps) For(t store.OpType, provType store.ProvType) []Step {
	if provType == store.VM {
		return s.forVM(t)
	}
	switch t {
	case store.OpCreate:
		return []Step{
			{Name: "ensure_vpc", Run: s.ensureVPC},
			{Name: "create_instance", Run: s.createInstance, Undo: s.deleteInstance},
			{Name: "wait_ready", Run: s.waitReady},
		}
	case store.OpDelete:
		return []Step{
			{Name: "delete_instance", Run: s.deleteInstance},
			{Name: "remove_row", Run: s.removeRow},
		}
	case store.OpReboot:
		return []Step{{Name: "reboot", Run: s.reboot}}
	}
	return nil
}

func (s *Steps) ensureVPC(ctx context.Context, in *store.Instance, env Env) error {
	if err := s.Instances.SetInstanceStatus(ctx, in.ID, store.StatusProvisioning, ""); err != nil {
		return err
	}
	if in.NICoVPCID != "" {
		return nil
	}
	if s.Config.VPCID != "" {
		in.NICoVPCID = s.Config.VPCID
		return s.Instances.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL)
	}
	vpc, err := s.NICo.EnsureVPC(ctx, nico.CreateVPCRequest{
		Name: env.Org.ID, SiteID: s.Config.SiteID, NetworkVirtualizationType: s.Config.VPCType,
	})
	if err != nil {
		return err
	}
	in.NICoVPCID = vpc.ID
	return s.Instances.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL)
}

func (s *Steps) createInstance(ctx context.Context, in *store.Instance, env Env) error {
	if in.NICoInstanceID != "" {
		return nil
	}
	typeID, ok := s.Config.InstanceTypes[in.InstanceType]
	if !ok {
		return fmt.Errorf("no NICo instance type configured for %q", in.InstanceType)
	}
	osID, ok := s.Config.OperatingSystems[in.OSProfile]
	if !ok {
		return fmt.Errorf("no NICo operating system configured for %q", in.OSProfile)
	}
	req := nico.CreateInstanceRequest{
		Name: in.ID, TenantID: env.Org.NICoTenantID, VPCID: in.NICoVPCID,
		InstanceTypeID: typeID, OperatingSystemID: osID,
	}
	if s.Config.SubnetID != "" {
		req.Interfaces = []nico.InterfaceRequest{{SubnetID: s.Config.SubnetID}}
	} else {
		req.AutoNetwork = true
	}
	created, err := s.NICo.CreateInstance(ctx, req)
	if err != nil {
		return err
	}
	in.NICoInstanceID = created.ID
	return s.Instances.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL)
}

// polls NICo until the instance is Ready; Error is permanent, the timeout is permanent
func (s *Steps) waitReady(ctx context.Context, in *store.Instance, env Env) error {
	deadline := time.Now().Add(s.Config.ReadyTimeout)
	for {
		cur, err := s.NICo.GetInstance(ctx, in.NICoInstanceID)
		if err != nil {
			return err
		}
		switch cur.Status {
		case nico.InstanceReady:
			in.IP, in.ConsoleURL = cur.IP(), cur.SerialConsoleURL
			if err := s.Instances.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL); err != nil {
				return err
			}
			return s.Instances.SetInstanceStatus(ctx, in.ID, store.StatusReady, "")
		case nico.InstanceError:
			return fmt.Errorf("NICo reported instance %s in Error", in.NICoInstanceID)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("instance %s not Ready after %s (status %s)", in.NICoInstanceID, s.Config.ReadyTimeout, cur.Status)
		}
		if env.Renew != nil {
			env.Renew(ctx)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.Config.Poll):
		}
	}
}

// releases the NICo instance; safe to run twice because NICo answers 404 the second time
func (s *Steps) deleteInstance(ctx context.Context, in *store.Instance, env Env) error {
	if in.NICoInstanceID == "" {
		return nil
	}
	return s.NICo.DeleteInstance(ctx, in.NICoInstanceID)
}

func (s *Steps) removeRow(ctx context.Context, in *store.Instance, env Env) error {
	err := s.Instances.RemoveInstance(ctx, in.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

func (s *Steps) reboot(ctx context.Context, in *store.Instance, env Env) error {
	if in.NICoInstanceID == "" {
		return fmt.Errorf("instance %s has no NICo instance to reboot", in.ID)
	}
	return s.NICo.RebootInstance(ctx, in.NICoInstanceID)
}

// the vm steps mirror the bare-metal ones, with the namespace in place of the VPC
func (s *Steps) forVM(t store.OpType) []Step {
	if s.VMs == nil {
		if t == store.OpCreate {
			return []Step{{Name: "create_vm", Run: func(context.Context, *store.Instance, Env) error {
				return errors.New("vm instances are not available: no Kubernetes cluster with KubeVirt is configured")
			}}}
		}
		return []Step{{Name: "remove_row", Run: s.removeRow}}
	}
	switch t {
	case store.OpCreate:
		return []Step{
			{Name: "ensure_namespace", Run: s.ensureNamespace},
			{Name: "create_vm", Run: s.createVM, Undo: s.deleteVM},
			{Name: "wait_ready", Run: s.waitVMReady},
		}
	case store.OpDelete:
		return []Step{
			{Name: "delete_vm", Run: s.deleteVM},
			{Name: "remove_row", Run: s.removeRow},
		}
	case store.OpReboot:
		return []Step{{Name: "restart", Run: s.restartVM}}
	}
	return nil
}

func (s *Steps) ensureNamespace(ctx context.Context, in *store.Instance, env Env) error {
	if err := s.Instances.SetInstanceStatus(ctx, in.ID, store.StatusProvisioning, ""); err != nil {
		return err
	}
	return s.VMs.EnsureNamespace(ctx, kubevirt.NamespaceFor(env.Org.ID))
}

func (s *Steps) createVM(ctx context.Context, in *store.Instance, env Env) error {
	image, ok := s.Config.VMImages[in.OSProfile]
	if !ok {
		return fmt.Errorf("no VM image configured for os_profile %q", in.OSProfile)
	}
	memory, ok := s.Config.VMMemory[in.InstanceType]
	if !ok {
		return fmt.Errorf("no VM size configured for instance_type %q", in.InstanceType)
	}
	return s.VMs.CreateVM(ctx, kubevirt.VMSpec{
		Namespace: kubevirt.NamespaceFor(env.Org.ID), Name: in.ID, Image: image, Memory: memory,
	})
}

// polls until the VM is Ready with an address; the timeout is permanent
func (s *Steps) waitVMReady(ctx context.Context, in *store.Instance, env Env) error {
	ns := kubevirt.NamespaceFor(env.Org.ID)
	deadline := time.Now().Add(s.Config.ReadyTimeout)
	for {
		st, err := s.VMs.GetVM(ctx, ns, in.ID)
		if err != nil {
			return err
		}
		if !st.Exists {
			return fmt.Errorf("VM %s/%s disappeared while waiting for it", ns, in.ID)
		}
		if st.Ready {
			in.IP = st.IP
			in.ConsoleURL = "virtctl console -n " + ns + " " + in.ID
			if err := s.Instances.SetInstanceNICo(ctx, in.ID, in.NICoInstanceID, in.NICoVPCID, in.IP, in.ConsoleURL); err != nil {
				return err
			}
			return s.Instances.SetInstanceStatus(ctx, in.ID, store.StatusReady, "")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("VM %s/%s not Ready after %s (phase %q)", ns, in.ID, s.Config.ReadyTimeout, st.Phase)
		}
		if env.Renew != nil {
			env.Renew(ctx)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.Config.Poll):
		}
	}
}

func (s *Steps) deleteVM(ctx context.Context, in *store.Instance, env Env) error {
	return s.VMs.DeleteVM(ctx, kubevirt.NamespaceFor(env.Org.ID), in.ID)
}

func (s *Steps) restartVM(ctx context.Context, in *store.Instance, env Env) error {
	return s.VMs.RestartVM(ctx, kubevirt.NamespaceFor(env.Org.ID), in.ID)
}
