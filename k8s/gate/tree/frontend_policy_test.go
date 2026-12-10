// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package tree

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/protocols"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/stretchr/testify/require"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func newFrontendPolicyTestBuilder() *VirtualListenerBuilderImpl {
	policyKey := types.NamespacedName{Namespace: "platform", Name: "selected"}
	return &VirtualListenerBuilderImpl{ControllerStore: &ControllerStore{
		ClusterStore: store.NewClusterStore(), GateTree: NewGateTree(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), ControllerName: "example.com/hug",
		FrontendPolicyKey: &policyKey,
	}}
}

func addFrontendPolicyTestGateway(builder *VirtualListenerBuilderImpl, name string, port gatewayv1.PortNumber) {
	gatewayKey := types.NamespacedName{Namespace: "apps", Name: name}
	gateway := &gatewayv1.Gateway{
		Namespace: gatewayKey.Namespace, Name: name,
		Spec: gatewayv1.GatewaySpec{Listeners: []gatewayv1.Listener{{Name: "http", Port: port, Protocol: gatewayv1.HTTPProtocolType}}},
	}
	builder.ClusterStore.Gateways[gatewayKey] = gateway
	// The policy resolution reads membership from the tree, which the gateway
	// builder populates before it runs in production: a Gateway is manageable only
	// once its GatewayClass was accepted by this controller.
	builder.GateTree.Gateways[gatewayKey] = &Gateway{
		K8sResource: gateway, CheckValidGatewayClass: CheckResult{Valid: true},
	}
	listener := &Listener{
		K8sGatewayListener: &gateway.Spec.Listeners[0], OwnerKind: "Gateway",
		ListenerKey: gatewayListenerKey(gatewayKey, "http"), Valid: true,
	}
	virtualListener := NewVirtualListener(protocols.ProtocolCategoryInsecure, port)
	if existing := builder.GateTree.VirtualListeners[virtualListener.Name]; existing != nil {
		virtualListener = existing
	}
	virtualListener.Listeners = append(virtualListener.Listeners, listener)
	builder.GateTree.VirtualListeners[virtualListener.Name] = virtualListener
}

func frontendPolicyTestTarget(kind, name string, section *gatewayv1.SectionName) v3.FrontendPolicyTargetReference {
	return v3.FrontendPolicyTargetReference{
		Group: gatewayv1.GroupName, Kind: gatewayv1.Kind(kind),
		Namespace: new(gatewayv1.Namespace("apps")), Name: gatewayv1.ObjectName(name), SectionName: section,
	}
}

func installFrontendPolicyForTest(builder *VirtualListenerBuilderImpl, rules ...v3.FrontendPolicyRule) *v3.FrontendPolicy {
	policyKey := *builder.FrontendPolicyKey
	policy := &v3.FrontendPolicy{
		Namespace: policyKey.Namespace, Name: policyKey.Name, Generation: 3, UID: "policy-uid",
		Spec: v3.FrontendPolicySpec{Rules: rules},
	}
	builder.ClusterStore.FrontendPolicies[policyKey] = policy
	for _, rule := range rules {
		frontendKey := types.NamespacedName{Namespace: policy.Namespace, Name: string(rule.FrontendRef.Name)}
		if rule.FrontendRef.Namespace != nil {
			frontendKey.Namespace = string(*rule.FrontendRef.Namespace)
		}
		builder.ClusterStore.FrontendCRs[frontendKey] = &v3.Frontend{Namespace: frontendKey.Namespace, Name: frontendKey.Name, Generation: 2}
	}
	return policy
}

func frontendPolicyTestRule(name, frontendName string, targets ...v3.FrontendPolicyTargetReference) v3.FrontendPolicyRule {
	return v3.FrontendPolicyRule{
		Name: gatewayv1.SectionName(name), TargetRefs: targets,
		FrontendRef: v3.FrontendReference{Name: gatewayv1.ObjectName(frontendName)},
	}
}

func TestFrontendPolicyFirstRuleWinsAfterAliasResolution(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	addFrontendPolicyTestGateway(builder, "gateway-b", 8080)
	firstRule := frontendPolicyTestRule("first", "first-config", frontendPolicyTestTarget("Gateway", "gateway-a", new(gatewayv1.SectionName("http"))))
	secondRule := frontendPolicyTestRule("second", "second-config", frontendPolicyTestTarget("Gateway", "gateway-b", new(gatewayv1.SectionName("http"))))
	installFrontendPolicyForTest(builder, firstRule, secondRule)
	builder.resolveFrontendPolicyForVirtualListeners()
	listener := builder.GateTree.VirtualListeners["http_8080"]
	require.Equal(t, "first-config", listener.FrontendPolicyAttachment.FrontendCR.Name)
	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.Equal(t, metav1.ConditionTrue, policy.Status.Rules[0].Ancestors[0].Conditions[0].Status)
	refusal := policy.Status.Rules[1].Ancestors[0].Conditions[0]
	require.Equal(t, "Conflicted", refusal.Reason)
	require.Contains(t, refusal.Message, `"first"`)
	require.Equal(t, metav1.ConditionFalse, refusal.Status)
	// No grant is required: the administrative HugConf selected this policy.
	require.Nil(t, builder.ReferenceGrantManager)
}

