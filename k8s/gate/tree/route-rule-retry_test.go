// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tree

import (
	"strings"
	"testing"

	genericconditions "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestCheckRetry(t *testing.T) {
	tests := []struct {
		name      string
		retry     *gatewayv1.HTTPRouteRetry
		wantValid bool
		wantInMsg string
	}{
		{
			name:      "no retry is valid",
			retry:     nil,
			wantValid: true,
		},
		{
			name: "valid attempts",
			retry: &gatewayv1.HTTPRouteRetry{
				Attempts: new(1),
			},
			wantValid: true,
		},
		{
			name: "negative attempts is rejected",
			retry: &gatewayv1.HTTPRouteRetry{
				Attempts: new(-1),
			},
			wantValid: false,
		},
		{
			name: "attempts above the HAProxy maximum is rejected",
			retry: &gatewayv1.HTTPRouteRetry{
				Attempts: new(65536),
			},
			wantValid: false,
			wantInMsg: "retry attempts 65536 is above the maximum 65535",
		},
		{
			name: "valid codes",
			retry: &gatewayv1.HTTPRouteRetry{
				Codes: []gatewayv1.HTTPRouteRetryStatusCode{403},
			},
			wantValid: true,
		},
		{
			name: "invalid codes is rejected",
			retry: &gatewayv1.HTTPRouteRetry{
				Codes: []gatewayv1.HTTPRouteRetryStatusCode{402},
			},
			wantValid: false,
			wantInMsg: "retry status code 402 is not one of",
		},
		{
			name: "backoff is rejected",
			retry: &gatewayv1.HTTPRouteRetry{
				Backoff: new(gatewayv1.Duration("1s")),
			},
			wantValid: false,
			wantInMsg: "backoff is not supported",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := &HTTPRouteRule{
				K8sResource: gatewayv1.HTTPRouteRule{Retry: tt.retry},
				Valid:       true,
			}
			rule.checkRetry()
			if rule.CheckRetry.Valid != tt.wantValid {
				t.Fatalf("CheckRetry.Valid = %v, want %v (conds %+v)", rule.CheckRetry.Valid, tt.wantValid, rule.CheckRetry.Conditions)
			}
			if tt.wantValid {
				if !rule.Valid {
					t.Error("valid retry must not invalidate the rule")
				}
				return
			}
			if rule.Valid {
				t.Error("invalid retry must invalidate the rule")
			}
			msg := rule.CheckRetry.Conditions.GetMessage("Accepted")
			if !strings.Contains(msg, tt.wantInMsg) {
				t.Errorf("condition message %q does not contain %q", msg, tt.wantInMsg)
			}
		})
	}
}

func TestMergeRetryConditions(t *testing.T) {
	ko := routeConditionsKO("backoff is not supported")
	for _, tt := range []struct {
		name     string
		rules    []*HTTPRouteRule
		inMsg    string
		notInMsg string
	}{
		{
			name: "some rules invalid drops them",
			rules: []*HTTPRouteRule{
				{CheckRetry: CheckResult{Valid: true}},
				{CheckRetry: CheckResult{Valid: false, Conditions: ko}},
			},
			inMsg: "Dropped Rule (rule 1",
		},
		{
			name: "all rules invalid rejects the route",
			rules: []*HTTPRouteRule{
				{CheckRetry: CheckResult{Valid: false, Conditions: ko}},
			},
			inMsg:    "rule 0",
			notInMsg: "Dropped Rule",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			route := &HTTPRoute{Rules: tt.rules}
			route.Conditions = newTestRouteConditions(t)

			route.mergeRuleConditions()

			msg := collectConditionMessages(route)
			if !strings.Contains(msg, tt.inMsg) {
				t.Errorf("message must contain %q, got %q", tt.inMsg, msg)
			}
			if tt.notInMsg != "" && strings.Contains(msg, tt.notInMsg) {
				t.Errorf("message must not contain %q, got %q", tt.notInMsg, msg)
			}
		})
	}
}

func TestMergeRetryConditionsNoFailureKeepsConditions(t *testing.T) {
	route := &HTTPRoute{Rules: []*HTTPRouteRule{{CheckRetry: CheckResult{Valid: true}}}}
	route.Conditions = newTestRouteConditions(t)

	route.mergeRuleConditions()

	if msg := collectConditionMessages(route); msg != "Route Accepted|" {
		t.Errorf("valid retry must not change conditions, got %q", msg)
	}
}

