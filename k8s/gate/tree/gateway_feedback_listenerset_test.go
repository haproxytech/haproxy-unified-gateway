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
	"errors"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// The apply feedback stamps Programmed on the listeners, and a ListenerSet's
// status.listeners rolls those conditions up. Three things follow, and each has been wrong
// in a different way: the roll-up must be taken again after the apply, in the entry's own
// vocabulary, and the count must not be taken twice for the same ListenerSet.
func TestProgrammedFeedbackRefreshesTheListenerSetRollUp(t *testing.T) {
	f := newVerdictFixture(t, true)
	f.addListenerSet("tenant", "ls", attachmentAllowed, 11, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", true, metav1.ConditionUnknown)
	entry.Valid = true

	// The verdict pass runs before the apply: the entry is Pending, and the ListenerSet is
	// counted once.
	f.builder.ComputeTreeUpdates()
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	treeLs := f.store.GateTree.ListenerSets[lsKey]
	require.Len(t, treeLs.Entries, 1)
	require.Equal(t, metav1.ConditionUnknown,
		conditionOf(t, treeLs.Conditions, string(gatewayv1.ListenerSetConditionProgrammed)).Status)
	require.Equal(t, int32(1), f.gw.AttachedListenerSets)

	// The apply succeeded, against ListenerSet generation 11.
	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindListenerSet, Key: lsKey}: 11},
		nil,
		nil,
		ListenerFeedbackApply)
	programmed := conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status)
	assert.Equal(t, int64(11), programmed.ObservedGeneration,
		"the entry answers to the ListenerSet, not to the Gateway serving it")

	assert.Equal(t, metav1.ConditionTrue,
		conditionOf(t, treeLs.Conditions, string(gatewayv1.ListenerSetConditionProgrammed)).Status,
		"the roll-up was taken before the apply and has to be taken again after it")
	assert.Equal(t, int32(1), f.gw.AttachedListenerSets,
		"re-taking the roll-up must not count the same ListenerSet twice")
}

// A result describes the spec generation it applied. A newer generation published
// since then must survive a late result from an older attempt, whichever resource
// declares the listener.
func TestStaleListenerSetResultDoesNotStampANewerEntry(t *testing.T) {
	f := newVerdictFixture(t, true)
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	f.addListenerSet("tenant", "ls", attachmentAllowed, 12, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", true, metav1.ConditionUnknown)
	entry.Valid = true
	f.builder.ComputeTreeUpdates()

	// A previous attempt at generation 12 published Programmed=True.
	entry.Conditions[generic.ConditionType(gatewayv1.ListenerEntryConditionProgrammed)] = generic.Condition{
		Type:               generic.ConditionType(gatewayv1.ListenerEntryConditionProgrammed),
		Status:             metav1.ConditionTrue,
		ObservedGeneration: 12,
	}

	// A stale attempt (generation 11) failed; it describes an older spec.
	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindListenerSet, Key: lsKey}: 11},
		errors.New("stale"),
		nil,
		ListenerFeedbackApply)
	programmed := conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status,
		"a stale result stamped a newer spec")
	assert.Equal(t, int64(12), programmed.ObservedGeneration)

	// A current attempt (generation 12) failed and stamps the failure.
	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindListenerSet, Key: lsKey}: 12},
		errors.New("current"),
		nil,
		ListenerFeedbackApply)
	programmed = conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
}