func TestFrontendPolicyUnselectedObjectsAndRuleReordering(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	addFrontendPolicyTestGateway(builder, "gateway-b", 8080)
	policy := installFrontendPolicyForTest(builder,
		frontendPolicyTestRule("first", "first-config", frontendPolicyTestTarget("Gateway", "gateway-a", nil)),
		frontendPolicyTestRule("second", "second-config", frontendPolicyTestTarget("Gateway", "gateway-b", nil)))
	unselected := policy.DeepCopy()
	unselected.Name = "not-selected"
	builder.ClusterStore.FrontendPolicies[types.NamespacedName{Namespace: policy.Namespace, Name: unselected.Name}] = unselected
	builder.resolveFrontendPolicyForVirtualListeners()
	require.Len(t, builder.GateTree.FrontendPolicies, 1)
	listener := builder.GateTree.VirtualListeners["http_8080"]
	listener.FrontendPolicyAttachment = nil
	policy.Spec.Rules[0], policy.Spec.Rules[1] = policy.Spec.Rules[1], policy.Spec.Rules[0]
	builder.resolveFrontendPolicyForVirtualListeners()
	require.Equal(t, "second-config", listener.FrontendPolicyAttachment.FrontendCR.Name)
	builder.FrontendPolicyKey = nil
	listener.FrontendPolicyAttachment = nil
	builder.resolveFrontendPolicyForVirtualListeners()
	require.Empty(t, builder.GateTree.FrontendPolicies[types.NamespacedName{Namespace: "platform", Name: "selected"}].Status.Rules)
}

func TestFrontendPolicyReferenceFailuresAreReportedPerTarget(t *testing.T) {
	cases := []struct {
		name, reason   string
		target         v3.FrontendPolicyTargetReference
		removeFrontend bool
	}{
		{"gateway missing", "GatewayNotFound", frontendPolicyTestTarget("Gateway", "absent", nil), false},
		{"listener set missing", "ListenerSetNotFound", frontendPolicyTestTarget("ListenerSet", "absent", nil), false},
		{"listener missing", "SectionNotFound", frontendPolicyTestTarget("Gateway", "gateway", new(gatewayv1.SectionName("absent"))), false},
		{"frontend missing", "FrontendCRNotFound", frontendPolicyTestTarget("Gateway", "gateway", nil), true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			builder := newFrontendPolicyTestBuilder()
			addFrontendPolicyTestGateway(builder, "gateway", 8080)
			installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", testCase.target))
			if testCase.removeFrontend {
				clear(builder.ClusterStore.FrontendCRs)
			}
			builder.resolveFrontendPolicyForVirtualListeners()
			policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
			require.Equal(t, testCase.reason, policy.Status.Rules[0].Ancestors[0].Conditions[0].Reason)
			require.Nil(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment)
		})
	}
}

