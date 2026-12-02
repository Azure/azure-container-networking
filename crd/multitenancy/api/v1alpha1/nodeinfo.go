//go:build !ignore_uncovered
// +build !ignore_uncovered

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Important: Run "make" to regenerate code after modifying this file

// +kubebuilder:object:root=true

// NodeInfo is the Schema for the NodeInfo API
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=ni,scope=Cluster,path=nodeinfo
// +kubebuilder:printcolumn:name="VMUniqueID",type=string,priority=0,JSONPath=`.spec.vmUniqueID`
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.spec) || !has(oldSelf.spec.vmUniqueID) || (has(self.spec) && has(self.spec.vmUniqueID))",message="vmUniqueID is immutable once set"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.spec) || !has(oldSelf.spec.homeAZ) || (has(self.spec) && has(self.spec.homeAZ))",message="homeAZ cannot be removed once set"
type NodeInfo struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   NodeInfoSpec   `json:"spec,omitempty"`
	Status NodeInfoStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// NodeInfoList contains a list of NodeInfo
type NodeInfoList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NodeInfo `json:"items"`
}

// NodeInfoSpec defines the desired state of NodeInfo. This is information
// provided by CNS.
type NodeInfoSpec struct {
	// VMUniqueID identifies the VM. It may be populated after creation, but
	// cannot be changed or removed once present, including an explicit empty value.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="vmUniqueID is immutable once set"
	VMUniqueID string `json:"vmUniqueID,omitempty"`

	// HomeAZ may be populated after creation and cannot be removed once present.
	// AZ00 may change to another valid HomeAZ; all other values are immutable.
	// +kubebuilder:validation:optional
	// +kubebuilder:validation:Pattern=`^AZ\d{2}$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf || oldSelf == 'AZ00'",message="homeAZ can only change from AZ00"
	HomeAZ string `json:"homeAZ,omitempty"`
}

// NodeInfoStatus defines the observed state of NodeInfo. This is information
// provided by DNC.
type NodeInfoStatus struct {
	// +kubebuilder:validation:Optional
	DeviceInfos []DeviceInfo `json:"deviceInfos,omitempty"`
}

type DeviceInfo struct {
	DeviceType DeviceType `json:"deviceType,omitempty"`
	MacAddress string     `json:"macAddress"`
}

func init() {
	SchemeBuilder.Register(&NodeInfo{}, &NodeInfoList{})
}
