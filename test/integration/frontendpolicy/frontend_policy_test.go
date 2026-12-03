// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package frontendpolicy

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/base"
	"github.com/stretchr/testify/assert"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func (s *FrontendPolicySuite) Test_1_SelectApplyAndCorrectAFrontendModel() {
	primary := &v3.Frontend{Name: "primary", Namespace: policyNamespace}
	s.selectPolicy("selected")
	s.expectCondition("selected", "first", "Accepted", "Accepted", metav1.ConditionTrue)
	s.expectCondition("selected", "first", "Programmed", "Programmed", metav1.ConditionTrue)
	s.expectCondition("selected", "second", "Accepted", "Conflicted", metav1.ConditionFalse)
	s.expectTrafficAndConfiguration(200, 17001)

	// A CR-only event must update the physical frontend and its policy status.
	s.Require().NoError(s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: primary.Name}, primary))
	primary.Spec.Maxconn = new(int64(17002))
	primary.Spec.HTTPRequestRuleList[0].ReturnStatusCode = new(int64(201))
	s.Require().NoError(s.IntTest().Client.Update(s.IntTest().Ctx, primary))
	s.expectTrafficAndConfiguration(201, 17002)
	s.expectCondition("selected", "first", "Programmed", "Programmed", metav1.ConditionTrue)

	// The schema and model accept this string; only HAProxy can reject the fetch.
	// The old worker and committed frontend must continue serving the old model.
	s.Require().NoError(s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: primary.Name}, primary))
	primary.Spec.HTTPRequestRuleList = append([]*models.HTTPRequestRule{{
		Type: "set-header", HdrName: "X-Policy", HdrFormat: "%[frontend_policy_unknown_fetch]",
	}}, primary.Spec.HTTPRequestRuleList...)
	s.Require().NoError(s.IntTest().Client.Update(s.IntTest().Ctx, primary))
	s.expectCondition("selected", "first", "Programmed", "ApplicationFailed", metav1.ConditionFalse)
	s.Equal(201, s.responseStatus("a.frontend-policy.example"), "a rejected model must not replace the running frontend")

	s.Require().NoError(s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: primary.Name}, primary))
	primary.Spec.HTTPRequestRuleList[0].HdrFormat = "corrected"
	primary.Spec.HTTPRequestRuleList[1].ReturnStatusCode = new(int64(202))
	s.Require().NoError(s.IntTest().Client.Update(s.IntTest().Ctx, primary))
	s.expectTrafficAndConfiguration(202, 17002)
	s.expectCondition("selected", "first", "Programmed", "Programmed", metav1.ConditionTrue)
}

func (s *FrontendPolicySuite) Test_2_SwitchPolicyToAListenerSetAndRemoveSelection() {
	s.selectPolicy("selected")
	s.expectCondition("selected", "first", "Programmed", "Programmed", metav1.ConditionTrue)
	listenerSet := &gatewayv1.ListenerSet{
		Name: "contributed", Namespace: s.IntTest().Namespace,
		Spec: gatewayv1.ListenerSetSpec{
			ParentRef: gatewayv1.ParentGatewayReference{Name: "gateway-a"},
			Listeners: []gatewayv1.ListenerEntry{{
				Name: "http", Port: gatewayv1.PortNumber(s.IntTest().PortMap[31081]),
				Protocol: gatewayv1.HTTPProtocolType, Hostname: new(gatewayv1.Hostname("c.frontend-policy.example")),
			}},
		},
	}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, listenerSet))
	s.createPolicy("replacement",
		s.rule("contribution", "ListenerSet", "contributed", "http", "alternative"),
		s.rule("gateway", "Gateway", "gateway-a", "http", "primary"))
	s.selectPolicy("replacement")
	s.expectTrafficAndConfiguration(203, 17003)
	s.expectCondition("replacement", "contribution", "Programmed", "Programmed", metav1.ConditionTrue)
	s.expectCondition("replacement", "gateway", "Accepted", "Conflicted", metav1.ConditionFalse)
	s.expectPolicyCleared("selected")

	policy := s.policy("replacement")
	s.Require().NotEmpty(policy.Status.Rules)
	ancestor := policy.Status.Rules[0].Ancestors[0].AncestorRef
	s.Equal(gatewayv1.Kind("ListenerSet"), *ancestor.Kind)
	s.Equal(gatewayv1.Namespace(s.IntTest().Namespace), *ancestor.Namespace)
	s.Equal(gatewayv1.SectionName("http"), *ancestor.SectionName)

	s.selectPolicy("")
	s.expectPolicyCleared("replacement")
	s.Require().Eventually(func() bool { return s.responseStatus("a.frontend-policy.example") == http.StatusNotFound }, conditionTimeout, pollInterval,
		"removing the policy reference must restore generated routing, not keep the custom return rule")
	s.Require().Eventually(func() bool {
		configuration, err := s.committedFrontend()
		return err == nil && !strings.Contains(configuration, "maxconn 17003") && !strings.Contains(configuration, "http-request return status 203")
	}, conditionTimeout, pollInterval, "the unselected frontend model must disappear from the committed frontend")
}

