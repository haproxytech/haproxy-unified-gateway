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
	"cmp"
	"context"
	"log/slog"
	"slices"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

var _ Builder = &VirtualListenerBuilderImpl{}

type VirtualListenerBuilderImpl struct {
	*ControllerStore
}

func NewVirtualListenerBuilder(controllerStore *ControllerStore) Builder {
	return &VirtualListenerBuilderImpl{
		ControllerStore: controllerStore,
	}
}

func (b *VirtualListenerBuilderImpl) ComputeTreeUpdates() {
	// Store the previous VirtualListeners before computing the new ones,
	// to be able to detect which VirtualListeners are deletedand which are created or updated
	b.ControllerStore.GateTree.PreviousVirtualListeners = b.ControllerStore.GateTree.VirtualListeners
	// And re-initialize the current VirtualListeners map to compute the new state
	b.ControllerStore.GateTree.VirtualListeners = make(map[string]*VirtualListener)

	// One VirtualListener per port, gathering every listener on that port that is in
	// no conflict, whichever Gateway declares it.
	for port, conflictsOnThisPort := range b.ControllerStore.conflictsByPort {
		// The category comes from the port, which is where it is decided: the first
		// listener to claim a port fixes it, and every other listener on that port
		// either matches it or conflicts on protocol. It used to be read off the
		// first non-conflicting entry met while ranging over the map -- a "first"
		// that map iteration makes arbitrary, and which only ever gave the right
		// answer because the protocol pass guarantees a single category per port.
		virtualListener := NewVirtualListener(b.ControllerStore.protocolCategoryByPort[port], port)

		for key, conflicts := range conflictsOnThisPort {
			if conflicts.any() {
				continue
			}

			// Get the listener from the gateway
			listener := b.listenerFor(key)
			if listener == nil {
				continue
			}

			// Skip invalid listeners
			if !listener.Valid {
				b.logSkippedListener(listener)
				continue
			}

			// Check the Gateway validity before adding the listener to the virtual listener
			// Only add a VirtualListener if the Gateway it belongs to is valid
			gateway := b.ControllerStore.GetGatewayForListener(listener)
			if gateway == nil || !gateway.Valid {
				b.Logger.LogAttrs(
					context.Background(), slog.LevelInfo, "Skipping invalid listener as invalid Gateway",
					logging.LogAttrKey(listener.Key().GatewayKey),
					slog.String("listener", string(listener.Name())),
				)
				continue
			}
			// Add the listener to the virtual listener
			listener.VirtualListenerName = VirtualListenerName(virtualListener.Name)
			virtualListener.Listeners = append(virtualListener.Listeners, listener)
		}

		// A port whose every listener conflicts, or whose listeners all belong to an
		// invalid Gateway, gets no frontend.
		if len(virtualListener.Listeners) > 0 {
			b.GateTree.VirtualListeners[virtualListener.Name] = virtualListener
		}
	}

	// Sort the listeners in each VirtualListener for consistent ordering
	for _, vl := range b.GateTree.VirtualListeners {
		slices.SortStableFunc(vl.Listeners, func(a, b *Listener) int {
			return cmp.Compare(a.Name(), b.Name())
		})
	}

	// Resolve the instance-selected policy before comparing the listener snapshots:
	// a Frontend CR update alone must reprogram its consumers.
	b.resolveFrontendPolicyForVirtualListeners()
	// Update TreeStatus by comparing with PreviousVirtualListeners
	b.updateVirtualListenerTreeStatus()
}

// logSkippedListener reports a listener that will get no frontend.
//
// The listener of the synthetic Ingress gateway is told apart on purpose. It is
// the one frontend that carries every Ingress this controller serves, so refusing
// it drops a whole class of services rather than the listeners of one Gateway,
// and nothing is published about it: that Gateway has no object in the cluster,
// so there is no status to read the cause from. Its refusal is therefore a
// warning, and it names the cause and how many Ingresses are affected. For any
// other Gateway the status carries that, and the line stays informational.
//
// It is emitted on every cycle the listener is refused in, like the line it
// replaced: a port misconfiguration lasts until a flag is changed, and repeating
// it is what keeps it visible.
func (b *VirtualListenerBuilderImpl) logSkippedListener(listener *Listener) {
	attrs := []slog.Attr{
		logging.LogAttrKey(listener.Key().OwnerKey()),
		slog.String("listener", string(listener.Name())),
	}
	level := slog.LevelInfo
	msg := "Skipping invalid listener"

	if gateway := b.ControllerStore.GetGatewayForListener(listener); gateway != nil && gateway.GatewayForIngress {
		level = slog.LevelWarn
		msg = "Skipping a listener of the synthetic Ingress gateway: the Ingress traffic it carries is dropped"
		attrs = append(attrs, slog.Int("ingresses", b.countIngressesServed()))
		// Only the port check explains itself here: every other refusal of a
		// Gateway listener reaches the operator through the published status.
		if cause := listener.CheckPort.Conditions.GetMessage(generic.ConditionType(gatewayv1.ListenerConditionAccepted)); cause != "" {
			attrs = append(attrs, slog.String("cause", cause))
		}
	}

	b.Logger.LogAttrs(context.Background(), level, msg, attrs...)
}

// countIngressesServed counts the Ingresses this instance serves, which is what a
// refused Ingress frontend would have carried.
func (b *VirtualListenerBuilderImpl) countIngressesServed() int {
	served := 0
	for _, ingress := range b.ControllerStore.ClusterStore.Ingresses {
		if ingress == nil {
			continue
		}
		if b.ControllerStore.isIngressClassSupported(
			utils.PointerDefaultValueIfNil(ingress.Spec.IngressClassName),
			b.ControllerStore.IngressClass, b.ControllerStore.EmptyIngressClass,
		) {
			served++
		}
	}
	return served
}

// updateVirtualListenerTreeStatus compares current VirtualListeners with PreviousVirtualListeners
// and updates the TreeStatus accordingly.
func (b *VirtualListenerBuilderImpl) updateVirtualListenerTreeStatus() {
	// Mark new or updated VirtualListeners
	for name, currentVL := range b.GateTree.VirtualListeners {
		prevVL, existedBefore := b.GateTree.PreviousVirtualListeners[name]

		if !existedBefore {
			// New VirtualListener
			currentVL.SetAsCreated(b.Logger)
		} else if !currentVL.Equal(prevVL) {
			// VirtualListener was updated
			currentVL.SetAsUpserted(b.Logger)
		}
	}

	// Mark deleted VirtualListeners (in previous but not in current)
	for name, prevVL := range b.GateTree.PreviousVirtualListeners {
		if _, exists := b.GateTree.VirtualListeners[name]; !exists {
			// VirtualListener was deleted
			// copy previous VirtualListener
			prev := prevVL.DeepCopy()
			prev.SetAsDeleted(b.Logger)
			b.GateTree.VirtualListeners[name] = prev
		}
	}
}

func (b *VirtualListenerBuilderImpl) CleanTreeUpdates() {
	cleanVirtualListenerTreeUpdates(b.GateTree.VirtualListeners)
	cleanVirtualListenerTreeUpdates(b.UnmanagedGateTree.VirtualListeners)
}

func cleanVirtualListenerTreeUpdates(resourceMap map[string]*VirtualListener) {
	for key, resource := range resourceMap {
		status := resource.Status
		if status == store.StatusDeleted {
			delete(resourceMap, key)
			continue
		}
		resource.Status = store.StatusUnchanged
	}
}
