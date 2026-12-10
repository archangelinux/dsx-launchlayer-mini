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
	"errors"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	infrastructurev1beta1 "github.com/archangelinux/dsx-launchlayer-mini/operator/api/v1beta1"
	"github.com/archangelinux/dsx-launchlayer-mini/operator/internal/launchlayer"
)

const (
	// holds the object until the instance is gone from LaunchLayer
	finalizer = "launchlayermachine.infrastructure.cluster.x-k8s.io"
	// the condition CAPLL reports per machine
	conditionProvisioned = "MachineProvisioned"
	// NVKE's hostOSProfile is optional; the API's os_profile is not
	defaultHostOSProfile = "ubuntu-24.04"
	providerIDPrefix     = "launchlayer://"
)

// turns a LaunchLayerMachine into a LaunchLayer instance and reflects the instance back into the object
// it is the reconcile loop of the service one layer up: the object is the intent, the REST API is the reality it polls
type LaunchLayerMachineReconciler struct {
	client.Client
	Scheme      *runtime.Scheme
	LaunchLayer *launchlayer.Client
	Poll        time.Duration // how often a provisioning instance is re-read
}

// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=launchlayermachines,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=launchlayermachines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=launchlayermachines/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machines,verbs=get;list;watch

func (r *LaunchLayerMachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var m infrastructurev1beta1.LaunchLayerMachine
	if err := r.Get(ctx, req.NamespacedName, &m); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// every write is a merge patch against this copy, so a pass that read a slightly stale cache cannot conflict
	// that is safe because each pass recomputes everything from what it reads, never from what it remembers
	base := m.DeepCopy()
	if !m.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, &m, base)
	}
	if !controllerutil.ContainsFinalizer(&m, finalizer) {
		controllerutil.AddFinalizer(&m, finalizer)
		if err := r.Patch(ctx, &m, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		base = m.DeepCopy() // the next patch must not carry the version this one just replaced
	}
	if m.Status.FailureReason != nil {
		return ctrl.Result{}, nil // terminal; Cluster API replaces the Machine rather than retrying it
	}
	if m.Status.InstanceID == "" {
		return r.reconcileCreate(ctx, &m, base)
	}
	return r.reconcileObserve(ctx, &m, base)
}

// sends the create once; the object's UID is the idempotency key, so a repeat after a crash returns the same instance
func (r *LaunchLayerMachineReconciler) reconcileCreate(ctx context.Context, m, base *infrastructurev1beta1.LaunchLayerMachine) (ctrl.Result, error) {
	provType, ok := provTypeFor(m.Spec.InstanceType)
	if !ok {
		return ctrl.Result{}, r.fail(ctx, m, base, "InvalidInstanceType", "instance type "+m.Spec.InstanceType+" is not bare metal (bm-) or a VM (vm-)")
	}
	osProfile := m.Spec.HostOSProfile
	if osProfile == "" {
		osProfile = defaultHostOSProfile
	}
	userData, waiting, err := r.bootstrapData(ctx, m)
	if err != nil {
		return ctrl.Result{}, err
	}
	if waiting != "" {
		setCondition(m, metav1.ConditionFalse, waiting, waitingMessages[waiting])
		if err := r.Status().Patch(ctx, m, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: r.Poll}, nil
	}
	in, err := r.LaunchLayer.CreateInstance(ctx, launchlayer.CreateRequest{
		Label: m.Name, ProvType: provType, InstanceType: m.Spec.InstanceType, OSProfile: osProfile, UserData: userData,
	}, string(m.UID))
	var apiErr *launchlayer.APIError
	if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 {
		// the API refused the request itself: quota, validation; repeating it will not help
		return ctrl.Result{}, r.fail(ctx, m, base, apiErr.Code, apiErr.Message)
	}
	if err != nil {
		return ctrl.Result{}, err // transport or 5xx: controller-runtime retries with backoff
	}
	m.Status.InstanceID, m.Status.OperationID = in.ID, in.OperationID
	setCondition(m, metav1.ConditionFalse, "Provisioning", "instance "+in.ID+" is "+in.Status)
	if err := r.Status().Patch(ctx, m, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("instance created", "instance", in.ID, "operation", in.OperationID)
	return ctrl.Result{RequeueAfter: r.Poll}, nil
}

// reads the instance and copies what Cluster API needs into the object; a Ready machine is still re-read so drift is noticed
func (r *LaunchLayerMachineReconciler) reconcileObserve(ctx context.Context, m, base *infrastructurev1beta1.LaunchLayerMachine) (ctrl.Result, error) {
	in, err := r.LaunchLayer.GetInstance(ctx, m.Status.InstanceID)
	if errors.Is(err, launchlayer.ErrNotFound) {
		return ctrl.Result{}, r.fail(ctx, m, base, "InstanceGone", "instance "+m.Status.InstanceID+" no longer exists in LaunchLayer")
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	switch in.Status {
	case launchlayer.StatusReady:
		providerID := providerIDPrefix + in.ID
		if m.Spec.ProviderID == nil || *m.Spec.ProviderID != providerID {
			m.Spec.ProviderID = &providerID
			if err := r.Patch(ctx, m, client.MergeFrom(base)); err != nil {
				return ctrl.Result{}, err
			}
			base = m.DeepCopy()
		}
		yes := true
		m.Status.Initialization.Provisioned = &yes
		m.Status.Addresses = []infrastructurev1beta1.MachineAddress{{Type: "InternalIP", Address: in.IP}}
		setCondition(m, metav1.ConditionTrue, "Provisioned", "instance "+in.ID+" is Ready at "+in.IP)
		if err := r.Status().Patch(ctx, m, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: 6 * r.Poll}, nil
	case launchlayer.StatusFailed, launchlayer.StatusFlagged:
		return ctrl.Result{}, r.fail(ctx, m, base, "ProvisioningFailed", in.Status+": "+in.StatusReason)
	}
	setCondition(m, metav1.ConditionFalse, "Provisioning", "instance "+in.ID+" is "+in.Status)
	if err := r.Status().Patch(ctx, m, client.MergeFrom(base)); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: r.Poll}, nil
}

// releases the instance, then lets the object go once LaunchLayer no longer has it
func (r *LaunchLayerMachineReconciler) reconcileDelete(ctx context.Context, m, base *infrastructurev1beta1.LaunchLayerMachine) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(m, finalizer) {
		return ctrl.Result{}, nil
	}
	if m.Status.InstanceID != "" {
		if err := r.LaunchLayer.DeleteInstance(ctx, m.Status.InstanceID); err != nil {
			return ctrl.Result{}, err
		}
		_, err := r.LaunchLayer.GetInstance(ctx, m.Status.InstanceID)
		if err == nil {
			return ctrl.Result{RequeueAfter: r.Poll}, nil // LaunchLayer's reconciler is still releasing it
		}
		if !errors.Is(err, launchlayer.ErrNotFound) {
			return ctrl.Result{}, err
		}
	}
	controllerutil.RemoveFinalizer(m, finalizer)
	return ctrl.Result{}, r.Patch(ctx, m, client.MergeFrom(base))
}