func (s *FrontendPolicySuite) Test_3_ReportMissingReferencesAndRecoverWhenTheyAppear() {
	var primary v3.Frontend
	s.Require().NoError(s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: "primary"}, &primary))
	primary.Spec.Maxconn = new(int64(17002))
	primary.Spec.HTTPRequestRuleList = []*models.HTTPRequestRule{{Type: "return", ReturnStatusCode: new(int64(202))}}
	s.Require().NoError(s.IntTest().Client.Update(s.IntTest().Ctx, &primary))
	s.createPolicy("references",
		s.rule("missing-gateway", "Gateway", "late-gateway", "http", "primary"),
		s.rule("missing-listenerset", "ListenerSet", "late-listenerset", "http", "primary"),
		s.rule("missing-section", "Gateway", "gateway-a", "absent", "primary"),
		s.rule("missing-frontend", "Gateway", "gateway-b", "http", "late-frontend"))
	s.selectPolicy("references")
	for ruleName, reason := range map[string]string{
		"missing-gateway": "GatewayNotFound", "missing-listenerset": "ListenerSetNotFound",
		"missing-section": "SectionNotFound", "missing-frontend": "FrontendCRNotFound",
	} {
		s.expectCondition("references", ruleName, "Accepted", reason, metav1.ConditionFalse)
	}

	// Creating the missing Frontend must be enough: the Policy and Gateways do
	// not change, so this checks the configuration watch/store/rebuild path.
	s.createFrontend("late-frontend", 205, 17005)
	s.expectTrafficAndConfiguration(205, 17005)
	s.expectCondition("references", "missing-frontend", "Programmed", "Programmed", metav1.ConditionTrue)

	// A now-resolvable earlier target displaces the later rule on the shared port.
	gateway := &gatewayv1.Gateway{
		Name: "late-gateway", Namespace: s.IntTest().Namespace,
		Spec: gatewayv1.GatewaySpec{GatewayClassName: "haproxy", Listeners: []gatewayv1.Listener{{
			Name: "http", Port: gatewayv1.PortNumber(s.IntTest().PortMap[31081]), Protocol: gatewayv1.HTTPProtocolType,
			Hostname: new(gatewayv1.Hostname("late.frontend-policy.example")),
		}}},
	}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, gateway))
	s.expectTrafficAndConfiguration(202, 17002)
	s.expectCondition("references", "missing-gateway", "Programmed", "Programmed", metav1.ConditionTrue)
	s.expectCondition("references", "missing-frontend", "Accepted", "Conflicted", metav1.ConditionFalse)
	s.expectCondition("references", "missing-section", "Accepted", "SectionNotFound", metav1.ConditionFalse)
}