func TestFrontendPolicyUsesListenerSetOriginRatherThanParentGateway(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	listenerSetKey := types.NamespacedName{Namespace: "apps", Name: "contribution"}
	listenerSet := &gatewayv1.ListenerSet{Namespace: "apps", Name: "contribution"}
	listenerSet.Spec.Listeners = []gatewayv1.ListenerEntry{{Name: "http", Port: 8080, Protocol: gatewayv1.HTTPProtocolType}}
	builder.ClusterStore.ListenerSets[listenerSetKey] = listenerSet
	virtualListener := NewVirtualListener(protocols.ProtocolCategoryInsecure, 8080)
	virtualListener.Listeners = []*Listener{{
		OwnerKind: "ListenerSet", Valid: true,
		ListenerKey:                 listenerSetListenerKey(types.NamespacedName{Namespace: "infra", Name: "parent"}, listenerSetKey, "http"),
		K8sListenerSetListenerEntry: &listenerSet.Spec.Listeners[0],
	}}
	builder.GateTree.VirtualListeners[virtualListener.Name] = virtualListener
	installFrontendPolicyForTest(builder, frontendPolicyTestRule("contribution", "config", frontendPolicyTestTarget("ListenerSet", "contribution", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	require.NotNil(t, virtualListener.FrontendPolicyAttachment)
	ancestor := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status.Rules[0].Ancestors[0].AncestorRef
	require.Equal(t, gatewayv1.Kind("ListenerSet"), *ancestor.Kind)
	require.Equal(t, gatewayv1.Namespace("apps"), *ancestor.Namespace)
}

func TestFrontendPolicyProgrammingFeedbackAndCRSnapshots(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	conditions := &policy.Status.Rules[0].Ancestors[0].Conditions
	require.Equal(t, metav1.ConditionUnknown, apimeta.FindStatusCondition(*conditions, "Programmed").Status)
	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"},
		map[types.NamespacedName]int64{*builder.FrontendPolicyKey: policy.Generation}, errors.New("commit rejected"))
	require.Equal(t, "ApplicationFailed", apimeta.FindStatusCondition(*conditions, "Programmed").Reason)
	previousListener := builder.GateTree.VirtualListeners["http_8080"].DeepCopy()
	builder.GateTree.PreviousVirtualListeners = map[string]*VirtualListener{"http_8080": previousListener}
	builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment = nil
	builder.resolveFrontendPolicyForVirtualListeners()
	conditions = &builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status.Rules[0].Ancestors[0].Conditions
	require.Equal(t, "ApplicationFailed", apimeta.FindStatusCondition(*conditions, "Programmed").Reason,
		"a suspended replay must retain the last application error, not replace it with a generic pending status")
	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"}, nil, nil)
	require.Equal(t, metav1.ConditionTrue, apimeta.FindStatusCondition(*conditions, "Programmed").Status)
	stored := builder.ClusterStore.FrontendCRs[types.NamespacedName{Namespace: "platform", Name: "config"}]
	stored.Spec.DefaultBackend = "changed"
	require.Empty(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment.FrontendCR.Spec.DefaultBackend,
		"selection must snapshot, not alias, the store's model")
}

// A result describes the policy generation it submitted. A policy whose spec moved
// since must not be stamped from the late result.
func TestStaleFrontendPolicyResultDoesNotStampANewerSpec(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder,
		frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()

	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	policy.Generation = 5
	conditions := &policy.Status.Rules[0].Ancestors[0].Conditions

	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"},
		map[types.NamespacedName]int64{*builder.FrontendPolicyKey: 4}, errors.New("stale"))
	require.Equal(t, metav1.ConditionUnknown, apimeta.FindStatusCondition(*conditions, "Programmed").Status,
		"a result from generation 4 stamped the generation-5 spec")

	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"},
		map[types.NamespacedName]int64{*builder.FrontendPolicyKey: 5}, errors.New("current"))
	require.Equal(t, "ApplicationFailed", apimeta.FindStatusCondition(*conditions, "Programmed").Reason)
}

