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
package tree

import (
	"errors"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The staleness guard on the Gateway branch: a listener declared by the Gateway
// answers to the Gateway's generation, and a result from an older attempt must
// not overwrite the condition a newer one published.
func TestStaleGatewayResultDoesNotStampANewerListener(t *testing.T) {
	f := newVerdictFixture(t, true)
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "http", Port: 80, Protocol: gatewayv1.HTTPProtocolType,
		},
		Conditions: make(generic.Conditions),
		OwnerKind:  OwnerKindGateway,
		Valid:      true,
	}
	// A previous attempt at the Gateway's current generation published
	// Programmed=True.
	listener.Conditions[programmedType] = generic.Condition{
		Type:               programmedType,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: 7,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)

	// A stale attempt (generation 6) failed; it describes an older spec.
	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 6},
		errors.New("stale"),
	)

	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status, "a stale result stamped a newer spec")
	assert.Equal(t, int64(7), programmed.ObservedGeneration)

	// A current attempt (generation 7) failed and stamps the failure.
	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		errors.New("current"),
	)
	programmed = conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	require.Equal(t, metav1.ConditionFalse, programmed.Status)
}
