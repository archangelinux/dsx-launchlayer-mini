package kubevirt

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	kvv1 "kubevirt.io/api/core/v1"
	kvclient "kubevirt.io/client-go/kubevirt"
)

// what the engine needs to know about a VM
type Status struct {
	Exists bool
	Ready  bool   // the VM reports Ready and its instance has an address
	Phase  string // the VirtualMachineInstance phase, empty before it exists
	IP     string
}

type VMSpec struct {
	Namespace string
	Name      string
	Image     string // container disk image
	Memory    string // e.g. 512Mi
	UserData  string // cloud-init, optional
}

type Client struct {
	kv   kvclient.Interface
	core kubernetes.Interface
}

// uses KUBECONFIG or ~/.kube/config outside a cluster, the service account inside one
func New(kubeconfig string) (*Client, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		if kubeconfig != "" {
			rules.ExplicitPath = kubeconfig
		}
		cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("kubeconfig: %w", err)
		}
	}
	kv, err := kvclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{kv: kv, core: core}, nil
}

// for tests, with fake clientsets
func NewFromClientsets(kv kvclient.Interface, core kubernetes.Interface) *Client {
	return &Client{kv: kv, core: core}
}

// creates the namespace and a NetworkPolicy that admits traffic only from pods in the same namespace
// safe to call repeatedly
func (c *Client) EnsureNamespace(ctx context.Context, name string) error {
	_, err := c.core.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"launchlayer.dev/organization": name}},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "same-organization-only", Namespace: name},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{{
				From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}},
			}},
		},
	}
	_, err = c.core.NetworkingV1().NetworkPolicies(name).Create(ctx, policy, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// creates a running VirtualMachine from a container disk; an existing VM of that name is left as is
func (c *Client) CreateVM(ctx context.Context, spec VMSpec) error {
	always := kvv1.RunStrategyAlways
	vm := &kvv1.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{
			Name: spec.Name, Namespace: spec.Namespace,
			Labels: map[string]string{"launchlayer.dev/instance": spec.Name},
		},
		Spec: kvv1.VirtualMachineSpec{
			RunStrategy: &always,
			Template: &kvv1.VirtualMachineInstanceTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"launchlayer.dev/instance": spec.Name}},
				Spec: kvv1.VirtualMachineInstanceSpec{
					Domain: kvv1.DomainSpec{
						Devices: kvv1.Devices{
							Disks:      []kvv1.Disk{{Name: "containerdisk", DiskDevice: kvv1.DiskDevice{Disk: &kvv1.DiskTarget{Bus: kvv1.DiskBusVirtio}}}},
							Interfaces: []kvv1.Interface{{Name: "default", InterfaceBindingMethod: kvv1.InterfaceBindingMethod{Masquerade: &kvv1.InterfaceMasquerade{}}}},
						},
						Resources: kvv1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(spec.Memory)}},
					},
					Networks: []kvv1.Network{{Name: "default", NetworkSource: kvv1.NetworkSource{Pod: &kvv1.PodNetwork{}}}},
					Volumes:  []kvv1.Volume{{Name: "containerdisk", VolumeSource: kvv1.VolumeSource{ContainerDisk: &kvv1.ContainerDiskSource{Image: spec.Image}}}},
				},
			},
		},
	}
	if spec.UserData != "" {
		vm.Spec.Template.Spec.Domain.Devices.Disks = append(vm.Spec.Template.Spec.Domain.Devices.Disks,
			kvv1.Disk{Name: "cloudinit", DiskDevice: kvv1.DiskDevice{Disk: &kvv1.DiskTarget{Bus: kvv1.DiskBusVirtio}}})
		vm.Spec.Template.Spec.Volumes = append(vm.Spec.Template.Spec.Volumes,
			kvv1.Volume{Name: "cloudinit", VolumeSource: kvv1.VolumeSource{CloudInitNoCloud: &kvv1.CloudInitNoCloudSource{UserData: spec.UserData}}})
	}
	_, err := c.kv.KubevirtV1().VirtualMachines(spec.Namespace).Create(ctx, vm, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}

func (c *Client) GetVM(ctx context.Context, namespace, name string) (Status, error) {
	vm, err := c.kv.KubevirtV1().VirtualMachines(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return Status{}, nil
	}
	if err != nil {
		return Status{}, err
	}
	st := Status{Exists: true}
	vmi, err := c.kv.KubevirtV1().VirtualMachineInstances(namespace).Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		st.Phase = string(vmi.Status.Phase)
		for _, iface := range vmi.Status.Interfaces {
			if iface.IP != "" {
				st.IP = iface.IP
				break
			}
		}
	} else if !apierrors.IsNotFound(err) {
		return Status{}, err
	}
	st.Ready = vm.Status.Ready && st.IP != ""
	return st, nil
}

func (c *Client) DeleteVM(ctx context.Context, namespace, name string) error {
	err := c.kv.KubevirtV1().VirtualMachines(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (c *Client) RestartVM(ctx context.Context, namespace, name string) error {
	return c.kv.KubevirtV1().VirtualMachines(namespace).Restart(ctx, name, &kvv1.RestartOptions{})
}

func (c *Client) StopVM(ctx context.Context, namespace, name string) error {
	return c.kv.KubevirtV1().VirtualMachines(namespace).Stop(ctx, name, &kvv1.StopOptions{})
}

func (c *Client) StartVM(ctx context.Context, namespace, name string) error {
	return c.kv.KubevirtV1().VirtualMachines(namespace).Start(ctx, name, &kvv1.StartOptions{})
}

// a namespace name must be a DNS label; organization ids are UUIDs, which already are
func NamespaceFor(orgID string) string {
	return "org-" + strings.ToLower(orgID)
}
