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
package diffs

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/metadata"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/structured"
	"k8s.io/apimachinery/pkg/types"
)

type MergeStrategies struct {
	Global   string // override or append
	Defaults string // override or append
}

// GatewayObservedGenerations maps each gateway (namespace/name) to the highest
// observed generation seen in the processed frontends' metadata.
type GatewayObservedGenerations map[types.NamespacedName]int64

// HaproxyConfResult is the outcome of a single HaproxyConfDiffs processing
// cycle, sent to the controller on the apply result channel. It exists to patch
// Kubernetes status: no diff computation reads it.
type HaproxyConfResult struct {
	Err                        error
	GatewayObservedGenerations GatewayObservedGenerations
	// ReloadFailed is true when the configuration was committed but HAProxy
	// refused to reload it: the diffs were applied and must not be replayed, but
	// the reload has to be retried.
	ReloadFailed bool
	// AttemptID identifies the attempt in logs only.
	AttemptID uint64
}

// MapKey identifies one map file independently of any applier's layout.
type MapKey struct {
	// Frontend is the logical owner: the HAProxy frontend name.
	Frontend string
	// File is the map file's base name ("path_exact.map"), never a local path.
	File string
}

// MapFileDiff carries the entry changes of one map file. Entries is empty when
// the file is delivered only as the empty placeholder the configuration
// references.
type MapFileDiff struct {
	Entries []MapEntryDiff
}

// MapEntryDiff is one real per-key change. Value is the rendered map value and
// is empty for a delete.
type MapEntryDiff struct {
	Key   string
	Op    MapOperation
	Value string
}

// MapOperation is advisory to embedders whose storage distinguishes creates
// from updates. HUG's disk and runtime paths treat create and update as an
// upsert.
type MapOperation string

const (
	MapCreate MapOperation = "create"
	MapUpdate MapOperation = "update"
	MapDelete MapOperation = "delete"
)

type HaproxyConfDiffs struct {
	Created                   structured.Structured
	Updated                   structured.Structured
	Deleted                   structured.Structured
	FrontendPolicyGenerations map[types.NamespacedName]int64
	// Maps carries the changed entries of each delivered map file. It never
	// carries the full map content: an ordinary update is proportional to what
	// changed.
	Maps map[MapKey]MapFileDiff

	MergeStrategies MergeStrategies
	// VirtualListenerNamesWithFrontendPolicy and FrontendPolicyGenerations
	// travel with the set so the applier can echo them in the result of the
	// attempt that carries it.
	VirtualListenerNamesWithFrontendPolicy []string
	ReloadNeed                             bool
}

// IsConfigEmpty returns true when the set carries nothing: no structured
// section (certs and crt-lists included) and no map snapshot.
func (c HaproxyConfDiffs) IsConfigEmpty() bool {
	return len(c.Maps) == 0 &&
		c.Created.IsConfigEmpty() && c.Updated.IsConfigEmpty() && c.Deleted.IsConfigEmpty()
}

// GatewayObservedGenerations builds a map of gateway → max generation from
// the metadata of all Created and Updated frontends. Deleted frontends are
// excluded because their config is no longer active.
func (c HaproxyConfDiffs) GatewayObservedGenerations() GatewayObservedGenerations {
	result := make(GatewayObservedGenerations)
	for _, fe := range c.Created.Frontends {
		for key, gen := range extractGatewayGenerationsFromFrontend(fe) {
			if existing, ok := result[key]; !ok || gen > existing {
				result[key] = gen
			}
		}
	}
	for _, fe := range c.Updated.Frontends {
		for key, gen := range extractGatewayGenerationsFromFrontend(fe) {
			if existing, ok := result[key]; !ok || gen > existing {
				result[key] = gen
			}
		}
	}
	return result
}

func extractGatewayGenerationsFromFrontend(fe *models.Frontend) map[types.NamespacedName]int64 {
	result := make(map[types.NamespacedName]int64)
	if fe == nil || fe.Metadata == nil {
		return result
	}
	hugI, ok := fe.Metadata[metadata.UnifiedGatewayMetaDataKey]
	if !ok {
		return result
	}
	by, err := json.Marshal(hugI)
	if err != nil {
		return result
	}
	// After the JSON round-trip in FrontendMetadata(), the structure is:
	// { "Gateway": { "namespace/name": { "Generation": float64, "LinkID": string } } }
	var hugMeta map[string]map[string]map[string]any
	if err := json.Unmarshal(by, &hugMeta); err != nil {
		return result
	}
	gatewayMeta, ok := hugMeta["Gateway"]
	if !ok {
		return result
	}
	for nsName, info := range gatewayMeta {
		genAny, ok := info["Generation"]
		if !ok {
			continue
		}
		genFloat, ok := genAny.(float64)
		if !ok {
			continue
		}
		nn := parseNamespacedName(nsName)
		if nn == (types.NamespacedName{}) {
			continue
		}
		result[nn] = int64(genFloat)
	}
	return result
}

