//
// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package base

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/google/go-cmp/cmp"
	"github.com/haproxytech/haproxy-unified-gateway/test/integration/utils"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
	"sigs.k8s.io/yaml"
)

// Conditions are compared as a set, on every field a condition carries except
// LastTransitionTime: that one is a timestamp rather than part of the condition's
// identity, and the other suites' whole-object comparisons ignore it too. Message
// and ObservedGeneration are compared, so an expectation is the object's status and
// not a summary of it.
//
// Comparing the sets exactly is also what lets a case assert an absence: an entry
// in no conflict must carry no Conflicted condition at all.
func sameConditionSet(expected, got []metav1.Condition) (bool, string) {
	diff := cmp.Diff(normalizeConditions(expected), normalizeConditions(got))
	return diff == "", diff
}

// normalizeConditions copies the conditions, drops the transition time and sorts
// them by type, so that a list whose order the API does not fix compares as a set.
func normalizeConditions(conds []metav1.Condition) []metav1.Condition {
	normalized := slices.Clone(conds)
	for i := range normalized {
		normalized[i].LastTransitionTime = metav1.Time{}
	}
	slices.SortFunc(normalized, func(a, b metav1.Condition) int {
		return strings.Compare(a.Type, b.Type)
	})
	return normalized
}

// conditionPresents reports whether a condition with the same Type, Status and
// Reason is present, ignoring the others. Use it where a case asserts one condition
// of a set the API does not fix -- a reason the spec leaves open, or an entry whose
// other conditions an implementation is free to render differently.
func conditionPresents(expected metav1.Condition, got []metav1.Condition) bool {
	for _, c := range got {
		if c.Type == expected.Type && c.Status == expected.Status && c.Reason == expected.Reason {
			return true
		}
	}
	return false
}

// listenerSetStatusExpectation is the shape of a ListenerSet status expectation:
// the conditions on the ListenerSet object, and the conditions on each entry it
// reports. Both are compared as exact sets.
type listenerSetStatusExpectation struct {
	Conditions []metav1.Condition                  `json:"conditions"`
	Listeners  []listenerSetEntryStatusExpectation `json:"listeners"`
}

type listenerSetEntryStatusExpectation struct {
	Name       string             `json:"name"`
	Conditions []metav1.Condition `json:"conditions"`
}

// ExpectListenerSetStatus waits for the ListenerSet's whole status to match the
// expectation file: status.conditions and status.listeners[].conditions. Conditions
// are compared as exact sets on every field except LastTransitionTime; the entries
// are compared by name, so an extra or missing entry fails.
func (b *BaseSuite) ExpectListenerSetStatus(ctx context.Context, namespace, name, expectationPath string) {
	var expected listenerSetStatusExpectation
	b.Require().NoError(yaml.Unmarshal(b.readExpectationFile(expectationPath), &expected))

	var why string
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		lset := &gatewayv1.ListenerSet{}
		if err := b.IntTest().Client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, lset); err != nil {
			why = fmt.Sprintf("the ListenerSet could not be read: %v", err)
			return false
		}
		var ok bool
		ok, why = listenerSetStatusMatches(expected, lset.Status)
		return ok
	}) {
		b.T().Fatalf("ListenerSet %s/%s status not correct: %s", namespace, name, why)
	}
}

func listenerSetStatusMatches(expected listenerSetStatusExpectation, got gatewayv1.ListenerSetStatus) (bool, string) {
	ok, why := sameConditionSet(expected.Conditions, got.Conditions)
	if !ok {
		return false, fmt.Sprintf("status.conditions: %s", why)
	}

	gotEntries := make(map[string][]metav1.Condition, len(got.Listeners))
	for _, entry := range got.Listeners {
		gotEntries[string(entry.Name)] = entry.Conditions
	}
	if len(gotEntries) != len(expected.Listeners) {
		return false, fmt.Sprintf("status.listeners has %d entries, expected %d", len(gotEntries), len(expected.Listeners))
	}
	for _, entry := range expected.Listeners {
		gotConditions, found := gotEntries[entry.Name]
		if !found {
			return false, fmt.Sprintf("status.listeners has no entry %q", entry.Name)
		}
		ok, why = sameConditionSet(entry.Conditions, gotConditions)
		if !ok {
			return false, fmt.Sprintf("status.listeners[%s].conditions: %s", entry.Name, why)
		}
	}
	return true, ""
}

// ExpectListenerSetEntryAttachedRoutes waits for the attachedRoutes an entry reports.
func (b *BaseSuite) ExpectListenerSetEntryAttachedRoutes(ctx context.Context, namespace, lsetName, entryName string, expected int32) {
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		lset := &gatewayv1.ListenerSet{}
		if err := b.IntTest().Client.Get(ctx, types.NamespacedName{Name: lsetName, Namespace: namespace}, lset); err != nil {
			return false
		}
		for _, entry := range lset.Status.Listeners {
			if string(entry.Name) == entryName {
				return entry.AttachedRoutes == expected
			}
		}
		return false
	}) {
		b.T().Fatalf("ListenerSet %s/%s entry %s attachedRoutes is not %d", namespace, lsetName, entryName, expected)
	}
}

// ExpectAttachedListenerSets waits for the number of ListenerSets a Gateway reports
// as attached, that is Gateway.status.attachedListenerSets. The field is optional and
// a pointer, so an absent one is read as zero: a Gateway that attaches none is not
// required to publish it at all.
func (b *BaseSuite) ExpectAttachedListenerSets(ctx context.Context, namespace, gwName string, expected int) {
	var got int
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		gw := &gatewayv1.Gateway{}
		if err := b.IntTest().Client.Get(ctx, types.NamespacedName{Name: gwName, Namespace: namespace}, gw); err != nil {
			return false
		}
		got = 0
		if gw.Status.AttachedListenerSets != nil {
			got = int(*gw.Status.AttachedListenerSets)
		}
		return got == expected
	}) {
		b.T().Fatalf("Gateway %s/%s reports %d attachedListenerSets, expected %d", namespace, gwName, got, expected)
	}
}

