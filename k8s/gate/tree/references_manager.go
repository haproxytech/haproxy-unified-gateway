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
	"maps"
	"slices"

	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	objtypes "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/object-types"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type ReferenceManager struct {
	*ControllerStore
}

func NewReferenceManager(controllerStore *ControllerStore) *ReferenceManager {
	return &ReferenceManager{
		ControllerStore: controllerStore,
	}
}

// UpdateRefences refreshes the Secret references derived from Gateway listener
// TLS certificateRefs (consumed by the CertificateBuilder via ReferencedSecrets).
//
// The previous snapshot is taken on every call so the CertificateBuilder's
// current-vs-previous diff stays correct even on cycles without a rebuild. The
// reference set itself is fully rebuilt from the current Gateways only when a
// Gateway changed this cycle: a stateless rebuild avoids maintaining the reverse
// index incrementally, and the cost stays in-memory (the cert I/O is made
// incremental by the diff downstream).
func (rm *ReferenceManager) UpdateRefences() {
	rm.ReferencedObjects.PreviousReferencedSecrets = rm.ReferencedObjects.ReferencedSecrets.DeepCopy()

	// A ListenerSet change counts as much as a Gateway one: its entries carry
	// certificateRefs of their own, so a cycle triggered by a ListenerSet alone has
	// an index to rebuild. Without this the entry's Secret would only be indexed the
	// next time something happened to touch a Gateway.
	//
	// The attachment predicate reads the GatewayClass and Namespace stores too: a
	// ListenerSet first seen before its class or a policy-relevant Namespace is in the
	// tree is not indexed, and only a rebuild in the cycle that makes it attachable
	// gives its certificateRefs a chance to be indexed.
	if len(rm.ClusterStore.Updates.Gateways) == 0 &&
		len(rm.ClusterStore.Updates.ListenerSets) == 0 &&
		len(rm.ClusterStore.Updates.GatewayClasses) == 0 &&
		len(rm.ClusterStore.Updates.Namespaces) == 0 {
		return
	}

	rm.ReferencedObjects.ReferencedSecrets.CleanOwners()
	for _, gw := range rm.gatewaysForSecretRefs() {
		for _, listener := range gw.Spec.Listeners {
			if listener.TLS == nil {
				continue
			}
			for _, certRef := range listener.TLS.CertificateRefs {
				// We only accept v1.Secret
				if !utilsk8s.IsSecretGroupKindSupported(certRef) {
					continue
				}
				nsName := GetCertificateRefNamespacedName(certRef, gw.Namespace)
				ownerGVK := rm.ControllerStore.ExtractGVK(objtypes.ObjectTypeGateway)
				rm.ReferencedObjects.ReferencedSecrets.AddReferencedByUsingKeys(rm.Logger, nsName, gatewayListenerKey(client.ObjectKeyFromObject(gw), listener.Name), ownerGVK)
			}
		}
	}
	rm.addListenerSetSecretRefs()
}

// addListenerSetSecretRefs indexes the Secrets referenced by the entries of every
// ListenerSet that may attach to one of this controller's Gateways.
//
// Only those. A ListenerSet whose parent refuses it, or whose parent belongs to
// another controller, contributes no listener, so indexing its certificateRefs would
// make the certificate builder write a PEM to disk for a Secret nothing serves --
// reachable by anyone able to create a ListenerSet. The same predicate the
// contribution pass uses decides it here, which is why it lives on the store.
//
// The owner GVK is the ListenerSet's, never the parent Gateway's, and the default
// namespace for a certRef is the ListenerSet's own. Both follow GEP-1713: a
// ReferenceGrant naming a Gateway must not cover its ListenerSets, nor the converse,
// and the index is what the grant check is resolved against.
func (rm *ReferenceManager) addListenerSetSecretRefs() {
	ownerGVK := rm.ControllerStore.ExtractGVK(objtypes.ObjectTypeListenerSet)

	for _, listenerSet := range rm.ClusterStore.ListenerSets {
		if listenerSet == nil {
			continue
		}
		if rm.ControllerStore.attachmentOfListenerSetForRefs(listenerSet) != attachmentAllowed {
			continue
		}
		gwKey, _ := parentGatewayKey(listenerSet)
		lsKey := client.ObjectKeyFromObject(listenerSet)

		for _, entry := range listenerSet.Spec.Listeners {
			if entry.TLS == nil {
				continue
			}
			for _, certRef := range entry.TLS.CertificateRefs {
				if !utilsk8s.IsSecretGroupKindSupported(certRef) {
					continue
				}
				nsName := GetCertificateRefNamespacedName(certRef, listenerSet.Namespace)
				rm.ReferencedObjects.ReferencedSecrets.AddReferencedByUsingKeys(
					rm.Logger, nsName, listenerSetListenerKey(gwKey, lsKey, entry.Name), ownerGVK,
				)
			}
		}
	}
}

// gatewaysForSecretRefs returns the Gateways whose listener certificateRefs feed
// ReferencedSecrets: the real Gateways from the store, plus the synthetic ingress
// gateway. The synthetic gateway is deliberately kept out of ClusterStore.Gateways
// (which must stay a faithful mirror of real K8s objects); it is merged into a
// local copy here rather than polluting the store.
func (rm *ReferenceManager) gatewaysForSecretRefs() []*gatewayv1.Gateway {
	gateways := slices.Collect(maps.Values(rm.ClusterStore.Gateways))
	if synthetic := rm.syntheticGateway(); synthetic != nil {
		gateways = append(gateways, synthetic)
	}
	return gateways
}

// syntheticGateway returns the synthetic ingress gateway for this cycle, or nil if
// there is none. It is taken from Updates.Gateways when (re)injected this cycle,
// otherwise from the persisted GateTree: a full ReferencedSecrets rebuild can be
// triggered by an unrelated real Gateway change on a cycle where the synthetic
// gateway was not re-injected, and its certificateRefs must survive that rebuild.
func (rm *ReferenceManager) syntheticGateway() *gatewayv1.Gateway {
	if upd, ok := rm.ClusterStore.Updates.Gateways[syntheticGatewayNamespacedName]; ok && upd.NewObject != nil {
		return upd.NewObject
	}
	if treeGw, ok := rm.GateTree.Gateways[syntheticGatewayNamespacedName]; ok && treeGw != nil {
		return treeGw.K8sResource
	}
	return nil
}
