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

package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// EDIT THIS FILE!  THIS IS SCAFFOLDING FOR YOU TO OWN!
// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// the fields NVKE's node pool carries in its launchLayer object, plus the provider id the Cluster API contract requires
type LaunchLayerMachineSpec struct {
	// bm-gpu-8x for bare metal; vm-small or vm-medium for a VM; the prov_type is derived from it
	InstanceType string `json:"instanceType"`
	// +optional
	HostOSProfile string `json:"hostOSProfile,omitempty"`
	// launchlayer://<instance id>, set by the controller once the instance exists; Cluster API matches it to the Node
	// +optional
	ProviderID *string `json:"providerID,omitempty"`
}

type MachineAddress struct {
	// InternalIP, ExternalIP, Hostname
	Type    string `json:"type"`
	Address string `json:"address"`
}

type LaunchLayerMachineStatus struct {
	// the Cluster API v1beta2 contract: initialization.provisioned and addresses on success, a Ready condition core mirrors into InfrastructureReady
	// +optional
	Initialization Initialization `json:"initialization,omitempty,omitzero"`
	// +optional
	Addresses []MachineAddress `json:"addresses,omitempty"`
	// kept from the v1beta1 contract, which core reads until April 2027; v1beta2 takes the failure from the Ready condition
	// +optional
	FailureReason *string `json:"failureReason,omitempty"`
	// +optional
	FailureMessage *string `json:"failureMessage,omitempty"`
	// the controller's own bookkeeping against the REST API
	// +optional
	InstanceID string `json:"instanceID,omitempty"`
	// +optional
	OperationID string `json:"operationID,omitempty"`
	// Ready is the condition core mirrors; MachineProvisioned is the condition CAPLL reports
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.instanceType`
// +kubebuilder:printcolumn:name="Instance",type=string,JSONPath=`.status.instanceID`
// +kubebuilder:printcolumn:name="Provisioned",type=boolean,JSONPath=`.status.initialization.provisioned`
// +kubebuilder:printcolumn:name="Address",type=string,JSONPath=`.status.addresses[0].address`

// LaunchLayerMachine is the Schema for the launchlayermachines API
type LaunchLayerMachine struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of LaunchLayerMachine
	// +required
	Spec LaunchLayerMachineSpec `json:"spec"`

	// status defines the observed state of LaunchLayerMachine
	// +optional
	Status LaunchLayerMachineStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// LaunchLayerMachineList contains a list of LaunchLayerMachine
type LaunchLayerMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []LaunchLayerMachine `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &LaunchLayerMachine{}, &LaunchLayerMachineList{})
		return nil
	})
}
