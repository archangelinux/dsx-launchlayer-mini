package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	infrastructurev1beta1 "github.com/archangelinux/dsx-launchlayer-mini/operator/api/v1beta1"
	"github.com/archangelinux/dsx-launchlayer-mini/operator/internal/launchlayer"
)

// a LaunchLayer API in memory: creates are idempotent by key, status is set by the test
type fakeAPI struct {
	srv       *httptest.Server
	mu        sync.Mutex
	n         int
	instances map[string]launchlayer.Instance
	keys      map[string]string // Idempotency-Key -> instance id
	deletes   []string
	userData  map[string]string // instance id -> user_data the create carried
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{instances: map[string]launchlayer.Instance{}, keys: map[string]string{}, userData: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer test-token" {
		writeErr(w, 401, "unauthenticated", "missing bearer")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/instances/")
	switch {
	case r.Method == "POST" && r.URL.Path == "/v1/instances":
		key := r.Header.Get("Idempotency-Key")
		if existing, ok := f.keys[key]; ok {
			writeJSON(w, 200, f.instances[existing])
			return
		}
		var req launchlayer.CreateRequest
		json.NewDecoder(r.Body).Decode(&req)
		f.n++
		in := launchlayer.Instance{ID: fmt.Sprintf("i-%d", f.n), Label: req.Label, ProvType: req.ProvType,
			InstanceType: req.InstanceType, OSProfile: req.OSProfile, Status: "Pending", OperationID: fmt.Sprintf("op-%d", f.n)}
		f.instances[in.ID] = in
		f.keys[key] = in.ID
		f.userData[in.ID] = req.UserData
		writeJSON(w, 202, in)
	case r.Method == "GET" && id != "":
		in, ok := f.instances[id]
		if !ok {
			writeErr(w, 404, "not_found", "instance not found")
			return
		}
		writeJSON(w, 200, in)
	case r.Method == "DELETE" && id != "":
		in, ok := f.instances[id]
		if !ok {
			writeErr(w, 404, "not_found", "instance not found")
			return
		}
		in.Status = "Deleting"
		f.instances[id] = in
		f.deletes = append(f.deletes, id)
		writeJSON(w, 202, in)
	default:
		writeErr(w, 404, "not_found", r.Method+" "+r.URL.Path)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (f *fakeAPI) setStatus(id, status, ip, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := f.instances[id]
	in.Status, in.IP, in.StatusReason = status, ip, reason
	f.instances[id] = in
}

func (f *fakeAPI) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.instances, id)
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.instances)
}

func newScheme(t *testing.T) *runtime.Scheme {
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := infrastructurev1beta1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func newMachineReconciler(t *testing.T, f *fakeAPI, objs ...client.Object) (*LaunchLayerMachineReconciler, client.Client) {
	s := newScheme(t)
	c := fake.NewClientBuilder().WithScheme(s).
		WithStatusSubresource(&infrastructurev1beta1.LaunchLayerMachine{}).
		WithObjects(objs...).Build()
	api := launchlayer.New(f.srv.URL, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"}))
	return &LaunchLayerMachineReconciler{Client: c, Scheme: s, LaunchLayer: api, Poll: time.Second}, c
}

func machine(name, instanceType string) *infrastructurev1beta1.LaunchLayerMachine {
	return &infrastructurev1beta1.LaunchLayerMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", UID: types.UID("uid-" + name)},
		Spec:       infrastructurev1beta1.LaunchLayerMachineSpec{InstanceType: instanceType},
	}
}

func reconcile(t *testing.T, r *LaunchLayerMachineReconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name, Namespace: "default"}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func get(t *testing.T, c client.Client, name string) *infrastructurev1beta1.LaunchLayerMachine {
	t.Helper()
	var m infrastructurev1beta1.LaunchLayerMachine
	if err := c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "default"}, &m); err != nil {
		t.Fatalf("get: %v", err)
	}
	return &m
}