func (s *FrontendPolicySuite) Test_4_PreserveGeneratedRoutingWhenThePolicyIsRemoved() {
	frontend := &v3.Frontend{
		Name: "routing", Namespace: policyNamespace,
		Spec: v3.FrontendSpec{Frontend: models.Frontend{
			ACLList:                   []*models.ACL{{ACLName: "policy_path", Criterion: "path_beg", Value: "/policied"}},
			HTTPRequestRuleList:       []*models.HTTPRequestRule{{Type: "set-header", HdrName: "X-Request-Policy", HdrFormat: "routing"}},
			HTTPAfterResponseRuleList: []*models.HTTPAfterResponseRule{{Type: "set-header", HdrName: "X-Frontend-Policy", HdrFormat: "routing"}},
		}},
	}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, frontend))
	s.createPolicy("routing", s.rule("route", "Gateway", "gateway-a", "http", "routing"))
	route := &gatewayv1.HTTPRoute{
		Name: "redirect", Namespace: s.IntTest().Namespace,
		Spec: gatewayv1.HTTPRouteSpec{CommonRouteSpec: gatewayv1.CommonRouteSpec{
			ParentRefs: []gatewayv1.ParentReference{{Name: "gateway-a", SectionName: new(gatewayv1.SectionName("http"))}},
		}, Hostnames: []gatewayv1.Hostname{"a.frontend-policy.example"}, Rules: []gatewayv1.HTTPRouteRule{{
			Filters: []gatewayv1.HTTPRouteFilter{{
				Type:            gatewayv1.HTTPRouteFilterRequestRedirect,
				RequestRedirect: &gatewayv1.HTTPRequestRedirectFilter{Hostname: new(gatewayv1.PreciseHostname("redirected.frontend-policy.example")), StatusCode: new(int(302))},
			}},
		}}},
	}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, route))
	s.selectPolicy("routing")
	s.expectCondition("routing", "route", "Programmed", "Programmed", metav1.ConditionTrue)
	s.Require().Eventually(func() bool {
		statusCode, header := s.responseStatusAndPolicyHeader("a.frontend-policy.example")
		return statusCode == http.StatusFound && header == "routing"
	}, conditionTimeout, pollInterval, "generated route selection and the custom response rule must execute together")
	s.Require().Eventually(func() bool {
		configuration, err := s.committedFrontend()
		return err == nil && strings.Contains(configuration, "acl policy_path path_beg /policied")
	}, conditionTimeout, pollInterval, "the contributed ACL must reach the committed frontend")
	s.selectPolicy("")
	s.expectPolicyCleared("routing")
	s.Require().Eventually(func() bool {
		statusCode, header := s.responseStatusAndPolicyHeader("a.frontend-policy.example")
		return statusCode == http.StatusFound && header == ""
	}, conditionTimeout, pollInterval, "removing the custom model must remove its rule lists without breaking the HTTPRoute")
	s.Require().Eventually(func() bool {
		configuration, err := s.committedFrontend()
		return err == nil && !strings.Contains(configuration, "acl policy_path") &&
			!strings.Contains(configuration, "X-Frontend-Policy")
	}, conditionTimeout, pollInterval, "the frontend must be back to the model the generated configuration alone produces")
}

