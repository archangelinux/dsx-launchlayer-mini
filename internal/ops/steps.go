package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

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

// ids the dev stack assigned, read from .env
type Config struct {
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
	Config    Config
}

// the ordered steps for one operation; a delete runs the undo of a create
func (s *Steps) For(t store.OpType, provType string) []Step {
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
