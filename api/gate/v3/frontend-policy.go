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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// FrontendPolicy binds listener targets to frontend configurations in rule order.
// Only the policy explicitly selected by this instance's HugConf has authority.
// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:metadata:labels="gateway.networking.k8s.io/policy=Direct"
type FrontendPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              FrontendPolicySpec   `json:"spec"`
	Status            FrontendPolicyStatus `json:"status,omitempty"`
}

//revive:disable:line-length-limit

// FrontendPolicySpec is an ordered join table, not a set of contributions to merge.
// Explicit duplicates and whole-resource/section overlaps are rejected here.
// Aliases that require reading the target objects are resolved by the controller.
// +kubebuilder:validation:XValidation:rule="self.rules.all(rule, self.rules.filter(otherRule, otherRule.name == rule.name).size() == 1)",message="rule names must be unique"
// +kubebuilder:validation:XValidation:rule="self.rules.all(rule, self.rules.all(otherRule, rule.name >= otherRule.name || !has(rule.targetRefs) || !has(otherRule.targetRefs) || !rule.targetRefs.exists(target, otherRule.targetRefs.exists(otherTarget, [target.kind, target.name, has(target.__namespace__) ? target.__namespace__ : '@local'] == [otherTarget.kind, otherTarget.name, has(otherTarget.__namespace__) ? otherTarget.__namespace__ : '@local'] && (!has(target.sectionName) || !has(otherTarget.sectionName) || target.sectionName == otherTarget.sectionName)))))",message="a target or an overlapping whole-resource target must not occur in different rules"
type FrontendPolicySpec struct {
	// Rules are evaluated in declaration order; the first applicable rule wins
	// when different target references resolve to the same physical frontend.
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	Rules []FrontendPolicyRule `json:"rules"`
}

//revive:enable:line-length-limit

//revive:disable:line-length-limit

// FrontendPolicyRule associates one configuration with one or more listener targets.
//
// A rule must designate what it targets, either by name or by namespace.
// +kubebuilder:validation:XValidation:rule="(has(self.targetRefs) ? size(self.targetRefs) : 0) + (has(self.targetNamespaces) ? size(self.targetNamespaces) : 0) > 0",message="a rule must declare at least one targetRef or targetNamespace"
type FrontendPolicyRule struct {
	FrontendRef FrontendReference     `json:"frontendRef"`
	Name        gatewayv1.SectionName `json:"name"`
	// TargetRefs use the policy namespace when namespace is omitted. Omitting
	// sectionName targets all listeners declared by that resource.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:XValidation:rule="self.all(target, self.filter(otherTarget, [target.kind, target.name, has(target.__namespace__) ? target.__namespace__ : '@local'] == [otherTarget.kind, otherTarget.name, has(otherTarget.__namespace__) ? otherTarget.__namespace__ : '@local'] && (!has(target.sectionName) || !has(otherTarget.sectionName) || target.sectionName == otherTarget.sectionName)).size() == 1)",message="target references must not duplicate or overlap"
	TargetRefs []FrontendPolicyTargetReference `json:"targetRefs,omitempty"`
	// TargetNamespaces selects every Gateway and ListenerSet of these namespaces
	// that this instance manages, and applies the rule to all their listeners.
	// The namespace cannot be combined with a sectionName: a listener name is
	// meaningful only on a designated resource.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=8
	TargetNamespaces []gatewayv1.Namespace `json:"targetNamespaces,omitempty"`
}

//revive:enable:line-length-limit

// FrontendPolicyTargetReference extends the local policy-reference idiom with an
// optional namespace. Cross-namespace authority is delegated by HugConf selection,
// not by a tenant-controlled annotation or a ReferenceGrant.
type FrontendPolicyTargetReference struct {
	Namespace   *gatewayv1.Namespace   `json:"namespace,omitempty"`
	SectionName *gatewayv1.SectionName `json:"sectionName,omitempty"`
	// +kubebuilder:validation:Enum=gateway.networking.k8s.io
	Group gatewayv1.Group `json:"group"`
	// +kubebuilder:validation:Enum=Gateway;ListenerSet
	Kind gatewayv1.Kind       `json:"kind"`
	Name gatewayv1.ObjectName `json:"name"`
}

// FrontendReference identifies a Frontend in the policy namespace unless an
// explicit namespace is provided.
type FrontendReference struct {
	Namespace *gatewayv1.Namespace `json:"namespace,omitempty"`
	Name      gatewayv1.ObjectName `json:"name"`
}

// FrontendPolicyStatus reports each rule independently, retaining Gateway API's
// ancestors, ancestorRef, controllerName and standard condition structure.
type FrontendPolicyStatus struct {
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Rules []FrontendPolicyRuleStatus `json:"rules,omitempty"`
}

// FrontendPolicyRuleStatus gives the result for every target of a named rule.
type FrontendPolicyRuleStatus struct {
	Name                   gatewayv1.SectionName `json:"name"`
	gatewayv1.PolicyStatus `json:",inline"`
}

// FrontendPolicyList contains FrontendPolicy resources.
// +kubebuilder:object:root=true
type FrontendPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata"`
	Items           []FrontendPolicy `json:"items"`
}