// Test_5 exercises the namespace selector through a real API server: the CRD must
// accept a rule that declares no targetRefs at all, and the controller must bind
// every Gateway of that namespace to the selected configuration.
func (s *FrontendPolicySuite) Test_5_NamespaceSelectorBindsEveryGatewayOfTheNamespace() {
	zone := &v3.Frontend{
		Name: "zone", Namespace: policyNamespace,
		Spec: v3.FrontendSpec{Frontend: models.Frontend{
			Maxconn:             new(int64(17009)),
			HTTPRequestRuleList: []*models.HTTPRequestRule{{Type: "return", ReturnStatusCode: new(int64(204))}},
		}},
	}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, zone))
	s.createPolicy("zone-policy", v3.FrontendPolicyRule{
		Name: "whole-namespace", FrontendRef: v3.FrontendReference{Name: "zone"},
		TargetNamespaces: []gatewayv1.Namespace{gatewayv1.Namespace(s.IntTest().Namespace)},
	})
	s.selectPolicy("zone-policy")

	// One namespace selector, one rule, one configuration: both Gateways of the
	// namespace are accepted, including the one a previous policy used to lose.
	s.expectCondition("zone-policy", "whole-namespace", "Accepted", "Accepted", metav1.ConditionTrue)
	s.expectCondition("zone-policy", "whole-namespace", "Programmed", "Programmed", metav1.ConditionTrue)
	policy := s.policy("zone-policy")
	s.Require().NotEmpty(policy.Status.Rules)
	var selectedTargets []string
	for _, ancestor := range policy.Status.Rules[0].Ancestors {
		selectedTargets = append(selectedTargets, string(*ancestor.AncestorRef.Kind)+"/"+string(ancestor.AncestorRef.Name))
	}
	s.Contains(selectedTargets, "Gateway/gateway-a")
	s.Contains(selectedTargets, "Gateway/gateway-b")

	s.Require().Eventually(func() bool {
		configuration, err := s.committedFrontend()
		return err == nil && strings.Contains(configuration, "maxconn 17009") &&
			s.responseStatus("a.frontend-policy.example") == http.StatusNoContent &&
			s.responseStatus("b.frontend-policy.example") == http.StatusNoContent
	}, conditionTimeout, pollInterval, "the namespace selector must configure the shared frontend served by both Gateways")

	// A namespace holding nothing this instance manages is reported on the
	// Namespace itself rather than silently ignored.
	s.createPolicy("empty-policy", v3.FrontendPolicyRule{
		Name: "no-target", FrontendRef: v3.FrontendReference{Name: "zone"},
		TargetNamespaces: []gatewayv1.Namespace{"other"},
	})
	s.selectPolicy("empty-policy")
	s.expectCondition("empty-policy", "no-target", "Accepted", "NoTargets", metav1.ConditionFalse)
}

func (s *FrontendPolicySuite) createFrontend(name string, statusCode, maxConnections int64) *v3.Frontend {
	frontend := &v3.Frontend{
		Name: name, Namespace: policyNamespace,
		Spec: v3.FrontendSpec{Frontend: models.Frontend{
			Maxconn:             new(maxConnections),
			HTTPRequestRuleList: []*models.HTTPRequestRule{{Type: "return", ReturnStatusCode: new(statusCode)}},
		}},
	}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, frontend))
	return frontend
}

func (s *FrontendPolicySuite) createPolicy(name string, rules ...v3.FrontendPolicyRule) {
	policy := &v3.FrontendPolicy{Name: name, Namespace: policyNamespace, Spec: v3.FrontendPolicySpec{Rules: rules}}
	s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, policy))
}

func (s *FrontendPolicySuite) rule(name, kind, targetName, sectionName, frontendName string) v3.FrontendPolicyRule {
	return v3.FrontendPolicyRule{
		Name: gatewayv1.SectionName(name), FrontendRef: v3.FrontendReference{Name: gatewayv1.ObjectName(frontendName)},
		TargetRefs: []v3.FrontendPolicyTargetReference{{
			Group: gatewayv1.GroupName, Kind: gatewayv1.Kind(kind),
			Namespace: new(gatewayv1.Namespace(s.IntTest().Namespace)), Name: gatewayv1.ObjectName(targetName), SectionName: new(gatewayv1.SectionName(sectionName)),
		}},
	}
}

func (s *FrontendPolicySuite) selectPolicy(name string) {
	key := types.NamespacedName{Namespace: policyNamespace, Name: "hugconf"}
	var configuration v3.HugConf
	if err := s.IntTest().Client.Get(s.IntTest().Ctx, key, &configuration); err != nil {
		configuration = v3.HugConf{
			Name: key.Name, Namespace: key.Namespace,
			Spec: v3.ControllerConfSpec{Logging: v3.Logging{DefaultLevel: "Info"}},
		}
		s.Require().NoError(s.IntTest().Client.Create(s.IntTest().Ctx, &configuration))
	}
	configuration.Spec.FrontendPolicyRef = nil
	if name != "" {
		configuration.Spec.FrontendPolicyRef = &v3.FrontendPolicyReference{Name: gatewayv1.ObjectName(name)}
	}
	s.Require().NoError(s.IntTest().Client.Update(s.IntTest().Ctx, &configuration))
}

