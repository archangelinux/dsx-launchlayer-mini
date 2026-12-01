package kubevirt

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	kvv1 "kubevirt.io/api/core/v1"
	kvfake "kubevirt.io/client-go/kubevirt/fake"
)

func newFakeClient() *Client {
	return NewFromClientsets(kvfake.NewSimpleClientset(), k8sfake.NewSimpleClientset())
}

func TestEnsureNamespaceIsIdempotentAndAddsPolicy(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := c.EnsureNamespace(ctx, "org-1"); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	policies, _ := c.core.NetworkingV1().NetworkPolicies("org-1").List(ctx, metav1.ListOptions{})
	if len(policies.Items) != 1 {
		t.Fatalf("expected one NetworkPolicy, got %d", len(policies.Items))
	}
	p := policies.Items[0]
	if len(p.Spec.Ingress) != 1 || p.Spec.Ingress[0].From[0].PodSelector == nil || p.Spec.Ingress[0].From[0].NamespaceSelector != nil {
		t.Fatalf("policy must admit only pods of the same namespace: %+v", p.Spec)
	}
}

func TestCreateGetDeleteVM(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := VMSpec{Namespace: "org-1", Name: "i-1", Image: "quay.io/containerdisks/ubuntu:24.04", Memory: "512Mi", UserData: "#cloud-config\n"}

	if err := c.CreateVM(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateVM(ctx, spec); err != nil {
		t.Fatalf("second create must be a no-op, got %v", err)
	}
	vm, _ := c.kv.KubevirtV1().VirtualMachines("org-1").Get(ctx, "i-1", metav1.GetOptions{})
	if *vm.Spec.RunStrategy != kvv1.RunStrategyAlways || len(vm.Spec.Template.Spec.Volumes) != 2 {
		t.Fatalf("vm spec %+v", vm.Spec)
	}

	st, err := c.GetVM(ctx, "org-1", "i-1")
	if err != nil || !st.Exists || st.Ready {
		t.Fatalf("before the VMI exists: %+v %v", st, err)
	}

	// the fake does not run a controller, so the VMI and readiness are set by hand
	vm.Status.Ready = true
	c.kv.KubevirtV1().VirtualMachines("org-1").UpdateStatus(ctx, vm, metav1.UpdateOptions{})
	c.kv.KubevirtV1().VirtualMachineInstances("org-1").Create(ctx, &kvv1.VirtualMachineInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "i-1", Namespace: "org-1"},
		Status:     kvv1.VirtualMachineInstanceStatus{Phase: kvv1.Running, Interfaces: []kvv1.VirtualMachineInstanceNetworkInterface{{IP: "10.244.0.9"}}},
	}, metav1.CreateOptions{})
	st, _ = c.GetVM(ctx, "org-1", "i-1")
	if !st.Ready || st.IP != "10.244.0.9" || st.Phase != "Running" {
		t.Fatalf("after the VMI is running: %+v", st)
	}

	if err := c.DeleteVM(ctx, "org-1", "i-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteVM(ctx, "org-1", "i-1"); err != nil {
		t.Fatalf("second delete must be a no-op, got %v", err)
	}
	if st, _ := c.GetVM(ctx, "org-1", "i-1"); st.Exists {
		t.Fatal("vm should be gone")
	}
}
