// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package contract holds the value types shared by the Gate tree and the
// Gate/applier diff contract. It is a leaf package: it must not import tree,
// status, handler, store or applier packages.
package contract

import (
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The kinds that can declare a listener. They name the "from" side of a
// ReferenceGrant, so they are the API's spelling and not ours: a grant is
// matched on this string.
const (
	kindGateway     gatewayv1.Kind = "Gateway"
	kindListenerSet gatewayv1.Kind = "ListenerSet"

	// OwnerKindGateway and OwnerKindListenerSet are the values a Listener's OwnerKind
	// carries. They live in the contract because an apply result is keyed by them.
	OwnerKindGateway     = kindGateway
	OwnerKindListenerSet = kindListenerSet
)

// ObservedOwner names a resource a frontend was programmed against: the Gateway it serves,
// or the ListenerSet that declared one of the entries it serves.
type ObservedOwner struct {
	Kind gatewayv1.Kind
	Key  types.NamespacedName
}

// String names an owner in one token: its kind, then its namespaced name.
func (o ObservedOwner) String() string {
	return string(o.Kind) + "/" + o.Key.String()
}

// MarshalText is what lets a map of owners be marshalled at all.
//
// The apply result is logged as a whole, and it travels to the controller as this map, and
// encoding/json refuses a map whose member name is not a string: without this the log reports
// "object member name must be a string" instead of the generations it was handed. The old
// shape -- a map keyed by NamespacedName, which has no MarshalText either -- had the same
// failure, so this is not new to the per-owner routing.
func (o ObservedOwner) MarshalText() ([]byte, error) {
	return []byte(o.String()), nil
}

// ObservedGenerationsByOwner maps each owner a section was programmed from -- a
// Gateway, a route -- to the generation of that owner the programming was made
// from. The owner is what the map is keyed on, hence the name.
type ObservedGenerationsByOwner map[ObservedOwner]int64
