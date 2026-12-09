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
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The comparison must reject a change in what the controller concluded and
// tolerate the fields that quote the environment: the condition message and
// its transition time.

func TestPolicyConditionsMatchIgnoresMessageAndTransitionTime(t *testing.T) {
	expected := []metav1.Condition{{
		Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted", ObservedGeneration: 1,
	}}
	got := []metav1.Condition{{
		Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted", ObservedGeneration: 1,
		Message:            "validation error: exit status 1",
		LastTransitionTime: metav1.Now(),
	}}

	if ok, detail := policyConditionsMatch(expected, got); !ok {
		t.Errorf("message and timestamp should not be compared: %s", detail)
	}
}

func TestPolicyConditionsMatchRejectsADifferentConclusion(t *testing.T) {
	expected := []metav1.Condition{{
		Type: "Programmed", Status: metav1.ConditionFalse, Reason: "ApplicationFailed", ObservedGeneration: 1,
	}}
	got := []metav1.Condition{{
		Type: "Programmed", Status: metav1.ConditionFalse, Reason: "Pending", ObservedGeneration: 1,
	}}

	if ok, _ := policyConditionsMatch(expected, got); ok {
		t.Error("a different reason must not match")
	}
}

func TestFrontendPolicyStatusExpectationYAMLOmitsMessageAndTransitionTime(t *testing.T) {
	status := v3.FrontendPolicyStatus{
		Rules: []v3.FrontendPolicyRuleStatus{{
			Name: "first",
			Ancestors: []gatewayv1.PolicyAncestorStatus{{
				AncestorRef:    gatewayv1.ParentReference{Name: "gateway-a"},
				ControllerName: "gate.haproxy.org/hug",
				Conditions: []metav1.Condition{{
					Type: "Programmed", Status: metav1.ConditionFalse, Reason: "ApplicationFailed",
					ObservedGeneration: 3, Message: `validation error: exit status 1`,
					LastTransitionTime: metav1.Now(),
				}},
			}},
		}},
	}

	data, err := frontendPolicyStatusExpectationYAML(status)
	if err != nil {
		t.Fatalf("render status: %v", err)
	}

	for _, omitted := range []string{"message:", "lastTransitionTime:"} {
		if bytes.Contains(data, []byte(omitted)) {
			t.Errorf("expectation still contains %q:\n%s", omitted, data)
		}
	}
	for _, kept := range []string{
		"name: first", "reason: ApplicationFailed", "observedGeneration: 3",
		"controllerName: gate.haproxy.org/hug",
	} {
		if !bytes.Contains(data, []byte(kept)) {
			t.Errorf("expectation lost %q:\n%s", kept, data)
		}
	}
}

func TestFrontendPolicyStatusExpectationYAMLEmptyStatus(t *testing.T) {
	data, err := frontendPolicyStatusExpectationYAML(v3.FrontendPolicyStatus{})
	if err != nil {
		t.Fatalf("render empty status: %v", err)
	}
	if got, want := string(data), "{}\n"; got != want {
		t.Errorf("empty status rendered as %q, want %q", got, want)
	}
}
