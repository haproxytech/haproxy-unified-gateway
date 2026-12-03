// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package status

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func frontendPolicyStatusForTest(controllerName gatewayv1.GatewayController) v3.FrontendPolicyStatus {
	return v3.FrontendPolicyStatus{Rules: []v3.FrontendPolicyRuleStatus{{
		Name: "http",
		Ancestors: []gatewayv1.PolicyAncestorStatus{{
			AncestorRef:    gatewayv1.ParentReference{Name: "gateway", Kind: new(gatewayv1.Kind("Gateway"))},
			ControllerName: controllerName,
			Conditions:     []metav1.Condition{{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted", LastTransitionTime: metav1.Now()}},
		}},
	}}}
}

func TestFrontendPolicyStatusPreservesOtherControllersAndRejectsStaleSnapshots(t *testing.T) {
	policy := &v3.FrontendPolicy{
		Name: "policy", Namespace: "platform", UID: "uid", Generation: 2,
		Status: frontendPolicyStatusForTest("other.example/controller"),
	}
	snapshot := policy.DeepCopy()
	snapshot.Status = frontendPolicyStatusForTest("example.com/hug")
	patcher := &frontendPolicyStatusPatcher{snapshot: snapshot, controllerName: "example.com/hug"}
	require.NoError(t, patcher.SetStatus(policy))
	require.Len(t, policy.Status.Rules[0].Ancestors, 2)
	require.Equal(t, gatewayv1.GatewayController("other.example/controller"), policy.Status.Rules[0].Ancestors[0].ControllerName)
	equal, err := patcher.StatusEqual(policy)
	require.NoError(t, err)
	require.True(t, equal, "a repeated status must not produce an update loop")
	policy.Generation++
	snapshot.Status.Rules = nil
	require.NoError(t, patcher.SetStatus(policy))
	require.Len(t, policy.Status.Rules[0].Ancestors, 2, "an older generation must not clear a current status")
	policy.Generation = snapshot.Generation
	policy.UID = "new-occurrence"
	require.NoError(t, patcher.SetStatus(policy))
	require.Len(t, policy.Status.Rules[0].Ancestors, 2, "a deleted and recreated policy must not receive its predecessor's status")
}

func TestFrontendPolicyStatusWriterCapturesAnImmutableSnapshot(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v3.AddToScheme(scheme))
	policy := &v3.FrontendPolicy{Name: "policy", Namespace: "platform", UID: "uid", Generation: 1}
	kubernetesClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(policy).WithObjects(policy).Build()
	updater := &StatusUpdaterImpl{config: StatusUpdaterConf{
		client: kubernetesClient, controllerName: "example.com/hug", logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		extractGVK: func(client.Object) schema.GroupVersionKind { return v3.SchemeGroupVersion.WithKind("FrontendPolicy") },
	}}
	policy.Status = frontendPolicyStatusForTest("example.com/hug")
	writes := updater.PrepareFrontendPolicyStatusUpdate(map[types.NamespacedName]*v3.FrontendPolicy{{Namespace: "platform", Name: "policy"}: policy})
	policy.Status.Rules[0].Ancestors[0].Conditions[0].Status = metav1.ConditionFalse
	for _, write := range writes {
		write(context.Background())
	}
	var stored v3.FrontendPolicy
	require.NoError(t, kubernetesClient.Get(context.Background(), client.ObjectKeyFromObject(policy), &stored))
	require.Equal(t, metav1.ConditionTrue, stored.Status.Rules[0].Ancestors[0].Conditions[0].Status)
}

// TestFrontendPolicyStatusDropsTheRulesTheSpecNoLongerDeclares covers the bound the
// CRD puts on a policy status: a rule the spec no longer declares cannot be reported,
// and carrying another controller's entry for it forward would eventually push the
// merged status past sixteen rules -- at which point the API server refuses the whole
// status, this controller's entries included.
func TestFrontendPolicyStatusDropsTheRulesTheSpecNoLongerDeclares(t *testing.T) {
	policy := &v3.FrontendPolicy{Name: "policy", Namespace: "platform", UID: "uid", Generation: 3}
	for index := range 16 {
		foreignRule := frontendPolicyStatusForTest("another.example/controller").Rules[0]
		foreignRule.Name = gatewayv1.SectionName(fmt.Sprintf("renamed-%d", index))
		policy.Status.Rules = append(policy.Status.Rules, foreignRule)
	}
	snapshot := policy.DeepCopy()
	snapshot.Status = frontendPolicyStatusForTest("example.com/hug")
	snapshot.Status.Rules[0].Name = "current"
	patcher := &frontendPolicyStatusPatcher{snapshot: snapshot, controllerName: "example.com/hug"}

	require.NoError(t, patcher.SetStatus(policy))

	require.Len(t, policy.Status.Rules, 1, "only the rule the current spec declares is reportable")
	require.Equal(t, gatewayv1.SectionName("current"), policy.Status.Rules[0].Name)
}

// TestFrontendPolicyStatusDropsTheRulesTheSpecNoLongerDeclaresButKeepsTheRest covers
// the case the cleanup must not break: a rule still declared keeps the ancestors of
// the other controllers that reported on it.
func TestFrontendPolicyStatusDropsTheRulesTheSpecNoLongerDeclaresButKeepsTheRest(t *testing.T) {
	policy := &v3.FrontendPolicy{Name: "policy", Namespace: "platform", UID: "uid", Generation: 4}
	keptRule := frontendPolicyStatusForTest("another.example/controller").Rules[0]
	keptRule.Ancestors[0].AncestorRef.Name = "gateway"
	policy.Status.Rules = append(policy.Status.Rules, keptRule)
	snapshot := policy.DeepCopy()
	snapshot.Status = frontendPolicyStatusForTest("example.com/hug")
	snapshot.Status.Rules[0].Name = "http"
	patcher := &frontendPolicyStatusPatcher{snapshot: snapshot, controllerName: "example.com/hug"}

	require.NoError(t, patcher.SetStatus(policy))

	require.Len(t, policy.Status.Rules, 1)
	require.Len(t, policy.Status.Rules[0].Ancestors, 2, "the foreign ancestor of a declared rule survives")
}

// staleOnceGetter serves one object read before a competing write and the live object
// afterwards: the interleaving a controller meets when its cache has not caught up.
type staleOnceGetter struct {
	client.Client
	stale  *v3.FrontendPolicy
	served bool
}

func (getter *staleOnceGetter) Get(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if !getter.served {
		getter.served = true
		*obj.(*v3.FrontendPolicy) = *getter.stale.DeepCopy()
		return nil
	}
	return getter.Client.Get(ctx, key, obj)
}

// TestFrontendPolicyStatusPatchRefusesAStaleRead covers what preserving another
// controller's ancestors actually requires: a merge built from an object read before
// their write must not be applied, or the patch replaces the list and erases them.
func TestFrontendPolicyStatusPatchRefusesAStaleRead(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v3.AddToScheme(scheme))
	policy := &v3.FrontendPolicy{Name: "policy", Namespace: "platform", UID: "uid", Generation: 2}
	kubernetesClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(policy).WithObjects(policy).Build()
	extractGVK := func(client.Object) schema.GroupVersionKind {
		return v3.SchemeGroupVersion.WithKind("FrontendPolicy")
	}

	// Our read happens first: this is the object our merge would be built from.
	var staleRead v3.FrontendPolicy
	require.NoError(t, kubernetesClient.Get(context.Background(), client.ObjectKeyFromObject(policy), &staleRead))

	// Another controller publishes its ancestor before our patch is sent.
	otherSnapshot := policy.DeepCopy()
	otherSnapshot.Status = frontendPolicyStatusForTest("another.example/controller")
	require.NoError(t, (&frontendPolicyStatusPatcher{snapshot: otherSnapshot, controllerName: "another.example/controller"}).SetStatus(policy))
	require.NoError(t, kubernetesClient.Status().Patch(context.Background(), policy, client.MergeFrom(&staleRead)))

	snapshot := policy.DeepCopy()
	snapshot.Status = frontendPolicyStatusForTest("example.com/hug")
	params := StatusUpdateParams[*v3.FrontendPolicy]{
		Object: &v3.FrontendPolicy{}, NsName: client.ObjectKeyFromObject(policy),
		StatusPatcher:  &frontendPolicyStatusPatcher{snapshot: snapshot, controllerName: "example.com/hug"},
		Getter:         &staleOnceGetter{Client: kubernetesClient, stale: &staleRead},
		StatusUpdater:  kubernetesClient.Status(),
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		extractGVK:     extractGVK,
		OptimisticLock: true,
	}

	applied, err := TryPatchStatusFunc(params)(context.Background())
	require.NoError(t, err)
	require.False(t, applied, "a patch built from a stale read must conflict instead of overwriting")

	var stored v3.FrontendPolicy
	require.NoError(t, kubernetesClient.Get(context.Background(), client.ObjectKeyFromObject(policy), &stored))
	require.Equal(t, gatewayv1.GatewayController("another.example/controller"), stored.Status.Rules[0].Ancestors[0].ControllerName,
		"the ancestor that landed first must survive")
}