// the first reconcile creates the instance with the object's UID as the idempotency key; a second reconcile creates nothing
func TestCreateUsesUIDAsIdempotencyKey(t *testing.T) {
	f := newFakeAPI(t)
	r, c := newMachineReconciler(t, f, machine("demo", "bm-gpu-8x"))

	res := reconcile(t, r, "demo")
	if res.RequeueAfter != time.Second {
		t.Fatalf("expected a requeue while provisioning, got %+v", res)
	}
	m := get(t, c, "demo")
	if m.Status.InstanceID != "i-1" || m.Status.OperationID != "op-1" {
		t.Fatalf("status %+v", m.Status)
	}
	if f.keys["uid-demo"] != "i-1" {
		t.Fatalf("idempotency key must be the UID: %v", f.keys)
	}
	if in := f.instances["i-1"]; in.ProvType != "bare_metal" || in.Label != "demo" || in.OSProfile == "" {
		t.Fatalf("request sent: %+v", in)
	}
	if cond := meta.FindStatusCondition(m.Status.Conditions, "MachineProvisioned"); cond == nil || cond.Status != metav1.ConditionFalse {
		t.Fatalf("condition %+v", cond)
	}

	reconcile(t, r, "demo")
	if f.count() != 1 {
		t.Fatalf("a repeated reconcile must not create a second instance: %d", f.count())
	}
}

func TestReadyCopiesAddressAndProviderID(t *testing.T) {
	f := newFakeAPI(t)
	r, c := newMachineReconciler(t, f, machine("demo", "bm-gpu-8x"))
	reconcile(t, r, "demo")

	f.setStatus("i-1", "Ready", "10.0.0.9", "")
	res := reconcile(t, r, "demo")

	m := get(t, c, "demo")
	if !provisioned(m) || len(m.Status.Addresses) != 1 || m.Status.Addresses[0].Address != "10.0.0.9" {
		t.Fatalf("status %+v", m.Status)
	}
	if m.Spec.ProviderID == nil || *m.Spec.ProviderID != "launchlayer://i-1" {
		t.Fatalf("providerID %v", m.Spec.ProviderID)
	}
	if cond := meta.FindStatusCondition(m.Status.Conditions, "MachineProvisioned"); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("condition %+v", cond)
	}
	if cond := meta.FindStatusCondition(m.Status.Conditions, "Ready"); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("Cluster API mirrors a Ready condition into InfrastructureReady: %+v", cond)
	}
	if res.RequeueAfter == 0 {
		t.Fatal("a Ready machine is still re-read so a later failure is noticed")
	}
}

func TestFailedSetsFailureReason(t *testing.T) {
	f := newFakeAPI(t)
	r, c := newMachineReconciler(t, f, machine("demo", "bm-gpu-8x"))
	reconcile(t, r, "demo")

	f.setStatus("i-1", "Failed", "", "NICo reports instance in Error")
	res := reconcile(t, r, "demo")

	m := get(t, c, "demo")
	if provisioned(m) || m.Status.FailureReason == nil || m.Status.FailureMessage == nil || !strings.Contains(*m.Status.FailureMessage, "Error") {
		t.Fatalf("status %+v", m.Status)
	}
	if res.RequeueAfter != 0 {
		t.Fatalf("a terminal failure is not requeued: %+v", res)
	}
	if cond := meta.FindStatusCondition(m.Status.Conditions, "Ready"); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "ProvisioningFailed" {
		t.Fatalf("the failure must be visible on the Ready condition, which is what v1beta2 core reads: %+v", cond)
	}
}

func TestDeleteReleasesThenRemovesFinalizer(t *testing.T) {
	f := newFakeAPI(t)
	r, c := newMachineReconciler(t, f, machine("demo", "bm-gpu-8x"))
	reconcile(t, r, "demo")
	f.setStatus("i-1", "Ready", "10.0.0.9", "")
	reconcile(t, r, "demo")

	if err := c.Delete(context.Background(), get(t, c, "demo")); err != nil {
		t.Fatal(err)
	}
	res := reconcile(t, r, "demo")
	if len(f.deletes) != 1 || f.deletes[0] != "i-1" {
		t.Fatalf("deletes %v", f.deletes)
	}
	if res.RequeueAfter == 0 {
		t.Fatal("must wait for the API to report the instance gone")
	}
	if m := get(t, c, "demo"); len(m.Finalizers) != 1 {
		t.Fatalf("finalizer must hold the object while the instance exists: %v", m.Finalizers)
	}

	f.remove("i-1")
	reconcile(t, r, "demo")
	var m infrastructurev1beta1.LaunchLayerMachine
	err := c.Get(context.Background(), types.NamespacedName{Name: "demo", Namespace: "default"}, &m)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("object should be gone once the instance is: %v", err)
	}
}

func TestDeleteWithoutInstanceRemovesFinalizer(t *testing.T) {
	f := newFakeAPI(t)
	m := machine("demo", "bm-gpu-8x")
	m.Finalizers = []string{finalizer}
	now := metav1.Now()
	m.DeletionTimestamp = &now
	r, c := newMachineReconciler(t, f, m)

	reconcile(t, r, "demo")

	err := c.Get(context.Background(), types.NamespacedName{Name: "demo", Namespace: "default"}, m)
	if !apierrors.IsNotFound(err) || len(f.deletes) != 0 {
		t.Fatalf("nothing to release: err=%v deletes=%v", err, f.deletes)
	}
}

