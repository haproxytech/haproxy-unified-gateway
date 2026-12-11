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

package haproxy

import (
	"context"
	"testing"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
)

func frontendDiff(direction, name, content string) diffs.HaproxyConfDiffs {
	d := diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(),
		Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
	frontend := &models.Frontend{Name: name, Mode: content}
	switch direction {
	case "created":
		d.Created.Frontends[name] = frontend
	case "updated":
		d.Updated.Frontends[name] = frontend
	case "deleted":
		d.Deleted.Frontends[name] = &models.Frontend{Name: name}
	}
	return d
}

func emptyDiffs() diffs.HaproxyConfDiffs {
	return diffs.HaproxyConfDiffs{
		Created: structured.NewStructuredConf(),
		Updated: structured.NewStructuredConf(),
		Deleted: structured.NewStructuredConf(),
	}
}

func TestMergeResolvesDirectionsAgainstTheCommittedConfiguration(t *testing.T) {
	applied := appliedSections{Frontends: map[string]struct{}{"exists": {}}}

	got := merge(frontendDiff("created", "new", "content-1"),
		frontendDiff("updated", "new", "content-2"), applied)
	require.Contains(t, got.Created.Frontends, "new", "a creation the API never saw keeps the newest content")
	require.Equal(t, "content-2", got.Created.Frontends["new"].Mode)
	require.NotContains(t, got.Updated.Frontends, "new")

	got = merge(frontendDiff("deleted", "exists", ""),
		frontendDiff("updated", "exists", "content"), applied)
	require.Contains(t, got.Updated.Frontends, "exists")
	require.Empty(t, got.Deleted.Frontends, "a newer update cancels the pending deletion")
}

func TestMergeCancelsACreationAHostileDeleteWithdrew(t *testing.T) {
	got := merge(frontendDiff("created", "new", "content"),
		frontendDiff("deleted", "new", ""), appliedSections{})
	require.Empty(t, got.Created.Frontends)
	require.Empty(t, got.Updated.Frontends)
	require.Empty(t, got.Deleted.Frontends, "a section that never reached the API has nothing to delete")
}

func TestMergeDropsADeletionOfASectionThatIsNotCommitted(t *testing.T) {
	got := merge(frontendDiff("deleted", "absent", ""), emptyDiffs(), appliedSections{})
	require.Empty(t, got.Deleted.Frontends, "a deletion of a section that is not in the file is a no-op")
}

func TestMergeTurnsAnUpdateOfAnAbsentSectionIntoACreation(t *testing.T) {
	applied := appliedSections{Frontends: map[string]struct{}{"exists": {}}}

	got := merge(emptyDiffs(), frontendDiff("updated", "absent", "content"), applied)
	require.Contains(t, got.Created.Frontends, "absent")
	require.NotContains(t, got.Updated.Frontends, "absent")

	got = merge(emptyDiffs(), frontendDiff("updated", "exists", "content"), applied)
	require.Contains(t, got.Updated.Frontends, "exists")
	require.NotContains(t, got.Created.Frontends, "exists")
}

func TestMergeUnionsReloadAndPolicyIntent(t *testing.T) {
	base := emptyDiffs()
	base.ReloadNeed = true
	base.VirtualListenerNamesWithFrontendPolicy = []string{"http_8080"}
	base.FrontendPolicyGenerations = map[types.NamespacedName]int64{{Namespace: "a", Name: "p"}: 2}

	incoming := emptyDiffs()
	incoming.VirtualListenerNamesWithFrontendPolicy = []string{"https_8443", "http_8080"}
	incoming.FrontendPolicyGenerations = map[types.NamespacedName]int64{
		{Namespace: "a", Name: "p"}: 3,
		{Namespace: "b", Name: "q"}: 1,
	}

	got := merge(base, incoming, appliedSections{})
	require.True(t, got.ReloadNeed)
	require.ElementsMatch(t, []string{"http_8080", "https_8443"}, got.VirtualListenerNamesWithFrontendPolicy)
	require.Equal(t, int64(3), got.FrontendPolicyGenerations[types.NamespacedName{Namespace: "a", Name: "p"}])
	require.Equal(t, int64(1), got.FrontendPolicyGenerations[types.NamespacedName{Namespace: "b", Name: "q"}])
}

// The two merge strategies are independent: a set that only changed the Global
// strategy must not drop the Defaults strategy the in-flight set carried.
func TestMergeKeepsBothMergeStrategies(t *testing.T) {
	base := emptyDiffs()
	base.MergeStrategies = diffs.MergeStrategies{Global: "override"}
	incoming := emptyDiffs()
	incoming.MergeStrategies = diffs.MergeStrategies{Defaults: "append"}

	got := merge(base, incoming, appliedSections{})
	require.Equal(t, diffs.MergeStrategies{Global: "override", Defaults: "append"}, got.MergeStrategies)
}

// A backend's server set travels with the section; the newest section content
// wins, and a backend the file lost becomes a creation again.
func TestMergeKeepsTheNewestBackendContent(t *testing.T) {
	applied := appliedSections{Backends: map[string]struct{}{"be": {}}}
	base := emptyDiffs()
	base.Updated.Backends["be"] = &models.Backend{Name: "be", Mode: "http"}
	incoming := emptyDiffs()
	incoming.Updated.Backends["be"] = &models.Backend{Name: "be", Mode: "tcp"}

	got := merge(base, incoming, applied)
	require.Equal(t, "tcp", got.Updated.Backends["be"].Mode)

	incoming = emptyDiffs()
	incoming.Created.Backends["be"] = &models.Backend{Name: "be", Mode: "http"}
	got = merge(base, incoming, applied)
	require.Equal(t, "http", got.Updated.Backends["be"].Mode, "a committed backend is updated, not created")
}