// Cluster API stamps this label on every object it creates from a template
const clusterNameLabel = "cluster.x-k8s.io/cluster-name"

var waitingMessages = map[string]string{
	"WaitingForOwnerMachine":  "created by Cluster API; waiting for the Machine controller to take ownership",
	"WaitingForBootstrapData": "the owning Machine has no bootstrap data Secret yet",
}

// the join script for the node, when a Cluster API Machine owns this object, or the reason to wait
// the bootstrap provider writes the script to a Secret and names it on the Machine; until then the provider waits
// an object Cluster API created is owned by its Machine only a moment after creation, so that is waited for too
// an object with no cluster-name label was applied by hand, carries no script and is created at once
// the Machine is read as unstructured so the operator depends on the contract field, not on a Cluster API release
func (r *LaunchLayerMachineReconciler) bootstrapData(ctx context.Context, m *infrastructurev1beta1.LaunchLayerMachine) (userData, waiting string, err error) {
	var owner *metav1.OwnerReference
	for i := range m.OwnerReferences {
		ref := m.OwnerReferences[i]
		if ref.Kind == "Machine" && strings.HasPrefix(ref.APIVersion, "cluster.x-k8s.io/") {
			owner = &ref
			break
		}
	}
	if owner == nil {
		if _, fromClusterAPI := m.Labels[clusterNameLabel]; fromClusterAPI {
			return "", "WaitingForOwnerMachine", nil
		}
		return "", "", nil
	}
	machine := &unstructured.Unstructured{}
	machine.SetAPIVersion(owner.APIVersion)
	machine.SetKind(owner.Kind)
	if err := r.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: owner.Name}, machine); err != nil {
		return "", "", err
	}
	secretName, _, err := unstructured.NestedString(machine.Object, "spec", "bootstrap", "dataSecretName")
	if err != nil {
		return "", "", err
	}
	if secretName == "" {
		return "", "WaitingForBootstrapData", nil
	}
	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: secretName}, &secret); err != nil {
		return "", "", err
	}
	return string(secret.Data["value"]), "", nil
}

// records a terminal failure the way the Cluster API contract expects
func (r *LaunchLayerMachineReconciler) fail(ctx context.Context, m, base *infrastructurev1beta1.LaunchLayerMachine, reason, message string) error {
	no := false
	m.Status.Initialization.Provisioned = &no
	m.Status.FailureReason, m.Status.FailureMessage = &reason, &message
	setCondition(m, metav1.ConditionFalse, reason, message)
	return r.Status().Patch(ctx, m, client.MergeFrom(base))
}

// MachineProvisioned is CAPLL's own condition; Ready is the one the v1beta2 contract mirrors into the Machine's InfrastructureReady
func setCondition(m *infrastructurev1beta1.LaunchLayerMachine, status metav1.ConditionStatus, reason, message string) {
	for _, t := range []string{conditionProvisioned, "Ready"} {
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{
			Type: t, Status: status, Reason: reason, Message: message, ObservedGeneration: m.Generation,
		})
	}
}

// NVKE's request has no prov_type; the catalog fixes which instance types are bare metal and which are VMs
func provTypeFor(instanceType string) (string, bool) {
	switch {
	case strings.HasPrefix(instanceType, "bm-"):
		return "bare_metal", true
	case strings.HasPrefix(instanceType, "vm-"):
		return "vm", true
	}
	return "", false
}

func (r *LaunchLayerMachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&infrastructurev1beta1.LaunchLayerMachine{}).
		Named("launchlayermachine").
		Complete(r)
}