// ExpectNoMapEntry waits for no line of a map file to mention the given value.
//
// This is what a purge is asserted with, on a frontend that survives: reading the
// file tells the entries a deleted object had filled apart from a frontend that was
// simply destroyed with its maps.
func (b *BaseSuite) ExpectNoMapEntry(mapFileRelativePath, value string) {
	var mentioned []string
	if !utils.WaitFor(context.Background(), interval, timeout, func() bool {
		lines, err := b.GetMapFileFrom(mapFileRelativePath)
		if err != nil {
			// A map file the purge emptied can also be gone with its frontend.
			return apierrors.IsNotFound(err) || os.IsNotExist(err)
		}
		mentioned = nil
		for _, line := range lines {
			if strings.Contains(line, value) {
				mentioned = append(mentioned, strings.TrimSpace(line))
			}
		}
		return len(mentioned) == 0
	}) {
		b.T().Fatalf("%s still mentions %q: %v", mapFileRelativePath, value, mentioned)
	}
}

// ExpectMapEntryMentions waits for the line of a map file whose key is `key` to
// mention every value of mustMention and none of mustNotMention.
//
// What it asserts is attribution, which is what a value carries when several
// resources share a port: the frontends are keyed on the port, so a listener that
// moves from one Gateway to another keeps its line in the same map -- under the new
// Gateway's key. Asserting the entry's absence there would be asserting the frontend
// had gone, which is a different question.
func (b *BaseSuite) ExpectMapEntryMentions(mapFileRelativePath, key string, mustMention, mustNotMention []string) {
	var offending []string
	if !utils.WaitFor(context.Background(), interval, timeout, func() bool {
		lines, err := b.GetMapFileFrom(mapFileRelativePath)
		if err != nil {
			return false
		}
		offending = nil
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) == 0 || fields[0] != key {
				continue
			}
			for _, wanted := range mustMention {
				if !strings.Contains(line, wanted) {
					offending = append(offending, fmt.Sprintf("%s should mention %s: %s", key, wanted, line))
				}
			}
			for _, unwanted := range mustNotMention {
				if strings.Contains(line, unwanted) {
					offending = append(offending, fmt.Sprintf("%s should not mention %s: %s", key, unwanted, line))
				}
			}
			return len(offending) == 0
		}
		offending = append(offending, fmt.Sprintf("no line of %s has %s as its key", mapFileRelativePath, key))
		return false
	}) {
		b.T().Fatalf("%s: %v", mapFileRelativePath, offending)
	}
}

// ExpectListenerSetReportsNothing waits for a ListenerSet to carry nothing but the
// conditions the API itself seeded, and no entry at all.
//
// "Nothing published" cannot be asserted as an absence of conditions: the ListenerSet
// CRD declares a default status of Accepted and Programmed, both Unknown with the reason
// Pending and the message "Waiting for controller", so a freshly created ListenerSet
// already carries them and a controller that stays silent leaves them exactly as they
// are. Silence is therefore observable as those placeholders surviving untouched, which
// is also a sharper assertion than an absence: any write of ours moves
// observedGeneration to the object's generation and replaces the reason.
//
// As with any assertion of silence, the case has to establish that the object was
// processed: pair it with a second ListenerSet whose status is published, and wait for
// that one first.
func (b *BaseSuite) ExpectListenerSetReportsNothing(ctx context.Context, namespace, name string) {
	var got []metav1.Condition
	var entries int
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		lset := &gatewayv1.ListenerSet{}
		if err := b.IntTest().Client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, lset); err != nil {
			return false
		}
		got = lset.Status.Conditions
		entries = len(lset.Status.Listeners)
		return len(got) == 2 && entries == 0 &&
			conditionPresents(seededCondition(gatewayv1.ListenerSetConditionAccepted), got) &&
			conditionPresents(seededCondition(gatewayv1.ListenerSetConditionProgrammed), got)
	}) {
		b.T().Fatalf("ListenerSet %s/%s reports more than the API's seeded conditions: %d entries, %+v",
			namespace, name, entries, got)
	}
}

// seededCondition is one of the placeholders the ListenerSet CRD puts in status.conditions
// at creation: Unknown, Pending, "Waiting for controller", and an observedGeneration of
// zero -- the generation of nobody having spoken.
func seededCondition(conditionType gatewayv1.ListenerSetConditionType) metav1.Condition {
	return metav1.Condition{
		Type:               string(conditionType),
		Status:             metav1.ConditionUnknown,
		Reason:             string(gatewayv1.ListenerSetReasonPending),
		Message:            "Waiting for controller",
		ObservedGeneration: 0,
	}
}

// ExpectListenerSetDeleted waits for the ListenerSet to be gone. What the deletion
// leaves behind -- the frontend that survives, the map entries that do not -- is
// asserted separately, by the map and frontend expectations.
func (b *BaseSuite) ExpectListenerSetDeleted(ctx context.Context, namespace, name string) {
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		lset := &gatewayv1.ListenerSet{}
		err := b.IntTest().Client.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, lset)
		return apierrors.IsNotFound(err)
	}) {
		b.T().Fatalf("ListenerSet %s/%s still exists", namespace, name)
	}
}