// ResourceFingerprint identifies the input a diff set was built from, with the
// generation of each Gateway that was read, plus the content of the Global and
// Defaults sections, which record no owner. It answers "is this the same input?"
// for a replay budget: an input that changed gets a fresh budget, while an
// unchanged one is replayed a bounded number of times and then suspended.
//
// The identity is per Gateway on this line, because that is the owner the sections
// record in their metadata. A change below a Gateway that does not move its
// generation is not part of it; the retry interval covers that case.
func (c HaproxyConfDiffs) ResourceFingerprint() string {
	gateways := c.GatewayObservedGenerations()

	// The deleted sections keep their metadata, so the Gateways they were read from
	// are part of the input too: a change on a Gateway whose only pending effect is
	// the deletion of a section it owns is a new input, not a repetition.
	for _, fe := range c.Deleted.Frontends {
		for gateway, generation := range extractGatewayGenerationsFromFrontend(fe) {
			if known, ok := gateways[gateway]; !ok || generation > known {
				gateways[gateway] = generation
			}
		}
	}

	entriesOfTheFingerprint := make([]string, 0, len(gateways))
	for gateway, generation := range gateways {
		entriesOfTheFingerprint = append(entriesOfTheFingerprint,
			fmt.Sprintf("gateway|%s|%d", gateway.String(), generation))
	}

	// Global and Defaults carry no owner metadata: their own content is what
	// changes when their CR is edited, so it must be part of the fingerprint. A fix
	// to a Defaults CR has to resume a suspended replay, and it is the typical cause
	// of a configuration HAProxy refuses. Only the created and updated directions
	// contribute: a deletion shows up as the merged set no longer carrying the
	// section, not as an entry of its own.
	for _, globalsOfOneDirection := range []map[string]*models.Global{
		c.Created.Globals, c.Updated.Globals,
	} {
		for sectionKey, globalSection := range globalsOfOneDirection {
			entriesOfTheFingerprint = append(entriesOfTheFingerprint,
				"global|"+sectionKey+"|"+renderForFingerprint(globalSection))
		}
	}
	for _, defaultsOfOneDirection := range []map[string]*models.Defaults{
		c.Created.Defaults, c.Updated.Defaults,
	} {
		for sectionKey, defaultsSection := range defaultsOfOneDirection {
			entriesOfTheFingerprint = append(entriesOfTheFingerprint,
				"defaults|"+sectionKey+"|"+renderForFingerprint(defaultsSection))
		}
	}

	// Map entries are sorted when the payload is built, so hashing them
	// identifies the input a retry would resend without rendering a file.
	for key, fileDiff := range c.Maps {
		mapEntries := []string{"maps", key.Frontend, key.File}
		for _, entry := range fileDiff.Entries {
			mapEntries = append(mapEntries, entry.Key, string(entry.Op), entry.Value)
		}
		entriesOfTheFingerprint = append(entriesOfTheFingerprint, strings.Join(mapEntries, "\x00"))
	}

	slices.Sort(entriesOfTheFingerprint)

	digest := sha256.Sum256([]byte(strings.Join(entriesOfTheFingerprint, "\n")))
	return hex.EncodeToString(digest[:])
}

// renderForFingerprint renders one section for the fingerprint. A marshal failure
// yields an empty string rather than dropping the entry, so the presence of the
// section still counts.
func renderForFingerprint(section any) string {
	by, err := json.Marshal(section)
	if err != nil {
		return ""
	}
	return string(by)
}

func parseNamespacedName(s string) types.NamespacedName {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return types.NamespacedName{}
	}
	return types.NamespacedName{Namespace: parts[0], Name: parts[1]}
}

func (c HaproxyConfDiffs) Stats() string {
	return fmt.Sprintf(
		"Created/Updated/Deleted FE:[%d/%d/%d] BE[%d/%d/%d] Global[%d/%d/%d] Defaults[%d/%d/%d] Reload[%t]",
		len(c.Created.Frontends), len(c.Updated.Frontends), len(c.Deleted.Frontends),
		len(c.Created.Backends), len(c.Updated.Backends), len(c.Deleted.Backends),
		len(c.Created.Globals), len(c.Updated.Globals), len(c.Deleted.Globals),
		len(c.Created.Defaults), len(c.Updated.Defaults), len(c.Deleted.Defaults),
		c.ReloadNeed,
	)
}
