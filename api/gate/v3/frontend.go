// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package v3

import (
	"github.com/haproxytech/client-native/v6/models"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Frontend supplies the configuration selected for a generated HAProxy frontend.
// The listener remains authoritative for its name, binds and mode.
// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:metadata:annotations="client-native.haproxy.org/version=v6.4.5"
type Frontend struct {
	Spec              FrontendSpec `json:"spec"`
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
}

// FrontendSpec carries the same frontend model as client-native.
type FrontendSpec struct {
	models.Frontend `json:",inline"`
}

// DeepCopyInto copies the model using its JSON representation, as BackendSpec does.
func (in *FrontendSpec) DeepCopyInto(out *FrontendSpec) {
	serializedFrontend, err := in.Frontend.MarshalBinary()
	if err == nil {
		_ = out.Frontend.UnmarshalBinary(serializedFrontend)
	}
}

// FrontendList contains Frontend resources.
// +kubebuilder:object:root=true
type FrontendList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []Frontend `json:"items"`
}
