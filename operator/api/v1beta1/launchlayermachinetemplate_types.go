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

// the machine spec that Cluster API copies into each LaunchLayerMachine it creates from this template
type LaunchLayerMachineTemplateSpec struct {
	Template LaunchLayerMachineTemplateResource `json:"template"`
}

type LaunchLayerMachineTemplateResource struct {
	// +optional
	ObjectMeta metav1.ObjectMeta      `json:"metadata,omitempty"`
	Spec       LaunchLayerMachineSpec `json:"spec"`
}

// +kubebuilder:object:root=true

// LaunchLayerMachineTemplate is the Schema for the launchlayermachinetemplates API
type LaunchLayerMachineTemplate struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of LaunchLayerMachineTemplate
	// +required
	Spec LaunchLayerMachineTemplateSpec `json:"spec"`

	// status defines the observed state of LaunchLayerMachineTemplate
	// +optional
}

// +kubebuilder:object:root=true

// LaunchLayerMachineTemplateList contains a list of LaunchLayerMachineTemplate
type LaunchLayerMachineTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []LaunchLayerMachineTemplate `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &LaunchLayerMachineTemplate{}, &LaunchLayerMachineTemplateList{})
		return nil
	})
}
