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
	"fmt"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
		nil,
		ListenerFeedbackApply)
	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status, "a stale result stamped a newer spec")
	assert.Equal(t, int64(7), programmed.ObservedGeneration)

	// A current attempt (generation 7) failed and stamps the failure.
	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		errors.New("current"),
		nil,
		ListenerFeedbackApply)
	programmed = conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	require.Equal(t, metav1.ConditionFalse, programmed.Status)
}

// A listener cannot be reported Programmed=True while the Gateway Service
// backing its port does not carry that port: the condition reports
// Programmed=False (not Unknown, which would force a frontend reprogram) with
// the reason, and becomes Programmed once the port is published.
func TestUnpublishedServicePortHoldsListenerNotProgrammed(t *testing.T) {
	f := newVerdictFixture(t, true)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)
	observed := ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7}
	unpublished := UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("injected"), UnpublishedConfirmedMissing)}

	f.store.GateTree.UpdateListenerProgrammedConditions(f.store.Logger, observed, nil, unpublished, ListenerFeedbackApply)
	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status,
		"a listener whose Service port is not published cannot be Programmed")
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
	assert.Contains(t, programmed.Message, "Gateway Service port 9300 is not published")

	f.store.GateTree.UpdateListenerProgrammedConditions(f.store.Logger, observed, nil, nil, ListenerFeedbackApply)
	programmed = conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status,
		"once the port is published the listener is Programmed again")
}

// A listener already published Programmed=True at the same generation is not
// downgraded by a transient failure to confirm its port (e.g. a Service list
// error): the port was confirmed when the condition was stamped.
func TestPublishedTrueListenerSurvivesAnUnconfirmedPort(t *testing.T) {
	f := newVerdictFixture(t, true)
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	before := generic.Condition{
		Type:               programmedType,
		Status:             metav1.ConditionTrue,
		Reason:             string(gatewayv1.ListenerReasonProgrammed),
		Message:            "Listener is programmed in Haproxy",
		ObservedGeneration: 7,
	}
	listener.Conditions[programmedType] = before
	f.gw.Listeners = append(f.gw.Listeners, listener)

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		nil,
		UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("could not list HUG services"), UnpublishedUnconfirmed)},
		ListenerFeedbackApply)
	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, before, programmed, "the whole published Programmed=True condition must be preserved")
}

// A confirmed missing port is not transient: an already Programmed=True
// listener must be downgraded, or a removed Service port would never surface.
func TestConfirmedMissingPortDowngradesAPublishedListener(t *testing.T) {
	f := newVerdictFixture(t, true)
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	listener.Conditions[programmedType] = generic.Condition{
		Type:               programmedType,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: 7,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		nil,
		UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("missing"), UnpublishedConfirmedMissing)},
		ListenerFeedbackApply)

	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
}

// Replaying a remembered apply success must not stamp a listener whose current
// condition is Pending at the same generation: a newer configuration cycle is
// waiting for its own apply result.
func TestReplaySkipsPendingListener(t *testing.T) {
	f := newVerdictFixture(t, true)
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions: generic.Conditions{
			programmedType: {
				Type: programmedType, Status: metav1.ConditionUnknown,
				Reason:             string(gatewayv1.ListenerReasonPending),
				Message:            "Listener is pending Haproxy programmation",
				ObservedGeneration: 7,
			},
		},
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)
	observed := ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7}

	f.store.GateTree.UpdateListenerProgrammedConditions(f.store.Logger, observed, nil, nil, ListenerFeedbackReplay)

	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionUnknown, programmed.Status,
		"replaying an older success must not answer the pending apply")
	assert.Equal(t, string(gatewayv1.ListenerReasonPending), programmed.Reason)

	// The apply result itself still stamps the listener.
	f.store.GateTree.UpdateListenerProgrammedConditions(f.store.Logger, observed, nil, nil, ListenerFeedbackApply)
	programmed = conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status)
}