func assertRetryRouteRejected(t *testing.T, route *HTTPRoute) {
	t.Helper()
	for _, conds := range route.Conditions.Conditions.Iterate {
		accepted, _ := conds.GetCondition(genericconditions.ConditionType(gatewayv1.RouteConditionAccepted))
		if accepted.Status != metav1.ConditionFalse || accepted.Reason != string(gatewayv1.RouteReasonUnsupportedValue) {
			t.Errorf("expected Accepted False with UnsupportedValue, got %+v", accepted)
		}
		if _, partial := conds.GetCondition(genericconditions.ConditionType(gatewayv1.RouteConditionPartiallyInvalid)); partial {
			t.Error("a rejected route must not be partially invalid")
		}
	}
}

// Backoff rejects the route even beside a valid rule.
func TestMergeRetryConditionsBackoffRejectsRoute(t *testing.T) {
	invalid := &HTTPRouteRule{
		K8sResource: gatewayv1.HTTPRouteRule{Retry: &gatewayv1.HTTPRouteRetry{Backoff: new(gatewayv1.Duration("1s"))}},
		Valid:       true,
	}
	invalid.checkRetry()
	route := &HTTPRoute{
		Rules:           []*HTTPRouteRule{{CheckRetry: CheckResult{Valid: true}}, invalid},
		CheckParentRefs: CheckResultRoute{Valid: true},
	}
	route.Conditions = newTestRouteConditions(t)

	route.mergeRuleConditions()
	route.validateRoute()

	assertRetryRouteRejected(t, route)
	if route.Valid {
		t.Error("a route rejected for backoff must not be programmed")
	}
}

func droppedMatchRule() *HTTPRouteRule {
	rule := &HTTPRouteRule{
		K8sResource: gatewayv1.HTTPRouteRule{Matches: []gatewayv1.HTTPRouteMatch{{
			Path: &gatewayv1.HTTPPathMatch{Value: new("/bad\npath")},
		}}},
		Valid: true,
	}
	rule.checkMatches(nil)
	return rule
}

func droppedRetryRule() *HTTPRouteRule {
	rule := &HTTPRouteRule{
		K8sResource: gatewayv1.HTTPRouteRule{Retry: &gatewayv1.HTTPRouteRetry{Codes: []gatewayv1.HTTPRouteRetryStatusCode{402}}},
		Valid:       true,
	}
	rule.checkRetry()
	return rule
}

// Rules dropped by different checks together leave no rule to serve.
func TestMergeRetryConditionsWithDroppedMatchRule(t *testing.T) {
	badMatch := droppedMatchRule()
	badRetry := droppedRetryRule()
	route := &HTTPRoute{Rules: []*HTTPRouteRule{badMatch, badRetry}, Valid: true}
	route.Conditions = newTestRouteConditions(t)

	route.mergeRuleConditions()

	assertRetryRouteRejected(t, route)
	assertMessages(t, collectConditionMessages(route), "rule 0", "rule 1")
}

// Every dropped rule is reported, whichever check dropped it.
func TestMergeRuleConditionsReportsMixedDroppedRules(t *testing.T) {
	route := &HTTPRoute{Rules: []*HTTPRouteRule{droppedMatchRule(), {Valid: true}, droppedRetryRule()}, Valid: true}
	route.Conditions = newTestRouteConditions(t)

	route.mergeRuleConditions()

	msg := collectConditionMessages(route)
	if !strings.Contains(msg, "Dropped Rule") {
		t.Errorf("partially invalid route must surface 'Dropped Rule', got %q", msg)
	}
	assertMessages(t, msg, "rule 0", "rule 2")
}

func assertMessages(t *testing.T, msg string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(msg, want) {
			t.Errorf("message must contain %q, got %q", want, msg)
		}
	}
}

