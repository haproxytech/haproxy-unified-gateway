// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package diffs

import (
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/contract"
)

// The owner types are declared in the leaf contract package and exposed here as
// aliases so the diff contract keeps its API without depending on the tree.
type (
	ObservedOwner              = contract.ObservedOwner
	ObservedGenerationsByOwner = contract.ObservedGenerationsByOwner
)

const (
	OwnerKindGateway     = contract.OwnerKindGateway
	OwnerKindListenerSet = contract.OwnerKindListenerSet
)
