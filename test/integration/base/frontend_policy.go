// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package base

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"
)

// FrontendPolicy expectation files hold the status the controller published for
// every rule and ancestor. The comparison is exhaustive over the concluded
// fields, so a change to any of them fails. A condition's message and
// lastTransitionTime are not part of the expectation: the message quotes the
// Data Plane API and HAProxy output verbatim, which varies with their versions,
// and lastTransitionTime is a timestamp rather than a conclusion.
//
//	rules:
//	- name: first
//	  conditions: []
//	  ancestors:
//	  - ancestorRef:
//	      group: gateway.networking.k8s.io
//	      kind: Gateway
//	      name: gateway-a
//	      namespace: e2e-tests-frontendpolicy
//	      sectionName: http
//	    controllerName: gate.haproxy.org/hug
//	    conditions:
//	    - type: Accepted
//	      status: "True"
//	      reason: Accepted
//	      observedGeneration: 1
//
// A policy the case leaves unselected publishes no rule; its complete status is
// then an empty object (`{}`), which is also what the expectation file holds.
func (b *BaseSuite) YamlToFrontendPolicyStatus(yamlPath string) v3.FrontendPolicyStatus {
	var expected v3.FrontendPolicyStatus
	b.Require().NoError(yaml.Unmarshal(b.readExpectationFile(yamlPath), &expected))
	return expected
}

// ExpectFrontendPolicyStatus waits until the policy's complete status matches
// the expectation. With HUG_DUMP_POLICY_STATUS set, the current status is
// written to yamlPath instead, so a new state is read off the controller
// rather than rebuilt by hand.
func (b *BaseSuite) ExpectFrontendPolicyStatus(ctx context.Context, namespace, name, yamlPath string) {
	if os.Getenv("HUG_DUMP_POLICY_STATUS") != "" {
		b.dumpFrontendPolicyStatus(ctx, namespace, name, yamlPath)
		return
	}

	expected := b.YamlToFrontendPolicyStatus(yamlPath)
	var detail string
	if !b.Eventually(func() bool {
		policy := &v3.FrontendPolicy{}
		if err := b.IntTest().Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, policy); err != nil {
			detail = fmt.Sprintf("cannot read policy: %v", err)
			return false
		}
		var matched bool
		matched, detail = frontendPolicyStatusMatches(expected, policy.Status)
		return matched
	}, timeout, interval) {
		b.T().Fatalf("frontend policy %s/%s status: %s", namespace, name, detail)
	}
}

// dumpFrontendPolicyStatus writes the running policy's status as an
// expectation, with the run's ports translated back to template numbers and
// the fields the comparison does not assert (condition message and
// lastTransitionTime) left out. The status is read only after it stopped
// moving: the fixtures are applied moments before, and the controller's first
// publish would otherwise be captured as an empty status.
func (b *BaseSuite) dumpFrontendPolicyStatus(ctx context.Context, namespace, name, yamlPath string) {
	var previous []byte
	stable := 0
	b.Require().Eventually(func() bool {
		policy := &v3.FrontendPolicy{}
		if err := b.IntTest().Client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, policy); err != nil {
			return false
		}
		data, err := frontendPolicyStatusExpectationYAML(policy.Status)
		b.Require().NoError(err)
		if bytes.Equal(data, previous) {
			stable++
		} else {
			stable = 0
			previous = data
		}
		return stable >= 5
	}, timeout, interval)

	content := string(previous)
	for templatePort, mappedPort := range b.IntTest().PortMap {
		content = strings.ReplaceAll(content, strconv.Itoa(mappedPort), strconv.Itoa(templatePort))
	}
	b.Require().NoError(os.MkdirAll(path.Dir(yamlPath), 0o755))
	b.Require().NoError(os.WriteFile(yamlPath,
		[]byte("# FrontendPolicy.status, as published by the controller; condition message\n"+
			"# and lastTransitionTime are not asserted.\n"+content), 0o644))
}

// frontendPolicyStatusExpectation mirrors the status fields an expectation
// asserts. A condition's message and lastTransitionTime are deliberately
// absent: the message quotes HAProxy output verbatim and varies with its
// version, and lastTransitionTime is a timestamp rather than a conclusion.
type frontendPolicyStatusExpectation struct {
	Rules []frontendPolicyRuleExpectation `json:"rules,omitempty"`
}

type frontendPolicyRuleExpectation struct {
	Name      gatewayv1.SectionName               `json:"name"`
	Ancestors []frontendPolicyAncestorExpectation `json:"ancestors"`
}

type frontendPolicyAncestorExpectation struct {
	AncestorRef    gatewayv1.ParentReference            `json:"ancestorRef"`
	ControllerName gatewayv1.GatewayController          `json:"controllerName"`
	Conditions     []frontendPolicyConditionExpectation `json:"conditions,omitempty"`
}

type frontendPolicyConditionExpectation struct {
	Type               string                 `json:"type"`
	Status             metav1.ConditionStatus `json:"status"`
	Reason             string                 `json:"reason"`
	ObservedGeneration int64                  `json:"observedGeneration,omitempty"`
}