// The same stamping, in the shape the transition puts it in: a ListenerSet that became
// attachable in this very cycle, because the Gateway it names changed hands in it. The
// other cases attach a ListenerSet whose parent was already ours, so no test had the two
// events coincide.
//
// This test is written to *find out*, not because it is known to pass: the integration
// case it mirrors reports the entry staying Pending while the apply reported the
// ListenerSet as programmed, and the fixture here is the closest a unit can get to that
// shape.
func TestProgrammedFeedbackReachesAnEntryAttachedInTheSameCycle(t *testing.T) {
	f := newVerdictFixture(t, true)

	// The Gateway was just rebuilt -- it is the cycle's change -- and the ListenerSet
	// attached to it in that same rebuild.
	// The ListenerSet's generation is *below* the Gateway's, which is the ordinary case
	// when a parent is updated and the entry is not: the Gateway's own listeners then
	// carry a stamped generation the ListenerSet's counter cannot beat. The other test in
	// this file has it the other way round -- 11 against 7 -- and so never saw this.
	require.Less(t, int64(1), f.gw.K8sResource.Generation)

	f.gw.Listeners = nil
	f.addListenerSet("tenant", "ls", attachmentAllowed, 1, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", true, metav1.ConditionUnknown)
	entry.Valid = true

	// BuildConditions stamps an entry with the generation of the ListenerSet that
	// declares it -- 1 here, below the Gateway's 7. The fixture sets conditions
	// directly, so the stamping is applied here: without it the entry's condition
	// carries generation 0 and the staleness guard cannot be seen to work.
	entry.Conditions.SetGeneration(1)

	f.builder.ComputeTreeUpdates()
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	treeLs := f.store.GateTree.ListenerSets[lsKey]
	require.Len(t, treeLs.Entries, 1)

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindListenerSet, Key: lsKey}: 1},
		nil,
		nil,
		ListenerFeedbackApply)
	programmed := conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionTrue, programmed.Status,
		"the entry the apply programmed has to be stamped")
	assert.Equal(t, int64(1), programmed.ObservedGeneration,
		"and stamped with the generation of the resource the apply reported")
	assert.Equal(t, metav1.ConditionTrue,
		conditionOf(t, treeLs.Conditions, string(gatewayv1.ListenerSetConditionProgrammed)).Status,
		"and the roll-up republished with it")
	assert.Equal(t, metav1.ConditionTrue,
		conditionOf(t, treeLs.Entries[0].Conditions, string(gatewayv1.ListenerEntryConditionProgrammed)).Status,
		"including in the entries the status publishes")
}

// An entry held by an unpublished Gateway Service port is a valid entry
// waiting for publication, not a refused one: it reports Programmed=False
// (PortNotPublished) and the ListenerSet stays Pending rather than being
// refused.
func TestUnpublishedServicePortHoldsListenerSetEntryPending(t *testing.T) {
	f := newVerdictFixture(t, true)
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	f.addListenerSet("tenant", "ls", attachmentAllowed, 11, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", true, metav1.ConditionUnknown)
	entry.Valid = true
	entry.VirtualListenerName = "http_8080"
	f.builder.ComputeTreeUpdates()

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindListenerSet, Key: lsKey}: 11},
		nil,
		UnpublishedPorts{"http_8080": NewUnpublishedPort(8080, errors.New("missing"), UnpublishedConfirmedMissing)},
		ListenerFeedbackApply)

	programmed := conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	assert.Equal(t, conditions.ListenerReasonPortNotPublished, programmed.Reason)

	treeLs := f.store.GateTree.ListenerSets[lsKey]
	assert.Equal(t, metav1.ConditionUnknown,
		conditionOf(t, treeLs.Conditions, string(gatewayv1.ListenerSetConditionProgrammed)).Status,
		"the entry waits for its Service port, so the ListenerSet stays pending, not refused")
}

// An apply failure on a valid entry is a failure, not a pending Service port:
// the ListenerSet must not report Programmed=Unknown for it.
func TestApplyFailureKeepsListenerSetNotProgrammed(t *testing.T) {
	f := newVerdictFixture(t, true)
	lsKey := client.ObjectKey{Namespace: "tenant", Name: "ls"}
	f.addListenerSet("tenant", "ls", attachmentAllowed, 11, "http")
	entry := f.addContributedEntry("tenant", "ls", "http", true, metav1.ConditionUnknown)
	entry.Valid = true
	f.builder.ComputeTreeUpdates()

	f.store.GateTree.UpdateListenerProgrammedConditions(
		f.store.Logger,
		ObservedGenerationsByOwner{{Kind: OwnerKindListenerSet, Key: lsKey}: 11},
		errors.New("apply failed"),
		nil,
		ListenerFeedbackApply)

	programmed := conditionOf(t, entry.Conditions, string(gatewayv1.ListenerEntryConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, programmed.Status)

	treeLs := f.store.GateTree.ListenerSets[lsKey]
	listenerSetProgrammed := conditionOf(t, treeLs.Conditions, string(gatewayv1.ListenerSetConditionProgrammed))
	assert.Equal(t, metav1.ConditionFalse, listenerSetProgrammed.Status)
	assert.Equal(t, string(gatewayv1.ListenerSetReasonListenersNotValid), listenerSetProgrammed.Reason)
	assert.Equal(t, "One or more listeners of this ListenerSet are not programmed", listenerSetProgrammed.Message)
}
