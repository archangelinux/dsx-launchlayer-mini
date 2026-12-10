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

// the fields NVKE's cluster definition carries in its launchLayer object
// the organization behind the client credentials already fixes the site and VPC on the server, so these are recorded and reported, not resolved
type LaunchLayerClusterSpec struct {
	SiteID string `json:"siteID"`
	// +optional
	VPCID string `json:"vpcID,omitempty"`
	// +optional
	OrgID string `json:"orgID,omitempty"`
	// where the workload cluster's API server will be reached; the Cluster API contract requires it once the cluster is ready
	// +optional
	ControlPlaneEndpoint APIEndpoint `json:"controlPlaneEndpoint,omitempty"`
}

type APIEndpoint struct {
	Host string `json:"host"`
	Port int32  `json:"port"`
}

// the Cluster API v1beta2 contract reports provisioning here rather than in a ready boolean
type Initialization struct {
	// +optional
	Provisioned *bool `json:"provisioned,omitempty"`
}

type LaunchLayerClusterStatus struct {
	// core reads initialization.provisioned before it creates Machines
	// +optional
	Initialization Initialization `json:"initialization,omitempty,omitzero"`
	// Ready is mirrored by core into the Cluster's InfrastructureReady; VPCReady is the condition CAPLL reports
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Site",type=string,JSONPath=`.spec.siteID`
// +kubebuilder:printcolumn:name="Provisioned",type=boolean,JSONPath=`.status.initialization.provisioned`

// LaunchLayerCluster is the Schema for the launchlayerclusters API
type LaunchLayerCluster struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of LaunchLayerCluster
	// +required
	Spec LaunchLayerClusterSpec `json:"spec"`

	// status defines the observed state of LaunchLayerCluster
	// +optional
	Status LaunchLayerClusterStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// LaunchLayerClusterList contains a list of LaunchLayerCluster
type LaunchLayerClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []LaunchLayerCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &LaunchLayerCluster{}, &LaunchLayerClusterList{})
		return nil
	})
}