// frontendPolicyStatusExpectationYAML renders a status as an expectation.
func frontendPolicyStatusExpectationYAML(status v3.FrontendPolicyStatus) ([]byte, error) {
	expectation := frontendPolicyStatusExpectation{
		Rules: make([]frontendPolicyRuleExpectation, 0, len(status.Rules)),
	}
	for _, rule := range status.Rules {
		ruleExpectation := frontendPolicyRuleExpectation{Name: rule.Name}
		for _, ancestor := range rule.Ancestors {
			ancestorExpectation := frontendPolicyAncestorExpectation{
				AncestorRef:    ancestor.AncestorRef,
				ControllerName: ancestor.ControllerName,
			}
			for _, condition := range ancestor.Conditions {
				ancestorExpectation.Conditions = append(ancestorExpectation.Conditions,
					frontendPolicyConditionExpectation{
						Type:               condition.Type,
						Status:             condition.Status,
						Reason:             condition.Reason,
						ObservedGeneration: condition.ObservedGeneration,
					})
			}
			ruleExpectation.Ancestors = append(ruleExpectation.Ancestors, ancestorExpectation)
		}
		expectation.Rules = append(expectation.Rules, ruleExpectation)
	}
	return yaml.Marshal(expectation)
}

func frontendPolicyStatusMatches(expected, got v3.FrontendPolicyStatus) (bool, string) {
	if len(expected.Rules) != len(got.Rules) {
		return false, fmt.Sprintf("expected %d rule statuses, got %d", len(expected.Rules), len(got.Rules))
	}
	gotRules := make(map[string]v3.FrontendPolicyRuleStatus, len(got.Rules))
	for _, rule := range got.Rules {
		gotRules[string(rule.Name)] = rule
	}
	for _, expectedRule := range expected.Rules {
		gotRule, found := gotRules[string(expectedRule.Name)]
		if !found {
			return false, fmt.Sprintf("rule %q has no status", expectedRule.Name)
		}
		if ok, detail := frontendPolicyRuleMatches(expectedRule, gotRule); !ok {
			return false, fmt.Sprintf("rule %q: %s", expectedRule.Name, detail)
		}
	}
	return true, ""
}

func frontendPolicyRuleMatches(expected, got v3.FrontendPolicyRuleStatus) (bool, string) {
	if len(expected.Ancestors) != len(got.Ancestors) {
		return false, fmt.Sprintf("expected %d ancestors, got %d", len(expected.Ancestors), len(got.Ancestors))
	}
	matched := make([]bool, len(got.Ancestors))
	for _, expectedAncestor := range expected.Ancestors {
		found := false
		for index, gotAncestor := range got.Ancestors {
			if matched[index] || !policyAncestorMatches(expectedAncestor, gotAncestor) {
				continue
			}
			matched[index], found = true, true
			if ok, detail := policyConditionsMatch(expectedAncestor.Conditions, gotAncestor.Conditions); !ok {
				return false, fmt.Sprintf("ancestor %s/%s: %s",
					stringValue(expectedAncestor.AncestorRef.Kind), string(expectedAncestor.AncestorRef.Name), detail)
			}
			break
		}
		if !found {
			return false, fmt.Sprintf("no ancestor matching %s/%s",
				stringValue(expectedAncestor.AncestorRef.Kind), string(expectedAncestor.AncestorRef.Name))
		}
	}
	return true, ""
}

func policyAncestorMatches(expected, got gatewayv1.PolicyAncestorStatus) bool {
	return expected.ControllerName == got.ControllerName &&
		equalPointer(expected.AncestorRef.Group, got.AncestorRef.Group) &&
		equalPointer(expected.AncestorRef.Kind, got.AncestorRef.Kind) &&
		equalPointer(expected.AncestorRef.Namespace, got.AncestorRef.Namespace) &&
		expected.AncestorRef.Name == got.AncestorRef.Name &&
		equalPointer(expected.AncestorRef.SectionName, got.AncestorRef.SectionName)
}

func policyConditionsMatch(expected, got []metav1.Condition) (bool, string) {
	if len(expected) != len(got) {
		return false, fmt.Sprintf("expected %d conditions, got %d", len(expected), len(got))
	}
	gotConditions := make(map[string]metav1.Condition, len(got))
	for _, condition := range got {
		gotConditions[condition.Type] = condition
	}
	for _, expectedCondition := range expected {
		gotCondition, found := gotConditions[expectedCondition.Type]
		if !found {
			return false, fmt.Sprintf("no %s condition", expectedCondition.Type)
		}
		if expectedCondition.Status != gotCondition.Status ||
			expectedCondition.Reason != gotCondition.Reason ||
			expectedCondition.ObservedGeneration != gotCondition.ObservedGeneration {
			return false, fmt.Sprintf("condition %s: want %s/%s at generation %d, got %s/%s at generation %d",
				expectedCondition.Type,
				expectedCondition.Status, expectedCondition.Reason, expectedCondition.ObservedGeneration,
				gotCondition.Status, gotCondition.Reason, gotCondition.ObservedGeneration)
		}
	}
	return true, ""
}

func equalPointer[T comparable](first, second *T) bool {
	if first == nil || second == nil {
		return first == nil && second == nil
	}
	return *first == *second
}

func stringValue[T ~string](value *T) string {
	if value == nil {
		return ""
	}
	return string(*value)
}