func TestFrontendPolicyIncompatibleRuleDoesNotReserveTheFrontend(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder,
		frontendPolicyTestRule("bad", "bad-config", frontendPolicyTestTarget("Gateway", "gateway", nil)),
		frontendPolicyTestRule("good", "good-config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.ClusterStore.FrontendCRs[types.NamespacedName{Namespace: "platform", Name: "bad-config"}].Spec.Mode = "tcp"
	builder.resolveFrontendPolicyForVirtualListeners()
	require.Equal(t, "good-config", builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment.FrontendCR.Name)
}

func TestHugConfSelectsOneFrontendPolicyAndDefaultsItsNamespace(t *testing.T) {
	builder := &HugConfBuilderImpl{
		ControllerStore: &ControllerStore{},
		hugConfNsName:   types.NamespacedName{Namespace: "platform", Name: "hugconf"},
	}
	builder.selectFrontendPolicyReferencedByHugConf(&v3.FrontendPolicyReference{Name: "first"})
	require.Equal(t, types.NamespacedName{Namespace: "platform", Name: "first"}, *builder.FrontendPolicyKey)
	builder.selectFrontendPolicyReferencedByHugConf(&v3.FrontendPolicyReference{Name: "second", Namespace: new(gatewayv1.Namespace("configuration"))})
	require.Equal(t, types.NamespacedName{Namespace: "configuration", Name: "second"}, *builder.FrontendPolicyKey)
	builder.selectFrontendPolicyReferencedByHugConf(nil)
	require.Nil(t, builder.FrontendPolicyKey)
}

// TestFrontendPolicyRefusedListenerNeverCarriesItsFrontendCR covers the chain the
// aggregation decides and the resolution must honour: a listener refused by a check --
// here a ListenerSet entry that never became a member of the VirtualListener, the way a
// hostname conflict leaves it -- cannot have the Frontend CR its rule selects applied.
// The rule is refused at selection, and the frontend keeps the configuration of the
// listener that is actually served.
func TestFrontendPolicyRefusedListenerNeverCarriesItsFrontendCR(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	// The ListenerSet exists in the store, but its entry is not among the listeners of
	// the VirtualListener: the aggregation left it out, as a conflict does.
	listenerSetKey := types.NamespacedName{Namespace: "apps", Name: "contribution"}
	builder.ClusterStore.ListenerSets[listenerSetKey] = &gatewayv1.ListenerSet{
		Namespace: listenerSetKey.Namespace, Name: listenerSetKey.Name,
		Spec: gatewayv1.ListenerSetSpec{Listeners: []gatewayv1.ListenerEntry{{
			Name: "shared", Port: 8080, Protocol: gatewayv1.HTTPProtocolType,
			Hostname: new(gatewayv1.Hostname("a.example")),
		}}},
	}
	installFrontendPolicyForTest(builder,
		frontendPolicyTestRule("served", "served-config", frontendPolicyTestTarget("Gateway", "gateway", nil)),
		frontendPolicyTestRule("refused", "refused-config", frontendPolicyTestTarget("ListenerSet", "contribution", new(gatewayv1.SectionName("shared")))))

	builder.resolveFrontendPolicyForVirtualListeners()

	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.Equal(t, metav1.ConditionTrue, apimeta.FindStatusCondition(policy.Status.Rules[0].Ancestors[0].Conditions, "Accepted").Status)
	refused := apimeta.FindStatusCondition(policy.Status.Rules[1].Ancestors[0].Conditions, "Accepted")
	require.Equal(t, metav1.ConditionFalse, refused.Status)
	require.Equal(t, "ListenerNotAccepted", refused.Reason,
		"a listener the aggregation left out is refused at selection, before any Frontend CR is considered")

	attachment := builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment
	require.NotNil(t, attachment)
	require.Equal(t, "served-config", attachment.FrontendCR.Name,
		"the configuration comes from the served listener, never from the refused one")
	require.Equal(t, gatewayv1.SectionName("served"), attachment.RuleName)
	require.Len(t, builder.GateTree.frontendPolicyStatusTargetsByVirtualListener, 1)
	require.Len(t, builder.GateTree.frontendPolicyStatusTargetsByVirtualListener["http_8080"].targets, 1,
		"the refused rule reports no programming feedback: it has no target to write into")
}

func TestFrontendPolicyWholeResourceTargetsAndSharedConfiguration(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	addFrontendPolicyTestGateway(builder, "gateway-b", 8080)
	gateway := builder.ClusterStore.Gateways[types.NamespacedName{Namespace: "apps", Name: "gateway-a"}]
	gateway.Spec.Listeners = append(gateway.Spec.Listeners, gatewayv1.Listener{Name: "unaccepted", Port: 8081, Protocol: gatewayv1.HTTPProtocolType})
	installFrontendPolicyForTest(builder,
		frontendPolicyTestRule("whole", "same-config", frontendPolicyTestTarget("Gateway", "gateway-a", nil)),
		frontendPolicyTestRule("alias", "same-config", frontendPolicyTestTarget("Gateway", "gateway-b", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.Len(t, policy.Status.Rules[0].Ancestors, 2)
	require.Equal(t, "ListenerNotAccepted", policy.Status.Rules[0].Ancestors[1].Conditions[0].Reason)
	require.Equal(t, metav1.ConditionTrue, policy.Status.Rules[1].Ancestors[0].Conditions[0].Status,
		"a second target selecting the same CR is not a competing configuration")
	require.Len(t, builder.GateTree.VirtualListeners, 1)
}

func addFrontendPolicyTestListenerSet(builder *VirtualListenerBuilderImpl, namespace, name string, port gatewayv1.PortNumber) {
	listenerSetKey := types.NamespacedName{Namespace: namespace, Name: name}
	listenerSet := &gatewayv1.ListenerSet{Namespace: namespace, Name: name}
	listenerSet.Spec.Listeners = []gatewayv1.ListenerEntry{{Name: "http", Port: port, Protocol: gatewayv1.HTTPProtocolType}}
	builder.ClusterStore.ListenerSets[listenerSetKey] = listenerSet
	// Contributed to a Gateway of this instance, which is what makes it a target of
	// a namespace selector; the contribution pass records that before the policy
	// resolution runs.
	treeListenerSet := NewListenerSet(listenerSet)
	treeListenerSet.Attachment = attachmentAllowed
	builder.GateTree.ListenerSets[listenerSetKey] = treeListenerSet
	virtualListener := NewVirtualListener(protocols.ProtocolCategoryInsecure, port)
	virtualListener.Listeners = []*Listener{{
		OwnerKind: "ListenerSet", Valid: true,
		ListenerKey:                 listenerSetListenerKey(types.NamespacedName{Namespace: namespace, Name: "parent"}, listenerSetKey, "http"),
		K8sListenerSetListenerEntry: &listenerSet.Spec.Listeners[0],
	}}
	builder.GateTree.VirtualListeners[virtualListener.Name] = virtualListener
}

func frontendPolicyNamespaceRule(name, frontendName string, namespaces ...gatewayv1.Namespace) v3.FrontendPolicyRule {
	return v3.FrontendPolicyRule{
		Name: gatewayv1.SectionName(name), TargetNamespaces: namespaces,
		FrontendRef: v3.FrontendReference{Name: gatewayv1.ObjectName(frontendName)},
	}
}

func TestFrontendPolicyNamespaceSelectorCoversEveryManagedResourceOfThatNamespace(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	addFrontendPolicyTestGateway(builder, "gateway-b", 8081)
	addFrontendPolicyTestListenerSet(builder, "apps", "contribution", 8082)
	// A resource of another namespace must stay out of the selector.
	otherGateway := &gatewayv1.Gateway{
		Namespace: "other", Name: "gateway-c",
		Spec: gatewayv1.GatewaySpec{Listeners: []gatewayv1.Listener{{Name: "http", Port: 8083, Protocol: gatewayv1.HTTPProtocolType}}},
	}
	builder.ClusterStore.Gateways[types.NamespacedName{Namespace: "other", Name: "gateway-c"}] = otherGateway
	installFrontendPolicyForTest(builder, frontendPolicyNamespaceRule("team-a", "config", "apps"))
	builder.resolveFrontendPolicyForVirtualListeners()

	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.Len(t, policy.Status.Rules[0].Ancestors, 3,
		"the selector expands to the Gateways then the ListenerSets of that namespace, one ancestor per listener")
	var ancestors []string
	for _, ancestor := range policy.Status.Rules[0].Ancestors {
		ancestors = append(ancestors, string(*ancestor.AncestorRef.Kind)+" "+string(*ancestor.AncestorRef.Namespace)+"/"+string(ancestor.AncestorRef.Name))
		require.Equal(t, metav1.ConditionTrue, ancestor.Conditions[0].Status)
	}
	require.Equal(t, []string{"Gateway apps/gateway-a", "Gateway apps/gateway-b", "ListenerSet apps/contribution"}, ancestors,
		"ancestor order must be deterministic, not map iteration order")
	for _, name := range []string{"http_8080", "http_8081", "http_8082"} {
		require.NotNil(t, builder.GateTree.VirtualListeners[name].FrontendPolicyAttachment, name)
	}
	require.Nil(t, builder.GateTree.VirtualListeners["http_8083"],
		"a Gateway of another namespace must not be captured by the selector")
}

func TestFrontendPolicyNamespaceSelectorReportsWhenItMatchesNothing(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyNamespaceRule("empty", "config", "absent"))
	builder.resolveFrontendPolicyForVirtualListeners()
	ancestor := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status.Rules[0].Ancestors[0]
	require.Equal(t, "NoTargets", ancestor.Conditions[0].Reason)
	require.Equal(t, gatewayv1.Kind("Namespace"), *ancestor.AncestorRef.Kind)
	require.Equal(t, gatewayv1.ObjectName("absent"), ancestor.AncestorRef.Name)
	require.Nil(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment)
}

func TestFrontendPolicyNamespaceSelectorDoesNotDuplicateAnExplicitTarget(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	addFrontendPolicyTestGateway(builder, "gateway-b", 8081)
	rule := frontendPolicyNamespaceRule("both", "config", "apps")
	rule.TargetRefs = []v3.FrontendPolicyTargetReference{frontendPolicyTestTarget("Gateway", "gateway-a", new(gatewayv1.SectionName("http")))}
	installFrontendPolicyForTest(builder, rule)
	builder.resolveFrontendPolicyForVirtualListeners()
	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.Len(t, policy.Status.Rules[0].Ancestors, 2,
		"a listener reached twice by one rule is reported once")
	require.Len(t, builder.GateTree.frontendPolicyStatusTargetsByVirtualListener["http_8080"].targets, 1,
		"the programming feedback must not be recorded twice for one listener")
}

func TestFrontendPolicyEarlierNamespaceRuleOutranksALaterExplicitTarget(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway-a", 8080)
	installFrontendPolicyForTest(builder,
		frontendPolicyNamespaceRule("namespace-first", "namespace-config", "apps"),
		frontendPolicyTestRule("explicit-later", "explicit-config", frontendPolicyTestTarget("Gateway", "gateway-a", new(gatewayv1.SectionName("http")))))
	builder.resolveFrontendPolicyForVirtualListeners()

	listener := builder.GateTree.VirtualListeners["http_8080"]
	require.Equal(t, "namespace-config", listener.FrontendPolicyAttachment.FrontendCR.Name)
	refusal := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status.Rules[1].Ancestors[0].Conditions[0]
	require.Equal(t, "Conflicted", refusal.Reason)
	require.Contains(t, refusal.Message, "namespace-first")
}

// storePublishedProgrammedOutcome pretends a previous process published what it
// applied for this policy, stamped at the given spec generation.
func storePublishedProgrammedOutcome(policy *v3.FrontendPolicy, observedGeneration int64) {
	policy.Status = v3.FrontendPolicyStatus{Rules: []v3.FrontendPolicyRuleStatus{{
		Name: "rule",
		Ancestors: []gatewayv1.PolicyAncestorStatus{{
			AncestorRef: gatewayv1.ParentReference{
				Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: new(gatewayv1.Kind("Gateway")),
				Namespace: new(gatewayv1.Namespace("apps")), Name: "gateway", SectionName: new(gatewayv1.SectionName("http")),
			},
			ControllerName: "example.com/hug",
			Conditions: []metav1.Condition{{
				Type: "Programmed", Status: metav1.ConditionTrue, Reason: "Programmed",
				Message: "applied by the previous process", ObservedGeneration: observedGeneration,
				LastTransitionTime: metav1.Now(),
			}},
		}},
	}}}
}

func publishedProgrammedCondition(t *testing.T, builder *VirtualListenerBuilderImpl) *metav1.Condition {
	t.Helper()
	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.NotNil(t, policy)
	require.Len(t, policy.Status.Rules, 1)
	require.Len(t, policy.Status.Rules[0].Ancestors, 1)
	return apimeta.FindStatusCondition(policy.Status.Rules[0].Ancestors[0].Conditions, "Programmed")
}

// TestFrontendPolicyConfigurationBuildFailureWithoutErrorPublishesNothing pins the
// guard: a build failure carries the reason it happened, so a nil error means nothing
// failed and must leave the status untouched instead of publishing an unjustified
// refusal -- or panicking while reading the message.
func TestFrontendPolicyConfigurationBuildFailureWithoutErrorPublishesNothing(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()

	builder.GateTree.PrepareFrontendPolicyStatusForConfigurationBuildFailure("http_8080", nil)

	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	conditions := &policy.Status.Rules[0].Ancestors[0].Conditions
	require.Equal(t, metav1.ConditionTrue, apimeta.FindStatusCondition(*conditions, "Accepted").Status,
		"a nil error must not turn the selection verdict into a refusal")
	require.Equal(t, metav1.ConditionUnknown, apimeta.FindStatusCondition(*conditions, "Programmed").Status)
}

// TestFrontendPolicyDeletedWhileSelectedLeavesNoStaleAttachment covers the association
// broken by the policy disappearing rather than by the selection being removed: the
// tree rebuilds its VirtualListeners from scratch, so the attachment goes with the
// policy and the frontend is composed again from the generated model alone. Nothing may
// keep pointing at the deleted object.
func TestFrontendPolicyDeletedWhileSelectedLeavesNoStaleAttachment(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	require.NotNil(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment)

	// A new cycle starts: the VirtualListeners map is rebuilt, and the policy is gone
	// from the store while HugConf still references it.
	builder.GateTree.PreviousVirtualListeners = builder.GateTree.VirtualListeners
	builder.GateTree.VirtualListeners = map[string]*VirtualListener{}
	virtualListener := builder.GateTree.PreviousVirtualListeners["http_8080"].DeepCopy()
	virtualListener.FrontendPolicyAttachment = nil
	builder.GateTree.VirtualListeners["http_8080"] = virtualListener
	delete(builder.ClusterStore.FrontendPolicies, *builder.FrontendPolicyKey)

	builder.resolveFrontendPolicyForVirtualListeners()

	require.Nil(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment,
		"a deleted policy must not leave an attachment pointing at it")
	require.Empty(t, builder.GateTree.FrontendPolicies,
		"there is no object left to publish a status on")
	require.Empty(t, builder.GateTree.frontendPolicyStatusTargetsByVirtualListener)
}

// TestFrontendPolicyConfigurationBuildFailurePublishesInvalidConfiguration pins the
// difference between the two refusals: a Frontend CR that cannot be composed into a
// frontend model was never submitted, so its targets must not be told that HAProxy
// rejected an application.
func TestFrontendPolicyConfigurationBuildFailurePublishesInvalidConfiguration(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()

	builder.GateTree.PrepareFrontendPolicyStatusForConfigurationBuildFailure(
		"http_8080", errors.New("frontend platform/config requests mode \"http\", listener requires \"tcp\""),
	)

	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	conditions := &policy.Status.Rules[0].Ancestors[0].Conditions
	accepted := apimeta.FindStatusCondition(*conditions, "Accepted")
	programmed := apimeta.FindStatusCondition(*conditions, "Programmed")
	require.Equal(t, metav1.ConditionFalse, accepted.Status)
	require.Equal(t, "InvalidConfiguration", accepted.Reason)
	require.Equal(t, metav1.ConditionFalse, programmed.Status)
	require.Equal(t, "InvalidConfiguration", programmed.Reason,
		"nothing was submitted, so the policy must not claim HAProxy refused the configuration")
	require.Contains(t, programmed.Message, "listener requires")
}

// TestFrontendPolicyApplicationOutcomeSurvivesTheSnapshotCopy pins the reason for the
// custom JSON form of the attachment: VirtualListener.DeepCopy copies through
// encoding/json, so an outcome that is not marshalled would be silently forgotten and
// the next cycle would report a failed frontend as pending.
func TestFrontendPolicyApplicationOutcomeSurvivesTheSnapshotCopy(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"}, nil, errors.New("commit rejected"))

	copied := builder.GateTree.VirtualListeners["http_8080"].DeepCopy()

	require.NotNil(t, copied.FrontendPolicyAttachment)
	require.Equal(t, frontendPolicyConfigurationRejected, copied.FrontendPolicyAttachment.configurationOutcome.state,
		"a copy must not claim the configuration was never reported")
	require.Equal(t, "commit rejected", copied.FrontendPolicyAttachment.configurationOutcome.failureMessage)
}

// TestFrontendPolicyRestartKeepsTheOutcomePublishedForThisGeneration covers what a
// restart must not do: republish Pending for an outcome the object already records
// for the spec generation being resolved. The recomputation has no memory of that
// outcome; the object does, and the generation says it is still current.
func TestFrontendPolicyRestartKeepsTheOutcomePublishedForThisGeneration(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	policy := installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	storePublishedProgrammedOutcome(policy, policy.Generation)

	builder.resolveFrontendPolicyForVirtualListeners()

	condition := publishedProgrammedCondition(t, builder)
	require.Equal(t, metav1.ConditionTrue, condition.Status)
	require.Equal(t, "Programmed", condition.Reason)
}

// TestFrontendPolicyRestartIgnoresAnOutcomePublishedForAnOlderGeneration is the
// other half: a condition stamped before the spec moved says nothing about what the
// current spec asks for, so the listener is pending again until it is applied.
func TestFrontendPolicyRestartIgnoresAnOutcomePublishedForAnOlderGeneration(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	policy := installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	storePublishedProgrammedOutcome(policy, policy.Generation-1)

	builder.resolveFrontendPolicyForVirtualListeners()

	condition := publishedProgrammedCondition(t, builder)
	require.Equal(t, metav1.ConditionUnknown, condition.Status)
	require.Equal(t, "Pending", condition.Reason)
}

// TestFrontendPolicyNamespaceSelectorIgnoresResourcesOfAnotherController covers what a
// namespace selector may spend its budget on: a Gateway this instance does not manage
// never becomes a result, so it cannot push the rule past its limit and withdraw the
// configuration of the listeners this instance does serve.
func TestFrontendPolicyNamespaceSelectorIgnoresResourcesOfAnotherController(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	installFrontendPolicyForTest(builder, frontendPolicyNamespaceRule("rule", "config", "apps"))
	builder.resolveFrontendPolicyForVirtualListeners()
	require.NotNil(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment)

	// A new cycle starts, and the namespace fills up with Gateways answered by another
	// controller: sixteen of them are enough to exhaust a rule's result budget.
	builder.GateTree.PreviousVirtualListeners = builder.GateTree.VirtualListeners
	builder.GateTree.VirtualListeners = map[string]*VirtualListener{}
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	for index := range 16 {
		name := fmt.Sprintf("foreign-%d", index)
		key := types.NamespacedName{Namespace: "apps", Name: name}
		foreignGateway := &gatewayv1.Gateway{
			Namespace: key.Namespace, Name: name,
			Spec: gatewayv1.GatewaySpec{
				GatewayClassName: "another-controller",
				Listeners:        []gatewayv1.Listener{{Name: "http", Port: gatewayv1.PortNumber(9000 + index), Protocol: gatewayv1.HTTPProtocolType}},
			},
		}
		builder.ClusterStore.Gateways[key] = foreignGateway
		builder.GateTree.Gateways[key] = &Gateway{
			K8sResource:            foreignGateway,
			CheckValidGatewayClass: CheckResult{Valid: false},
		}
	}

	builder.resolveFrontendPolicyForVirtualListeners()

	require.NotNil(t, builder.GateTree.VirtualListeners["http_8080"].FrontendPolicyAttachment,
		"resources of another controller must not withdraw the configuration of ours")
	policy := builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey]
	require.Equal(t, metav1.ConditionTrue, apimeta.FindStatusCondition(policy.Status.Rules[0].Ancestors[0].Conditions, "Accepted").Status)
	require.Len(t, policy.Status.Rules[0].Ancestors, 1, "only our Gateway is reported")
}

// TestFrontendPolicyDoesNotReuseAnOutcomeAfterItsConfigurationChanges covers the
// meaning of a stored outcome: it belongs to one configuration. A Frontend CR edit
// leaves the policy generation untouched, so the generation cannot be the evidence
// that the stored success still describes what is about to be applied.
func TestFrontendPolicyDoesNotReuseAnOutcomeAfterItsConfigurationChanges(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	policy := installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"}, nil, nil)
	policy.Status = builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status

	builder.GateTree.PreviousVirtualListeners = builder.GateTree.VirtualListeners
	builder.GateTree.VirtualListeners = map[string]*VirtualListener{}
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	frontendCR := builder.ClusterStore.FrontendCRs[types.NamespacedName{Namespace: "platform", Name: "config"}]
	frontendCR.Generation++
	frontendCR.Spec.Maxconn = new(int64(4321))

	builder.resolveFrontendPolicyForVirtualListeners()

	programmed := apimeta.FindStatusCondition(
		builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status.Rules[0].Ancestors[0].Conditions, "Programmed")
	require.Equal(t, metav1.ConditionUnknown, programmed.Status,
		"new content is pending until its own application result arrives")
}

// TestFrontendPolicyIgnoresAnOutcomePublishedByAnotherController covers the other
// evidence a restart has: the stored status. A policy is shared, so its ancestors
// also carry verdicts of controllers that are not this one, and their success is not
// ours to republish.
func TestFrontendPolicyIgnoresAnOutcomePublishedByAnotherController(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	policy := installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	storePublishedProgrammedOutcome(policy, policy.Generation)
	policy.Status.Rules[0].Ancestors[0].ControllerName = "another.example/controller"

	builder.resolveFrontendPolicyForVirtualListeners()

	programmed := apimeta.FindStatusCondition(
		builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status.Rules[0].Ancestors[0].Conditions, "Programmed")
	require.Equal(t, metav1.ConditionUnknown, programmed.Status,
		"another controller's success says nothing about this one's application")
}

// TestFrontendPolicyClearsAPolicyDeselectedWhileTheControllerWasDown covers the memory
// a restart does not have: the set of policies to forget was taken from the previous
// cycle, so a selection removed while the process was down left the former policy
// advertising a configuration that no longer exists.
func TestFrontendPolicyClearsAPolicyDeselectedWhileTheControllerWasDown(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	policy := installFrontendPolicyForTest(builder, frontendPolicyTestRule("rule", "config", frontendPolicyTestTarget("Gateway", "gateway", nil)))
	builder.resolveFrontendPolicyForVirtualListeners()
	builder.GateTree.PrepareFrontendPolicyProgrammedConditionsAfterApply([]string{"http_8080"}, nil, nil)
	policy.Status = builder.GateTree.FrontendPolicies[*builder.FrontendPolicyKey].Status
	policyKey := types.NamespacedName{Namespace: policy.Namespace, Name: policy.Name}

	// The process restarts with no memory, and HugConf no longer selects the policy.
	builder.GateTree = NewGateTree()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	builder.FrontendPolicyKey = nil
	builder.resolveFrontendPolicyForVirtualListeners()

	clearance, scheduled := builder.GateTree.FrontendPolicies[policyKey]
	require.True(t, scheduled, "a policy still carrying our ancestors must be cleared")
	require.Empty(t, clearance.Status.Rules, "an empty snapshot is what withdraws our ancestors")
}

// TestFrontendPolicyLeavesUntouchedPoliciesAlone is the other half of that cleanup: a
// policy this instance never spoke about owes it nothing, and an empty snapshot there
// would comment on a resource it never configured.
func TestFrontendPolicyLeavesUntouchedPoliciesAlone(t *testing.T) {
	builder := newFrontendPolicyTestBuilder()
	addFrontendPolicyTestGateway(builder, "gateway", 8080)
	foreignKey := types.NamespacedName{Namespace: "platform", Name: "not-ours"}
	builder.ClusterStore.FrontendPolicies[foreignKey] = &v3.FrontendPolicy{
		Namespace: foreignKey.Namespace, Name: foreignKey.Name, UID: "foreign-uid", Generation: 1,
		Status: v3.FrontendPolicyStatus{Rules: []v3.FrontendPolicyRuleStatus{{
			Name: "rule",
			Ancestors: []gatewayv1.PolicyAncestorStatus{{
				AncestorRef: gatewayv1.ParentReference{Name: "gateway"}, ControllerName: "another.example/controller",
			}},
		}}},
	}

	builder.resolveFrontendPolicyForVirtualListeners()

	_, scheduled := builder.GateTree.FrontendPolicies[foreignKey]
	require.False(t, scheduled)
}

func TestFrontendPolicyChangesArePartOfVirtualListenerEquality(t *testing.T) {
	first := NewVirtualListener(protocols.ProtocolCategoryInsecure, 8080)
	first.FrontendPolicyAttachment = &FrontendPolicyAttachment{FrontendCR: &v3.Frontend{Namespace: "platform", Name: "config"}}
	second := first.DeepCopy()
	require.True(t, first.Equal(second))
	second.FrontendPolicyAttachment.FrontendCR.Spec.DefaultBackend = "new-backend"
	require.False(t, first.Equal(second), "a CR-only change must rebuild an otherwise unchanged listener")
}