func mapDiffSet(key diffs.MapKey, entries ...diffs.MapEntryDiff) diffs.HaproxyConfDiffs {
	d := emptyDiffs()
	d.Maps = map[diffs.MapKey]diffs.MapFileDiff{key: {Entries: entries}}
	return d
}

// A set waiting behind an in-flight apply must keep every pending map entry:
// Gate has already reset its map state, so a dropped entry is never re-emitted.
func TestMergeKeepsPendingMapEntries(t *testing.T) {
	applied := appliedSections{}
	first := diffs.MapKey{Frontend: "fe", File: "first.map"}
	second := diffs.MapKey{Frontend: "fe", File: "second.map"}
	base := mapDiffSet(first, diffs.MapEntryDiff{Key: "a", Op: diffs.MapCreate, Value: "be1"})
	incoming := mapDiffSet(second, diffs.MapEntryDiff{Key: "b", Op: diffs.MapCreate, Value: "be2"})

	got := merge(base, incoming, applied)
	require.Contains(t, got.Maps, first, "the in-flight file is kept")
	require.Contains(t, got.Maps, second, "the incoming file is kept")

	// A newer diff touching another key of the same file must not drop the
	// pending entry: the newer entries are relative to Gate's cumulative state.
	newerOtherKey := mapDiffSet(first, diffs.MapEntryDiff{Key: "b", Op: diffs.MapCreate, Value: "be2"})
	got = merge(base, newerOtherKey, applied)
	require.Equal(t, []diffs.MapEntryDiff{
		{Key: "a", Op: diffs.MapCreate, Value: "be1"},
		{Key: "b", Op: diffs.MapCreate, Value: "be2"},
	}, got.Maps[first].Entries)

	// A newer delete wins over a pending create for the same key.
	newerDelete := mapDiffSet(first, diffs.MapEntryDiff{Key: "a", Op: diffs.MapDelete})
	got = merge(base, newerDelete, applied)
	require.Equal(t, []diffs.MapEntryDiff{{Key: "a", Op: diffs.MapDelete}}, got.Maps[first].Entries)

	// Delivering the file as an empty placeholder does not drop pending entries.
	placeholder := emptyDiffs()
	placeholder.Maps = map[diffs.MapKey]diffs.MapFileDiff{first: {}}
	got = merge(base, placeholder, applied)
	require.Equal(t, base.Maps[first].Entries, got.Maps[first].Entries)
}

// A set queued behind an in-flight one is resolved against the state that will
// exist once the in-flight set commits. Otherwise a frontend the in-flight set
// creates is queued as an update and the applier sends edit for a missing
// object -- or a frontend it deletes is queued as an update and never removed.
func TestEnqueueResolvesAgainstTheInFlightEffect(t *testing.T) {
	frontend := func(direction, name string) diffs.HaproxyConfDiffs {
		d := emptyDiffs()
		switch direction {
		case "created":
			d.Created.Frontends[name] = &models.Frontend{Name: name}
		case "updated":
			d.Updated.Frontends[name] = &models.Frontend{Name: name}
		case "deleted":
			d.Deleted.Frontends[name] = &models.Frontend{Name: name}
		}
		return d
	}

	t.Run("in-flight create keeps the newer update an update", func(t *testing.T) {
		loop := newApplyLoop(appliedSections{}, func(context.Context, diffs.HaproxyConfDiffs) error { return nil },
			func(diffs.HaproxyConfDiffs, error) {}, time.Now)
		loop.enqueue(frontend("created", "fe"))
		loop.enqueue(frontend("updated", "fe"))

		require.Contains(t, loop.pending.Updated.Frontends, "fe",
			"the in-flight creation will exist by the time the update is applied")
		require.NotContains(t, loop.pending.Created.Frontends, "fe")
	})

	t.Run("in-flight create, incoming delete is kept", func(t *testing.T) {
		loop := newApplyLoop(appliedSections{}, func(context.Context, diffs.HaproxyConfDiffs) error { return nil },
			func(diffs.HaproxyConfDiffs, error) {}, time.Now)
		loop.enqueue(frontend("created", "fe"))
		loop.enqueue(frontend("deleted", "fe"))

		require.Contains(t, loop.pending.Deleted.Frontends, "fe",
			"the deletion must not be dropped because the in-flight creation is not committed yet")
	})

	t.Run("in-flight delete, incoming update becomes create", func(t *testing.T) {
		applied := appliedSections{Frontends: map[string]struct{}{"fe": {}}}
		loop := newApplyLoop(applied, func(context.Context, diffs.HaproxyConfDiffs) error { return nil },
			func(diffs.HaproxyConfDiffs, error) {}, time.Now)
		loop.enqueue(frontend("deleted", "fe"))
		loop.enqueue(frontend("updated", "fe"))

		require.Contains(t, loop.pending.Created.Frontends, "fe",
			"the update must resolve as a create after the in-flight deletion")
		require.NotContains(t, loop.pending.Updated.Frontends, "fe")
	})
}