// An apply failure takes precedence over an unpublished Service port: the
// listener reports the apply error, not the port hold.
func TestApplyErrorTakesPrecedenceOverUnpublishedPort(t *testing.T) {
	for _, kind := range []UnpublishedKind{UnpublishedConfirmedMissing, UnpublishedUnconfirmed} {
		t.Run(fmt.Sprintf("kind=%d", kind), func(t *testing.T) {
			f := newVerdictFixture(t, true)
			programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
			listener := &Listener{
				K8sGatewayListener: &gatewayv1.Listener{
					Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
				},
				Conditions:          make(generic.Conditions),
				VirtualListenerName: "tcp_9300",
				OwnerKind:           OwnerKindGateway,
				Valid:               true,
			}
			listener.Conditions[programmedType] = generic.Condition{
				Type: programmedType, Status: metav1.ConditionTrue, ObservedGeneration: 7,
			}
			f.gw.Listeners = append(f.gw.Listeners, listener)

			f.store.GateTree.UpdateListenerProgrammedConditions(
				f.store.Logger,
				ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
				errors.New("apply failed"),
				UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("missing"), kind)},
				ListenerFeedbackApply)

			programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
			assert.Equal(t, metav1.ConditionFalse, programmed.Status,
				"a transient port hold must not preserve a listener whose apply failed")
			assert.Equal(t, string(gatewayv1.ListenerReasonInvalid), programmed.Reason)
			assert.Equal(t, "apply failed", programmed.Message)
		})
	}
}

// The transient preservation only applies to a Programmed=True condition at
// the same generation; an older published condition describes a previous spec.
func TestTransientHoldDoesNotPreserveAnOlderGeneration(t *testing.T) {
	f := newVerdictFixture(t, true)
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	listener.Conditions[programmedType] = generic.Condition{
		Type: programmedType, Status: metav1.ConditionTrue, ObservedGeneration: 6,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		nil,
		UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("could not list HUG services"), UnpublishedUnconfirmed)},
		ListenerFeedbackApply)

	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
	assert.Equal(t, int64(7), programmed.ObservedGeneration)
}

// A nil Err must not drop the publication or leave an empty reason: the
// listener is still held with a readable message.
func TestUnpublishedPortWithNilErrorStillHoldsListener(t *testing.T) {
	f := newVerdictFixture(t, true)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions:          make(generic.Conditions),
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)
	unpublished := UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, nil, UnpublishedUnconfirmed)}

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		nil,
		unpublished,
		ListenerFeedbackApply)

	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
	assert.Contains(t, programmed.Message, "9300")
	assert.NotEmpty(t, programmed.Message)
	assert.True(t, unpublished.RequiresRetry(), "an unconfirmed failure is retryable")
}

// ApplyConfirmedPortHolds covers the ListenerSet owner loop: a preserved
// Programmed=True entry is downgraded and its owner/generation returned.
func TestApplyConfirmedPortHoldsListenerSetOwner(t *testing.T) {
	f := newVerdictFixture(t, true)
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	f.addListenerSet("tenant", "ls", attachmentAllowed, 11, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", true, metav1.ConditionTrue)
	entry.Valid = true
	entry.VirtualListenerName = "http_8080"
	entry.Conditions.SetGeneration(11)

	changed := f.store.GateTree.ApplyConfirmedPortHolds(
		t.Context(), f.store.Logger,
		UnpublishedPorts{"http_8080": NewUnpublishedPort(8080, errors.New("missing"), UnpublishedConfirmedMissing)},
	)

	programmed := conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)
	assert.Equal(t, ObservedGenerationsByOwner{
		{Kind: OwnerKindListenerSet, Key: lsKey}: 11,
	}, changed)
}

