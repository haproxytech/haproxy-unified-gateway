// Copyright 2025 HAProxy Technologies LLC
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
	"log/slog"
	"testing"

	genericconditions "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestRemovedParentsRemarkDependentRoutes(t *testing.T) {
	for _, change := range []string{"deleted ListenerSet", "missing new parent", "wrong new kind", "deleted Gateway"} {
		t.Run(change, func(t *testing.T) {
			f := newRebuiltGatewayFixture(t)
			logger := slog.New(slog.DiscardHandler)
			ls := f.controllerStore.GateTree.ListenerSets[client.ObjectKey{Namespace: "tenant", Name: "ls"}]
			switch change {
			case "deleted ListenerSet":
				ls.SetAsDeleted(logger)
			case "missing new parent", "wrong new kind":
				next := ls.K8sResource.DeepCopy()
				if change == "missing new parent" {
					next.Spec.ParentRef.Name = "absent"
				} else {
					next.Spec.ParentRef.Kind = new(gatewayv1.Kind("Service"))
				}
				ls.SetAsUpserted(logger, next)
			case "deleted Gateway":
				for _, gw := range f.controllerStore.GateTree.Gateways {
					gw.TreeStatus.Status = store.StatusDeleted
				}
			}

			f.builder.markRoutesOfRebuiltGateways()

			assert.Contains(t, f.controllerStore.ClusterStore.Updates.HTTPRoutes, f.viaListenerSetKey)
			assert.Contains(t, f.controllerStore.ClusterStore.Updates.TLSRoutes, f.tlsViaListenerSetKey)
			assert.NotContains(t, f.controllerStore.ClusterStore.Updates.HTTPRoutes, f.elsewhereKey)
		})
	}
}

func TestDeletedListenerSetRemarksUnmanagedRoutesWithoutOverwritingDeletion(t *testing.T) {
	f := newRebuiltGatewayFixture(t)
	ls := f.controllerStore.GateTree.ListenerSets[client.ObjectKey{Namespace: "tenant", Name: "ls"}]
	ls.SetAsDeleted(slog.New(slog.DiscardHandler))
	f.controllerStore.UnmanagedGateTree.HTTPRoutes = f.controllerStore.GateTree.HTTPRoutes
	f.controllerStore.GateTree.HTTPRoutes = nil
	f.controllerStore.ClusterStore.Updates.TLSRoutes[f.tlsViaListenerSetKey] = store.Update[*gatewayv1.TLSRoute]{Status: store.StatusDeleted}

	f.builder.markRoutesOfRebuiltGateways()

	assert.Contains(t, f.controllerStore.ClusterStore.Updates.HTTPRoutes, f.viaListenerSetKey)
	assert.Equal(t, store.StatusDeleted, f.controllerStore.ClusterStore.Updates.TLSRoutes[f.tlsViaListenerSetKey].Status)
}

func TestDeletedListenerSetRouteIsRecheckedInTheSameCycle(t *testing.T) {
	f := newRouteAttachFixture(t)
	f.store.UnmanagedGateTree = NewGateTree()
	route := f.route(f.listenerSetParentRef(nil))
	route.processChecks(*f.store)
	route.validateRoute()
	require.True(t, route.Valid)
	routeKey := client.ObjectKeyFromObject(route.K8sResource)
	f.store.GateTree.HTTPRoutes = map[client.ObjectKey]*HTTPRoute{routeKey: route}
	f.treeLs.SetAsDeleted(f.store.Logger)
	f.treeGw.TreeStatus.Status = store.StatusUpserted

	gatewayBuilder := &GatewayBuilderImpl{ControllerStore: f.store}
	gatewayBuilder.markRoutesOfRebuiltGateways()
	update, found := f.store.ClusterStore.Updates.HTTPRoutes[routeKey]
	require.True(t, found, "the route must be checked before the deleted ListenerSet is reaped")
	routeBuilder := &HTTPRouteBuilderImpl{ControllerStore: f.store}
	routeBuilder.computeTreeGatewayUpdate(routeKey, update)
	route.validateRoute()

	assert.False(t, route.Valid)
	assert.True(t, route.CheckParentRefs.Managed, "a deleted parent still owes a refusal in this cycle")
	conds, found := route.CheckParentRefs.Conditions.Conditions.Get(f.listenerSetParentRef(nil))
	require.True(t, found)
	assert.Equal(t, rc.ConditionNotAcceptedNoMatchingParent(), conds)
}

// A route that loses its last valid parent reports only the refusal.
// Rule errors belong to the spec that had them, not to the next generation.
func TestRefusedRouteDoesNotReportRuleErrorsOfThePreviousSpec(t *testing.T) {
	f := newRouteAttachFixture(t)
	f.store.UnmanagedGateTree = NewGateTree()
	f.store.GateTree.HTTPRoutes = map[client.ObjectKey]*HTTPRoute{}
	builder := &HTTPRouteBuilderImpl{ControllerStore: f.store}
	routeKey := client.ObjectKey{Namespace: "tenant", Name: "route"}
	accepted := f.listenerSetParentRef(new(gatewayv1.SectionName("contributed")))
	refused := f.listenerSetParentRef(new(gatewayv1.SectionName("missing")))
	spec := gatewayv1.HTTPRouteSpec{
		ParentRefs: []gatewayv1.ParentReference{accepted},
		Rules: []gatewayv1.HTTPRouteRule{{Matches: []gatewayv1.HTTPRouteMatch{{
			Path: &gatewayv1.HTTPPathMatch{Value: new("/bad\npath")},
		}}}},
	}
	apply := func(generation int64, spec gatewayv1.HTTPRouteSpec) *HTTPRoute {
		f.store.ClusterStore.Updates = store.NewClusterUpdates()
		f.store.ClusterStore.Updates.HTTPRoutes[routeKey] = store.Update[*gatewayv1.HTTPRoute]{
			NewObject: &gatewayv1.HTTPRoute{Namespace: routeKey.Namespace, Name: routeKey.Name, Generation: generation, Spec: spec},
			Status:    store.StatusUpserted,
		}
		builder.ComputeTreeUpdates()
		return f.store.GateTree.HTTPRoutes[routeKey]
	}

	// Generation 1: the parent accepts the route, the rule has an invalid path.
	route := apply(1, spec)
	acceptedCond, _ := route.Conditions.GetCondition(
		genericconditions.ConditionType(gatewayv1.RouteConditionAccepted), accepted)
	assert.Equal(t, metav1.ConditionFalse, acceptedCond.Status)
	assert.Contains(t, acceptedCond.Message, "rule 0: invalid path")

	// Generation 2: the path is fixed, but the parent section no longer exists.
	spec.ParentRefs[0] = refused
	spec.Rules[0].Matches[0].Path.Value = new("/good")
	route = apply(2, spec)

	require.False(t, route.Valid)
	refusedCond, _ := route.Conditions.GetCondition(
		genericconditions.ConditionType(gatewayv1.RouteConditionAccepted), refused)
	assert.Equal(t, metav1.ConditionFalse, refusedCond.Status)
	assert.Equal(t, string(gatewayv1.RouteReasonNoMatchingParent), refusedCond.Reason)
	assert.NotContains(t, refusedCond.Message, "rule 0")
}