// A parent that does not accept the route never carries PartiallyInvalid.
func TestMergeRuleConditionsSkipsRefusedParent(t *testing.T) {
	accepted := gatewayv1.ParentReference{Name: "gw"}
	refused := gatewayv1.ParentReference{Name: "missing"}
	route := &HTTPRoute{
		Rules:           []*HTTPRouteRule{{Valid: true}, droppedRetryRule()},
		CheckParentRefs: CheckResultRoute{Valid: true},
	}
	route.Conditions = rc.RouteConditions{
		ControllerName: "test-controller",
		Conditions:     utils.NewKeyMap[gatewayv1.ParentReference, genericconditions.Conditions](utils.ParentRefToKey),
	}
	route.Conditions.MergeOverrideConditionsForParentRef(accepted, rc.ConditionAccepted())
	route.Conditions.MergeOverrideConditionsForParentRef(refused, rc.ConditionNotAcceptedNoMatchingParent())

	route.mergeRuleConditions()

	partialType := genericconditions.ConditionType(gatewayv1.RouteConditionPartiallyInvalid)
	acceptedType := genericconditions.ConditionType(gatewayv1.RouteConditionAccepted)
	if partial, _ := route.Conditions.GetCondition(partialType, accepted); partial.Status != metav1.ConditionTrue {
		t.Errorf("the accepting parent must be partially invalid, got %+v", partial)
	}
	if partial, found := route.Conditions.GetCondition(partialType, refused); found {
		t.Errorf("a refused parent must not be partially invalid, got %+v", partial)
	}
	if acceptedCond, _ := route.Conditions.GetCondition(acceptedType, refused); acceptedCond.Reason != string(gatewayv1.RouteReasonNoMatchingParent) {
		t.Errorf("the refused parent must keep its own reason, got %+v", acceptedCond)
	}
}

// Rebuilding conditions must remove partial status when backoff rejects the route.
func TestMergeRetryConditionsBackoffClearsPartialInvalid(t *testing.T) {
	route := &HTTPRoute{
		K8sResource:    &gatewayv1.HTTPRoute{Generation: 1},
		ControllerName: "test-controller",
		Rules:          []*HTTPRouteRule{{Valid: true}, droppedMatchRule()},
		CheckParentRefs: CheckResultRoute{
			Valid:      true,
			Managed:    true,
			Conditions: newTestRouteConditions(t),
		},
	}
	route.BuildConditions()
	route.mergeRuleConditions()
	partial, found := route.Conditions.GetCondition(
		genericconditions.ConditionType(gatewayv1.RouteConditionPartiallyInvalid), gatewayv1.ParentReference{Name: "gw"})
	if !found || partial.Status != metav1.ConditionTrue {
		t.Fatalf("the first generation must be partially invalid, got %+v", partial)
	}

	backoff := &HTTPRouteRule{
		K8sResource: gatewayv1.HTTPRouteRule{Retry: &gatewayv1.HTTPRouteRetry{Backoff: new(gatewayv1.Duration("1s"))}},
		Valid:       true,
	}
	backoff.checkRetry()
	route.Rules = append(route.Rules, backoff)
	route.K8sResource.Generation = 2
	route.BuildConditions()
	route.mergeRuleConditions()
	route.validateRoute()

	assertRetryRouteRejected(t, route)
	if route.Valid {
		t.Error("a route rejected for backoff must not be programmed")
	}
}

// Validation must recompute validity instead of preserving a previous rejection.
func TestValidateRouteRecomputesValidity(t *testing.T) {
	route := &HTTPRoute{
		Rules:           []*HTTPRouteRule{{CheckRetry: CheckResult{Valid: false, RejectRoute: true}}},
		CheckParentRefs: CheckResultRoute{Valid: true},
	}

	route.validateRoute()
	if route.Valid {
		t.Fatal("a route with a rejecting rule must not be programmed")
	}

	route.Rules = []*HTTPRouteRule{{CheckRetry: CheckResult{Valid: true}}}
	route.validateRoute()
	if !route.Valid {
		t.Fatal("a route without a rejecting rule must be programmed")
	}
}

// Backoff is reported even when the same rule also names an unsupported code.
func TestCheckRetryBackoffWinsOverInvalidCode(t *testing.T) {
	rule := &HTTPRouteRule{
		K8sResource: gatewayv1.HTTPRouteRule{Retry: &gatewayv1.HTTPRouteRetry{
			Codes:   []gatewayv1.HTTPRouteRetryStatusCode{402},
			Backoff: new(gatewayv1.Duration("1s")),
		}},
		Valid: true,
	}

	rule.checkRetry()

	if !rule.CheckRetry.RejectRoute {
		t.Fatalf("backoff must reject the route, got %+v", rule.CheckRetry)
	}
}
