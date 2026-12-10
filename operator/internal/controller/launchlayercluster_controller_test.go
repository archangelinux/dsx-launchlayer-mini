package controller

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrastructurev1beta1 "github.com/archangelinux/dsx-launchlayer-mini/operator/api/v1beta1"
)

// the organization behind the credentials fixes the site and VPC, so the cluster is ready as soon as it exists
func TestClusterReportsReady(t *testing.T) {
	s := newScheme(t)
	obj := &infrastructurev1beta1.LaunchLayerCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-a", Namespace: "default"},
		Spec:       infrastructurev1beta1.LaunchLayerClusterSpec{SiteID: "site-1", OrgID: "org-1"},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&infrastructurev1beta1.LaunchLayerCluster{}).WithObjects(obj).Build()
	r := &LaunchLayerClusterReconciler{Client: c, Scheme: s}

	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "tenant-a", Namespace: "default"}}); err != nil {
		t.Fatal(err)
	}

	var got infrastructurev1beta1.LaunchLayerCluster
	if err := c.Get(context.Background(), types.NamespacedName{Name: "tenant-a", Namespace: "default"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Initialization.Provisioned == nil || !*got.Status.Initialization.Provisioned {
		t.Fatalf("status %+v", got.Status)
	}
	if cond := meta.FindStatusCondition(got.Status.Conditions, "Ready"); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("Ready condition %+v", cond)
	}
	if cond := meta.FindStatusCondition(got.Status.Conditions, "VPCReady"); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("condition %+v", cond)
	}
}
