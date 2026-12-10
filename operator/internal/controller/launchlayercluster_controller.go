/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	infrastructurev1beta1 "github.com/archangelinux/dsx-launchlayer-mini/operator/api/v1beta1"
)

// LaunchLayerClusterReconciler reconciles a LaunchLayerCluster object
type LaunchLayerClusterReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=launchlayerclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=launchlayerclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=launchlayerclusters/finalizers,verbs=update

// the organization behind the client credentials fixes the site and VPC on the server, so the cluster has nothing to provision
// it records the endpoint and reports VPCReady, which is what Cluster API core waits for before it creates Machines
func (r *LaunchLayerClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var c infrastructurev1beta1.LaunchLayerCluster
	if err := r.Get(ctx, req.NamespacedName, &c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !c.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	base := c.DeepCopy()
	yes := true
	c.Status.Initialization.Provisioned = &yes
	// Ready is the condition core mirrors into the Cluster's InfrastructureReady; VPCReady is CAPLL's own
	for _, t := range []string{"VPCReady", "Ready"} {
		meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{
			Type: t, Status: metav1.ConditionTrue, Reason: "ProvidedByOrganization",
			Message:            "site " + c.Spec.SiteID + " and the VPC are fixed by the organization behind the client credentials",
			ObservedGeneration: c.Generation,
		})
	}
	if err := r.Status().Patch(ctx, &c, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("cluster ready", "site", c.Spec.SiteID)
	return ctrl.Result{}, nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *LaunchLayerClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrastructurev1beta1.LaunchLayerCluster{}).
		Named("launchlayercluster").
		Complete(r)
}