// ApplyConfirmedPortHolds retains a preserved Programmed=True for a transient
// hold and ignores a condition from an older generation.
func TestApplyConfirmedPortHoldsTransientAndStaleGeneration(t *testing.T) {
	newListener := func(gen int64) *Listener {
		programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
		return &Listener{
			K8sGatewayListener: &gatewayv1.Listener{
				Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
			},
			Conditions: generic.Conditions{
				programmedType: {
					Type: programmedType, Status: metav1.ConditionTrue,
					Reason:             string(gatewayv1.ListenerReasonProgrammed),
					Message:            "Listener is programmed in Haproxy",
					ObservedGeneration: gen,
				},
			},
			VirtualListenerName: "tcp_9300",
			OwnerKind:           OwnerKindGateway,
			Valid:               true,
		}
	}

	t.Run("transient hold preserves Programmed=True", func(t *testing.T) {
		f := newVerdictFixture(t, true)
		listener := newListener(7)
		f.gw.Listeners = append(f.gw.Listeners, listener)

		changed := f.store.GateTree.ApplyConfirmedPortHolds(
			t.Context(), f.store.Logger,
			UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("list failed"), UnpublishedUnconfirmed)},
		)

		assert.Empty(t, changed)
		assert.Equal(t, metav1.ConditionTrue,
			conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed)).Status)
	})

	t.Run("older generation is not downgraded", func(t *testing.T) {
		f := newVerdictFixture(t, true)
		listener := newListener(6)
		f.gw.Listeners = append(f.gw.Listeners, listener)

		changed := f.store.GateTree.ApplyConfirmedPortHolds(
			t.Context(), f.store.Logger,
			UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("missing"), UnpublishedConfirmedMissing)},
		)

		assert.Empty(t, changed)
		assert.Equal(t, metav1.ConditionTrue,
			conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed)).Status)
	})
}

func TestUnpublishedPortsEqual(t *testing.T) {
	missing := NewUnpublishedPort(9300, errors.New("missing"), UnpublishedConfirmedMissing)
	otherErr := NewUnpublishedPort(9300, errors.New("other"), UnpublishedConfirmedMissing)
	unconfirmed := NewUnpublishedPort(9300, errors.New("missing"), UnpublishedUnconfirmed)
	otherPort := NewUnpublishedPort(9400, errors.New("missing"), UnpublishedConfirmedMissing)

	tests := []struct {
		name  string
		a, b  UnpublishedPorts
		equal bool
	}{
		{name: "nil and empty are equal", a: nil, b: UnpublishedPorts{}, equal: true},
		{name: "same entry", a: UnpublishedPorts{"vl": missing}, b: UnpublishedPorts{"vl": missing}, equal: true},
		{name: "different error text", a: UnpublishedPorts{"vl": missing}, b: UnpublishedPorts{"vl": otherErr}, equal: false},
		{name: "different kind", a: UnpublishedPorts{"vl": missing}, b: UnpublishedPorts{"vl": unconfirmed}, equal: false},
		{name: "different port", a: UnpublishedPorts{"vl": missing}, b: UnpublishedPorts{"vl": otherPort}, equal: false},
		{name: "different key", a: UnpublishedPorts{"a": missing}, b: UnpublishedPorts{"b": missing}, equal: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.equal, tc.a.Equal(tc.b))
			assert.Equal(t, tc.equal, tc.b.Equal(tc.a))
		})
	}
}