func (s *FrontendPolicySuite) policy(name string) *v3.FrontendPolicy {
	var policy v3.FrontendPolicy
	s.Require().NoError(s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: name}, &policy))
	return &policy
}

func (s *FrontendPolicySuite) expectCondition(policyName, ruleName, conditionType, reason string, status metav1.ConditionStatus) {
	s.Require().EventuallyWithT(func(collector *assert.CollectT) {
		var policy v3.FrontendPolicy
		if !assert.NoError(collector, s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: policyName}, &policy)) {
			return
		}
		var observations []string
		for _, rule := range policy.Status.Rules {
			if string(rule.Name) != ruleName {
				continue
			}
			for _, ancestor := range rule.Ancestors {
				if ancestor.ControllerName != base.TestControllerName {
					continue
				}
				if condition := apimeta.FindStatusCondition(ancestor.Conditions, conditionType); condition != nil {
					observations = append(observations, fmt.Sprintf("%s/%s generation=%d: %s", condition.Status, condition.Reason, condition.ObservedGeneration, condition.Message))
					if condition.Status == status && condition.Reason == reason && condition.ObservedGeneration == policy.Generation {
						return
					}
				}
			}
		}
		assert.Fail(collector,
			fmt.Sprintf("policy %s rule %s: expected %s=%s/%s at generation %d", policyName, ruleName, conditionType, status, reason, policy.Generation),
			"observed: %v", observations)
	}, conditionTimeout, pollInterval)
}

func (s *FrontendPolicySuite) expectPolicyCleared(name string) {
	s.Require().Eventually(func() bool {
		var policy v3.FrontendPolicy
		return s.IntTest().Client.Get(s.IntTest().Ctx, types.NamespacedName{Namespace: policyNamespace, Name: name}, &policy) == nil && len(policy.Status.Rules) == 0
	}, conditionTimeout, pollInterval, "unselected policy %s retains an active status", name)
}

func (s *FrontendPolicySuite) expectTrafficAndConfiguration(statusCode int, maxConnections int64) {
	s.Require().Eventually(func() bool {
		configuration, err := s.committedFrontend()
		return err == nil && strings.Contains(configuration, fmt.Sprintf("maxconn %d", maxConnections)) &&
			s.responseStatus("a.frontend-policy.example") == statusCode && s.responseStatus("b.frontend-policy.example") == statusCode
	}, conditionTimeout, pollInterval, "the shared frontend must commit maxconn=%d and serve HTTP %d for both listeners", maxConnections, statusCode)
}

func (s *FrontendPolicySuite) committedFrontend() (string, error) {
	configuration, err := os.ReadFile(filepath.Join(s.IntTest().HaproxyCfgDir, "haproxy.cfg"))
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("frontend hug_http_%d", s.IntTest().PortMap[31081])
	var selected bool
	var frontend strings.Builder
	for line := range strings.SplitSeq(string(configuration), "\n") {
		if line == name || strings.HasPrefix(line, name+" ") {
			selected = true
			continue
		}
		if !selected {
			continue
		}
		if strings.TrimSpace(line) == line && line != "" && !strings.HasPrefix(line, "#") {
			break
		}
		frontend.WriteString(line)
		frontend.WriteString("\n")
	}
	if !selected {
		return "", fmt.Errorf("frontend %q is not committed", name)
	}
	return frontend.String(), nil
}

func (s *FrontendPolicySuite) responseStatus(hostname string) int {
	statusCode, _ := s.responseStatusAndPolicyHeader(hostname)
	return statusCode
}

func (s *FrontendPolicySuite) responseStatusAndPolicyHeader(hostname string) (statusCode int, policyHeader string) {
	request, err := http.NewRequestWithContext(s.IntTest().Ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", s.IntTest().PortMap[31081]), nil)
	if err != nil {
		return 0, ""
	}
	request.Host, request.Close = hostname, true
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return 0, ""
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return response.StatusCode, response.Header.Get("X-Frontend-Policy")
}