func TestInvalidInstanceTypeFails(t *testing.T) {
	f := newFakeAPI(t)
	r, c := newMachineReconciler(t, f, machine("demo", "huge"))

	reconcile(t, r, "demo")

	m := get(t, c, "demo")
	if m.Status.FailureReason == nil || *m.Status.FailureReason != "InvalidInstanceType" || f.count() != 0 {
		t.Fatalf("status %+v instances=%d", m.Status, f.count())
	}
}

func TestAPIErrorIsReturnedForRetry(t *testing.T) {
	f := newFakeAPI(t)
	r, _ := newMachineReconciler(t, f, machine("demo", "bm-gpu-8x"))
	f.srv.Close() // unreachable API

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "demo", Namespace: "default"}})
	if err == nil {
		t.Fatal("an unreachable API must surface as an error so controller-runtime retries with backoff")
	}
	var apiErr *launchlayer.APIError
	if errors.As(err, &apiErr) {
		t.Fatalf("a transport failure is not an API error: %v", err)
	}
}

// an owning Cluster API Machine names the Secret holding the node's join script; it travels as user_data
func TestBootstrapSecretBecomesUserData(t *testing.T) {
	f := newFakeAPI(t)
	owner := &unstructured.Unstructured{}
	owner.SetAPIVersion("cluster.x-k8s.io/v1beta1")
	owner.SetKind("Machine")
	owner.SetName("tenant-a-cp-0")
	owner.SetNamespace("default")
	owner.SetUID(types.UID("uid-owner"))
	m := machine("demo", "bm-gpu-8x")
	m.OwnerReferences = []metav1.OwnerReference{{APIVersion: "cluster.x-k8s.io/v1beta1", Kind: "Machine", Name: "tenant-a-cp-0", UID: "uid-owner"}}
	r, c := newMachineReconciler(t, f, m, owner)

	// no bootstrap data yet: the provider must wait rather than create a machine with nothing to run
	res := reconcile(t, r, "demo")
	if f.count() != 0 || res.RequeueAfter == 0 {
		t.Fatalf("must wait for bootstrap data: instances=%d result=%+v", f.count(), res)
	}
	if cond := meta.FindStatusCondition(get(t, c, "demo").Status.Conditions, "MachineProvisioned"); cond == nil || cond.Reason != "WaitingForBootstrapData" {
		t.Fatalf("condition %+v", cond)
	}

	// CABPK writes the Secret and names it on the Machine
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tenant-a-cp-0-bootstrap", Namespace: "default"},
		Data: map[string][]byte{"value": []byte("#cloud-config\nruncmd: [kubeadm init]")}}
	if err := c.Create(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	unstructured.SetNestedField(owner.Object, "tenant-a-cp-0-bootstrap", "spec", "bootstrap", "dataSecretName")
	if err := c.Update(context.Background(), owner); err != nil {
		t.Fatal(err)
	}

	reconcile(t, r, "demo")
	if f.count() != 1 || !strings.Contains(f.userData["i-1"], "kubeadm init") {
		t.Fatalf("user_data not sent: instances=%d userData=%q", f.count(), f.userData["i-1"])
	}
}

// an object Cluster API created carries its cluster-name label; until the Machine controller owns it, nothing is created
func TestClusterAPIObjectWaitsForOwnerMachine(t *testing.T) {
	f := newFakeAPI(t)
	m := machine("demo", "bm-gpu-8x")
	m.Labels = map[string]string{"cluster.x-k8s.io/cluster-name": "tenant-a"}
	r, c := newMachineReconciler(t, f, m)

	res := reconcile(t, r, "demo")

	if f.count() != 0 || res.RequeueAfter == 0 {
		t.Fatalf("must wait for the owning Machine: instances=%d result=%+v", f.count(), res)
	}
	if cond := meta.FindStatusCondition(get(t, c, "demo").Status.Conditions, "MachineProvisioned"); cond == nil || cond.Reason != "WaitingForOwnerMachine" {
		t.Fatalf("condition %+v", cond)
	}
}

// the v1beta2 contract field Cluster API core reads
func provisioned(m *infrastructurev1beta1.LaunchLayerMachine) bool {
	return m.Status.Initialization.Provisioned != nil && *m.Status.Initialization.Provisioned
}