// An invalid ListenerSet entry carrying the PortNotPublished reason must not
// count as pending: it is refused, not waiting for publication.
func TestInvalidListenerSetEntryPortNotPublishedIsNotPending(t *testing.T) {
	f := newVerdictFixture(t, true)
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	f.addListenerSet("tenant", "ls", attachmentAllowed, 11, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", false, metav1.ConditionFalse)
	entry.Conditions.MergeOverrideConditions(entryConditions(t, conditions.VerdictPortNotPublished, "missing"))
	f.builder.ComputeTreeUpdates()

	treeLs := f.store.GateTree.ListenerSets[lsKey]
	programmed := conditionOf(t, treeLs.Conditions, string(gatewayv1.ListenerSetConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, string(gatewayv1.ListenerSetReasonListenersNotValid), programmed.Reason)
	assert.Equal(t, "One or more listeners of this ListenerSet are not programmed", programmed.Message)
}

func TestUnpublishedPortMergeAndValid(t *testing.T) {
	perm := NewUnpublishedPort(9300, errors.New("perm"), UnpublishedPermanentFailure)
	confirmed := NewUnpublishedPort(9300, errors.New("missing"), UnpublishedConfirmedMissing)
	unconfirmed := NewUnpublishedPort(9300, errors.New("unconfirmed"), UnpublishedUnconfirmed)

	merged := confirmed.Merge(perm)
	assert.Equal(t, UnpublishedPermanentFailure, merged.Kind(), "permanent failure must dominate")
	assert.ErrorContains(t, merged.Error(), "perm")
	assert.ErrorContains(t, merged.Error(), "missing")

	assert.Equal(t, UnpublishedConfirmedMissing, unconfirmed.Merge(confirmed).Kind())
	assert.Equal(t, UnpublishedConfirmedMissing, confirmed.Merge(unconfirmed).Kind())
	assert.Equal(t, int32(9400), NewUnpublishedPort(9400, errors.New("x"), UnpublishedConfirmedMissing).
		Merge(NewUnpublishedPort(0, errors.New("y"), UnpublishedConfirmedMissing)).PortNumber())

	var zero UnpublishedPort
	assert.False(t, zero.Valid(), "zero value is not a valid publication state")
	assert.False(t, zero.Retryable())
	assert.True(t, perm.Valid())
}

func TestApplyConfirmedPortHoldsSkipsGatewayForIngressAndInvalidListeners(t *testing.T) {
	newPreserved := func() *Listener {
		programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
		return &Listener{
			K8sGatewayListener: &gatewayv1.Listener{
				Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
			},
			Conditions: generic.Conditions{
				programmedType: {
					Type: programmedType, Status: metav1.ConditionTrue,
					Reason:             string(gatewayv1.ListenerReasonProgrammed),
					Message:            "Listener is programmed in Haproxy",
					ObservedGeneration: 7,
				},
			},
			VirtualListenerName: "tcp_9300",
			OwnerKind:           OwnerKindGateway,
			Valid:               true,
		}
	}
	hold := UnpublishedPorts{"tcp_9300": NewUnpublishedPort(9300, errors.New("missing"), UnpublishedConfirmedMissing)}

	t.Run("synthetic ingress gateway", func(t *testing.T) {
		f := newVerdictFixture(t, true)
		f.gw.GatewayForIngress = true
		listener := newPreserved()
		f.gw.Listeners = append(f.gw.Listeners, listener)

		changed := f.store.GateTree.ApplyConfirmedPortHolds(t.Context(), f.store.Logger, hold)

		assert.Empty(t, changed)
		assert.Equal(t, metav1.ConditionTrue,
			conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed)).Status)
	})

	t.Run("invalid listener", func(t *testing.T) {
		f := newVerdictFixture(t, true)
		listener := newPreserved()
		listener.Valid = false
		f.gw.Listeners = append(f.gw.Listeners, listener)

		changed := f.store.GateTree.ApplyConfirmedPortHolds(t.Context(), f.store.Logger, hold)

		assert.Empty(t, changed)
		assert.Equal(t, metav1.ConditionTrue,
			conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed)).Status)
	})
}

// Replaying a remembered apply error does not answer a listener whose newer
// apply is still Pending.
func TestReplaySkipsPendingListenerForApplyError(t *testing.T) {
	f := newVerdictFixture(t, true)
	programmedType := generic.ConditionType(gatewayv1.ListenerConditionProgrammed)
	listener := &Listener{
		K8sGatewayListener: &gatewayv1.Listener{
			Name: "tcp", Port: 9300, Protocol: gatewayv1.TCPProtocolType,
		},
		Conditions: generic.Conditions{
			programmedType: {
				Type: programmedType, Status: metav1.ConditionUnknown,
				Reason:             string(gatewayv1.ListenerReasonPending),
				Message:            "Listener is pending Haproxy programmation",
				ObservedGeneration: 7,
			},
		},
		VirtualListenerName: "tcp_9300",
		OwnerKind:           OwnerKindGateway,
		Valid:               true,
	}
	f.gw.Listeners = append(f.gw.Listeners, listener)

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindGateway, Key: f.gwKey}: 7},
		errors.New("apply failed"),
		nil,
		ListenerFeedbackReplay,
	)

	programmed := conditionOf(t, listener.Conditions, string(gatewayv1.ListenerConditionProgrammed))
	assert.Equal(t, metav1.ConditionUnknown, programmed.Status)
	assert.Equal(t, string(gatewayv1.ListenerReasonPending), programmed.Reason)
}
