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
	"log/slog"
	"testing"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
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

// A set waiting behind an in-flight apply must keep its map payload: Gate has
// already reset its map state, so a dropped snapshot is never re-emitted.
func TestMergeKeepsTheMapPayload(t *testing.T) {
	applied := appliedSections{}
	base := emptyDiffs()
	base.Maps = map[string]*maps.MapFileState{
		"/maps/first.map": maps.NewMapFileState("/maps", "first.map", slog.New(slog.DiscardHandler)),
	}
	incoming := emptyDiffs()
	incoming.Maps = map[string]*maps.MapFileState{
		"/maps/second.map": maps.NewMapFileState("/maps", "second.map", slog.New(slog.DiscardHandler)),
	}

	got := merge(base, incoming, applied)
	require.Contains(t, got.Maps, "/maps/first.map")
	require.Contains(t, got.Maps, "/maps/second.map")

	// The newest content for the same path wins.
	newest := maps.NewMapFileState("/maps", "first.map", slog.New(slog.DiscardHandler))
	newest.PlainValues = true
	incoming.Maps["/maps/first.map"] = newest
	got = merge(base, incoming, applied)
	require.True(t, got.Maps["/maps/first.map"].PlainValues, "the incoming snapshot must replace the base one")
}
