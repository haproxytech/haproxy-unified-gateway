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
	"context"
	"fmt"
	"log/slog"
	"sync"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	rc "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/routes"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/references"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8s.io/apimachinery/pkg/types"
)

type TreeUpdate[T any] struct {
	OldTreeResource *T
	Status          store.Status
}

type Builder interface {
	ComputeTreeUpdates()
	CleanTreeUpdates()
}

// GateTree is a Graph-like representation of Gateway API resources.
type GateTree struct {
	// FrontendPolicies holds, per policy, a copy of the object whose Status is what
	// the cycle's resolution concluded for it: the policy HugConf selects and that
	// was resolved, plus any policy whose acceptance must be cleared because it is
	// no longer selected. The live objects stay in the cluster store; these copies
	// exist so the status writer holds an immutable snapshot, as the tree's other
	// nodes do for their own conditions.
	FrontendPolicies map[types.NamespacedName]*v3.FrontendPolicy
	// frontendPolicyStatusTargetsByVirtualListener records, per VirtualListener, where
	// an application outcome is published. The resolution fixes that position once, so
	// publishing does not have to find the policy again, nor re-derive the ancestor it
	// has to write into.
	frontendPolicyStatusTargetsByVirtualListener map[string]*frontendPolicyStatusTargets
	// GatewayClasses holds the GatewayClasses resource that are accepted and ignored
	GatewayClasses           map[types.NamespacedName]*GatewayClass
	Gateways                 map[types.NamespacedName]*Gateway
	Secrets                  map[types.NamespacedName]*Secret
	HTTPRoutes               map[types.NamespacedName]*HTTPRoute
	TLSRoutes                map[types.NamespacedName]*TLSRoute
	TCPRoutes                map[types.NamespacedName]*TCPRoute
	Services                 map[types.NamespacedName]*Service
	VirtualListeners         map[string]*VirtualListener // map[virtualListener.name()]VirtualListener
	PreviousVirtualListeners map[string]*VirtualListener // map[virtualListener.name()]VirtualListener
	Global                   *Global
	Defaults                 *DefaultsCR
	ReferenceGrants          map[types.NamespacedName]*ReferenceGrant
	// ListenerSets holds the ListenerSets of the cluster. Their listeners are not
	// here: each is contributed to the merged list of its parent Gateway.
	ListenerSets map[types.NamespacedName]*ListenerSet
	// mu protects the listener conditions: the batch goroutine writes them in
	// applyBatchFeedback and ApplyConfirmedPortHolds, while the status updater
	// reads them under RLockFeedbackView.
	// Batches are serialized, so there is one writer at a time.
	mu sync.RWMutex
}

type ReferencedObjects struct {
	//  ReferencedSecrets includes the GatewayClasses that are references by Gateways Listeners
	// Owners are Listeners
	ReferencedSecrets         references.ReferencedBy[listenerKey]
	PreviousReferencedSecrets references.ReferencedBy[listenerKey]
}

type CheckResult struct {
	Conditions generic.Conditions
	// If Valid = true, then Conditions should be empty
	// If Valid = false:
	// - Conditions are set if there is an invalid check
	// - Conditions is empty if the check does not make sense (for example no listener status for an invalid Gateway)
	Valid bool
	// RejectRoute asks for Accepted False instead of dropping only the rule
	RejectRoute bool
}

type CheckResultRoute struct {
	Conditions rc.RouteConditions
	// If Valid = true, then Conditions should be empty
	// If Valid = false:
	// - Conditions are set if there is an invalid check
	// - Conditions is empty if the check does not make sense (for example no listener status for an invalid Gateway)
	Valid   bool
	Managed bool
}

func NewGateTree() *GateTree {
	return &GateTree{
		GatewayClasses:   make(map[types.NamespacedName]*GatewayClass),
		Gateways:         make(map[types.NamespacedName]*Gateway),
		Secrets:          make(map[types.NamespacedName]*Secret),
		HTTPRoutes:       make(map[types.NamespacedName]*HTTPRoute),
		TLSRoutes:        make(map[types.NamespacedName]*TLSRoute),
		TCPRoutes:        make(map[types.NamespacedName]*TCPRoute),
		Services:         make(map[types.NamespacedName]*Service),
		VirtualListeners: make(map[string]*VirtualListener),
		ReferenceGrants:  make(map[types.NamespacedName]*ReferenceGrant),
		ListenerSets:     make(map[types.NamespacedName]*ListenerSet),
	}
}

// TreeResource is a constraint that permits any of the tree's resource types.
type TreeResource interface {
	GatewayClass | Gateway | Secret | HTTPRoute | Service | TLSRoute | TCPRoute | Global | DefaultsCR | ReferenceGrant | ListenerSet
}

type TreeObject[T TreeResource] interface {
	GetTreeStatus() *TreeUpdate[T]
	SetTreeStatus(TreeUpdate[T])
	DeepCopy() *T
}

// TreeResourcePointer is a constraint for a pointer to a tree resource
// that implements the TreeObject interface.
type TreeResourcePointer[T TreeResource] interface {
	*T
	TreeObject[T]
}

func NewReferencedObjects() *ReferencedObjects {
	return &ReferencedObjects{
		ReferencedSecrets:         references.NewReferencedBy[listenerKey]("secret"),
		PreviousReferencedSecrets: references.NewReferencedBy[listenerKey]("secret"),
	}
}

// func addIndirectFromReferenced[OWNED client.Object, OWNER client.Object](
// 	ownedUpdate store.Update[OWNED],
// 	referencedBy references.ReferencedBy,
// 	ownerMap map[client.ObjectKey]OWNER,
// 	updateMap map[client.ObjectKey]store.Update[OWNER],
// 	ownergvk schema.GroupVersionKind,
// 	ownerKeyTransformer func(client.ObjectKey) client.ObjectKey,
// ) {
// 	var owned OWNED
// 	switch ownedUpdate.Status {
// 	case store.StatusUpserted:
// 		owned = ownedUpdate.NewObject
// 	case store.StatusDeleted:
// 		owned = ownedUpdate.OldObject
// 	}

// 	ownerKeys := referencedBy.ReferencedBy(owned, ownergvk)

// 	for ownerKey := range ownerKeys {
// 		if ownerKeyTransformer != nil {
// 			ownerKey = ownerKeyTransformer(ownerKey)
// 		}
// 		owner := ownerMap[ownerKey]
// 		if _, alreadyPresent := updateMap[ownerKey]; alreadyPresent {
// 			continue
// 		}
// 		updateMap[ownerKey] = store.Update[OWNER]{
// 			NewObject: owner,
// 			OldObject: owner, // indirect update
// 			Status:    store.StatusUpserted,
// 			Indirect:  true,
// 		}
// 	}
// }

func cleanTreeUpdates[T TreeResource, R TreeResourcePointer[T]](resourceMap map[types.NamespacedName]R) {
	for key, resource := range resourceMap {
		status := resource.GetTreeStatus()
		if status.Status == store.StatusDeleted {
			delete(resourceMap, key)
			continue
		}
		status.Status = ""
		status.OldTreeResource = nil
	}
}

func setResourceStatus[T TreeResource, R TreeResourcePointer[T]](
	logger *slog.Logger,
	treeResource R,
	logObj client.Object,
	status store.Status,
) {
	logMessage := fmt.Sprintf("%T %s", *treeResource, status)

	logger.LogAttrs(context.Background(), slog.LevelDebug, logMessage,
		logging.LogAttrObjectKey(logObj))

	treeResource.GetTreeStatus().Status = status
	treeResource.GetTreeStatus().OldTreeResource = treeResource.DeepCopy()
}
