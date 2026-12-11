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

package status

import (
	"context"
	"log/slog"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/tree"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func listenerConditions(resolvedRefs metav1.ConditionStatus, reason, message string) generic.Conditions {
	return generic.Conditions{
		generic.ConditionType(gatewayv1.ListenerConditionAccepted): {
			Type: generic.ConditionType(gatewayv1.ListenerConditionAccepted), Status: metav1.ConditionTrue,
			Reason: "Accepted", Message: "Listener is accepted", ObservedGeneration: 1,
		},
		generic.ConditionType(gatewayv1.ListenerConditionProgrammed): {
			Type: generic.ConditionType(gatewayv1.ListenerConditionProgrammed), Status: metav1.ConditionTrue,
			Reason: "Programmed", Message: "Listener is programmed", ObservedGeneration: 1,
		},
		generic.ConditionType(gatewayv1.ListenerConditionResolvedRefs): {
			Type: generic.ConditionType(gatewayv1.ListenerConditionResolvedRefs), Status: resolvedRefs,
			Reason: reason, Message: message, ObservedGeneration: 1,
		},
	}
}

// The apply feedback republishes the Gateway status from the tree. It must not
// patch only Programmed on a copy read earlier: a merge patch replaces the
// listeners array, so a stale copy would put back a ResolvedRefs value that a
// concurrent status write already replaced.
func TestFeedbackStatusUpdateKeepsResolvedRefsFromTheTree(t *testing.T) {
	gwKey := types.NamespacedName{Namespace: "infra", Name: "gw"}
	live := &gatewayv1.Gateway{
		Namespace: gwKey.Namespace, Name: gwKey.Name,
		Status: gatewayv1.GatewayStatus{
			Listeners: []gatewayv1.ListenerStatus{
				{Name: "https", Conditions: listenerConditions(
					metav1.ConditionTrue, "ResolvedRefs", "Listener references have been resolved").ToMetav1Conditions()},
			},
		},
	}

	httpsConditions := listenerConditions(
		metav1.ConditionFalse, "InvalidCertificateRef",
		"Secret infra/offload does not exist")
	httpsConditions[generic.ConditionType(gatewayv1.ListenerConditionProgrammed)] = generic.Condition{
		Type: generic.ConditionType(gatewayv1.ListenerConditionProgrammed), Status: metav1.ConditionFalse,
		Reason: "Invalid", Message: "Listener is not programmed", ObservedGeneration: 1,
	}
	treeGateway := &tree.Gateway{
		K8sResource: live.DeepCopy(),
		Valid:       true,
		Listeners: map[string]*tree.Listener{"https": {
			K8sResource: gatewayv1.Listener{Name: "https", Protocol: gatewayv1.HTTPSProtocolType},
			Valid:       false,
			Conditions:  httpsConditions,
		}},
	}

	scheme := runtime.NewScheme()
	require.NoError(t, gatewayv1.Install(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&gatewayv1.Gateway{}).
		WithObjects(live).Build()
	updater := &StatusUpdaterImpl{config: StatusUpdaterConf{
		logger: slog.Default(), client: c, extractGVK: testExtractGVK,
	}}

	result := diffs.HaproxyConfResult{
		GatewayObservedGenerations: diffs.GatewayObservedGenerations{gwKey: 1},
	}
	updates := updater.PrepareFeedbackStatusUpdate(result,
		map[types.NamespacedName]*tree.Gateway{gwKey: treeGateway})
	require.Len(t, updates, 1)
	for _, write := range updates {
		write(context.Background())
	}

	got := &gatewayv1.Gateway{}
	require.NoError(t, c.Get(context.Background(), gwKey, got))
	https := got.Status.Listeners[0]
	for _, cond := range https.Conditions {
		if cond.Type != string(gatewayv1.ListenerConditionResolvedRefs) {
			continue
		}
		require.Equal(t, metav1.ConditionFalse, cond.Status,
			"the feedback write must publish the tree's ResolvedRefs, not the stale read's")
		require.Equal(t, "InvalidCertificateRef", cond.Reason)
		return
	}
	t.Fatal("ResolvedRefs condition missing from the written status")
}

// testExtractGVK is all these tests need from the type resolver: the kind of the
// objects they write a status on.
func testExtractGVK(obj client.Object) schema.GroupVersionKind {
	if _, ok := obj.(*gatewayv1.Gateway); ok {
		return schema.GroupVersionKind{Group: gatewayv1.GroupVersion.Group, Version: gatewayv1.GroupVersion.Version, Kind: "Gateway"}
	}
	return schema.GroupVersionKind{}
}
